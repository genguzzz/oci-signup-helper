// Package server is backend/server.py (panel HTTP API, HMAC login cookie, login limiter, SSE
// stream, SPA serving, noVNC HTTP/WebSocket proxy), backend/novnc_assets.py and
// backend/vnc_bridge.py.
package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/sso"
)

const (
	SessionCookie     = "selfhost_session"
	SessionTTLSeconds = 24 * 3600
	MaxBodyBytes      = 256 * 1024
	MaxSSEClients     = 32
	MaxLimiterIPs     = 4096
	// SessionViewerPrefix: session-mode viewer files live under a path no browser has cached:
	// older builds served /novnc/* as immutable, and a stale ui.js from another noVNC version
	// hangs vnc.html.
	SessionViewerPrefix = "/novnc/v/"
)

var (
	safePathSegmentRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	wsKeyRE           = regexp.MustCompile(`^[A-Za-z0-9+/=]{16,64}$`)
	sessionWSRE       = regexp.MustCompile(`^/novnc(?:/v)?(?:/novnc)?/websockify/([A-Za-z0-9_-]{1,64})$`)
	wsProtoRE         = regexp.MustCompile(`^[A-Za-z0-9_., -]{1,128}$`)
	sessionIDRE       = regexp.MustCompile(`^[0-9a-f]{24}$`)
)

// Logger is the "backend.server" logger. Never log credentials, card data or link queries.
var Logger = newSlogLogger("backend.server", slog.LevelInfo)

// WebDistDir is WEB_DIST_DIR: SELFHOST_WEB_DIST, else web/dist next to the executable's bundle
// root. Served from disk; when the directory is absent the SPA embedded in the binary
// (internal/webui, build tag embedweb) is used as a fallback (see serveStatic).
func WebDistDir() string {
	if v := os.Getenv("SELFHOST_WEB_DIST"); v != "" {
		return v
	}
	return filepath.Join(bundleRoot(), "web", "dist")
}

// bundleRoot mirrors _BUNDLE_ROOT (the repository / bundle root). For a Go binary this is the
// working directory when it holds web/, else the executable's directory.
func bundleRoot() string {
	if wd, err := os.Getwd(); err == nil {
		if st, err := os.Stat(filepath.Join(wd, "web")); err == nil && st.IsDir() {
			return wd
		}
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	return "."
}

// ------------------------------------------------------------------ LoginLimiter

// LoginLimiter is the sliding-window brute-force limiter (max 8 failures per 5 minutes per IP).
type LoginLimiter struct {
	mu          sync.Mutex
	attempts    map[string][]time.Time
	MaxAttempts int
	Window      time.Duration
	now         func() time.Time
}

// NewLoginLimiter is LoginLimiter(max_attempts=8, window_seconds=300).
func NewLoginLimiter(maxAttempts int, window time.Duration) *LoginLimiter {
	return &LoginLimiter{attempts: map[string][]time.Time{}, MaxAttempts: maxAttempts, Window: window, now: time.Now}
}

func (l *LoginLimiter) recent(ts []time.Time, now time.Time) []time.Time {
	var out []time.Time
	for _, t := range ts {
		if now.Sub(t) < l.Window {
			out = append(out, t)
		}
	}
	return out
}

func (l *LoginLimiter) pruneLocked(now time.Time) {
	for k, ts := range l.attempts {
		if len(l.recent(ts, now)) == 0 {
			delete(l.attempts, k)
		}
	}
	if len(l.attempts) > MaxLimiterIPs {
		// Evict least-active entries so actively locked-out IPs are never evicted by flooding.
		type kv struct {
			k  string
			ts []time.Time
		}
		ordered := make([]kv, 0, len(l.attempts))
		for k, ts := range l.attempts {
			ordered = append(ordered, kv{k, ts})
		}
		last := func(ts []time.Time) time.Time {
			if len(ts) == 0 {
				return time.Time{}
			}
			return ts[len(ts)-1]
		}
		sort.SliceStable(ordered, func(i, j int) bool {
			if len(ordered[i].ts) != len(ordered[j].ts) {
				return len(ordered[i].ts) < len(ordered[j].ts)
			}
			return last(ordered[i].ts).Before(last(ordered[j].ts))
		})
		for _, e := range ordered[:len(l.attempts)-MaxLimiterIPs] {
			delete(l.attempts, e.k)
		}
	}
}

// Allowed reports whether key has fewer than MaxAttempts failures in the window.
func (l *LoginLimiter) Allowed(key string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	hits := l.recent(l.attempts[key], now)
	if len(hits) > 0 {
		l.attempts[key] = hits
	} else {
		delete(l.attempts, key)
	}
	return len(hits) < l.MaxAttempts
}

// RecordFailure records one failed login for key.
func (l *LoginLimiter) RecordFailure(key string) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	hits := l.recent(l.attempts[key], now)
	l.attempts[key] = append(hits, now)
}

// Reset forgets key.
func (l *LoginLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

// Len is len(_attempts) (tests).
func (l *LoginLimiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.attempts)
}

// ------------------------------------------------------------------ Server

type novncCacheEntry struct {
	status int
	ctype  string
	body   []byte
}

// Server is AssistantHTTPServer.
type Server struct {
	Cfg           *config.Config
	Engine        Engine
	SessionSecret []byte
	Browser       browserapi.Manager
	Limiter       *LoginLimiter

	streamsClosed     chan struct{}
	streamsClosedOnce sync.Once

	novncCacheMu sync.Mutex
	novncCache   map[string]novncCacheEntry

	sseMu     sync.Mutex
	sseActive int

	sso        *sso.Handler // optional second way to sign in
	sessionKey []byte
	revokedMu  sync.Mutex
	revoked    map[string]int64

	httpSrv  *http.Server
	listener net.Listener
	// webDist is the SPA root, fixed at construction like WEB_DIST_DIR.
	webDist string
	now     func() time.Time
}

// NewServer is AssistantHTTPServer(cfg, engine, session_secret, browser). It does not bind;
// call Listen (or Serve with your own listener) to start. browser may be nil.
func NewServer(cfg *config.Config, eng Engine, sessionSecret []byte, browser browserapi.Manager) *Server {
	mac := hmac.New(sha256.New, sessionSecret)
	mac.Write([]byte("admin:" + cfg.AdminPassword))
	s := &Server{
		Cfg:           cfg,
		Engine:        eng,
		SessionSecret: sessionSecret,
		Browser:       browser,
		Limiter:       NewLoginLimiter(8, 300*time.Second),
		streamsClosed: make(chan struct{}),
		novncCache:    map[string]novncCacheEntry{},
		// Bind cookies to the current admin password: changing it logs every session out.
		sessionKey: mac.Sum(nil),
		revoked:    map[string]int64{},
		webDist:    WebDistDir(),
		now:        time.Now,
	}
	var err error
	s.sso, err = sso.New(cfg.SSO, sso.Options{SignIn: func(w http.ResponseWriter, r *http.Request) error {
		q := &request{s: s, w: w, r: r}
		w.Header().Add("Set-Cookie", q.newSessionCookie())
		return nil
	}})
	if err != nil {
		Logger.Printf("%v; single sign-on stays off", err)
	}
	s.httpSrv = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 60 * time.Second,
		// No WriteTimeout: SSE log streams and the noVNC WebSocket stay open indefinitely.
		IdleTimeout: 120 * time.Second,
		ErrorLog:    newSlogLogger("backend.server.http", slog.LevelWarn),
	}
	return s
}

// SetWebDist overrides the SPA directory (tests, dev overlays).
func (s *Server) SetWebDist(dir string) { s.webDist = dir }

// Handler is the panel's http.Handler.
func (s *Server) Handler() http.Handler { return s }

// Listen binds (cfg.ListenHost, cfg.ListenPort), like the HTTPServer constructor does.
func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", net.JoinHostPort(s.Cfg.ListenHost, strconv.Itoa(s.Cfg.ListenPort)))
	if err != nil {
		return err
	}
	s.listener = ln
	return nil
}

// Addr is the bound address (after Listen).
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// ServeForever is serve_forever(): blocks until Shutdown. Calls Listen when not yet bound.
func (s *Server) ServeForever() error {
	if s.listener == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	err := s.httpSrv.Serve(s.listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Serve serves on ln until Shutdown.
func (s *Server) Serve(ln net.Listener) error {
	s.listener = ln
	return s.ServeForever()
}

// CloseStreams is close_streams(): ends SSE streams and WebSocket relays.
func (s *Server) CloseStreams() {
	s.streamsClosedOnce.Do(func() { close(s.streamsClosed) })
}

func (s *Server) streamsAreClosed() bool {
	select {
	case <-s.streamsClosed:
		return true
	default:
		return false
	}
}

// Shutdown is shutdown(): stop accepting and wait for in-flight requests (bounded by ctx).
// Hijacked WebSocket connections are not tracked by net/http; CloseStreams ends them.
func (s *Server) Shutdown(ctx context.Context) error {
	s.CloseStreams()
	return s.httpSrv.Shutdown(ctx)
}

// ------------------------------------------------------------------ sessions

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// SignSession is sign_session(expires_unix, session_id): "<exp>.<sid>.<hex hmac>".
func (s *Server) SignSession(expiresUnix int64, sessionID string) string {
	sid := sessionID
	if sid == "" {
		sid = randomHex(12)
	}
	raw := strconv.FormatInt(expiresUnix, 10) + "." + sid
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(raw))
	return raw + "." + hex.EncodeToString(mac.Sum(nil))
}

// sessionCookieValue mirrors SimpleCookie().load(header)[SESSION_COOKIE].value: the last
// selfhost_session pair wins, a double-quoted value is unquoted.
func sessionCookieValue(header string) (string, bool) {
	val, found := "", false
	for _, part := range strings.Split(header, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) != SessionCookie {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		val, found = v, true
	}
	return val, found
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseSession returns (session_id, expiry) for a valid, unexpired, unrevoked session cookie.
func (s *Server) parseSession(cookieHeader string) (string, int64, bool) {
	if cookieHeader == "" {
		return "", 0, false
	}
	value, ok := sessionCookieValue(cookieHeader)
	if !ok || value == "" {
		return "", 0, false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 || !isASCIIDigits(parts[0]) || !sessionIDRE.MatchString(parts[1]) {
		return "", 0, false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return "", 0, false
	}
	sid := parts[1]
	if s.now().Unix() > exp {
		return "", 0, false
	}
	if !hmac.Equal([]byte(value), []byte(s.SignSession(exp, sid))) {
		return "", 0, false
	}
	s.revokedMu.Lock()
	_, revoked := s.revoked[sid]
	s.revokedMu.Unlock()
	if revoked {
		return "", 0, false
	}
	return sid, exp, true
}

// ValidSession is valid_session(cookie_header).
func (s *Server) ValidSession(cookieHeader string) bool {
	_, _, ok := s.parseSession(cookieHeader)
	return ok
}

// RevokeSession is revoke_session(cookie_header).
func (s *Server) RevokeSession(cookieHeader string) {
	sid, exp, ok := s.parseSession(cookieHeader)
	if !ok {
		return
	}
	now := s.now().Unix()
	s.revokedMu.Lock()
	defer s.revokedMu.Unlock()
	for k, v := range s.revoked {
		if v < now {
			delete(s.revoked, k)
		}
	}
	s.revoked[sid] = exp
}
