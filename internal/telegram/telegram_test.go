package telegram

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghi"

func newBot(client API) *TelegramBot {
	return NewTelegramBot(TelegramBotOptions{
		Client:        client,
		AllowedChatID: " 42 ",
		OnStatus:      func() string { return "status-text" },
		OnResume:      func() string { return "resumed" },
		OnPause:       func() string { return "paused" },
		OnPurge:       func() string { return "purged" },
	})
}

func TestHandleUpdate(t *testing.T) {
	bot := newBot(nil)
	if bot.AllowedChatID != "42" || bot.PollSeconds != DefaultPollSeconds {
		t.Fatalf("bot = %+v", bot)
	}
	msg := func(chat any, extra map[string]any) map[string]any {
		m := map[string]any{"chat": map[string]any{"id": chat}}
		for k, v := range extra {
			m[k] = v
		}
		return map[string]any{"message": m}
	}
	cases := []struct {
		name   string
		update map[string]any
		reply  string
		ok     bool
	}{
		{"no message", map[string]any{"edited_message": map[string]any{}}, "", false},
		{"other chat", msg(json.Number("7"), map[string]any{"text": "/status"}), "", false},
		{"status", msg(json.Number("42"), map[string]any{"text": " /status now"}), "status-text", true},
		{"bot suffix", msg("42", map[string]any{"text": "/RESUME@my_bot"}), "resumed", true},
		{"pause", msg(json.Number("42"), map[string]any{"text": "/pause"}), "paused", true},
		{"purge", msg(json.Number("42"), map[string]any{"text": "/purge"}), "purged", true},
		{"help", msg(json.Number("42"), map[string]any{"text": "/help"}), HelpText, true},
		{"start", msg(json.Number("42"), map[string]any{"text": "/start"}), HelpText, true},
		{"free text", msg(json.Number("42"), map[string]any{"text": "123456"}), SafetyWarning, true},
		{"empty text", msg(json.Number("42"), map[string]any{"text": "   "}), SafetyWarning, true},
		{"photo", msg(json.Number("42"), map[string]any{"photo": []any{}, "text": "/status"}), SafetyWarning, true},
		{"no text", msg(json.Number("42"), nil), SafetyWarning, true},
	}
	for _, c := range cases {
		reply, ok := bot.HandleUpdate(c.update)
		if reply != c.reply || ok != c.ok {
			t.Errorf("%s: got %q %v", c.name, reply, ok)
		}
	}
}

func TestAssertTelegramHostAllowed(t *testing.T) {
	scheme, host, port, path, err := AssertTelegramHostAllowed("https://api.telegram.org/botX/getMe?a=1")
	if err != nil || scheme != "https" || host != "api.telegram.org" || port != 443 || path != "/botX/getMe?a=1" {
		t.Fatalf("got %s %s %d %s %v", scheme, host, port, path, err)
	}
	if _, _, port, _, _ := AssertTelegramHostAllowed("http://127.0.0.1:8081"); port != 8081 {
		t.Fatalf("port = %d", port)
	}
	var pe *ProxyPolicyError
	if _, _, _, _, err := AssertTelegramHostAllowed("https://evil.example/bot"); !errors.As(err, &pe) ||
		!strings.Contains(err.Error(), "'evil.example' is not allowed") {
		t.Fatalf("err = %v", err)
	}
	if _, _, _, _, err := AssertTelegramHostAllowed("ftp://api.telegram.org/"); !errors.As(err, &pe) || err.Error() != "unsupported scheme: ftp" {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewTelegramClient("t", "https://example.com", ""); err == nil {
		t.Fatal("client must reject non-telegram api base")
	}
}

func TestClientCallAndRedaction(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var bodies []map[string]any
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.WriteHeader(status)
		if status != 200 {
			_, _ = io.WriteString(w, `{"ok":false,"description":"bad token `+testToken+`"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/getUpdates") {
			_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":5,"message":{"chat":{"id":42},"text":"/status"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	defer srv.Close()

	c, err := NewTelegramClient(testToken, srv.URL+"/", "socks5://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	// localhost targets never use the proxy
	if err := c.SendMessage("42", "hello"); err != nil {
		t.Fatal(err)
	}
	ups, err := c.GetUpdates(3, 0)
	if err != nil || len(ups) != 1 {
		t.Fatalf("updates = %v %v", ups, err)
	}
	if paths[0] != "/bot"+testToken+"/sendMessage" || bodies[0]["chat_id"] != "42" || bodies[0]["disable_web_page_preview"] != true {
		t.Fatalf("send = %v %v", paths[0], bodies[0])
	}
	if bodies[1]["offset"] != 3.0 || bodies[1]["allowed_updates"].([]any)[0] != "message" {
		t.Fatalf("getUpdates body = %v", bodies[1])
	}

	status = 401
	err = c.SendMessage("42", "x")
	if err == nil || strings.Contains(err.Error(), testToken) || !strings.HasPrefix(err.Error(), "telegram HTTP 401: ") {
		t.Fatalf("err = %v", err)
	}

	dead, _ := NewTelegramClient(testToken, "http://127.0.0.1:1", "")
	if err := dead.SendMessage("42", "x"); err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("dead err = %v", err)
	}
}

type fakeAPI struct {
	mu      sync.Mutex
	sent    []string
	offsets []int
	batches [][]any
}

func (f *fakeAPI) SendMessage(chatID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, chatID+":"+text)
	return nil
}

func (f *fakeAPI) GetUpdates(offset, _ int) ([]any, error) {
	f.mu.Lock()
	f.offsets = append(f.offsets, offset)
	var batch []any
	if len(f.batches) > 0 {
		batch, f.batches = f.batches[0], f.batches[1:]
	}
	f.mu.Unlock()
	if batch == nil {
		time.Sleep(10 * time.Millisecond)
	}
	return batch, nil
}

func TestPollLoop(t *testing.T) {
	api := &fakeAPI{batches: [][]any{{
		map[string]any{"update_id": json.Number("10"), "message": map[string]any{"chat": map[string]any{"id": json.Number("42")}, "text": "/status"}},
		map[string]any{"update_id": json.Number("11"), "message": map[string]any{"chat": map[string]any{"id": json.Number("9")}, "text": "/status"}},
	}}}
	bot := newBot(api)
	bot.Start()
	bot.Start() // no-op while running
	deadline := time.Now().Add(2 * time.Second)
	for {
		api.mu.Lock()
		n := len(api.offsets)
		api.mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	bot.Stop()
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.sent) != 1 || api.sent[0] != "42:status-text" {
		t.Fatalf("sent = %v", api.sent)
	}
	if api.offsets[0] != 0 || api.offsets[1] != 12 {
		t.Fatalf("offsets = %v", api.offsets)
	}
}

// fakeProxy accepts one connection, runs handshake, then echoes.
func fakeProxy(t *testing.T, handshake func(c net.Conn, r *bufio.Reader) bool) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if !handshake(c, r) {
			return
		}
		_, _ = io.Copy(c, r)
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(port)
	return host, p
}

func TestSocks5Connect(t *testing.T) {
	var gotDest string
	host, port := fakeProxy(t, func(c net.Conn, r *bufio.Reader) bool {
		greet := make([]byte, 3)
		_, _ = io.ReadFull(r, greet)
		_, _ = c.Write([]byte{5, 0})
		head := make([]byte, 5)
		_, _ = io.ReadFull(r, head)
		name := make([]byte, int(head[4])+2)
		_, _ = io.ReadFull(r, name)
		gotDest = string(name[:len(name)-2]) + ":" + strconv.Itoa(int(name[len(name)-2])<<8|int(name[len(name)-1]))
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		return true
	})
	conn, err := Socks5Connect(host, port, "api.telegram.org", 443, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo = %q %v", buf, err)
	}
	if gotDest != "api.telegram.org:443" {
		t.Fatalf("dest = %q", gotDest)
	}

	host, port = fakeProxy(t, func(c net.Conn, r *bufio.Reader) bool {
		greet := make([]byte, 3)
		_, _ = io.ReadFull(r, greet)
		_, _ = c.Write([]byte{5, 0xff})
		return false
	})
	if _, err := Socks5Connect(host, port, "x", 1, time.Second); err == nil || err.Error() != `SOCKS5 handshake rejected: b'\x05\xff'` {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPProxyConnect(t *testing.T) {
	var reqLine string
	host, port := fakeProxy(t, func(c net.Conn, r *bufio.Reader) bool {
		reqLine, _ = r.ReadString('\n')
		for {
			l, err := r.ReadString('\n')
			if err != nil || l == "\r\n" {
				break
			}
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		return true
	})
	conn, err := HTTPProxyConnect(host, port, "api.telegram.org", 443, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if reqLine != "CONNECT api.telegram.org:443 HTTP/1.1\r\n" {
		t.Fatalf("request line = %q", reqLine)
	}

	host, port = fakeProxy(t, func(c net.Conn, r *bufio.Reader) bool {
		_, _ = r.ReadString('\n')
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n")
		return false
	})
	if _, err := HTTPProxyConnect(host, port, "x", 1, time.Second); err == nil || err.Error() != "HTTP proxy CONNECT failed: HTTP/1.1 403 Forbidden" {
		t.Fatalf("err = %v", err)
	}
}
