package dom

import (
	"errors"
	"regexp"
	"sync"

	"github.com/mxschmitt/playwright-go"
)

// The adapter below maps the interfaces in dom.go onto playwright-go. It only uses native
// locator, frame, mouse and keyboard calls (no Evaluate / EvaluateHandle / AddInitScript /
// ExposeFunction).

// ErrTimeout lets test doubles report a Playwright-style timeout.
var ErrTimeout = playwright.ErrTimeout

// IsTimeout reports a Playwright TimeoutError (or a client-side timeout).
func IsTimeout(err error) bool { return err != nil && errors.Is(err, playwright.ErrTimeout) }

func fptr(v float64) *float64 {
	if v <= 0 {
		return nil
	}
	return &v
}

// PWPage wraps a playwright.Page. Frame wrappers are cached so identity comparisons
// (frame == page.MainFrame()) hold, as they do for Python objects.
type PWPage struct {
	P      playwright.Page
	mu     sync.Mutex
	frames map[playwright.Frame]*PWFrame
}

// WrapPage returns the adapter for p.
func WrapPage(p playwright.Page) *PWPage {
	return &PWPage{P: p, frames: map[playwright.Frame]*PWFrame{}}
}

func (p *PWPage) wrapFrame(f playwright.Frame) *PWFrame {
	if f == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.frames[f]; ok {
		return w
	}
	if len(p.frames) > 512 {
		for k, w := range p.frames {
			if w.F.IsDetached() {
				delete(p.frames, k)
			}
		}
	}
	w := &PWFrame{F: f, page: p}
	p.frames[f] = w
	return w
}

func (p *PWPage) Locator(selector string) Locator { return &pwLocator{l: p.P.Locator(selector)} }
func (p *PWPage) URL() string                     { return p.P.URL() }

// Viewport implements Viewporter.
func (p *PWPage) Viewport() (float64, float64, bool) {
	if v := p.P.ViewportSize(); v != nil && v.Width > 0 && v.Height > 0 {
		return float64(v.Width), float64(v.Height), true
	}
	return 0, 0, false
}

func (p *PWPage) WaitForTimeout(ms float64) { p.P.WaitForTimeout(ms) }

func (p *PWPage) Frames() []Frame {
	raw := p.P.Frames()
	out := make([]Frame, 0, len(raw))
	for _, f := range raw {
		out = append(out, p.wrapFrame(f))
	}
	return out
}

func (p *PWPage) MainFrame() Frame { return p.wrapFrame(p.P.MainFrame()) }
func (p *PWPage) Mouse() any       { return pwMouse{p.P.Mouse()} }
func (p *PWPage) Keyboard() any    { return pwKeyboard{p.P.Keyboard()} }

func (p *PWPage) Goto(url string, timeoutMs float64) error {
	_, err := p.P.Goto(url, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   fptr(timeoutMs),
	})
	return err
}

func (p *PWPage) Screenshot(opts ScreenshotOptions) ([]byte, error) {
	o := playwright.PageScreenshotOptions{Timeout: fptr(opts.Timeout)}
	if opts.JPEG {
		o.Type = playwright.ScreenshotTypeJpeg
		if opts.Quality > 0 {
			q := opts.Quality
			o.Quality = &q
		}
	} else {
		o.Type = playwright.ScreenshotTypePng
	}
	if opts.FullPage {
		o.FullPage = playwright.Bool(true)
	}
	if opts.ScaleCSS {
		o.Scale = playwright.ScreenshotScaleCss
	}
	return p.P.Screenshot(o)
}

func (p *PWPage) BringToFront() error    { return p.P.BringToFront() }
func (p *PWPage) Title() (string, error) { return p.P.Title() }

// OnRequestFinished implements RequestFinishedSource.
func (p *PWPage) OnRequestFinished(fn func(resourceType string, resp Response)) {
	p.P.OnRequestFinished(func(req playwright.Request) {
		resp, err := req.Response()
		if err != nil || resp == nil {
			fn(req.ResourceType(), nil)
			return
		}
		fn(req.ResourceType(), pwResponse{resp})
	})
}

// OnNetEntry implements NetLogSource (finished and failed requests, all frames).
func (p *PWPage) OnNetEntry(fn func(NetEntry)) {
	entry := func(req playwright.Request) (e NetEntry) {
		e = NetEntry{Method: req.Method(), URL: req.URL(), ResourceType: req.ResourceType()}
		if body, err := req.PostData(); err == nil {
			e.PostData = body
		}
		func() {
			defer func() { _ = recover() }() // service-worker requests have no frame
			if f := req.Frame(); f != nil {
				e.FrameURL = f.URL()
			}
		}()
		return e
	}
	p.P.OnRequestFinished(func(req playwright.Request) {
		e := entry(req)
		if resp, err := req.Response(); err == nil && resp != nil {
			e.Status = resp.Status()
		}
		fn(e)
	})
	p.P.OnRequestFailed(func(req playwright.Request) {
		e := entry(req)
		e.Failure = req.Failure().Error()
		fn(e)
	})
}

// PWFrame wraps a playwright.Frame.
type PWFrame struct {
	F    playwright.Frame
	page *PWPage
}

func (f *PWFrame) Locator(selector string) Locator { return &pwLocator{l: f.F.Locator(selector)} }
func (f *PWFrame) URL() string                     { return f.F.URL() }
func (f *PWFrame) WaitForTimeout(ms float64)       { f.F.WaitForTimeout(ms) }
func (f *PWFrame) Name() string                    { return f.F.Name() }
func (f *PWFrame) IsDetached() bool                { return f.F.IsDetached() }
func (f *PWFrame) Page() Page {
	if f.page == nil {
		return nil
	}
	return f.page
}

func (f *PWFrame) FrameElement() (Element, error) {
	el, err := f.F.FrameElement()
	if err != nil {
		return nil, err
	}
	return pwElement{el}, nil
}

type pwElement struct{ e playwright.ElementHandle }

func (e pwElement) IsVisible() (bool, error) { return e.e.IsVisible() }
func (e pwElement) BoundingBox() (*Box, error) {
	r, err := e.e.BoundingBox()
	if err != nil || r == nil {
		return nil, err
	}
	return &Box{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}, nil
}
func (e pwElement) ScrollIntoViewIfNeeded(timeoutMs float64) error {
	return e.e.ScrollIntoViewIfNeeded(playwright.ElementHandleScrollIntoViewIfNeededOptions{Timeout: fptr(timeoutMs)})
}

type pwMouse struct{ m playwright.Mouse }

func (m pwMouse) Move(x, y float64) error    { return m.m.Move(x, y) }
func (m pwMouse) Down() error                { return m.m.Down() }
func (m pwMouse) Up() error                  { return m.m.Up() }
func (m pwMouse) Click(x, y float64) error   { return m.m.Click(x, y) }
func (m pwMouse) Wheel(dx, dy float64) error { return m.m.Wheel(dx, dy) }

type pwKeyboard struct{ k playwright.Keyboard }

func (k pwKeyboard) Type(text string, delayMs float64) error {
	d := delayMs
	return k.k.Type(text, playwright.KeyboardTypeOptions{Delay: &d})
}
func (k pwKeyboard) Press(key string) error { return k.k.Press(key) }
func (k pwKeyboard) Down(key string) error  { return k.k.Down(key) }
func (k pwKeyboard) Up(key string) error    { return k.k.Up(key) }

type pwResponse struct{ r playwright.Response }

func (r pwResponse) URL() string                { return r.r.URL() }
func (r pwResponse) Status() int                { return r.r.Status() }
func (r pwResponse) Headers() map[string]string { return r.r.Headers() }
func (r pwResponse) Text() (string, error)      { return r.r.Text() }

type pwLocator struct{ l playwright.Locator }

func (l *pwLocator) First() Locator                  { return &pwLocator{l.l.First()} }
func (l *pwLocator) Last() Locator                   { return &pwLocator{l.l.Last()} }
func (l *pwLocator) Nth(i int) Locator               { return &pwLocator{l.l.Nth(i)} }
func (l *pwLocator) Locator(selector string) Locator { return &pwLocator{l.l.Locator(selector)} }
func (l *pwLocator) FilterExactText(text string) Locator {
	re := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(text) + `\s*$`)
	return &pwLocator{l.l.Filter(playwright.LocatorFilterOptions{HasText: re})}
}
func (l *pwLocator) Count() (int, error) { return l.l.Count() }
func (l *pwLocator) All() ([]Locator, error) {
	items, err := l.l.All()
	if err != nil {
		return nil, err
	}
	out := make([]Locator, 0, len(items))
	for _, it := range items {
		out = append(out, &pwLocator{it})
	}
	return out, nil
}
func (l *pwLocator) IsVisible(timeoutMs float64) (bool, error) {
	return l.l.IsVisible(playwright.LocatorIsVisibleOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) IsEnabled(timeoutMs float64) (bool, error) {
	return l.l.IsEnabled(playwright.LocatorIsEnabledOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) IsDisabled(timeoutMs float64) (bool, error) {
	return l.l.IsDisabled(playwright.LocatorIsDisabledOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) IsChecked(timeoutMs float64) (bool, error) {
	return l.l.IsChecked(playwright.LocatorIsCheckedOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) WaitForVisible(timeoutMs float64) error {
	return l.l.WaitFor(playwright.LocatorWaitForOptions{State: playwright.WaitForSelectorStateVisible, Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) ScrollIntoViewIfNeeded(timeoutMs float64) error {
	return l.l.ScrollIntoViewIfNeeded(playwright.LocatorScrollIntoViewIfNeededOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) BoundingBox(timeoutMs float64) (*Box, error) {
	r, err := l.l.BoundingBox(playwright.LocatorBoundingBoxOptions{Timeout: fptr(timeoutMs)})
	if err != nil || r == nil {
		return nil, err
	}
	return &Box{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}, nil
}
func (l *pwLocator) Click(opts ClickOptions) error {
	o := playwright.LocatorClickOptions{Timeout: fptr(opts.Timeout)}
	if opts.Force {
		o.Force = playwright.Bool(true)
	}
	if opts.NoWaitAfter {
		o.NoWaitAfter = playwright.Bool(true)
	}
	if opts.Position != nil {
		o.Position = &playwright.Position{X: opts.Position.X, Y: opts.Position.Y}
	}
	if opts.HasDelay {
		d := opts.Delay
		o.Delay = &d
	}
	return l.l.Click(o)
}
func (l *pwLocator) Check(force bool, timeoutMs float64) error {
	o := playwright.LocatorCheckOptions{Timeout: fptr(timeoutMs)}
	if force {
		o.Force = playwright.Bool(true)
	}
	return l.l.Check(o)
}
func (l *pwLocator) Fill(value string, timeoutMs float64) error {
	return l.l.Fill(value, playwright.LocatorFillOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) Type(text string, delayMs float64) error {
	d := delayMs
	return l.l.PressSequentially(text, playwright.LocatorPressSequentiallyOptions{Delay: &d})
}
func (l *pwLocator) SelectOption(value string, timeoutMs float64) error {
	vals := []string{value}
	_, err := l.l.SelectOption(playwright.SelectOptionValues{ValuesOrLabels: &vals},
		playwright.LocatorSelectOptionOptions{Timeout: fptr(timeoutMs)})
	return err
}
func (l *pwLocator) InputValue(timeoutMs float64) (string, error) {
	return l.l.InputValue(playwright.LocatorInputValueOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) GetAttribute(name string, timeoutMs float64) (string, error) {
	return l.l.GetAttribute(name, playwright.LocatorGetAttributeOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) InnerText(timeoutMs float64) (string, error) {
	return l.l.InnerText(playwright.LocatorInnerTextOptions{Timeout: fptr(timeoutMs)})
}
func (l *pwLocator) Screenshot(timeoutMs float64, jpegQuality int) ([]byte, error) {
	o := playwright.LocatorScreenshotOptions{Timeout: fptr(timeoutMs)}
	if jpegQuality > 0 {
		q := jpegQuality
		o.Type = playwright.ScreenshotTypeJpeg
		o.Quality = &q
	}
	return l.l.Screenshot(o)
}

// Compile-time checks.
var (
	_ Page                  = (*PWPage)(nil)
	_ Frame                 = (*PWFrame)(nil)
	_ RequestFinishedSource = (*PWPage)(nil)
	_ NetLogSource          = (*PWPage)(nil)
	_ MouseMover            = pwMouse{}
	_ MouseButtons          = pwMouse{}
	_ MouseClicker          = pwMouse{}
	_ KeyTyper              = pwKeyboard{}
	_ KeyPresser            = pwKeyboard{}
	_ KeyUpDowner           = pwKeyboard{}
)
