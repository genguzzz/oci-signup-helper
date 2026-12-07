package browser

// Port of tests/test_account_stage_retry.py: account page behaviour on a stage retry and for
// countries with extra fields, and card brand selection in a slowly rendering payment frame.

import (
	"strings"
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

type acctPage struct {
	present map[string]bool
	values  map[string]string
	clicks  []string
	typed   [][2]string
	checked bool
	kb      *acctKeyboard
}

type acctKeyboard struct{ pressed []string }

func (k *acctKeyboard) Press(key string) error { k.pressed = append(k.pressed, key); return nil }

func newAcctPage(present ...string) *acctPage {
	p := &acctPage{present: map[string]bool{}, values: map[string]string{}, kb: &acctKeyboard{}}
	for _, s := range present {
		p.present[s] = true
	}
	return p
}

func (p *acctPage) Locator(sel string) dom.Locator                   { return &box{p, sel} }
func (p *acctPage) URL() string                                      { return "" }
func (p *acctPage) WaitForTimeout(float64)                           {}
func (p *acctPage) Frames() []dom.Frame                              { return nil }
func (p *acctPage) MainFrame() dom.Frame                             { return nil }
func (p *acctPage) Mouse() any                                       { return nil }
func (p *acctPage) Keyboard() any                                    { return p.kb }
func (p *acctPage) Goto(string, float64) error                       { return nil }
func (p *acctPage) Screenshot(dom.ScreenshotOptions) ([]byte, error) { return nil, dom.ErrUnsupported }
func (p *acctPage) BringToFront() error                              { return nil }
func (p *acctPage) Title() (string, error)                           { return "", nil }

type box struct {
	p   *acctPage
	sel string
}

func (b *box) First() dom.Locator                 { return b }
func (b *box) Last() dom.Locator                  { return b }
func (b *box) Nth(int) dom.Locator                { return b }
func (b *box) Locator(sel string) dom.Locator     { return &box{b.p, b.sel + " >> " + sel} }
func (b *box) FilterExactText(string) dom.Locator { return b }
func (b *box) Count() (int, error) {
	if b.p.present[b.sel] {
		return 1, nil
	}
	return 0, nil
}
func (b *box) All() ([]dom.Locator, error)                  { return []dom.Locator{b}, nil }
func (b *box) IsVisible(float64) (bool, error)              { n, _ := b.Count(); return n > 0, nil }
func (b *box) IsEnabled(float64) (bool, error)              { return true, nil }
func (b *box) IsDisabled(float64) (bool, error)             { return false, nil }
func (b *box) IsChecked(float64) (bool, error)              { return b.p.checked, nil }
func (b *box) WaitForVisible(float64) error                 { return nil }
func (b *box) ScrollIntoViewIfNeeded(float64) error         { return nil }
func (b *box) BoundingBox(float64) (*dom.Box, error)        { return nil, dom.ErrUnsupported }
func (b *box) Check(bool, float64) error                    { return nil }
func (b *box) SelectOption(string, float64) error           { return nil }
func (b *box) InnerText(float64) (string, error)            { return "", nil }
func (b *box) Screenshot(float64, int) ([]byte, error)      { return nil, dom.ErrUnsupported }
func (b *box) InputValue(float64) (string, error)           { return b.p.values[b.sel], nil }
func (b *box) GetAttribute(string, float64) (string, error) { return "", nil }
func (b *box) Click(dom.ClickOptions) error {
	b.p.clicks = append(b.p.clicks, b.sel)
	if strings.HasPrefix(b.sel, "label") {
		b.p.checked = !b.p.checked
	}
	return nil
}
func (b *box) Fill(v string, _ float64) error { b.p.values[b.sel] = v; return nil }
func (b *box) Type(v string, _ float64) error {
	b.p.typed = append(b.p.typed, [2]string{b.sel, v})
	b.p.values[b.sel] += v
	return nil
}

const (
	ackLabel = "label:has-text('home region cannot be changed')"
	ackBox   = ackLabel + " >> input[type='checkbox']"
	deptSel  = "input[name='departmentName']"
	jobSel   = "input[name='jobTitle']"
)

func acctSession(t *testing.T, extra map[string]string) *Session {
	prof := map[string]string{"first_name": "Wenjie", "last_name": "Zeng"}
	for k, v := range extra {
		prof[k] = v
	}
	return newTestSession(t, SessionConfig{TaskID: "t1", Profile: prof, WaitScale: 0.01})
}

func count(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

func TestTickBoxLeavesAnAlreadyCheckedBoxAlone(t *testing.T) {
	p := newAcctPage(ackLabel, ackBox)
	p.checked = true
	if !acctSession(t, nil).tickBox(p, []string{ackLabel}, "ack", "") || !p.checked || count(p.clicks, ackLabel) != 0 {
		t.Fatal("box was touched")
	}
}

func TestTickBoxChecksAnUncheckedBoxOnce(t *testing.T) {
	p := newAcctPage(ackLabel, ackBox)
	if !acctSession(t, nil).tickBox(p, []string{ackLabel}, "ack", "") || !p.checked || count(p.clicks, ackLabel) != 1 {
		t.Fatalf("checked=%v clicks=%v", p.checked, p.clicks)
	}
}

func TestAlternateNameDefaultsToEnglishFirstLast(t *testing.T) {
	p := newAcctPage("#alternateName")
	acctSession(t, nil).fillAlternateName(p)
	if p.values["#alternateName"] != "Wenjie Zeng" {
		t.Fatal(p.values["#alternateName"])
	}
}

func TestAlternateNameStripsNonEnglishCharacters(t *testing.T) {
	p := newAcctPage("#alternateName")
	acctSession(t, map[string]string{"alternate_name": "曾 Wen-jie"}).fillAlternateName(p)
	if p.values["#alternateName"] != "Wen jie" {
		t.Fatal(p.values["#alternateName"])
	}
}

func TestAlternateNameSkippedWhenFieldAbsentOrFilled(t *testing.T) {
	p := newAcctPage()
	acctSession(t, nil).fillAlternateName(p)
	if len(p.typed) != 0 {
		t.Fatal("typed into absent field")
	}
	p = newAcctPage("#alternateName")
	p.values["#alternateName"] = "Zeng Wenjie"
	acctSession(t, nil).fillAlternateName(p)
	if len(p.typed) != 0 {
		t.Fatal("retyped a filled field")
	}
}

func TestUnchangedValueIsNotRetyped(t *testing.T) {
	p := newAcctPage("#accountNameInput")
	p.values["#accountNameInput"] = "acme01"
	if !acctSession(t, nil).typIfChanged(p, "#accountNameInput", "acme01", "Account Name", typOpts{}) || len(p.typed) != 0 {
		t.Fatal("retyped")
	}
	if !acctSession(t, nil).typIfChanged(p, "#accountNameInput", "acme02", "Account Name", typOpts{}) || p.values["#accountNameInput"] != "acme02" {
		t.Fatal(p.values["#accountNameInput"])
	}
}

func TestDepartmentNameDefaultsAndBlurs(t *testing.T) {
	p := newAcctPage(deptSel)
	acctSession(t, nil).fillDepartmentName(p)
	if p.values[deptSel] != "IT Department" || strings.Join(p.kb.pressed, ",") != "Tab" {
		t.Fatal(p.values[deptSel], p.kb.pressed)
	}
}

func TestDepartmentAndJobTitleFilledTogether(t *testing.T) {
	p := newAcctPage(deptSel, jobSel)
	acctSession(t, map[string]string{"department_name": "Engineering", "job_title": "Developer"}).fillDepartmentName(p)
	if p.values[deptSel] != "Engineering" || p.values[jobSel] != "Developer" || strings.Join(p.kb.pressed, ",") != "Tab" {
		t.Fatal(p.values, p.kb.pressed)
	}
}

func TestJobTitleDefaultsWhenBlank(t *testing.T) {
	p := newAcctPage(deptSel, jobSel)
	acctSession(t, nil).fillDepartmentName(p)
	if p.values[jobSel] != "Backend Engineer" {
		t.Fatal(p.values[jobSel])
	}
}

func TestDepartmentNameSkippedWhenAbsentOrFilled(t *testing.T) {
	p := newAcctPage()
	acctSession(t, nil).fillDepartmentName(p)
	if len(p.typed) != 0 || len(p.kb.pressed) != 0 {
		t.Fatal("touched absent field")
	}
	p = newAcctPage(deptSel)
	p.values[deptSel] = "Research"
	acctSession(t, nil).fillDepartmentName(p)
	if len(p.typed) != 0 || len(p.kb.pressed) != 0 {
		t.Fatal("touched filled field")
	}
}

// delayedPaymentFrame renders its card-type radios after delayPolls count() calls.
type delayedPaymentFrame struct {
	delayPolls       int
	labelChecksRadio bool
	present          bool
	polls            int
	radioChecked     bool
	actions          [][2]string
}

func (f *delayedPaymentFrame) Locator(sel string) dom.Locator { return &delayedLoc{f, sel} }
func (f *delayedPaymentFrame) URL() string                    { return "" }
func (f *delayedPaymentFrame) WaitForTimeout(float64)         {}

type delayedLoc struct {
	f   *delayedPaymentFrame
	sel string
}

func (l *delayedLoc) First() dom.Locator                 { return l }
func (l *delayedLoc) Last() dom.Locator                  { return l }
func (l *delayedLoc) Nth(int) dom.Locator                { return l }
func (l *delayedLoc) Locator(string) dom.Locator         { return l }
func (l *delayedLoc) FilterExactText(string) dom.Locator { return l }
func (l *delayedLoc) Count() (int, error) {
	l.f.polls++
	if !l.f.present || l.f.polls <= l.f.delayPolls {
		return 0, nil
	}
	if l.sel == "label[for='card_type_002']" || l.sel == "#card_type_002" {
		return 1, nil
	}
	return 0, nil
}
func (l *delayedLoc) All() ([]dom.Locator, error)                  { return nil, nil }
func (l *delayedLoc) IsVisible(float64) (bool, error)              { n, _ := l.Count(); return n > 0, nil }
func (l *delayedLoc) IsEnabled(float64) (bool, error)              { return true, nil }
func (l *delayedLoc) IsDisabled(float64) (bool, error)             { return false, nil }
func (l *delayedLoc) IsChecked(float64) (bool, error)              { return l.f.radioChecked, nil }
func (l *delayedLoc) WaitForVisible(float64) error                 { return nil }
func (l *delayedLoc) ScrollIntoViewIfNeeded(float64) error         { return nil }
func (l *delayedLoc) BoundingBox(float64) (*dom.Box, error)        { return nil, dom.ErrUnsupported }
func (l *delayedLoc) Fill(string, float64) error                   { return nil }
func (l *delayedLoc) Type(string, float64) error                   { return nil }
func (l *delayedLoc) SelectOption(string, float64) error           { return nil }
func (l *delayedLoc) InputValue(float64) (string, error)           { return "", nil }
func (l *delayedLoc) GetAttribute(string, float64) (string, error) { return "", nil }
func (l *delayedLoc) InnerText(float64) (string, error)            { return "", nil }
func (l *delayedLoc) Screenshot(float64, int) ([]byte, error)      { return nil, nil }
func (l *delayedLoc) Click(dom.ClickOptions) error {
	l.f.actions = append(l.f.actions, [2]string{"click", l.sel})
	if l.sel == "label[for='card_type_002']" && l.f.labelChecksRadio {
		l.f.radioChecked = true
	}
	return nil
}
func (l *delayedLoc) Check(bool, float64) error {
	l.f.actions = append(l.f.actions, [2]string{"check", l.sel})
	if l.sel == "#card_type_002" {
		l.f.radioChecked = true
	}
	return nil
}

func hasAction(acts [][2]string, kind, sel string) bool {
	for _, a := range acts {
		if a[0] == kind && a[1] == sel {
			return true
		}
	}
	return false
}

var mcBrand = CardBrand{"002", "Mastercard", "#card_type_002"}

func TestSelectCardBrandWaitsForDelayedIframeRender(t *testing.T) {
	f := &delayedPaymentFrame{delayPolls: 3, labelChecksRadio: true, present: true}
	acctSession(t, nil).selectCardBrand(f, mcBrand)
	if !f.radioChecked || !hasAction(f.actions, "click", "label[for='card_type_002']") {
		t.Fatal(f.actions)
	}
}

func TestSelectCardBrandFallsBackToRadioCheckIfLabelLeavesUnchecked(t *testing.T) {
	f := &delayedPaymentFrame{delayPolls: 0, labelChecksRadio: false, present: true}
	acctSession(t, nil).selectCardBrand(f, mcBrand)
	if !f.radioChecked || !hasAction(f.actions, "click", "label[for='card_type_002']") || !hasAction(f.actions, "check", "#card_type_002") {
		t.Fatal(f.actions)
	}
}

func TestSelectCardBrandBlocksInsteadOfSilentlySkippingWhenAbsent(t *testing.T) {
	f := &delayedPaymentFrame{present: false}
	s := acctSession(t, nil)
	if catchBlocked(func() { s.selectCardBrand(f, mcBrand) }) == nil {
		t.Fatal("did not block")
	}
}
