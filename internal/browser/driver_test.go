package browser

// Port of tests/test_browser_driver.py: the stage flow against FakePage, operator controls,
// payment blockers, multi-session management and the zero-evaluate rule.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

type fakeMail struct{}

func (fakeMail) WaitForVerificationLink(string, string, int) (string, error) {
	return "https://signup.oraclecloud.com/verify?token=SUPER_SECRET_QUERY_TOKEN_999", nil
}

type fakeLauncher struct {
	mu       sync.Mutex
	pageFor  func(LaunchOptions) dom.Page
	launches []LaunchOptions
	contexts []ContextOptions
	hang     <-chan struct{}
}

type fakeBrowser struct {
	l    *fakeLauncher
	page dom.Page
}
type fakeContext struct{ page dom.Page }

func (c fakeContext) NewPage() (dom.Page, error) { return c.page, nil }
func (b fakeBrowser) NewContext(o ContextOptions) (ContextHandle, error) {
	b.l.mu.Lock()
	b.l.contexts = append(b.l.contexts, o)
	b.l.mu.Unlock()
	return fakeContext{b.page}, nil
}
func (b fakeBrowser) Close() error { return nil }

func (l *fakeLauncher) Launch(o LaunchOptions) (BrowserHandle, error) {
	l.mu.Lock()
	l.launches = append(l.launches, o)
	l.mu.Unlock()
	if l.hang != nil {
		// Stands in for a browser call stuck until its X server disappears.
		select {
		case <-l.hang:
		case <-time.After(10 * time.Second):
		}
		return nil, errors.New("Target closed: X connection lost")
	}
	return fakeBrowser{l, l.pageFor(o)}, nil
}

func (l *fakeLauncher) launchCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.launches)
}

func singlePage(p dom.Page) *fakeLauncher {
	return &fakeLauncher{pageFor: func(LaunchOptions) dom.Page { return p }}
}

var sampleProfile = map[string]string{
	"country": "United States", "account_type": "Individual", "first_name": "Alex", "last_name": "Rivera",
	"email": "alex@example.com", "password": "UltraSecret!Password99", "account_name": "alex-cloud-01",
	"home_region": "US West (San Jose)", "address_line1": "303 N Broadway", "city": "Billings",
	"state_province": "Montana", "postal_code": "59101", "county": "Yellowstone County", "phone": "14062080550",
}

var sampleCard = map[string]any{
	"id": "card12345678", "brand": "mastercard", "cardholder_name": "Alex Rivera", "cardholder_first": "Alex",
	"cardholder_last": "Rivera", "number": "5555555555554444", "cvv": "987", "exp_month": "10", "exp_year": "2029",
}

func opts(startTrial bool) map[string]any {
	return map[string]any{"auto_solve_captcha": true, "auto_email_verify": true, "auto_submit_payment": true, "auto_start_trial": startTrial}
}

func newTestSession(t *testing.T, c SessionConfig) *Session {
	t.Helper()
	if c.WaitScale == 0 {
		c.WaitScale = 0.005
	}
	if c.KeepAliveSeconds == 0 {
		c.KeepAliveSeconds = 30
	}
	if c.Profile == nil {
		c.Profile = sampleProfile
	}
	s, err := NewSession(c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

func TestStaticZeroEvaluateInAutomationModules(t *testing.T) {
	forbidden := regexp.MustCompile(`\.(Evaluate|EvaluateHandle|EvaluateAll|EvalOnSelector|EvalOnSelectorAll|AddInitScript|ExposeFunction|ExposeBinding)\(`)
	// Every package under internal/browser and internal/captcha, except the opt-in debug eval.
	excluded := filepath.Join("dom", "debugeval")
	scanned := 0
	for _, root := range []string{".", filepath.Join("..", "captcha")} {
		err := filepath.WalkDir(root, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if filepath.Clean(f) == excluded {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			scanned++
			if loc := forbidden.FindIndex(src); loc != nil {
				t.Errorf("%s uses forbidden JS evaluation: %s", f, src[loc[0]:loc[1]])
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned < 20 {
		t.Fatalf("only %d files scanned", scanned)
	}
}

func TestFull7StageDriverFlowRedactionAndScreenshots(t *testing.T) {
	page := domtest.NewFakePage("success")
	s := newTestSession(t, SessionConfig{
		TaskID: "task001", Card: sampleCard, Options: opts(true), ScreenshotsDir: filepath.Join(t.TempDir(), "shots"),
		RunID: "run-001", Mail: fakeMail{}, Launcher: singlePage(page),
	})
	s.Start()
	defer s.Stop()
	waitFor(t, 10*time.Second, func() bool { return s.Snapshot().Status == "completed" })
	snap := s.Snapshot()
	if snap.Status != "completed" {
		t.Fatalf("status %s (%s)", snap.Status, snap.Detail)
	}
	if strings.Join(snap.CompletedStages, ",") != strings.Join(Stages, ",") {
		t.Fatalf("completed %v", snap.CompletedStages)
	}
	if snap.Blocker != nil {
		t.Fatal("blocker set")
	}
	if len(snap.Screenshots) < 7 {
		t.Fatalf("only %d screenshots", len(snap.Screenshots))
	}
	// Card brand chosen via label[for='card_type_002'], not the hidden radio.
	found := false
	for _, a := range page.PaymentFrame.ActionsOf() {
		if a.Kind == "click" && a.Sel == "label[for='card_type_002']" {
			found = true
		}
	}
	if !found {
		t.Fatal("brand label not clicked")
	}
	var all []string
	for _, e := range snap.Log {
		all = append(all, e["message"].(string))
	}
	text := strings.Join(all, "\n")
	for _, secret := range []string{"UltraSecret!Password99", "5555555555554444", "987", "SUPER_SECRET_QUERY_TOKEN_999"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked into logs", secret)
		}
	}
	if len(snap.Log) < 10 {
		t.Fatal("too few log entries")
	}
}

func TestPaymentBlockersKeepBrowserAliveAndAllowSkip(t *testing.T) {
	for mode, word := range map[string]string{"crashed_iframe": "proxy", "declined": "declined"} {
		t.Run(mode, func(t *testing.T) {
			page := domtest.NewFakePage(mode)
			o := DefaultManagerOptions()
			o.ScreenshotsDir = filepath.Join(t.TempDir(), "shots")
			o.Mail = fakeMail{}
			o.Launcher = singlePage(page)
			o.WaitScale = 0.005
			m := NewManager(o)
			defer m.Stop("")
			if _, err := m.Start(browserapi.StartRequest{TaskID: "task002", Profile: sampleProfile, Card: sampleCard, Options: opts(false), RunID: "run-002", UseDefaultProxy: true}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, func() bool {
				s := m.Snapshot("")
				return s.Status == "awaiting_human" && s.Blocker != nil && s.Blocker["stage"] == "stage3_payment"
			})
			snap := m.Snapshot("")
			if snap.Status != "awaiting_human" || snap.Blocker == nil || snap.Blocker["stage"] != "stage3_payment" {
				t.Fatalf("unexpected %s %v", snap.Status, snap.Blocker)
			}
			txt := strings.ToLower(snap.Blocker["reason"].(string) + " " + snap.Blocker["hint"].(string))
			if !strings.Contains(txt, word) {
				t.Fatalf("blocker %q lacks %q", txt, word)
			}
			if !strings.HasPrefix(snap.Blocker["screenshot_url"].(string), "/api/screenshots/task002/run-002/") {
				t.Fatal("bad screenshot url")
			}
			if _, err := m.SkipStage("", "stage3_payment"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(250 * time.Millisecond)
			s2 := m.Snapshot("")
			if !inList("stage3_payment", s2.CompletedStages) && s2.StageStates["stage3_payment"]["status"] != "skipped" {
				t.Fatalf("stage not skipped: %v", s2.StageStates["stage3_payment"]["status"])
			}
		})
	}
}

func TestPauseResumeAndRetryStageInteractiveControls(t *testing.T) {
	page := domtest.NewFakePage("success")
	o := DefaultManagerOptions()
	o.ScreenshotsDir = filepath.Join(t.TempDir(), "shots")
	o.Mail = fakeMail{}
	o.Launcher = singlePage(page)
	o.WaitScale = 0.02
	m := NewManager(o)
	defer m.Stop("")
	if _, err := m.Start(browserapi.StartRequest{TaskID: "task003", Profile: sampleProfile, Card: sampleCard, Options: opts(false), RunID: "run-003", UseDefaultProxy: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	_, _ = m.Pause("")
	waitFor(t, 5*time.Second, func() bool { return m.Snapshot("").Status == "paused" })
	snap := m.Snapshot("")
	if snap.Status != "paused" || snap.Blocker == nil || !strings.Contains(strings.ToLower(snap.Blocker["reason"].(string)), "paused") {
		t.Fatalf("not paused: %s %v", snap.Status, snap.Blocker)
	}
	if _, err := m.RetryStage("", "stage1_basic"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		s := m.Snapshot("")
		return s.Status == "awaiting_human" && s.CurrentStage == "stage3_submit"
	})
	snap = m.Snapshot("")
	if snap.CurrentStage != "stage3_submit" {
		t.Fatalf("stage %s status %s", snap.CurrentStage, snap.Status)
	}
	if n, _ := snap.StageStates["stage1_basic"]["attempts"].(int); n < 2 {
		t.Fatalf("attempts %d", n)
	}
}

func TestMultiSessionConcurrentProxiesFocusAndCapacity(t *testing.T) {
	var mu sync.Mutex
	pages := map[string]*domtest.FakePage{}
	l := &fakeLauncher{pageFor: func(o LaunchOptions) dom.Page {
		p := domtest.NewFakePage("success")
		mu.Lock()
		pages[o.ProxyServer] = p
		mu.Unlock()
		return p
	}}
	o := DefaultManagerOptions()
	o.ScreenshotsDir = filepath.Join(t.TempDir(), "shots")
	o.Mail = fakeMail{}
	o.Launcher = l
	o.WaitScale = 0.005
	o.MaxConcurrent = 2
	m := NewManager(o)
	defer m.Stop("")
	start := func(id, proxy string) error {
		_, err := m.Start(browserapi.StartRequest{TaskID: id, Profile: sampleProfile, Card: sampleCard, Options: opts(false), ProxyURL: proxy, RunID: "run-" + id})
		return err
	}
	if err := start("taskA", "socks5://127.0.0.1:10808"); err != nil {
		t.Fatal(err)
	}
	if err := start("taskB", "socks5://127.0.0.1:10820"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		return m.Snapshot("taskA").Status == "awaiting_human" && m.Snapshot("taskB").Status == "awaiting_human"
	})
	if !m.Active() || m.ActiveCount() != 2 || m.CanStartMore() || !m.HasSession("taskA") || !m.HasSession("taskB") {
		t.Fatalf("bad capacity state %v", m.ActiveTaskIDs())
	}
	mu.Lock()
	if pages["socks5://127.0.0.1:10808"] == nil || pages["socks5://127.0.0.1:10820"] == nil {
		t.Fatal("proxies not passed to launch")
	}
	mu.Unlock()
	if err := start("taskC", "socks5://127.0.0.1:10830"); err == nil || !strings.Contains(err.Error(), "maximum concurrent browser sessions") {
		t.Fatalf("expected capacity error, got %v", err)
	}
	focused, err := m.Focus("taskA")
	if err != nil || focused.TaskID != "taskA" || m.ActiveTaskID() != "taskA" || m.Snapshot("").TaskID != "taskA" {
		t.Fatal("focus failed")
	}
	// Focus raises the window asynchronously.
	sawFront := waitFor(t, 5*time.Second, func() bool {
		for _, a := range pages["socks5://127.0.0.1:10808"].ActionsOf() {
			if a.Kind == "bring_to_front" {
				return true
			}
		}
		return false
	})
	if !sawFront {
		t.Fatal("bring_to_front not called")
	}
	sessions := m.SessionsSnapshot()
	if len(sessions) != 2 || sessions[0].TaskID != "taskA" || sessions[0].Extra["focused"] != true {
		t.Fatal("sessions snapshot order")
	}
	_, _ = m.Stop("taskA")
	if m.Snapshot("taskA").Status != "stopped" || m.Snapshot("taskB").Status != "awaiting_human" {
		t.Fatal("stop A affected B")
	}
	if ids := m.ActiveTaskIDs(); len(ids) != 1 || ids[0] != "taskB" || !m.CanStartMore() {
		t.Fatalf("active %v", ids)
	}
	_, _ = m.Stop("")
	if m.ActiveCount() != 0 || m.Active() {
		t.Fatal("still active")
	}
}

type countingBridge struct {
	commands *captcha.CommandQueue
	mu       sync.Mutex
	bound    []dom.Page
}

func (b *countingBridge) Bind(p dom.Page) {
	b.mu.Lock()
	b.bound = append(b.bound, p)
	b.mu.Unlock()
}
func (b *countingBridge) Commands() *captcha.CommandQueue { return b.commands }
func (b *countingBridge) Cancel()                         {}

type overlapSolver struct {
	mu          sync.Mutex
	active, max int
}

func (s *overlapSolver) Ready() bool { return true }
func (s *overlapSolver) Solve(func(string, string)) (captcha.SolveResult, error) {
	s.mu.Lock()
	s.active++
	s.max = max(s.max, s.active)
	s.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	s.mu.Lock()
	s.active--
	s.mu.Unlock()
	return captcha.SolveResult{Solved: true}, nil
}

func TestConcurrentCaptchaSolverLockSerializesAccess(t *testing.T) {
	bridge := &countingBridge{commands: captcha.NewCommandQueue()}
	solver := &overlapSolver{}
	mk := func() *domtest.FakePage {
		p := domtest.NewFakePage("")
		ch := domtest.NewFakeTarget("https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
		ch.Visible(".prompt-text")
		p.SetFrames(p, ch)
		p.Visible("#verifyMyEmail")
		p.Disabled["#verifyMyEmail"] = true
		return p
	}
	s1 := newTestSession(t, SessionConfig{TaskID: "cap1", Bridge: bridge, Solver: solver, WaitScale: 0.01})
	s2 := newTestSession(t, SessionConfig{TaskID: "cap2", Bridge: bridge, Solver: solver, WaitScale: 0.01})
	var wg sync.WaitGroup
	results := make([]bool, 2)
	for i, pair := range []struct {
		s *Session
		p *domtest.FakePage
	}{{s1, mk()}, {s2, mk()}} {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = pair.s.solveWithAgent(pair.p) }()
	}
	wg.Wait()
	if !results[0] || !results[1] {
		t.Fatalf("results %v", results)
	}
	if solver.max != 1 {
		t.Fatalf("overlap %d", solver.max)
	}
	if len(bridge.bound) != 2 {
		t.Fatalf("bound %d", len(bridge.bound))
	}
}

func TestStagePrerequisiteBlocksStage2WithoutVerificationLink(t *testing.T) {
	page := domtest.NewFakePage("success")
	s := newTestSession(t, SessionConfig{TaskID: "prereq-1", Card: sampleCard, StartStage: "stage2_account",
		ScreenshotsDir: filepath.Join(t.TempDir(), "shots"), RunID: "run-prereq", Launcher: singlePage(page)})
	s.Start()
	defer s.Stop()
	waitFor(t, 5*time.Second, func() bool { st := s.Snapshot(); return st.Status == "awaiting_human" && st.Blocker != nil })
	snap := s.Snapshot()
	if snap.Status != "awaiting_human" || snap.Blocker["stage"] != "stage2_account" {
		t.Fatalf("%s %v", snap.Status, snap.Blocker)
	}
	reason := snap.Blocker["reason"].(string)
	if !strings.Contains(reason, "stage1_email") || !strings.Contains(strings.ToLower(reason), "verification link") {
		t.Fatal(reason)
	}
	live, err := s.InspectLive(0)
	if err != nil || live["page_open"] != true {
		t.Fatalf("inspect %v %v", live, err)
	}
	if _, ok := live["frames"].([]any); !ok {
		t.Fatal("frames not a list")
	}
	q, err := s.DebugAction(map[string]any{"action": "query", "selector": "body"}, 0)
	if err != nil || q["ok"] != true {
		t.Fatalf("query %v %v", q, err)
	}
	if _, err := s.DebugAction(map[string]any{"action": "exec_python", "code": "print('hi')"}, 0); err == nil || !strings.Contains(err.Error(), "permanently disabled") {
		t.Fatalf("exec_python: %v", err)
	}
	res, err := s.DebugAction(map[string]any{"action": "screenshot_b64", "quality": 60.0, "max_width": 640.0}, 0)
	if err != nil || res["ok"] != true || len(res["base64"].(string)) <= 10 {
		t.Fatalf("screenshot_b64 %v", err)
	}
}

func TestPaymentCCButtonInsideIframeAndSiteErrorDetection(t *testing.T) {
	page := domtest.NewFakePage("success")
	modal := domtest.NewFakeTarget("https://payment.oraclecloud.com/modal")
	modal.Visible("#ps-cc-button")
	page.ClickHook = func(sel string, idx int) {
		if strings.Contains(sel, "Add payment verification method") {
			page.AddFrame(modal)
			return
		}
		page.PageClick(sel, idx)
	}
	modal.ClickHook = func(sel string, idx int) {
		if sel == "#ps-cc-button" {
			page.ClickSelector("#ps-cc-button", idx)
		}
	}
	s := newTestSession(t, SessionConfig{TaskID: "iframe-cc", Card: sampleCard, Options: opts(true),
		ScreenshotsDir: filepath.Join(t.TempDir(), "shots"), RunID: "run-iframe-cc", Mail: fakeMail{},
		KeepAliveSeconds: 10, Launcher: singlePage(page)})
	s.Start()
	defer s.Stop()
	waitFor(t, 10*time.Second, func() bool { return s.Snapshot().Status == "completed" })
	snap := s.Snapshot()
	if snap.Status != "completed" {
		t.Fatalf("status %s %v", snap.Status, snap.Blocker)
	}
	if snap.StageStates["stage1_email"]["output"].(map[string]any)["has_verification_link"] != true {
		t.Fatal("no link output")
	}
	if snap.StageStates["stage3_payment"]["output"].(map[string]any)["payment_verified"] != true {
		t.Fatal("payment not verified")
	}
}

func catchBlocked(fn func()) (b *stageBlocked) {
	defer func() {
		if r := recover(); r != nil {
			b, _ = r.(*stageBlocked)
			if b == nil {
				panic(r)
			}
		}
	}()
	fn()
	return nil
}

func TestCountrySelectionFailureBlocksStageInsteadOfContinuing(t *testing.T) {
	page := domtest.NewFakePage("")
	page.GotoHook = func(u string) {
		page.BaseGoto(u)
		page.Hide(SelReactSelectOption) // the menu never shows the wanted option
	}
	_ = page.Goto("https://example.test/signup", 0)
	s := newTestSession(t, SessionConfig{TaskID: "country", WaitScale: 0.01})
	if s.selectCountry(page, "United States", 2) {
		t.Fatal("country selected")
	}
	if catchBlocked(func() { s.stage1Basic(page) }) == nil {
		t.Fatal("stage1 did not block")
	}
}

func TestCountrySelectionConfirmsTheShownValue(t *testing.T) {
	page := domtest.NewFakePage("")
	_ = page.Goto("https://example.test/signup", 0)
	s := newTestSession(t, SessionConfig{TaskID: "country-ok", WaitScale: 0.01})
	if !s.selectCountry(page, "United States", 3) {
		t.Fatal("not selected")
	}
	if got := strings.Join(s.stage1FormIssues(page), ","); got != "first_name,last_name,email" {
		t.Fatal(got)
	}
}

func TestTypFallsBackToFillWhenTypedTextWentElsewhere(t *testing.T) {
	page := domtest.NewFakePage("")
	_ = page.Goto("https://example.test/signup", 0)
	s := newTestSession(t, SessionConfig{TaskID: "typ", WaitScale: 0.01})
	s.setPage(page)
	// The keyboard swallows keystrokes, like typing into an input that never got focus.
	page.Kb = domtest.FakeKeyboardUpDown{FakeKeyboard: domtest.FakeKeyboard{P: page}}
	if !s.typ(page, "#firstName", "John", "First Name", typOpts{}) {
		t.Fatal("typ failed")
	}
	if page.Value("#firstName") != "John" {
		t.Fatal(page.Value("#firstName"))
	}
}

func TestStage1BlurNeverClicksFixedCoordinates(t *testing.T) {
	page := domtest.NewFakePage("")
	_ = page.Goto("https://example.test/signup", 0)
	s := newTestSession(t, SessionConfig{TaskID: "blur", WaitScale: 0.01})
	s.blurStage1Form(page)
	for _, a := range page.ActionsOf() {
		if a.Kind == "mouse.click" {
			t.Fatal("clicked fixed coordinates")
		}
	}
}

func TestStage1FailureReloadsThePageAndStartsOver(t *testing.T) {
	page := domtest.NewFakePage("")
	s := newTestSession(t, SessionConfig{TaskID: "reload", WaitScale: 0.01})
	calls := 0
	s.passCaptchaHook = func(dom.Page) {
		calls++
		if calls == 1 {
			panic(&stage1Retry{msg: "hCaptcha not passed"})
		}
	}
	s.stage1Basic(page)
	gotos := 0
	for _, a := range page.ActionsOf() {
		if a.Kind == "goto" {
			gotos++
		}
	}
	if gotos != 2 || calls != 2 {
		t.Fatalf("gotos %d calls %d", gotos, calls)
	}
	if v, _ := s.getStageOutput("stage1_basic")["verify_email_clicked"].(bool); !v {
		t.Fatal("verify not clicked")
	}
}

func TestLegacyStage1CaptchaMapsToStage1Basic(t *testing.T) {
	s := newTestSession(t, SessionConfig{TaskID: "legacy", StartStage: "stage1_captcha"})
	if s.StartStage != "stage1_basic" {
		t.Fatal(s.StartStage)
	}
}
