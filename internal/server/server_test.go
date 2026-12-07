package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

const adminPW = "admin-password-5678"

type panel struct {
	t    *testing.T
	srv  *Server
	ts   *httptest.Server
	eng  *fakeEngine
	br   *fakeBrowser
	addr string
}

type panelOpts struct {
	publicURL string
	novncURL  string
	admin     string
	secret    []byte
	noBrowser bool
	br        *fakeBrowser
	eng       *fakeEngine
	webRoot   string
	dataDir   string
}

func newPanel(t *testing.T, o panelOpts) *panel {
	t.Helper()
	if o.admin == "" {
		o.admin = adminPW
	}
	if o.secret == nil {
		o.secret = bytes.Repeat([]byte{7}, 32)
	}
	if o.dataDir == "" {
		o.dataDir = t.TempDir()
	}
	cfg := &config.Config{
		ListenHost:    "127.0.0.1",
		AdminPassword: o.admin,
		DataDir:       o.dataDir,
		PublicURL:     o.publicURL,
		NovncURL:      o.novncURL,
		NovncWebRoot:  o.webRoot,
	}
	eng := o.eng
	if eng == nil {
		eng = newFakeEngine()
	}
	br := o.br
	if br == nil && !o.noBrowser {
		br = &fakeBrowser{}
	}
	var s *Server
	if br != nil {
		s = NewServer(cfg, eng, o.secret, br)
	} else {
		s = NewServer(cfg, eng, o.secret, nil)
	}
	s.SetWebDist(filepath.Join(t.TempDir(), "nodist"))
	ts := httptest.NewServer(s)
	t.Cleanup(func() {
		s.CloseStreams()
		ts.Close()
	})
	return &panel{t: t, srv: s, ts: ts, eng: eng, br: br, addr: ts.Listener.Addr().String()}
}

type resp struct {
	status int
	header http.Header
	body   []byte
}

func (r resp) json(t *testing.T) M {
	t.Helper()
	var m M
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("bad json %q: %v", r.body, err)
	}
	return m
}

// raw sends one HTTP/1.1 request over a fresh connection, path untouched.
func (p *panel) raw(method, path string, headers map[string]string, body any) resp {
	p.t.Helper()
	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		p.t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var payload []byte
	switch b := body.(type) {
	case nil:
	case []byte:
		payload = b
	case string:
		payload = []byte(b)
	default:
		payload, _ = json.Marshal(b)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s HTTP/1.1\r\nHost: %s\r\n", method, path, p.addr)
	if _, ok := headers["Connection"]; !ok {
		sb.WriteString("Connection: close\r\n")
	}
	if body != nil {
		fmt.Fprintf(&sb, "Content-Type: application/json\r\nContent-Length: %d\r\n", len(payload))
	}
	for k, v := range headers {
		fmt.Fprintf(&sb, "%s: %s\r\n", k, v)
	}
	sb.WriteString("\r\n")
	if _, err := conn.Write(append([]byte(sb.String()), payload...)); err != nil {
		p.t.Fatal(err)
	}
	r, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		p.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer r.Body.Close()
	data, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header, data}
}

func (p *panel) login(extra map[string]string) (string, resp) {
	r := p.raw("POST", "/api/login", extra, M{"password": adminPW})
	sc := r.header.Get("Set-Cookie")
	return strings.SplitN(sc, ";", 2)[0], r
}

func (p *panel) authed(method, path, cookie string, body any, extra ...map[string]string) resp {
	h := map[string]string{"Cookie": cookie}
	for _, e := range extra {
		for k, v := range e {
			h[k] = v
		}
	}
	return p.raw(method, path, h, body)
}

// ------------------------------------------------------------------ test_security.py

func TestLoginCookieFlags(t *testing.T) {
	p := newPanel(t, panelOpts{publicURL: "https://panel.example.com", novncURL: "http://127.0.0.1:6080/vnc.html"})
	// Reverse-proxied request must receive Secure cookie even without X-Forwarded-Proto when public_url is https.
	_, r := p.login(map[string]string{"X-Forwarded-For": "203.0.113.10"})
	sc := r.header.Get("Set-Cookie")
	if r.status != 200 || !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "SameSite=Strict") || !strings.Contains(sc, "Secure") {
		t.Fatalf("proxied login: %d %q", r.status, sc)
	}
	// Direct HTTP loopback login has no Secure flag.
	cookie, r := p.login(nil)
	sc = r.header.Get("Set-Cookie")
	if r.status != 200 || strings.Contains(sc, "Secure") || !strings.Contains(sc, "Max-Age=86400") || !strings.Contains(sc, "Path=/") {
		t.Fatalf("direct login: %d %q", r.status, sc)
	}
	if !strings.HasPrefix(cookie, SessionCookie+"=") {
		t.Fatalf("cookie %q", cookie)
	}
	if got := r.json(t); got["ok"] != true {
		t.Fatalf("body %v", got)
	}
	// X-Forwarded-Proto https -> Secure.
	_, r = p.login(map[string]string{"X-Forwarded-Proto": "https"})
	if !strings.Contains(r.header.Get("Set-Cookie"), "Secure") {
		t.Fatal("X-Forwarded-Proto https must set Secure")
	}
}

func TestHTTPSecurityDebugLoopbackCSRFNovncAndLogout(t *testing.T) {
	p := newPanel(t, panelOpts{publicURL: "https://panel.example.com", novncURL: "http://127.0.0.1:6080/vnc.html"})
	cookie, _ := p.login(nil)
	base := "http://" + p.addr

	// 1. Debug API blocked when request arrives via reverse proxy headers.
	if r := p.authed("GET", "/api/browser/debug/inspect", cookie, nil, map[string]string{"X-Forwarded-For": "203.0.113.5"}); r.status != 403 {
		t.Fatalf("inspect via proxy: %d", r.status)
	}
	if r := p.authed("POST", "/api/browser/debug/action", cookie, M{"action": "query", "selector": "body"}, map[string]string{"X-Real-IP": "203.0.113.5"}); r.status != 403 {
		t.Fatalf("action via proxy: %d", r.status)
	} else if r.json(t)["error"] != "debug API is restricted to direct local loopback connections" {
		t.Fatalf("message %s", r.body)
	}
	if r := p.authed("GET", "/api/browser/debug/inspect", cookie, nil, map[string]string{"Forwarded": "for=1.2.3.4"}); r.status != 403 {
		t.Fatalf("inspect via Forwarded: %d", r.status)
	}
	// Direct local loopback can call inspect, but exec_python is rejected (400).
	r := p.authed("GET", "/api/browser/debug/inspect?task_id=abc", cookie, nil)
	if r.status != 200 || r.json(t)["task_id"] != "abc" {
		t.Fatalf("inspect direct: %d %s", r.status, r.body)
	}
	if r := p.authed("POST", "/api/browser/debug/action", cookie, M{"action": "exec_python", "code": "result = 42"}); r.status != 400 {
		t.Fatalf("exec_python: %d", r.status)
	}
	// Debug requires auth first.
	if r := p.raw("GET", "/api/browser/debug/inspect", nil, nil); r.status != 401 {
		t.Fatalf("unauth inspect: %d", r.status)
	}

	// 2. Cross-site CSRF Origin / Sec-Fetch-Site blocked.
	if r := p.authed("POST", "/api/tasks", cookie, M{"name": "csrf"}, map[string]string{"Origin": "https://evil.attacker.example"}); r.status != 403 || r.json(t)["error"] != "origin mismatch" {
		t.Fatalf("evil origin: %d %s", r.status, r.body)
	}
	if r := p.authed("POST", "/api/tasks", cookie, M{"name": "csrf"}, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.status != 403 || r.json(t)["error"] != "cross-site request rejected" {
		t.Fatalf("cross-site: %d %s", r.status, r.body)
	}
	// Same-origin and the public URL are accepted.
	if r := p.authed("POST", "/api/tasks", cookie, M{"name": "ok"}, map[string]string{"Origin": base, "Sec-Fetch-Site": "same-origin"}); r.status != 201 {
		t.Fatalf("same origin: %d %s", r.status, r.body)
	}
	if r := p.authed("PUT", "/api/tasks/t1", cookie, M{}, map[string]string{"Origin": "https://panel.example.com"}); r.status != 200 {
		t.Fatalf("public origin: %d %s", r.status, r.body)
	}
	if r := p.authed("DELETE", "/api/tasks/t1", cookie, nil, map[string]string{"Origin": "null"}); r.status != 403 {
		t.Fatalf("null origin: %d", r.status)
	}

	// Unauthenticated logout blocked (401).
	if r := p.raw("POST", "/api/logout", nil, nil); r.status != 401 {
		t.Fatalf("unauth logout: %d", r.status)
	}

	// 3. noVNC path traversal, WebSocket smuggling & CSWSH blocked.
	if r := p.authed("GET", "/novnc/%2e%2e/etc/passwd", cookie, nil); r.status != 400 || r.json(t)["error"] != "invalid noVNC path" {
		t.Fatalf("traversal: %d %s", r.status, r.body)
	}
	if r := p.authed("GET", "/novnc/a%5cb", cookie, nil); r.status != 400 {
		t.Fatalf("backslash: %d", r.status)
	}
	if r := p.authed("GET", "/novnc/vnc.html?x=%0d", cookie, nil); r.status != 502 {
		// encoded CR in the query is not a raw control char; the upstream is just down
		t.Fatalf("encoded query: %d", r.status)
	}
	key := "MDEyMzQ1Njc4OWFiY2RlZg=="
	ws := func(path string, h map[string]string) int {
		hh := map[string]string{"Cookie": cookie, "Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": key}
		for k, v := range h {
			hh[k] = v
		}
		return p.raw("GET", path, hh, nil).status
	}
	if st := ws("/novnc/vnc.html", map[string]string{"Origin": base}); st != 400 {
		t.Fatalf("non-websockify upgrade: %d", st)
	}
	if st := ws("/novnc/websockify", nil); st != 403 {
		t.Fatalf("missing origin: %d %s", st, p.raw("GET", "/novnc/websockify", map[string]string{"Cookie": cookie, "Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": key}, nil).body)
	}
	if st := ws("/novnc/websockify", map[string]string{"Origin": "http://panel.example.com"}); st != 403 {
		t.Fatalf("wrong scheme: %d", st)
	}
	if st := ws("/novnc/websockify", map[string]string{"Origin": base, "Sec-WebSocket-Key": "invalid key with spaces"}); st != 400 {
		t.Fatalf("bad key: %d", st)
	}
	if st := ws("/novnc/websockify", map[string]string{"Origin": base, "Sec-WebSocket-Version": "99"}); st != 400 {
		t.Fatalf("bad version: %d", st)
	}
	if st := ws("/novnc/websockify", map[string]string{"Origin": base, "Sec-WebSocket-Protocol": "bin\x01ary"}); st != 400 {
		t.Fatalf("bad proto: %d", st)
	}
	// noVNC requires auth.
	if r := p.raw("GET", "/novnc/vnc.html", nil, nil); r.status != 401 {
		t.Fatalf("unauth novnc: %d", r.status)
	}
}

// ------------------------------------------------------------------ test_hardening.py

func TestLogoutRevokesCookieServerSide(t *testing.T) {
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	if r := p.authed("GET", "/api/me", cookie, nil); r.status != 200 {
		t.Fatalf("me: %d", r.status)
	}
	r := p.authed("POST", "/api/logout", cookie, nil)
	if r.status != 200 || !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout: %d %q", r.status, r.header.Get("Set-Cookie"))
	}
	if r := p.authed("GET", "/api/me", cookie, nil); r.status != 401 {
		t.Fatalf("replay: %d", r.status)
	}
}

func TestChangingAdminPasswordInvalidatesSessions(t *testing.T) {
	secret := bytes.Repeat([]byte{9}, 32)
	p := newPanel(t, panelOpts{secret: secret})
	cookie, _ := p.login(nil)
	p2 := newPanel(t, panelOpts{secret: secret, admin: "rotated-password-9999"})
	if r := p2.authed("GET", "/api/me", cookie, nil); r.status != 401 {
		t.Fatalf("rotated: %d", r.status)
	}
	// Same secret and password: a restart keeps sessions valid.
	p3 := newPanel(t, panelOpts{secret: secret})
	if r := p3.authed("GET", "/api/me", cookie, nil); r.status != 200 {
		t.Fatalf("restart: %d", r.status)
	}
}

func TestNonASCIIPasswordIsCounted401(t *testing.T) {
	p := newPanel(t, panelOpts{admin: "管理员-password-5678"})
	if r := p.raw("POST", "/api/login", nil, M{"password": "错误的密码xx"}); r.status != 401 || r.json(t)["error"] != "invalid password" {
		t.Fatalf("wrong: %d %s", r.status, r.body)
	}
	if r := p.raw("POST", "/api/login", nil, M{"password": "管理员-password-5678"}); r.status != 200 {
		t.Fatalf("right: %d", r.status)
	}
}

// ------------------------------------------------------------------ cookie format / limiter

func TestPythonSignedCookieStillValidates(t *testing.T) {
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i)
	}
	p := newPanel(t, panelOpts{secret: secret})
	// Signed by backend/server.py sign_session(4102444800, "0123456789abcdef01234567").
	py := "4102444800.0123456789abcdef01234567.2ae1625803e72bbcbf1c02e74d451c486173a4372fb75d484e184e2808737699"
	if got := p.srv.SignSession(4102444800, "0123456789abcdef01234567"); got != py {
		t.Fatalf("sign mismatch:\n%s\n%s", got, py)
	}
	if r := p.authed("GET", "/api/me", SessionCookie+"="+py, nil); r.status != 200 {
		t.Fatalf("python cookie: %d", r.status)
	}
	if r := p.authed("GET", "/api/me", `other=1; `+SessionCookie+`="`+py+`"`, nil); r.status != 200 {
		t.Fatalf("quoted cookie: %d", r.status)
	}
	bad := []string{
		py[:len(py)-1] + "0",
		"4102444800.0123456789ABCDEF01234567." + py[len("4102444800.0123456789abcdef01234567."):],
		"x" + py,
		"1.0123456789abcdef01234567." + strings.Repeat("0", 64),
		"",
	}
	for _, b := range bad {
		if p.srv.ValidSession(SessionCookie + "=" + b) {
			t.Fatalf("accepted %q", b)
		}
	}
	// Expired cookie.
	exp := p.srv.SignSession(time.Now().Unix()-1, "")
	if p.srv.ValidSession(SessionCookie + "=" + exp) {
		t.Fatal("expired accepted")
	}
}

func TestLoginLimiter(t *testing.T) {
	p := newPanel(t, panelOpts{})
	for i := 0; i < 8; i++ {
		if r := p.raw("POST", "/api/login", nil, M{"password": "nope-nope"}); r.status != 401 {
			t.Fatalf("attempt %d: %d", i, r.status)
		}
	}
	r := p.raw("POST", "/api/login", nil, M{"password": adminPW})
	if r.status != 429 || r.json(t)["error"] != "too many login failures; retry in 5 minutes" {
		t.Fatalf("locked: %d %s", r.status, r.body)
	}
	// X-Real-IP from a loopback peer is trusted: another client IP is not locked.
	if r := p.raw("POST", "/api/login", map[string]string{"X-Real-IP": "198.51.100.7"}, M{"password": adminPW}); r.status != 200 {
		t.Fatalf("other ip: %d", r.status)
	}
	// Malformed X-Real-IP falls back to the peer (still locked).
	if r := p.raw("POST", "/api/login", map[string]string{"X-Real-IP": "a b"}, M{"password": adminPW}); r.status != 429 {
		t.Fatalf("bad x-real-ip: %d", r.status)
	}
}

func TestLoginLimiterWindowAndEviction(t *testing.T) {
	l := NewLoginLimiter(2, 300*time.Second)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	l.RecordFailure("a")
	l.RecordFailure("a")
	if l.Allowed("a") {
		t.Fatal("a should be locked")
	}
	now = now.Add(301 * time.Second)
	if !l.Allowed("a") {
		t.Fatal("window should expire")
	}
	l.Reset("a")
	for i := 0; i < MaxLimiterIPs+10; i++ {
		l.RecordFailure(fmt.Sprintf("ip-%d", i))
	}
	l.RecordFailure("hot")
	l.RecordFailure("hot")
	l.RecordFailure("x") // prunes before adding
	if l.Len() > MaxLimiterIPs+1 {
		t.Fatalf("limiter grew to %d", l.Len())
	}
	if l.Allowed("hot") {
		t.Fatal("actively locked IP was evicted")
	}
}

// ------------------------------------------------------------------ test_api_integration.py (server parts)

func TestAuthRequiredAndBasicRoutes(t *testing.T) {
	p := newPanel(t, panelOpts{})
	for _, path := range []string{"/api/bootstrap", "/api/system", "/api/me", "/api/stream", "/api/tasks"} {
		r := p.raw("GET", path, nil, nil)
		if r.status != 401 || r.json(t)["error"] != "authentication required" {
			t.Fatalf("%s: %d %s", path, r.status, r.body)
		}
	}
	if r := p.raw("POST", "/api/system/trim-cache", nil, M{}); r.status != 401 {
		t.Fatalf("trim unauth: %d", r.status)
	}
	cookie, _ := p.login(nil)
	r := p.authed("GET", "/api/me", cookie, nil)
	if m := r.json(t); r.status != 200 || m["ok"] != true || m["version"] == "" {
		t.Fatalf("me: %s", r.body)
	}
	r = p.authed("POST", "/api/system/trim-cache", cookie, M{})
	res := r.json(t)["result"].(M)
	for _, k := range []string{"files", "bytes", "seconds", "freed"} {
		if _, ok := res[k]; !ok {
			t.Fatalf("trim result lacks %s: %s", k, r.body)
		}
	}
	if r := p.authed("GET", "/api/system", cookie, nil); r.status != 200 || r.json(t)["system"] == nil {
		t.Fatalf("system: %d %s", r.status, r.body)
	}
	// Health check needs no auth.
	r = p.raw("GET", "/healthz", nil, nil)
	if r.status != 200 || string(r.body) != "ok" || r.header.Get("Content-Type") != "text/plain; charset=utf-8" || r.header.Get("Cache-Control") != "" {
		t.Fatalf("healthz: %d %q %v", r.status, r.body, r.header)
	}
	// Unknown API route.
	if r := p.authed("GET", "/api/nope", cookie, nil); r.status != 404 || r.json(t)["error"] != "not found" {
		t.Fatalf("404: %d", r.status)
	}
	if r := p.authed("POST", "/api/nope", cookie, M{}); r.status != 404 {
		t.Fatalf("post 404: %d", r.status)
	}
	// Unsupported method -> Python's 501 page.
	if r := p.raw("PATCH", "/api/tasks", nil, nil); r.status != 501 || !strings.Contains(string(r.body), "Unsupported method ('PATCH')") {
		t.Fatalf("501: %d %s", r.status, r.body)
	}
}

func TestJSONResponseHeaders(t *testing.T) {
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	r := p.authed("GET", "/api/tasks", cookie, nil)
	want := map[string]string{
		"Content-Type":            "application/json; charset=utf-8",
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "SAMEORIGIN",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": cspDefault,
	}
	for k, v := range want {
		if got := r.header.Get(k); got != v {
			t.Fatalf("%s = %q, want %q", k, got, v)
		}
	}
	if !bytes.Equal(r.body, []byte(`{"tasks": [{"method": "ListTasks"}]}`)) {
		t.Fatalf("python-style json: %s", r.body)
	}
}

func TestRoutesCallEngineWithPythonArguments(t *testing.T) {
	p := newPanel(t, panelOpts{})
	p.eng.solver = fakeSolver{}
	cookie, _ := p.login(nil)
	type tc struct {
		method, path string
		body         any
		status       int
		call         string
		args         []any
		keys         []string
	}
	cases := []tc{
		{"GET", "/api/bootstrap", nil, 200, "BootstrapSnapshot", nil, []string{"tasks", "sessions"}},
		{"GET", "/api/tasks/t1", nil, 200, "GetTask", []any{"t1"}, []string{"method"}},
		{"GET", "/api/tasks/t1/runs", nil, 200, "GetTaskRuns", []any{"t1"}, []string{"runs"}},
		{"GET", "/api/tasks/t1/runs/r1", nil, 200, "GetTaskRun", []any{"t1", "r1"}, nil},
		{"GET", "/api/runs", nil, 200, "ListRunHistory", nil, []string{"runs"}},
		{"GET", "/api/presets/p1/", nil, 200, "GetPreset", []any{"p1"}, nil},
		{"GET", "/api/addresses", nil, 200, "ListAddresses", nil, []string{"addresses"}},
		{"GET", "/api/cards", nil, 200, "CardsListCards", nil, []string{"cards"}},
		{"GET", "/api/proxy-pool", nil, 200, "PoolSnapshot", nil, []string{"pool"}},
		{"GET", "/api/proxy-pool/log", nil, 200, "PoolTailLog", []any{60}, []string{"log"}},
		{"GET", "/api/settings/notify", nil, 200, "NotifyPublicSettings", nil, []string{"notify"}},
		{"GET", "/api/settings/solver", nil, 200, "", nil, []string{"solver"}},
		{"GET", "/api/events", nil, 200, "Events", nil, []string{"events"}},
		{"GET", "/api/browser", nil, 200, "", nil, []string{"browser", "sessions"}},
		{"POST", "/api/tasks", M{"name": "x"}, 201, "CreateTask", []any{M{"name": "x"}}, []string{"task", "state"}},
		{"POST", "/api/tasks/generate-password", nil, 200, "", nil, []string{"password"}},
		{"POST", "/api/tasks/t1/start", M{"start_stage": " stage2_account "}, 200, "StartTask", []any{"t1", "stage2_account", "manual"}, []string{"task", "state"}},
		{"POST", "/api/tasks/t1/stop", nil, 200, "StopTask", []any{"t1"}, nil},
		{"POST", "/api/tasks/t1/pause", nil, 200, "PauseTask", []any{"t1"}, nil},
		{"POST", "/api/tasks/t1/resume", M{"advance": "yes"}, 200, "ResumeTask", []any{"t1", true}, nil},
		{"POST", "/api/tasks/t1/retry-stage", M{"stage_id": "stage1_captcha"}, 200, "RetryTaskStage", []any{"t1", "stage1_captcha"}, nil},
		{"POST", "/api/tasks/t1/skip-stage", M{"stage": "", "stage_id": "s"}, 200, "SkipTaskStage", []any{"t1", "s"}, nil},
		{"POST", "/api/tasks/t1/screenshot", M{}, 200, "CaptureTaskScreenshot", []any{"t1", "manual", "Manual snapshot"}, []string{"screenshot", "state"}},
		{"POST", "/api/tasks/t1/to-preset", M{"name": "n"}, 201, "TaskToPreset", []any{"t1", "n", "", true}, []string{"preset", "presets", "state"}},
		{"POST", "/api/tasks/t1/to-preset", M{"extract_resources": nil}, 201, "TaskToPreset", []any{"t1", "", "", false}, nil},
		{"POST", "/api/tasks/t1/clone", nil, 201, "CloneTask", []any{"t1"}, nil},
		{"POST", "/api/tasks/t1/open-link", M{"url": "https://x"}, 200, "OpenTaskLink", []any{"t1", "https://x"}, []string{"method"}},
		{"POST", "/api/tasks/t1/check-email", nil, 200, "CheckEmailArrival", []any{"t1"}, []string{"result", "state"}},
		{"POST", "/api/tasks/t1/bogus", nil, 404, "", nil, nil},
		{"POST", "/api/presets/p1/create-task", M{"a": 1.0}, 201, "CreateTaskFromPreset", []any{"p1", M{"a": 1.0}}, nil},
		{"POST", "/api/emails/e1/check", nil, 200, "CheckEmailResource", []any{"e1"}, []string{"email", "result", "emails", "state"}},
		{"POST", "/api/cards", M{"number": "4111111111111111"}, 201, "CardsListCards", nil, []string{"card", "cards"}},
		{"POST", "/api/cards/import", M{"text": "t"}, 200, "CardsListCards", nil, []string{"added", "skipped", "cards"}},
		{"POST", "/api/proxies/test", M{"url": 5.0}, 200, "TestProxy", []any{"5"}, nil},
		{"POST", "/api/proxy-pool/test", M{"ids": []any{"a", 2.0}}, 202, "PoolTestNodes", []any{[]string{"a", "2"}}, []string{"started", "pool"}},
		{"POST", "/api/proxy-pool/test", M{}, 202, "PoolTestNodes", []any{[]string(nil)}, nil},
		{"POST", "/api/proxy-pool/nodes/delete", M{"failed": true}, 200, "PoolDeleteFailed", nil, []string{"removed", "pool"}},
		{"POST", "/api/proxy-pool/nodes/delete", M{"ids": []any{}}, 400, "", nil, nil},
		{"POST", "/api/proxy-pool/restart", nil, 200, "PoolApply", nil, []string{"error", "pool"}},
		{"POST", "/api/proxy-pool/subscriptions/s1/refresh", nil, 200, "PoolRefreshSubscription", []any{"s1"}, []string{"result", "pool"}},
		{"POST", "/api/proxy-pool/what", nil, 404, "", nil, nil},
		{"POST", "/api/settings/solver/models", M{}, 200, "", nil, []string{"models"}},
		{"POST", "/api/settings/notify/test", M{"channel": "bark"}, 200, "NotifySendTest", []any{"bark"}, nil},
		{"POST", "/api/browser/focus", M{"task_id": " t1 "}, 200, "FocusBrowserSession", []any{"t1"}, []string{"browser", "sessions", "state"}},
		{"POST", "/api/browser/stop", M{"task_id": "t1"}, 200, "StopTask", []any{"t1"}, []string{"browser", "sessions", "state"}},
		{"POST", "/api/purge", M{"include_cards": 1.0}, 200, "PurgeAll", []any{true, false}, nil},
		{"PUT", "/api/presets/p1", M{}, 200, "UpdatePreset", []any{"p1", M{}}, []string{"preset", "presets", "state"}},
		{"PUT", "/api/cards/c1", M{}, 200, "CardsListCards", nil, []string{"card", "cards"}},
		{"PUT", "/api/settings/solver", M{"model": "x"}, 200, "Publish", []any{"state"}, []string{"solver"}},
		{"PUT", "/api/settings/solver", M{"model": "bad"}, 400, "", nil, nil},
		{"PUT", "/api/proxy-pool/nodes/n1", M{"x": 1.0}, 200, "PoolSnapshot", nil, []string{"pool"}},
		{"PUT", "/api/tasks/a/b", M{}, 404, "", nil, nil},
		{"DELETE", "/api/presets/p1", nil, 200, "ListPresets", nil, []string{"ok", "presets", "state"}},
		{"DELETE", "/api/proxies/x1", nil, 200, "ListProxies", nil, []string{"ok", "proxies"}},
		{"DELETE", "/api/proxy-pool/subscriptions/s1", nil, 200, "PoolSnapshot", nil, []string{"removed_nodes", "pool"}},
		{"DELETE", "/api/cards/", nil, 404, "", nil, nil},
	}
	for _, c := range cases {
		r := p.authed(c.method, c.path, cookie, c.body)
		if r.status != c.status {
			t.Fatalf("%s %s: status %d want %d (%s)", c.method, c.path, r.status, c.status, r.body)
		}
		if c.call != "" && c.args != nil {
			got := p.eng.argsOf(c.call)
			if fmt.Sprint(got) != fmt.Sprint(c.args) {
				t.Fatalf("%s %s: %s args %#v want %#v", c.method, c.path, c.call, got, c.args)
			}
		}
		if len(c.keys) > 0 {
			m := r.json(t)
			for _, k := range c.keys {
				if _, ok := m[k]; !ok {
					t.Fatalf("%s %s: missing %q in %s", c.method, c.path, k, r.body)
				}
			}
		}
	}
	// POST /api/proxy-pool/test with ids=[] passes an empty list, not None.
	p.authed("POST", "/api/proxy-pool/test", cookie, M{"ids": []any{}})
	if ids := p.eng.argsOf("PoolTestNodes")[0].([]string); ids == nil || len(ids) != 0 {
		t.Fatalf("empty ids: %#v", ids)
	}
}

func TestDisabledCollaborators(t *testing.T) {
	p := newPanel(t, panelOpts{noBrowser: true})
	p.eng.pool, p.eng.hub = false, false
	cookie, _ := p.login(nil)
	cases := []struct{ method, path, msg string }{
		{"GET", "/api/proxy-pool", "proxy pool is not enabled"},
		{"POST", "/api/proxy-pool/import", "proxy pool is not enabled"},
		{"GET", "/api/settings/notify", "notifications are not enabled"},
		{"GET", "/api/settings/solver", "the browser is disabled, so there is no captcha solver"},
		{"POST", "/api/browser/stop", "browser not enabled"},
	}
	for _, c := range cases {
		r := p.authed(c.method, c.path, cookie, M{})
		if r.status != 400 || r.json(t)["error"] != c.msg {
			t.Fatalf("%s %s: %d %s", c.method, c.path, r.status, r.body)
		}
	}
	r := p.authed("GET", "/api/browser", cookie, nil)
	if string(r.body) != `{"browser": null, "sessions": []}` {
		t.Fatalf("browser disabled: %s", r.body)
	}
	if r := p.authed("GET", "/api/browser/screenshot", cookie, nil); r.status != 404 || r.json(t)["error"] != "browser not enabled" {
		t.Fatalf("screenshot: %d %s", r.status, r.body)
	}
	if r := p.authed("GET", "/api/browser/debug/inspect", cookie, nil); r.status != 404 {
		t.Fatalf("inspect: %d", r.status)
	}
	p.eng.pool, p.eng.runner = true, false
	if r := p.authed("GET", "/api/proxy-pool/log", cookie, nil); r.json(t)["log"] != "" {
		t.Fatalf("no runner log: %s", r.body)
	}
	if r := p.authed("POST", "/api/proxy-pool/restart", cookie, nil); r.json(t)["error"] != "sing-box binary not found" {
		t.Fatalf("no runner restart: %s", r.body)
	}
}

type poolErr struct{ msg string }

func (e *poolErr) Error() string { return e.msg }

type poolNotFound struct{ msg string }

func (e *poolNotFound) Error() string { return e.msg }

type displayErr struct{}

func (displayErr) Error() string { return "Xvnc did not come up" }
func (displayErr) RuntimeError() {}

func TestErrorMapping(t *testing.T) {
	RegisterBadRequestError(ErrorOf[*poolErr]())
	RegisterNotFoundError(ErrorOf[*poolNotFound]())
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	cases := []struct {
		err    error
		status int
		msg    string
	}{
		{&engine.ValidationError{Msg: "bad field"}, 400, "bad field"},
		{&privacy.ProhibitedDataError{Msg: "no PAN"}, 400, "no PAN"},
		{&poolErr{"pool says no"}, 400, "pool says no"},
		{fmt.Errorf("wrapped: %w", &engine.NotFoundError{Msg: "task not found: t1"}), 404, "wrapped: task not found: t1"},
		{&engine.NotFoundError{Msg: "task not found: t1"}, 404, "task not found: t1"},
		{&poolNotFound{"subscription not found: s"}, 404, "subscription not found: s"},
		{&engine.ConflictError{Msg: "busy"}, 409, "busy"},
		{&engine.RuntimeError{Msg: "browser down"}, 502, "browser down"},
		{displayErr{}, 502, "Xvnc did not come up"},
		{&fakeSolverErr{"bad key"}, 400, "bad key"},
		{fmt.Errorf("secret detail 4111111111111111"), 500, "internal server error"},
	}
	for _, c := range cases {
		p.eng.errs["GetTask"] = c.err
		r := p.authed("GET", "/api/tasks/t1", cookie, nil)
		if r.status != c.status || r.json(t)["error"] != c.msg {
			t.Fatalf("%T: %d %s", c.err, r.status, r.body)
		}
	}
	delete(p.eng.errs, "GetTask")
	p.eng.panic = "ListTasks"
	if r := p.authed("GET", "/api/tasks", cookie, nil); r.status != 500 || r.json(t)["error"] != "internal server error" {
		t.Fatalf("panic: %d %s", r.status, r.body)
	}
	p.eng.panic = ""
	// /api/browser/stop falls back to browser.stop on NotFoundError.
	p.eng.errs["StopTask"] = &engine.NotFoundError{Msg: "task not found: z"}
	if r := p.authed("POST", "/api/browser/stop", cookie, M{"task_id": "z"}); r.status != 200 || len(p.br.stopped) != 1 || p.br.stopped[0] != "z" {
		t.Fatalf("browser stop fallback: %d %v", r.status, p.br.stopped)
	}
}

func TestReadJSONValidation(t *testing.T) {
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	cases := []struct {
		body string
		msg  string
	}{
		{"{not json", "body must be valid JSON"},
		{"[1,2]", "body must be a JSON object"},
		{"\xff\xfe", "body must be valid JSON"},
		{strings.Repeat(" ", MaxBodyBytes+1), "request body too large"},
	}
	for _, c := range cases {
		r := p.authed("POST", "/api/tasks", cookie, c.body)
		if r.status != 400 || r.json(t)["error"] != c.msg {
			t.Fatalf("%q: %d %s", c.body[:min(10, len(c.body))], r.status, r.body)
		}
	}
	// Whitespace-only and empty bodies are {}.
	if r := p.authed("POST", "/api/tasks", cookie, "  \n"); r.status != 201 {
		t.Fatalf("blank body: %d", r.status)
	}
	if fmt.Sprint(p.eng.argsOf("CreateTask")) != "[map[]]" {
		t.Fatalf("blank body args: %v", p.eng.argsOf("CreateTask"))
	}
}

// ------------------------------------------------------------------ screenshots & static

func TestRunScreenshots(t *testing.T) {
	dir := t.TempDir()
	shotDir := filepath.Join(dir, "screenshots", "t1", "r1")
	if err := os.MkdirAll(shotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\nxx")
	_ = os.WriteFile(filepath.Join(shotDir, "01.png"), png, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "secret.png"), png, 0o600)
	_ = os.Symlink(filepath.Join(dir, "secret.png"), filepath.Join(shotDir, "link.png"))
	p := newPanel(t, panelOpts{dataDir: dir})
	cookie, _ := p.login(nil)
	r := p.authed("GET", "/api/screenshots/t1/r1/01.png", cookie, nil)
	if r.status != 200 || !bytes.Equal(r.body, png) || r.header.Get("Content-Type") != "image/png" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("shot: %d %v", r.status, r.header)
	}
	for path, want := range map[string]int{
		"/api/screenshots/../../etc/passwd":  400,
		"/api/screenshots/t1/r1/..":          400,
		"/api/screenshots/t1/r1/a..b":        400,
		"/api/screenshots/t1//01.png":        400,
		"/api/screenshots/t1/r1/%2e%2e":      400,
		"/api/screenshots/t1/r1/missing.png": 404,
		"/api/screenshots/t1/r1/link.png":    400,
	} {
		if r := p.authed("GET", path, cookie, nil); r.status != want {
			t.Fatalf("%s: %d want %d", path, r.status, want)
		}
	}
	// Live browser screenshot.
	p.br.shot = png
	if r := p.authed("GET", "/api/browser/screenshot?task_id=t1", cookie, nil); r.status != 200 || r.header.Get("Content-Type") != "image/png" {
		t.Fatalf("live shot: %d", r.status)
	}
	p.br.shot = nil
	if r := p.authed("GET", "/api/browser/screenshot", cookie, nil); r.status != 404 || r.json(t)["error"] != "no screenshot available yet" {
		t.Fatalf("no shot: %d", r.status)
	}
}

func TestStaticSPA(t *testing.T) {
	dist := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dist, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(dist, "index.html"), []byte("<html>spa</html>"), 0o644)
	_ = os.WriteFile(filepath.Join(dist, "assets", "app-abc.js"), []byte("js"), 0o644)
	_ = os.WriteFile(filepath.Join(dist, "favicon.svg"), []byte("<svg/>"), 0o644)
	_ = os.WriteFile(filepath.Join(dist, "notes.txt"), []byte("t"), 0o644)
	outside := filepath.Join(filepath.Dir(dist), "outside-secret.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o644)
	t.Cleanup(func() { os.Remove(outside) })
	p := newPanel(t, panelOpts{})
	p.srv.SetWebDist(dist)
	cases := []struct{ path, body, ctype, cache string }{
		{"/", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
		{"/tasks/123", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
		{"/index.html", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
		{"/assets/app-abc.js", "js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/favicon.svg", "<svg/>", "image/svg+xml", "no-cache"},
		{"/notes.txt", "t", "text/plain; charset=utf-8", "no-cache"},
		{"/../outside-secret.txt", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
		{"/%2e%2e/outside-secret.txt", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
		{"/assets/missing.js", "<html>spa</html>", "text/html; charset=utf-8", "no-cache"},
	}
	for _, c := range cases {
		r := p.raw("GET", c.path, nil, nil)
		if r.status != 200 || string(r.body) != c.body || r.header.Get("Content-Type") != c.ctype || r.header.Get("Cache-Control") != c.cache {
			t.Fatalf("%s: %d %q %q %q", c.path, r.status, r.body, r.header.Get("Content-Type"), r.header.Get("Cache-Control"))
		}
		if r.header.Get("Content-Security-Policy") != cspDefault {
			t.Fatalf("%s: csp %q", c.path, r.header.Get("Content-Security-Policy"))
		}
	}
	// Missing dist -> 404 JSON.
	p.srv.SetWebDist(filepath.Join(dist, "nope"))
	if r := p.raw("GET", "/", nil, nil); r.status != 404 {
		t.Fatalf("no dist: %d", r.status)
	}
}

func TestWebDistEnvOverride(t *testing.T) {
	t.Setenv("SELFHOST_WEB_DIST", "/some/where")
	if WebDistDir() != "/some/where" {
		t.Fatal(WebDistDir())
	}
}

// ------------------------------------------------------------------ SSE

func TestSSEStream(t *testing.T) {
	old := SSEKeepalive
	SSEKeepalive = 150 * time.Millisecond
	t.Cleanup(func() { SSEKeepalive = old })
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "GET /api/stream HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\n\r\n", p.addr, cookie)
	br := bufio.NewReader(conn)
	r, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" ||
		r.Header.Get("Cache-Control") != "no-cache" || r.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("sse headers: %d %v", r.StatusCode, r.Header)
	}
	body := bufio.NewReader(r.Body)
	readBlock := func() string {
		var sb strings.Builder
		for {
			line, err := body.ReadString('\n')
			if err != nil {
				t.Fatalf("read: %v (%q)", err, sb.String())
			}
			if line == "\n" {
				return sb.String()
			}
			sb.WriteString(line)
		}
	}
	if b := readBlock(); b != ": connected\n" {
		t.Fatalf("first: %q", b)
	}
	if b := readBlock(); b != ": ping\n" {
		t.Fatalf("ping: %q", b)
	}
	p.eng.bus.Publish("state", M{"a": "é<"})
	if b := readBlock(); b != "event: state\ndata: {\"a\": \"é<\"}\n" {
		t.Fatalf("event: %q", b)
	}
	// close_streams ends the stream.
	p.srv.CloseStreams()
	for {
		if _, err := body.ReadString('\n'); err != nil {
			break
		}
	}
}

func TestSSEClientLimit(t *testing.T) {
	p := newPanel(t, panelOpts{})
	cookie, _ := p.login(nil)
	p.srv.sseActive = MaxSSEClients
	if r := p.authed("GET", "/api/stream", cookie, nil); r.status != 429 || r.json(t)["error"] != "too many active event streams" {
		t.Fatalf("limit: %d %s", r.status, r.body)
	}
}

// ------------------------------------------------------------------ helpers

func TestPyJSONAndHelpers(t *testing.T) {
	b, _ := pyJSON(M{"a": []any{1, "x:y, z"}, "b": " <>&"})
	if string(b) != "{\"a\": [1, \"x:y, z\"], \"b\": \" <>&\"}" {
		t.Fatalf("%s", b)
	}
	if p, q := requestPathQuery("/api/tasks/abc;x?y=1#f"); p != "/api/tasks/abc" || q != "y=1" {
		t.Fatalf("%q %q", p, q)
	}
	if p, _ := requestPathQuery("/novnc/%2e%2e/x"); p != "/novnc/%2e%2e/x" {
		t.Fatalf("raw path lost: %q", p)
	}
	if pyUnquote("%2e%2E/%zz%E4%BD%A0") != "../%zz你" {
		t.Fatal(pyUnquote("%2e%2E/%zz%E4%BD%A0"))
	}
	if parseQSFirst("task_id=&task_id=a+b&x=1", "task_id") != "a b" {
		t.Fatal("parse_qs")
	}
	if pyStr(2.0) != "2" || pyStr(true) != "True" || pyStr(1.5) != "1.5" {
		t.Fatal("pyStr")
	}
}
