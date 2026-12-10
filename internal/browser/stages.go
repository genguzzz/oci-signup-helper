package browser

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/human"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

func tokenLength(page dom.Page) int { return captcha.TokenLength(page) }

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		_, host, _, _ := parseURLLoose(raw)
		return host
	}
	return u.Host
}

func errLine(err error) string {
	return jsonval.TruncRunes(firstLine(err.Error()), 160)
}

func clickOpts(timeout float64) human.ClickOpts { return human.ClickOpts{Timeout: timeout} }

// ------------------------------------------------------------------ Stage 1A

// dismissCookieBanner dismisses a cookie consent overlay (e.g. TrustArc "Accept all").
func (s *Session) dismissCookieBanner(page dom.Page) bool {
	for _, sel := range []string{
		"a:has-text('Accept all')",
		"button:has-text('Accept all')",
		"[role='button']:has-text('Accept all')",
		"text=Accept all",
	} {
		ok := false
		_ = try(func() {
			loc := page.Locator(sel).First()
			if dom.Count(loc) > 0 && dom.Visible(loc) {
				must(s.human.ClickLocator(page, loc, clickOpts(4000)))
				s.emit("info", fmt.Sprintf("Dismissed cookie consent banner (%s)", sel))
				s.wait(600)
				ok = true
			}
		})
		if ok {
			return true
		}
	}
	return false
}

// stage1Basic opens the signup page, fills identity, passes hCaptcha and clicks Verify my email.
// One retry unit: a failure anywhere reloads the page and starts over, at most Stage1PageLoads
// times. A missing task value or auto-solve being off blocks at once.
func (s *Session) stage1Basic(page dom.Page) {
	s.checkStage1Profile()
	if s.stage1ReadyToVerify(page) {
		// The operator solved hCaptcha in the live view and clicked Resume: keep their work.
		s.emit("info", "Form is filled and hCaptcha is solved; clicking Verify my email")
		s.submitVerifyEmail(page)
		return
	}
	lastError := ""
	for load := 1; load <= Stage1PageLoads; load++ {
		s.checkControl()
		if load > 1 {
			s.emit("warn", fmt.Sprintf("Stage 1 try %d failed (%s); reloading the signup page", load-1, lastError))
		}
		err := tryKeepBlocked(func() {
			s.openSignupPage(page)
			s.fillIdentity(page)
			if s.passCaptchaHook != nil {
				s.passCaptchaHook(page)
			} else {
				s.passCaptcha(page)
			}
			s.submitVerifyEmail(page)
		})
		if err == nil {
			return
		}
		if rt, ok := err.(*stage1Retry); ok {
			lastError = rt.msg
		} else {
			// page load timeout, detached frame, ...: a reload fixes these
			lastError = errLine(err)
			if lastError == "" {
				lastError = fmt.Sprintf("%T", err)
			}
		}
	}
	panic(blocked(
		fmt.Sprintf("Stage 1 failed after %d page loads: %s", Stage1PageLoads, lastError),
		"Finish the form and hCaptcha in the live view, then click Resume; or click Retry to reload and start over.",
	))
}

func (s *Session) checkStage1Profile() {
	email := strings.TrimSpace(s.prof("email"))
	var missing []string
	for _, k := range []string{"first_name", "last_name"} {
		if strings.TrimSpace(s.prof(k)) == "" {
			missing = append(missing, k)
		}
	}
	if !emailRE.MatchString(email) {
		missing = append(missing, "email")
	}
	if len(missing) > 0 {
		panic(blocked("Task is missing Stage 1 values: "+strings.Join(missing, ", "), "Edit the task, then click Retry."))
	}
}

func (s *Session) stage1ReadyToVerify(page dom.Page) bool {
	n, err := page.Locator(SelVerifyButton).Count()
	if err != nil {
		return false
	}
	return n > 0 && tokenLength(page) > 20 && len(s.stage1FormIssues(page)) == 0
}

func (s *Session) openSignupPage(page dom.Page) {
	s.setDetail("Stage 1: Opening the signup page")
	pageURL := config.SitePageURL()
	s.emit("info", fmt.Sprintf("Navigating to target page (%s)", SafeURL(pageURL)))
	must(page.Goto(pageURL, 90_000))
	if err := page.Locator(SelCountryControl).First().WaitForVisible(60_000); err != nil {
		panic(&stage1Retry{msg: "the signup form did not render"})
	}
	s.human.IdleWander(page)
	s.dismissCookieBanner(page)
	shot := s.captureMilestone("page_opened", "Initial signup page loaded", "stage1_basic")
	s.emitShot("info", "Signup page loaded", shotID(shot))
}

func (s *Session) fillIdentity(page dom.Page) {
	s.setDetail("Stage 1: Filling country, name and email")
	country := strings.TrimSpace(s.prof("country"))
	if country == "" {
		country = "United States"
	}
	if !s.selectCountry(page, country, 3) {
		panic(&stage1Retry{msg: fmt.Sprintf("could not select country '%s'", country)})
	}
	email := strings.ToLower(strings.TrimSpace(s.prof("email")))
	for _, f := range []struct{ sel, value, label string }{
		{SelFirstName, strings.TrimSpace(s.prof("first_name")), "First Name"},
		{SelLastName, strings.TrimSpace(s.prof("last_name")), "Last Name"},
		{SelEmail, email, "Email"},
	} {
		if !s.typ(page, f.sel, f.value, f.label, typOpts{delay: 75}) {
			panic(&stage1Retry{msg: "could not fill " + f.label})
		}
	}
	s.set(func(st *browserState) { st.filledFields = []string{"first_name", "last_name", "email"} })
	s.verifyTrapsEmpty(page)
	// Blurring the last input makes the site validate the form and render hCaptcha.
	s.blurStage1Form(page)
	if !s.waitCaptchaReady(page) {
		panic(&stage1Retry{msg: "hCaptcha did not render after the form was filled"})
	}
	shot := s.captureMilestone("stage1_filled", "Stage 1 identity fields filled", "stage1_basic")
	s.emitShot("info", "Stage 1 fields filled", shotID(shot))
	masked := ""
	if i := strings.Index(email, "@"); i >= 0 {
		masked = jsonval.TruncRunes(email, 3) + "***@" + email[i+1:]
	}
	s.setStageOutput("stage1_basic", map[string]any{"country": country, "email_masked": masked, "form_filled": true})
}

// waitCaptchaReady waits until the hCaptcha checkbox renders, or hCaptcha passed without one.
func (s *Session) waitCaptchaReady(page dom.Page) bool {
	deadline := time.Now().Add(s.scaled(CheckboxWaitSecs))
	for {
		if tokenLength(page) > 20 || captcha.FindCheckboxFrame(page) != nil {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		s.checkControl()
		s.wait(400)
	}
}

func (s *Session) solverReady() bool { return s.solver != nil && s.solver.Ready() }

func (s *Session) passCaptcha(page dom.Page) {
	if tokenLength(page) > 20 {
		s.emit("success", "hCaptcha already cleared")
		return
	}
	if !(s.optBool("auto_solve_captcha", true) && s.solverReady()) {
		panic(blocked(
			"hCaptcha needs a person (auto-solve is off or the solver is not configured)",
			"Solve hCaptcha in the live view, then click Resume.",
		))
	}
	s.set(func(st *browserState) { st.captchaPresent = true; st.detail = "Stage 1: Solving hCaptcha" })
	for attempt := 1; attempt <= CaptchaAttempts; attempt++ {
		s.checkControl()
		s.emit("info", fmt.Sprintf("hCaptcha attempt %d/%d", attempt, CaptchaAttempts))
		if s.solveWithAgent(page) {
			s.set(func(st *browserState) { st.captchaSolved = true; st.captchaPresent = false })
			return
		}
	}
	panic(&stage1Retry{msg: fmt.Sprintf("hCaptcha not passed in %d attempts", CaptchaAttempts)})
}

func (s *Session) submitVerifyEmail(page dom.Page) {
	s.setDetail("Stage 1: Clicking Verify my email")
	if !s.waitVerifyEnabled(page, 8) {
		if issues := s.stage1FormIssues(page); len(issues) > 0 {
			s.emit("warn", fmt.Sprintf("Verify my email is disabled; empty fields: %s. Refilling them", strings.Join(issues, ", ")))
			s.repairStage1Form(page, issues)
		}
		if !s.waitVerifyEnabled(page, 8) {
			if tokenLength(page) <= 20 {
				panic(&stage1Retry{msg: "the hCaptcha token expired before Verify my email"})
			}
			msg := "Verify my email stayed disabled"
			if issues := s.stage1FormIssues(page); len(issues) > 0 {
				msg += fmt.Sprintf(" (empty: %s)", strings.Join(issues, ", "))
			}
			panic(&stage1Retry{msg: msg})
		}
	}
	s.mu.Lock()
	s.verifyTSMs = time.Now().UnixMilli() - 5000
	ts := s.verifyTSMs
	s.mu.Unlock()
	btn := page.Locator(SelVerifyButton).First()
	must(s.human.ClickLocator(page, btn, clickOpts(15_000)))
	s.emit("info", "Clicked Verify my email; waiting for the site to send the mail")
	// The site disables or removes the button once the request is accepted.
	deadline := time.Now().Add(s.scaled(15))
	for time.Now().Before(deadline) {
		s.checkControl()
		n, err := btn.Count()
		if err != nil || n == 0 {
			break
		}
		en, err := btn.IsEnabled(1000)
		if err != nil || !en {
			break
		}
		s.wait(500)
	}
	s.captureMilestone("verify_email_clicked", "Clicked Verify my email button", "stage1_basic")
	out := s.getStageOutput("stage1_basic")
	out["verify_email_clicked"] = true
	out["verify_ts_ms"] = ts
	s.setStageOutput("stage1_basic", out)
}

// blurStage1Form clicks the form heading (plain text, no links) to blur the last input. Never
// click fixed coordinates: the window size follows the display, and the bottom-right corner holds
// the site's chat popup with phone and country links.
func (s *Session) blurStage1Form(page dom.Page) {
	ok := false
	_ = try(func() {
		heading := page.Locator(SelFormHeading).First()
		if dom.Count(heading) > 0 && dom.Visible(heading) {
			must(s.human.ClickLocator(page, heading, clickOpts(5_000)))
			ok = true
		}
	})
	if ok {
		return
	}
	_ = s.human.PressKey(page, "Tab")
}

func (s *Session) countryValue(page dom.Page) string {
	loc := page.Locator(SelCountryValue).First()
	if dom.Count(loc) == 0 {
		return ""
	}
	t, err := loc.InnerText(2000)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(t)
}

// selCountryMenu is the open country menu; its box is the visible part of the scrolling list.
const selCountryMenu = "[class*='-menu']:has([id^='react-select-'][id*='-option-'])"

// selOpenMenu is any open react-select menu (state/province, home region).
const selOpenMenu = "[class*='-menu']:has([class*='-option'])"

// selectCountry opens the country menu, clicks the option whose text is exactly country, and
// confirms the control shows it. False only after every attempt failed.
func (s *Session) selectCountry(page dom.Page, country string, attempts int) bool {
	if s.countryValue(page) == country {
		s.emit("info", "Country/territory already set: "+country)
		return true
	}
	lastErr := ""
	for attempt := 1; attempt <= attempts; attempt++ {
		s.checkControl()
		done := false
		err := tryKeepBlocked(func() {
			ctrl := page.Locator(SelCountryControl).First()
			must(ctrl.WaitForVisible(20_000))
			must(s.human.ClickLocator(page, ctrl, clickOpts(10_000)))
			options := page.Locator(SelReactSelectOption)
			must(options.First().WaitForVisible(8_000))
			// Type to filter the ~250 entries, as a person would, instead of wheeling through them.
			must(s.human.TypeText(page, nil, country, human.TypeOpts{BaseDelayMs: 80}))
			s.wait(700)
			opt := options.FilterExactText(country).First()
			if dom.Count(opt) == 0 {
				panic(fmt.Errorf("no option named '%s' among %d options", country, dom.Count(options)))
			}
			s.human.ScrollIntoViewWithin(page, opt, page.Locator(selCountryMenu).First())
			must(s.human.ClickLocator(page, opt, human.ClickOpts{Timeout: 8_000, NoScroll: true}))
			s.wait(600)
			shown := s.countryValue(page)
			if shown == country {
				s.emit("info", "Selected country/territory: "+country)
				done = true
				return
			}
			if shown == "" {
				shown = "nothing"
			}
			lastErr = fmt.Sprintf("control shows '%s' after clicking", shown)
		})
		if done {
			return true
		}
		if err != nil {
			lastErr = errLine(err)
		}
		s.emit("warn", fmt.Sprintf("Country selection attempt %d/%d failed: %s", attempt, attempts, lastErr))
		_ = s.human.PressKey(page, "Escape")
		s.wait(800 * attempt)
	}
	return false
}

// stage1FormIssues names the Stage 1 inputs that are empty (which keep Verify disabled).
func (s *Session) stage1FormIssues(page dom.Page) []string {
	issues := []string{}
	if s.countryValue(page) == "" {
		issues = append(issues, "country")
	}
	for _, f := range []struct{ sel, name string }{{SelFirstName, "first_name"}, {SelLastName, "last_name"}, {SelEmail, "email"}} {
		v, err := page.Locator(f.sel).First().InputValue(2000)
		if err != nil || strings.TrimSpace(v) == "" {
			issues = append(issues, f.name)
		}
	}
	return issues
}

func (s *Session) repairStage1Form(page dom.Page, issues []string) {
	if inList("country", issues) {
		c := strings.TrimSpace(s.prof("country"))
		if c == "" {
			c = "United States"
		}
		s.selectCountry(page, c, 3)
	}
	fields := map[string][3]string{
		"first_name": {SelFirstName, "First Name", strings.TrimSpace(s.prof("first_name"))},
		"last_name":  {SelLastName, "Last Name", strings.TrimSpace(s.prof("last_name"))},
		"email":      {SelEmail, "Email", strings.ToLower(strings.TrimSpace(s.prof("email")))},
	}
	for _, name := range issues {
		if f, ok := fields[name]; ok && f[2] != "" {
			s.typ(page, f[0], f[2], f[1], typOpts{delay: 75})
		}
	}
}

func (s *Session) waitVerifyEnabled(page dom.Page, timeoutS float64) bool {
	deadline := time.Now().Add(s.scaled(timeoutS))
	for {
		if en, err := page.Locator(SelVerifyButton).First().IsEnabled(1500); err == nil && en {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		s.checkControl()
		s.wait(500)
	}
}

func (s *Session) verifyTrapsEmpty(page dom.Page) {
	traps, err := page.Locator("input[id*='" + TrapFieldMarker + "']").All()
	if err != nil {
		return
	}
	var dirty []string
	checked := 0
	for _, el := range traps {
		id, err := el.GetAttribute("id", 0)
		if err != nil {
			continue
		}
		if id == "" {
			id = "<unknown>"
		}
		v, err := el.InputValue(1500)
		if err != nil {
			continue
		}
		checked++
		if v != "" {
			dirty = append(dirty, id)
		}
	}
	if len(dirty) > 0 {
		s.emit("warn", fmt.Sprintf("Warning: hidden trap inputs are non-empty: %s", pyStrList(dirty)))
	} else if checked > 0 {
		s.emit("info", fmt.Sprintf("Verified %d off-screen trap inputs remain empty", checked))
	}
}

func pyStrList(xs []string) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = "'" + x + "'"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// ------------------------------------------------------------------ Stage 1B

func (s *Session) captchaCleared(page dom.Page) bool { return tokenLength(page) > 20 }

func (s *Session) markCaptchaSolved() {
	s.set(func(st *browserState) { st.captchaSolved = true; st.captchaPresent = false })
}

func (s *Session) solveWithAgent(page dom.Page) bool {
	if s.captchaCleared(page) {
		s.markCaptchaSolved()
		return true
	}
	// Only an already-visible, open challenge counts; hCaptcha pre-mounts a hidden frame=challenge
	// iframe before the checkbox is clicked.
	chFrame := captcha.FindOpenChallengeFrame(page)
	if chFrame == nil || (captcha.TileCount(chFrame) == 0 && !captcha.HasCanvasChallenge(chFrame)) {
		if !captcha.WaitForCheckbox(page, s.scaled(CheckboxWaitSecs)) {
			s.emit("warn", fmt.Sprintf("hCaptcha checkbox did not render within %.0fs", CheckboxWaitSecs))
			return false
		}
		if !captcha.ClickCheckbox(page) {
			s.emit("warn", "Failed to click hCaptcha checkbox")
			return false
		}
		s.emit("info", "Clicked hCaptcha checkbox; polling up to 20s for token or image challenge")
		pollDeadline := time.Now().Add(s.scaled(20))
		chFrame = nil
		for {
			s.checkControl()
			if s.captchaCleared(page) {
				s.markCaptchaSolved()
				s.emit("success", "hCaptcha passed directly after checkbox click")
				return true
			}
			if cand := captcha.FindOpenChallengeFrame(page); cand != nil {
				chFrame = cand
				if captcha.TileCount(cand) > 0 || captcha.HasCanvasChallenge(cand) {
					break
				}
			}
			if !time.Now().Before(pollDeadline) {
				if chFrame != nil {
					break
				}
				s.emit("warn", "hCaptcha challenge frame did not become visible within 20s")
				return false
			}
			s.wait(400)
		}
	}

	// Wait for tiles to render before invoking the Vision API solver.
	_, tiles := captcha.WaitForTiles(chFrame, s.scaled(10))
	if tiles == 0 && captcha.HasCanvasChallenge(chFrame) {
		s.emit("info", "hCaptcha opened an interactive canvas challenge; clicking refresh to request a tile grid")
		if captcha.ClickRefresh(chFrame) {
			s.wait(1500)
			_, tiles = captcha.WaitForTiles(chFrame, s.scaled(8))
		}
	}
	if tiles == 0 {
		if s.captchaCleared(page) {
			s.markCaptchaSolved()
			s.emit("success", "hCaptcha cleared while waiting for tiles")
			return true
		}
		if captcha.HasCanvasChallenge(chFrame) {
			s.captureMilestone("captcha_canvas", "hCaptcha served non-tile canvas challenge", "stage1_basic")
			s.emit("warn", "hCaptcha served a canvas/drag challenge (not a tile grid); manual completion needed")
		} else {
			s.emit("warn", "hCaptcha challenge frame is visible but tiles did not render yet")
		}
		return false
	}

	shotChal := s.captureMilestone("captcha_challenge", fmt.Sprintf("hCaptcha image challenge opened (%d tiles)", tiles), "stage1_basic")

	// Acquire the shared solver lock while staying responsive to stop / pause / commands.
	waitedLogged := false
	for {
		s.checkControl()
		s.commands.Serve(0)
		if s.captchaCleared(page) {
			s.markCaptchaSolved()
			return true
		}
		acquired := false
		select {
		case captchaSolverLock <- struct{}{}:
			acquired = true
		case <-time.After(250 * time.Millisecond):
		}
		if acquired {
			break
		}
		if !waitedLogged {
			waitedLogged = true
			s.emit("info", "Waiting for shared hCaptcha solver lock (another session is solving)")
		}
	}

	var outcome captcha.SolveResult
	solved := func() bool {
		defer func() { <-captchaSolverLock }()
		s.checkControl()
		if s.captchaCleared(page) {
			s.markCaptchaSolved()
			return true
		}
		s.bridge.Bind(page)
		s.emitShot("info", fmt.Sprintf("Challenge ready (%d tiles); dispatching to Vision API solver", tiles), shotID(shotChal))
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() {
				if r := recover(); r != nil {
					s.emit("error", fmt.Sprintf("Captcha solver exception: %v", r))
				}
			}()
			res, err := s.solver.Solve(s.emit)
			if err != nil {
				s.emit("error", fmt.Sprintf("Captcha solver exception: %v", err))
				return
			}
			outcome = res
		}()
		func() {
			defer func() {
				if r := recover(); r != nil {
					// Stop / pause / stage jump: tell the solver to give up before its next
					// Vision API call instead of running against a dead page. Cancel aborts its
					// in-flight request; wait (bounded) for it to return before the shared solver
					// lock is released, so it cannot overlap the next session's solve.
					s.bridge.Cancel()
					select {
					case <-done:
					case <-time.After(solverCancelWait):
						browserLog.Warn("captcha solver did not stop within the cancel wait")
					}
					panic(r)
				}
			}()
			for {
				select {
				case <-done:
					return
				default:
				}
				s.checkControl()
				s.bridge.Commands().Serve(120 * time.Millisecond)
				s.commands.Serve(50 * time.Millisecond)
			}
		}()
		return false
	}()
	if solved {
		return true
	}
	if outcome.Solved || s.captchaCleared(page) {
		s.markCaptchaSolved()
		s.emit("success", "hCaptcha verified successfully")
		return true
	}
	s.emit("warn", "Captcha solver attempt did not clear hCaptcha")
	return false
}

// ------------------------------------------------------------------ Stage 1C

func (s *Session) takeManualLink() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	link := s.manualLink
	if link != "" {
		s.manualLink = ""
		s.manualLinkEv.Clear()
	}
	return link
}

func (s *Session) stage1Email(page dom.Page) {
	s.setDetail("Stage 1: Waiting for verification email link")
	email := strings.ToLower(strings.TrimSpace(s.prof("email")))
	autoMail := s.optBool("auto_email_verify", true) && s.mail != nil

	// The Stage 2 password page is already open: no need to fetch the mail.
	if dom.Count(page.Locator("input[name='password']")) > 0 {
		s.emit("info", "Stage 2 account page is already loaded; skipping link lookup")
		s.captureMilestone("email_already_verified", "Stage 2 already active", "stage1_email")
		host := hostOf(page.URL())
		if host == "" {
			host = "active-page"
		}
		s.setStageOutput("stage1_email", map[string]any{"has_verification_link": true, "link_host": host, "stage2_loaded": true})
		return
	}

	link := s.takeManualLink()
	if link == "" && autoMail {
		s.emit("info", "Polling mailbox for verification email link")
		type mailResult struct{ link, err string }
		results := make(chan mailResult, 1)
		go func() {
			var res mailResult
			defer func() {
				if r := recover(); r != nil {
					res.err = jsonval.TruncRunes(fmt.Sprint(r), 240)
				}
				results <- res
			}()
			// The Verify-click timestamp from stage1_basic, else a 30 min lookback (link TTL).
			ts := int64(0)
			switch v := s.getStageOutput("stage1_basic")["verify_ts_ms"].(type) {
			case int64:
				ts = v
			case int:
				ts = int64(v)
			case float64:
				ts = int64(v)
			}
			if ts == 0 {
				s.mu.Lock()
				ts = s.verifyTSMs
				s.mu.Unlock()
			}
			since := "1800"
			if ts != 0 {
				since = strconv.FormatInt(ts, 10)
			}
			l, err := s.mail.WaitForVerificationLink(email, since, 240)
			if err != nil {
				res.err = jsonval.TruncRunes(err.Error(), 240)
				return
			}
			res.link = l
		}()
	poll:
		for {
			select {
			case res := <-results:
				if res.link != "" {
					link = res.link
				} else if res.err != "" {
					s.emit("warn", "Mailbox poll error: "+res.err)
				}
				break poll
			default:
			}
			s.checkControl()
			if l := s.takeManualLink(); l != "" {
				link = l
				break
			}
			s.commands.Serve(200 * time.Millisecond)
		}
	}

	if link == "" {
		s.setStageOutput("stage1_email", map[string]any{"has_verification_link": false, "stage2_loaded": false})
		panic(blocked(
			"Missing verification link: no verification email link received from mailbox or pasted",
			"Retry stage1_basic to trigger a fresh verification email, or paste the verification link in the panel.",
		))
	}

	s.mu.Lock()
	s.verificationLink = link
	s.mu.Unlock()
	safe := SafeURL(link)
	if safe == "" {
		safe = "<verification-link>"
	}
	s.setDetail("Stage 1: Opening verification link")
	s.emit("info", fmt.Sprintf("Opening verification link (%s)", safe))
	must(page.Goto(link, 90_000))

	end := time.Now().Add(s.scaled(35))
	loaded := false
	for {
		s.checkControl()
		if dom.Count(page.Locator("input[name='password']")) > 0 {
			loaded = true
			break
		}
		if !time.Now().Before(end) {
			break
		}
		s.wait(800)
	}
	s.wait(1500)
	shot := s.captureMilestone("email_link_opened", "Opened verification link for Stage 2", "stage1_email")
	if !loaded {
		s.setStageOutput("stage1_email", map[string]any{"has_verification_link": true, "link_host": hostOf(link), "stage2_loaded": false})
		panic(blocked(
			"Stage 2 account form (input[name='password']) did not appear after opening verification link",
			"Check if the verification link expired (30-minute limit) or inspect noVNC, then provide a fresh link or Retry.",
		))
	}
	s.setStageOutput("stage1_email", map[string]any{"has_verification_link": true, "link_host": hostOf(link), "stage2_loaded": true})
	s.emitShot("success", "Verification link opened and Stage 2 account page loaded", shotID(shot))
}

// ------------------------------------------------------------------ Stage 2A

var nonEnglishRE = regexp.MustCompile(`[^A-Za-z ]`)

// fillAlternateName fills #alternateName, shown for some billing countries (e.g. China). It is
// required when shown and accepts English letters and spaces only. Falls back to "<first> <last>".
func (s *Session) fillAlternateName(page dom.Page) {
	loc := page.Locator(SelAlternateName).First()
	n, err := loc.Count()
	if err != nil || n == 0 {
		return
	}
	if v, err := loc.IsVisible(1500); err != nil || !v {
		return
	}
	cur, err := loc.InputValue(2000)
	if err != nil || strings.TrimSpace(cur) != "" {
		return
	}
	raw := strings.TrimSpace(s.prof("alternate_name"))
	if raw == "" {
		raw = s.prof("first_name") + " " + s.prof("last_name")
	}
	value := jsonval.TruncRunes(strings.Join(strings.Fields(nonEnglishRE.ReplaceAllString(raw, " ")), " "), 200)
	if value == "" {
		s.emit("warn", "Alternate Name is required but no English name is available; fill it in noVNC")
		return
	}
	s.typ(page, SelAlternateName, value, "Alternate Name", typOpts{})
}

// fillDepartmentName fills Department Name and Job Title when shown (e.g. Japan requires the
// department; a blank one keeps Continue disabled).
func (s *Session) fillDepartmentName(page dom.Page) {
	filled := false
	for _, f := range []struct{ sel, key, def, label string }{
		{SelDepartmentName, "department_name", DefaultDepartmentName, "Department Name"},
		{SelJobTitle, "job_title", DefaultJobTitle, "Job Title"},
	} {
		loc := page.Locator(f.sel).First()
		n, err := loc.Count()
		if err != nil || n == 0 {
			continue
		}
		if v, err := loc.IsVisible(1500); err != nil || !v {
			continue
		}
		cur, err := loc.InputValue(2000)
		if err != nil || strings.TrimSpace(cur) != "" {
			continue // keep what is there (an earlier attempt or the operator)
		}
		value := jsonval.TruncRunes(strings.TrimSpace(s.prof(f.key)), 120)
		if value == "" {
			value = f.def
		}
		filled = s.typ(page, f.sel, value, f.label, typOpts{}) || filled
	}
	if filled {
		// Blur the last field via a neutral heading click (like a person checking the form)
		// instead of synthetic Tab-jumping, so the site re-validates and enables Continue.
		blurred := false
		for _, sel := range []string{"h1", "h2", "h3"} {
			h := page.Locator(sel).First()
			if dom.Count(h) > 0 && dom.Visible(h) {
				if s.human.ClickLocator(page, h, clickOpts(3000)) == nil {
					blurred = true
					break
				}
			}
		}
		if !blurred {
			_ = s.human.PressKey(page, "Tab")
		}
	}
}

func regionSelected(page dom.Page, region string) bool {
	cur := page.Locator("[class*='control']:has(#react-select-3-input) [class*='singleValue']").First()
	if dom.Count(cur) == 0 {
		return false
	}
	t, err := cur.InnerText(2000)
	return err == nil && strings.TrimSpace(t) == region
}

// recheckAccountName re-runs the site's account-name availability check: typing a different name
// and then the original does; retyping the same name does not.
func (s *Session) recheckAccountName(page dom.Page, name string) {
	s.emit("info", "Continue disabled; re-running the account name availability check")
	for _, v := range []string{name + "x", name} {
		s.typ(page, "#accountNameInput", v, "Account Name", typOpts{})
		_ = try(func() {
			must(s.human.ClickLocator(page, page.Locator("input[name='matchPassword']").First(), clickOpts(5000)))
		})
		s.wait(2500)
	}
}

func isDisabled(loc dom.Locator, timeout float64) bool {
	d, err := loc.IsDisabled(timeout)
	must(err)
	return d
}

// waitForSelector polls for selector up to seconds (scaled); true when it appeared.
func (s *Session) waitForSelector(page dom.Page, selector string, seconds float64, pollMs int) bool {
	end := time.Now().Add(s.scaled(seconds))
	for {
		s.checkControl()
		if dom.Count(page.Locator(selector)) > 0 {
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
		s.wait(pollMs)
	}
}

func joinFirst(xs []string, n int, sep string) string {
	if len(xs) > n {
		xs = xs[:n]
	}
	return strings.Join(xs, sep)
}

func (s *Session) stage2Account(page dom.Page) {
	s.setDetail("Stage 2: Filling password, account name, and home region")
	s.dismissCookieBanner(page)
	pw := s.prof("password")
	if pw == "" {
		panic(blocked("Task profile is missing a Stage 2 password", "Update the task with a valid password, then retry stage2_account."))
	}
	s.fillAlternateName(page)
	s.typIfChanged(page, "input[name='password']", pw, "Password", typOpts{redact: true, delay: 80, mode: "complex"})
	s.typIfChanged(page, "input[name='matchPassword']", pw, "Confirm Password", typOpts{redact: true, delay: 80, mode: "complex"})

	acctType := strings.ToLower(strings.TrimSpace(s.prof("account_type")))
	if acctType == "" {
		acctType = "individual"
	}
	radio := "#individual-customer-radio"
	if strings.HasPrefix(acctType, "corp") {
		radio = "#corporate-customer-radio"
	}
	typeLabel := "Individual"
	if strings.Contains(radio, "corp") {
		typeLabel = "Corporate"
	}
	if err := try(func() {
		must(s.human.ClickLocator(page, page.Locator(radio).First(), clickOpts(8000)))
		s.emit("info", "Selected account type: "+typeLabel)
	}); err != nil {
		s.emit("warn", "Account type selection failed: "+jsonval.TruncRunes(err.Error(), 120))
	}

	s.fillDepartmentName(page)

	accountName := strings.TrimSpace(s.prof("account_name"))
	if accountName != "" {
		s.typIfChanged(page, "#accountNameInput", accountName, "Account Name", typOpts{})
	}

	region := strings.TrimSpace(s.prof("home_region"))
	if region == "" {
		region = "US West (San Jose)"
	}
	if regionSelected(page, region) {
		s.emit("info", "Home region already selected: "+region)
	} else {
		q := s.regionSearchQuery(region)
		if err := try(func() {
			must(s.human.ClickLocator(page, page.Locator("[class*='control']:has(#react-select-3-input)").First(), clickOpts(8000)))
			s.wait(500)
			must(s.human.TypeText(page, nil, q, human.TypeOpts{BaseDelayMs: 75}))
			s.wait(1200)
			opt := page.Locator(fmt.Sprintf("[class*='-option']:has-text('%s')", q)).First()
			if dom.Count(opt) == 0 {
				opt = page.Locator("[class*='-option']").First()
			}
			// Scroll inside the open menu only: react-select closes its menu when the page scrolls.
			s.human.ScrollIntoViewWithin(page, opt, page.Locator(selOpenMenu).First())
			must(s.human.ClickLocator(page, opt, human.ClickOpts{Timeout: 8000, NoScroll: true}))
			s.emit("info", fmt.Sprintf("Selected home region: %s (query=%s)", region, q))
		}); err != nil {
			s.emit("warn", "Home region selection failed: "+jsonval.TruncRunes(err.Error(), 140))
		}
	}

	s.tickBox(page, []string{"label:has-text('home region cannot be changed')"}, "home region acknowledgement checkbox", "")
	s.wait(2000)
	shotFilled := s.captureMilestone("account_filled", "Stage 2 account form filled", "stage2_account")

	errs := s.errs(page)
	if len(errs) > 0 {
		s.emit("warn", "Account page validation messages: "+joinFirst(errs, 3, "; "))
	}
	cont := page.Locator("button:has-text('Continue')").First()
	if isDisabled(cont, 6000) && accountName != "" {
		s.recheckAccountName(page, accountName)
	}
	if isDisabled(cont, 6000) {
		reason := joinFirst(errs, 3, "; ")
		if reason == "" {
			reason = "check account fields"
		}
		panic(blocked(
			"Account page Continue button is disabled: "+reason,
			"Check Alternate Name (English letters only), Department Name / Job Title (required for some countries), "+
				"account name availability, password rules and the region acknowledgement in noVNC, then click Resume.",
		))
	}
	s.human.Pause(220, 560)
	must(s.human.ClickLocator(page, cont, clickOpts(10_000)))
	s.emitShot("info", "Clicked Continue on account page", shotID(shotFilled))

	reached := s.waitForSelector(page, "#address1", 30, 800)
	s.wait(1500)
	s.captureMilestone("account_continued", "Proceeded to address page", "stage2_account")
	if !reached {
		after := joinFirst(s.errs(page), 3, "; ")
		if after == "" {
			after = "timed out"
		}
		panic(blocked(
			"Address form (#address1) did not appear after clicking Continue: "+after,
			"Check the account page in noVNC for server-side errors, then click Resume or Retry stage2_account.",
		))
	}
	s.setStageOutput("stage2_account", map[string]any{
		"account_type": typeLabel, "account_name": accountName, "home_region": region, "address_page_loaded": true,
	})
}

// ------------------------------------------------------------------ Stage 2B

var phoneCleanRE = regexp.MustCompile(`[^\d+]`)

func (s *Session) stage2Address(page dom.Page) {
	s.setDetail("Stage 2: Filling billing address and phone number")
	addr1 := strings.TrimSpace(s.prof("address_line1"))
	addr2 := strings.TrimSpace(s.prof("address_line2"))
	city := strings.TrimSpace(s.prof("city"))
	stateName := strings.TrimSpace(s.prof("state_province"))
	zip := strings.TrimSpace(s.prof("postal_code"))
	county := strings.TrimSpace(s.prof("county"))
	phone := phoneCleanRE.ReplaceAllString(strings.TrimSpace(s.prof("phone")), "")

	if addr1 != "" {
		s.typ(page, "#address1", addr1, "Address Line 1", typOpts{})
	}
	if addr2 != "" && dom.Count(page.Locator("#address2")) > 0 {
		s.typ(page, "#address2", addr2, "Address Line 2", typOpts{})
	}
	if city != "" {
		s.typ(page, "#city", city, "City", typOpts{})
	}
	if zip != "" {
		s.typ(page, "#postalcode", zip, "Postal Code", typOpts{})
	}
	if county != "" && dom.Count(page.Locator("#county")) > 0 {
		s.typ(page, "#county", county, "County", typOpts{})
	}
	if phone != "" {
		s.typ(page, "#phoneNumber", strings.TrimLeft(phone, "+"), "Phone Number", typOpts{redact: true, delay: 85, mode: "phone"})
	}
	if stateName != "" {
		if err := try(func() {
			sel4 := page.Locator("[class*='control']:has(#react-select-4-input)").First()
			if dom.Count(sel4) > 0 {
				must(s.human.ClickLocator(page, sel4, clickOpts(6000)))
				s.wait(500)
				must(s.human.TypeText(page, nil, stateName, human.TypeOpts{BaseDelayMs: 75}))
				s.wait(1200)
				opt := page.Locator(fmt.Sprintf("[class*='-option']:has-text('%s')", stateName)).First()
				// Scroll inside the open menu only: react-select closes its menu when the page scrolls.
				s.human.ScrollIntoViewWithin(page, opt, page.Locator(selOpenMenu).First())
				must(s.human.ClickLocator(page, opt, human.ClickOpts{Timeout: 6000, NoScroll: true}))
				s.emit("info", "Selected state/province: "+stateName)
				return
			}
			for _, alt := range []string{"#state", "#province", "input[name*='state' i]", "input[name*='province' i]"} {
				n, err := page.Locator(alt).Count()
				must(err)
				if n > 0 {
					s.typ(page, alt, stateName, "State/Province", typOpts{})
					break
				}
			}
		}); err != nil {
			s.emit("warn", "State/province selection failed: "+jsonval.TruncRunes(err.Error(), 140))
		}
	}

	s.wait(2000)
	shotFilled := s.captureMilestone("address_filled", "Stage 2 address and phone filled", "stage2_address")
	errs := s.errs(page)
	if len(errs) > 0 {
		s.emit("warn", "Address page validation messages: "+joinFirst(errs, 3, "; "))
	}
	cont := page.Locator("button:has-text('Continue')").Last()
	if isDisabled(cont, 6000) {
		reason := joinFirst(errs, 3, "; ")
		if reason == "" {
			reason = "check billing address fields"
		}
		panic(blocked("Address page Continue button is disabled: "+reason,
			"Verify billing address and phone number in noVNC, then click Resume."))
	}
	s.human.Pause(220, 560)
	must(s.human.ClickLocator(page, cont, clickOpts(10_000)))
	s.emitShot("info", "Clicked Continue on address page; waiting for payment step", shotID(shotFilled))

	reached := s.waitForSelector(page, "button:has-text('Add payment verification method')", 30, 800)
	s.wait(1500)
	s.captureMilestone("address_continued", "Proceeded to payment step", "stage2_address")
	if !reached {
		after := joinFirst(s.errs(page), 3, "; ")
		if after == "" {
			after = "timed out"
		}
		panic(blocked("Payment button did not appear after address Continue: "+after,
			"Check address validation in noVNC, then click Resume or Retry stage2_address."))
	}
	s.setStageOutput("stage2_address", map[string]any{
		"city": city, "state_province": stateName, "postal_code": zip, "payment_step_loaded": true,
	})
}

// ------------------------------------------------------------------ Stage 3A

func isCaptchaURL(u string) bool {
	l := strings.ToLower(u)
	return strings.Contains(l, "hcaptcha") || strings.Contains(l, "recaptcha")
}

// searchTargets returns the page plus attached non-captcha frames (the main frame is the page).
func searchTargets(page dom.Page) []dom.Target {
	targets := []dom.Target{page}
	main := page.MainFrame()
	for _, fr := range page.Frames() {
		if dom.Target(fr) == dom.Target(page) || (main != nil && fr == main) || !captcha.IsFrameAttached(fr) {
			continue
		}
		if isCaptchaURL(fr.URL()) {
			continue
		}
		targets = append(targets, fr)
	}
	return targets
}

// findInAnyFrame searches page and attached non-captcha frames for the first match.
func (s *Session) findInAnyFrame(page dom.Page, selectors []string, visibleOnly bool) (dom.Target, dom.Locator, string) {
	for _, target := range searchTargets(page) {
		for _, sel := range selectors {
			loc := target.Locator(sel).First()
			n, err := loc.Count()
			if err != nil || n <= 0 {
				continue
			}
			if !visibleOnly {
				return target, loc, sel
			}
			if v, err := loc.IsVisible(0); err == nil && v {
				return target, loc, sel
			}
		}
	}
	return nil, nil, ""
}

// detectSiteErrorBanner finds rate-limit / session error banners on the page or modal frames.
func (s *Session) detectSiteErrorBanner(page dom.Page) string {
	for _, target := range searchTargets(page) {
		body := target.Locator("body").First()
		n, err := body.Count()
		if err != nil || n <= 0 {
			continue
		}
		txt, err := body.InnerText(1000)
		if err != nil {
			continue
		}
		txt = jsonval.TruncRunes(txt, 3000)
		low := strings.ToLower(txt)
		for _, pat := range SiteErrorPatterns {
			if strings.Contains(low, pat) {
				for _, line := range strings.Split(txt, "\n") {
					c := strings.TrimSpace(line)
					if c != "" && strings.Contains(strings.ToLower(c), pat) {
						return jsonval.TruncRunes(c, 220)
					}
				}
				return pat
			}
		}
	}
	return ""
}

// validateStagePrerequisites checks the previous stage's outputs before running stageID.
func (s *Session) validateStagePrerequisites(page dom.Page, stageID string) {
	switch stageID {
	case "stage1_basic", "stage1_email":
		return
	case "stage2_account":
		if dom.Count(page.Locator("input[name='password']")) > 0 {
			return
		}
		s.mu.Lock()
		link := s.verificationLink
		s.mu.Unlock()
		if link != "" {
			safe := SafeURL(link)
			if safe == "" {
				safe = "<verification-link>"
			}
			s.emit("info", fmt.Sprintf("Using verification link output from stage1_email (%s)", safe))
			must(page.Goto(link, 90_000))
			end := time.Now().Add(s.scaled(25))
			for time.Now().Before(end) {
				s.checkControl()
				if dom.Count(page.Locator("input[name='password']")) > 0 {
					return
				}
				s.wait(600)
			}
		}
		panic(blocked(
			"Missing required output from stage1_email: no verification link available and Stage 2 account page is not open",
			"Run stage1_email to fetch the verification email link, or paste the verification link in the panel first.",
		))
	case "stage2_address":
		if dom.Count(page.Locator("#address1")) > 0 {
			return
		}
		if v, _ := s.getStageOutput("stage2_account")["address_page_loaded"].(bool); !v {
			panic(blocked("Missing required output from stage2_account: address form (#address1) is not open",
				"Complete stage2_account first so the billing address form is loaded."))
		}
	case "stage3_payment":
		if v, _ := s.getStageOutput("stage2_address")["payment_step_loaded"].(bool); v {
			return
		}
		if pf, _ := s.inspectPaymentFrames(page); pf != nil {
			return
		}
		if _, cc, _ := s.findInAnyFrame(page, CreditCardButtonSelectors, true); cc != nil {
			return
		}
		if _, ctrl, _ := s.findInAnyFrame(page, []string{
			"button:has-text('Add payment verification method')", "#ps-success-close-button", "#startMyTrialBtn",
		}, true); ctrl != nil {
			return
		}
		panic(blocked("Missing required output from stage2_address: payment verification step is not open",
			"Complete stage2_address first so the payment verification button is visible."))
	case "stage3_submit":
		if v, _ := s.getStageOutput("stage3_payment")["payment_verified"].(bool); v {
			return
		}
		btn := page.Locator("#startMyTrialBtn").First()
		if dom.Count(btn) > 0 && dom.Visible(btn) {
			return
		}
		panic(blocked(
			"Missing required output from stage3_payment: payment has not been verified and #startMyTrialBtn is not visible",
			"Complete stage3_payment first (or verify payment manually in noVNC) before final submission.",
		))
	}
}

// frameMentions is true when target's visible text contains any marker.
func frameMentions(target dom.Target, markers []string) bool {
	if target == nil {
		return false
	}
	body := target.Locator("body").First()
	n, err := body.Count()
	if err != nil {
		return false
	}
	text := ""
	if n > 0 {
		t, err := body.InnerText(1500)
		if err != nil {
			return false
		}
		text = strings.ToLower(t)
	}
	for _, m := range markers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// PaymentHint returns the attempt-limit hint for that reason, else def.
func PaymentHint(reason, def string) string {
	if reason == PaymentAttemptLimitReason {
		return PaymentAttemptLimitHint
	}
	return def
}

// paymentDialogOpen is true once the Pay dialog's payment-service iframe is attached.
func (s *Session) paymentDialogOpen(page dom.Page) bool {
	host := config.SitePaymentHost()
	for _, fr := range page.Frames() {
		u := strings.ToLower(fr.URL())
		if strings.Contains(u, "paymentservice") || strings.Contains(u, host) {
			return true
		}
	}
	return false
}

// inspectPaymentFrames returns (paymentFrame, errorReason).
func (s *Session) inspectPaymentFrames(page dom.Page) (dom.Target, string) {
	if errTarget, errClose, _ := s.findInAnyFrame(page, []string{"#ps-error-close-button"}, true); errClose != nil {
		if frameMentions(errTarget, PaymentAttemptLimitMarkers) {
			return nil, PaymentAttemptLimitReason
		}
		return nil, "Payment card declined or rejected by CyberSource"
	}
	main := page.MainFrame()
	for _, fr := range page.Frames() {
		if main != nil && fr == main {
			continue
		}
		u := strings.ToLower(fr.URL())
		if strings.HasPrefix(u, "chrome-error://") || strings.HasPrefix(u, "about:neterror") {
			return nil, "Payment iframe failed to load (proxy cannot reach payment host)"
		}
		if isCaptchaURL(u) {
			continue
		}
		n1, err1 := fr.Locator("#card_number").Count()
		if err1 != nil {
			continue
		}
		if n1 > 0 {
			return fr, ""
		}
		n2, err2 := fr.Locator("#bill_to_forename").Count()
		if err2 != nil {
			continue
		}
		if n2 > 0 {
			return fr, ""
		}
		// A non-main payment frame that rendered a browser / proxy network error document.
		body := fr.Locator("body").First()
		if dom.Count(body) > 0 {
			txt, err := body.InnerText(1000)
			if err != nil {
				continue
			}
			low := strings.ToLower(txt)
			for _, m := range PaymentNetErrorMarkers {
				if strings.Contains(low, m) {
					return nil, "Payment iframe failed to load (proxy cannot reach payment host)"
				}
			}
		}
	}
	return nil, ""
}

// waitForPaymentFormReady waits until the CyberSource iframe renders card brand and number inputs
// (it briefly shows a blank / redirecting document first).
func (s *Session) waitForPaymentFormReady(page dom.Page, pframe dom.Target, brand CardBrand) dom.Target {
	labelSel := fmt.Sprintf("label[for='card_type_%s']", brand.Code)
	deadline := time.Now().Add(s.scaled(20))
	active := pframe
	for {
		s.checkControl()
		fresh, ferr := s.inspectPaymentFrames(page)
		if ferr != "" {
			panic(blocked(ferr, PaymentHint(ferr, "Switch the task proxy if the payment host is unreachable, then click Retry on stage3_payment.")))
		}
		if fresh != nil {
			active = fresh
		}
		ready := false
		_ = try(func() {
			num := active.Locator("#card_number").First()
			lbl := active.Locator(labelSel).First()
			rad := active.Locator(brand.Selector).First()
			visible := func(l dom.Locator) bool {
				if dom.Count(l) == 0 {
					return false
				}
				v, err := l.IsVisible(500)
				return err == nil && v
			}
			ready = visible(num) && (visible(lbl) || visible(rad))
		})
		if ready {
			return active
		}
		if !time.Now().Before(deadline) {
			return active
		}
		s.wait(400)
	}
}

// selectCardBrand clicks the brand's visible label (the radio input is hidden) and verifies it.
func (s *Session) selectCardBrand(pframe dom.Target, brand CardBrand) {
	labelSel := fmt.Sprintf("label[for='card_type_%s']", brand.Code)
	radioSel := brand.Selector
	deadline := time.Now().Add(s.scaled(12))
	for {
		s.checkControl()
		if dom.Count(pframe.Locator(labelSel).First()) > 0 || dom.Count(pframe.Locator(radioSel).First()) > 0 {
			break
		}
		if !time.Now().Before(deadline) {
			panic(blocked(
				fmt.Sprintf("Card brand selector (%s / %s) did not appear in CyberSource payment frame", labelSel, radioSel),
				"Inspect the payment modal in noVNC and retry stage3_payment.",
			))
		}
		s.wait(300)
	}
	radio := pframe.Locator(radioSel).First()
	isChecked := func() bool {
		v, err := radio.IsChecked(1500)
		if err != nil {
			return true
		}
		return v
	}
	done := false
	if err := try(func() {
		lbl := pframe.Locator(labelSel).First()
		if dom.Count(lbl) == 0 {
			return
		}
		must(s.human.ClickLocator(s.pageOr(pframe), lbl, clickOpts(8000)))
		s.wait(250)
		selected := true
		if dom.Count(radio) > 0 {
			selected = isChecked()
		}
		if selected {
			s.emit("info", fmt.Sprintf("Selected card brand: %s via %s", brand.Label, labelSel))
			done = true
			return
		}
		s.emit("warn", fmt.Sprintf("Clicked %s but %s stayed unchecked; trying radio fallback", labelSel, radioSel))
	}); err != nil {
		s.emit("warn", fmt.Sprintf("Card brand label click (%s) failed: %s", labelSel, jsonval.TruncRunes(err.Error(), 120)))
	}
	if done {
		return
	}
	if err := try(func() {
		if dom.Count(radio) == 0 {
			return
		}
		s.human.ScrollIntoView(s.pageOr(pframe), radio)
		must(radio.Check(true, 8000))
		s.wait(250)
		if isChecked() {
			s.emit("info", fmt.Sprintf("Selected card brand: %s via fallback radio %s", brand.Label, radioSel))
			done = true
		}
	}); err != nil {
		s.emit("warn", fmt.Sprintf("Card brand fallback check (%s) failed: %s", radioSel, jsonval.TruncRunes(err.Error(), 120)))
	}
	if done {
		return
	}
	panic(blocked(
		fmt.Sprintf("Unable to select card brand %s (%s) in CyberSource payment frame", brand.Label, radioSel),
		"Select the card brand manually in noVNC or retry stage3_payment.",
	))
}

func cardStr(card map[string]any, k string) string {
	v, ok := card[k]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func pyNone(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

func lastN(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}

var fatalNetCategories = []string{"payment_risk", "payment_decline", "payment_3ds", "payment_invalid", "risk_block", "signup_reject", "attempt_limit"}

func (s *Session) stage3Payment(page dom.Page) {
	s.setDetail("Stage 3: Completing payment verification (CyberSource)")
	autoPay := s.optBool("auto_submit_payment", true) && s.card != nil
	if !autoPay {
		// The operator may already have verified payment manually.
		handled := false
		_ = try(func() {
			closeBtn := page.Locator("#ps-success-close-button").First()
			if dom.Count(closeBtn) > 0 && dom.Visible(closeBtn) {
				must(s.human.ClickLocator(page, closeBtn, clickOpts(10_000)))
				s.captureMilestone("payment_verified", "Payment verified manually", "stage3_payment")
				handled = true
				return
			}
			trial := page.Locator("#startMyTrialBtn").First()
			if dom.Count(trial) > 0 && dom.Visible(trial) {
				s.emit("info", "Final submit button visible; assuming payment already completed")
				handled = true
			}
		})
		if handled {
			return
		}
		panic(blocked("Automatic payment entry is disabled or no card is assigned",
			"Complete payment verification manually in noVNC, then click Resume or Skip."))
	}

	card := s.card
	// An empty value would type nothing, pass the typed-value check and submit an empty form
	// (Python raised KeyError here). Stop before touching the payment dialog.
	var missing []string
	for _, k := range []string{"number", "cvv", "exp_month", "exp_year"} {
		if strings.TrimSpace(cardStr(card, k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		panic(blocked("Assigned card is missing required fields: "+strings.Join(missing, ", "),
			"Edit the card in the vault (number, security code and expiry are required), then retry stage3_payment."))
	}
	brandKey := strings.ToLower(cardStr(card, "brand"))
	if brandKey == "" {
		brandKey = "visa"
	}
	brand, ok := cardBrand(brandKey)
	if !ok {
		brand, _ = cardBrand("visa")
	}
	last4 := lastN(cardStr(card, "number"), 4)
	s.emit("info", fmt.Sprintf("Preparing payment card: %s ending in %s (%s/%s)", brand.Label, last4,
		pyNone(cardStr(card, "exp_month")), pyNone(cardStr(card, "exp_year"))))

	// Open the payment dialog and credit-card form unless already open (clean retry).
	pframe, ferr := s.inspectPaymentFrames(page)
	if ferr != "" {
		panic(blocked(ferr, PaymentHint(ferr, "Switch the task proxy or inspect the payment modal in noVNC, then retry stage3_payment.")))
	}
	if pframe == nil {
		ccTarget, ccBtn, ccSel := s.findInAnyFrame(page, CreditCardButtonSelectors, true)
		if ccBtn == nil {
			add := page.Locator("button:has-text('Add payment verification method')").First()
			if dom.Count(add) > 0 {
				s.human.ScrollIntoView(page, add)
				if isDisabled(add, 4000) {
					if siteErr := s.detectSiteErrorBanner(page); siteErr != "" {
						panic(blocked("Site returned error before opening payment modal: "+siteErr,
							"Switch proxy IP or wait before retrying stage3_payment."))
					}
				}
				must(s.human.ClickLocator(page, add, clickOpts(15_000)))
				s.emit("info", "Clicked 'Add payment verification method'")
				s.wait(1500)
			}
			// Poll page + modal frames for the Credit Card button, a direct card form, a crashed
			// iframe (proxy block) or a site error banner (forbidden / rate limit).
			started := time.Now()
			modalDeadline := started.Add(s.scaled(PaymentModalWaitSeconds))
			nextProgress := started.Add(s.scaled(PaymentModalProgressSeconds))
			reopened := false
			for {
				s.checkControl()
				pframe, ferr = s.inspectPaymentFrames(page)
				if ferr != "" {
					panic(blocked(ferr, PaymentHint(ferr,
						"Payment modal iframe could not load via this proxy. Switch the task proxy and retry stage3_payment.")))
				}
				now := time.Now()
				dialogOpen := s.paymentDialogOpen(page)
				if !dialogOpen && !reopened && now.Sub(started) >= s.scaled(PaymentModalReopenSeconds) {
					reopened = true
					_ = try(func() {
						again := page.Locator("button:has-text('Add payment verification method')").First()
						if dom.Count(again) > 0 && dom.Visible(again) {
							if dis, err := again.IsDisabled(2000); err == nil && !dis {
								must(s.human.ClickLocator(page, again, clickOpts(10_000)))
								s.emit("warn", "Payment dialog did not open; clicked 'Add payment verification method' again")
							}
						}
					})
				}
				if !now.Before(nextProgress) {
					nextProgress = now.Add(s.scaled(PaymentModalProgressSeconds))
					st := "not open yet"
					if dialogOpen {
						st = "still loading"
					}
					s.emit("info", fmt.Sprintf("Waiting for the payment dialog (%s, %ds)", st, int(now.Sub(started).Seconds())))
				}
				if pframe != nil {
					break
				}
				ccTarget, ccBtn, ccSel = s.findInAnyFrame(page, CreditCardButtonSelectors, true)
				if ccBtn != nil {
					break
				}
				if siteErr := s.detectSiteErrorBanner(page); siteErr != "" {
					panic(blocked("Site error on payment step: "+siteErr,
						"The site rejected or rate-limited this request. Switch proxy IP or retry after reloading."))
				}
				if !time.Now().Before(modalDeadline) {
					panic(blocked(
						fmt.Sprintf("Payment method selector (#ps-cc-button / Credit Card) did not appear in any frame within %.0fs", PaymentModalWaitSeconds),
						"The payment dialog is loading slowly through this exit. Wait for it in noVNC and click Retry, or switch the task proxy.",
					))
				}
				s.wait(500)
			}
		}
		if pframe == nil && ccBtn != nil {
			where := "top page"
			if ccTarget != dom.Target(page) {
				where = fmt.Sprintf("iframe (%s)", SafeURL(ccTarget.URL()))
			}
			s.human.Pause(200, 520)
			must(s.human.ClickLocator(page, ccBtn, clickOpts(15_000)))
			s.emit("info", fmt.Sprintf("Clicked Credit Card (%s) in %s; waiting for CyberSource iframe", ccSel, where))
			end := time.Now().Add(s.scaled(45))
			for {
				s.checkControl()
				pframe, ferr = s.inspectPaymentFrames(page)
				if ferr != "" {
					panic(blocked(ferr, PaymentHint(ferr, "Switch the task proxy if the payment host is unreachable, then click Retry on stage3_payment.")))
				}
				if pframe != nil {
					break
				}
				if siteErr := s.detectSiteErrorBanner(page); siteErr != "" {
					panic(blocked("Site error loading CyberSource payment form: "+siteErr,
						"Switch proxy IP or wait before retrying stage3_payment."))
				}
				if !time.Now().Before(end) {
					panic(blocked("Payment iframe failed to load (proxy cannot reach payment host)",
						"Verify proxy connectivity to the payment host, switch proxy if needed, and retry stage3_payment."))
				}
				s.wait(800)
			}
		}
	}

	pframe = s.waitForPaymentFormReady(page, pframe, brand)
	s.wait(500)
	shotOpen := s.captureMilestone("payment_frame_opened", "CyberSource payment iframe loaded", "stage3_payment")
	s.emitShot("info", "CyberSource payment frame loaded", shotID(shotOpen))
	// Give ThreatMetrix / CyberSource device profiling time to settle before card keystrokes begin.
	s.human.Pause(1400, 2400)

	first := strings.TrimSpace(cardStr(card, "cardholder_first"))
	if first == "" {
		first = strings.TrimSpace(s.prof("first_name"))
	}
	last := strings.TrimSpace(cardStr(card, "cardholder_last"))
	if last == "" {
		last = strings.TrimSpace(s.prof("last_name"))
	}
	if first != "" && countOrPanic(pframe.Locator("#bill_to_forename")) > 0 {
		existing, err := pframe.Locator("#bill_to_forename").First().InputValue(2000)
		if err == nil && strings.EqualFold(strings.TrimSpace(existing), first) {
			s.emit("info", "Cardholder First Name already prefilled and matches; leaving untouched")
		} else {
			s.typ(pframe, "#bill_to_forename", first, "Cardholder First Name", typOpts{redact: true})
		}
	}
	if last != "" && countOrPanic(pframe.Locator("#bill_to_surname")) > 0 {
		existing, err := pframe.Locator("#bill_to_surname").First().InputValue(2000)
		if err == nil && strings.EqualFold(strings.TrimSpace(existing), last) {
			s.emit("info", "Cardholder Last Name already prefilled and matches; leaving untouched")
		} else {
			s.typ(pframe, "#bill_to_surname", last, "Cardholder Last Name", typOpts{redact: true})
		}
	}
	s.selectCardBrand(pframe, brand)
	s.wait(400)

	s.typ(pframe, "#card_number", cardStr(card, "number"), "Card Number", typOpts{redact: true, delay: 95, mode: "card"})
	if err := try(func() {
		// Bring the cursor to each select before choosing, as a person reaching for it would
		// (the native dropdown itself is not part of the page, so the choice is made directly).
		for _, sel := range []struct{ id, key string }{{"#card_expiry_month", "exp_month"}, {"#card_expiry_year", "exp_year"}} {
			loc := pframe.Locator(sel.id).First()
			s.human.Hover(s.pageOr(pframe), loc)
			s.human.Pause(220, 480)
			must(loc.SelectOption(cardStr(card, sel.key), 8000))
			s.human.Pause(180, 360)
		}
		s.emit("info", "Selected card expiry [redacted]")
	}); err != nil {
		s.emit("warn", "Failed to select card expiry: "+jsonval.TruncRunes(err.Error(), 120))
	}
	s.typ(pframe, "#card_cvn", cardStr(card, "cvv"), "Security Code (CVV)", typOpts{redact: true, delay: 105, mode: "card"})
	// Natural brief review pause before submitting card details.
	s.human.Pause(1200, 2200)

	// Submit the CyberSource form (commit #1).
	commit := pframe.Locator("input[type='submit'][name='commit']").First()
	s.mu.Lock()
	preSubmitErrs := len(s.state.networkErrors)
	s.mu.Unlock()
	must(s.human.ClickLocator(page, commit, human.ClickOpts{Timeout: 15_000, NoWaitAfter: true}))
	shotSub := s.captureMilestone("payment_submitted", "Submitted CyberSource payment form", "stage3_payment")
	s.emitShot("info", "Submitted CyberSource payment form (commit #1)", shotID(shotSub))
	s.wait(4500)

	// Optional confirmation step (commit #2).
	pframe2, ferr2 := s.inspectPaymentFrames(page)
	if ferr2 != "" {
		panic(blocked(ferr2, "Inspect the payment error in noVNC, switch card or proxy if needed, and retry stage3_payment."))
	}
	_, alreadyOK, _ := s.findInAnyFrame(page, []string{"#ps-success-close-button"}, true)
	if pframe2 != nil && alreadyOK == nil {
		_ = try(func() {
			c2 := pframe2.Locator("input[type='submit'][name='commit']").First()
			if dom.Count(c2) > 0 && dom.Visible(c2) {
				s.human.Pause(240, 620)
				must(s.human.ClickLocator(page, c2, human.ClickOpts{Timeout: 15_000, NoWaitAfter: true}))
				s.emit("info", "Clicked CyberSource confirmation button (commit #2)")
				s.wait(4500)
			}
		})
	}

	// Wait strictly for #ps-success-close-button across page and modal frames.
	end := time.Now().Add(s.scaled(50))
	var closeBtn dom.Locator
	for {
		s.checkControl()
		if _, ok, _ := s.findInAnyFrame(page, []string{"#ps-success-close-button"}, true); ok != nil {
			closeBtn = ok
			break
		}
		if errTarget, errLoc, _ := s.findInAnyFrame(page, []string{"#ps-error-close-button"}, true); errLoc != nil {
			if frameMentions(errTarget, PaymentAttemptLimitMarkers) {
				panic(blocked(PaymentAttemptLimitReason, PaymentAttemptLimitHint))
			}
			panic(blocked("Payment card declined or rejected by CyberSource",
				"Inspect the decline modal in noVNC, try a different card, and retry stage3_payment."))
		}
		s.mu.Lock()
		var newErrs []map[string]any
		if preSubmitErrs < len(s.state.networkErrors) {
			newErrs = copyMaps(s.state.networkErrors[preSubmitErrs:], 0)
		}
		s.mu.Unlock()
		var fatal map[string]any
		for i := len(newErrs) - 1; i >= 0; i-- {
			if inList(fmt.Sprint(newErrs[i]["category"]), fatalNetCategories) {
				fatal = newErrs[i]
				break
			}
		}
		if fatal != nil {
			// Let the modal settle 2.5 s; success may still appear.
			s.wait(2500)
			if _, okAfter, _ := s.findInAnyFrame(page, []string{"#ps-success-close-button"}, true); okAfter != nil {
				closeBtn = okAfter
				break
			}
			hint := fmt.Sprint(fatal["hint"])
			if fatal["hint"] == nil || hint == "" {
				hint = "Try another card (e.g. Visa) or proxy, then retry stage3_payment."
			}
			panic(blocked(fmt.Sprintf("Payment rejected (%v): %v — %v", fatal["code"], fatal["title"], fatal["message"]), hint))
		}
		pf, pfErr := s.inspectPaymentFrames(page)
		if pfErr != "" {
			panic(blocked(pfErr, PaymentHint(pfErr, "Inspect the payment dialog in noVNC, switch proxy or card if needed, and retry stage3_payment.")))
		}
		if pf != nil {
			if ferrs := s.errs(pf); len(ferrs) > 0 {
				joined := joinFirst(ferrs, 3, "; ")
				low := strings.ToLower(joined)
				for _, w := range PaymentDeclineMarkers {
					if strings.Contains(low, w) {
						panic(blocked("Payment card declined or rejected by CyberSource: "+joined,
							"Review card details or try another card, then retry stage3_payment."))
					}
				}
			}
		}
		if !time.Now().Before(end) {
			break
		}
		s.wait(1200)
	}
	if closeBtn == nil {
		panic(blocked("Timed out waiting for CyberSource success dialog (#ps-success-close-button)",
			"Check the payment dialog in noVNC to see if 3DS or manual action is required, then Resume or Retry."))
	}
	s.human.Pause(240, 560)
	must(s.human.ClickLocator(page, closeBtn, clickOpts(15_000)))
	s.wait(3000)
	shotOK := s.captureMilestone("payment_verified", "Payment verified and success modal closed", "stage3_payment")
	s.setStageOutput("stage3_payment", map[string]any{"card_brand": brand.Label, "card_last4": last4, "payment_verified": true})
	s.emitShot("success", "Payment verification succeeded (#ps-success-close-button clicked)", shotID(shotOK))
}

func countOrPanic(loc dom.Locator) int {
	n, err := loc.Count()
	must(err)
	return n
}

// ------------------------------------------------------------------ Stage 3B

var (
	oopsRE   = regexp.MustCompile(`(?i)(Oops, we're sorry[\s\S]{0,520}?)(?:Contact Oracle|Try Again|Oracle uses third-party|$)`)
	unableRE = regexp.MustCompile(`(?i)(We're unable to complete[\s\S]{0,480}?|Transaction declined[^\n]*|Error processing transaction[^\n]*)`)
)

func (s *Session) stage3Submit(page dom.Page) {
	s.setDetail("Stage 3: Ticking agreement and submitting final form")
	btn := page.Locator("#startMyTrialBtn").First()
	must(btn.WaitForVisible(20_000))
	if isDisabled(btn, 5000) {
		s.tickBox(page, []string{
			fmt.Sprintf("label:has-text('%s')", config.SiteAgreementLabel()),
			"label:has-text('agree to the terms')",
			"label:has-text('Start my free trial')",
		}, "service agreement checkbox", "")
		s.wait(1200)
	}
	if !s.optBool("auto_start_trial", true) {
		shot := s.captureMilestone("ready_for_submit", "Ready before final submit (auto-submit disabled)", "stage3_submit")
		s.emitShot("info", "Auto-submit disabled; stopping before #startMyTrialBtn", shotID(shot))
		panic(blocked("Ready for final submit (auto_start_trial is disabled)",
			"Click Start my free trial manually in noVNC, or click Skip to finish."))
	}
	if isDisabled(btn, 5000) {
		panic(blocked("#startMyTrialBtn remains disabled after ticking the agreement checkbox",
			"Confirm payment succeeded and the agreement is checked in noVNC, then click Resume."))
	}
	s.human.Pause(260, 680)
	must(s.human.ClickLocator(page, btn, human.ClickOpts{Timeout: 15_000, NoWaitAfter: true}))
	s.emit("info", "Clicked #startMyTrialBtn; waiting for final site response")

	readBody := func() (string, string) {
		u := strings.ToLower(SafeURL(page.URL()))
		t, err := page.Locator("body").First().InnerText(3000)
		if err != nil {
			return "", ""
		}
		return u, jsonval.TruncRunes(t, 5000)
	}
	end := time.Now().Add(s.scaled(45))
	outcomeText, outcomeStatus, rejection := "", "", ""
	for {
		s.checkControl()
		u, body := readBody()
		bl := strings.ToLower(body)
		if strings.Contains(u, config.SiteDoneHost()) || strings.Contains(bl, "setting up your account") ||
			strings.Contains(bl, "your account is being created") || strings.Contains(bl, config.SiteWelcomeMarker()) {
			outcomeStatus = "completed"
			outcomeText = "Submitted successfully; account provisioning started."
			break
		}
		if strings.Contains(bl, "oops, we're sorry") || strings.Contains(bl, "unable to complete your sign up") ||
			strings.Contains(bl, "transaction declined") || strings.Contains(bl, "error processing transaction") {
			outcomeStatus = "failed"
			// Let the full error paragraph (e.g. an a/b/c list) finish rendering.
			s.wait(2500)
			if t, err := page.Locator("body").First().InnerText(3000); err == nil {
				body = jsonval.TruncRunes(t, 5000)
				bl = strings.ToLower(body)
			}
			m := oopsRE.FindStringSubmatch(body)
			if m == nil {
				m = unableRE.FindStringSubmatch(body)
			}
			if m != nil {
				var lines []string
				for _, ln := range strings.Split(m[1], "\n") {
					if t := strings.TrimSpace(ln); t != "" {
						lines = append(lines, t)
					}
				}
				outcomeText = jsonval.TruncRunes(strings.Join(lines, " | "), 520)
			} else {
				outcomeText = "Site rejected the final submission"
			}
			switch {
			case strings.Contains(bl, "common errors that prevent sign up") ||
				(strings.Contains(bl, "a)") && strings.Contains(bl, "b)") && strings.Contains(bl, "c)")):
				rejection = "abc_rejection"
			case strings.Contains(bl, "transaction declined") || strings.Contains(bl, "error processing transaction"):
				rejection = "transaction_declined"
			default:
				rejection = "site_rejection"
			}
			break
		}
		if !time.Now().Before(end) {
			break
		}
		s.wait(2000)
	}

	switch outcomeStatus {
	case "completed":
		// Let the provisioning screen render before the final milestone screenshot.
		s.wait(2500)
		shot := s.captureMilestone("submit_succeeded", "Final submission succeeded", "stage3_submit")
		s.setStageOutput("stage3_submit", map[string]any{"submitted": true, "outcome": "accepted", "summary": outcomeText})
		// The status turns "completed" in keepAliveLoop, after this stage is recorded as done.
		s.set(func(st *browserState) {
			st.detail = outcomeText
			st.resultSummary = outcomeText
		})
		s.emitShot("success", outcomeText, shotID(shot))
	case "failed":
		latest := s.latestNetworkError("stage3_submit")
		if latest == nil && rejection == "abc_rejection" {
			ep := SafeURL(page.URL())
			if ep == "" {
				ep = "https://signup.oraclecloud.com/"
			}
			latest = map[string]any{
				"code": "ABC", "http_status": 200, "title": "OCI ABC · 账号注册/交易风控拒审", "category": "signup_reject",
				"endpoint": ep, "message": jsonval.TruncRunes(outcomeText, 220),
				"hint":  "经典 OCI ABC 拒审错误（a/b/c 提示），建议切换银行卡或更换干净代理 IP 后重试。",
				"stage": "stage3_submit", "at": jsonval.NowISO(),
			}
			s.recordNetworkError(latest, "stage3_submit")
		}
		shot := s.captureMilestone("submit_failed",
			fmt.Sprintf("Final submission rejected (%s): %s", rejection, jsonval.TruncRunes(outcomeText, 100)), "stage3_submit")
		out := map[string]any{"submitted": true, "outcome": "rejected", "rejection_type": rejection, "summary": outcomeText}
		if latest != nil {
			out["latest_error_code"] = latest["code"]
			out["network_error"] = latest
		}
		s.setStageOutput("stage3_submit", out)
		reason := outcomeText
		if latest != nil {
			if code := fmt.Sprint(latest["code"]); latest["code"] != nil && code != "" && !strings.Contains(reason, "["+code+"]") {
				reason = "[" + code + "] " + reason
			}
		}
		hint := "Inspect the rejection message in noVNC or retry with a different card/proxy."
		if latest != nil {
			if h, _ := latest["hint"].(string); h != "" {
				hint = h
			}
		}
		blk := map[string]any{
			"stage": "stage3_submit", "reason": reason, "hint": hint,
			"screenshot_id": shotID(shot), "screenshot_url": shotURL(shot), "occurred_at": jsonval.NowISO(),
		}
		if latest != nil {
			blk["error_code"] = latest["code"]
			blk["network_error"] = latest
		}
		s.markStageBlocked("stage3_submit", 0, blk, true, reason, "failed")
		s.set(func(st *browserState) { st.resultSummary = reason })
		s.emitShot("error", "Final submission failed: "+reason, shotID(shot))
	default:
		s.set(func(st *browserState) { st.resultSummary = "Submitted; outcome unconfirmed" })
		panic(blocked("Clicked #startMyTrialBtn but did not detect a definitive success or error message",
			"Inspect the screenshot or live browser view (noVNC) to verify the final result."))
	}
}
