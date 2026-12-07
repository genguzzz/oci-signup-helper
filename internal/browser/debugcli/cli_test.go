package debugcli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCommandsHitThePanelAPI(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		if r.URL.Path == "/api/login" {
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1"})
		} else if c, err := r.Cookie("s"); err != nil || c.Value != "1" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "browser": map[string]any{"status": "running"}})
	}))
	defer srv.Close()
	t.Setenv("SELFHOST_ADMIN_PASSWORD", "pw-12345678")
	var out, errOut bytes.Buffer
	code := run([]string{"--url", srv.URL, "--env-file", "/nonexistent", "--task", "t1",
		"click", "--frame-index", "2", "#btn", "--force"}, &out, &errOut)
	if code != 0 {
		t.Fatal(code, errOut.String())
	}
	if len(got) != 2 || !strings.HasPrefix(got[1], "POST /api/browser/debug/action ") {
		t.Fatal(got)
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(strings.SplitN(got[1], " ", 3)[2]), &payload)
	if payload["selector"] != "#btn" || payload["frame_index"] != float64(2) || payload["force"] != true || payload["task_id"] != "t1" {
		t.Fatal(payload)
	}
	got = nil
	if code := run([]string{"--url", srv.URL, "resume", "abc", "--advance"}, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	if got[1] != `POST /api/tasks/abc/resume {"advance":true}` {
		t.Fatal(got)
	}
	if code := run([]string{"--url", srv.URL, "nope"}, &out, &errOut); code != 2 {
		t.Fatal("unknown command accepted")
	}
}
