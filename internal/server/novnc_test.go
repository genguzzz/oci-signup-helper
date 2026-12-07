package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func resetAssetCaches() {
	versionMu.Lock()
	versionCache = map[string]string{}
	versionMu.Unlock()
	graphMu.Lock()
	graphCache = map[string][]string{}
	graphMu.Unlock()
}

func writeTree(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"vnc.html":             "<html><head><title>x</title></head><body></body></html>",
		"app/ui.js":            "import * as Log from '../core/util/logging.js';\nimport RFB from \"../core/rfb.js\";\n",
		"core/rfb.js":          "import { a } from './util/logging.js';\nexport { b } from './util/int.js';\n",
		"core/util/logging.js": "export const a = 1;\n",
		"core/util/int.js":     "export const b = 2;\n",
		"core/unused.js":       "export const c = 3;\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ------------------------------------------------------------------ test_novnc_assets.py

func TestModuleGraphFollowsStaticImportsOnly(t *testing.T) {
	resetAssetCaches()
	root := t.TempDir()
	writeTree(t, root)
	got := append([]string{}, ModuleGraph(root, EntryModule)...)
	sort.Strings(got)
	want := []string{"app/ui.js", "core/rfb.js", "core/util/int.js", "core/util/logging.js"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v", got)
	}
}

func TestPreloadLinksGoBeforeHeadEnd(t *testing.T) {
	out := WithModulePreload([]byte("<html><head><title>x</title></head><body></body></html>"), []string{"app/ui.js", "core/rfb.js"})
	want := `<html><head><title>x</title><link rel="modulepreload" href="app/ui.js">` +
		`<link rel="modulepreload" href="core/rfb.js"></head><body></body></html>`
	if string(out) != want {
		t.Fatalf("%s", out)
	}
	if string(WithModulePreload([]byte("<p>no head</p>"), []string{"a.js"})) != "<p>no head</p>" {
		t.Fatal("no head")
	}
}

func TestVersionChangesWhenAFileChanges(t *testing.T) {
	resetAssetCaches()
	root := t.TempDir()
	writeTree(t, root)
	first := AssetVersion(root)
	if len(first) != VersionLength {
		t.Fatalf("%q", first)
	}
	resetAssetCaches()
	_ = os.WriteFile(filepath.Join(root, "core", "rfb.js"), []byte("changed and longer\n"), 0o644)
	if AssetVersion(root) == first {
		t.Fatal("version did not change")
	}
	resetAssetCaches()
	if AssetVersion(filepath.Join(root, "missing")) != "" {
		t.Fatal("missing root")
	}
}

func TestAssetVersionMatchesPythonFormula(t *testing.T) {
	resetAssetCaches()
	root := t.TempDir()
	writeTree(t, root)
	py, err := pythonAssetVersion(root)
	if err != nil {
		t.Skip("python3 unavailable:", err)
	}
	if got := AssetVersion(root); got != py {
		t.Fatalf("go %s python %s", got, py)
	}
}

func TestSplitVersionMarksOnlyCurrentVersionImmutable(t *testing.T) {
	cases := []struct {
		rel, rest string
		imm       bool
	}{
		{"abcdef012345/app/ui.js", "app/ui.js", true},
		{"0123456789ab/app/ui.js", "app/ui.js", false},
		{"app/ui.js", "app/ui.js", false},
		{"vnc.html", "vnc.html", false},
		{"ABCDEF012345/app/ui.js", "ABCDEF012345/app/ui.js", false},
	}
	for _, c := range cases {
		rest, imm := SplitVersion(c.rel, "abcdef012345")
		if rest != c.rest || imm != c.imm {
			t.Fatalf("%s: %s %v", c.rel, rest, imm)
		}
	}
}

func TestGzipOnlyTextOverThresholdWhenAccepted(t *testing.T) {
	if !ShouldGzip("text/javascript", 4096, "gzip, deflate, br") || ShouldGzip("text/javascript", 100, "gzip") ||
		ShouldGzip("image/png", 4096, "gzip") || ShouldGzip("text/css", 4096, "") || !ShouldGzip("image/svg+xml", 2048, "GZIP") {
		t.Fatal("should_gzip")
	}
}

func TestGzippedRoundTripsAndIsReused(t *testing.T) {
	body := bytes.Repeat([]byte("export const a = 1;\n"), 200)
	first := Gzipped("t/a.js\x00etag", body)
	zr, err := gzip.NewReader(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Equal(plain, body) {
		t.Fatal("round trip")
	}
	second := Gzipped("t/a.js\x00etag", []byte("ignored"))
	if &first[0] != &second[0] {
		t.Fatal("not reused")
	}
}

// ------------------------------------------------------------------ vnc_bridge

func TestAcceptKeyRFC6455(t *testing.T) {
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatal(got)
	}
}

func maskedFrame(opcode byte, payload []byte) []byte {
	mask := []byte{1, 2, 3, 4}
	var head []byte
	n := len(payload)
	switch {
	case n < 126:
		head = []byte{0x80 | opcode, 0x80 | byte(n)}
	case n < 1<<16:
		head = []byte{0x80 | opcode, 0x80 | 126, byte(n >> 8), byte(n)}
	default:
		head = []byte{0x80 | opcode, 0x80 | 127, 0, 0, 0, 0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	}
	out := append(head, mask...)
	for i, b := range payload {
		out = append(out, b^mask[i%4])
	}
	return out
}

func TestFrameCodec(t *testing.T) {
	for _, n := range []int{0, 5, 125, 126, 300, 70000} {
		payload := bytes.Repeat([]byte{0xAB}, n)
		op, got, err := ReadFrame(bytes.NewReader(maskedFrame(OpBinary, payload)))
		if err != nil || op != OpBinary || !bytes.Equal(got, payload) {
			t.Fatalf("n=%d: %v", n, err)
		}
		enc := EncodeFrame(OpBinary, payload)
		if enc[0] != 0x82 {
			t.Fatalf("head %x", enc[0])
		}
		switch {
		case n < 126:
			if int(enc[1]) != n || len(enc) != 2+n {
				t.Fatalf("short n=%d", n)
			}
		case n < 1<<16:
			if enc[1] != 126 || len(enc) != 4+n {
				t.Fatalf("mid n=%d", n)
			}
		default:
			if enc[1] != 127 || len(enc) != 10+n {
				t.Fatalf("long n=%d", n)
			}
		}
	}
	// Unmasked client frame and oversize frames are protocol violations.
	if _, _, err := ReadFrame(bytes.NewReader(EncodeFrame(OpBinary, []byte("x")))); err == nil {
		t.Fatal("unmasked accepted")
	}
	big := []byte{0x82, 0x80 | 127, 0, 0, 0, 0, 0, 0x20, 0, 0}
	if _, _, err := ReadFrame(bytes.NewReader(big)); err == nil {
		t.Fatal("oversize accepted")
	}
	if _, _, err := ReadFrame(bytes.NewReader([]byte{0x82})); err == nil {
		t.Fatal("short accepted")
	}
}

// ------------------------------------------------------------------ session mode

func sessionPanel(t *testing.T) (*panel, string) {
	t.Helper()
	resetAssetCaches()
	root := t.TempDir()
	writeTree(t, root)
	_ = os.WriteFile(filepath.Join(root, "app", "big.js"), bytes.Repeat([]byte("// padding line\n"), 200), 0o644)
	sockDir, err := os.MkdirTemp("/tmp", "vnc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	br := &fakeBrowser{displayPool: true, socket: filepath.Join(sockDir, "vnc.sock")}
	p := newPanel(t, panelOpts{br: br, webRoot: root})
	return p, root
}

func TestSessionNovncStaticFiles(t *testing.T) {
	p, root := sessionPanel(t)
	cookie, _ := p.login(nil)
	ver := AssetVersion(root)

	r := p.authed("GET", "/novnc/v/"+ver+"/app/ui.js", cookie, nil)
	if r.status != 200 || r.header.Get("Cache-Control") != ImmutableCache || r.header.Get("Content-Type") != "text/javascript" ||
		r.header.Get("Content-Security-Policy") != "frame-ancestors 'self'" || r.header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("versioned: %d %v", r.status, r.header)
	}
	etag := r.header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.Contains(etag, "-") {
		t.Fatalf("etag %q", etag)
	}
	// Stale version: same file, not immutable.
	if r := p.authed("GET", "/novnc/v/0123456789ab/app/ui.js", cookie, nil); r.status != 200 || r.header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("stale: %d %v", r.status, r.header)
	}
	// Conditional request (weak tag from a compressing proxy).
	r = p.authed("GET", "/novnc/v/"+ver+"/app/ui.js", cookie, nil, map[string]string{"If-None-Match": "W/" + etag})
	if r.status != 304 || r.header.Get("ETag") != etag || len(r.body) != 0 {
		t.Fatalf("304: %d %v", r.status, r.header)
	}
	// vnc.html (default) gets module preload links.
	r = p.authed("GET", "/novnc/v/", cookie, nil)
	if r.status != 200 || !strings.Contains(string(r.body), `<link rel="modulepreload" href="app/ui.js">`) || r.header.Get("Content-Type") != "text/html" {
		t.Fatalf("vnc.html: %d %s %v", r.status, r.body, r.header)
	}
	// gzip for big text files when accepted.
	r = p.authed("GET", "/novnc/app/big.js", cookie, nil, map[string]string{"Accept-Encoding": "gzip"})
	if r.status != 200 || r.header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %d %v", r.status, r.header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.body))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if len(plain) != 200*16 {
		t.Fatalf("gunzip %d", len(plain))
	}
	// Traversal and missing files -> 404.
	for _, path := range []string{"/novnc/%2e%2e/%2e%2e/etc/passwd", "/novnc/nope.js", "/novnc/core", "/novnc/v/..%2f..%2fetc/passwd"} {
		if r := p.authed("GET", path, cookie, nil); r.status != 404 {
			t.Fatalf("%s: %d", path, r.status)
		}
	}
}

func TestSessionBridgeRelaysToUnixSocket(t *testing.T) {
	p, _ := sessionPanel(t)
	cookie, _ := p.login(nil)
	ln, err := net.Listen("unix", p.br.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 4)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("RFB 003.008\n"))
		buf := make([]byte, 64)
		n, _ := c.Read(buf)
		got <- append([]byte{}, buf[:n]...)
		_, _ = c.Read(buf) // wait for close
	}()

	base := "http://" + p.addr
	key := "MDEyMzQ1Njc4OWFiY2RlZg=="
	// Errors before the upgrade.
	hdr := map[string]string{"Cookie": cookie, "Upgrade": "websocket", "Connection": "Upgrade", "Origin": base, "Sec-WebSocket-Key": key, "Sec-WebSocket-Version": "13"}
	if r := p.raw("GET", "/novnc/websockify/other", hdr, nil); r.status != 404 || r.json(t)["error"] != "no live browser display for this task" {
		t.Fatalf("no display: %d %s", r.status, r.body)
	}
	if r := p.raw("GET", "/novnc/vnc.html", hdr, nil); r.status != 400 {
		t.Fatalf("bad target: %d", r.status)
	}
	delete(hdr, "Origin")
	if r := p.raw("GET", "/novnc/websockify/t1", hdr, nil); r.status != 403 {
		t.Fatalf("no origin: %d", r.status)
	}

	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "GET /novnc/v/novnc/websockify/t1 HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Origin: %s\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: binary, base64\r\n\r\n", p.addr, cookie, base, key)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != AcceptKey(key) || resp.Header.Get("Sec-WebSocket-Protocol") != "binary" {
		t.Fatalf("upgrade: %d %v", resp.StatusCode, resp.Header)
	}
	op, payload, err := readServerFrame(br)
	if err != nil || op != OpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("down: %v %d %q", err, op, payload)
	}
	// Ping is answered with a pong carrying the payload.
	_, _ = conn.Write(maskedFrame(OpPing, []byte("hi")))
	op, payload, _ = readServerFrame(br)
	if op != OpPong || string(payload) != "hi" {
		t.Fatalf("pong: %d %q", op, payload)
	}
	// A pointer event goes to the socket and counts as operator input.
	_, _ = conn.Write(maskedFrame(OpBinary, []byte{RFBPointerEvent, 0, 0, 1, 0, 1}))
	select {
	case b := <-got:
		if !bytes.Equal(b, []byte{RFBPointerEvent, 0, 0, 1, 0, 1}) {
			t.Fatalf("up: %v", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no upstream bytes")
	}
	p.br.mu.Lock()
	inputs := p.br.inputs
	p.br.mu.Unlock()
	if inputs != 1 {
		t.Fatalf("inputs %d", inputs)
	}
	// Close frame ends the relay; the server answers with close 1000.
	_, _ = conn.Write(maskedFrame(OpClose, nil))
	op, payload, err = readServerFrame(br)
	if err != nil || op != OpClose || !bytes.Equal(payload, []byte{0x03, 0xE8}) {
		t.Fatalf("close: %v %d %v", err, op, payload)
	}
}

func readServerFrame(r *bufio.Reader) (byte, []byte, error) {
	h := make([]byte, 2)
	if _, err := io.ReadFull(r, h); err != nil {
		return 0, nil, err
	}
	n := int(h[1] & 0x7F)
	if n == 126 {
		b := make([]byte, 2)
		_, _ = io.ReadFull(r, b)
		n = int(b[0])<<8 | int(b[1])
	} else if n == 127 {
		b := make([]byte, 8)
		_, _ = io.ReadFull(r, b)
		n = int(b[6])<<8 | int(b[7]) | int(b[5])<<16 | int(b[4])<<24
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return h[0] & 0x0F, p, err
}

// ------------------------------------------------------------------ shared mode

func TestSharedModeHTTPProxyAndCache(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hits := map[string]int{}
	var hitsMu = make(chan struct{}, 1)
	hitsMu <- struct{}{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-hitsMu
		hits[r.URL.RequestURI()]++
		hitsMu <- struct{}{}
		if r.Header.Get("Accept-Encoding") != "identity" {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, "body:"+r.URL.RequestURI())
	})}
	go srv.Serve(ln)
	defer srv.Close()
	p := newPanel(t, panelOpts{novncURL: "http://" + ln.Addr().String() + "/vnc.html"})
	cookie, _ := p.login(nil)
	for i := 0; i < 2; i++ {
		r := p.authed("GET", "/novnc/core/rfb.js", cookie, nil)
		if r.status != 200 || string(r.body) != "body:/core/rfb.js" || r.header.Get("Cache-Control") != "no-cache" ||
			r.header.Get("Content-Type") != "application/javascript" || r.header.Get("Content-Security-Policy") != "frame-ancestors 'self'" {
			t.Fatalf("proxy: %d %s %v", r.status, r.body, r.header)
		}
	}
	r := p.authed("GET", "/novnc", cookie, nil)
	if string(r.body) != "body:/vnc.html" {
		t.Fatalf("default target: %s", r.body)
	}
	p.authed("GET", "/novnc/vnc.html?autoconnect=1", cookie, nil)
	<-hitsMu
	if hits["/core/rfb.js"] != 1 || hits["/vnc.html?autoconnect=1"] != 1 {
		t.Fatalf("hits %v", hits)
	}
	hitsMu <- struct{}{}
	// No noVNC configured.
	p2 := newPanel(t, panelOpts{})
	c2, _ := p2.login(nil)
	if r := p2.authed("GET", "/novnc/vnc.html", c2, nil); r.status != 503 || r.json(t)["error"] != "noVNC is not configured" {
		t.Fatalf("unconfigured: %d", r.status)
	}
}

func TestSharedModeWebSocketTunnel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reqs := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		var head strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			head.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		reqs <- head.String()
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(c, br) // echo
	}()
	p := newPanel(t, panelOpts{novncURL: "http://" + ln.Addr().String() + "/vnc.html"})
	cookie, _ := p.login(nil)
	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	key := "MDEyMzQ1Njc4OWFiY2RlZg=="
	fmt.Fprintf(conn, "GET /novnc/websockify?token=x HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\n"+
		"Origin: http://%s\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: binary\r\n\r\n", p.addr, cookie, p.addr, key)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", err, resp)
	}
	up := <-reqs
	for _, want := range []string{"GET /websockify?token=x HTTP/1.1\r\n", "Host: " + ln.Addr().String() + "\r\n", "Sec-WebSocket-Key: " + key + "\r\n", "Sec-WebSocket-Protocol: binary\r\n"} {
		if !strings.Contains(up, want) {
			t.Fatalf("upstream request lacks %q:\n%s", want, up)
		}
	}
	if strings.Contains(up, "Cookie") {
		t.Fatal("cookie leaked upstream")
	}
	_, _ = conn.Write([]byte("hello"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo: %v %q", err, buf)
	}
}

func TestSharedModeTunnelRefusedUpgrade(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = bufio.NewReader(c).ReadString('\n')
		_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
		time.Sleep(200 * time.Millisecond)
	}()
	p := newPanel(t, panelOpts{novncURL: "http://" + ln.Addr().String() + "/"})
	cookie, _ := p.login(nil)
	r := p.authed("GET", "/novnc/websockify", cookie, nil, map[string]string{
		"Upgrade": "websocket", "Connection": "Upgrade", "Origin": "http://" + p.addr,
		"Sec-WebSocket-Key": "MDEyMzQ1Njc4OWFiY2RlZg==", "Sec-WebSocket-Version": "13",
	})
	if r.status != 502 || r.json(t)["error"] != "noVNC upstream refused WebSocket upgrade" {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

// pythonAssetVersion runs backend/novnc_assets.py asset_version on root.
func pythonAssetVersion(root string) (string, error) {
	src, err := filepath.Abs(filepath.Join("..", "..", "backend", "novnc_assets.py"))
	if err != nil {
		return "", err
	}
	script := `import importlib.util, sys, pathlib
spec = importlib.util.spec_from_file_location("na", sys.argv[1])
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
print(m.asset_version(pathlib.Path(sys.argv[2])))`
	out, err := exec.Command("python3", "-I", "-c", script, src, root).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
