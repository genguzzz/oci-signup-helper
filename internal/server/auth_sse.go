package server

import (
	"crypto/hmac"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

// SSEKeepalive is the idle interval after which the stream sends ": ping".
var SSEKeepalive = 25 * time.Second

// handleLogin is _handle_login.
func (q *request) handleLogin() error {
	ip := q.clientIP()
	if !q.s.Limiter.Allowed(ip) {
		q.sendErrorJSON(429, "too many login failures; retry in 5 minutes")
		return nil
	}
	body, err := q.readJSON()
	if err != nil {
		return err
	}
	candidate := jsonval.StringOr(body["password"], "")
	if !hmac.Equal([]byte(candidate), []byte(q.s.Cfg.AdminPassword)) {
		q.s.Limiter.RecordFailure(ip)
		q.sendErrorJSON(401, "invalid password")
		return nil
	}
	q.s.Limiter.Reset(ip)
	q.sendJSON(200, map[string]any{"ok": true}, [2]string{"Set-Cookie", q.newSessionCookie()})
	return nil
}

// newSessionCookie signs a session and returns its Set-Cookie value.
func (q *request) newSessionCookie() string {
	expires := q.s.now().Unix() + SessionTTLSeconds
	token := q.s.SignSession(expires, "")
	cookieParts := []string{
		SessionCookie + "=" + token,
		"Path=/",
		"HttpOnly",
		"SameSite=Strict",
		"Max-Age=" + strconv.Itoa(SessionTTLSeconds),
	}
	if q.isHTTPS() {
		cookieParts = append(cookieParts, "Secure")
	}
	return strings.Join(cookieParts, "; ")
}

// handleLogout is _handle_logout.
func (q *request) handleLogout() {
	q.s.RevokeSession(q.header("Cookie"))
	cookie := SessionCookie + "=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0"
	if q.isHTTPS() {
		cookie += "; Secure"
	}
	q.sendJSON(200, map[string]any{"ok": true}, [2]string{"Set-Cookie", cookie})
}

// handleSSE is _handle_sse: "event: <name>\ndata: <json>\n\n", ": ping" keepalives.
func (q *request) handleSSE() {
	s := q.s
	s.sseMu.Lock()
	if s.sseActive >= MaxSSEClients {
		s.sseMu.Unlock()
		q.sendErrorJSON(429, "too many active event streams")
		return
	}
	s.sseActive++
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		if s.sseActive > 0 {
			s.sseActive--
		}
		s.sseMu.Unlock()
	}()

	q.securityHeaders(false)
	h := q.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	q.w.WriteHeader(200)
	// TODO(port): Python writes the stream raw without a length (the connection ends the body);
	// net/http uses chunked transfer encoding, which EventSource handles identically.

	rc := http.NewResponseController(q.w)
	events, unsub := s.Engine.Subscribe()
	defer unsub()
	write := func(b []byte) bool {
		if _, err := q.w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write([]byte(": connected\n\n")) {
		return
	}
	timer := time.NewTimer(SSEKeepalive)
	defer timer.Stop()
	ctx := q.r.Context()
	for !s.streamsAreClosed() {
		select {
		case ev, ok := <-events:
			if !ok {
				return
			}
			data, err := encodeJSON(ev.Payload)
			if err != nil {
				Logger.Printf("sse: cannot encode %q event: %v", ev.Name, err)
				return
			}
			if !write([]byte("event: " + ev.Name + "\ndata: " + string(data) + "\n\n")) {
				return
			}
		case <-timer.C:
			if !write([]byte(": ping\n\n")) {
				return
			}
		case <-s.streamsClosed:
			return
		case <-ctx.Done():
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(SSEKeepalive)
	}
}
