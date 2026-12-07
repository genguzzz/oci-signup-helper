package sysinfo

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tree(t *testing.T, root string) {
	t.Helper()
	write(t, filepath.Join(root, "bin", "app"), string(make([]byte, 100)))
	write(t, filepath.Join(root, "browsers", "chrome", "lib.so"), string(make([]byte, 50)))
	if err := os.Symlink(filepath.Join(root, "bin", "app"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
}

func TestDropFileCacheAdvisesRegularFilesOnly(t *testing.T) {
	root := t.TempDir()
	tree(t, root)
	var calls int
	orig := fadviseDontNeed
	fadviseDontNeed = func(int) error { calls++; return nil }
	defer func() { fadviseDontNeed = orig }()
	res := DropFileCache([]string{root, filepath.Join(root, "missing")})
	if !reflect.DeepEqual(res, map[string]int64{"files": 2, "bytes": 150, "supported": 1}) || calls != 2 {
		t.Fatalf("res = %v calls = %d", res, calls)
	}
}

func TestDropFileCacheWithoutFadviseIsNoop(t *testing.T) {
	root := t.TempDir()
	tree(t, root)
	orig := fadviseDontNeed
	fadviseDontNeed = nil
	defer func() { fadviseDontNeed = orig }()
	if res := DropFileCache([]string{root}); !reflect.DeepEqual(res, map[string]int64{"files": 0, "bytes": 0, "supported": 0}) {
		t.Fatalf("res = %v", res)
	}
}

func TestDropFileCacheReal(t *testing.T) {
	if fadviseDontNeed == nil {
		t.Skip("posix_fadvise unsupported")
	}
	root := t.TempDir()
	tree(t, root)
	if res := DropFileCache([]string{root}); res["files"] != 2 || res["supported"] != 1 {
		t.Fatalf("res = %v", res)
	}
}

func TestDefaultRoots(t *testing.T) {
	if got := DefaultRoots("/data"); !reflect.DeepEqual(got, []string{"/data"}) {
		t.Fatalf("roots = %v", got)
	}
}

func TestTrimNowRecordsLastResult(t *testing.T) {
	tr := NewCacheTrimmer([]string{t.TempDir()}, func() bool { return true })
	if len(tr.Last()) != 0 {
		t.Fatal("last should start empty")
	}
	tr.Trim = func([]string) map[string]int64 { return map[string]int64{"files": 3, "bytes": 2048} }
	res := tr.TrimNow("manual")
	if res["files"] != int64(3) || res["bytes"] != int64(2048) || tr.Last()["files"] != int64(3) {
		t.Fatalf("res = %v last = %v", res, tr.Last())
	}
	if _, ok := res["seconds"].(float64); !ok {
		t.Fatalf("seconds = %v", res["seconds"])
	}
}

func TestIdleTrimCoalescesAndRespectsBusy(t *testing.T) {
	var runs atomic.Int32
	done := make(chan struct{})
	var once sync.Once
	var idle atomic.Bool
	idle.Store(true)
	tr := NewCacheTrimmer([]string{t.TempDir()}, idle.Load)
	tr.Delay = 50 * time.Millisecond
	tr.Trim = func([]string) map[string]int64 {
		runs.Add(1)
		once.Do(func() { close(done) })
		return map[string]int64{"files": 1, "bytes": 1}
	}
	tr.ScheduleWhenIdle()
	tr.ScheduleWhenIdle()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("idle trim did not run")
	}
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("runs = %d", runs.Load())
	}
	idle.Store(false)
	tr.ScheduleWhenIdle()
	time.Sleep(200 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("runs = %d", runs.Load())
	}
}

func TestCancelStopsPendingTrim(t *testing.T) {
	var runs atomic.Int32
	tr := NewCacheTrimmer([]string{t.TempDir()}, func() bool { return true })
	tr.Delay = 100 * time.Millisecond
	tr.Trim = func([]string) map[string]int64 { runs.Add(1); return map[string]int64{} }
	tr.ScheduleWhenIdle()
	tr.Cancel()
	time.Sleep(250 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatalf("runs = %d", runs.Load())
	}
}
