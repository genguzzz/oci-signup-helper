package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
)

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
	if got["status"] != "error" || !strings.HasPrefix(S(got["detail"]), "Scheduled start failed: ") {
		t.Fatal(got["status"], got["detail"])
	}

	// A slot conflict, by contrast, keeps the task queued.
	b.errs["start"] = browserapi.NewSlotError("maximum concurrent browser sessions (4) reached")
	eng.RunSchedulerTick(time.Now().UTC().Add(30 * time.Minute))
	if !inQueue(eng, tid) {
		t.Fatal("a slot conflict should stay queued")
	}
}
