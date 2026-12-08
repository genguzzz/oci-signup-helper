package human

// Port of the human-input parts of tests/test_human_and_stealth.py.

import (
	"math"
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
)

func TestBezierPathSmoothCurvedAndReachesTarget(t *testing.T) {
	pts := BezierPath(Point{100, 120}, Point{620, 480}, 0)
	if len(pts) < 10 || pts[len(pts)-1] != (Point{620, 480}) {
		t.Fatal(len(pts), pts[len(pts)-1])
	}
	x0, y0, x1, y1 := 100.0, 120.0, 620.0, 480.0
	maxDev := 0.0
	for _, p := range pts[:len(pts)-1] {
		d := math.Abs((y1-y0)*p.X-(x1-x0)*p.Y+x1*y0-y1*x0) / math.Hypot(y1-y0, x1-x0)
		maxDev = math.Max(maxDev, d)
	}
	if maxDev <= 1.0 {
		t.Fatal("path is a straight line")
	}
	if got := BezierPath(Point{50, 50}, Point{50.5, 50.5}, 0); len(got) != 1 || got[0] != (Point{50.5, 50.5}) {
		t.Fatal(got)
	}
}

func TestPickBoxPointStaysInInnerRegionAndVaries(t *testing.T) {
	b := dom.Box{X: 100, Y: 200, Width: 200, Height: 50}
	seen := map[[2]float64]bool{}
	for range 40 {
		ax, ay, rx, ry := PickBoxPoint(b)
		if rx < 44 || rx > 156 || ry < 11 || ry > 39 || math.Abs(ax-(100+rx)) >= 0.05 || math.Abs(ay-(200+ry)) >= 0.05 {
			t.Fatal(ax, ay, rx, ry)
		}
		seen[[2]float64{rx, ry}] = true
	}
	if len(seen) <= 10 {
		t.Fatal("always the same point")
	}
}

func TestKeystrokeDelaysHaveNaturalVarianceAndCardGroupPauses(t *testing.T) {
	d := KeystrokeDelaysMs("Alex.Rivera@example.com", 75, "text")
	set := map[int]bool{}
	for _, v := range d {
		set[v] = true
	}
	if len(d) != len("Alex.Rivera@example.com") || len(set) <= 5 {
		t.Fatal(d)
	}
	// Averaged over runs: group boundaries (4, 8, 12) are slower than intra-group digits.
	var group, inner float64
	for range 20 {
		c := KeystrokeDelaysMs("4111111111111111", 90, "card")
		if len(c) != 16 {
			t.Fatal(len(c))
		}
		group += float64(c[4]+c[8]+c[12]) / 3
		inner += float64(c[1]+c[2]+c[3]+c[5]+c[6]+c[7]) / 6
	}
	if group/20 <= inner/20+80 {
		t.Fatal(group/20, inner/20)
	}
}

func TestJitterMsBounds(t *testing.T) {
	set := map[int]bool{}
	for range 50 {
		v := JitterMs(1000, 0.2, 10)
		if v < 800 || v > 1200 {
			t.Fatal(v)
		}
		set[v] = true
	}
	if len(set) <= 5 || JitterMs(0, 0.22, 10) != 0 {
		t.Fatal("jitter")
	}
}

type moveMouse struct{ moves *[]Point }

func (m moveMouse) Move(x, y float64) error { *m.moves = append(*m.moves, Point{x, y}); return nil }

type movePage struct {
	*domtest.FakePage
	mouse moveMouse
}

func (p *movePage) Mouse() any { return p.mouse }

type boxedLoc struct {
	domtest.ErrLocator
	clicks *[]dom.ClickOptions
}

func (boxedLoc) ScrollIntoViewIfNeeded(float64) error { return nil }
func (boxedLoc) BoundingBox(float64) (*dom.Box, error) {
	return &dom.Box{X: 300, Y: 400, Width: 160, Height: 40}, nil
}
func (l boxedLoc) Click(o dom.ClickOptions) error { *l.clicks = append(*l.clicks, o); return nil }
func (boxedLoc) IsEnabled(float64) (bool, error)  { return true, nil }

func TestHumanClickLocatorMovesMouseAlongPathAndClicksOffset(t *testing.T) {
	var moves []Point
	var clicks []dom.ClickOptions
	page := &movePage{FakePage: domtest.NewFakePage(""), mouse: moveMouse{&moves}}
	if err := New(0).ClickLocator(page, boxedLoc{clicks: &clicks}, ClickOpts{Timeout: 5000}); err != nil {
		t.Fatal(err)
	}
	// One press at the chosen point, without Playwright's hit-target retries (they re-scroll).
	if len(moves) < 5 || len(clicks) != 1 || clicks[0].Position == nil || !clicks[0].HasDelay || !clicks[0].Force {
		t.Fatal(len(moves), clicks)
	}
	pos := clicks[0].Position
	if pos.X < 30 || pos.X > 130 || pos.Y < 8 || pos.Y > 32 {
		t.Fatal(pos)
	}
	last := moves[len(moves)-1]
	if math.Abs(last.X-(300+pos.X)) >= 0.2 || math.Abs(last.Y-(400+pos.Y)) >= 0.2 {
		t.Fatal(last, pos)
	}
}

type event struct {
	kind, val string
}

type typingLoc struct {
	domtest.ErrLocator
	val    *string
	events *[]event
}

func (typingLoc) ScrollIntoViewIfNeeded(float64) error { return nil }
func (typingLoc) BoundingBox(float64) (*dom.Box, error) {
	return nil, dom.ErrUnsupported
}
func (l typingLoc) Click(dom.ClickOptions) error {
	*l.events = append(*l.events, event{"click", ""})
	return nil
}
func (l typingLoc) InputValue(float64) (string, error) { return *l.val, nil }
func (l typingLoc) Fill(v string, _ float64) error {
	*l.events = append(*l.events, event{"fill", v})
	*l.val = v
	return nil
}

type typingKeyboard struct {
	val    *string
	events *[]event
}

func (k typingKeyboard) Press(key string) error {
	*k.events = append(*k.events, event{"press", key})
	if key == "Backspace" {
		*k.val = ""
	}
	return nil
}
func (k typingKeyboard) Down(key string) error {
	*k.events = append(*k.events, event{"press", key})
	if key == "Backspace" {
		*k.val = ""
	}
	return nil
}
func (k typingKeyboard) Up(string) error { return nil }
func (k typingKeyboard) Type(ch string, _ float64) error {
	*k.events = append(*k.events, event{"type", ch})
	*k.val += ch
	return nil
}

type kbPage struct {
	*domtest.FakePage
	kb typingKeyboard
}

func (p *kbPage) Keyboard() any { return p.kb }
func (p *kbPage) Mouse() any    { return nil }

func TestHumanTypeTextSkipsFillOnEmptyAndClearsNonEmptyWithKeyboard(t *testing.T) {
	var events []event
	val := ""
	page := &kbPage{FakePage: domtest.NewFakePage(""), kb: typingKeyboard{&val, &events}}
	if err := New(0).TypeText(page, typingLoc{val: &val, events: &events}, "hi", TypeOpts{BaseDelayMs: 60}); err != nil {
		t.Fatal(err)
	}
	if val != "hi" {
		t.Fatal(val)
	}
	for _, e := range events {
		if e.kind == "fill" || e.kind == "press" {
			t.Fatal("touched an empty field", events)
		}
	}
	events = nil
	val = "old"
	if err := New(0).TypeText(page, typingLoc{val: &val, events: &events}, "new", TypeOpts{BaseDelayMs: 60}); err != nil {
		t.Fatal(err)
	}
	backspace := false
	for _, e := range events {
		if e.kind == "fill" {
			t.Fatal("used fill", events)
		}
		backspace = backspace || (e.kind == "press" && e.val == "Backspace")
	}
	if val != "new" || !backspace {
		t.Fatal(val, events)
	}
}
