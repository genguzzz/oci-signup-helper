package engine

import (
	"reflect"
	"strings"
	"testing"
)

func TestProxyLabel(t *testing.T) {
	for in, want := range map[string]string{
		"socks5://user:secret@127.0.0.1:10808/x?y=1": "socks5://127.0.0.1:10808",
		"http://[::1]:8080":                          "http://[::1]:8080",
		"":                                           "",
		"not a url":                                  "",
	} {
		if got := ProxyLabel(in); got != want {
			t.Errorf("ProxyLabel(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSummarizeRun(t *testing.T) {
	task := M{"id": "t1", "name": "Task One", "profile": M{"country": "Japan", "home_region": "Japan East (Tokyo)"}}
	run := M{
		"run_id": "r1", "status": "failed",
		"started_at": "2026-12-01T10:00:00Z", "finished_at": "2026-12-01T10:01:30Z",
		"logs":         []any{M{"message": "a"}, M{"message": "b"}},
		"screenshots":  []any{M{"id": "s"}},
		"stage_states": M{"stage1_basic": M{"duration_ms": 1200.0}, "stage1_captcha": M{"duration_ms": nil}},
		"blocker":      M{"stage": "stage1_captcha", "reason": "x"},
		"error":        strings.Repeat("e", 400),
	}
	s := SummarizeRun(run, task)
	if s["duration_ms"] != 90000.0 {
		t.Fatalf("duration %v", s["duration_ms"])
	}
	if s["task_id"] != "t1" || s["task_name"] != "Task One" || s["task_exists"] != true {
		t.Fatal("task fields")
	}
	if s["country"] != "Japan" || s["home_region"] != "Japan East (Tokyo)" || s["email"] != "" || s["address"] != "" {
		t.Fatal("meta")
	}
	if !reflect.DeepEqual(s["stage_ms"], M{"stage1_basic": 1200.0}) {
		t.Fatalf("stage_ms %v", s["stage_ms"])
	}
	if s["blocker_stage"] != "stage1_basic" || s["log_count"] != 2.0 || s["screenshot_count"] != 1.0 {
		t.Fatal("counts")
	}
	if len([]rune(s["error"].(string))) != 240 {
		t.Fatal("clip")
	}
	if _, ok := s["logs"]; ok {
		t.Fatal("logs leaked")
	}
}

func TestArchiveSummary(t *testing.T) {
	s := ArchiveSummary(M{"run_id": "r1", "status": "running", "started_at": "2026-12-01T10:00:00Z"}, M{"id": "t"}, "2026-12-01T10:05:00Z")
	if s["status"] != "stopped" || s["finished_at"] != "2026-12-01T10:05:00Z" || s["task_exists"] != false {
		t.Fatal(s)
	}
}

func TestMergeHistory(t *testing.T) {
	live := []M{{"task_id": "t", "run_id": "r2", "started_at": "2026-12-02T00:00:00Z", "task_exists": true}}
	archived := []M{
		{"task_id": "t", "run_id": "r2", "started_at": "2026-12-02T00:00:00Z", "status": "stale"},
		{"task_id": "t", "run_id": "r3", "started_at": "2026-12-03T00:00:00Z"},
		{"task_id": "t", "run_id": "r1", "started_at": "2026-12-01T00:00:00Z"},
	}
	rows := MergeHistory(live, archived)
	var ids []string
	for _, r := range rows {
		ids = append(ids, r["run_id"].(string))
	}
	if !reflect.DeepEqual(ids, []string{"r3", "r2", "r1"}) || rows[1]["task_exists"] != true || has(rows[1], "status") {
		t.Fatal(rows)
	}
}

func TestNormalizeTags(t *testing.T) {
	cases := []struct {
		in   any
		want []string
	}{
		{[]any{"  日区 ", "日区", "Trial  A", "", nil}, []string{"日区", "Trial A"}},
		{"akn，gvm, akn", []string{"akn", "gvm"}},
		{nil, []string{}},
	}
	for _, c := range cases {
		if got := NormalizeTags(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("NormalizeTags(%v)=%v", c.in, got)
		}
	}
	var many []any
	for i := 0; i < 20; i++ {
		many = append(many, "t"+string(rune('a'+i)))
	}
	if len(NormalizeTags(many)) != MaxTags {
		t.Fatal("cap")
	}
}

func TestRunMetaTags(t *testing.T) {
	meta := RunMeta(M{"name": "x", "tags": []any{"akn", "日区"}, "profile": M{"email": "A@B.co"}}, "")
	if !reflect.DeepEqual(meta["tags"], []any{"akn", "日区"}) || meta["email"] != "a@b.co" {
		t.Fatal(meta)
	}
}

func TestSettleStageStates(t *testing.T) {
	ss := M{"a": M{"status": "running"}, "b": M{"status": "done"}}
	if !SettleStageStates(ss, "error", "T") {
		t.Fatal("no change")
	}
	a := ss["a"].(M)
	if a["status"] != "failed" || a["finished_at"] != "T" || a["detail"] != "Session ended with an error" {
		t.Fatal(a)
	}
	if SettleStageStates(ss, "stopped", "T") {
		t.Fatal("changed twice")
	}
}
