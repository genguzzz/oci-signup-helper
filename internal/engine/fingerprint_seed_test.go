package engine

import (
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
)

func TestResumedRunKeepsTheFingerprintSeed(t *testing.T) {
	eng, fb := newTestEngine(t)
	id := mkTask(t, eng, 1, "")
	run := func(stage string) int {
		t.Helper()
		if _, err := eng.StartTask(id, stage, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.StopTask(id); err != nil {
			t.Fatal(err)
		}
		return fb.seeds[len(fb.seeds)-1]
	}
	first := run("")
	if first < browserapi.FingerprintSeedMin || first > browserapi.FingerprintSeedMax {
		t.Fatalf("seed out of range: %d", first)
	}
	if got := run("stage1_email"); got != first {
		t.Fatalf("resumed run changed the device: %d -> %d", first, got)
	}
	if got := run("stage3_payment"); got != first {
		t.Fatalf("resumed run changed the device: %d -> %d", first, got)
	}
	fresh := run("")
	if task, _ := eng.GetTask(id); task["fingerprint_seed"] != fresh {
		t.Fatalf("stored seed %v, used %d", task["fingerprint_seed"], fresh)
	}
}
