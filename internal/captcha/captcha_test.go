package captcha

// Ports of tests/test_captcha_vision.py, the captcha parts of tests/test_run_fixes.py and
// tests/test_browser_driver.py, and tests/test_solver_settings.py.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
)

func fixture(t *testing.T, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ------------------------------------------------------------------ vision client

func TestProviderResolutionAndEndpointURLs(t *testing.T) {
	if ResolveProvider("http://127.0.0.1:8317/v1", "auto") != "openai" || ResolveProvider("https://api.anthropic.com", "auto") != "anthropic" ||
		ResolveProvider("http://127.0.0.1:8317/v1", "anthropic") != "anthropic" {
		t.Fatal("provider")
	}
	for _, c := range [][3]string{
		{"http://127.0.0.1:8317/v1", "openai", "http://127.0.0.1:8317/v1/chat/completions"},
		{"http://127.0.0.1:8317", "openai", "http://127.0.0.1:8317/v1/chat/completions"},
		{"https://api.openai.com/v1/chat/completions", "openai", "https://api.openai.com/v1/chat/completions"},
		{"https://api.anthropic.com", "anthropic", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1", "anthropic", "https://api.anthropic.com/v1/messages"},
	} {
		if got, _ := BuildEndpointURL(c[0], c[1]); got != c[2] {
			t.Fatal(c, got)
		}
	}
}

func TestBuildModelsURL(t *testing.T) {
	for _, c := range [][3]string{
		{"http://h/v1", "openai", "http://h/v1/models"}, {"http://h", "openai", "http://h/v1/models"},
		{"http://h/v1/chat/completions", "openai", "http://h/v1/models"},
		{"https://api.anthropic.com", "anthropic", "https://api.anthropic.com/v1/models"},
		{"http://h/v1/messages", "anthropic", "http://h/v1/models"},
	} {
		if got, _ := BuildModelsURL(c[0], c[1]); got != c[2] {
			t.Fatal(c, got)
		}
	}
	var ve *VisionAPIError
	if _, err := BuildModelsURL("", "openai"); !errors.As(err, &ve) {
		t.Fatal(err)
	}
}

func TestParseTileSelectionFormats(t *testing.T) {
	check := func(text string, wantTiles []int, wantReason *string) {
		t.Helper()
		tiles, reason := ParseTileSelection(text, 9)
		if !reflect.DeepEqual(tiles, wantTiles) || (wantReason != nil && reason != *wantReason) {
			t.Fatalf("%q -> %v %q", text, tiles, reason)
		}
	}
	str := func(s string) *string { return &s }
	check(`{"tiles": [1, 4, 9], "reason": "buses"}`, []int{1, 4, 9}, str("buses"))
	check("```json\n{\"tiles\": [2, 2, 5, 99, 0], \"reason\": \"ok\"}\n```", []int{2, 5}, str("ok"))
	check("Here are the matching tiles: [3, 6, 8]", []int{3, 6, 8}, nil)
	check("The tiles are 1, 7", []int{1, 7}, nil)
	check("", []int{}, str(""))
}

func TestVisionClientOpenAIAndAnthropicWireProtocols(t *testing.T) {
	type seenReq struct {
		path    string
		headers http.Header
		body    map[string]any
	}
	var mu sync.Mutex
	var seen []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		seen = append(seen, seenReq{r.URL.Path, r.Header, body})
		mu.Unlock()
		var resp any
		switch r.URL.Path {
		case "/v1/chat/completions":
			resp = map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"tiles": [1, 3], "reason": "contains bicycle"}`}}}}
		case "/v1/messages":
			resp = map[string]any{"content": []any{map[string]any{"type": "text", "text": `{"tiles": [2, 4], "reason": "contains bus"}`}}}
		default:
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	ch := Challenge{Prompt: "Please click each image containing a bicycle",
		Tiles:    [][]byte{[]byte("\x89PNGt1"), []byte("\x89PNGt2"), []byte("\x89PNGt3"), []byte("\x89PNGt4")},
		Examples: [][]byte{[]byte("\x89PNGex1")}, Grid: "2x2"}

	oa := NewVisionClient(srv.URL+"/v1", "sk-oa-key", "cursor/claude-sonnet-5@300k", "openai", "")
	res, err := oa.SelectTiles(context.Background(), ch)
	if err != nil || !reflect.DeepEqual(res.Tiles, []int{1, 3}) || res.Reason != "contains bicycle" {
		t.Fatal(res, err)
	}
	if seen[0].path != "/v1/chat/completions" || seen[0].headers.Get("Authorization") != "Bearer sk-oa-key" {
		t.Fatal(seen[0].path, seen[0].headers)
	}
	imgs := 0
	for _, b := range seen[0].body["messages"].([]any)[1].(map[string]any)["content"].([]any) {
		if b.(map[string]any)["type"] == "image_url" {
			imgs++
		}
	}
	if imgs != 5 {
		t.Fatal(imgs)
	}

	an := NewVisionClient(srv.URL, "sk-ant-key", "claude-sonnet-4-5", "anthropic", "")
	res, err = an.SelectTiles(context.Background(), ch)
	if err != nil || !reflect.DeepEqual(res.Tiles, []int{2, 4}) || res.Reason != "contains bus" {
		t.Fatal(res, err)
	}
	if seen[1].path != "/v1/messages" || seen[1].headers.Get("x-api-key") != "sk-ant-key" {
		t.Fatal(seen[1])
	}
	imgs = 0
	for _, b := range seen[1].body["messages"].([]any)[0].(map[string]any)["content"].([]any) {
		if b.(map[string]any)["type"] == "image" {
			imgs++
		}
	}
	if imgs != 5 {
		t.Fatal(imgs)
	}
}

// ------------------------------------------------------------------ solver loop

type fakeBoard struct {
	mu       sync.Mutex
	pending  []Challenge
	frame    dom.Frame
	noFrame  bool
	selected [][]int
	submit   func() map[string]any
	submits  int
}

func (b *fakeBoard) TokenLength(dom.Page) int { return 0 }
func (b *fakeBoard) FindOpenChallengeFrame(dom.Page) dom.Frame {
	if b.noFrame {
		return nil
	}
	return b.frame
}
func (b *fakeBoard) ReadChallenge(_ dom.Frame, attempt int) Challenge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) > 1 {
		c := b.pending[0]
		b.pending = b.pending[1:]
		return c
	}
	c := b.pending[0]
	if c.Attempt == 0 {
		c.Attempt = attempt
	}
	return c
}
func (b *fakeBoard) SelectTiles(_ dom.Frame, idx []int) map[string]any {
	b.mu.Lock()
	b.selected = append(b.selected, idx)
	b.mu.Unlock()
	return map[string]any{"requested": idx, "selected": idx}
}
func (b *fakeBoard) Submit(dom.Frame) map[string]any {
	b.mu.Lock()
	b.submits++
	b.mu.Unlock()
	if b.submit != nil {
		return b.submit()
	}
	return map[string]any{"clicked": true, "accepted": true, "button": "Verify", "retry": false}
}

type recordingVision struct {
	mu    sync.Mutex
	calls int
	tiles []int
}

func (v *recordingVision) Provider() string { return "openai" }
func (v *recordingVision) Model() string    { return "fake-vision" }
func (v *recordingVision) Configured() bool { return true }
func (v *recordingVision) SelectTiles(context.Context, Challenge) (TileDecision, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	t := v.tiles
	if t == nil {
		t = []int{1}
	}
	return TileDecision{Tiles: t, Reason: "loaded"}, nil
}

func newSolverFixture(challenges ...Challenge) (*Solver, *fakeBoard, *recordingVision) {
	bridge := NewBridge()
	bridge.Bind(domtest.NewFakePage(""))
	board := &fakeBoard{pending: challenges, frame: domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/frame=challenge")}
	vision := &recordingVision{}
	s := NewSolver(bridge, vision, 1)
	s.Board = board
	s.Sleep = func(time.Duration) {}
	return s, board, vision
}

// driveSolver runs Solve on a goroutine while this one serves the browser command queue.
func driveSolver(t *testing.T, s *Solver) SolveResult {
	t.Helper()
	done := make(chan struct{})
	var res SolveResult
	var err error
	go func() { defer close(done); res, err = s.Solve(nil) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-done:
			if err != nil {
				t.Fatal(err)
			}
			return res
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("captcha solver did not finish within 5s")
		}
		s.Bridge.Commands().Serve(50 * time.Millisecond)
	}
}

func board9(blank int) Challenge {
	tiles := make([][]byte, 9)
	for i := range tiles {
		tiles[i] = []byte("x")
	}
	return Challenge{Prompt: "p", Tiles: tiles, BlankTiles: blank, Grid: "3x3"}
}

func TestCaptchaSolverMultiRoundLoop(t *testing.T) {
	ch := Challenge{Prompt: "Select lamps", Tiles: [][]byte{[]byte("p1"), []byte("p2"), []byte("p3"), []byte("p4")}, Grid: "2x2"}
	s, board, vision := newSolverFixture(ch)
	vision.tiles = []int{1, 4}
	round := 0
	board.submit = func() map[string]any {
		round++
		if round == 1 {
			return map[string]any{"clicked": true, "accepted": false, "button": "Next", "retry": false}
		}
		return map[string]any{"clicked": true, "accepted": true, "button": "Verify", "token_length": 120}
	}
	s.Reconfigure(vision, 3, true)
	res := driveSolver(t, s)
	if !res.Solved || len(res.Rounds) != 2 || !reflect.DeepEqual(board.selected, [][]int{{1, 4}, {1, 4}}) || !s.Bridge.Solved.IsSet() {
		t.Fatal(res, board.selected)
	}
}

func TestSolverSkipsVisionWhenBoardStaysBlank(t *testing.T) {
	s, board, vision := newSolverFixture(board9(9))
	res := driveSolver(t, s)
	if res.Solved || !reflect.DeepEqual(res.Rounds, []map[string]any{{"round": 1, "error": "tiles still loading"}}) || vision.calls != 0 || board.submits != 0 {
		t.Fatal(res, vision.calls, board.submits)
	}
}

func TestSolverCallsVisionWhenRereadBoardHasLoaded(t *testing.T) {
	s, _, vision := newSolverFixture(board9(9), board9(0))
	driveSolver(t, s)
	if vision.calls != 1 {
		t.Fatal(vision.calls)
	}
}

func TestSolverHandsBackWhenBoardClosesWithoutToken(t *testing.T) {
	s, board, vision := newSolverFixture(board9(0))
	board.noFrame = true
	s.Reconfigure(vision, 5, true)
	res := driveSolver(t, s)
	if res.Solved || !res.Closed || len(res.Rounds) != 1 || vision.calls != 0 {
		t.Fatal(res)
	}
}

func TestSolverStopsBeforeVisionCallWhenCancelled(t *testing.T) {
	s, _, vision := newSolverFixture(board9(0))
	s.Bridge.Cancel()
	s.Reconfigure(vision, 5, true)
	res := driveSolver(t, s)
	if !res.Cancelled || vision.calls != 0 {
		t.Fatal(res)
	}
}

// ------------------------------------------------------------------ board helpers

func TestIsPlaceholderTileClassifiesFixturesAndNonImages(t *testing.T) {
	if !IsPlaceholderTile(fixture(t, "tile_placeholder.png")) || IsPlaceholderTile(fixture(t, "tile_croissant.png")) ||
		IsPlaceholderTile(fixture(t, "tile_low_contrast.png")) || !IsPlaceholderTile(nil) || IsPlaceholderTile([]byte("not a png")) {
		t.Fatal("classification")
	}
}

func TestWaitForCheckboxSucceedsOnThirdPoll(t *testing.T) {
	page := domtest.NewFakePage("")
	cb := domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/?" + CheckboxFrameMark)
	polls := 0
	cb.MatchHook = func(sel string) (int, bool) {
		if sel == "#checkbox" {
			polls++
			if polls >= 3 {
				return 1, true
			}
		}
		return 0, true
	}
	cb.VisibleHook = func(sel string, _ int) (bool, bool) { return sel == "#checkbox" && polls >= 3, true }
	page.SetFrames(page, cb)
	if !WaitForCheckbox(page, 5*time.Second) || polls < 3 {
		t.Fatal(polls)
	}
}

func TestWaitForCheckboxTimesOutWhenFrameNeverAppears(t *testing.T) {
	page := domtest.NewFakePage("")
	if WaitForCheckbox(page, 500*time.Millisecond) {
		t.Fatal("found")
	}
}

func challengeFrame(t *testing.T, alwaysPlaceholder bool) *domtest.FakeTarget {
	placeholder, photo := fixture(t, "tile_placeholder.png"), fixture(t, "tile_croissant.png")
	f := domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/frame=challenge")
	var mu sync.Mutex
	shots := make([]int, 9)
	f.PNGHook = func(sel string, idx int) []byte {
		if sel != ".task" && sel != "[aria-label^='Challenge Image']" {
			return photo
		}
		mu.Lock()
		defer mu.Unlock()
		n := shots[idx]
		shots[idx]++
		// Tiles 1-3 are blank on the first capture only.
		if alwaysPlaceholder || (idx < 3 && n == 0) {
			return placeholder
		}
		return photo
	}
	return f
}

func TestReadChallengeRecapturesUntilPlaceholdersLoad(t *testing.T) {
	photo := fixture(t, "tile_croissant.png")
	c := ReadChallenge(challengeFrame(t, false), 1, 5*time.Second)
	if c.BlankTiles != 0 || len(c.Tiles) != 9 {
		t.Fatal(c.BlankTiles, len(c.Tiles))
	}
	for _, tile := range c.Tiles {
		if !bytes.Equal(tile, photo) {
			t.Fatal("tile not reloaded")
		}
	}
}

func TestReadChallengeReportsTilesThatStayBlank(t *testing.T) {
	c := ReadChallenge(challengeFrame(t, true), 1, 500*time.Millisecond)
	if c.BlankTiles != 9 || len(c.Tiles) != 9 {
		t.Fatal(c.BlankTiles)
	}
}

func TestCaptchaSolverNativeLocatorsZeroEval(t *testing.T) {
	page := domtest.NewFakePage("")
	page.Visible("textarea[name='h-captcha-response']")
	page.SetValueDirect("textarea[name='h-captcha-response']", strings.Repeat("abc", 10))
	if TokenLength(page) != 30 {
		t.Fatal(TokenLength(page))
	}
	ch := domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
	ch.Visible(".prompt-text")
	page.AddFrame(ch)
	res := SelectTiles(ch, []int{1, 5, 9})
	if !reflect.DeepEqual(res["selected"], []int{1, 5, 9}) || !reflect.DeepEqual(SelectedTiles(ch), []int{1, 5, 9}) {
		t.Fatal(res)
	}
	c := ReadChallenge(ch, 1, 0)
	if len(c.Tiles) != 9 || !strings.Contains(strings.ToLower(c.Prompt), "lamp") {
		t.Fatal(c.Prompt, len(c.Tiles))
	}
	// A pre-mounted hidden challenge iframe must not count as an open challenge.
	hidden := domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
	hidden.FrameElemFn = func() (dom.Element, error) { return hiddenEl{}, nil }
	hp := domtest.NewFakePage("")
	hp.SetFrames(hidden)
	if FindChallengeFrame(hp) != dom.Frame(hidden) || FindOpenChallengeFrame(hp) != nil {
		t.Fatal("hidden frame treated as open")
	}
}

type hiddenEl struct{}

func (hiddenEl) IsVisible() (bool, error)             { return false, nil }
func (hiddenEl) BoundingBox() (*dom.Box, error)       { return &dom.Box{}, nil }
func (hiddenEl) ScrollIntoViewIfNeeded(float64) error { return nil }

// ------------------------------------------------------------------ capture_images

// shotPage is a 200x100 viewport: left half red, right half blue.
type shotPage struct {
	*domtest.FakePage
	shots int
}

func (p *shotPage) Screenshot(o dom.ScreenshotOptions) ([]byte, error) {
	p.shots++
	if !o.ScaleCSS {
		return nil, errors.New("expected scale=css")
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			c := color.RGBA{0, 0, 255, 255}
			if x < 100 {
				c = color.RGBA{255, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes(), nil
}

type boxLoc struct {
	domtest.ErrLocator
	box    *dom.Box
	calls  *[]string
	broken bool
}

func (l boxLoc) BoundingBox(float64) (*dom.Box, error) { return l.box, nil }
func (l boxLoc) ScrollIntoViewIfNeeded(float64) error {
	*l.calls = append(*l.calls, "scroll")
	return nil
}
func (l boxLoc) Screenshot(float64, int) ([]byte, error) {
	if l.broken {
		return nil, errors.New("detached")
	}
	*l.calls = append(*l.calls, "element")
	return []byte("element-png"), nil
}

func shotFrame() (*domtest.FakeTarget, *shotPage) {
	sp := &shotPage{FakePage: domtest.NewFakePage("")}
	f := domtest.NewFakeTarget("about:blank")
	f.PageRef = sp
	return f, sp
}

func pixel(t *testing.T, b []byte) (image.Point, color.RGBA) {
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r, g, bl, _ := img.At(5, 5).RGBA()
	return img.Bounds().Size(), color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), 255}
}

func TestCaptureImagesCropsOneViewportShotWithoutElementScreenshots(t *testing.T) {
	var calls []string
	f, sp := shotFrame()
	red := boxLoc{box: &dom.Box{X: 10, Y: 10, Width: 40, Height: 30}, calls: &calls}
	blue := boxLoc{box: &dom.Box{X: 150.4, Y: 50, Width: 40, Height: 40}, calls: &calls}
	shots := CaptureImages(f, []dom.Locator{red, blue})
	if sp.shots != 1 || strings.Contains(strings.Join(calls, ","), "element") {
		t.Fatal(sp.shots, calls)
	}
	if sz, c := pixel(t, shots[0]); sz != image.Pt(40, 30) || c != (color.RGBA{255, 0, 0, 255}) {
		t.Fatal(sz, c)
	}
	if sz, c := pixel(t, shots[1]); sz != image.Pt(40, 40) || c != (color.RGBA{0, 0, 255, 255}) {
		t.Fatal(sz, c)
	}
}

func TestCaptureImagesFallsBackPerTileAndKeepsPositions(t *testing.T) {
	var calls []string
	f, _ := shotFrame()
	inside := boxLoc{box: &dom.Box{X: 0, Y: 0, Width: 20, Height: 20}, calls: &calls}
	below := boxLoc{box: &dom.Box{X: 0, Y: 90, Width: 20, Height: 20}, calls: &calls}
	broken := boxLoc{calls: &calls, broken: true}
	shots := CaptureImages(f, []dom.Locator{inside, below, broken})
	if len(shots) != 3 || !bytes.HasPrefix(shots[0], []byte("\x89PNG")) || string(shots[1]) != "element-png" || len(shots[2]) != 0 {
		t.Fatal(shots[1], shots[2])
	}
	n := 0
	for _, c := range calls {
		if c == "element" {
			n++
		}
	}
	if n != 1 || len(CaptureImages(f, nil)) != 0 {
		t.Fatal(calls)
	}
}

// ------------------------------------------------------------------ bridge

func TestCommandQueueRunsOnServingGoroutineAndTimesOut(t *testing.T) {
	q := NewCommandQueue()
	done := make(chan any)
	go func() {
		v, err := q.Call(func() (any, error) { return 42, nil }, time.Second)
		if err != nil {
			done <- err
			return
		}
		done <- v
	}()
	deadline := time.Now().Add(2 * time.Second)
	for q.Serve(50*time.Millisecond) == 0 && time.Now().Before(deadline) {
	}
	if v := <-done; v != 42 {
		t.Fatal(v)
	}
	if _, err := q.Call(func() (any, error) { return nil, nil }, 50*time.Millisecond); !errors.Is(err, ErrCommandTimeout) {
		t.Fatal(err)
	}
	go func() { _, _ = q.Call(func() (any, error) { panic("boom") }, time.Second) }()
	time.Sleep(20 * time.Millisecond)
	q.Serve(100 * time.Millisecond)
}
