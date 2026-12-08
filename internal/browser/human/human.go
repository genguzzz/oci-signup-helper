// Package human ports backend/human_input.py: human-like mouse, keyboard and timing helpers
// built only on native mouse, keyboard and locator calls (zero JavaScript evaluation).
//
// Every helper degrades gracefully against test doubles that do not implement bounding boxes or
// low-level mouse moves, as the Python helpers do.
package human

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

const maxTrackedPages = 64

const shiftChars = "~!@#$%^&*()_+{}|:\"<>?"

// Bounded cursor position cache keyed by page identity so the session and the captcha solver
// share one continuous cursor trail.
var (
	cursorMu    sync.Mutex
	cursorPos   = map[any][2]float64{}
	cursorOrder []any
)

// ---------------------------------------------------------------- random helpers (Python random)

func uniform(a, b float64) float64 { return a + (b-a)*rand.Float64() }

func gauss(mu, sigma float64) float64 { return mu + sigma*rand.NormFloat64() }

func triangular(low, high, mode float64) float64 {
	if high == low {
		return low
	}
	u := rand.Float64()
	c := (mode - low) / (high - low)
	if u > c {
		u = 1.0 - u
		c = 1.0 - c
		low, high = high, low
	}
	return low + (high-low)*math.Sqrt(u*c)
}

func round2(v float64) float64 { return math.RoundToEven(v*100) / 100 }
func round1(v float64) float64 { return math.RoundToEven(v*10) / 10 }

// JitterMs returns a naturally jittered millisecond duration around baseMs (jitter_ms).
func JitterMs(baseMs int, ratio float64, floorMs int) int {
	if baseMs <= 0 {
		return 0
	}
	r := math.Max(0.0, math.Min(0.8, ratio))
	spread := math.Max(1.0, float64(baseMs)*r)
	val := triangular(float64(baseMs)-spread, float64(baseMs)+spread, float64(baseMs))
	out := int(math.RoundToEven(val))
	if out < floorMs {
		return floorMs
	}
	return out
}

// PickBoxPoint chooses a human-like click point inside box: a clipped Gaussian around the middle,
// clamped to the inner 22%..78% region. Returns (absX, absY, relX, relY).
func PickBoxPoint(box dom.Box) (float64, float64, float64, float64) {
	w := math.Max(1.0, box.Width)
	h := math.Max(1.0, box.Height)
	rx := math.Max(0.22, math.Min(0.78, gauss(0.5, 0.13)))
	ry := math.Max(0.22, math.Min(0.78, gauss(0.5, 0.13)))
	relX := round2(w * rx)
	relY := round2(h * ry)
	return round2(box.X + relX), round2(box.Y + relY), relX, relY
}

func minJerk(t float64) float64 { return t * t * t * (10.0 + t*(-15.0+6.0*t)) }

// Point is a cursor position.
type Point struct{ X, Y float64 }

// BezierPath generates a smooth human-like cubic Bézier cursor trajectory (bezier_path).
// steps <= 0 picks a Fitts-like step count.
func BezierPath(start, end Point, steps int) []Point {
	x0, y0, x3, y3 := start.X, start.Y, end.X, end.Y
	dx, dy := x3-x0, y3-y0
	dist := math.Hypot(dx, dy)
	if dist < 2.0 {
		return []Point{{round1(x3), round1(y3)}}
	}
	if steps <= 0 {
		steps = int(math.Max(8, math.Min(28, float64(int(math.RoundToEven(7+math.Sqrt(dist)*0.75))))))
	}
	if steps < 2 {
		steps = 2
	}
	px, py := -dy/dist, dx/dist
	arcSign := 1.0
	if rand.IntN(2) == 0 {
		arcSign = -1.0
	}
	arcMag := math.Min(90.0, dist*uniform(0.08, 0.24)) * arcSign
	t1 := uniform(0.22, 0.42)
	t2 := uniform(0.58, 0.80)
	c1x := x0 + dx*t1 + px*arcMag*uniform(0.6, 1.15)
	c1y := y0 + dy*t1 + py*arcMag*uniform(0.6, 1.15)
	c2x := x0 + dx*t2 + px*arcMag*uniform(0.25, 0.85)
	c2y := y0 + dy*t2 + py*arcMag*uniform(0.25, 0.85)

	overshoot := dist > 180.0 && rand.Float64() < 0.35
	tx, ty := x3, y3
	if overshoot {
		ov := uniform(3.0, 9.0)
		tx = x3 + (dx/dist)*ov + uniform(-2.0, 2.0)
		ty = y3 + (dy/dist)*ov + uniform(-2.0, 2.0)
	}
	pts := make([]Point, 0, steps+2)
	for i := 1; i <= steps; i++ {
		u := minJerk(float64(i) / float64(steps))
		inv := 1.0 - u
		bx := inv*inv*inv*x0 + 3.0*inv*inv*u*c1x + 3.0*inv*u*u*c2x + u*u*u*tx
		by := inv*inv*inv*y0 + 3.0*inv*inv*u*c1y + 3.0*inv*u*u*c2y + u*u*u*ty
		if i < steps {
			tremor := math.Sin(math.Pi*(float64(i)/float64(steps))) * 1.1
			bx += uniform(-tremor, tremor)
			by += uniform(-tremor, tremor)
		}
		pts = append(pts, Point{round1(bx), round1(by)})
	}
	if overshoot {
		midX := (tx+x3)/2.0 + uniform(-0.8, 0.8)
		midY := (ty+y3)/2.0 + uniform(-0.8, 0.8)
		pts = append(pts, Point{round1(midX), round1(midY)}, Point{round1(x3), round1(y3)})
	} else {
		pts[len(pts)-1] = Point{round1(x3), round1(y3)}
	}
	return pts
}

func getCursor(page any) Point {
	cursorMu.Lock()
	if p, ok := cursorPos[page]; ok {
		touchLocked(page)
		cursorMu.Unlock()
		return Point{p[0], p[1]}
	}
	cursorMu.Unlock()
	init := Point{round1(uniform(220.0, 860.0)), round1(uniform(140.0, 520.0))}
	setCursor(page, init)
	return init
}

func touchLocked(page any) {
	for i, k := range cursorOrder {
		if k == page {
			cursorOrder = append(cursorOrder[:i], cursorOrder[i+1:]...)
			break
		}
	}
	cursorOrder = append(cursorOrder, page)
}

func setCursor(page any, p Point) {
	cursorMu.Lock()
	defer cursorMu.Unlock()
	cursorPos[page] = [2]float64{p.X, p.Y}
	touchLocked(page)
	for len(cursorOrder) > maxTrackedPages {
		delete(cursorPos, cursorOrder[0])
		cursorOrder = cursorOrder[1:]
	}
}

func mouseOf(page dom.Page) any {
	if page == nil {
		return nil
	}
	return page.Mouse()
}

func keyboardOf(page dom.Page) any {
	if page == nil {
		return nil
	}
	return page.Keyboard()
}

// SupportsMouseMove reports whether page.mouse.move is available.
func SupportsMouseMove(page dom.Page) bool {
	_, ok := mouseOf(page).(dom.MouseMover)
	return ok
}

func supportsMouseButtons(page dom.Page) bool {
	_, ok := mouseOf(page).(dom.MouseButtons)
	return ok
}

// KeystrokeDelaysMs computes realistic per-character inter-keystroke delays (keystroke_delays_ms).
// mode is "text", "card", "phone" or "complex".
func KeystrokeDelaysMs(value string, baseDelayMs int, mode string) []int {
	if value == "" {
		return []int{}
	}
	base := math.Max(25.0, float64(baseDelayMs))
	runes := []rune(value)
	delays := make([]int, 0, len(runes))
	for idx, ch := range runes {
		factor := math.Exp(gauss(0.0, 0.28))
		factor = math.Max(0.55, math.Min(2.1, factor))
		ms := base * factor
		if isPyUpper(ch) || strings.ContainsRune(shiftChars, ch) {
			ms += uniform(18.0, 68.0)
		} else if strings.ContainsRune(" @.-_", ch) {
			ms += uniform(28.0, 95.0)
		}
		switch {
		case mode == "card" && idx > 0 && idx%4 == 0:
			ms += uniform(160.0, 390.0)
		case mode == "phone" && idx > 0 && (idx == 3 || idx == 6):
			ms += uniform(90.0, 210.0)
		case mode == "complex" && (unicode.IsDigit(ch) || strings.ContainsRune(shiftChars, ch)):
			ms += uniform(22.0, 75.0)
		}
		if idx > 0 && rand.Float64() < 0.05 {
			ms += uniform(70.0, 175.0)
		}
		d := int(math.RoundToEven(ms))
		if d < 18 {
			d = 18
		}
		delays = append(delays, d)
	}
	return delays
}

func isPyUpper(ch rune) bool { return unicode.IsUpper(ch) }

// Input is the HumanInput driver: native human-like mouse, keyboard and pause helpers.
type Input struct {
	WaitScale float64
	// Sleep replaces time.Sleep (the session passes its command-serving sleep).
	Sleep func(time.Duration)
	// CheckControl is called before every pause and click; the session's hook panics with its
	// control signals (stop / pause / stage redirect), exactly as the Python hook raises.
	CheckControl func()
	// ViewportWidth / ViewportHeight override the visible page size in CSS pixels, used to decide
	// whether an element needs scrolling. Zero means the page's own viewport (dom.Viewporter), or
	// the headed default (1440x878) when it has none.
	ViewportWidth  float64
	ViewportHeight float64
	// Debug, when set, receives a one-line note for each scroll/click/type (verbose action log).
	Debug func(string)
}

// New returns an Input with the given wait scale.
func New(waitScale float64) *Input {
	return &Input{WaitScale: math.Max(0.0, waitScale)}
}

func (h *Input) sleepMs(ms float64) {
	if h.CheckControl != nil {
		h.CheckControl()
	}
	scaled := (math.Max(0.0, ms) / 1000.0) * h.WaitScale
	if scaled < 0.002 {
		return
	}
	d := time.Duration(scaled * float64(time.Second))
	if h.Sleep != nil {
		h.Sleep(d)
	} else {
		time.Sleep(d)
	}
}

// Pause sleeps for a randomized human pause in [minMs, maxMs].
func (h *Input) Pause(minMs, maxMs int) {
	lo := minMs
	if lo < 0 {
		lo = 0
	}
	hi := maxMs
	if hi < lo {
		hi = lo
	}
	if hi <= 0 {
		return
	}
	h.sleepMs(uniform(float64(lo), float64(hi)))
}

// MoveTo moves page.mouse along a curved human trajectory to (tx, ty).
func (h *Input) MoveTo(page dom.Page, tx, ty float64) {
	mover, ok := mouseOf(page).(dom.MouseMover)
	if !ok {
		return
	}
	start := getCursor(page)
	pts := BezierPath(start, Point{tx, ty}, 0)
	n := len(pts)
	for i, p := range pts {
		if err := mover.Move(p.X, p.Y); err != nil {
			return
		}
		setCursor(page, p)
		if n > 1 && i < n-1 {
			edge := 1.0 + 0.6*math.Abs(float64(i)/float64(n-1)-0.5)
			h.sleepMs(uniform(6.0, 16.0) * edge)
		}
	}
}

// IdleWander makes a subtle mouse movement after page load.
func (h *Input) IdleWander(page dom.Page) {
	if !SupportsMouseMove(page) {
		return
	}
	cur := getCursor(page)
	tx := math.Max(120.0, math.Min(1120.0, cur.X+uniform(-180.0, 180.0)))
	ty := math.Max(100.0, math.Min(740.0, cur.Y+uniform(-120.0, 120.0)))
	h.MoveTo(page, tx, ty)
	h.Pause(90, 240)
}

// ClickPoint moves to near (x, y) with jitter and clicks with a realistic hold.
func (h *Input) ClickPoint(page dom.Page, x, y, jitterPx float64) error {
	tx := x + uniform(-jitterPx, jitterPx)
	ty := y + uniform(-jitterPx, jitterPx)
	m := mouseOf(page)
	if m == nil {
		return nil
	}
	if buttons, ok := m.(dom.MouseButtons); ok && SupportsMouseMove(page) {
		h.MoveTo(page, tx, ty)
		h.Pause(35, 110)
		if err := buttons.Down(); err != nil {
			return err
		}
		h.Pause(45, 115)
		if err := buttons.Up(); err != nil {
			return err
		}
		setCursor(page, Point{tx, ty})
	} else if clicker, ok := m.(dom.MouseClicker); ok {
		return clicker.Click(tx, ty)
	}
	return nil
}

// ClickOpts are the optional click_locator arguments.
type ClickOpts struct {
	Timeout     float64 // ms, default 10000
	Force       bool
	NoWaitAfter bool
	// NoScroll skips the wheel scroll before the click (the caller already scrolled a container).
	NoScroll bool
}

// ClickLocator clicks loc after moving along a curved path to a non-center interior point.
func (h *Input) ClickLocator(page dom.Page, loc dom.Locator, o ClickOpts) error {
	if h.CheckControl != nil {
		h.CheckControl()
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 10_000
	}
	if !o.NoScroll {
		h.ScrollIntoView(page, loc)
	}

	box, err := loc.BoundingBox(math.Min(timeout, 2500))
	if err != nil {
		box = nil
	}
	holdMs := int(math.RoundToEven(uniform(45.0, 125.0)))
	var rel *dom.Box
	if box != nil && box.Width >= 4.0 && box.Height >= 4.0 && SupportsMouseMove(page) {
		ax, ay, rx, ry := PickBoxPoint(*box)
		h.MoveTo(page, ax, ay)
		h.Pause(35, 115)
		rel = &dom.Box{X: rx, Y: ry}
	}
	opts := dom.ClickOptions{Timeout: timeout, Force: o.Force, NoWaitAfter: o.NoWaitAfter}
	if rel != nil {
		opts.Position = rel
		opts.HasDelay = true
		if h.WaitScale < 1.0 {
			opts.Delay = float64(int(math.RoundToEven(float64(holdMs) * math.Min(1.0, h.WaitScale))))
		} else {
			opts.Delay = float64(holdMs)
		}
	}
	if h.Debug != nil {
		h.Debug(fmt.Sprintf("click: force=%t pos=%t", o.Force, rel != nil))
	}
	err = loc.Click(opts)
	if err != nil && rel != nil && !o.Force && !o.NoWaitAfter && dom.IsTimeout(err) {
		// The offset click with a hold can wait out its timeout inside some iframes (seen on the
		// CyberSource card-brand label) where a plain click goes through at once. The human
		// touch is a nicety; do not fail the action over it. Only after a timeout, and never for
		// NoWaitAfter clicks (submit buttons): the first click may already have gone through.
		if h.Debug != nil {
			h.Debug("click: offset click timed out, retrying a plain click")
		}
		plain := dom.ClickOptions{Timeout: math.Min(timeout, 5000)}
		if err2 := loc.Click(plain); err2 == nil {
			return nil
		}
	}
	return err
}

// Hover wheels loc into view if needed and moves the cursor onto it along a curved path.
func (h *Input) Hover(page dom.Page, loc dom.Locator) {
	h.ScrollIntoView(page, loc)
	if !SupportsMouseMove(page) {
		return
	}
	if box, err := loc.BoundingBox(2000); err == nil && box != nil && box.Width >= 4 && box.Height >= 4 {
		ax, ay, _, _ := PickBoxPoint(*box)
		h.MoveTo(page, ax, ay)
	}
}

// ScrollIntoView brings loc into the middle band of the viewport with mouse-wheel steps, the way
// a person scrolls: the cursor goes over the element's column (so the wheel scrolls the container
// under it, e.g. the payment form inside its iframe), then the wheel turns in uneven notches.
// It does nothing when the element is already comfortably visible. Pages without a wheel (test
// doubles) fall back to Playwright's instant scroll.
func (h *Input) ScrollIntoView(page dom.Page, loc dom.Locator) {
	h.ScrollIntoViewWithin(page, loc, nil)
}

// ScrollIntoViewWithin is ScrollIntoView for an element inside a scrolling container (a dropdown
// list): the visible band is the container's box clipped to the viewport, and the wheel turns
// with the cursor over the container.
func (h *Input) ScrollIntoViewWithin(page dom.Page, loc, container dom.Locator) {
	wheel, ok := mouseOf(page).(dom.MouseWheeler)
	if !ok || !SupportsMouseMove(page) {
		_ = loc.ScrollIntoViewIfNeeded(3000)
		return
	}
	vw, vh := h.ViewportWidth, h.ViewportHeight
	if vw <= 0 || vh <= 0 {
		vw, vh = 1440, 878
		if vp, ok := page.(dom.Viewporter); ok {
			if w, hh, ok := vp.Viewport(); ok {
				vw, vh = w, hh
			}
		}
	}
	box, err := loc.BoundingBox(2000)
	if err != nil || box == nil || box.Height <= 0 {
		return // not laid out; the click's own actionability handles it
	}
	// Visible band: the viewport with a margin, narrowed to the container (an open menu) if given.
	top, bottom, left, right := 10.0, vh-10, 10.0, vw-10
	if container != nil {
		if cb, err := container.BoundingBox(1500); err == nil && cb != nil && cb.Height > 0 {
			top, bottom = math.Max(top, cb.Y+4), math.Min(bottom, cb.Y+cb.Height-4)
			left, right = math.Max(left, cb.X+8), math.Min(right, cb.X+cb.Width-8)
		}
	}
	if bottom-top < 10 || (box.Y >= top && box.Y+box.Height <= bottom) {
		return // already on screen; leave the page alone (page scroll closes open dropdowns)
	}
	// Wheel toward the target in short bursts, re-measuring the element after each burst. A list
	// can end before the computed distance is covered (the country menu holds ~250 entries); further
	// notches would then chain to the page and close the menu, so stop as soon as the element is in
	// the band, stops moving (the container hit its end, or the wheel scrolls another container,
	// e.g. inside the payment iframe — the click's own scroll finalises that), or the remaining
	// distance changes sign. The burst count is capped, so it never oscillates.
	center := func(b *dom.Box) float64 { return (b.Y + b.Height/2) - (top + (bottom-top)*0.45) }
	delta := center(box)
	x := math.Max(left, math.Min(right, box.X+box.Width/2))
	y := math.Max(top+6, math.Min(bottom-6, box.Y+box.Height/2))
	h.MoveTo(page, x, y)
	h.Pause(60, 160)
	if h.Debug != nil {
		h.Debug(fmt.Sprintf("scroll: y=%.0f band=[%.0f,%.0f] delta=%.0f", box.Y, top, bottom, delta))
	}
	const notchesPerBurst, maxBursts = 2, 16
	for burst := 0; burst < maxBursts && math.Abs(delta) > 4; burst++ {
		remaining := delta
		for n := 0; n < notchesPerBurst && math.Abs(remaining) > 4; n++ {
			step := math.Min(uniform(90, 160), math.Abs(remaining))
			if remaining < 0 {
				step = -step
			}
			if wheel.Wheel(0, step) != nil {
				return
			}
			remaining -= step
			h.Pause(18, 55)
		}
		nb, err := loc.BoundingBox(1500)
		if err != nil || nb == nil || nb.Height <= 0 {
			return
		}
		if nb.Y >= top && nb.Y+nb.Height <= bottom {
			return // in the band
		}
		if math.Abs(nb.Y-box.Y) < 1 {
			if h.Debug != nil {
				h.Debug(fmt.Sprintf("scroll: stopped, element did not move (y=%.0f)", nb.Y))
			}
			return // the container is at its end (or the wheel scrolls something else)
		}
		next := center(nb)
		if (next < 0) != (delta < 0) {
			return // passed the target; do not turn back
		}
		box, delta = nb, next
	}
}

func (h *Input) clearIfNonEmpty(page dom.Page, loc dom.Locator) error {
	existing, err := loc.InputValue(1500)
	if err != nil || existing == "" {
		return nil
	}
	if presser, ok := keyboardOf(page).(dom.KeyPresser); ok {
		combo := "Control+a"
		if runtime.GOOS == "darwin" {
			combo = "Meta+a"
		}
		if presser.Press(combo) == nil {
			h.Pause(35, 95)
			if presser.Press("Backspace") == nil {
				h.Pause(45, 120)
				if v, err := loc.InputValue(1000); err == nil && v == "" {
					return nil
				}
			}
		}
	}
	if err := loc.Fill("", 0); err != nil {
		return err
	}
	h.Pause(30, 80)
	return nil
}

// TypeOpts are the optional type_text arguments.
type TypeOpts struct {
	BaseDelayMs      int // default 75
	Mode             string
	KeepExistingText bool // clear_existing=False
}

// ErrNoTyping is returned when neither the locator nor the keyboard can type.
var ErrNoTyping = errors.New("Neither locator.type nor page.keyboard.type is available")

// TypeText types value with a human-like variable cadence. With loc it clicks the field first and
// clears existing text without calling fill("") on empty inputs; with loc == nil it types into
// whatever has focus.
func (h *Input) TypeText(page dom.Page, loc dom.Locator, value string, o TypeOpts) error {
	base := o.BaseDelayMs
	if base == 0 {
		base = 75
	}
	mode := o.Mode
	if mode == "" {
		mode = "text"
	}
	if loc != nil {
		if err := h.ClickLocator(page, loc, ClickOpts{Timeout: 10_000}); err != nil {
			return err
		}
		h.Pause(60, 170)
		if !o.KeepExistingText {
			if err := h.clearIfNonEmpty(page, loc); err != nil {
				return err
			}
		}
	}
	if h.Debug != nil {
		// Length and mode only: the value may be a password or card number.
		h.Debug(fmt.Sprintf("type: %d chars mode=%s field=%t", len([]rune(value)), mode, loc != nil))
	}
	delays := KeystrokeDelaysMs(value, base, mode)
	kb := keyboardOf(page)
	typer, hasType := kb.(dom.KeyTyper)
	_, hasUpDown := kb.(dom.KeyUpDowner)
	native := hasType && hasUpDown
	for idx, ch := range []rune(value) {
		if idx > 0 {
			h.sleepMs(float64(delays[idx]))
		}
		s := string(ch)
		var err error
		switch {
		case native:
			hold := float64(int(math.RoundToEven(uniform(22.0, 62.0) * math.Min(1.0, h.WaitScale))))
			err = typer.Type(s, hold)
		case loc != nil:
			err = loc.Type(s, 0)
		case hasType:
			err = typer.Type(s, 0)
		default:
			err = ErrNoTyping
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Click is human_click: a one-shot human click for stateless helpers (captcha solver). It stays
// fast against test doubles without mouse.move.
func Click(page dom.Page, loc dom.Locator, timeoutMs float64, waitScale float64) error {
	eff := waitScale
	if !SupportsMouseMove(page) {
		eff = 0.0
	}
	return New(eff).ClickLocator(page, loc, ClickOpts{Timeout: timeoutMs})
}
