// Package domtest ports the FakePage / FakeTarget / FakeLocator doubles from
// tests/test_browser_driver.py so the stage flow and the hCaptcha helpers run without a browser.
// None of them can evaluate JavaScript.
package domtest

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// PNG1x1 is a 1x1 PNG.
var PNG1x1 = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01" +
	"\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc```\x00\x00" +
	"\x00\x04\x00\x01\xf6\x178U\x00\x00\x00\x00IEND\xaeB`\x82")

// Selectors the fake page knows about (mirrors backend.browser_engine constants).
const (
	SelCountryInput      = "input[id^='react-select-'][id$='-input'][aria-describedby='country-info-msg']"
	SelCountryControl    = "[class*='-control']:has(" + SelCountryInput + ")"
	SelCountryValue      = SelCountryControl + " [class*='-singleValue']"
	SelReactSelectOption = "[id^='react-select-'][id*='-option-']"
	errorsSelectorMarker = "error"
)

// Action is one recorded interaction.
type Action struct {
	Kind  string
	Sel   string
	Value any
}

// FakeTarget is a page or frame double.
type FakeTarget struct {
	mu              sync.Mutex
	Url             string
	Actions         []Action
	Values          map[string]string
	Checked         map[string]bool
	VisibleSet      map[string]bool
	Disabled        map[string]bool
	Errors          []string
	BodyText        string
	Traps           [][2]string
	TilesPressed    []bool
	ChallengePrompt string
	SubmitLabel     string
	Detached        bool

	// Hooks replace behaviour per instance, as the Python tests monkeypatch methods.
	ClickHook   func(sel string, idx int)
	MatchHook   func(sel string) (int, bool)
	VisibleHook func(sel string, idx int) (bool, bool)
	PNGHook     func(sel string, idx int) []byte
	FrameElemFn func() (dom.Element, error)
	PageRef     dom.Page
}

// NewFakeTarget returns a target at url.
func NewFakeTarget(url string) *FakeTarget {
	return &FakeTarget{
		Url: url, Values: map[string]string{}, Checked: map[string]bool{}, VisibleSet: map[string]bool{},
		Disabled:     map[string]bool{},
		Traps:        [][2]string{{"fn_signup_trap", ""}, {"ln_signup_trap", ""}, {"em_signup_trap", ""}},
		TilesPressed: make([]bool, 9), ChallengePrompt: "Please click each image containing a lamp", SubmitLabel: "Verify",
	}
}

// Visible marks selectors visible.
func (t *FakeTarget) Visible(sels ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range sels {
		t.VisibleSet[s] = true
	}
}

// SetVisible replaces the visible set.
func (t *FakeTarget) SetVisible(sels ...string) {
	t.mu.Lock()
	t.VisibleSet = map[string]bool{}
	t.mu.Unlock()
	t.Visible(sels...)
}

// Hide removes selectors from the visible set.
func (t *FakeTarget) Hide(sels ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range sels {
		delete(t.VisibleSet, s)
	}
}

// IsShown reports whether sel is in the visible set.
func (t *FakeTarget) IsShown(sel string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.VisibleSet[sel]
}

func (t *FakeTarget) record(a Action) {
	t.mu.Lock()
	t.Actions = append(t.Actions, a)
	t.mu.Unlock()
}

// ActionsOf returns a copy of the recorded actions.
func (t *FakeTarget) ActionsOf() []Action {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Action(nil), t.Actions...)
}

// Value returns a stored value.
func (t *FakeTarget) Value(sel string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Values[sel]
}

// SetValueDirect stores a value without recording an action.
func (t *FakeTarget) SetValueDirect(sel, v string) {
	t.mu.Lock()
	t.Values[sel] = v
	t.mu.Unlock()
}

func (t *FakeTarget) Locator(sel string) dom.Locator { return &FakeLocator{t: t, sel: sel} }
func (t *FakeTarget) URL() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Url
}
func (t *FakeTarget) SetURL(u string) {
	t.mu.Lock()
	t.Url = u
	t.mu.Unlock()
}
func (t *FakeTarget) WaitForTimeout(float64) {}
func (t *FakeTarget) Name() string           { return "" }
func (t *FakeTarget) IsDetached() bool       { return t.Detached }
func (t *FakeTarget) FrameElement() (dom.Element, error) {
	if t.FrameElemFn != nil {
		return t.FrameElemFn()
	}
	return nil, dom.ErrUnsupported
}
func (t *FakeTarget) Page() dom.Page { return t.PageRef }

func isErrorsSel(sel string) bool {
	return strings.Contains(sel, "error") && strings.Contains(sel, "invalid") && strings.Contains(sel, "alert")
}

func isTileSel(sel string) bool { return sel == ".task" || sel == "[aria-label^='Challenge Image']" }

// MatchCount mirrors FakeTarget.match_count.
func (t *FakeTarget) MatchCount(sel string) int {
	if t.MatchHook != nil {
		if n, ok := t.MatchHook(sel); ok {
			return n
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(sel, "_signup_") {
		return len(t.Traps)
	}
	if isErrorsSel(sel) {
		return len(t.Errors)
	}
	if isTileSel(sel) {
		if strings.Contains(t.Url, "frame=challenge") {
			return len(t.TilesPressed)
		}
		return 0
	}
	if t.VisibleSet[sel] {
		return 1
	}
	if sel == SelCountryValue {
		if t.Values[SelCountryValue] != "" {
			return 1
		}
		return 0
	}
	for v := range t.VisibleSet {
		if sel == v {
			return 1
		}
		if strings.Contains(sel, ":has-text(") {
			parts := strings.SplitN(sel, ":has-text(", 2)
			prefix := parts[0]
			wanted := strings.Trim(strings.TrimSpace(strings.SplitN(parts[1], ")", 2)[0]), `'"`)
			if strings.Contains(v, prefix) || strings.HasPrefix(v, prefix) {
				if strings.Contains(v, ":has-text(") {
					vt := strings.Trim(strings.TrimSpace(strings.SplitN(strings.SplitN(v, ":has-text(", 2)[1], ")", 2)[0]), `'"`)
					if !strings.Contains(strings.ToLower(vt), strings.ToLower(wanted)) {
						continue
					}
				}
				return 1
			}
		}
		if strings.HasPrefix(sel, "[class*='-option']") && v == "[class*='-option']" {
			return 1
		}
	}
	return 0
}

func (t *FakeTarget) isVisible(sel string, idx int) bool {
	if t.VisibleHook != nil {
		if v, ok := t.VisibleHook(sel, idx); ok {
			return v
		}
	}
	if isErrorsSel(sel) {
		t.mu.Lock()
		defer t.mu.Unlock()
		return idx < len(t.Errors)
	}
	return t.MatchCount(sel) > 0
}

func (t *FakeTarget) isEnabled(sel string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.Disabled[sel]
}

func (t *FakeTarget) isChecked(sel string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Checked[sel]
}

// ClickSelector dispatches to ClickHook or the default click.
func (t *FakeTarget) ClickSelector(sel string, idx int) {
	if t.ClickHook != nil {
		t.ClickHook(sel, idx)
		return
	}
	t.BaseClick(sel, idx)
}

// BaseClick is FakeTarget.click_selector.
func (t *FakeTarget) BaseClick(sel string, idx int) {
	t.record(Action{Kind: "click", Sel: sel, Value: idx})
	t.mu.Lock()
	defer t.mu.Unlock()
	if isTileSel(sel) && idx < len(t.TilesPressed) {
		t.TilesPressed[idx] = !t.TilesPressed[idx]
	}
	if strings.Contains(sel, "label:has-text(") || strings.Contains(sel, "label[for=") {
		t.Checked[sel] = true
		if strings.Contains(sel, "label[for='") {
			id := strings.SplitN(strings.SplitN(sel, "label[for='", 2)[1], "'", 2)[0]
			if id != "" {
				t.Checked["#"+id] = true
			}
		}
	}
}

func (t *FakeTarget) checkSelector(sel string) {
	t.record(Action{Kind: "check", Sel: sel})
	t.mu.Lock()
	t.Checked[sel] = true
	t.mu.Unlock()
}

func (t *FakeTarget) setValue(sel, v string) {
	t.record(Action{Kind: "fill", Sel: sel, Value: v})
	t.mu.Lock()
	t.Values[sel] = v
	t.mu.Unlock()
}

func (t *FakeTarget) typeValue(sel, v string) {
	t.record(Action{Kind: "type", Sel: sel, Value: v})
	t.mu.Lock()
	t.Values[sel] += v
	t.mu.Unlock()
}

func (t *FakeTarget) getValue(sel string, idx int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(sel, "_signup_") && idx < len(t.Traps) {
		return t.Traps[idx][1]
	}
	return t.Values[sel]
}

func (t *FakeTarget) getAttribute(sel string, idx int, name string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(sel, "_signup_") && name == "id" && idx < len(t.Traps) {
		return t.Traps[idx][0]
	}
	if isTileSel(sel) && name == "aria-pressed" && idx < len(t.TilesPressed) {
		if t.TilesPressed[idx] {
			return "true"
		}
		return "false"
	}
	return ""
}

func (t *FakeTarget) innerText(sel string, idx int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case isErrorsSel(sel):
		if idx < len(t.Errors) {
			return t.Errors[idx]
		}
		return ""
	case sel == ".button-submit":
		return t.SubmitLabel
	case sel == ".prompt-text" || sel == ".challenge-prompt":
		return t.ChallengePrompt
	case sel == "body":
		return t.BodyText
	case sel == SelCountryValue:
		return t.Values[SelCountryValue]
	}
	return ""
}

// FakeLocator is FakeLocator.
type FakeLocator struct {
	t   *FakeTarget
	sel string
	idx int
}

var errNoSubLocator = errors.New("'FakeLocator' object has no attribute 'locator'")

func (l *FakeLocator) First() dom.Locator { return &FakeLocator{l.t, l.sel, 0} }
func (l *FakeLocator) Last() dom.Locator {
	c := max(1, l.t.MatchCount(l.sel))
	return &FakeLocator{l.t, l.sel, c - 1}
}
func (l *FakeLocator) Nth(i int) dom.Locator              { return &FakeLocator{l.t, l.sel, i} }
func (l *FakeLocator) Locator(string) dom.Locator         { return ErrLocator{errNoSubLocator} }
func (l *FakeLocator) FilterExactText(string) dom.Locator { return l }
func (l *FakeLocator) Count() (int, error)                { return l.t.MatchCount(l.sel), nil }
func (l *FakeLocator) All() ([]dom.Locator, error) {
	n := l.t.MatchCount(l.sel)
	out := make([]dom.Locator, n)
	for i := range n {
		out[i] = &FakeLocator{l.t, l.sel, i}
	}
	return out, nil
}
func (l *FakeLocator) IsVisible(float64) (bool, error)  { return l.t.isVisible(l.sel, l.idx), nil }
func (l *FakeLocator) IsEnabled(float64) (bool, error)  { return l.t.isEnabled(l.sel), nil }
func (l *FakeLocator) IsDisabled(float64) (bool, error) { return !l.t.isEnabled(l.sel), nil }
func (l *FakeLocator) IsChecked(float64) (bool, error)  { return l.t.isChecked(l.sel), nil }
func (l *FakeLocator) WaitForVisible(float64) error {
	if l.t.MatchCount(l.sel) == 0 {
		return fmt.Errorf("locator %q not found", l.sel)
	}
	return nil
}
func (l *FakeLocator) ScrollIntoViewIfNeeded(float64) error {
	l.t.record(Action{Kind: "scroll", Sel: l.sel})
	return nil
}
func (l *FakeLocator) BoundingBox(float64) (*dom.Box, error) { return nil, dom.ErrUnsupported }
func (l *FakeLocator) Click(dom.ClickOptions) error {
	l.t.ClickSelector(l.sel, l.idx)
	return nil
}
func (l *FakeLocator) Check(bool, float64) error { l.t.checkSelector(l.sel); return nil }
func (l *FakeLocator) Fill(v string, _ float64) error {
	l.t.setValue(l.sel, v)
	return nil
}
func (l *FakeLocator) Type(v string, _ float64) error { l.t.typeValue(l.sel, v); return nil }
func (l *FakeLocator) SelectOption(v string, _ float64) error {
	l.t.setValue(l.sel, v)
	return nil
}
func (l *FakeLocator) InputValue(float64) (string, error) { return l.t.getValue(l.sel, l.idx), nil }
func (l *FakeLocator) GetAttribute(name string, _ float64) (string, error) {
	return l.t.getAttribute(l.sel, l.idx, name), nil
}
func (l *FakeLocator) InnerText(float64) (string, error) { return l.t.innerText(l.sel, l.idx), nil }
func (l *FakeLocator) Screenshot(float64, int) ([]byte, error) {
	if l.t.PNGHook != nil {
		return l.t.PNGHook(l.sel, l.idx), nil
	}
	return PNG1x1, nil
}

// ErrLocator fails every call (an attribute the Python fake does not have).
type ErrLocator struct{ Err error }

func (e ErrLocator) First() dom.Locator                           { return e }
func (e ErrLocator) Last() dom.Locator                            { return e }
func (e ErrLocator) Nth(int) dom.Locator                          { return e }
func (e ErrLocator) Locator(string) dom.Locator                   { return e }
func (e ErrLocator) FilterExactText(string) dom.Locator           { return e }
func (e ErrLocator) Count() (int, error)                          { return 0, e.Err }
func (e ErrLocator) All() ([]dom.Locator, error)                  { return nil, e.Err }
func (e ErrLocator) IsVisible(float64) (bool, error)              { return false, e.Err }
func (e ErrLocator) IsEnabled(float64) (bool, error)              { return false, e.Err }
func (e ErrLocator) IsDisabled(float64) (bool, error)             { return false, e.Err }
func (e ErrLocator) IsChecked(float64) (bool, error)              { return false, e.Err }
func (e ErrLocator) WaitForVisible(float64) error                 { return e.Err }
func (e ErrLocator) ScrollIntoViewIfNeeded(float64) error         { return e.Err }
func (e ErrLocator) BoundingBox(float64) (*dom.Box, error)        { return nil, e.Err }
func (e ErrLocator) Click(dom.ClickOptions) error                 { return e.Err }
func (e ErrLocator) Check(bool, float64) error                    { return e.Err }
func (e ErrLocator) Fill(string, float64) error                   { return e.Err }
func (e ErrLocator) Type(string, float64) error                   { return e.Err }
func (e ErrLocator) SelectOption(string, float64) error           { return e.Err }
func (e ErrLocator) InputValue(float64) (string, error)           { return "", e.Err }
func (e ErrLocator) GetAttribute(string, float64) (string, error) { return "", e.Err }
func (e ErrLocator) InnerText(float64) (string, error)            { return "", e.Err }
func (e ErrLocator) Screenshot(float64, int) ([]byte, error)      { return nil, e.Err }

// FakeKeyboard has only type(), like the Python FakeKeyboard.
type FakeKeyboard struct{ P *FakePage }

func (k FakeKeyboard) Type(text string, _ float64) error {
	k.P.record(Action{Kind: "keyboard.type", Value: text})
	return nil
}

// FakeKeyboardUpDown adds down()/up() that do nothing (keystrokes are swallowed).
type FakeKeyboardUpDown struct{ FakeKeyboard }

func (FakeKeyboardUpDown) Down(string) error { return nil }
func (FakeKeyboardUpDown) Up(string) error   { return nil }

// FakeMouse has only click().
type FakeMouse struct{ P *FakePage }

func (m FakeMouse) Click(x, y float64) error {
	m.P.record(Action{Kind: "mouse.click", Value: [2]float64{x, y}})
	return nil
}

// FakePage is FakePage: a FakeTarget that is also its own main frame.
type FakePage struct {
	*FakeTarget
	fmu          sync.Mutex
	frames       []dom.Frame
	Kb           any
	Ms           any
	PaymentMode  string // success | crashed_iframe | declined
	PaymentFrame *FakeTarget
	GotoHook     func(url string)
}

// NewFakePage returns a page in the given payment mode ("" = success).
func NewFakePage(paymentMode string) *FakePage {
	if paymentMode == "" {
		paymentMode = "success"
	}
	p := &FakePage{FakeTarget: NewFakeTarget("about:blank"), PaymentMode: paymentMode}
	p.frames = []dom.Frame{p}
	p.Kb = FakeKeyboard{p}
	p.Ms = FakeMouse{p}
	p.ClickHook = p.PageClick
	return p
}

func (p *FakePage) Frames() []dom.Frame {
	p.fmu.Lock()
	defer p.fmu.Unlock()
	return append([]dom.Frame(nil), p.frames...)
}

// SetFrames replaces page.frames.
func (p *FakePage) SetFrames(f ...dom.Frame) {
	p.fmu.Lock()
	p.frames = f
	p.fmu.Unlock()
}

// AddFrame appends a frame.
func (p *FakePage) AddFrame(f dom.Frame) {
	p.fmu.Lock()
	p.frames = append(p.frames, f)
	p.fmu.Unlock()
}

func (p *FakePage) MainFrame() dom.Frame                             { return p }
func (p *FakePage) Mouse() any                                       { return p.Ms }
func (p *FakePage) Keyboard() any                                    { return p.Kb }
func (p *FakePage) Page() dom.Page                                   { return nil }
func (p *FakePage) Title() (string, error)                           { return "", nil }
func (p *FakePage) Screenshot(dom.ScreenshotOptions) ([]byte, error) { return PNG1x1, nil }
func (p *FakePage) BringToFront() error {
	p.record(Action{Kind: "bring_to_front"})
	return nil
}

// Goto mirrors FakePage.goto: verify/token URLs open the account page, anything else the
// identity page with the hCaptcha token already set.
func (p *FakePage) Goto(url string, _ float64) error {
	if p.GotoHook != nil {
		p.GotoHook(url)
		return nil
	}
	p.BaseGoto(url)
	return nil
}

// BaseGoto is the default goto.
func (p *FakePage) BaseGoto(url string) {
	p.SetURL(url)
	p.record(Action{Kind: "goto", Value: url})
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.Contains(url, "verify") || strings.Contains(url, "token=") {
		p.VisibleSet = set("input[name='password']", "input[name='matchPassword']", "#individual-customer-radio",
			"#corporate-customer-radio", "#accountNameInput", "[class*='control']:has(#react-select-3-input)",
			"[class*='-option']", "label:has-text('home region cannot be changed')", "button:has-text('Continue')")
	} else {
		p.VisibleSet = set(SelCountryControl, SelReactSelectOption, "[class*='-option']", "#firstName", "#lastName",
			"#email", "#verifyMyEmail", "textarea[name='h-captcha-response']")
		p.Values["textarea[name='h-captcha-response']"] = "tok_" + strings.Repeat("x", 60)
	}
	p.Disabled = map[string]bool{}
}

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// PageClick is FakePage.click_selector: the page transitions of the signup flow.
func (p *FakePage) PageClick(sel string, idx int) {
	p.BaseClick(sel, idx)
	p.mu.Lock()
	vis := p.VisibleSet
	switch {
	case sel == SelReactSelectOption && vis[SelCountryControl]:
		p.Values[SelCountryValue] = "United States"
	}
	switch {
	case sel == "button:has-text('Continue')" && vis["input[name='password']"]:
		p.VisibleSet = set("#address1", "#address2", "#city", "#postalcode", "#county", "#phoneNumber",
			"[class*='control']:has(#react-select-4-input)", "[class*='-option']", "button:has-text('Continue')")
	case sel == "button:has-text('Continue')" && vis["#address1"]:
		p.VisibleSet = set("button:has-text('Add payment verification method')", "#startMyTrialBtn")
	case strings.Contains(sel, "Add payment verification method"):
		p.VisibleSet["#ps-cc-button"] = true
	case sel == "#ps-cc-button":
		mode := p.PaymentMode
		p.mu.Unlock()
		if mode == "crashed_iframe" {
			pf := NewFakeTarget("chrome-error://chromewebdata/")
			pf.BodyText = "This site can't be reached ERR_PROXY_CONNECTION_FAILED"
			p.PaymentFrame = pf
			p.SetFrames(p, pf)
		} else {
			pf := NewFakeTarget("https://secureacceptance.cybersource.com/embedded/pay")
			pf.Visible("#bill_to_forename", "#bill_to_surname", "label[for='card_type_001']", "label[for='card_type_002']",
				"#card_type_001", "#card_type_002", "#card_number", "#card_expiry_month", "#card_expiry_year", "#card_cvn",
				"input[type='submit'][name='commit']")
			pf.ClickHook = func(s string, i int) {
				pf.BaseClick(s, i)
				if strings.Contains(s, "commit") {
					if p.PaymentMode == "declined" {
						p.Visible("#ps-error-close-button")
						pf.mu.Lock()
						pf.Errors = append(pf.Errors, "Transaction declined by issuing bank")
						pf.mu.Unlock()
					} else {
						p.Visible("#ps-success-close-button")
					}
				}
			}
			p.PaymentFrame = pf
			p.SetFrames(p, pf)
		}
		return
	case sel == "#ps-success-close-button":
		delete(p.VisibleSet, "#ps-success-close-button")
		p.mu.Unlock()
		p.SetFrames(p)
		p.mu.Lock()
		p.VisibleSet["label:has-text('agree to the terms')"] = true
		p.VisibleSet["#startMyTrialBtn"] = true
		p.Disabled["#startMyTrialBtn"] = true
	case strings.Contains(sel, "agree to the terms") || strings.Contains(sel, "Agreement"):
		delete(p.Disabled, "#startMyTrialBtn")
	case sel == "#startMyTrialBtn":
		p.Url = "https://cloud.oracle.com/getting-started"
		p.BodyText = "Welcome to Oracle Cloud. Setting up your account."
	}
	p.mu.Unlock()
}

var (
	_ dom.Page  = (*FakePage)(nil)
	_ dom.Frame = (*FakePage)(nil)
	_ dom.Frame = (*FakeTarget)(nil)
)
