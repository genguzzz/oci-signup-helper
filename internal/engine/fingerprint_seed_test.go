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

func TestTaskAndPresetBrowserKernelSplitting(t *testing.T) {
	eng, fb := newTestEngine(t)

	// Invalid kernel must be rejected.
	bad := samplePayload("Bad Kernel", "bad@example.com", "14155550101", "100 Main St", "")
	bad["browser_kernel"] = "opera-gx"
	if _, err := eng.CreateTask(bad); err == nil {
		t.Fatal("expected invalid browser_kernel to fail validation")
	}

	// Task A explicitly chooses Camoufox; Task B chooses CloakBrowser.
	pA := samplePayload("Camoufox Task", "cf@example.com", "14155550102", "101 Main St", "")
	pA["browser_kernel"] = "camoufox"
	tA, err := eng.CreateTask(pA)
	if err != nil {
		t.Fatal(err)
	}
	pB := samplePayload("Cloak Task", "cb@example.com", "14155550103", "102 Main St", "")
	pB["browser_kernel"] = "cloakbrowser"
	tB, err := eng.CreateTask(pB)
	if err != nil {
		t.Fatal(err)
	}

	if tA["browser_kernel"] != "camoufox" || tB["browser_kernel"] != "cloakbrowser" {
		t.Fatalf("unexpected stored kernels: %v / %v", tA["browser_kernel"], tB["browser_kernel"])
	}

	if _, err := eng.StartTask(tA["id"].(string), "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartTask(tB["id"].(string), "", ""); err != nil {
		t.Fatal(err)
	}
	if len(fb.kernels) != 2 || fb.kernels[0] != "camoufox" || fb.kernels[1] != "cloakbrowser" {
		t.Fatalf("expected split kernels [camoufox cloakbrowser], got %v", fb.kernels)
	}

	// Preset preserves browser_kernel and passes it to created task.
	prs, err := eng.TaskToPreset(tA["id"].(string), "Camoufox Preset", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if prs["browser_kernel"] != "camoufox" {
		t.Fatalf("expected preset browser_kernel=camoufox, got %v", prs["browser_kernel"])
	}
	fromPrs, err := eng.CreateTaskFromPreset(prs["id"].(string), M{"name": "From Camoufox Preset"})
	if err != nil {
		t.Fatal(err)
	}
	if fromPrs["browser_kernel"] != "camoufox" {
		t.Fatalf("expected task from preset browser_kernel=camoufox, got %v", fromPrs["browser_kernel"])
	}
}
