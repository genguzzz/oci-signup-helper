package browser

// Port of backend/browser_engine.py (FormSession): the 6-stage interactive driver. This file holds
// the session state, operator controls, waits and the main lifecycle; stages.go holds the stage
// handlers and debug.go the live inspector / debugger.
//
// Sensitive values (passwords, card numbers, CVV, verification-link query strings) are never
// logged.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/human"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

var browserLog = captcha.NamedLogger("backend.browser")

// Stage ids, in order.
var Stages = browserapi.Stages

// ActiveStatuses are the statuses of a session that holds a slot.
var ActiveStatuses = []string{"starting", "running", "awaiting_human", "paused"}

// SessionEndStatuses (stage_state.SESSION_END_STATUSES).
var SessionEndStatuses = []string{"completed", "failed", "stopped", "error"}

const (
	TrapFieldMarker = "_signup_"
	// CaptchaAttempts is the number of hCaptcha checkbox rounds per page load.
	CaptchaAttempts = 2
	// Stage1PageLoads is the number of full Stage 1 tries before asking a person.
	Stage1PageLoads = 2

	// react-select widgets are styled with emotion, whose class names change with every site
	// deploy; select by react-select's stable ids and class suffixes instead.
	SelCountryInput       = "input[id^='react-select-'][id$='-input'][aria-describedby='country-info-msg']"
	SelCountryControl     = "[class*='-control']:has(" + SelCountryInput + ")"
	SelCountryValue       = SelCountryControl + " [class*='-singleValue']"
	SelReactSelectOption  = "[id^='react-select-'][id*='-option-']"
	SelFirstName          = "#firstName"
	SelLastName           = "#lastName"
	SelAlternateName      = "#alternateName"
	SelDepartmentName     = "input[name='departmentName']"
	SelJobTitle           = "input[name='jobTitle']"
	DefaultDepartmentName = "IT Department"
	DefaultJobTitle       = "Backend Engineer"
	SelEmail              = "#email"
	// SelFormHeading is the form's own heading: plain text with no links, in every language.
	SelFormHeading   = "form:has(#firstName) h2"
	SelVerifyButton  = "#verifyMyEmail"
	CheckboxWaitSecs = 20.0
	// The payment dialog loads the payment-host iframe and then the card processor; over a slow
	// exit that alone took longer than 30 s in a live run, so wait longer and re-open once.
	PaymentModalWaitSeconds     = 90.0
	PaymentModalReopenSeconds   = 25.0
	PaymentModalProgressSeconds = 15.0
	PaymentAttemptLimitReason   = `Payment attempt limit reached ("You have reached the maximum number of attempts")`
	PaymentAttemptLimitHint     = "The site has locked payment verification for this signup after too many tries. Retrying makes it worse: " +
		"stop this task, then contact the site's support or start again later with a different email, card and exit IP."
	StopJoinSeconds       = 8.0
	ForcedStopJoinSeconds = 10.0
	MaxLogEntries         = 400
	proxyTZTTL            = 600 * time.Second
)

var (
	emailRE                    = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	validTZRE                  = regexp.MustCompile(`^[A-Za-z_]+(?:/[A-Za-z0-9_+-]+)+$`)
	PaymentAttemptLimitMarkers = []string{"maximum number of attempts", "uco_maximum_tries"}
	PaymentNetErrorMarkers     = []string{
		"err_connection", "err_proxy", "err_timed_out", "err_tunnel_connection_failed", "err_name_not_resolved",
		"this site can't be reached", "this site can’t be reached", "unable to connect", "proxy server is refusing connections",
	}
	PaymentDeclineMarkers = []string{"declined", "invalid", "error", "unable", "refused", "rejected"}
	SiteErrorPatterns     = []string{
		"the number of requests has been exceeded", "too many requests", "session has expired",
		"link has expired", "verification link is invalid", "cannot be processed at this time",
	}
	CreditCardButtonSelectors = []string{"#ps-cc-button", "button:has-text('Credit Card')", "[role='button']:has-text('Credit Card')"}
)

// captchaSolverLock serializes concurrent sessions' access to the shared captcha bridge.
var captchaSolverLock = make(chan struct{}, 1)

// solverCancelWait bounds how long a stopping session waits for its cancelled solver to return
// before it releases captchaSolverLock.
const solverCancelWait = 10 * time.Second

// Exit-IP probe cache shared by sessions (keyed by proxy URL).
var (
	proxyTZMu      sync.Mutex
	proxyExitCache = map[string]exitEntry{}
)

type exitEntry struct {
	at   time.Time
	info map[string]any
}

func inList(s string, list []string) bool { return slices.Contains(list, s) }

// envTruthy reports whether an environment variable is set to a truthy value.
func envTruthy(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// SafeURL returns scheme + host + path only (no query string or fragment).
func SafeURL(raw string) string {
	r := strings.TrimSpace(raw)
	if r == "" {
		return ""
	}
	scheme, host, _, path := parseURLLoose(r)
	if scheme != "" && host != "" {
		return scheme + "://" + host + path
	}
	if scheme != "" {
		if i := strings.Index(r, ":"); i >= 0 {
			rest := r[i+1:]
			if j := strings.IndexAny(rest, "?#"); j >= 0 {
				rest = rest[:j]
			}
			return scheme + ":" + rest
		}
	}
	return path
}

var nonLabelRE = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
var nonRunIDRE = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func safeLabel(label string) string {
	cleaned := strings.Trim(nonLabelRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(label)), "_"), "_-")
	if cleaned == "" {
		cleaned = "shot"
	}
	return jsonval.TruncRunes(cleaned, 40)
}

func defaultRunID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b)
}

func sanitizeRunID(runID string) string {
	cleaned := strings.Trim(nonRunIDRE.ReplaceAllString(strings.TrimSpace(runID), "-"), "-")
	if cleaned == "" {
		return defaultRunID()
	}
	return jsonval.TruncRunes(cleaned, 64)
}

// CanonicalStage maps legacy stage ids (stage_state.canonical_stage).
func CanonicalStage(id string) string { return browserapi.CanonicalStage(strings.TrimSpace(id)) }

// MakeInitialStageStates is _make_initial_stage_states.
func MakeInitialStageStates() map[string]map[string]any {
	out := make(map[string]map[string]any, len(Stages))
	for _, id := range Stages {
		out[id] = map[string]any{
			"id": id, "status": "pending", "attempts": 0, "started_at": nil, "finished_at": nil,
			"duration_ms": nil, "detail": "", "blocker": nil, "last_error": "",
			"screenshot_ids": []string{}, "output": map[string]any{},
		}
	}
	return out
}

// settleStageStates marks stages left running by an ended session as stopped (or failed).
func settleStageStates(states map[string]map[string]any, sessionStatus, finishedAt string) bool {
	final := "stopped"
	if sessionStatus == "failed" || sessionStatus == "error" {
		final = "failed"
	}
	changed := false
	for _, st := range states {
		if st["status"] != "running" {
			continue
		}
		st["status"] = final
		if v, _ := st["finished_at"].(string); v == "" {
			st["finished_at"] = finishedAt
		}
		if final == "stopped" {
			st["detail"] = "Stopped before the stage finished"
		} else if d, _ := st["detail"].(string); d == "" {
			st["detail"] = "Session ended with an error"
		}
		changed = true
	}
	return changed
}

// browserState is BrowserState.
type browserState struct {
	taskID, runID, status, detail, currentStage string
	completedStages                             []string
	stageStates                                 map[string]map[string]any
	blocker                                     map[string]any
	networkErrors                               []map[string]any
	screenshots                                 []map[string]any
	log                                         []map[string]any
	updatedAt, novncURL, display, proxyURL      string
	browserKernel                               string
	filledFields                                []string
	captchaPresent, captchaSolved               bool
	resultSummary, err                          string
	hasScreenshot                               bool
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = deepCopy(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = deepCopy(x)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(t))
		for i, x := range t {
			out[i] = deepCopy(x).(map[string]any)
		}
		return out
	case []string:
		return append([]string{}, t...)
	case []int:
		return append([]int{}, t...)
	}
	return v
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return deepCopy(m).(map[string]any)
}

func copyMaps(list []map[string]any, last int) []map[string]any {
	if last > 0 && len(list) > last {
		list = list[len(list)-last:]
	}
	out := make([]map[string]any, len(list))
	for i, m := range list {
		out[i] = copyMap(m)
	}
	return out
}

// toState is BrowserState.to_dict().
func (b *browserState) toState() browserapi.State {
	ss := make(map[string]map[string]any, len(b.stageStates))
	for id, st := range b.stageStates {
		ss[id] = copyMap(st)
	}
	return browserapi.State{
		TaskID:          b.taskID,
		RunID:           b.runID,
		Status:          b.status,
		Detail:          b.detail,
		CurrentStage:    b.currentStage,
		CompletedStages: append([]string{}, b.completedStages...),
		StageStates:     ss,
		Blocker:         copyMap(b.blocker),
		NetworkErrors:   copyMaps(b.networkErrors, 25),
		Screenshots:     copyMaps(b.screenshots, 0),
		Log:             copyMaps(b.log, MaxLogEntries),
		UpdatedAt:       b.updatedAt,
		NovncURL:        b.novncURL,
		Display:         b.display,
		ProxyURL:        b.proxyURL,
		BrowserKernel:   b.browserKernel,
		FilledFields:    append([]string{}, b.filledFields...),
		CaptchaPresent:  b.captchaPresent,
		CaptchaSolved:   b.captchaSolved,
		ResultSummary:   b.resultSummary,
		Error:           b.err,
		HasScreenshot:   b.hasScreenshot,
	}
}

// CaptchaBridge is what a session needs from the shared captcha bridge.
type CaptchaBridge interface {
	Bind(page dom.Page)
	Commands() *captcha.CommandQueue
	Cancel()
}

// CaptchaSolver is what a session needs from the solver.
type CaptchaSolver interface {
	Ready() bool
	Solve(onEvent func(level, message string)) (captcha.SolveResult, error)
}

// SessionConfig are FormSession's keyword arguments.
type SessionConfig struct {
	TaskID         string
	Profile        map[string]string
	Card           map[string]any // nil = no card
	Options        map[string]any
	ProxyURL       string
	NovncURL       string
	Display        string
	Headless       bool
	BrowserKernel  string
	DataDir        string
	ScreenshotPath string
	ScreenshotsDir string
	StartStage     string
	// FingerprintSeed is the CloakBrowser device seed; 0 picks a new one.
	FingerprintSeed int
	RunID           string
	OnEvent         func(level, message string)
	OnState         browserapi.StateListener
	Bridge          CaptchaBridge
	Solver          CaptchaSolver
	Mail            browserapi.MailLocator
	// KeepAliveSeconds is how long the browser stays open after the last stage (Python 900).
	KeepAliveSeconds int
	Launcher         Launcher // nil = PlaywrightLauncher
	WaitScale        float64
	DisplayPool      DisplayPool
	// OperatorIdleSeconds releases a session nobody touched while it waited (0 = never).
	OperatorIdleSeconds int

	CountryDefaults   func(country string) (locale, timezone string)
	RegionSearchQuery func(region string) string
	// ProbeExitIP looks up the exit IP through proxyURL ("" = direct); returns
	// proxy_pool.probe_proxy's dict (keys ok, timezone, ...).
	ProbeExitIP func(proxyURL string, timeoutSeconds int) map[string]any

	// OnLiveState receives snapshots for the live view only (debug action lines): the listener
	// must publish them without persisting. Nil = debug lines ride on the next OnState.
	OnLiveState browserapi.StateListener
}

// DefaultSessionConfig returns the Python FormSession defaults.
func DefaultSessionConfig() SessionConfig {
	return SessionConfig{Display: ":99", BrowserKernel: "cloakbrowser", KeepAliveSeconds: 900, WaitScale: 1.0, OperatorIdleSeconds: 1800}
}

type pendingAction struct {
	kind    string // resume | retry | skip
	stage   string
	advance bool
}

// Session is FormSession.
type Session struct {
	TaskID          string
	RunID           string
	StartStage      string
	fingerprintSeed int
	profile         map[string]string
	card            map[string]any
	options         map[string]any
	ProxyURL        string
	novncURL        string
	display         string
	headless        bool
	browserKernel   string
	dataDir         string
	screenshotsDir  string
	screenshotPath  string
	onEvent         func(level, message string)
	onState         browserapi.StateListener
	onLiveState     browserapi.StateListener
	bridge          CaptchaBridge
	solver          CaptchaSolver
	mail            browserapi.MailLocator
	keepAlive       time.Duration
	launcher        Launcher
	waitScale       float64
	displayPool     DisplayPool
	operatorIdle    time.Duration

	countryDefaults   func(string) (string, string)
	regionSearchQuery func(string) string
	probeExitIP       func(string, int) map[string]any

	mu                sync.Mutex
	state             browserState
	commands          *captcha.CommandQueue
	stopEv            flag
	pauseEv           flag
	controlEv         flag
	manualLinkEv      flag
	manualLink        string
	pending           *pendingAction
	explicitlySkipped map[string]bool
	shotSeq           int
	fillFallbacks     int // how many times typing fell back to fill() this run (report #7)
	netErrDedup       map[[3]string]time.Time
	verifyTSMs        int64
	verificationLink  string
	lastOperatorAt    time.Time
	idleReleased      bool

	pageMu        sync.Mutex
	page          dom.Page
	browser       BrowserHandle
	displayHandle Display

	threadMu sync.Mutex
	started  bool
	done     chan struct{}
	gid      uint64

	human *human.Input

	// passCaptchaHook replaces passCaptcha in tests (Python tests monkeypatch _pass_captcha).
	passCaptchaHook func(page dom.Page)
}

// NewSession builds a FormSession. An unknown start stage is an error (ValueError in Python).
func NewSession(c SessionConfig) (*Session, error) {
	start := CanonicalStage(c.StartStage)
	if start != "" && !inList(start, Stages) {
		return nil, fmt.Errorf("Unknown start stage: %s", start)
	}
	if start == "" {
		start = Stages[0]
	}
	s := &Session{
		TaskID:            c.TaskID,
		RunID:             sanitizeRunID(c.RunID),
		StartStage:        start,
		profile:           map[string]string{},
		options:           map[string]any{},
		ProxyURL:          c.ProxyURL,
		novncURL:          c.NovncURL,
		display:           c.Display,
		headless:          c.Headless,
		browserKernel:     strings.ToLower(strings.TrimSpace(c.BrowserKernel)),
		dataDir:           c.DataDir,
		fingerprintSeed:   c.FingerprintSeed,
		screenshotsDir:    c.ScreenshotsDir,
		screenshotPath:    c.ScreenshotPath,
		onEvent:           c.OnEvent,
		onState:           c.OnState,
		onLiveState:       c.OnLiveState,
		bridge:            c.Bridge,
		solver:            c.Solver,
		mail:              c.Mail,
		keepAlive:         time.Duration(max(0, c.KeepAliveSeconds)) * time.Second,
		launcher:          c.Launcher,
		waitScale:         c.WaitScale,
		operatorIdle:      time.Duration(max(0, c.OperatorIdleSeconds)) * time.Second,
		countryDefaults:   c.CountryDefaults,
		regionSearchQuery: c.RegionSearchQuery,
		probeExitIP:       c.ProbeExitIP,
		commands:          captcha.NewCommandQueue(),
		explicitlySkipped: map[string]bool{},
		netErrDedup:       map[[3]string]time.Time{},
		lastOperatorAt:    time.Now(),
		done:              make(chan struct{}),
	}
	if s.browserKernel == "" {
		s.browserKernel = "cloakbrowser"
	}
	if s.waitScale <= 0 {
		s.waitScale = 1.0 // zero value = production default (see NewManager)
	}
	for k, v := range c.Profile {
		s.profile[k] = v
	}
	if len(c.Card) > 0 {
		s.card = map[string]any{}
		for k, v := range c.Card {
			s.card[k] = v
		}
	}
	for k, v := range c.Options {
		s.options[k] = v
	}
	if s.screenshotPath == "" && s.screenshotsDir != "" {
		s.screenshotPath = filepath.Join(s.screenshotsDir, c.TaskID+".png")
	}
	if s.launcher == nil {
		s.launcher = &PlaywrightLauncher{}
	}
	if !c.Headless {
		s.displayPool = c.DisplayPool
	}
	if s.countryDefaults == nil {
		s.countryDefaults = DefaultCountryDefaults
	}
	if s.regionSearchQuery == nil {
		s.regionSearchQuery = DefaultRegionSearchQuery
	}
	stageStates := MakeInitialStageStates()
	startIdx := slices.Index(Stages, start)
	for _, prior := range Stages[:startIdx] {
		stageStates[prior]["status"] = "skipped"
		stageStates[prior]["detail"] = "Skipped (started at " + start + ")"
	}
	s.state = browserState{
		taskID: c.TaskID, runID: s.RunID, status: "idle", currentStage: start, stageStates: stageStates,
		completedStages: []string{}, networkErrors: []map[string]any{}, screenshots: []map[string]any{},
		log: []map[string]any{}, updatedAt: jsonval.NowISO(), novncURL: c.NovncURL, display: c.Display,
		proxyURL: c.ProxyURL, browserKernel: s.browserKernel, filledFields: []string{},
	}
	s.human = &human.Input{WaitScale: s.waitScale, Sleep: s.sleepExact, CheckControl: s.checkControl}
	// Verbose per-action log (every scroll / click / type) to the process log (console), always on;
	// filter at the log platform if needed.
	// Debug lines reach the panel's live view but never trigger a state save on their own.
	s.human.Debug = func(m string) { s.emit("debug", "act "+m) }
	return s, nil
}

func (s *Session) isRealLauncher() bool {
	_, ok := s.launcher.(*PlaywrightLauncher)
	return ok
}

func (s *Session) prof(k string) string { return s.profile[k] }

func (s *Session) optBool(k string, def bool) bool {
	v, ok := s.options[k]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case nil:
		return false
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	}
	return true
}

func (s *Session) getPage() dom.Page {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	return s.page
}

func (s *Session) setPage(p dom.Page) {
	s.pageMu.Lock()
	s.page = p
	s.pageMu.Unlock()
}

// pageOr is `self._page or target`: the human input needs a page for mouse and keyboard.
func (s *Session) pageOr(target dom.Target) dom.Page {
	if p := s.getPage(); p != nil {
		return p
	}
	if p, ok := target.(dom.Page); ok {
		return p
	}
	return nil
}

// ------------------------------------------------------------------ properties

// Status returns the current status.
func (s *Session) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.status
}

// UpdatedAt returns the last update timestamp.
func (s *Session) UpdatedAt() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.updatedAt
}

// Active reports an active status.
func (s *Session) Active() bool { return inList(s.Status(), ActiveStatuses) }

// IsAlive reports that the session goroutine is running.
func (s *Session) IsAlive() bool {
	s.threadMu.Lock()
	started, done := s.started, s.done // Start replaces done under threadMu
	s.threadMu.Unlock()
	if !started {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// StopRequested reports stop().
func (s *Session) StopRequested() bool { return s.stopEv.IsSet() }

func (s *Session) onOwnGoroutine() bool {
	s.threadMu.Lock()
	defer s.threadMu.Unlock()
	return s.gid != 0 && s.gid == goid()
}

// OwnsCurrentGoroutine reports a call from the session's own goroutine.
func (s *Session) OwnsCurrentGoroutine() bool { return s.IsAlive() && s.onOwnGoroutine() }

// VNCSocket returns the session display's VNC socket path, or "".
func (s *Session) VNCSocket() string {
	if d := s.getDisplay(); d != nil {
		return d.VNCSocket()
	}
	return ""
}

func (s *Session) getDisplay() Display {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	return s.displayHandle
}

// displayName is the X display the browser uses: the pool display when one is held, else the
// configured shared display. s.display itself is never written after NewSession.
func (s *Session) displayName() string {
	if d := s.getDisplay(); d != nil {
		return d.Name()
	}
	return s.display
}

func (s *Session) setDisplay(d Display) {
	s.pageMu.Lock()
	s.displayHandle = d
	s.pageMu.Unlock()
}

// NoteOperatorActivity records operator activity (control and debug actions).
func (s *Session) NoteOperatorActivity() {
	s.mu.Lock()
	s.lastOperatorAt = time.Now()
	s.mu.Unlock()
}

// NoteVNCInput records keyboard / mouse input through the live view.
func (s *Session) NoteVNCInput() {
	if d := s.getDisplay(); d != nil {
		d.NoteInput()
	}
}

func (s *Session) operatorIdleFor() time.Duration {
	s.mu.Lock()
	last := s.lastOperatorAt
	s.mu.Unlock()
	if d := s.getDisplay(); d != nil {
		if t := d.LastInputAt(); t.After(last) {
			last = t
		}
	}
	return time.Since(last)
}

// ------------------------------------------------------------------ state

func (s *Session) notifyState() {
	if s.onState == nil {
		return
	}
	snap := s.Snapshot()
	func() {
		defer func() {
			if r := recover(); r != nil {
				browserLog.Debug("on_state callback failed", "err", r)
			}
		}()
		s.onState(snap)
	}()
}

func (s *Session) emit(level, message string) { s.emitFull(level, message, nil, "") }

func (s *Session) emitStage(level, message, stage, shotID string) {
	s.emitFull(level, message, &stage, shotID)
}

func (s *Session) emitShot(level, message, shotID string) { s.emitFull(level, message, nil, shotID) }

func (s *Session) emitFull(level, message string, stage *string, shotID string) {
	lvl := level
	if !inList(lvl, []string{"info", "warn", "error", "success", "debug"}) {
		lvl = "info"
	}
	s.mu.Lock()
	stageID := s.state.currentStage
	if stage != nil {
		stageID = *stage
	}
	entry := map[string]any{"at": jsonval.NowISO(), "level": lvl, "stage": stageID, "message": message, "screenshot_id": shotID}
	s.state.log = append(s.state.log, entry)
	if len(s.state.log) > MaxLogEntries {
		s.state.log = s.state.log[len(s.state.log)-MaxLogEntries:]
	}
	s.state.updatedAt = entry["at"].(string)
	s.mu.Unlock()
	shown := stageID
	if shown == "" {
		shown = "-"
	}
	if lvl == "debug" {
		browserLog.Debug(fmt.Sprintf("[%s][%s] %s", short(s.TaskID), shown, message))
	} else {
		browserLog.Info(fmt.Sprintf("[%s][%s] %s", short(s.TaskID), shown, message))
	}
	if s.onEvent != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					browserLog.Debug("on_event callback failed", "err", r)
				}
			}()
			s.onEvent(lvl, message)
		}()
	}
	if lvl == "debug" {
		// Per-action debug lines are frequent: publish them to the live view only. A full state
		// notification persists the task (encrypted save), which is far too costly per click.
		s.notifyLive()
		return
	}
	s.notifyState()
}

// notifyLive pushes a snapshot to the live-only listener (no persistence).
func (s *Session) notifyLive() {
	if s.onLiveState == nil {
		return
	}
	snap := s.Snapshot()
	defer func() {
		if r := recover(); r != nil {
			browserLog.Debug("on_live_state callback failed", "err", r)
		}
	}()
	s.onLiveState(snap)
}

// set applies fn to the state under the lock (Python _set(**kw)).
func (s *Session) set(fn func(st *browserState)) {
	s.mu.Lock()
	fn(&s.state)
	s.state.updatedAt = jsonval.NowISO()
	s.settleOpenStagesLocked()
	s.mu.Unlock()
	s.notifyState()
}

func (s *Session) setDetail(detail string) { s.set(func(st *browserState) { st.detail = detail }) }

func (s *Session) settleOpenStagesLocked() {
	if !inList(s.state.status, SessionEndStatuses) {
		return
	}
	settleStageStates(s.state.stageStates, s.state.status, s.state.updatedAt)
}

func (s *Session) beginStage(stageID, startedISO string) {
	s.mu.Lock()
	st := s.state.stageStates[stageID]
	attempts, _ := st["attempts"].(int)
	st["status"] = "running"
	st["attempts"] = attempts + 1
	st["started_at"] = startedISO
	st["finished_at"] = nil
	st["duration_ms"] = nil
	st["blocker"] = nil
	st["last_error"] = ""
	s.state.currentStage = stageID
	s.state.status = "running"
	s.state.blocker = nil
	s.state.err = ""
	s.state.updatedAt = startedISO
	attemptNo := attempts + 1
	s.mu.Unlock()
	s.emitStage("info", fmt.Sprintf("Starting stage '%s' (attempt %d)", stageID, attemptNo), stageID, "")
}

func (s *Session) finishStageCompleted(stageID string, durationMs int, detail string) {
	now := jsonval.NowISO()
	s.mu.Lock()
	st := s.state.stageStates[stageID]
	st["status"] = "completed"
	st["finished_at"] = now
	st["duration_ms"] = durationMs
	st["blocker"] = nil
	if detail != "" {
		st["detail"] = detail
	} else if d, _ := st["detail"].(string); d == "" {
		st["detail"] = "Completed"
	}
	if !inList(stageID, s.state.completedStages) {
		s.state.completedStages = append(s.state.completedStages, stageID)
	}
	s.state.blocker = nil
	s.state.updatedAt = now
	s.mu.Unlock()
	s.emitStage("success", fmt.Sprintf("Completed stage '%s' in %dms", stageID, durationMs), stageID, "")
}

func (s *Session) markStageSkipped(stageID, detail string) {
	now := jsonval.NowISO()
	s.mu.Lock()
	st := s.state.stageStates[stageID]
	st["status"] = "skipped"
	st["finished_at"] = now
	st["blocker"] = nil
	st["detail"] = detail
	if s.state.blocker != nil && s.state.blocker["stage"] == stageID {
		s.state.blocker = nil
	}
	s.state.updatedAt = now
	s.mu.Unlock()
	s.emitStage("info", fmt.Sprintf("Skipped stage '%s': %s", stageID, detail), stageID, "")
}

func (s *Session) markStagePaused(stageID string, durationMs int, blocker map[string]any) {
	now := jsonval.NowISO()
	s.mu.Lock()
	st := s.state.stageStates[stageID]
	st["status"] = "paused"
	st["finished_at"] = now
	st["duration_ms"] = durationMs
	st["detail"] = blocker["reason"]
	st["blocker"] = copyMap(blocker)
	s.state.status = "paused"
	s.state.detail, _ = blocker["reason"].(string)
	s.state.blocker = copyMap(blocker)
	s.state.updatedAt = now
	s.mu.Unlock()
	s.notifyState()
}

func (s *Session) markStageBlocked(stageID string, durationMs int, blocker map[string]any, isError bool, errorText, sessionStatus string) {
	if sessionStatus == "" {
		sessionStatus = "awaiting_human"
	}
	now := jsonval.NowISO()
	s.mu.Lock()
	st := s.state.stageStates[stageID]
	if isError {
		st["status"] = "failed"
	} else {
		st["status"] = "awaiting_human"
	}
	st["finished_at"] = now
	st["duration_ms"] = durationMs
	st["detail"] = blocker["reason"]
	st["blocker"] = copyMap(blocker)
	if errorText != "" {
		st["last_error"] = errorText
	}
	s.state.status = sessionStatus
	s.state.detail, _ = blocker["reason"].(string)
	s.state.blocker = copyMap(blocker)
	if errorText != "" {
		s.state.err = errorText
	}
	s.state.updatedAt = now
	s.mu.Unlock()
	s.notifyState()
}

// Snapshot is BrowserState.to_dict().
func (s *Session) Snapshot() browserapi.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.toState()
}

// ------------------------------------------------------------------ external commands

// Start launches the session goroutine (no-op while it runs).
func (s *Session) Start() browserapi.State {
	s.threadMu.Lock()
	if s.started {
		select {
		case <-s.done:
			s.done = make(chan struct{})
		default:
			s.threadMu.Unlock()
			return s.Snapshot()
		}
	}
	s.stopEv.Clear()
	s.pauseEv.Clear()
	s.controlEv.Clear()
	s.mu.Lock()
	s.pending = nil
	s.state.status = "starting"
	s.state.detail = "Launching browser session"
	s.state.updatedAt = jsonval.NowISO()
	s.mu.Unlock()
	s.started = true
	done := s.done
	s.threadMu.Unlock()
	go func() {
		s.threadMu.Lock()
		s.gid = goid()
		s.threadMu.Unlock()
		defer close(done)
		s.run()
	}()
	return s.Snapshot()
}

// Pause asks the running stage to pause at its next checkpoint.
func (s *Session) Pause() browserapi.State {
	s.NoteOperatorActivity()
	s.mu.Lock()
	if inList(s.state.status, []string{"paused", "awaiting_human", "stopped", "completed", "failed", "closed"}) {
		s.mu.Unlock()
		return s.Snapshot()
	}
	s.pauseEv.Set()
	s.controlEv.Set()
	s.mu.Unlock()
	s.emit("info", "Operator requested pause")
	return s.Snapshot()
}

// Resume continues (advance=false) or skips ahead (advance=true).
func (s *Session) Resume(advance bool) browserapi.State {
	s.NoteOperatorActivity()
	s.mu.Lock()
	s.pauseEv.Clear()
	s.pending = &pendingAction{kind: "resume", advance: advance}
	s.controlEv.Set()
	s.mu.Unlock()
	desc := "retry/continue current stage"
	if advance {
		desc = "advance to next stage"
	}
	s.emit("info", fmt.Sprintf("Operator requested resume (%s)", desc))
	return s.Snapshot()
}

func (s *Session) targetStage(stageID string) (string, error) {
	target := CanonicalStage(stageID)
	if target == "" {
		target = s.state.currentStage
	}
	if target == "" {
		target = Stages[0]
	}
	if !inList(target, Stages) {
		return "", fmt.Errorf("Unknown stage: %s", target)
	}
	return target, nil
}

// RetryStage jumps to stageID ("" = current stage).
func (s *Session) RetryStage(stageID string) (browserapi.State, error) {
	s.NoteOperatorActivity()
	s.mu.Lock()
	target, err := s.targetStage(stageID)
	if err != nil {
		s.mu.Unlock()
		return browserapi.State{}, err
	}
	s.pauseEv.Clear()
	delete(s.explicitlySkipped, target)
	s.pending = &pendingAction{kind: "retry", stage: target}
	s.controlEv.Set()
	s.mu.Unlock()
	s.emit("info", fmt.Sprintf("Operator requested retry of stage '%s'", target))
	return s.Snapshot(), nil
}

// SkipStage skips stageID ("" = current stage).
func (s *Session) SkipStage(stageID string) (browserapi.State, error) {
	s.NoteOperatorActivity()
	s.mu.Lock()
	target, err := s.targetStage(stageID)
	if err != nil {
		s.mu.Unlock()
		return browserapi.State{}, err
	}
	s.pauseEv.Clear()
	s.pending = &pendingAction{kind: "skip", stage: target}
	s.controlEv.Set()
	s.mu.Unlock()
	s.emit("info", fmt.Sprintf("Operator requested skip of stage '%s'", target))
	return s.Snapshot(), nil
}

func (s *Session) joinScale() float64 {
	if s.waitScale >= 1.0 {
		return 1.0
	}
	return math.Max(0.05, s.waitScale)
}

func (s *Session) waitDone(d time.Duration) bool {
	s.threadMu.Lock()
	done := s.done
	s.threadMu.Unlock()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// Stop stops the session and makes sure its browser and display are gone. The goroutine normally
// exits within seconds; if it is stuck in a long browser call, the display is torn down: Chromium
// exits with its X server, the pending call fails and the goroutine unwinds. A goroutine that is
// still alive keeps counting against the concurrency limit (see Manager).
func (s *Session) Stop() browserapi.State {
	s.stopEv.Set()
	s.pauseEv.Clear()
	s.manualLinkEv.Set()
	s.controlEv.Set()
	if s.IsAlive() && !s.onOwnGoroutine() {
		if !s.waitDone(time.Duration(StopJoinSeconds * s.joinScale() * float64(time.Second))) {
			browserLog.Warn(fmt.Sprintf("session %s did not stop in time; killing its browser", short(s.TaskID)))
			s.forceRelease()
			s.waitDone(time.Duration(ForcedStopJoinSeconds * s.joinScale() * float64(time.Second)))
		}
	}
	s.mu.Lock()
	if !inList(s.state.status, []string{"completed", "failed", "stopped", "error"}) {
		s.state.status = "stopped"
		s.state.detail = "Stopped by operator"
	}
	s.state.updatedAt = jsonval.NowISO()
	s.settleOpenStagesLocked()
	s.mu.Unlock()
	s.notifyState()
	return s.Snapshot()
}

func (s *Session) forceRelease() {
	if d := s.getDisplay(); d != nil && s.displayPool != nil {
		s.displayPool.Release(s.TaskID, d)
	}
}

// Close is an alias of Stop.
func (s *Session) Close() browserapi.State { return s.Stop() }

// ProvideVerificationLink hands a pasted verification link to stage1_email.
func (s *Session) ProvideVerificationLink(link string) bool {
	s.NoteOperatorActivity()
	cleaned := strings.TrimSpace(link)
	if cleaned == "" {
		return false
	}
	autoWake := false
	s.mu.Lock()
	s.manualLink = cleaned
	s.manualLinkEv.Set()
	if s.state.currentStage == "stage1_email" && inList(s.state.status, []string{"awaiting_human", "paused"}) {
		s.pending = &pendingAction{kind: "resume"}
		s.controlEv.Set()
		autoWake = true
	}
	s.mu.Unlock()
	safe := SafeURL(cleaned)
	if safe == "" {
		safe = "<url>"
	}
	msg := fmt.Sprintf("Received manual verification link (%s)", safe)
	if autoWake {
		msg += "; auto-resuming stage1_email"
	}
	s.emitStage("info", msg, "stage1_email", "")
	return true
}

// callOnThread runs fn on the session goroutine (or directly when already on it).
func (s *Session) callOnThread(fn func() (any, error), timeout time.Duration) (any, error) {
	if s.onOwnGoroutine() {
		return fn()
	}
	if !s.IsAlive() {
		return nil, errNotRunning
	}
	return s.commands.Call(fn, timeout)
}

// TakeMilestoneScreenshot captures and persists a milestone screenshot from outside the session.
func (s *Session) TakeMilestoneScreenshot(label, caption string) map[string]any {
	if s.onOwnGoroutine() {
		return s.captureMilestone(label, caption, "")
	}
	if !s.IsAlive() {
		return nil
	}
	v, err := s.commands.Call(func() (any, error) { return s.captureMilestone(label, caption, ""), nil }, 15*time.Second)
	if err != nil {
		browserLog.Debug("take_milestone_screenshot failed", "err", err)
		return nil
	}
	meta, _ := v.(map[string]any)
	if meta != nil {
		s.emitStage("info", fmt.Sprintf("Captured milestone screenshot '%s' (%s)", meta["id"], label),
			meta["stage"].(string), meta["id"].(string))
	}
	return meta
}

// CaptureScreenshot takes a PNG on the session goroutine, falling back to the last saved file.
func (s *Session) CaptureScreenshot(timeout time.Duration) []byte {
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	if s.IsAlive() {
		if v, err := s.callOnThread(func() (any, error) { return s.takeScreenshotOnThread(), nil }, timeout); err == nil {
			if b, _ := v.([]byte); len(b) > 0 {
				return b
			}
		}
	}
	if s.screenshotPath != "" {
		if b, err := os.ReadFile(s.screenshotPath); err == nil {
			return b
		}
	}
	return nil
}

func (s *Session) bringToFrontOnThread() bool {
	p := s.getPage()
	if p == nil {
		return false
	}
	if err := p.BringToFront(); err != nil {
		browserLog.Debug("bring_to_front failed", "err", err)
		return false
	}
	return true
}

// BringToFront brings this session's page to the front.
func (s *Session) BringToFront() bool {
	if s.onOwnGoroutine() {
		return s.bringToFrontOnThread()
	}
	if !s.IsAlive() {
		return false
	}
	v, err := s.commands.Call(func() (any, error) { return s.bringToFrontOnThread(), nil }, 5*time.Second)
	if err != nil {
		browserLog.Debug("bring_to_front command failed", "err", err)
		return false
	}
	b, _ := v.(bool)
	return b
}

func (s *Session) setStageOutput(stageID string, output map[string]any) {
	s.mu.Lock()
	if st, ok := s.state.stageStates[stageID]; ok {
		merged := copyMap(asMap(st["output"]))
		if merged == nil {
			merged = map[string]any{}
		}
		for k, v := range output {
			merged[k] = v
		}
		st["output"] = merged
		s.state.updatedAt = jsonval.NowISO()
	}
	s.mu.Unlock()
	s.notifyState()
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (s *Session) getStageOutput(stageID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.state.stageStates[stageID]; ok {
		if m := copyMap(asMap(st["output"])); m != nil {
			return m
		}
	}
	return map[string]any{}
}

// ------------------------------------------------------------------ browser-goroutine I/O

func (s *Session) takeScreenshotOnThread() []byte {
	p := s.getPage()
	if p == nil {
		return nil
	}
	data, err := p.Screenshot(dom.ScreenshotOptions{})
	if err != nil {
		return nil
	}
	if s.screenshotPath != "" {
		_ = os.MkdirAll(filepath.Dir(s.screenshotPath), 0o755)
		if os.WriteFile(s.screenshotPath, data, 0o644) == nil {
			s.mu.Lock()
			s.state.hasScreenshot = true
			s.mu.Unlock()
		}
	}
	return data
}

// writeFileMkdir writes data to path, creating its directory first.
func writeFileMkdir(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// captureMilestone captures a numbered milestone PNG and records its metadata (nil on failure).
func (s *Session) captureMilestone(label, caption, stage string) map[string]any {
	p := s.getPage()
	if p == nil {
		return nil
	}
	data, err := p.Screenshot(dom.ScreenshotOptions{})
	if err != nil {
		browserLog.Debug(fmt.Sprintf("milestone screenshot '%s' failed: %v", label, err))
		return nil
	}
	s.mu.Lock()
	s.shotSeq++
	seq := s.shotSeq
	stageID := stage
	if stageID == "" {
		stageID = s.state.currentStage
	}
	if stageID == "" {
		stageID = "session"
	}
	s.mu.Unlock()

	filename := fmt.Sprintf("%02d_%s_%s.png", seq, stageID, safeLabel(label))
	shotID := fmt.Sprintf("shot-%02d", seq)
	takenAt := jsonval.NowISO()
	if s.screenshotsDir != "" {
		runDir := filepath.Join(s.screenshotsDir, s.TaskID, s.RunID)
		if err := writeFileMkdir(filepath.Join(runDir, filename), data); err != nil {
			browserLog.Warn(fmt.Sprintf("Failed writing milestone screenshot %s: %v", filename, err))
		}
	}
	if s.screenshotPath != "" {
		if err := writeFileMkdir(s.screenshotPath, data); err != nil {
			browserLog.Warn(fmt.Sprintf("Failed writing latest screenshot %s: %v", s.screenshotPath, err))
		}
	}
	if caption == "" {
		caption = label
	}
	meta := map[string]any{
		"id": shotID, "filename": filename, "stage": stageID, "label": label, "caption": caption,
		"taken_at": takenAt, "url": fmt.Sprintf("/api/screenshots/%s/%s/%s", s.TaskID, s.RunID, filename),
	}
	s.mu.Lock()
	s.state.screenshots = append(s.state.screenshots, copyMap(meta))
	s.state.hasScreenshot = true
	if st, ok := s.state.stageStates[stageID]; ok {
		ids, _ := st["screenshot_ids"].([]string)
		st["screenshot_ids"] = append(ids, shotID)
	}
	s.state.updatedAt = takenAt
	s.mu.Unlock()
	s.notifyState()
	return meta
}

func shotID(m map[string]any) string {
	if m == nil {
		return ""
	}
	v, _ := m["id"].(string)
	return v
}

func shotURL(m map[string]any) string {
	if m == nil {
		return ""
	}
	v, _ := m["url"].(string)
	return v
}

// ------------------------------------------------------------------ goroutine helpers

// checkControl raises stop, mid-stage retry/skip redirects and pause as control signals.
func (s *Session) checkControl() {
	if s.stopEv.IsSet() {
		panic(sessionStopped{})
	}
	s.mu.Lock()
	p := s.pending
	if p != nil && (p.kind == "retry" || p.kind == "skip") {
		s.pending = nil
		s.controlEv.Clear()
		s.mu.Unlock()
		panic(&stageRedirect{action: p.kind, target: p.stage})
	}
	s.mu.Unlock()
	if s.pauseEv.IsSet() {
		s.pauseEv.Clear()
		panic(&stageInterrupted{reason: "Paused by operator"})
	}
}

// sleepExact sleeps while serving commands and checking control signals.
func (s *Session) sleepExact(d time.Duration) {
	if d <= 0 {
		s.checkControl()
		s.commands.Serve(0)
		return
	}
	end := time.Now().Add(d)
	for {
		s.checkControl()
		remaining := time.Until(end)
		if remaining <= 0 {
			break
		}
		slice := min(150*time.Millisecond, max(10*time.Millisecond, remaining))
		s.commands.Serve(slice)
	}
}

// wait is a responsive wait with natural jitter.
func (s *Session) wait(ms int) {
	eff := ms
	if ms >= 300 && s.waitScale >= 0.5 {
		eff = human.JitterMs(ms, 0.18, 10)
	}
	s.sleepExact(time.Duration(float64(eff) * s.waitScale * float64(time.Millisecond)))
}

// scaled returns seconds scaled by max(0.05, wait_scale).
func (s *Session) scaled(seconds float64) time.Duration {
	return time.Duration(seconds * math.Max(0.05, s.waitScale) * float64(time.Second))
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

// errs collects visible error / alert text.
func (s *Session) errs(target dom.Target) []string {
	out := []string{}
	elements, err := target.Locator("[class*='error' i], [class*='invalid' i], [role='alert']").All()
	if err != nil {
		return out
	}
	seen := map[string]bool{}
	for _, el := range elements {
		if v, err := el.IsVisible(0); err != nil || !v {
			continue
		}
		txt, err := el.InnerText(1500)
		if err != nil {
			continue
		}
		txt = strings.TrimSpace(txt)
		if txt == "" {
			continue
		}
		snip := jsonval.TruncRunes(txt, 180)
		if !seen[snip] {
			seen[snip] = true
			out = append(out, snip)
			if len(out) >= 15 {
				break
			}
		}
	}
	return out
}

type typOpts struct {
	redact bool
	delay  int
	mode   string
}

// typ types value into selector like a person, falling back to fill() when typing fails or the
// field does not hold the value afterwards.
func (s *Session) typ(target dom.Target, selector, value, label string, o typOpts) bool {
	s.checkControl()
	if o.delay == 0 {
		o.delay = 80
	}
	if o.mode == "" {
		o.mode = "text"
	}
	err := try(func() {
		loc := target.Locator(selector).First()
		page := s.pageOr(target)
		if terr := try(func() {
			must(s.human.TypeText(page, loc, value, human.TypeOpts{BaseDelayMs: o.delay, Mode: o.mode}))
		}); terr != nil {
			// For strict card inputs (CyberSource), retry human click+type once before falling back
			// to fill(), since instant fill() on PAN/CVV is a strong behavioral bot signal.
			retriedOK := false
			if o.mode == "card" {
				s.human.Pause(180, 360)
				if rerr := try(func() {
					must(s.human.TypeText(page, loc, value, human.TypeOpts{BaseDelayMs: o.delay + 15, Mode: o.mode}))
				}); rerr == nil && typedValueMatches(loc, value) {
					retriedOK = true
				}
			}
			if !retriedOK {
				// A floating label or overlay over an empty input fails the click's hit test
				// (e.g. Department Name in its error state). fill() needs no pointer hit.
				s.emit("warn", fmt.Sprintf("Could not type into %s (%s); filling it directly", label, jsonval.TruncRunes(firstLine(terr.Error()), 80)))
				if s.human.Debug != nil {
					s.human.Debug("fill (click failed): " + label)
				}
				s.noteFillFallback(label)
				must(loc.Fill(value, 5_000))
			}
		}
		s.human.Pause(150, 380)
		if !typedValueMatches(loc, value) {
			if o.mode == "card" {
				s.human.Pause(180, 360)
				_ = try(func() {
					must(s.human.TypeText(page, loc, value, human.TypeOpts{BaseDelayMs: o.delay + 15, Mode: o.mode}))
				})
				s.human.Pause(150, 320)
			}
		}
		if !typedValueMatches(loc, value) {
			// Human typing goes to whatever has focus; when the click did not focus this input the
			// text lands elsewhere or is cut short. Put the value in directly.
			s.emit("warn", fmt.Sprintf("%s did not take the typed value; filling it directly", label))
			if s.human.Debug != nil {
				s.human.Debug("fill (value mismatch): " + label)
			}
			s.noteFillFallback(label)
			must(loc.Fill(value, 5_000))
			if v, err := loc.InputValue(2000); err == nil && v == "" {
				panic(fmt.Errorf("field is still empty"))
			}
		}
		suffix := ""
		if o.redact {
			suffix = " [redacted]"
		}
		s.emit("info", "Filled "+label+suffix)
	})
	if err != nil {
		s.emit("warn", fmt.Sprintf("Failed to fill %s: %s", label, jsonval.TruncRunes(err.Error(), 140)))
		return false
	}
	return true
}

func alnumLower(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if isAlnumRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// noteFillFallback records that typing fell back to fill() for a field and warns once the run has
// used fill() more than once (a frequent fallback is an obvious machine tell; see report #7).
func (s *Session) noteFillFallback(label string) {
	s.mu.Lock()
	s.fillFallbacks++
	n := s.fillFallbacks
	s.mu.Unlock()
	if n > 1 {
		s.emit("warn", fmt.Sprintf("Typing fell back to fill() %d times this run (%s); human typing may be failing", n, label))
	}
}

// typedValueMatches is true when the field holds value, ignoring spaces, dashes, brackets and
// prefixes that card and phone inputs add while formatting.
func typedValueMatches(loc dom.Locator, value string) bool {
	got, err := loc.InputValue(2000)
	if err != nil {
		return true // nothing to compare against (e.g. a non-input element)
	}
	return strings.Contains(alnumLower(got), alnumLower(value))
}

var forIDRE = regexp.MustCompile(`^[A-Za-z0-9_:.-]+$`)

// clickCheckboxLikeAPerson clicks the checkbox square when it is visible, otherwise the label
// text to the left of the label's first link, and never a link: agreement labels embed links to
// the terms, and a click on one opens the document in a new tab. Returns what it clicked
// ("box" / "label") or "" when there was nothing safe to click.
func (s *Session) clickCheckboxLikeAPerson(target dom.Target, labelLoc, box dom.Locator) string {
	page := s.pageOr(target)
	if box != nil {
		s.human.ScrollIntoView(page, box)
		if b, err := box.BoundingBox(2000); err == nil && b != nil && b.Width >= 6 && b.Height >= 6 {
			s.human.Pause(120, 300)
			if s.human.ClickPoint(page, b.X+b.Width/2, b.Y+b.Height/2, math.Min(2, b.Width/4)) == nil {
				return "box"
			}
		}
	}
	s.human.ScrollIntoView(page, labelLoc)
	lb, err := labelLoc.BoundingBox(2000)
	if err != nil || lb == nil {
		// No layout information (test doubles): a plain label click.
		if s.human.ClickLocator(page, labelLoc, human.ClickOpts{Timeout: 5000}) != nil {
			return ""
		}
		return "label"
	}
	if lb.Width < 20 {
		return ""
	}
	// First text line of the label, left part, stopping short of the first link on that line.
	y := lb.Y + math.Min(10, lb.Height/2)
	left, right := lb.X+4, lb.X+lb.Width*0.25
	links := labelLoc.Locator("a")
	if n, err := links.Count(); err == nil && n > 0 {
		if ab, err := links.First().BoundingBox(1500); err == nil && ab != nil && ab.Y <= y && ab.Y+ab.Height >= y {
			right = math.Min(right, ab.X-6)
		}
	}
	if right-left < 12 {
		return ""
	}
	s.human.Pause(120, 300)
	if s.human.ClickPoint(page, left+mrand.Float64()*(right-left), y, 1) != nil {
		return ""
	}
	return "label"
}

// labelCheckbox returns the checkbox a label wraps or points at via for=, or nil.
func labelCheckbox(target dom.Target, labelLoc dom.Locator) dom.Locator {
	inner := labelLoc.Locator("input[type='checkbox']")
	if n, err := inner.Count(); err == nil && n > 0 {
		return inner.First()
	} else if err != nil {
		return nil
	}
	forID, err := labelLoc.GetAttribute("for", 1500)
	if err != nil {
		return nil
	}
	forID = strings.TrimSpace(forID)
	if forID != "" && forIDRE.MatchString(forID) {
		box := target.Locator("[id='" + forID + "']")
		if n, err := box.Count(); err == nil && n > 0 {
			return box.First()
		}
	}
	return nil
}

// typIfChanged types only when the field does not already hold value. Retyping an unchanged value
// on a retry restarts the site's async checks and can leave Continue disabled.
func (s *Session) typIfChanged(target dom.Target, selector, value, label string, o typOpts) bool {
	loc := target.Locator(selector).First()
	if n, err := loc.Count(); err == nil && n > 0 {
		if v, err := loc.InputValue(2000); err == nil && v == value {
			suffix := ""
			if o.redact {
				suffix = " [redacted]"
			}
			s.emit("info", label+" already filled"+suffix)
			return true
		}
	}
	return s.typ(target, selector, value, label, o)
}

// tickBox checks a checkbox via its visible label, or check(force=True) as a fallback.
func (s *Session) tickBox(target dom.Target, labelSelectors []string, label string, checkboxSelector string) bool {
	s.checkControl()
	if checkboxSelector == "" {
		checkboxSelector = "input[type='checkbox']"
	}
	anyChecked := func(box dom.Locator) bool {
		cnt, err := box.Count()
		if err != nil {
			return false
		}
		for i := range cnt {
			if v, err := box.Nth(i).IsChecked(1500); err == nil && v {
				return true
			}
		}
		return false
	}
	checkboxLoc := target.Locator(checkboxSelector)
	for _, sel := range labelSelectors {
		done := false
		_ = try(func() {
			loc := target.Locator(sel).First()
			if dom.Count(loc) == 0 {
				return
			}
			own := labelCheckbox(target, loc)
			if own == nil && dom.Count(checkboxLoc) == 1 {
				own = checkboxLoc.First()
			}
			if own != nil && anyChecked(own) {
				s.emit("info", label+" already checked")
				done = true
				return
			}
			how := s.clickCheckboxLikeAPerson(target, loc, own)
			if how == "" {
				return // nothing safe to click; the native fallback below sets it
			}
			s.wait(300)
			if dom.Count(checkboxLoc) == 0 || anyChecked(checkboxLoc) {
				s.emit("info", "Checked "+label+" via "+how)
				done = true
			}
		})
		if done {
			return true
		}
	}
	result := false
	if err := try(func() {
		cnt, err := checkboxLoc.Count()
		must(err)
		if cnt == 0 {
			return
		}
		var chosen dom.Locator
		for i := cnt - 1; i >= 0; i-- {
			cand := checkboxLoc.Nth(i)
			if v, err := cand.IsChecked(1500); err == nil && !v {
				chosen = cand
				break
			}
		}
		if chosen == nil {
			chosen = checkboxLoc.Last()
		}
		s.human.ScrollIntoView(s.pageOr(target), chosen)
		must(chosen.Check(true, 5000))
		checked, _ := chosen.IsChecked(1500)
		s.emit("info", fmt.Sprintf("Checked %s via native fallback (checked=%s)", label, strconv.FormatBool(checked)))
		result = checked
	}); err != nil {
		s.emit("warn", fmt.Sprintf("Failed to check %s: %s", label, jsonval.TruncRunes(err.Error(), 140)))
	}
	return result
}
