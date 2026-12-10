package browser

import (
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

func isAlnumRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r)
}

// run is the session goroutine body (_run).
func (s *Session) run() {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if _, ok := r.(sessionStopped); ok {
			s.mu.Lock()
			idle := s.idleReleased
			s.mu.Unlock()
			if idle {
				minutes := max(1, int(s.operatorIdle.Seconds())/60)
				s.set(func(st *browserState) {
					st.status = "stopped"
					st.detail = fmt.Sprintf("Released after %d min without operator activity", minutes)
				})
				s.emit("warn", fmt.Sprintf("Browser and display released after %d min without operator activity", minutes))
			} else {
				s.set(func(st *browserState) { st.status = "stopped"; st.detail = "Session stopped by operator" })
				s.emit("info", "Browser session stopped cleanly")
			}
			return
		}
		err := panicErr(r)
		if s.stopEv.IsSet() {
			// Expected: stop() tore the display down under a stuck browser call.
			s.set(func(st *browserState) {
				st.status = "stopped"
				st.detail = "Session stopped by operator (browser force-closed)"
			})
			s.emit("warn", "Browser force-closed during stop: "+jsonval.TruncRunes(err.Error(), 160))
			return
		}
		browserLog.Error("Browser session crashed", "err", err)
		msg := jsonval.TruncRunes(err.Error(), 300)
		if msg == "" {
			msg = fmt.Sprintf("%T", r)
		}
		s.set(func(st *browserState) {
			st.status = "error"
			st.err = msg
			st.detail = "Browser launch/session error: " + jsonval.TruncRunes(msg, 140)
		})
		s.emit("error", "Browser session terminated with error: "+jsonval.TruncRunes(msg, 240))
	}()
	s.drive()
}

func (s *Session) stageHandler(stageID string) func(dom.Page) {
	switch stageID {
	case "stage1_basic":
		return s.stage1Basic
	case "stage1_email":
		return s.stage1Email
	case "stage2_account":
		return s.stage2Account
	case "stage2_address":
		return s.stage2Address
	case "stage3_payment":
		return s.stage3Payment
	case "stage3_submit":
		return s.stage3Submit
	}
	panic(fmt.Errorf("unknown stage %s", stageID))
}

// isStageManuallyCompleted is a best-effort check that the operator finished the stage in noVNC.
func (s *Session) isStageManuallyCompleted(page dom.Page, stageID string) (done bool) {
	if page == nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			if isControl(r) {
				panic(r)
			}
			done = false
		}
	}()
	switch stageID {
	case "stage1_basic":
		// The operator solved hCaptcha and clicked Verify in the live view.
		if v, _ := s.getStageOutput("stage1_basic")["verify_email_clicked"].(bool); v {
			return true
		}
		if tokenLength(page) <= 20 {
			return false
		}
		dis, err := page.Locator(SelVerifyButton).First().IsDisabled(1500)
		return err == nil && dis
	case "stage1_email":
		return dom.Count(page.Locator("input[name='password']")) > 0
	case "stage2_account":
		return dom.Count(page.Locator("#address1")) > 0
	case "stage2_address":
		return dom.Count(page.Locator("button:has-text('Add payment verification method')")) > 0
	case "stage3_payment":
		btn := page.Locator("#startMyTrialBtn").First()
		return dom.Count(btn) > 0 && dom.Visible(btn)
	}
	return false
}

// consumePreStageAction handles queued pause / skip / retry before Stages[idx]; -1 = none.
func (s *Session) consumePreStageAction(idx int) int {
	stageID := Stages[idx]
	s.mu.Lock()
	if s.explicitlySkipped[stageID] {
		delete(s.explicitlySkipped, stageID)
		s.mu.Unlock()
		return idx + 1
	}
	p := s.pending
	if p != nil {
		s.pending = nil
		s.controlEv.Clear()
	}
	s.mu.Unlock()
	if p == nil {
		return -1
	}
	switch p.kind {
	case "retry":
		return slices.Index(Stages, p.stage)
	case "skip":
		s.markStageSkipped(p.stage, "Skipped by operator")
		if p.stage == stageID {
			return idx + 1
		}
		s.mu.Lock()
		s.explicitlySkipped[p.stage] = true
		s.mu.Unlock()
	}
	return -1
}

func (s *Session) handleRedirect(r *stageRedirect, current string, idx int) int {
	switch r.action {
	case "retry":
		target := r.target
		if target == "" {
			target = current
		}
		s.emitStage("info", fmt.Sprintf("Interrupted '%s' to retry '%s'", current, target), current, "")
		return slices.Index(Stages, target)
	case "skip":
		target := r.target
		if target == "" {
			target = current
		}
		s.markStageSkipped(target, "Skipped by operator")
		if target == current {
			return idx + 1
		}
		s.mu.Lock()
		s.explicitlySkipped[target] = true
		s.mu.Unlock()
	}
	return idx
}

// waitForOperator is the interactive wait while paused or awaiting a person. A session nobody
// touches for operatorIdle (control actions, debug actions, or live-view input) is released.
func (s *Session) waitForOperator(page dom.Page, idx int, stageID string) int {
	s.NoteOperatorActivity()
	for !s.stopEv.IsSet() {
		s.commands.Serve(100 * time.Millisecond)
		if s.stopEv.IsSet() {
			panic(sessionStopped{})
		}
		if s.operatorIdle > 0 && s.operatorIdleFor() > s.operatorIdle {
			s.mu.Lock()
			s.idleReleased = true
			s.mu.Unlock()
			panic(sessionStopped{})
		}
		var a *pendingAction
		s.mu.Lock()
		if s.pending != nil {
			a = s.pending
			s.pending = nil
			s.controlEv.Clear()
		} else if stageID == "stage1_email" && s.manualLink != "" {
			a = &pendingAction{kind: "resume"}
		}
		s.mu.Unlock()
		if a == nil {
			continue
		}
		switch a.kind {
		case "resume":
			s.mu.Lock()
			s.state.blocker = nil
			s.state.stageStates[stageID]["blocker"] = nil
			s.state.status = "running"
			s.state.updatedAt = jsonval.NowISO()
			s.mu.Unlock()
			if a.advance {
				if s.isStageManuallyCompleted(page, stageID) {
					s.finishStageCompleted(stageID, 0, "Completed manually by operator")
				} else {
					s.markStageSkipped(stageID, "Skipped via resume(advance=True)")
				}
				return idx + 1
			}
			s.emitStage("info", fmt.Sprintf("Resuming stage '%s'", stageID), stageID, "")
			return idx
		case "retry":
			target := a.stage
			if target == "" {
				target = stageID
			}
			s.mu.Lock()
			s.state.blocker = nil
			s.state.stageStates[stageID]["blocker"] = nil
			s.state.stageStates[target]["blocker"] = nil
			s.state.status = "running"
			s.state.updatedAt = jsonval.NowISO()
			s.mu.Unlock()
			s.emitStage("info", fmt.Sprintf("Jumping to retry stage '%s'", target), target, "")
			return slices.Index(Stages, target)
		case "skip":
			target := a.stage
			if target == "" {
				target = stageID
			}
			s.markStageSkipped(target, "Skipped by operator")
			if target == stageID {
				s.mu.Lock()
				s.state.blocker = nil
				s.state.status = "running"
				s.state.updatedAt = jsonval.NowISO()
				s.mu.Unlock()
				return idx + 1
			}
			s.mu.Lock()
			s.explicitlySkipped[target] = true
			s.mu.Unlock()
		}
	}
	panic(sessionStopped{})
}

// keepAliveLoop keeps the browser open after the last stage; returns a stage index when the
// operator triggers a retry, or -1.
func (s *Session) keepAliveLoop() int {
	s.mu.Lock()
	if s.state.status == "running" {
		s.state.status = "completed"
		if s.state.detail == "" {
			s.state.detail = "All stages completed"
		}
		s.state.updatedAt = jsonval.NowISO()
	}
	status := s.state.status
	s.mu.Unlock()
	s.notifyState()
	if s.keepAlive <= 0 {
		return -1
	}
	s.emit("info", fmt.Sprintf("Workflow finished (status=%s); keeping browser alive for %ds", status, int(s.keepAlive.Seconds())))
	end := time.Now().Add(s.keepAlive)
	for time.Now().Before(end) && !s.stopEv.IsSet() {
		s.commands.Serve(150 * time.Millisecond)
		var a *pendingAction
		s.mu.Lock()
		if s.pending != nil {
			a = s.pending
			s.pending = nil
			s.controlEv.Clear()
		}
		s.mu.Unlock()
		if a == nil {
			continue
		}
		switch {
		case a.kind == "retry":
			target := a.stage
			if target == "" {
				target = Stages[len(Stages)-1]
			}
			s.mu.Lock()
			s.state.blocker = nil
			s.state.err = ""
			s.state.status = "running"
			s.state.updatedAt = jsonval.NowISO()
			s.mu.Unlock()
			s.emitStage("info", fmt.Sprintf("Retrying stage '%s' from keep-alive state", target), target, "")
			return slices.Index(Stages, target)
		case a.kind == "resume" && !a.advance && inList(s.Status(), []string{"awaiting_human", "failed", "paused"}):
			s.mu.Lock()
			s.state.blocker = nil
			s.state.status = "running"
			s.state.updatedAt = jsonval.NowISO()
			s.mu.Unlock()
			return len(Stages) - 1
		}
	}
	return -1
}

func (s *Session) latestNetworkError(stageID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stageID != "" {
		for i := len(s.state.networkErrors) - 1; i >= 0; i-- {
			if s.state.networkErrors[i]["stage"] == stageID {
				return copyMap(s.state.networkErrors[i])
			}
		}
	}
	if n := len(s.state.networkErrors); n > 0 {
		return copyMap(s.state.networkErrors[n-1])
	}
	return nil
}

// networkResourceType reports the resource types whose responses are inspected for site errors.
func networkResourceType(resourceType string) bool {
	rt := strings.ToLower(resourceType)
	return rt == "" || inList(rt, []string{"xhr", "fetch", "document", "other"})
}

// handleNetworkResponse inspects one response on the network worker; a panic there must not
// take down the process.
func (s *Session) handleNetworkResponse(resp dom.Response) {
	defer func() { _ = recover() }()
	s.onNetworkResponse(resp)
}

func (s *Session) onNetworkResponse(resp dom.Response) {
	defer func() { _ = recover() }()
	u := resp.URL()
	status := resp.Status()
	if status < 200 || status == 204 || (status >= 300 && status < 400) {
		return
	}
	headers := resp.Headers()
	ctype, clen := "", ""
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "content-type":
			ctype = v
		case "content-length":
			clen = strings.TrimSpace(v)
		}
	}
	ctLow := strings.ToLower(ctype)
	for _, skip := range []string{"text/event-stream", "multipart/", "application/octet-stream"} {
		if strings.Contains(ctLow, skip) {
			return
		}
	}
	if !ShouldInspectResponse(u, status, ctype) {
		return
	}
	body := ""
	n, err := strconv.Atoi(clen)
	tooLarge := err == nil && clen != "" && isAllDigits(clen) && n > 524_288
	if !tooLarge {
		if t, err := resp.Text(); err == nil {
			body = jsonval.TruncRunes(t, 32768)
		}
	}
	s.mu.Lock()
	cur := s.state.currentStage
	s.mu.Unlock()
	parsed := ParseNetworkError(u, status, ctype, body, cur)
	if parsed == nil {
		return
	}
	s.recordNetworkError(parsed, cur)
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func (s *Session) recordNetworkError(parsed map[string]any, curStage string) {
	key := [3]string{fmt.Sprint(parsed["code"]), fmt.Sprint(parsed["endpoint"]), curStage}
	now := time.Now()
	s.mu.Lock()
	if prev, ok := s.netErrDedup[key]; ok && now.Sub(prev) < 4*time.Second {
		s.mu.Unlock()
		return
	}
	s.netErrDedup[key] = now
	if len(s.netErrDedup) > 128 {
		for k, v := range s.netErrDedup {
			if now.Sub(v) >= 60*time.Second {
				delete(s.netErrDedup, k)
			}
		}
	}
	s.state.networkErrors = append(s.state.networkErrors, copyMap(parsed))
	if len(s.state.networkErrors) > 25 {
		s.state.networkErrors = s.state.networkErrors[len(s.state.networkErrors)-25:]
	}
	if st, ok := s.state.stageStates[curStage]; curStage != "" && ok {
		out := asMap(st["output"])
		if out == nil {
			out = map[string]any{}
			st["output"] = out
		}
		var errs []any
		if prev, ok := out["network_errors"].([]any); ok {
			errs = append(errs, prev...)
		}
		errs = append(errs, copyMap(parsed))
		if len(errs) > 10 {
			errs = errs[len(errs)-10:]
		}
		out["network_errors"] = errs
		out["latest_error_code"] = parsed["code"]
	}
	s.mu.Unlock()
	s.emitStage("error", fmt.Sprintf("[NET-ERR %v] HTTP %v %v — %v: %v", parsed["code"], parsed["http_status"],
		parsed["endpoint"], parsed["title"], parsed["message"]), curStage, "")
}

// drive owns the session's display for exactly the lifetime of its browser.
func (s *Session) drive() {
	var disp Display
	if s.displayPool != nil {
		d, err := s.displayPool.Acquire(s.TaskID)
		must(err)
		disp = d
		s.setDisplay(d)
		s.set(func(st *browserState) { st.display = d.Name() })
	}
	defer func() {
		if disp != nil && s.displayPool != nil {
			s.displayPool.Release(s.TaskID, disp)
		}
		s.setDisplay(nil)
	}()
	s.driveBrowser()
}

// exitInfo returns the cached exit-IP probe for this session's proxy (keys ok/ip/country/
// timezone/city...), or nil. It only probes for a real launcher, so tests stay hermetic.
func (s *Session) exitInfo() map[string]any {
	if !s.isRealLauncher() || s.probeExitIP == nil {
		return nil
	}
	key := s.ProxyURL
	if key == "" {
		key = "__direct__"
	}
	now := time.Now()
	proxyTZMu.Lock()
	if e, ok := proxyExitCache[key]; ok && now.Sub(e.at) < proxyTZTTL {
		proxyTZMu.Unlock()
		return e.info
	}
	proxyTZMu.Unlock()
	var info map[string]any
	func() {
		defer func() { _ = recover() }()
		info = s.probeExitIP(s.ProxyURL, 4)
	}()
	proxyTZMu.Lock()
	proxyExitCache[key] = exitEntry{at: now, info: info}
	if len(proxyExitCache) > 64 {
		oldestK, oldestT := "", time.Time{}
		for k, e := range proxyExitCache {
			if oldestK == "" || e.at.Before(oldestT) {
				oldestK, oldestT = k, e.at
			}
		}
		delete(proxyExitCache, oldestK)
	}
	proxyTZMu.Unlock()
	return info
}

// sessionFP holds the per-session fingerprint values passed to the browser kernel so that
// timezone, language and WebRTC all match where the proxy exits (report items #2/#3/#5/#6).
type sessionFP struct {
	Timezone   string // IANA tz; "" leaves the kernel default
	Locale     string // e.g. en-US
	AcceptLang string // e.g. en-US,en  (two values, like real Chrome)
	WebRTCIP   string // the exit IP, so WebRTC candidates match the proxy
}

// buildFingerprint resolves the session fingerprint: an explicit task value wins, else the proxy
// exit IP, else the country default. The exit IP is probed at most once (cached).
func (s *Session) buildFingerprint(country, localeDefault, tzDefault string) sessionFP {
	info := s.exitInfo()
	exitTZ, exitIP := "", ""
	if ok, _ := info["ok"].(bool); ok {
		if c := strings.TrimSpace(fmt.Sprint(info["timezone"])); validTZRE.MatchString(c) {
			exitTZ = c
		}
		exitIP = strings.TrimSpace(fmt.Sprint(info["ip"]))
	}
	fp := sessionFP{}
	switch {
	case func() bool { e := strings.TrimSpace(s.prof("timezone_id")); return e != "" && validTZRE.MatchString(e) }():
		fp.Timezone = strings.TrimSpace(s.prof("timezone_id"))
		if exitTZ != "" && exitTZ != fp.Timezone {
			s.emit("warn", "Pinned browser timezone "+fp.Timezone+" differs from the proxy exit IP's "+exitTZ+"; clear the task timezone to follow the exit")
		}
	case exitTZ != "":
		fp.Timezone = exitTZ
		s.emit("info", "Aligned browser timezone to exit IP: "+exitTZ)
	default:
		fp.Timezone = tzDefault
	}
	fp.Locale = localeDefault
	if l := strings.TrimSpace(s.prof("locale")); l != "" {
		fp.Locale = l
	}
	// Two-value Accept-Language like real Chrome: "<locale>,<primary>".
	fp.AcceptLang = fp.Locale
	if al := strings.TrimSpace(s.prof("accept_language")); al != "" {
		fp.AcceptLang = al
	} else if fp.Locale != "" {
		if prim, _, found := strings.Cut(fp.Locale, "-"); found && prim != "" && prim != fp.Locale {
			fp.AcceptLang = fp.Locale + "," + prim
		}
	}
	if net.ParseIP(exitIP) != nil {
		fp.WebRTCIP = exitIP
	}
	return fp
}

// countryISO2 maps the task country names (catalog.Countries; a test keeps them covered) to
// their ISO-3166 alpha-2 code, for the exit-IP consistency check.
var countryISO2 = map[string]string{
	"united states": "US", "japan": "JP", "singapore": "SG", "china": "CN",
	"united kingdom": "GB", "germany": "DE", "canada": "CA", "australia": "AU",
	"france": "FR", "india": "IN", "brazil": "BR", "south korea": "KR",
	"netherlands": "NL", "hong kong": "HK", "taiwan": "TW",
	"switzerland": "CH", "sweden": "SE", "mexico": "MX",
}

// warnGeoInconsistency compares the proxy exit country to the task (billing) country and warns on
// a mismatch (report #2): a datacenter or wrong-country exit is a strong signal for Akamai,
// hCaptcha and the CyberSource Decision Manager (the usual CSDM000 cause). Warning only.
func (s *Session) warnGeoInconsistency(country string) {
	info := s.exitInfo()
	if info == nil {
		return
	}
	if ok, _ := info["ok"].(bool); !ok {
		return
	}
	want := countryISO2[strings.ToLower(strings.TrimSpace(country))]
	got := strings.ToUpper(strings.TrimSpace(fmt.Sprint(info["country"])))
	if len(got) > 2 { // ipinfo may return a full name
		got = countryISO2[strings.ToLower(got)]
	}
	if want == "" || got == "" {
		return
	}
	if want != got {
		ip := strings.TrimSpace(fmt.Sprint(info["ip"]))
		s.emit("warn", fmt.Sprintf("Geo mismatch: proxy exits in %s but the task country is %s (%s); Oracle's risk checks may reject this — use an exit in the billing country [exit %s]", got, country, want, ip))
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func environMap() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			env[kv[:i]] = kv[i+1:]
		}
	}
	return env
}

func (s *Session) driveBrowser() {
	requestedKernel := strings.ToLower(strings.TrimSpace(s.browserKernel))
	if requestedKernel == "" {
		requestedKernel = "cloakbrowser"
	}
	s.set(func(st *browserState) {
		st.status = "starting"
		st.browserKernel = requestedKernel
		st.detail = "Launching browser (" + requestedKernel + ")"
	})
	proxyShown := s.ProxyURL
	if proxyShown == "" {
		proxyShown = "direct"
	}
	dispShown := s.displayName()
	if dispShown == "" {
		dispShown = "headless"
	}
	s.emit("info", fmt.Sprintf("Launching browser (kernel=%s, proxy=%s, display=%s, start_stage=%s)", requestedKernel, proxyShown, dispShown, s.StartStage))

	country := s.prof("country")
	if country == "" {
		country = "United States"
	}
	localeDefault, tzDefault := s.countryDefaults(country)
	fp := s.buildFingerprint(country, localeDefault, tzDefault)
	s.warnGeoInconsistency(country)

	env := environMap()
	if dn := s.displayName(); dn != "" && !s.headless {
		env["DISPLAY"] = dn
	}

	opts := LaunchOptions{
		Engine:   "chromium",
		Headless: s.headless,
		Args: []string{
			"--no-sandbox",
			"--disable-dev-shm-usage",
			fmt.Sprintf("--window-size=%d,%d", ScreenWidth, ScreenHeight),
			"--window-position=0,0", // no window manager on per-session displays
			"--disable-blink-features=AutomationControlled",
			"--autoplay-policy=no-user-gesture-required",
			"--start-maximized",
			"--webrtc-ip-handling-policy=disable_non_proxied_udp",
			"--force-webrtc-ip-handling-policy",
		},
		Env: env,
	}

	usedStealth := false
	activeKernel := "chromium"

	if requestedKernel == "camoufox" && s.isRealLauncher() {
		if bin := EnsureCamoufoxBinary(s.dataDir, CamoufoxOptions{}); bin != "" {
			extraEnv, prefs, seed, err := CamoufoxLaunchEnv(bin, s.dataDir, s.fingerprintSeed, fp, ScreenWidth, ScreenHeight, s.ProxyURL != "")
			if err != nil {
				s.emit("warn", fmt.Sprintf("Failed to prepare Camoufox environment (%v); falling back to CloakBrowser/Chromium", err))
				requestedKernel = "cloakbrowser"
			} else {
				for k, v := range extraEnv {
					env[k] = v
				}
				opts.Engine = "firefox"
				opts.ExecutablePath = bin
				opts.Args = []string{"--width", strconv.Itoa(ScreenWidth), "--height", strconv.Itoa(ScreenHeight)}
				opts.IgnoreDefaultArgs = nil
				opts.FirefoxUserPrefs = prefs
				opts.Env = env
				usedStealth = true
				activeKernel = "camoufox"
				s.emit("info", fmt.Sprintf("Using Camoufox stealth Firefox kernel (%s, seed=%d)", baseName(dirName(bin)), seed))
			}
		} else {
			s.emit("warn", "Camoufox kernel unavailable; falling back to CloakBrowser/Chromium")
			requestedKernel = "cloakbrowser"
		}
	}

	if activeKernel != "camoufox" && requestedKernel == "cloakbrowser" && s.isRealLauncher() {
		if bin := EnsureCloakBrowserBinary(s.dataDir, CloakOptions{}); bin != "" {
			stealth, ignore, seed := CloakBrowserLaunchOptions(s.fingerprintSeed)
			stealth = append(stealth, fp.kernelArgs()...)
			opts.Engine = "chromium"
			opts.ExecutablePath = bin
			for _, a := range stealth {
				if !inList(a, opts.Args) {
					opts.Args = append(opts.Args, a)
				}
			}
			opts.IgnoreDefaultArgs = ignore
			usedStealth = true
			activeKernel = "cloakbrowser"
			s.emit("info", fmt.Sprintf("Using CloakBrowser stealth Chromium kernel (%s, seed=%d)", baseName(dirName(bin)), seed))
		} else {
			s.emit("warn", "CloakBrowser kernel unavailable; falling back to default Chromium")
		}
	}
	if !usedStealth {
		if p := strings.TrimSpace(os.Getenv("SELFHOST_CHROMIUM_PATH")); p != "" && fileExists(p) {
			opts.ExecutablePath = p
		} else if fileExists("/usr/bin/chromium") {
			opts.ExecutablePath = "/usr/bin/chromium"
		}
	}
	if s.ProxyURL != "" {
		opts.ProxyServer = s.ProxyURL
	}
	s.set(func(st *browserState) { st.browserKernel = activeKernel })

	browser, err := s.launcher.Launch(opts)
	must(err)
	s.pageMu.Lock()
	s.browser = browser
	s.pageMu.Unlock()
	defer func() {
		s.setPage(nil)
		_ = try(func() { _ = browser.Close() })
		s.pageMu.Lock()
		s.browser = nil
		s.pageMu.Unlock()
	}()

	// Never hardcode a user agent: CloakBrowser / Camoufox (or Chromium) sends its own consistent UA
	// and platform persona. With stealth kernels, timezone/locale go in natively (flags or CAMOU_CONFIG),
	// so the context sets neither (CDP/Juggler emulation would add an inconsistent second source).
	// Headed mode uses no viewport, so device-metrics emulation is never used.
	co := ContextOptions{}
	if !usedStealth {
		co.Locale, co.TimezoneID = fp.Locale, fp.Timezone
	}
	if s.headless {
		co.ViewportWidth, co.ViewportHeight = 1280, 900
	} else {
		co.NoViewport = true
	}
	ctx, err := browser.NewContext(co)
	must(err)
	page, err := ctx.NewPage()
	must(err)
	s.setPage(page)
	defer s.startNetLog(page)()
	if src, ok := page.(dom.RequestFinishedSource); ok {
		// Page events arrive on the Playwright dispatcher goroutine; reading bodies and saving
		// state there would stall every other page event. One worker keeps them in order.
		responses := make(chan dom.Response, 256)
		stopNet := make(chan struct{})
		defer close(stopNet)
		go func() {
			for {
				select {
				case r := <-responses:
					s.handleNetworkResponse(r)
				case <-stopNet:
					return
				}
			}
		}()
		src.OnRequestFinished(func(resourceType string, resp dom.Response) {
			if !networkResourceType(resourceType) || resp == nil {
				return
			}
			select {
			case responses <- resp:
			case <-stopNet:
			default:
				browserLog.Debug("network response queue full; dropping " + SafeURL(resp.URL()))
			}
		})
	}

	idx := slices.Index(Stages, s.StartStage)
	for !s.stopEv.IsSet() {
		if idx >= len(Stages) {
			if r := s.keepAliveLoop(); r >= 0 {
				idx = r
				continue
			}
			break
		}
		stageID := Stages[idx]
		if pre := s.consumePreStageAction(idx); pre >= 0 {
			idx = pre
			continue
		}
		handler := s.stageHandler(stageID)
		startedAt := time.Now()
		s.beginStage(stageID, jsonval.NowISO())

		sig := s.runStage(page, stageID, handler)
		durationMs := int(time.Since(startedAt).Milliseconds())
		switch sv := sig.(type) {
		case nil:
			if !(stageID == "stage3_submit" && s.Status() == "failed") {
				s.finishStageCompleted(stageID, durationMs, "")
			}
			// Explicit site rejection on the final submit marks the stage failed inside the handler.
			idx++
		case sessionStopped:
			panic(sv)
		case *stageRedirect:
			idx = s.handleRedirect(sv, stageID, idx)
		case *stageInterrupted:
			shot := s.captureMilestone("paused", "Paused during "+stageID, stageID)
			blocker := map[string]any{
				"stage": stageID, "reason": sv.reason,
				"hint":          "Click Resume to retry this stage, Skip to advance, or choose another stage to retry.",
				"screenshot_id": shotID(shot), "screenshot_url": shotURL(shot), "occurred_at": jsonval.NowISO(),
			}
			s.markStagePaused(stageID, durationMs, blocker)
			s.emitStage("warn", fmt.Sprintf("Stage '%s' paused: %s", stageID, sv.reason), stageID, shotID(shot))
			idx = s.waitForOperator(page, idx, stageID)
		case *stageBlocked:
			shot := s.captureMilestone("blocked", "Blocked in "+stageID+": "+jsonval.TruncRunes(sv.reason, 80), stageID)
			hint := sv.hint
			if hint == "" {
				hint = "Inspect the live browser view (noVNC), resolve the issue, then Resume or Skip."
			}
			blocker := map[string]any{
				"stage": stageID, "reason": sv.reason, "hint": hint,
				"screenshot_id": shotID(shot), "screenshot_url": shotURL(shot), "occurred_at": jsonval.NowISO(),
			}
			if net := s.latestNetworkError(stageID); net != nil {
				code := fmt.Sprint(net["code"])
				blocker["error_code"] = net["code"]
				blocker["network_error"] = net
				if !strings.Contains(sv.reason, code) {
					blocker["reason"] = "[" + code + "] " + sv.reason
				}
				if sv.hint == "" {
					blocker["hint"] = net["hint"]
				}
			}
			s.markStageBlocked(stageID, durationMs, blocker, false, "", "")
			s.emitStage("warn", fmt.Sprintf("Stage '%s' blocked: %s", stageID, sv.reason), stageID, shotID(shot))
			idx = s.waitForOperator(page, idx, stageID)
		default:
			err := panicErr(sig)
			msg := jsonval.TruncRunes(err.Error(), 300)
			if msg == "" {
				msg = fmt.Sprintf("%T", sig)
			}
			browserLog.Warn(fmt.Sprintf("Stage '%s' raised unexpected error: %s", stageID, msg))
			shot := s.captureMilestone("error", "Error in "+stageID+": "+jsonval.TruncRunes(msg, 80), stageID)
			blocker := map[string]any{
				"stage": stageID, "reason": msg,
				"hint":          "Inspect the screenshot or noVNC view, then Retry this stage, Skip it, or Stop.",
				"screenshot_id": shotID(shot), "screenshot_url": shotURL(shot), "occurred_at": jsonval.NowISO(),
			}
			s.markStageBlocked(stageID, durationMs, blocker, true, msg, "")
			s.emitStage("error", fmt.Sprintf("Stage '%s' failed: %s", stageID, msg), stageID, shotID(shot))
			idx = s.waitForOperator(page, idx, stageID)
		}
	}
}

// runStage runs one stage and returns the escaping signal or error (nil on success).
func (s *Session) runStage(page dom.Page, stageID string, handler func(dom.Page)) (sig any) {
	defer func() {
		if r := recover(); r != nil {
			sig = r
		}
	}()
	s.checkControl()
	s.validateStagePrerequisites(page, stageID)
	handler(page)
	return nil
}

func dirName(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

func baseName(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
