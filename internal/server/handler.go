package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

// request is one RequestHandler invocation.
type request struct {
	s     *Server
	w     http.ResponseWriter
	r     *http.Request
	path  string // raw urlparse(self.path).path
	query string // raw query
	// closeConn is self.close_connection = True (WebSocket paths).
	closeConn bool
}

const cspDefault = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self' ws: wss:; img-src 'self' data: blob:; font-src 'self' data:; " +
	"frame-src 'self'; base-uri 'none'; frame-ancestors 'self'"

// ServeHTTP dispatches like BaseHTTPRequestHandler's do_<METHOD>.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	uri := r.RequestURI
	if uri == "" {
		uri = r.URL.RequestURI()
	}
	path, query := requestPathQuery(uri)
	q := &request{s: s, w: w, r: r, path: path, query: query}
	Logger.Printf("http \"%s %s %s\"", r.Method, sanitizeLogPath(path), r.Proto)
	switch r.Method {
	case http.MethodGet:
		q.doGET()
	case http.MethodPost:
		q.doPOST()
	case http.MethodPut:
		q.doPUT()
	case http.MethodDelete:
		q.doDELETE()
	default:
		q.sendPythonError(501, fmt.Sprintf("Unsupported method (%s)", r.Method), "Server does not support this operation")
	}
}

// sanitizeLogPath keeps request logs free of query strings (verification links, tokens).
func sanitizeLogPath(p string) string {
	if len(p) > 200 {
		p = p[:200]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, p)
}

// sendPythonError is BaseHTTPRequestHandler.send_error (HTML body, Connection: close).
func (q *request) sendPythonError(code int, message, explain string) {
	body := fmt.Sprintf(`<!DOCTYPE HTML>
<html lang="en">
    <head>
        <meta charset="utf-8">
        <title>Error response</title>
    </head>
    <body>
        <h1>Error response</h1>
        <p>Error code: %d</p>
        <p>Message: %s.</p>
        <p>Error code explanation: %d - %s.</p>
    </body>
</html>
`, code, htmlEscapeNoQuote(message), code, htmlEscapeNoQuote(explain))
	h := q.w.Header()
	h.Set("Connection", "close")
	h.Set("Content-Type", "text/html;charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	q.w.WriteHeader(code)
	if q.r.Method != http.MethodHead {
		_, _ = io.WriteString(q.w, body)
	}
}

// ------------------------------------------------------------------ helpers

func (q *request) header(name string) string {
	if strings.EqualFold(name, "Host") {
		return q.r.Host
	}
	return q.r.Header.Get(name)
}

func (q *request) peerIP() string {
	host, _, err := net.SplitHostPort(q.r.RemoteAddr)
	if err != nil {
		return q.r.RemoteAddr
	}
	return host
}

func isLoopbackPeer(ip string) bool { return ip == "127.0.0.1" || ip == "::1" }

// clientIP is _client_ip: X-Real-IP is only trusted when the direct TCP peer is loopback.
func (q *request) clientIP() string {
	peer := q.peerIP()
	if isLoopbackPeer(peer) {
		realIP := jsonval.Strip(q.header("X-Real-IP"))
		if realIP != "" && utf8.RuneCountInString(realIP) <= 64 && !strings.ContainsFunc(realIP, jsonval.IsSpace) {
			return realIP
		}
	}
	return peer
}

// isDirectLoopback: direct local loopback callers only (not proxied through a reverse proxy).
func (q *request) isDirectLoopback() bool {
	if !isLoopbackPeer(q.peerIP()) {
		return false
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		if q.header(h) != "" {
			return false
		}
	}
	return true
}

func (q *request) requireDirectLoopbackDebug() bool {
	if !q.isDirectLoopback() {
		q.sendErrorJSON(403, "debug API is restricted to direct local loopback connections")
		return false
	}
	return true
}

// checkSameOrigin is the defense-in-depth CSRF & CSWSH check on state-changing and
// WebSocket requests.
func (q *request) checkSameOrigin(requireOrigin bool) bool {
	fetchSite := strings.ToLower(jsonval.Strip(q.header("Sec-Fetch-Site")))
	if fetchSite != "" && fetchSite != "same-origin" && fetchSite != "none" {
		q.sendErrorJSON(403, "cross-site request rejected")
		return false
	}
	origin := jsonval.Strip(q.header("Origin"))
	if requireOrigin && origin == "" {
		q.sendErrorJSON(403, "missing Origin header")
		return false
	}
	if origin != "" {
		o := pyurl.Split(origin)
		oScheme := strings.ToLower(o.Scheme)
		oNetloc := strings.ToLower(o.Netloc)
		type pair struct{ scheme, netloc string }
		allowed := map[pair]bool{}
		hostHdr := strings.ToLower(jsonval.Strip(q.header("Host")))
		reqScheme := strings.ToLower(jsonval.Strip(q.header("X-Forwarded-Proto")))
		if reqScheme != "http" && reqScheme != "https" {
			if !q.isDirectLoopback() && strings.HasPrefix(q.s.Cfg.PublicURL, "https://") {
				reqScheme = "https"
			} else {
				reqScheme = "http"
			}
		}
		if hostHdr != "" {
			allowed[pair{reqScheme, hostHdr}] = true
		}
		if q.s.Cfg.PublicURL != "" {
			pub := pyurl.Split(q.s.Cfg.PublicURL)
			if pub.Scheme != "" && pub.Netloc != "" {
				allowed[pair{strings.ToLower(pub.Scheme), strings.ToLower(pub.Netloc)}] = true
			}
		}
		if oScheme == "" || oNetloc == "" || !allowed[pair{oScheme, oNetloc}] {
			q.sendErrorJSON(403, "origin mismatch")
			return false
		}
	}
	return true
}

func (q *request) securityHeaders(allowNovnc bool) {
	h := q.w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "no-referrer")
	if allowNovnc {
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
	} else {
		h.Set("Content-Security-Policy", cspDefault)
	}
}

func (q *request) prepareClose() {
	if q.closeConn {
		// Python closes the connection after the response (close_connection = True).
		q.w.Header().Set("Connection", "close")
	}
}

// sendBody writes a complete response with Content-Length.
func (q *request) sendBody(status int, ctype, cacheControl string, body []byte, allowNovnc bool, extra [][2]string) {
	q.securityHeaders(allowNovnc)
	h := q.w.Header()
	h.Set("Content-Type", ctype)
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	for _, kv := range extra {
		h.Add(kv[0], kv[1])
	}
	q.prepareClose()
	q.w.WriteHeader(status)
	_, _ = q.w.Write(body)
}

func (q *request) sendJSON(status int, data any, extra ...[2]string) {
	body, err := encodeJSON(data)
	if err != nil {
		Logger.Printf("json encode failed for %s: %v", sanitizeLogPath(q.path), err)
		body, _ = encodeJSON(map[string]any{"error": "internal server error"})
		status = 500
	}
	q.sendBody(status, "application/json; charset=utf-8", "no-store", body, false, extra)
}

func (q *request) sendErrorJSON(status int, message string) {
	q.sendJSON(status, map[string]any{"error": message})
}

// sendAPIError maps domain errors to HTTP statuses; anything unexpected is a sanitized 500.
func (q *request) sendAPIError(method, path string, err error) {
	status, message, unexpected := classifyError(err)
	if unexpected {
		Logger.Printf("%s %s failed: %v", method, sanitizeLogPath(path), err)
	}
	q.sendErrorJSON(status, message)
}

// readJSON is _read_json.
func (q *request) readJSON() (map[string]any, error) {
	lengthRaw := "0"
	if vals, ok := q.r.Header["Content-Length"]; ok && len(vals) > 0 {
		lengthRaw = vals[0]
	} else if q.r.ContentLength > 0 {
		lengthRaw = strconv.FormatInt(q.r.ContentLength, 10)
	}
	length, err := strconv.Atoi(jsonval.Strip(lengthRaw))
	if err != nil {
		return nil, validationError("invalid Content-Length")
	}
	if length < 0 || length > MaxBodyBytes {
		return nil, validationError("request body too large")
	}
	if length == 0 {
		return map[string]any{}, nil
	}
	raw := make([]byte, length)
	n, _ := io.ReadFull(q.r.Body, raw)
	raw = raw[:n]
	if strings.Trim(string(raw), " \t\n\r\v\f") == "" { // bytes.strip()
		return map[string]any{}, nil
	}
	if !utf8.Valid(raw) {
		return nil, validationError("body must be valid JSON")
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, validationError("body must be valid JSON")
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil, validationError("body must be a JSON object")
	}
	return obj, nil
}

func (q *request) isAuthenticated() bool {
	return q.s.ValidSession(q.header("Cookie"))
}

func (q *request) requireAuth() bool {
	if !q.isAuthenticated() {
		q.sendErrorJSON(401, "authentication required")
		return false
	}
	return true
}

func (q *request) isHTTPS() bool {
	return strings.ToLower(q.header("X-Forwarded-Proto")) == "https" ||
		(!q.isDirectLoopback() && strings.HasPrefix(q.s.Cfg.PublicURL, "https://"))
}

// htmlEscapeNoQuote is html.escape(s, quote=False), as http.server.send_error uses.
func htmlEscapeNoQuote(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
