package browser

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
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
