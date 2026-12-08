package server

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

func hasCtlOrSpace(s string, space bool) bool {
	for _, ch := range s {
		if ch < 0x20 || ch == 0x7F {
			return true
		}
		if space && (jsonval.IsSpace(ch)) {
			return true
		}
	}
	return false
}

// sessionMode is "browser is not None and browser.display_pool is not None".
func (s *Server) sessionMode() bool {
	if s.Browser == nil {
		return false
	}
	dp, ok := s.Browser.(browserapi.DisplayPoolReporter)
	return ok && dp.HasDisplayPool()
}

// abort closes the connection without a response (an uncaught exception / swallowed OSError
// in the Python handler).
func (q *request) abort() {
	if hj, ok := q.w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// proxyNovnc is _proxy_novnc.
func (q *request) proxyNovnc(path, query string) {
	if q.s.sessionMode() {
		q.serveSessionNovnc(path)
		return
	}
	parsed := pyurl.Split(q.s.Cfg.NovncURL)
	host := parsed.Hostname()
	if host == "" {
		q.sendErrorJSON(503, "noVNC is not configured")
		return
	}
	port, err := parsed.Port()
	if err != nil {
		q.abort() // Python: ValueError from .port escapes the handler
		return
	}
	if port == 0 {
		port = 6080
	}
	cleanTarget := path[len("/novnc"):]
	if cleanTarget == "" {
		cleanTarget = "/vnc.html"
	}
	if !strings.HasPrefix(cleanTarget, "/") {
		cleanTarget = "/" + cleanTarget
	}
	decoded := pyUnquote(cleanTarget)
	if strings.Contains(decoded, "..") || strings.Contains(decoded, "\\") ||
		hasCtlOrSpace(cleanTarget, true) || hasCtlOrSpace(query, true) {
		q.sendErrorJSON(400, "invalid noVNC path")
		return
	}
	target := cleanTarget
	if query != "" {
		target = cleanTarget + "?" + query
	}

	upgrade := strings.ToLower(jsonval.Strip(q.header("Upgrade")))
	connTokens := map[string]bool{}
	for _, t := range strings.Split(q.header("Connection"), ",") {
		connTokens[strings.ToLower(jsonval.Strip(t))] = true
	}
	if upgrade == "websocket" {
		if cleanTarget != "/websockify" || !connTokens["upgrade"] {
			q.sendErrorJSON(400, "invalid WebSocket upgrade target")
			return
		}
		if !q.checkSameOrigin(true) {
			return
		}
		q.tunnelWebsocket(host, port, target)
		return
	}

	cacheable := !strings.HasSuffix(cleanTarget, ".html") && query == ""
	var entry novncCacheEntry
	hit := false
	if cacheable {
		q.s.novncCacheMu.Lock()
		entry, hit = q.s.novncCache[cleanTarget]
		q.s.novncCacheMu.Unlock()
	}
	if !hit {
		status, ctype, body, err := fetchNovnc(host, port, target)
		if err != nil {
			q.sendErrorJSON(502, "noVNC backend unavailable")
			return
		}
		entry = novncCacheEntry{status, ctype, body}
		if cacheable && status == 200 && len(body) <= 2*1024*1024 {
			q.s.novncCacheMu.Lock()
			if len(q.s.novncCache) < 256 {
				q.s.novncCache[cleanTarget] = entry
			}
			q.s.novncCacheMu.Unlock()
		}
	}
	q.sendBody(entry.status, entry.ctype, "no-cache", entry.body, true, nil)
}

// fetchNovnc is the http.client GET to the shared-mode websockify web server.
func fetchNovnc(host string, port int, target string) (int, string, []byte, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 20*time.Second)
	if err != nil {
		return 0, "", nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	req := "GET " + target + " HTTP/1.1\r\nHost: " + host + ":" + strconv.Itoa(port) +
		"\r\nAccept-Encoding: identity\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		return 0, "", nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", nil, err
	}
	ctype := resp.Header.Get("Content-Type")
	if _, ok := resp.Header["Content-Type"]; !ok {
		ctype = "application/octet-stream"
	}
	return resp.StatusCode, ctype, body, nil
}

// serveSessionNovnc: per-session mode: noVNC static files from disk, WebSocket bridged to the
// session's unix socket.
func (q *request) serveSessionNovnc(path string) {
	ws := sessionWSRE.FindStringSubmatch(path)
	if strings.ToLower(jsonval.Strip(q.header("Upgrade"))) == "websocket" {
		if ws == nil {
			q.sendErrorJSON(400, "invalid WebSocket upgrade target")
			return
		}
		if !q.checkSameOrigin(true) {
			return
		}
		q.bridgeSessionVNC(ws[1])
		return
	}
	root := q.s.Cfg.NovncWebRoot
	prefix := "/novnc/"
	if strings.HasPrefix(path, SessionViewerPrefix) {
		prefix = SessionViewerPrefix
	}
	tail := ""
	if len(path) > len(prefix) {
		tail = path[len(prefix):]
	}
	rel := strings.TrimLeft(pyUnquote(tail), "/")
	if rel == "" {
		rel = "vnc.html"
	}
	// /novnc/v/<version>/... is content-addressed: cache it for good (see novnc_assets).
	rel, immutable := SplitVersion(rel, AssetVersion(root))
	cacheControl := "no-cache"
	if immutable {
		cacheControl = ImmutableCache
	}
	notFound := func() { q.sendErrorJSON(404, "not found") }
	if strings.ContainsRune(rel, 0) {
		notFound()
		return
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		notFound()
		return
	}
	base, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		notFound()
		return
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(rel)))
	if err != nil || !isRelativeTo(target, base) {
		notFound()
		return
	}
	st, err := os.Stat(target)
	if err != nil || !st.Mode().IsRegular() {
		notFound()
		return
	}
	etag := `"` + strconv.FormatInt(st.ModTime().UnixNano(), 16) + "-" + strconv.FormatInt(st.Size(), 16) + `"`
	// A compressing reverse proxy weakens the tag (W/"..."), so compare weakly (RFC 9110 13.1.2).
	for _, t := range strings.Split(q.header("If-None-Match"), ",") {
		t = strings.TrimPrefix(jsonval.Strip(t), "W/")
		if t == etag || t == "*" {
			q.securityHeaders(true)
			h := q.w.Header()
			h.Set("ETag", etag)
			h.Set("Cache-Control", cacheControl)
			q.w.WriteHeader(304)
			return
		}
	}
	body, err := os.ReadFile(target)
	if err != nil {
		notFound()
		return
	}
	if rel == "vnc.html" {
		body = WithModulePreload(body, ModuleGraph(root, EntryModule))
	}
	ctype := pyGuessType(filepath.Base(target))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if filepath.Ext(target) == ".js" {
		ctype = "text/javascript"
	}
	encoded := ShouldGzip(ctype, len(body), q.header("Accept-Encoding"))
	if encoded {
		body = Gzipped(rel+"\x00"+etag, body)
	}
	q.securityHeaders(true)
	h := q.w.Header()
	h.Set("Content-Type", ctype)
	if encoded {
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Vary", "Accept-Encoding")
	h.Set("ETag", etag)
	h.Set("Cache-Control", cacheControl)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	q.w.WriteHeader(200)
	_, _ = q.w.Write(body)
}

// bridgeSessionVNC is _bridge_session_vnc.
func (q *request) bridgeSessionVNC(taskID string) {
	q.closeConn = true
	wsKey := jsonval.Strip(q.header("Sec-WebSocket-Key"))
	var offered []string
	for _, p := range strings.Split(q.header("Sec-WebSocket-Protocol"), ",") {
		if p = jsonval.Strip(p); p != "" {
			offered = append(offered, p)
		}
	}
	if !wsKeyRE.MatchString(wsKey) || jsonval.Strip(q.header("Sec-WebSocket-Version")) != "13" {
		q.sendErrorJSON(400, "invalid WebSocket upgrade headers")
		return
	}
	var disp *browserapi.LiveVNC
	if prov, ok := q.s.Browser.(browserapi.VNCSocketProvider); ok && taskID != "" {
		d, err := prov.VNCSocket(taskID)
		if err != nil {
			Logger.Printf("vnc display lookup failed for %s: %v", shortID(taskID), err)
			d = nil
		}
		disp = d
	}
	if disp == nil {
		q.sendErrorJSON(404, "no live browser display for this task")
		return
	}
	vnc, err := net.DialTimeout("unix", disp.Socket, 5*time.Second)
	if err != nil {
		q.sendErrorJSON(502, "VNC display unavailable")
		return
	}
	defer vnc.Close()
	hj, ok := q.w.(http.Hijacker)
	if !ok {
		q.sendErrorJSON(500, "internal server error")
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Time{})
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	lines := []string{
		"HTTP/1.1 101 Switching Protocols",
		"Upgrade: websocket",
		"Connection: Upgrade",
		"Sec-WebSocket-Accept: " + AcceptKey(wsKey),
	}
	for _, p := range offered {
		if p == "binary" {
			lines = append(lines, "Sec-WebSocket-Protocol: binary")
			break
		}
	}
	if _, err := io.WriteString(conn, strings.Join(lines, "\r\n")+"\r\n\r\n"); err != nil {
		return
	}
	Relay(conn, rw.Reader, vnc, disp.NoteInput, q.s.streamsClosed)
}

func shortID(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

// tunnelWebsocket is _tunnel_websocket: a bidirectional WebSocket TCP tunnel to the shared-mode
// websockify.
func (q *request) tunnelWebsocket(host string, port int, target string) {
	q.closeConn = true
	wsKey := jsonval.Strip(q.header("Sec-WebSocket-Key"))
	wsVer := jsonval.Strip(q.header("Sec-WebSocket-Version"))
	proto := jsonval.Strip(q.header("Sec-WebSocket-Protocol"))
	if !wsKeyRE.MatchString(wsKey) || wsVer != "13" || (proto != "" && !wsProtoRE.MatchString(proto)) ||
		hasCtlOrSpace(target, true) {
		q.sendErrorJSON(400, "invalid WebSocket upgrade headers")
		return
	}
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 15*time.Second)
	if err != nil {
		q.sendErrorJSON(502, "noVNC backend unavailable")
		return
	}
	defer upstream.Close()
	if tc, ok := upstream.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	reqLines := []string{
		"GET " + target + " HTTP/1.1",
		"Host: " + host + ":" + strconv.Itoa(port),
		"Upgrade: websocket",
		"Connection: Upgrade",
		"Sec-WebSocket-Key: " + wsKey,
		"Sec-WebSocket-Version: 13",
	}
	if proto != "" {
		reqLines = append(reqLines, "Sec-WebSocket-Protocol: "+proto)
	}
	_ = upstream.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := io.WriteString(upstream, strings.Join(reqLines, "\r\n")+"\r\n\r\n"); err != nil {
		q.abort()
		return
	}
	// Read the upstream upgrade response headers and verify a genuine 101 Switching Protocols.
	var buf []byte
	chunk := make([]byte, 4096)
	for !bytes.Contains(buf, []byte("\r\n\r\n")) && len(buf) < 16384 {
		n, err := upstream.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			continue
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			q.abort() // Python swallows the socket error and closes without a response
			return
		}
	}
	if !bytes.Contains(buf, []byte("\r\n\r\n")) {
		q.sendErrorJSON(502, "invalid WebSocket upstream response")
		return
	}
	headerBlock := string(buf[:bytes.Index(buf, []byte("\r\n\r\n"))])
	headerLines := strings.Split(headerBlock, "\r\n")
	statusLine := headerLines[0]
	hasWSUpgrade := false
	for _, line := range headerLines[1:] {
		l := strings.ToLower(line)
		if strings.HasPrefix(l, "upgrade:") && strings.Contains(l, "websocket") {
			hasWSUpgrade = true
		}
	}
	if !strings.HasPrefix(statusLine, "HTTP/1.1 101 ") || !hasWSUpgrade {
		q.sendErrorJSON(502, "noVNC upstream refused WebSocket upgrade")
		return
	}
	hj, ok := q.w.(http.Hijacker)
	if !ok {
		return
	}
	client, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	_ = client.SetDeadline(time.Time{})
	_ = upstream.SetDeadline(time.Time{})
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	if _, err := client.Write(buf); err != nil {
		return
	}

	var once sync.Once
	closed := make(chan struct{})
	stop := func() { once.Do(func() { close(closed) }) }
	pump := func(src io.Reader, dst net.Conn) {
		defer stop()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	downDone := make(chan struct{})
	go func() { defer close(downDone); pump(upstream, client) }()
	go func() { pump(rw.Reader, upstream) }()
	select {
	case <-closed:
	case <-q.s.streamsClosed:
	}
	// Python's pumps notice the closed flag within their 2 s recv timeout; close both now.
	_ = upstream.Close()
	_ = client.Close()
	select {
	case <-downDone:
	case <-time.After(3 * time.Second):
	}
}
