package browser

// Ports of tests/test_net_errors.py, test_cloakbrowser_kernel.py, test_display_backend.py,
// test_display_lifecycle.py (manager parts), test_human_and_stealth.py (session parts),
// test_run_fixes.py (payment parts) and the debug goto SSRF checks in test_security.py.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

// ------------------------------------------------------------------ net_errors

func TestParseCybersource481FromHTTP200HTML(t *testing.T) {
	u := "https://secureacceptance.cybersource.com/silent/pay?token=supersecret"
	html := `<form><input type="hidden" name="decision" value="REVIEW"/>` +
		`<input type="hidden" name="reason_code" value="481"/>` +
		`<input type="hidden" name="message" value="Decision Manager review for alice@example.com"/></form>`
	if !ShouldInspectResponse(u, 200, "text/html") {
		t.Fatal("should inspect")
	}
	e := ParseNetworkError(u, 200, "text/html", html, "stage3_payment")
	if e == nil || e["code"] != "481" || e["category"] != "payment_risk" || e["http_status"] != 200 {
		t.Fatal(e)
	}
	if strings.Contains(e["endpoint"].(string), "supersecret") || strings.Contains(e["message"].(string), "alice@example.com") {
		t.Fatal("not redacted", e)
	}
}

func TestParseOCICSDM000AndABCJSONErrors(t *testing.T) {
	c := ParseNetworkError("https://signup.oraclecloud.com/api/v1/payment/verify", 400, "application/json",
		`{"errorCode": "CSDM000", "message": "Card verification rejected by risk engine"}`, "stage3_payment")
	if c == nil || c["code"] != "CSDM000" || c["category"] != "risk_block" {
		t.Fatal(c)
	}
	a := ParseNetworkError("https://signup.oraclecloud.com/api/v1/tenants/create", 400, "application/json",
		`{"code": "ABC", "message": "Transaction cannot be completed"}`, "stage3_submit")
	if a == nil || a["code"] != "ABC" || a["category"] != "signup_reject" {
		t.Fatal(a)
	}
}

func TestIgnoreStaticAssetsAndCybersourceAccept100(t *testing.T) {
	if ShouldInspectResponse("https://signup.oraclecloud.com/static/app.js", 200, "application/javascript") ||
		ShouldInspectResponse("https://imgs.hcaptcha.com/tile.jpg", 200, "image/jpeg") {
		t.Fatal("static inspected")
	}
	if ok := ParseNetworkError("https://secureacceptance.cybersource.com/silent/pay", 200, "application/json",
		`{"decision": "ACCEPT", "reason_code": "100", "message": "Request was processed successfully."}`, "stage3_payment"); ok != nil {
		t.Fatal(ok)
	}
}

func TestIgnoreBenignStatesCountryNotSupported(t *testing.T) {
	u := "https://signup-api.oraclecloud.com/20200828/states?countryId=SG"
	if b := ParseNetworkError(u, 400, "application/json", `{"message": "CountryId is not supported.", "code": 400}`, "stage2_account"); b != nil {
		t.Fatal(b)
	}
	r := ParseNetworkError(u, 403, "application/json", `{"message": "Access denied"}`, "stage2_account")
	if r == nil || r["http_status"] != 403 {
		t.Fatal(r)
	}
}

func TestParseUCOMaximumTriesAsAttemptLimit(t *testing.T) {
	e := ParseNetworkError("https://shop.oracle.com/ords/osp/checkout/v1/headers/1/secure-acceptance", 429,
		"application/json", `{"message":"UCO_MAXIMUM_TRIES_ERROR_MSG"}`, "")
	if e == nil || e["code"] != "UCO_MAXIMUM_TRIES" || e["category"] != "attempt_limit" {
		t.Fatal(e)
	}
}

func TestRedactTextCardsEmailsPhones(t *testing.T) {
	got := privacy.RedactText("card 4111 1111 1111 1111 for bob@example.com call +1 406 208 0550, ref 1234567890123")
	for _, bad := range []string{"4111 1111", "bob@example.com", "406 208"} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q leaked: %s", bad, got)
		}
	}
	if !strings.Contains(got, "[REDACTED_CARD]") || !strings.Contains(got, "bo***@example.com") || !strings.Contains(got, "1234567890123") {
		t.Fatal(got)
	}
}

// ------------------------------------------------------------------ SSRF goto

func TestDebugGotoRejectsLocalAndPrivateTargets(t *testing.T) {
	orig := lookupHost
	defer func() { lookupHost = orig }()
	lookupHost = func(string) ([]string, error) { return nil, errors.New("offline") }
	for _, bad := range []string{
		"http://127.0.0.1:8317/v1/models", "http://127.1:8098/", "http://2130706433:8098/", "http://0x7f000001:8098/",
		"http://2852039166/latest/meta-data/", "http://localhost:8096/api/messages", "http://localhost.:8098/",
		"http://sub.localhost:8098/", "http://mailhub:8096/api/messages", "http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin", "http://192.168.1.1/", "http://host.docker.internal:8096/", "http://gateway.docker.internal/",
		"file:///etc/passwd", "https://example.com/\r\nX: 1",
	} {
		if _, err := ValidateDebugGotoURL(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if u, err := ValidateDebugGotoURL("https://signup.oraclecloud.com/"); err != nil || u != "https://signup.oraclecloud.com/" {
		t.Fatal(u, err)
	}
	lookupHost = func(string) ([]string, error) { return []string{"10.1.2.3"}, nil }
	if _, err := ValidateDebugGotoURL("https://internal.example.com/"); err == nil {
		t.Fatal("private resolution accepted")
	}
	lookupHost = func(string) ([]string, error) { return []string{"198.18.0.5"}, nil }
	if _, err := ValidateDebugGotoURL("https://faked.example.com/"); err != nil {
		t.Fatal("fake-ip pool rejected", err)
	}
}

// ------------------------------------------------------------------ cloakbrowser

func TestCloakBrowserLaunchOptionsAndSHAParsing(t *testing.T) {
	args, ignore, seed := CloakBrowserLaunchOptions(42424)
	if seed != 42424 || !inList("--fingerprint=42424", args) || !inList("--enable-automation", ignore) || !inList("--enable-unsafe-swiftshader", ignore) {
		t.Fatal(args, ignore)
	}
	plat := false
	for _, a := range args {
		plat = plat || strings.HasPrefix(a, "--fingerprint-platform=")
	}
	if !plat {
		t.Fatal("no platform arg")
	}
	sample := "version=146.0.7680.177.5\n4a12bcde95fa1bb1beef2b41ab5e5c27c36be78e3be3d0dac8c64d705216670e  cloakbrowser-linux-x64.tar.gz\n"
	if parseSHA256Sums(sample, "cloakbrowser-linux-x64.tar.gz") != "4a12bcde95fa1bb1beef2b41ab5e5c27c36be78e3be3d0dac8c64d705216670e" ||
		parseSHA256Sums(sample, "missing.tar.gz") != "" {
		t.Fatal("sha parse")
	}
}

func TestCloakBrowserLaunchOptionsWebRTCAndPlatformOverride(t *testing.T) {
	t.Setenv("SELFHOST_FINGERPRINT_PLATFORM", "linux")
	args, ignore, seed := CloakBrowserLaunchOptions(12345)
	for _, want := range []string{"--fingerprint=12345", "--fingerprint-platform=linux", "--webrtc-ip-handling-policy=disable_non_proxied_udp", "--force-webrtc-ip-handling-policy"} {
		if !inList(want, args) {
			t.Fatal(want)
		}
	}
	if seed != 12345 || !inList("--enable-automation", ignore) {
		t.Fatal(ignore)
	}
}

func tarGz(t *testing.T, name string, data []byte, mode int64) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: mode, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(data)
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestSafeExtractRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "evil.tar.gz")
	_ = os.WriteFile(bad, tarGz(t, "../escape.txt", []byte("pwn"), 0o644), 0o644)
	out := filepath.Join(dir, "out")
	_ = os.Mkdir(out, 0o755)
	if err := safeExtractTarGz(bad, out); err == nil || !strings.Contains(err.Error(), "Unsafe tar member path") {
		t.Fatal(err)
	}
}

func TestEnsureCloakBrowserBinaryDownloadsVerifiesAndCaches(t *testing.T) {
	t.Setenv("SELFHOST_CLOAKBROWSER_PATH", "")
	origPlat, origGet, origDl := detectPlatformTag, httpGetBytes, httpDownloadFile
	defer func() { detectPlatformTag, httpGetBytes, httpDownloadFile = origPlat, origGet, origDl }()
	detectPlatformTag = func() string { return "linux-x64" }
	tgz := tarGz(t, "chrome", []byte("#!/bin/sh\necho Chromium 146\n"), 0o755)
	sum := sha256.Sum256(tgz)
	digest := hex.EncodeToString(sum[:])
	httpGetBytes = func(string, time.Duration) ([]byte, error) {
		return []byte(digest + "  cloakbrowser-linux-x64.tar.gz\n"), nil
	}
	httpDownloadFile = func(_ string, dest string, _ time.Duration) (string, error) {
		return digest, os.WriteFile(dest, tgz, 0o644)
	}
	dir := t.TempDir()
	p1 := EnsureCloakBrowserBinary(dir, CloakOptions{Tag: "chromium-v146.0.7680.177.5"})
	if p1 == "" || filepath.Base(p1) != "chrome" || !isFile(p1) {
		t.Fatal(p1)
	}
	httpDownloadFile = func(string, string, time.Duration) (string, error) { panic("should be cached") }
	if p2 := EnsureCloakBrowserBinary(dir, CloakOptions{Tag: "chromium-v146.0.7680.177.5"}); p2 != p1 {
		t.Fatal(p2)
	}
}

// ------------------------------------------------------------------ display backend

func TestPoolPrefersXvncWhenInstalled(t *testing.T) {
	orig := lookPath
	defer func() { lookPath = orig }()
	installed := map[string]bool{}
	lookPath = func(n string) (string, error) {
		if installed[n] {
			return "/usr/bin/" + n, nil
		}
		return "", errors.New("missing")
	}
	installed = map[string]bool{"Xvnc": true, "Xvfb": true, "x11vnc": true}
	if NewXDisplayPool(t.TempDir(), "", "").Backend != "xvnc" || !DisplayPoolAvailable() {
		t.Fatal("xvnc")
	}
	installed = map[string]bool{"Xvfb": true, "x11vnc": true}
	if NewXDisplayPool(t.TempDir(), "", "").Backend != "x11vnc" || !DisplayPoolAvailable() {
		t.Fatal("x11vnc")
	}
	installed = map[string]bool{"Xvfb": true}
	if DisplayPoolAvailable() {
		t.Fatal("available without x11vnc")
	}
}

func TestXvncCommandServesVNCOnlyOnAPrivateUnixSocket(t *testing.T) {
	dir := t.TempDir()
	pool := NewXDisplayPool(dir, "1366x768x24", "xvnc")
	sock := filepath.Join(dir, "vnc-12.sock")
	cmd := pool.XvncCommand(12, sock)
	joined := strings.Join(cmd, " ")
	if cmd[0] != "Xvnc" || cmd[1] != ":12" {
		t.Fatal(cmd)
	}
	for _, want := range []string{"-geometry 1366x768 -depth 24", "-rfbunixpath " + sock + " -rfbunixmode 0600", "-rfbport -1",
		"-nolisten tcp -nolisten local", "-SecurityTypes None"} {
		if !strings.Contains(joined, want) {
			t.Fatal(want)
		}
	}
	if !inList("-AlwaysShared", cmd) || !inList("-AcceptSetDesktopSize=0", cmd) {
		t.Fatal(cmd)
	}
}

func TestX11vncFlagsKeepPollingTightAndSkipWMProbes(t *testing.T) {
	for _, f := range []string{"-forever", "-shared", "-nopw", "-xkb", "-nonap", "-nowf", "-noscr", "-noxrecord"} {
		if !inList(f, X11VNCFlags) {
			t.Fatal(f)
		}
	}
	idx := func(f string) int {
		for i, x := range X11VNCFlags {
			if x == f {
				return i
			}
		}
		return -1
	}
	if X11VNCFlags[idx("-defer")+1] != "10" || X11VNCFlags[idx("-wait")+1] != "10" {
		t.Fatal("defer/wait")
	}
}

func TestEnsureVNCOnXvncNeedsOnlyTheSocket(t *testing.T) {
	dir := t.TempDir()
	pool := NewXDisplayPool(dir, "", "xvnc")
	sock := filepath.Join(dir, "vnc-30.sock")
	alive := &proc{done: make(chan struct{})}
	d := &VirtualDisplay{Owner: "t1", Number: 30, Socket: sock, xvfb: alive}
	pool.displays["t1"] = d
	if pool.EnsureVNC("t1") != nil {
		t.Fatal("no socket yet")
	}
	_ = os.WriteFile(sock, nil, 0o600)
	if pool.EnsureVNC("t1") != Display(d) || d.x11vnc != nil {
		t.Fatal("socket present")
	}
}

// ------------------------------------------------------------------ display lifecycle

type fakeDisplay struct {
	name, sock string
	mu         sync.Mutex
	last       time.Time
}

func (d *fakeDisplay) Name() string      { return d.name }
func (d *fakeDisplay) VNCSocket() string { return d.sock }
func (d *fakeDisplay) NoteInput()        { d.mu.Lock(); d.last = time.Now(); d.mu.Unlock() }
func (d *fakeDisplay) LastInputAt() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last
}

type fakePool struct {
	mu       sync.Mutex
	live     map[string]*fakeDisplay
	released []*fakeDisplay
	gone     chan struct{}
	goneOnce sync.Once
	n        int
}

func newFakePool() *fakePool {
	return &fakePool{live: map[string]*fakeDisplay{}, gone: make(chan struct{}), n: 200}
}

func (p *fakePool) Acquire(owner string) (Display, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	d := &fakeDisplay{name: ":" + itoa(p.n), sock: "/nonexistent/vnc-" + itoa(p.n) + ".sock"}
	p.live[owner] = d
	return d, nil
}
func (p *fakePool) Release(owner string, expected Display) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.live[owner]
	if d == nil || (expected != nil && Display(d) != expected) {
		return false
	}
	delete(p.live, owner)
	p.released = append(p.released, d)
	p.goneOnce.Do(func() { close(p.gone) })
	return true
}
func (p *fakePool) EnsureVNC(owner string) Display {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d := p.live[owner]; d != nil {
		return d
	}
	return nil
}
func (p *fakePool) CloseAll() {
	p.mu.Lock()
	owners := []string{}
	for o := range p.live {
		owners = append(owners, o)
	}
	p.mu.Unlock()
	for _, o := range owners {
		p.Release(o, nil)
	}
}
func (p *fakePool) liveCount() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.live) }

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func lifecycleManager(t *testing.T, pool *fakePool, l Launcher, idle int) *Manager {
	o := DefaultManagerOptions()
	o.NovncURL = "/novnc/vnc.html?autoconnect=1&path=novnc/websockify/{task}"
	o.ScreenshotsDir = filepath.Join(t.TempDir(), "shots")
	o.Mail = fakeMail{}
	o.Launcher = l
	o.WaitScale = 0.005
	o.DisplayPool = pool
	if idle > 0 {
		o.OperatorIdleSeconds = idle
	}
	return NewManager(o)
}

func startA(t *testing.T, m *Manager) {
	if _, err := m.Start(browserapi.StartRequest{TaskID: "taskA", Profile: sampleProfile, Card: sampleCard, Options: opts(false), RunID: "r1", UseDefaultProxy: true}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionRunsOnItsOwnDisplayAndReleasesItOnStop(t *testing.T) {
	pool := newFakePool()
	l := singlePage(domtest.NewFakePage("declined"))
	m := lifecycleManager(t, pool, l, 0)
	startA(t, m)
	if !waitFor(t, 10*time.Second, func() bool { return m.Snapshot("taskA").Status == "awaiting_human" }) {
		t.Fatal(m.Snapshot("taskA").Status)
	}
	pool.mu.Lock()
	d := pool.live["taskA"]
	pool.mu.Unlock()
	if l.launches[0].Env["DISPLAY"] != d.name {
		t.Fatal("DISPLAY not passed")
	}
	snap := m.Snapshot("taskA")
	if snap.Display != d.name || !strings.HasSuffix(snap.NovncURL, "path=novnc/websockify/taskA") {
		t.Fatal(snap.Display, snap.NovncURL)
	}
	if v, err := m.VNCSocket("taskA"); err != nil || v == nil || v.Socket != d.sock {
		t.Fatal("vnc socket")
	}
	_, _ = m.Stop("taskA")
	if len(pool.released) != 1 || pool.released[0] != d || pool.liveCount() != 0 {
		t.Fatal("display not released")
	}
	if v, _ := m.VNCSocket("taskA"); v != nil {
		t.Fatal("still has vnc")
	}
}

func TestForgottenBlockerIsReleasedAfterOperatorIdleTimeout(t *testing.T) {
	pool := newFakePool()
	m := lifecycleManager(t, pool, singlePage(domtest.NewFakePage("declined")), 1)
	startA(t, m)
	waitFor(t, 10*time.Second, func() bool { return m.Snapshot("taskA").Status == "awaiting_human" })
	if !waitFor(t, 5*time.Second, func() bool { return m.Snapshot("taskA").Status == "stopped" }) {
		t.Fatal("not released")
	}
	if !strings.Contains(m.Snapshot("taskA").Detail, "without operator activity") {
		t.Fatal(m.Snapshot("taskA").Detail)
	}
	if !waitFor(t, 3*time.Second, func() bool { return !m.HasSession("taskA") }) || pool.liveCount() != 0 {
		t.Fatal("still holds the session")
	}
}

func TestVNCInputKeepsAWaitingSessionAlive(t *testing.T) {
	pool := newFakePool()
	m := lifecycleManager(t, pool, singlePage(domtest.NewFakePage("declined")), 1)
	startA(t, m)
	waitFor(t, 10*time.Second, func() bool { return m.Snapshot("taskA").Status == "awaiting_human" })
	for range 8 { // 2 s of input, twice the idle limit
		if v, _ := m.VNCSocket("taskA"); v != nil {
			v.NoteInput()
		}
		time.Sleep(250 * time.Millisecond)
	}
	if m.Snapshot("taskA").Status != "awaiting_human" {
		t.Fatal(m.Snapshot("taskA").Status)
	}
	_, _ = m.Stop("taskA")
}

func TestStopOfAStuckSessionTearsDownItsDisplayToUnblockIt(t *testing.T) {
	pool := newFakePool()
	l := &fakeLauncher{pageFor: func(LaunchOptions) dom.Page { return domtest.NewFakePage("") }, hang: pool.gone}
	m := lifecycleManager(t, pool, l, 0)
	startA(t, m)
	waitFor(t, 5*time.Second, func() bool { return l.launchCount() == 1 })
	started := time.Now()
	snap, _ := m.Stop("taskA")
	if time.Since(started) > 5*time.Second || snap.Status != "stopped" || m.HasSession("taskA") {
		t.Fatal(snap.Status, time.Since(started))
	}
	if pool.liveCount() != 0 || len(pool.released) != 1 {
		t.Fatal("display not torn down")
	}
}

type stubSession struct {
	tid, st, upd string
	isAlive      bool
	stopReq      bool
	stopped      bool
}

func (s *stubSession) id() string          { return s.tid }
func (s *stubSession) status() string      { return s.st }
func (s *stubSession) updatedAt() string   { return s.upd }
func (s *stubSession) alive() bool         { return s.isAlive }
func (s *stubSession) stopRequested() bool { return s.stopReq }
func (s *stubSession) stop() browserapi.State {
	s.stopped = true
	s.isAlive = false
	return browserapi.State{}
}
func (s *stubSession) snapshot() browserapi.State {
	return browserapi.State{TaskID: s.tid, Status: s.st}
}

func addStub(m *Manager, s *stubSession) {
	m.byID[s.tid] = s
	m.order = append(m.order, s.tid)
}

func TestKeptAliveBrowsersAreClosedOldestFirstToMakeRoom(t *testing.T) {
	o := DefaultManagerOptions()
	o.MaxConcurrent = 2
	m := NewManager(o)
	old := &stubSession{tid: "old", st: "completed", isAlive: true, upd: "2026-01-01T00:00:00Z"}
	nw := &stubSession{tid: "new", st: "completed", isAlive: true, upd: "2026-01-02T00:00:00Z"}
	busy := &stubSession{tid: "busy", st: "running", isAlive: true}
	addStub(m, old)
	addStub(m, nw)
	addStub(m, busy)
	if err := m.reserveSlot("next"); err != nil {
		t.Fatal(err)
	}
	if !old.stopped || !nw.stopped || busy.stopped {
		t.Fatal(old.stopped, nw.stopped, busy.stopped)
	}
}

func TestStoppedSessionWhoseThreadIsStillExitingKeepsItsSlot(t *testing.T) {
	o := DefaultManagerOptions()
	o.MaxConcurrent = 1
	m := NewManager(o)
	stuck := &stubSession{tid: "stuck", st: "stopped", isAlive: true, stopReq: true}
	addStub(m, stuck)
	if err := m.reserveSlot("next"); err == nil || !strings.Contains(err.Error(), "maximum concurrent") {
		t.Fatal(err)
	}
	stuck.isAlive = false
	if err := m.reserveSlot("next"); err != nil {
		t.Fatal(err)
	}
}

// ------------------------------------------------------------------ stealth context / timezone

func TestBrowserContextOmitsHardcodedUAUsesNoViewportWhenHeaded(t *testing.T) {
	page := domtest.NewFakePage("")
	l := singlePage(page)
	s := newTestSession(t, SessionConfig{TaskID: "stealth-ctx", Profile: map[string]string{"country": "United States", "timezone_id": "America/Los_Angeles"},
		Launcher: l, KeepAliveSeconds: -1})
	s.stopEv.Set() // stop right after the context is created
	s.driveBrowser()
	if len(l.contexts) != 1 {
		t.Fatal("no context")
	}
	c := l.contexts[0]
	if !c.NoViewport || c.ViewportWidth != 0 || c.TimezoneID != "America/Los_Angeles" {
		t.Fatal(c)
	}
	if !inList("--webrtc-ip-handling-policy=disable_non_proxied_udp", l.launches[0].Args) {
		t.Fatal(l.launches[0].Args)
	}
}

func TestBuildFingerprintAlignsToExitIPAndCaches(t *testing.T) {
	proxyTZMu.Lock()
	proxyExitCache = map[string]exitEntry{}
	proxyTZMu.Unlock()
	calls := 0
	probe := func(string, int) map[string]any {
		calls++
		return map[string]any{"ok": true, "ip": "1.2.3.4", "timezone": "Asia/Tokyo"}
	}
	mk := func(id string, prof map[string]string) *Session {
		prof["country"] = "United States"
		s, err := NewSession(SessionConfig{TaskID: id, Profile: prof,
			ProxyURL: "http://127.0.0.1:21001", ProbeExitIP: probe, WaitScale: 1})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// No explicit timezone: align to the exit IP; locale defaults give a two-value Accept-Language;
	// the WebRTC IP is the exit IP. The probe is cached across sessions (called once).
	fp := mk("fp1", map[string]string{}).buildFingerprint("United States", "en-US", "America/Denver")
	if fp.Timezone != "Asia/Tokyo" || fp.WebRTCIP != "1.2.3.4" || fp.AcceptLang != "en-US,en" {
		t.Fatal(fp)
	}
	a := mk("fp1", map[string]string{}).buildFingerprint("United States", "en-US", "America/Denver").kernelArgs()
	if !inList("--fingerprint-timezone=Asia/Tokyo", a) || !inList("--accept-lang=en-US,en", a) ||
		!inList("--fingerprint-webrtc-ip=1.2.3.4", a) || calls != 1 {
		t.Fatal(a, calls)
	}
	// An explicit task timezone wins over the exit IP.
	if mk("fp2", map[string]string{"timezone_id": "Europe/London"}).
		buildFingerprint("United States", "en-US", "America/Denver").Timezone != "Europe/London" {
		t.Fatal("explicit timezone should win")
	}
}

// ------------------------------------------------------------------ payment frames (run fixes)

func paymentPage(body string) *domtest.FakePage {
	p := domtest.NewFakePage("")
	f := domtest.NewFakeTarget("https://shop.oracle.com/paymentservice/pay")
	f.SetVisible("#ps-error-close-button", "body")
	f.BodyText = body
	p.SetFrames(p, f)
	return p
}

func TestInspectPaymentFramesDistinguishesAttemptLimitFromDecline(t *testing.T) {
	s := newTestSession(t, SessionConfig{TaskID: "pay-limit", Profile: map[string]string{}})
	if _, r := s.inspectPaymentFrames(paymentPage("You have reached the maximum number of attempts. Please contact support.")); r != PaymentAttemptLimitReason {
		t.Fatal(r)
	}
	if _, r := s.inspectPaymentFrames(paymentPage("Your card was declined")); r != "Payment card declined or rejected by CyberSource" {
		t.Fatal(r)
	}
}

func TestPaymentHintSwitchesOnAttemptLimitReason(t *testing.T) {
	if PaymentHint(PaymentAttemptLimitReason, "x") != PaymentAttemptLimitHint || PaymentHint("other", "x") != "x" {
		t.Fatal("hint")
	}
}

// ------------------------------------------------------------------ state JSON shape

func TestStateJSONShapeMatchesBrowserStateToDict(t *testing.T) {
	s := newTestSession(t, SessionConfig{TaskID: "shape", RunID: "run 1/x"})
	raw, err := json.Marshal(s.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	want := []string{"task_id", "run_id", "status", "detail", "current_stage", "completed_stages", "stage_states", "blocker",
		"network_errors", "screenshots", "log", "updated_at", "novnc_url", "display", "proxy_url", "browser_kernel", "filled_fields",
		"captcha_present", "captcha_solved", "result_summary", "error", "has_screenshot"}
	if len(m) != len(want) {
		t.Fatalf("keys %v", m)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Fatal("missing", k)
		}
	}
	if m["run_id"] != "run-1-x" || m["blocker"] != nil || m["completed_stages"] == nil {
		t.Fatal(m["run_id"], m["blocker"])
	}
	st := m["stage_states"].(map[string]any)["stage1_basic"].(map[string]any)
	for _, k := range []string{"id", "status", "attempts", "started_at", "finished_at", "duration_ms", "detail", "blocker", "last_error", "screenshot_ids", "output"} {
		if _, ok := st[k]; !ok {
			t.Fatal("stage key", k)
		}
	}
	if st["started_at"] != nil || st["status"] != "pending" {
		t.Fatal(st)
	}
	snap := s.Snapshot()
	snap.Extra = map[string]any{"focused": true}
	raw, _ = json.Marshal(snap)
	if !strings.Contains(string(raw), `"focused":true`) {
		t.Fatal("extra not serialised")
	}
}

func TestStartStageSkipsPriorStagesAndRejectsUnknown(t *testing.T) {
	s := newTestSession(t, SessionConfig{TaskID: "skip", StartStage: "stage2_address"})
	st := s.Snapshot().StageStates
	if st["stage1_basic"]["status"] != "skipped" || st["stage2_account"]["detail"] != "Skipped (started at stage2_address)" || st["stage2_address"]["status"] != "pending" {
		t.Fatal(st)
	}
	if _, err := NewSession(SessionConfig{TaskID: "bad", StartStage: "nope"}); err == nil {
		t.Fatal("unknown stage accepted")
	}
}
