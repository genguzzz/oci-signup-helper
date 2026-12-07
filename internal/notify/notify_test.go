package notify

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/store"
)

const token = "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ"

var defaultEvents = []any{"task_started", "task_awaiting_human", "task_completed", "task_failed"}

func makeStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir()+"/vault", "test-vault-secret-1234")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newHub(t *testing.T, st *store.Store) *NotifyHub {
	t.Helper()
	h, err := NewNotifyHub(st, false, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeHub(h) })
	return h
}

func closeHub(h *NotifyHub) {
	h.Shutdown()
	h.pool.wait()
}

type request struct {
	path string
	body []byte
}

type barkServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []request
}

func newBarkServer(t *testing.T, status int, payload map[string]any) *barkServer {
	t.Helper()
	if payload == nil {
		payload = map[string]any{"code": 200, "message": "success"}
	}
	s := &barkServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.requests = append(s.requests, request{r.URL.Path, raw})
		s.mu.Unlock()
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *barkServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *barkServer) wait(n int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for s.count() < n && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *barkServer) payload(t *testing.T, i int) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var p map[string]any
	if err := json.Unmarshal(s.requests[i].body, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (s *barkServer) deviceURL() string { return s.URL + "/DEVICEKEY" }

func mustUpdate(t *testing.T, h *NotifyHub, data map[string]any) {
	t.Helper()
	if _, err := h.Update(data); err != nil {
		t.Fatalf("update %v: %v", data, err)
	}
}

func TestDefaultPublicSettings(t *testing.T) {
	public := newHub(t, makeStore(t)).PublicSettings()
	for _, ch := range []string{"telegram", "bark"} {
		c := public[ch].(map[string]any)
		if c["enabled"] != false || c["state"] != "disabled" || c["last"] != nil {
			t.Fatalf("%s = %v", ch, c)
		}
	}
	if !reflect.DeepEqual(public["events"], defaultEvents) {
		t.Fatalf("events = %v", public["events"])
	}
	keys := func(m map[string]any) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	if n := len(keys(public["telegram"].(map[string]any))); n != 7 {
		t.Fatalf("telegram keys = %v", keys(public["telegram"].(map[string]any)))
	}
	if n := len(keys(public["bark"].(map[string]any))); n != 9 {
		t.Fatalf("bark keys = %v", keys(public["bark"].(map[string]any)))
	}
}

func TestTelegramTokenIsWriteOnly(t *testing.T) {
	h := newHub(t, makeStore(t))
	mustUpdate(t, h, map[string]any{"telegram": map[string]any{"enabled": true, "bot_token": token, "chat_id": "42"}})
	public := h.PublicSettings()
	tg := public["telegram"].(map[string]any)
	if tg["has_token"] != true || tg["state"] != "ok" || tg["token_hint"] != "1234…XYZ" {
		t.Fatalf("tg = %v", tg)
	}
	raw, _ := json.Marshal(public)
	if strings.Contains(string(raw), token) {
		t.Fatal("token leaked")
	}
	mustUpdate(t, h, map[string]any{"telegram": map[string]any{"enabled": true, "chat_id": "42"}})
	if h.PublicSettings()["telegram"].(map[string]any)["has_token"] != true {
		t.Fatal("token dropped")
	}
	mustUpdate(t, h, map[string]any{"telegram": map[string]any{"clear_token": true}})
	cleared := h.PublicSettings()["telegram"].(map[string]any)
	if cleared["enabled"] != true || cleared["has_token"] != false || cleared["state"] != "not_configured" {
		t.Fatalf("cleared = %v", cleared)
	}
}

func TestInvalidSettingsRaise(t *testing.T) {
	h := newHub(t, makeStore(t))
	cases := []struct {
		data map[string]any
		msg  string
	}{
		{map[string]any{"telegram": map[string]any{"chat_id": "abc"}}, "Telegram chat ID must be numeric (groups start with -100)"},
		{map[string]any{"telegram": map[string]any{"bot_token": "nocolon"}}, "Telegram bot token looks wrong (expected 123456:ABC...)"},
		{map[string]any{"bark": map[string]any{"device_urls": "not a url"}}, "Bark device URL must look like https://api.day.app/<device key>"},
		{map[string]any{"bark": map[string]any{"icon": "http://x/icon.png"}}, "Bark icon must be an https:// URL"},
		{map[string]any{"telegram": map[string]any{"proxy_url": "socks5://8.8.8.8:1080"}}, ""},
	}
	for _, c := range cases {
		_, err := h.Update(c.data)
		var ne *NotifyError
		if !errors.As(err, &ne) || (c.msg != "" && ne.Msg != c.msg) {
			t.Errorf("Update(%v) err = %v", c.data, err)
		}
	}
	if _, err := h.SendTest("sms"); err == nil || err.Error() != "unknown channel: sms" {
		t.Fatalf("err = %v", err)
	}
	if _, err := h.SendTest("bark"); err == nil || err.Error() != "fill in and save this channel first" {
		t.Fatalf("err = %v", err)
	}
}

func TestSettingsPersist(t *testing.T) {
	st := makeStore(t)
	h := newHub(t, st)
	mustUpdate(t, h, map[string]any{"telegram": map[string]any{"enabled": true, "bot_token": token, "chat_id": "42"},
		"events": []any{"proxy_pool", "task_failed", "bogus"}, "include_detail": false})
	snapshot := h.PublicSettings()
	closeHub(h)
	reopened := newHub(t, st)
	if got := reopened.PublicSettings(); !reflect.DeepEqual(got, snapshot) {
		t.Fatalf("reopened = %v\nwant %v", got, snapshot)
	}
	if !reflect.DeepEqual(snapshot["events"], []any{"task_failed", "proxy_pool"}) {
		t.Fatalf("events = %v", snapshot["events"])
	}
	if s := reopened.Secrets(); len(s) != 1 || s[0] != token {
		t.Fatalf("secrets = %v", s)
	}
}

func TestBarkSendTestPostsTimeSensitiveMessage(t *testing.T) {
	h := newHub(t, makeStore(t))
	srv := newBarkServer(t, 200, nil)
	mustUpdate(t, h, map[string]any{"bark": map[string]any{"enabled": true, "device_urls": srv.deviceURL()}})
	res, err := h.SendTest("bark")
	if err != nil || !reflect.DeepEqual(res, map[string]any{"ok": true, "error": ""}) {
		t.Fatalf("res = %v %v", res, err)
	}
	if srv.count() != 1 || srv.requests[0].path != "/DEVICEKEY" {
		t.Fatalf("requests = %v", srv.requests)
	}
	p := srv.payload(t, 0)
	for _, k := range []string{"title", "body", "group"} {
		if s, ok := p[k].(string); !ok || s == "" {
			t.Fatalf("%s = %v", k, p[k])
		}
	}
	if p["level"] != "timeSensitive" {
		t.Fatalf("level = %v", p["level"])
	}
	last := h.PublicSettings()["bark"].(map[string]any)["last"].(map[string]any)
	if last["ok"] != "1" || last["event"] != EvCompleted {
		t.Fatalf("last = %v", last)
	}
}

func TestBarkHTTPErrorHidesDeviceKey(t *testing.T) {
	h := newHub(t, makeStore(t))
	srv := newBarkServer(t, 500, map[string]any{"code": 500, "message": "DEVICEKEY failed"})
	mustUpdate(t, h, map[string]any{"bark": map[string]any{"enabled": true, "device_urls": srv.deviceURL()}})
	res, err := h.SendTest("bark")
	if err != nil || res["ok"] != false || strings.Contains(res["error"].(string), "DEVICEKEY") {
		t.Fatalf("res = %v %v", res, err)
	}
	if !strings.HasPrefix(res["error"].(string), "bark: http://127.0.0.1:") || !strings.HasSuffix(res["error"].(string), "/… HTTP 500") {
		t.Fatalf("error = %q", res["error"])
	}
}

func TestEmitRespectsEventSwitches(t *testing.T) {
	h := newHub(t, makeStore(t))
	srv := newBarkServer(t, 200, nil)
	mustUpdate(t, h, map[string]any{"bark": map[string]any{"enabled": true, "device_urls": srv.deviceURL()}, "events": []any{"task_completed"}})
	if h.Emit(TaskMessage("task_started", "T", "no", "")) {
		t.Fatal("task_started should be off")
	}
	srv.wait(1, 400*time.Millisecond)
	if srv.count() != 0 {
		t.Fatal("unexpected request")
	}
	if !h.Emit(TaskMessage("task_completed", "T", "yes", "")) {
		t.Fatal("task_completed should be queued")
	}
	srv.wait(1, 3*time.Second)
	if srv.count() != 1 {
		t.Fatalf("count = %d", srv.count())
	}
}

func TestEmitRedactsEmailAndCard(t *testing.T) {
	h := newHub(t, makeStore(t))
	srv := newBarkServer(t, 200, nil)
	mustUpdate(t, h, map[string]any{"bark": map[string]any{"enabled": true, "device_urls": srv.deviceURL()}})
	if !h.Emit(Message{Event: "task_completed", Title: "Notice", Body: "mail alice.smith@example.com pan 4111 1111 1111 1111"}) {
		t.Fatal("not queued")
	}
	srv.wait(1, 3*time.Second)
	body := srv.payload(t, 0)["body"].(string)
	if strings.Contains(body, "alice.smith") || strings.Contains(body, "4111 1111 1111 1111") {
		t.Fatalf("body = %q", body)
	}
}

func TestIncludeDetailFalseSendsTitleAsBody(t *testing.T) {
	h := newHub(t, makeStore(t))
	srv := newBarkServer(t, 200, nil)
	mustUpdate(t, h, map[string]any{"bark": map[string]any{"enabled": true, "device_urls": srv.deviceURL()}, "include_detail": false})
	if !h.Emit(Message{Event: "task_completed", Title: "PlainTitle", Body: "detail that must be omitted"}) {
		t.Fatal("not queued")
	}
	srv.wait(1, 3*time.Second)
	if body := srv.payload(t, 0)["body"]; body != "PlainTitle" {
		t.Fatalf("body = %v", body)
	}
}

func TestTaskMessageIncludesNameDetailAndStage(t *testing.T) {
	m := TaskMessage("task_failed", "T1", "boom", "一阶段 · 基础信息")
	if m.Title != "❌ 任务失败 · T1" || m.Body != "阶段：一阶段 · 基础信息\nboom" {
		t.Fatalf("message = %+v", m)
	}
	if m := TaskMessage("custom", "T", "", ""); m.Title != "custom · T" || m.Body != "" {
		t.Fatalf("message = %+v", m)
	}
}

func TestSplitListAndMasks(t *testing.T) {
	got := splitList(" https://a.example/k1/ ;http://b.example/k2,ftp://x\nnot-url ")
	if !reflect.DeepEqual(got, []string{"https://a.example/k1", "http://b.example/k2"}) {
		t.Fatalf("splitList = %v", got)
	}
	if maskBark("https://api.example/KEY") != "https://api.example/…" || maskBark("nope") != "…" {
		t.Fatal("maskBark")
	}
	if maskToken("short") != "已设置" || maskToken("") != "" {
		t.Fatal("maskToken")
	}
}

func TestSendTelegramRedactsTokenOnError(t *testing.T) {
	// The Telegram API host is fixed; an unreachable loopback proxy makes the send fail offline.
	err := SendTelegram(map[string]any{"bot_token": token, "chat_id": "42", "proxy_url": "http://127.0.0.1:1"},
		Message{Event: EvCompleted, Title: "x"})
	if err == nil || strings.Contains(err.Error(), token) || !strings.HasPrefix(err.Error(), "telegram: ") {
		t.Fatalf("err = %v", err)
	}
}
