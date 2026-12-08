package human

import (
	"errors"
	"math"
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
)

// listSim is a scroll container: the wheel moves the element up until the list hits its end.
type listSim struct {
	y, minY float64 // element top; the lowest top the list can reach (its end)
	wheeled float64
	notches int
}

type wheelMouse struct{ sim *listSim }

func (wheelMouse) Move(x, y float64) error { return nil }
func (m wheelMouse) Wheel(_, dy float64) error {
	m.sim.notches++
	m.sim.wheeled += dy
	m.sim.y = math.Max(m.sim.minY, m.sim.y-dy)
	return nil
}

type wheelPage struct {
	*domtest.FakePage
	sim *listSim
}

func (p *wheelPage) Mouse() any { return wheelMouse{p.sim} }

type simLoc struct {
	domtest.ErrLocator
	sim *listSim
}

func (l simLoc) BoundingBox(float64) (*dom.Box, error) {
	return &dom.Box{X: 300, Y: l.sim.y, Width: 200, Height: 30}, nil
}

func TestScrollStopsWhenTheListHitsItsEnd(t *testing.T) {
	// The element is far below the band, but the list can only scroll it up to y=2000 (still
	// off-screen): the wheel must stop once the element stops moving instead of spinning out the
	// full distance (which chains to the page and closes a dropdown).
	sim := &listSim{y: 4000, minY: 3700}
	page := &wheelPage{FakePage: domtest.NewFakePage(""), sim: sim}
	New(0).ScrollIntoView(page, simLoc{sim: sim})
	if sim.y != 3700 {
		t.Fatal("did not reach the list end", sim.y)
	}
	// 300 px to the end, plus at most the burst that hit it and one burst that saw no movement
	// (the single-pass wheel would turn ~3500 px here).
	if sim.wheeled > 300+4*160 {
		t.Fatalf("kept wheeling past the list end: %.0f px in %d notches", sim.wheeled, sim.notches)
	}
}

func TestScrollReachesTheBandOverSeveralBursts(t *testing.T) {
	sim := &listSim{y: 3000, minY: -1e9}
	page := &wheelPage{FakePage: domtest.NewFakePage(""), sim: sim}
	New(0).ScrollIntoView(page, simLoc{sim: sim})
	if sim.y < 10 || sim.y+30 > 868 {
		t.Fatal("element not in the band", sim.y)
	}
}

type smallViewportPage struct{ wheelPage }

func (smallViewportPage) Viewport() (float64, float64, bool) { return 800, 400, true }

func TestScrollUsesThePagesOwnViewport(t *testing.T) {
	// y=500 is on screen in the 878-high default but below a 400-high page viewport.
	sim := &listSim{y: 500, minY: -1e9}
	page := &smallViewportPage{wheelPage{FakePage: domtest.NewFakePage(""), sim: sim}}
	New(0).ScrollIntoView(page, simLoc{sim: sim})
	if sim.notches == 0 || sim.y+30 > 390 {
		t.Fatal("did not scroll into the page viewport", sim.y, sim.notches)
	}
}

type failingClickLoc struct {
	domtest.ErrLocator
	err    error
	clicks *[]dom.ClickOptions
}

func (failingClickLoc) ScrollIntoViewIfNeeded(float64) error { return nil }
func (failingClickLoc) BoundingBox(float64) (*dom.Box, error) {
	return &dom.Box{X: 300, Y: 400, Width: 160, Height: 40}, nil
}
func (l failingClickLoc) Click(o dom.ClickOptions) error {
	*l.clicks = append(*l.clicks, o)
	if len(*l.clicks) == 1 {
		return l.err
	}
	return nil
}

func TestPlainClickFallbackOnlyAfterATimeoutAndNeverForNoWaitAfter(t *testing.T) {
	var moves []Point
	page := &movePage{FakePage: domtest.NewFakePage(""), mouse: moveMouse{&moves}}
	cases := []struct {
		name      string
		err       error
		noWait    bool
		wantCalls int
		wantErr   bool
	}{
		{"timeout falls back", dom.ErrTimeout, false, 2, false},
		{"other error does not", errors.New("element detached"), false, 1, true},
		{"submit never retried", dom.ErrTimeout, true, 1, true},
	}
	for _, c := range cases {
		var clicks []dom.ClickOptions
		var notes []string
		h := New(0)
		h.Debug = func(m string) { notes = append(notes, m) }
		err := h.ClickLocator(page, failingClickLoc{err: c.err, clicks: &clicks}, ClickOpts{Timeout: 5000, NoWaitAfter: c.noWait})
		if len(clicks) != c.wantCalls || (err != nil) != c.wantErr {
			t.Fatalf("%s: clicks=%d err=%v", c.name, len(clicks), err)
		}
		if c.wantCalls == 2 && notes[len(notes)-1] != "click: offset click timed out, retrying a plain click" {
			t.Fatalf("%s: no fallback debug line: %v", c.name, notes)
		}
	}
}
