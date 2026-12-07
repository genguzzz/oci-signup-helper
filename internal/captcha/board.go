package captcha

// Port of backend/captcha_solver.py: hCaptcha challenge extraction and actuation using native
// locators only. Everything here runs on the session goroutine that owns the page; the solver
// goroutine goes through the Bridge command queue.
//
// Verified page structure:
//   - Checkbox frame URL contains `frame=checkbox`; challenge frame contains `frame=challenge`.
//   - Tiles are `.task` or `[aria-label^='Challenge Image']` elements with `aria-pressed`
//     flipping `false` -> `true` when selected.
//   - `.button-submit` reads "Skip" with nothing selected, "Next" once tiles are selected,
//     and "Verify" after the first submit.
//   - The solved token lands in `textarea[name='h-captcha-response']`.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/human"
)

const (
	CheckboxFrameMark        = "frame=checkbox"
	ChallengeFrameMark       = "frame=challenge"
	TokenSelector            = "textarea[name='h-captcha-response']"
	ExampleSelector          = ".example-wrapper img, .examples img"
	PlaceholderMaxStddev     = 12.0
	PlaceholderMaxSaturation = 8.0
	TileLoadSeconds          = 8.0
)

// TileSelectors are tried in order.
var TileSelectors = []string{".task", "[aria-label^='Challenge Image']"}

// PromptSelectors are tried in order for the challenge prompt.
var PromptSelectors = []string{".prompt-text", ".challenge-prompt", "body"}

var solverLog = slog.Default().With("logger", "backend.captcha")

// Challenge is one hCaptcha challenge as the model needs to see it.
type Challenge struct {
	Prompt     string
	Tiles      [][]byte
	Examples   [][]byte
	Attempt    int
	Grid       string
	BlankTiles int
}

// ToDict mirrors Challenge.to_dict().
func (c Challenge) ToDict() map[string]any {
	return map[string]any{
		"prompt":        c.Prompt,
		"tile_count":    len(c.Tiles),
		"example_count": len(c.Examples),
		"attempt":       c.Attempt,
		"grid":          c.Grid,
	}
}

// IsFrameAttached reports whether frame exists and has not been detached.
func IsFrameAttached(frame dom.Frame) bool {
	return frame != nil && !frame.IsDetached()
}

// IsChallengeVisible is true only when an hCaptcha challenge frame is visibly open on screen.
// hCaptcha pre-mounts a hidden frame=challenge iframe before the checkbox is clicked; checking the
// iframe element's visibility and box keeps that one from counting as an open challenge.
func IsChallengeVisible(frame dom.Frame) bool {
	if !IsFrameAttached(frame) {
		return false
	}
	el, err := frame.FrameElement()
	if errors.Is(err, dom.ErrUnsupported) {
		return true
	}
	if err != nil || el == nil {
		return false
	}
	vis, err := el.IsVisible()
	if err != nil || !vis {
		return false
	}
	box, err := el.BoundingBox()
	if err != nil || box == nil {
		return false
	}
	if box.Width < 80 || box.Height < 80 {
		return false
	}
	// The pre-mounted frame is parked far off-screen (about -10000 px). An open board can sit
	// partly above or left of a short window, so only reject the far-away parking spot.
	if box.X < -5000 || box.Y < -5000 {
		return false
	}
	return true
}

func pageFrames(page dom.Page) []dom.Frame {
	if page == nil {
		return nil
	}
	return page.Frames()
}

// FindChallengeFrame returns the first attached frame=challenge frame, or nil.
func FindChallengeFrame(page dom.Page) dom.Frame {
	for _, f := range pageFrames(page) {
		if IsFrameAttached(f) && strings.Contains(f.URL(), ChallengeFrameMark) {
			return f
		}
	}
	return nil
}

// FindOpenChallengeFrame returns the challenge frame visibly open on screen, preferring one that
// shows tiles (a solved or reset board can leave more than one frame=challenge iframe), or nil.
func FindOpenChallengeFrame(page dom.Page) dom.Frame {
	var firstOpen dom.Frame
	for _, f := range pageFrames(page) {
		if !(IsFrameAttached(f) && strings.Contains(f.URL(), ChallengeFrameMark) && IsChallengeVisible(f)) {
			continue
		}
		if TileCount(f) > 0 {
			return f
		}
		if firstOpen == nil {
			firstOpen = f
		}
	}
	return firstOpen
}

// TileCount returns the current count of rendered tiles without waiting.
func TileCount(frame dom.Frame) int {
	if !IsFrameAttached(frame) {
		return 0
	}
	for _, sel := range TileSelectors {
		if n, err := frame.Locator(sel).Count(); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// HasCanvasChallenge reports a non-tile interactive canvas challenge.
func HasCanvasChallenge(frame dom.Frame) bool {
	if !IsFrameAttached(frame) {
		return false
	}
	loc := frame.Locator("canvas").First()
	n, err := loc.Count()
	if err != nil || n == 0 {
		return false
	}
	v, err := loc.IsVisible(0)
	return err == nil && v
}

// ClickRefresh clicks the challenge refresh button to request a fresh tile board.
func ClickRefresh(frame dom.Frame) bool {
	if !IsFrameAttached(frame) {
		return false
	}
	page := frame.Page()
	for _, sel := range []string{".refresh.button", "[aria-label*='Refresh']", "[aria-label*='refresh']"} {
		loc := frame.Locator(sel).First()
		if n, err := loc.Count(); err == nil && n > 0 {
			if err := human.Click(page, loc, 5_000, 1.0); err != nil {
				solverLog.Debug("challenge refresh failed", "selector", sel, "err", err)
				continue
			}
			return true
		}
	}
	return false
}

// FindCheckboxFrame returns the first attached frame=checkbox frame, or nil.
func FindCheckboxFrame(page dom.Page) dom.Frame {
	for _, f := range pageFrames(page) {
		if IsFrameAttached(f) && strings.Contains(f.URL(), CheckboxFrameMark) {
			return f
		}
	}
	return nil
}

func pageWait(page dom.Page, ms float64) {
	if page != nil {
		page.WaitForTimeout(ms)
		return
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
}

// WaitForCheckbox waits until the checkbox iframe exists and its #checkbox/#anchor element is
// visible and laid out. The hCaptcha container can be on the page seconds before its checkbox
// frame renders (slow proxies), and clicking then fails without a retry.
func WaitForCheckbox(page dom.Page, timeout time.Duration) bool {
	if timeout < 200*time.Millisecond {
		timeout = 200 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var lastBox *[4]int
	for {
		if frame := FindCheckboxFrame(page); frame != nil {
			for _, sel := range []string{"#checkbox", "#anchor"} {
				loc := frame.Locator(sel).First()
				n, err := loc.Count()
				if err != nil || n == 0 {
					continue
				}
				vis, err := loc.IsVisible(0)
				if err != nil || !vis {
					continue
				}
				// The element reports visible before the widget is painted, and a click then is
				// ignored. Wait until the iframe has its real size and stops moving.
				box, ok := checkboxFrameBox(frame)
				if !ok {
					return true // no layout info (test doubles): visibility is all we have
				}
				if box[2] >= 200 && box[3] >= 50 && lastBox != nil && *lastBox == box {
					return true
				}
				b := box
				lastBox = &b
				break
			}
		}
		if !time.Now().Before(deadline) {
			return false
		}
		pageWait(page, 400)
	}
}

func checkboxFrameBox(frame dom.Frame) ([4]int, bool) {
	el, err := frame.FrameElement()
	if errors.Is(err, dom.ErrUnsupported) {
		return [4]int{}, false
	}
	if err != nil || el == nil {
		return [4]int{}, false
	}
	box, err := el.BoundingBox()
	if err != nil {
		return [4]int{}, false
	}
	if box == nil {
		return [4]int{}, true
	}
	r := func(v float64) int { return int(math.RoundToEven(v)) }
	return [4]int{r(box.X), r(box.Y), r(box.Width), r(box.Height)}, true
}

// ClickCheckbox scrolls the checkbox iframe into view and clicks #checkbox or #anchor.
func ClickCheckbox(page dom.Page) bool {
	frame := FindCheckboxFrame(page)
	if frame == nil {
		return false
	}
	if el, err := frame.FrameElement(); err == nil && el != nil {
		_ = el.ScrollIntoViewIfNeeded(4_000)
	}
	for _, sel := range []string{"#checkbox", "#anchor"} {
		loc := frame.Locator(sel).First()
		if n, err := loc.Count(); err == nil && n > 0 {
			if err := human.Click(page, loc, 8_000, 1.0); err != nil {
				solverLog.Debug("checkbox click failed", "selector", sel, "err", err)
				continue
			}
			return true
		}
	}
	return false
}

// TokenLength reads the hCaptcha response token length.
func TokenLength(page dom.Page) int {
	if page == nil {
		return 0
	}
	loc := page.Locator(TokenSelector).First()
	n, err := loc.Count()
	if err != nil || n == 0 {
		return 0
	}
	v, err := loc.InputValue(1500)
	if err != nil {
		return 0
	}
	return len(v)
}

// WaitForTiles waits until tiles appear in an attached frame and returns (selector, count).
func WaitForTiles(frame dom.Frame, timeout time.Duration) (string, int) {
	if !IsFrameAttached(frame) {
		return TileSelectors[0], 0
	}
	if timeout < 200*time.Millisecond {
		timeout = 200 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		if !IsFrameAttached(frame) {
			return TileSelectors[0], 0
		}
		for _, sel := range TileSelectors {
			if n, err := frame.Locator(sel).Count(); err == nil && n > 0 {
				return sel, n
			}
		}
		if !time.Now().Before(deadline) {
			return TileSelectors[0], 0
		}
		frame.WaitForTimeout(300)
	}
}

// TileSelector waits briefly for tiles, then returns the matching selector.
func TileSelector(frame dom.Frame, timeout time.Duration) string {
	sel, _ := WaitForTiles(frame, timeout)
	return sel
}

func captureLocatorPNG(loc dom.Locator, timeoutMs float64) ([]byte, error) {
	return loc.Screenshot(timeoutMs, 0)
}

// viewportImage takes one CSS-pixel screenshot of the visible viewport.
func viewportImage(page dom.Page) image.Image {
	if page == nil {
		return nil
	}
	raw, err := page.Screenshot(dom.ScreenshotOptions{ScaleCSS: true, Timeout: 8000})
	if err != nil {
		solverLog.Debug("viewport screenshot failed", "err", err)
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		solverLog.Debug("viewport screenshot failed", "err", err)
		return nil
	}
	return img
}

// cropPNG cuts loc's box out of img; nil when the box is not fully inside.
func cropPNG(img image.Image, loc dom.Locator) []byte {
	box, err := loc.BoundingBox(3000)
	if err != nil || box == nil || box.Width < 4 || box.Height < 4 {
		return nil
	}
	r := func(v float64) int { return int(math.RoundToEven(v)) }
	left, top := r(box.X), r(box.Y)
	right, bottom := r(box.X+box.Width), r(box.Y+box.Height)
	b := img.Bounds()
	if left < 0 || top < 0 || right > b.Dx() || bottom > b.Dy() {
		return nil
	}
	rect := image.Rect(left, top, right, bottom).Add(b.Min)
	dst := image.NewRGBA(image.Rect(0, 0, right-left, bottom-top))
	for y := 0; y < dst.Bounds().Dy(); y++ {
		for x := 0; x < dst.Bounds().Dx(); x++ {
			dst.Set(x, y, img.At(rect.Min.X+x, rect.Min.Y+y))
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil
	}
	return out.Bytes()
}

// CaptureImages returns a PNG of each locator, cut from one viewport screenshot of the page.
//
// Screenshotting an element inside the cross-site challenge iframe makes headed Chromium briefly
// zoom its window to that element, so the live view flashed every tile full-screen. A plain
// viewport screenshot leaves the window alone. A box outside the viewport falls back to an element
// screenshot; a failed capture is an empty slice so positions keep matching tile numbers.
func CaptureImages(frame dom.Frame, locators []dom.Locator) [][]byte {
	if len(locators) == 0 {
		return [][]byte{}
	}
	var page dom.Page
	if frame != nil {
		page = frame.Page()
	}
	img := viewportImage(page)
	crops := make([][]byte, len(locators))
	if img != nil {
		for i, loc := range locators {
			crops[i] = cropPNG(img, loc)
		}
		var missing []int
		for i, c := range crops {
			if c == nil {
				missing = append(missing, i)
			}
		}
		if len(missing) > 0 {
			// Scroll only when part of the board is outside the window, then re-read those tiles.
			_ = locators[missing[0]].ScrollIntoViewIfNeeded(3000)
			if img2 := viewportImage(page); img2 != nil {
				for _, i := range missing {
					crops[i] = cropPNG(img2, locators[i])
				}
			}
		}
	}
	shots := make([][]byte, len(locators))
	for i, loc := range locators {
		pngBytes := crops[i]
		if pngBytes == nil {
			b, err := captureLocatorPNG(loc, 5000)
			if err != nil {
				solverLog.Debug("image screenshot failed", "index", i+1, "err", err)
				b = []byte{}
			}
			pngBytes = b
		}
		shots[i] = pngBytes
	}
	return shots
}

// ReadChallenge screenshots every tile plus any example images and reads the prompt. Tiles are
// re-captured until none is a loading placeholder or loadTimeout passes; BlankTiles reports how
// many stayed placeholders.
func ReadChallenge(frame dom.Frame, attempt int, loadTimeout time.Duration) Challenge {
	if !IsFrameAttached(frame) {
		return Challenge{Tiles: [][]byte{}, Examples: [][]byte{}, Attempt: attempt, Grid: "0 tiles"}
	}
	prompt := ""
	for _, sel := range PromptSelectors {
		loc := frame.Locator(sel).First()
		if n, err := loc.Count(); err == nil && n > 0 {
			if t, err := loc.InnerText(4000); err == nil {
				prompt = strings.TrimSpace(t)
				if prompt != "" {
					break
				}
			}
		}
	}

	sel, count := WaitForTiles(frame, 6*time.Second)
	tileLoc := frame.Locator(sel)
	tileLocs := make([]dom.Locator, count)
	for i := range count {
		tileLocs[i] = tileLoc.Nth(i)
	}
	if count > 0 {
		_ = tileLocs[0].WaitForVisible(4000)
		_ = tileLocs[count-1].WaitForVisible(4000)
	}
	tiles := [][]byte{}
	if IsFrameAttached(frame) {
		tiles = CaptureImages(frame, tileLocs)
	}
	deadline := time.Now().Add(max(loadTimeout, 0))
	var blank []int
	for i, p := range tiles {
		if IsPlaceholderTile(p) {
			blank = append(blank, i)
		}
	}
	for len(blank) > 0 && time.Now().Before(deadline) && IsFrameAttached(frame) {
		frame.WaitForTimeout(600)
		locs := make([]dom.Locator, len(blank))
		for j, i := range blank {
			locs[j] = tileLocs[i]
		}
		fresh := CaptureImages(frame, locs)
		for j, i := range blank {
			tiles[i] = fresh[j]
		}
		var still []int
		for _, i := range blank {
			if IsPlaceholderTile(tiles[i]) {
				still = append(still, i)
			}
		}
		blank = still
	}

	examples := [][]byte{}
	if IsFrameAttached(frame) {
		exLoc := frame.Locator(ExampleSelector)
		exCount, err := exLoc.Count()
		if err != nil {
			exCount = 0
		}
		exCount = min(exCount, 4)
		if exCount > 0 {
			locs := make([]dom.Locator, exCount)
			for i := range exCount {
				locs[i] = exLoc.Nth(i)
			}
			for _, p := range CaptureImages(frame, locs) {
				if len(p) > 0 {
					examples = append(examples, p)
				}
			}
		}
	}

	grid := "3x3"
	switch {
	case len(tiles) == 9:
	case len(tiles) == 4:
		grid = "2x2"
	default:
		grid = strconv.Itoa(len(tiles)) + " tiles"
	}
	firstLine := ""
	if prompt != "" {
		firstLine = strings.TrimSpace(strings.SplitN(prompt, "\n", 2)[0])
	}
	return Challenge{Prompt: firstLine, Tiles: tiles, Examples: examples, Attempt: attempt, Grid: grid, BlankTiles: len(blank)}
}

// SelectedTiles returns 1-based indices of currently selected tiles.
func SelectedTiles(frame dom.Frame) []int {
	if !IsFrameAttached(frame) {
		return []int{}
	}
	sel := TileSelector(frame, 3*time.Second)
	loc := frame.Locator(sel)
	count, err := loc.Count()
	if err != nil {
		return []int{}
	}
	out := []int{}
	for i := range count {
		v, err := loc.Nth(i).GetAttribute("aria-pressed", 1500)
		if err == nil && v == "true" {
			out = append(out, i+1)
		}
	}
	return out
}

// humanForFrame returns (page, input) and stays fast against test doubles without mouse.move.
func humanForFrame(frame dom.Frame) (dom.Page, *human.Input) {
	page := frame.Page()
	if human.SupportsMouseMove(page) {
		return page, human.New(1.0)
	}
	return page, human.New(0.0)
}

// humanTileOrder returns a natural scanning order: mostly reading order with mild variation.
func humanTileOrder(indices map[int]bool) []int {
	ordered := make([]int, 0, len(indices))
	for i := range indices {
		ordered = append(ordered, i)
	}
	slices.Sort(ordered)
	if len(ordered) <= 1 {
		return ordered
	}
	if rand.Float64() < 0.25 {
		slices.Reverse(ordered)
	}
	for i := 0; i < len(ordered)-1; i++ {
		if rand.Float64() < 0.30 {
			ordered[i], ordered[i+1] = ordered[i+1], ordered[i]
		}
	}
	return ordered
}

func toSet(xs []int) map[int]bool {
	m := make(map[int]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// ClearSelection deselects every selected tile.
func ClearSelection(frame dom.Frame) {
	if !IsFrameAttached(frame) {
		return
	}
	sel := TileSelector(frame, 3*time.Second)
	page, h := humanForFrame(frame)
	for _, idx := range humanTileOrder(toSet(SelectedTiles(frame))) {
		if err := h.ClickLocator(page, frame.Locator(sel).Nth(idx-1), human.ClickOpts{Timeout: 4000}); err != nil {
			solverLog.Debug("clearing tile failed", "tile", idx, "err", err)
			continue
		}
		h.Pause(180, 420)
	}
}

// SelectTiles selects exactly indices (1-based, reading order). Idempotent.
func SelectTiles(frame dom.Frame, indices []int) map[string]any {
	if !IsFrameAttached(frame) {
		return map[string]any{"requested": []int{}, "selected": []int{}}
	}
	sel := TileSelector(frame, 4*time.Second)
	count, err := frame.Locator(sel).Count()
	if err != nil {
		count = 0
	}
	wanted := map[int]bool{}
	for _, i := range indices {
		if 1 <= i && i <= count {
			wanted[i] = true
		}
	}
	current := toSet(SelectedTiles(frame))
	page, h := humanForFrame(frame)
	deselect := map[int]bool{}
	for i := range current {
		if !wanted[i] {
			deselect[i] = true
		}
	}
	for _, idx := range humanTileOrder(deselect) {
		if err := h.ClickLocator(page, frame.Locator(sel).Nth(idx-1), human.ClickOpts{Timeout: 4000}); err != nil {
			solverLog.Debug("deselect tile failed", "tile", idx, "err", err)
			continue
		}
		h.Pause(200, 520)
	}
	add := map[int]bool{}
	for i := range wanted {
		if !current[i] {
			add[i] = true
		}
	}
	for _, idx := range humanTileOrder(add) {
		if err := h.ClickLocator(page, frame.Locator(sel).Nth(idx-1), human.ClickOpts{Timeout: 4000}); err != nil {
			solverLog.Debug("select tile failed", "tile", idx, "err", err)
			continue
		}
		h.Pause(220, 650)
	}
	req := make([]int, 0, len(wanted))
	for i := range wanted {
		req = append(req, i)
	}
	slices.Sort(req)
	return map[string]any{"requested": req, "selected": SelectedTiles(frame)}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// Submit presses the challenge's submit button and reports whether hCaptcha accepted it.
func Submit(frame dom.Frame) map[string]any {
	if !IsFrameAttached(frame) {
		return map[string]any{"clicked": false, "error": "challenge frame detached before submit"}
	}
	labelBefore := ""
	if t, err := frame.Locator(".button-submit").First().InnerText(4000); err == nil {
		labelBefore = strings.TrimSpace(t)
	}
	page, h := humanForFrame(frame)
	h.Pause(280, 720)
	if err := h.ClickLocator(page, frame.Locator(".button-submit").First(), human.ClickOpts{Timeout: 8_000}); err != nil {
		return map[string]any{"clicked": false, "error": truncate(err.Error(), 200)}
	}
	deadline := time.Now().Add(4500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if FindChallengeFrame(page) == nil {
			return map[string]any{"clicked": true, "accepted": true, "button": labelBefore, "challenge_gone": true}
		}
		if tok := TokenLength(page); tok > 20 {
			return map[string]any{"clicked": true, "accepted": true, "button": labelBefore, "token_length": tok}
		}
		pageWait(page, 300)
	}
	after := FindChallengeFrame(page)
	if after == nil {
		return map[string]any{"clicked": true, "accepted": true, "button": labelBefore, "challenge_gone": true}
	}
	if tok := TokenLength(page); tok > 20 {
		return map[string]any{"clicked": true, "accepted": true, "button": labelBefore, "token_length": tok}
	}
	text := ""
	if t, err := after.Locator("body").First().InnerText(4000); err == nil {
		text = truncate(t, 400)
	}
	retry := strings.Contains(strings.ToLower(text), "please try again")
	button := ""
	if t, err := after.Locator(".button-submit").First().InnerText(4000); err == nil {
		button = strings.TrimSpace(t)
	}
	return map[string]any{
		"clicked":        true,
		"accepted":       false,
		"button":         button,
		"retry":          retry,
		"challenge_text": truncate(strings.ReplaceAll(text, "\n", " "), 300),
	}
}

// B64 encodes data as standard base64.
func B64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

// Board is the set of board operations the solver performs on the browser goroutine. Tests
// replace it the way the Python tests monkeypatch captcha_solver functions.
type Board interface {
	TokenLength(page dom.Page) int
	FindOpenChallengeFrame(page dom.Page) dom.Frame
	ReadChallenge(frame dom.Frame, attempt int) Challenge
	SelectTiles(frame dom.Frame, indices []int) map[string]any
	Submit(frame dom.Frame) map[string]any
}

// NativeBoard is the real Board backed by the functions above.
type NativeBoard struct{}

func (NativeBoard) TokenLength(page dom.Page) int { return TokenLength(page) }
func (NativeBoard) FindOpenChallengeFrame(page dom.Page) dom.Frame {
	return FindOpenChallengeFrame(page)
}
func (NativeBoard) ReadChallenge(frame dom.Frame, attempt int) Challenge {
	return ReadChallenge(frame, attempt, TileLoadSeconds*time.Second)
}
func (NativeBoard) SelectTiles(frame dom.Frame, indices []int) map[string]any {
	return SelectTiles(frame, indices)
}
func (NativeBoard) Submit(frame dom.Frame) map[string]any { return Submit(frame) }
