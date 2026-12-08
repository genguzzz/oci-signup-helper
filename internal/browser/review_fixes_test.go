package browser

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/catalog"
)

func TestDebugLinesGoToTheLiveViewWithoutAStateSave(t *testing.T) {
	saves, lives := 0, 0
	s := newTestSession(t, SessionConfig{
		TaskID:      "t-debug",
		OnState:     func(browserapi.State) { saves++ },
		OnLiveState: func(browserapi.State) { lives++ },
	})
	s.human.Debug("click: force=false pos=true")
	if saves != 0 || lives != 1 {
		t.Fatalf("debug line: saves=%d lives=%d, want 0/1", saves, lives)
	}
	s.emit("info", "real event")
	if saves != 1 {
		t.Fatalf("info line must notify state once, got %d", saves)
	}
}

func TestSafeExtractRejectsWritesThroughArchiveSymlinks(t *testing.T) {
	// "a" -> "." and "l" -> "a/a/a/../.." both pass the textual check ("l" cleans to "a"), but
	// really "l" is dest's grandparent: writing "l/pwned" must not escape.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: ".", Mode: 0o777})
	_ = tw.WriteHeader(&tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "a/a/a/../..", Mode: 0o777})
	_ = tw.WriteHeader(&tar.Header{Name: "l/pwned", Typeflag: tar.TypeReg, Size: 3, Mode: 0o644})
	_, _ = tw.Write([]byte("pwn"))
	_ = tw.Close()
	_ = gz.Close()
	dir := filepath.Join(t.TempDir(), "x", "y")
	_ = os.MkdirAll(dir, 0o755)
	archive := filepath.Join(dir, "evil.tar.gz")
	_ = os.WriteFile(archive, buf.Bytes(), 0o644)
	out := filepath.Join(dir, "out")
	_ = os.Mkdir(out, 0o755)
	err := safeExtractTarGz(archive, out)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("malicious archive accepted: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "..", "pwned")); statErr == nil {
		t.Fatal("file written outside the destination")
	}
}

func TestDebugRejectsANonNumericFrameIndex(t *testing.T) {
	_, err := RunExtendedDebugAction(nil, domtest.NewFakePage(""), map[string]any{"action": "screenshot_b64", "frame_index": "top"})
	if _, ok := err.(*DebugActionError); !ok {
		t.Fatalf("want a DebugActionError (400), got %v", err)
	}
	for _, ok := range []any{nil, "", "2", 1.0} {
		if err := checkFrameIndex(ok); err != nil {
			t.Fatalf("%v rejected: %v", ok, err)
		}
	}
}

func TestEveryCatalogCountryHasAnISOCodeForTheGeoCheck(t *testing.T) {
	for _, c := range catalog.Countries {
		if countryISO2[strings.ToLower(c["name"])] == "" {
			t.Errorf("countryISO2 lacks %q", c["name"])
		}
	}
}

func TestPaymentBlocksOnACardWithMissingFields(t *testing.T) {
	card := maps.Clone(sampleCard)
	delete(card, "cvv")
	card["exp_year"] = ""
	page := domtest.NewFakePage("success")
	s := newTestSession(t, SessionConfig{
		TaskID: "task-nocvv", Card: card, Options: opts(true), ScreenshotsDir: filepath.Join(t.TempDir(), "shots"),
		RunID: "run-nocvv", Mail: fakeMail{}, Launcher: singlePage(page),
	})
	s.Start()
	defer s.Stop()
	waitFor(t, 10*time.Second, func() bool { return s.Snapshot().Blocker != nil })
	snap := s.Snapshot()
	if snap.Blocker == nil || snap.Blocker["stage"] != "stage3_payment" {
		t.Fatalf("expected a payment blocker, got %s %v", snap.Status, snap.Blocker)
	}
	if reason, _ := snap.Blocker["reason"].(string); !strings.Contains(reason, "cvv, exp_year") {
		t.Fatalf("blocker reason %q", reason)
	}
	if page.PaymentFrame != nil {
		t.Fatal("opened the payment form with an incomplete card")
	}
}
