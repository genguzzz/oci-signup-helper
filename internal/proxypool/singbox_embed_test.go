package proxypool

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func viaProxy(t *testing.T, port int, target string) (string, error) {
	t.Helper()
	pu, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := c.Get(target)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

// The embedded runner serves one loopback mixed inbound per node and reloads on Apply.
func TestEmbeddedRunnerLifecycle(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer target.Close()
	r := NewSingBoxRunner()
	defer r.Shutdown()

	p1 := freePort(t)
	node := func(id string, port int) map[string]any {
		return map[string]any{"id": id, "local_port": port, "outbound": map[string]any{"type": "direct"}}
	}
	if err := r.Apply(BuildSingboxConfig([]map[string]any{node("n1", p1)}, "")); err != "" {
		t.Fatal(err)
	}
	st := r.Status()
	if st["running"] != true || st["available"] != true || st["error"] != "" || st["version"] == "" {
		t.Fatal(st)
	}
	if body, err := viaProxy(t, p1, target.URL); err != nil || body != "hello" {
		t.Fatal(body, err)
	}

	// Reload with a second node: both ports serve.
	p2 := freePort(t)
	if err := r.Apply(BuildSingboxConfig([]map[string]any{node("n1", p1), node("n2", p2)}, "")); err != "" {
		t.Fatal(err)
	}
	for _, p := range []int{p1, p2} {
		if body, err := viaProxy(t, p, target.URL); err != nil || body != "hello" {
			t.Fatal(p, body, err)
		}
	}
	if err := r.Restart(); err != "" {
		t.Fatal(err)
	}

	// A config sing-box rejects keeps the running instance and reports the error.
	bad := BuildSingboxConfig([]map[string]any{{"id": "x", "local_port": p1, "outbound": map[string]any{"type": "nope"}}}, "")
	if err := r.Apply(bad); err == "" || r.Status()["running"] != true {
		t.Fatalf("bad config accepted: %q", err)
	}
	if !strings.Contains(fmt.Sprint(r.Status()["error"]), "nope") {
		t.Fatal(r.Status())
	}

	if err := r.Apply(nil); err != "" || r.Status()["running"] != false || r.Status()["pid"] != nil {
		t.Fatal(r.Status())
	}
	if _, err := viaProxy(t, p1, target.URL); err == nil {
		t.Fatal("still serving after stop")
	}
	if r.Restart() != "no sing-box config yet" {
		t.Fatal("restart without config")
	}
}
