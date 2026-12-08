package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

func hasEvent(eng *Engine, evType, taskID string) bool {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	for _, ev := range eng.events {
		if ev["type"] == evType && ev["task_id"] == taskID {
			return true
		}
	}
	return false
}

func inQueue(eng *Engine, taskID string) bool {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	return containsStr(eng.queue, taskID)
}

func TestStartErrorClassification(t *testing.T) {
	eng, b := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")

	b.errs["start"] = browserapi.NewSlotError("this task already has a browser session")
	_, err := eng.StartTask(tid, "", "")
	var ce *ConflictError
	if !errors.As(err, &ce) || err.Error() != "this task already has a browser session" {
		t.Fatalf("slot error should be a conflict: %#v", err)
	}

	launch := errors.New("browser executable not found")
	b.errs["start"] = launch
	_, err = eng.StartTask(tid, "", "")
	if errors.As(err, &ce) || !errors.Is(err, launch) {
		t.Fatalf("launch error must not be a conflict: %#v", err)
	}
}

func TestScheduledLaunchFailureIsNotRequeued(t *testing.T) {
	eng, b := newTestEngine(t)
	p := samplePayload("S1", "s@example.com", "14085550201", "1 Oak St", "")
	p["schedule"] = M{"mode": "interval", "enabled": true, "interval_minutes": 5}
	task, err := eng.CreateTask(p)
	if err != nil {
		t.Fatal(err)
	}
	tid := task["id"].(string)
	b.errs["start"] = errors.New("browser executable not found")
	eng.RunSchedulerTick(time.Now().UTC().Add(10 * time.Minute))
	if inQueue(eng, tid) {
		t.Fatal("a launch failure must not be re-queued")
	}
	got, _ := eng.GetTask(tid)
	if got["status"] != "error" || !strings.HasPrefix(jsonval.String(got["detail"]), "Scheduled start failed: ") {
		t.Fatal(got["status"], got["detail"])
	}

	// A slot conflict, by contrast, keeps the task queued.
	b.errs["start"] = browserapi.NewSlotError("maximum concurrent browser sessions (4) reached")
	eng.RunSchedulerTick(time.Now().UTC().Add(30 * time.Minute))
	if !inQueue(eng, tid) {
		t.Fatal("a slot conflict should stay queued")
	}
}

func TestEqualCreatedAtOrdersByID(t *testing.T) {
	eng, _ := newTestEngine(t)
	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, mkTask(t, eng, i, ""))
	}
	eng.mu.Lock()
	for _, id := range ids {
		eng.tasks[id]["created_at"] = "2026-12-07T00:00:00Z"
	}
	ordered := eng.tasksInOrderUnlocked()
	eng.mu.Unlock()
	for i := 1; i < len(ordered); i++ {
		if jsonval.String(ordered[i-1]["id"]) >= jsonval.String(ordered[i]["id"]) {
			t.Fatal("tasks with equal created_at are not ordered by id")
		}
	}
	for n := 0; n < 5; n++ {
		list, _ := eng.ListTasks()
		for i := range list {
			if list[i]["id"] != ordered[i]["id"] {
				t.Fatal("ListTasks tie order is not deterministic")
			}
		}
	}
}

func TestSchedulerDisablesScheduleThatCannotAdvance(t *testing.T) {
	eng, b := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")
	eng.mu.Lock()
	eng.tasks[tid]["schedule"] = M{"enabled": true, "mode": "interval", "interval_minutes": 5.0,
		"next_run_at": "2026-01-01T00:00:00Z", "run_count": "broken", "max_runs": 0.0}
	eng.mu.Unlock()
	if acted := eng.RunSchedulerTick(time.Now().UTC()); len(acted) != 0 {
		t.Fatal(acted)
	}
	got, _ := eng.GetTask(tid)
	sched := AsMap(got["schedule"])
	if sched["enabled"] != false || sched["next_run_at"] != nil || len(b.calls) != 0 || inQueue(eng, tid) {
		t.Fatal(sched, b.calls)
	}
}

func TestStageControlsPropagateBrowserErrors(t *testing.T) {
	eng, b := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")
	if _, err := eng.StartTask(tid, "", ""); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	cases := []struct {
		op, event string
		call      func() error
	}{
		{"pause", "task_paused", func() error { _, err := eng.PauseTask(tid); return err }},
		{"resume", "task_resumed", func() error { _, err := eng.ResumeTask(tid, false); return err }},
		{"retry", "stage_retried", func() error { _, err := eng.RetryTaskStage(tid, ""); return err }},
		{"skip", "stage_skipped", func() error { _, err := eng.SkipTaskStage(tid, ""); return err }},
	}
	for _, c := range cases {
		b.errs[c.op] = boom
		if err := c.call(); !errors.Is(err, boom) {
			t.Errorf("%s: %v", c.op, err)
		}
		if hasEvent(eng, c.event, tid) {
			t.Errorf("%s recorded %s despite the error", c.op, c.event)
		}
		delete(b.errs, c.op)
	}

	b.errs["pause"] = boom
	if got := eng.TelegramPauseText(); !strings.HasPrefix(got, "Failed to pause task "+tid) {
		t.Fatal(got)
	}
	delete(b.errs, "pause")
	b.errs["resume"] = boom
	if got := eng.TelegramResumeText(); !strings.HasPrefix(got, "Failed to resume task "+tid) {
		t.Fatal(got)
	}
	delete(b.errs, "resume")

	b.errs["stop"] = boom
	if _, err := eng.StopTask(tid); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if got, _ := eng.GetTask(tid); got["status"] == "stopped" || hasEvent(eng, "task_stopped", tid) {
		t.Fatal("a failed stop must not mark the task stopped")
	}
	if err := eng.DeleteTask(tid); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := eng.GetTask(tid); err != nil {
		t.Fatal("the task must survive a failed browser stop:", err)
	}
	delete(b.errs, "stop")
	if err := eng.DeleteTask(tid); err != nil {
		t.Fatal(err)
	}
}
