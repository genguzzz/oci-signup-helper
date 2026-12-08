package browser

import (
	"testing"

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
