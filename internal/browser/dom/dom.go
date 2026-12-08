// Package dom is the small page abstraction the browser automation is written against.
//
// The Python driver (backend/browser_engine.py, captcha_solver.py, human_input.py) talks to
// Patchright through duck typing, and its tests replace the page with FakePage / FakeLocator
// objects. These interfaces cover exactly the native locator, frame, mouse and keyboard calls
// the automation uses, so the stage flow runs against a real playwright-go page (adapter in
// playwright.go) or against in-memory fakes in tests.
//
// There is deliberately no way to evaluate JavaScript through these interfaces: automation must
// use native locators, mouse and keyboard events only.
package dom

import "errors"

// ErrUnsupported is returned by optional operations a test double does not implement.
var ErrUnsupported = errors.New("dom: operation not supported")

// Box is a bounding box in CSS pixels (Playwright bounding_box()).
type Box struct {
	X, Y, Width, Height float64
}

// Target is anything that can create locators: a page or a frame.
type Target interface {
	Locator(selector string) Locator
	URL() string
	// WaitForTimeout sleeps on the driver side (page.wait_for_timeout).
	WaitForTimeout(ms float64)
}

// Frame is a document frame (playwright Frame).
type Frame interface {
	Target
	Name() string
	IsDetached() bool
	// FrameElement returns the iframe element hosting this frame. Test doubles without layout
	// return ErrUnsupported (Python: frame has no frame_element attribute).
	FrameElement() (Element, error)
	// Page returns the owning page, or nil.
	Page() Page
}

// Element is the iframe element handle used for visibility and layout checks.
type Element interface {
	IsVisible() (bool, error)
	// BoundingBox returns nil when the element is not rendered.
	BoundingBox() (*Box, error)
	ScrollIntoViewIfNeeded(timeoutMs float64) error
}

// ScreenshotOptions mirrors the subset of page.screenshot() keyword arguments in use.
type ScreenshotOptions struct {
	JPEG     bool // type="jpeg" (default png)
	Quality  int  // jpeg quality, 0 = driver default
	FullPage bool
	ScaleCSS bool // scale="css"
	Timeout  float64
}

// Page is a browser tab (playwright Page). Frames() includes the main frame.
type Page interface {
	Target
	Frames() []Frame
	MainFrame() Frame
	// Mouse and Keyboard may return nil for test doubles; callers check the optional
	// capability interfaces below, as the Python code checks callable attributes.
	Mouse() any
	Keyboard() any
	// Goto navigates and waits for domcontentloaded.
	Goto(url string, timeoutMs float64) error
	Screenshot(opts ScreenshotOptions) ([]byte, error)
	BringToFront() error
	Title() (string, error)
}

// Viewporter is page.viewport_size(): ok is false when the page has no fixed viewport (a headed
// window sized by the display).
type Viewporter interface {
	Viewport() (width, height float64, ok bool)
}

// MouseMover is page.mouse.move.
type MouseMover interface {
	Move(x, y float64) error
}

// MouseButtons is page.mouse.down / up.
type MouseButtons interface {
	Down() error
	Up() error
}

// MouseWheeler is page.mouse.wheel: scrolls whatever is under the cursor, like a real wheel.
type MouseWheeler interface {
	Wheel(dx, dy float64) error
}

// MouseClicker is page.mouse.click.
type MouseClicker interface {
	Click(x, y float64) error
}

// KeyTyper is page.keyboard.type.
type KeyTyper interface {
	Type(text string, delayMs float64) error
}

// KeyPresser is page.keyboard.press.
type KeyPresser interface {
	Press(key string) error
}

// KeyUpDowner is page.keyboard.down / up.
type KeyUpDowner interface {
	Down(key string) error
	Up(key string) error
}

// ClickOptions mirrors locator.click() keyword arguments.
type ClickOptions struct {
	Timeout     float64
	Force       bool
	NoWaitAfter bool
	Position    *Box // only X/Y are used: the click point relative to the element
	Delay       float64
	HasDelay    bool
}

// Locator mirrors the Playwright Locator methods the automation uses.
type Locator interface {
	First() Locator
	Last() Locator
	Nth(i int) Locator
	// Locator chains a sub-selector (locator.locator()).
	Locator(selector string) Locator
	// FilterExactText keeps elements whose whole text is text, surrounding whitespace ignored
	// (Python: filter(has_text=re.compile(rf"^\s*{re.escape(text)}\s*$"))).
	FilterExactText(text string) Locator
	Count() (int, error)
	All() ([]Locator, error)
	IsVisible(timeoutMs float64) (bool, error)
	IsEnabled(timeoutMs float64) (bool, error)
	IsDisabled(timeoutMs float64) (bool, error)
	IsChecked(timeoutMs float64) (bool, error)
	WaitForVisible(timeoutMs float64) error
	ScrollIntoViewIfNeeded(timeoutMs float64) error
	// BoundingBox returns nil when the element is not rendered.
	BoundingBox(timeoutMs float64) (*Box, error)
	Click(opts ClickOptions) error
	Check(force bool, timeoutMs float64) error
	Fill(value string, timeoutMs float64) error
	// Type types text into the element (locator.type / press_sequentially).
	Type(text string, delayMs float64) error
	SelectOption(value string, timeoutMs float64) error
	InputValue(timeoutMs float64) (string, error)
	// GetAttribute returns "" when the attribute is missing (Python None and "" are used alike).
	GetAttribute(name string, timeoutMs float64) (string, error)
	InnerText(timeoutMs float64) (string, error)
	// Screenshot captures the element; jpegQuality > 0 selects JPEG.
	Screenshot(timeoutMs float64, jpegQuality int) ([]byte, error)
}

// Response is a finished network response (requestfinished event).
type Response interface {
	URL() string
	Status() int
	Headers() map[string]string
	Text() (string, error)
}

// RequestFinishedSource is implemented by pages that report finished requests
// (page.on("requestfinished")). resourceType is the request's resource type.
type RequestFinishedSource interface {
	OnRequestFinished(fn func(resourceType string, resp Response))
}

// NetEntry is one finished or failed request, for the opt-in debug network log.
type NetEntry struct {
	Method, URL, ResourceType, PostData, FrameURL, Failure string
	Status                                                 int
}

// NetLogSource is implemented by pages that can report every request (debug network log).
type NetLogSource interface {
	OnNetEntry(fn func(NetEntry))
}

// Count returns loc.Count(), treating errors as zero matches.
func Count(loc Locator) int {
	n, err := loc.Count()
	if err != nil {
		return 0
	}
	return n
}

// Visible returns loc.IsVisible(), treating errors as false.
func Visible(loc Locator) bool {
	v, err := loc.IsVisible(0)
	return err == nil && v
}
