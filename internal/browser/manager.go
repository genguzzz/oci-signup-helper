package browser

// Port of backend/browser_manager.py: up to MaxConcurrent live browser sessions, each with its
// own proxy, display and goroutine, plus single-session accessors that follow the focused one.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

const (
	MaxTrackedSessions   = 20
	MaxSessionsSnapshot  = 10
	NovncTaskPlaceholder = "{task}"
)

var managerLog = captcha.NamedLogger("backend.browser_manager")

// ErrSessionNotFound is focus()'s KeyError.
var ErrSessionNotFound = errors.New("browser session not found")

// ManagerOptions are BrowserManager's keyword arguments.
type ManagerOptions struct {
	ProxyURL       string
	NovncURL       string // may contain {task}
	Display        string
	Headless       bool
	BrowserKernel  string
	DataDir        string
	ScreenshotsDir string
	OnEvent        func(level, message string)
	OnState        browserapi.StateListener
	Bridge         CaptchaBridge
	Solver         CaptchaSolver
	Mail           browserapi.MailLocator
	Launcher       Launcher // nil = PlaywrightLauncher
	WaitScale      float64
	MaxConcurrent  int
	DisplayPool    DisplayPool
	// OperatorIdleSeconds releases a waiting session nobody touches (0 = never).
	OperatorIdleSeconds int
	KeepAliveSeconds    int

	CountryDefaults   func(country string) (locale, timezone string)
	RegionSearchQuery func(region string) string
	ProbeExitIP       func(proxyURL string, timeoutSeconds int) map[string]any

	// OnLiveState publishes live-only snapshots (debug lines) without persisting them.
	OnLiveState browserapi.StateListener
}

// DefaultManagerOptions returns the Python defaults.
func DefaultManagerOptions() ManagerOptions {
	return ManagerOptions{Display: ":99", BrowserKernel: "cloakbrowser", WaitScale: 1.0, MaxConcurrent: 4,
		OperatorIdleSeconds: 1800, KeepAliveSeconds: 900}
}

// managed is what slot accounting needs from a session (tests insert stubs).
type managed interface {
	id() string
	status() string
	updatedAt() string
	alive() bool
	stopRequested() bool
	stop() browserapi.State
	snapshot() browserapi.State
}

func (s *Session) id() string                 { return s.TaskID }
func (s *Session) status() string             { return s.Status() }
func (s *Session) updatedAt() string          { return s.UpdatedAt() }
func (s *Session) alive() bool                { return s.IsAlive() }
func (s *Session) stopRequested() bool        { return s.StopRequested() }
func (s *Session) stop() browserapi.State     { return s.Stop() }
func (s *Session) snapshot() browserapi.State { return s.Snapshot() }

// Manager is BrowserManager.
type Manager struct {
	opts          ManagerOptions
	maxConcurrent int

	mu      sync.Mutex
	order   []string
	byID    map[string]managed
	focused string
}

var (
	_ browserapi.Manager           = (*Manager)(nil)
	_ browserapi.ManagerExtras     = (*Manager)(nil)
	_ browserapi.VNCSocketProvider = (*Manager)(nil)
)

// NewManager builds a manager. Start from DefaultManagerOptions(): KeepAliveSeconds and
// OperatorIdleSeconds are taken literally (0 = no keep-alive / never release), as in Python.
func NewManager(o ManagerOptions) *Manager {
	// A zero WaitScale would skip every human pause and wait; only tests want tiny scales, so the
	// zero value means the production default (1.0).
	if o.WaitScale <= 0 {
		o.WaitScale = 1.0
	}
	if o.BrowserKernel == "" {
		o.BrowserKernel = "cloakbrowser"
	}
	return &Manager{opts: o, maxConcurrent: max(1, o.MaxConcurrent), byID: map[string]managed{}}
}

func isActive(s managed) bool { return inList(s.status(), ActiveStatuses) }

func (m *Manager) sessionsLocked() []managed {
	out := make([]managed, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.byID[id])
	}
	return out
}

func (m *Manager) removeLocked(id string) managed {
	s, ok := m.byID[id]
	if !ok {
		return nil
	}
	delete(m.byID, id)
	m.order = slices.DeleteFunc(m.order, func(x string) bool { return x == id })
	return s
}

// current is the focused session, else the most recent active one, else the last one.
func (m *Manager) current() managed {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.byID[m.focused]; ok && m.focused != "" {
		return s
	}
	all := m.sessionsLocked()
	for i := len(all) - 1; i >= 0; i-- {
		if isActive(all[i]) {
			return all[i]
		}
	}
	if len(all) > 0 {
		return all[len(all)-1]
	}
	return nil
}

// ActiveTaskIDs lists task ids of active sessions in insertion order.
func (m *Manager) ActiveTaskIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []string{}
	for _, s := range m.sessionsLocked() {
		if isActive(s) {
			out = append(out, s.id())
		}
	}
	return out
}

func (m *Manager) ActiveCount() int   { return len(m.ActiveTaskIDs()) }
func (m *Manager) Active() bool       { return m.ActiveCount() > 0 }
func (m *Manager) MaxConcurrent() int { return m.maxConcurrent }
func (m *Manager) CanStartMore() bool { return m.ActiveCount() < m.maxConcurrent }

// ActiveTaskID is the focused active session, else the first active one.
func (m *Manager) ActiveTaskID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.byID[m.focused]; ok && m.focused != "" && isActive(s) {
		return m.focused
	}
	for _, s := range m.sessionsLocked() {
		if isActive(s) {
			return s.id()
		}
	}
	return ""
}

// HasSession reports an active session, or one whose goroutine is still alive.
func (m *Manager) HasSession(taskID string) bool {
	if taskID == "" {
		return false
	}
	m.mu.Lock()
	s, ok := m.byID[taskID]
	m.mu.Unlock()
	if !ok {
		return false
	}
	return isActive(s) || s.alive()
}

func (m *Manager) idleSnapshot() browserapi.State {
	novnc := m.opts.NovncURL
	if strings.Contains(novnc, NovncTaskPlaceholder) {
		novnc = ""
	}
	return browserapi.State{
		Status: "idle", Detail: "Browser idle", CompletedStages: []string{}, StageStates: MakeInitialStageStates(),
		NetworkErrors: []map[string]any{}, Screenshots: []map[string]any{}, Log: []map[string]any{},
		NovncURL: novnc, Display: m.opts.Display, ProxyURL: m.opts.ProxyURL, BrowserKernel: m.opts.BrowserKernel,
		FilledFields: []string{},
	}
}

func (m *Manager) resolve(taskID string) *Session {
	var s managed
	if taskID != "" {
		m.mu.Lock()
		s = m.byID[taskID]
		m.mu.Unlock()
	} else {
		m.mu.Lock()
		if f, ok := m.byID[m.focused]; ok && m.focused != "" {
			s = f
		} else {
			all := m.sessionsLocked()
			for _, x := range all {
				if isActive(x) {
					s = x
					break
				}
			}
			if s == nil && len(all) > 0 {
				s = all[len(all)-1]
			}
		}
		m.mu.Unlock()
	}
	sess, _ := s.(*Session)
	return sess
}

// holdsSlot: working sessions, plus stopped ones whose goroutine has not exited yet.
func holdsSlot(s managed) bool { return isActive(s) || (s.stopRequested() && s.alive()) }

func (m *Manager) maxErr() error {
	return browserapi.NewSlotError(fmt.Sprintf("maximum concurrent browser sessions (%d) reached", m.maxConcurrent))
}

// reserveSlot makes room for taskID by closing idle kept-alive browsers (oldest first).
func (m *Manager) reserveSlot(taskID string) error {
	m.mu.Lock()
	held := 0
	var lingering []managed
	for _, s := range m.sessionsLocked() {
		if s.id() == taskID {
			continue
		}
		if holdsSlot(s) {
			held++
		} else if s.alive() {
			lingering = append(lingering, s)
		}
	}
	if held >= m.maxConcurrent {
		m.mu.Unlock()
		return m.maxErr()
	}
	sort.SliceStable(lingering, func(i, j int) bool { return lingering[i].updatedAt() < lingering[j].updatedAt() })
	excess := held + len(lingering) + 1 - m.maxConcurrent
	m.mu.Unlock()
	for i := 0; i < excess && i < len(lingering); i++ {
		managerLog.Info(fmt.Sprintf("closing kept-alive browser of task %s to free a slot", short(lingering[i].id())))
		lingering[i].stop()
	}
	return nil
}

func (m *Manager) pruneLocked() {
	if len(m.byID) <= MaxTrackedSessions {
		return
	}
	for _, s := range m.sessionsLocked() {
		if len(m.byID) <= MaxTrackedSessions {
			break
		}
		if s.id() != m.focused && !isActive(s) && !s.alive() {
			m.removeLocked(s.id())
		}
	}
}

// Start starts one browser session.
func (m *Manager) Start(req browserapi.StartRequest) (browserapi.State, error) {
	if err := m.reserveSlot(req.TaskID); err != nil {
		return browserapi.State{}, err
	}
	m.mu.Lock()
	old := m.removeLocked(req.TaskID)
	m.mu.Unlock()
	if old != nil {
		managerLog.Info(fmt.Sprintf("Closing previous browser session for task %s before restarting it", short(old.id())))
		old.stop()
	}
	proxy := req.ProxyURL
	if req.UseDefaultProxy {
		proxy = m.opts.ProxyURL
	}
	ssPath := ""
	if m.opts.ScreenshotsDir != "" {
		ssPath = filepath.Join(m.opts.ScreenshotsDir, req.TaskID+".png")
	}
	kernel := strings.ToLower(strings.TrimSpace(req.BrowserKernel))
	if kernel == "" {
		kernel = m.opts.BrowserKernel
	}
	cfg := SessionConfig{
		TaskID: req.TaskID, Profile: req.Profile, Card: req.Card, Options: req.Options, ProxyURL: proxy,
		NovncURL: strings.ReplaceAll(m.opts.NovncURL, NovncTaskPlaceholder, req.TaskID), Display: m.opts.Display,
		Headless: m.opts.Headless, BrowserKernel: kernel, DataDir: m.opts.DataDir,
		ScreenshotPath: ssPath, ScreenshotsDir: m.opts.ScreenshotsDir, StartStage: req.StartStage, RunID: req.RunID,
		FingerprintSeed: req.FingerprintSeed,
		OnEvent:         m.opts.OnEvent, OnState: m.opts.OnState, Bridge: m.opts.Bridge, Solver: m.opts.Solver, Mail: m.opts.Mail,
		KeepAliveSeconds: m.opts.KeepAliveSeconds, Launcher: m.opts.Launcher, WaitScale: m.opts.WaitScale,
		DisplayPool: m.opts.DisplayPool, OperatorIdleSeconds: m.opts.OperatorIdleSeconds,
		CountryDefaults: m.opts.CountryDefaults, RegionSearchQuery: m.opts.RegionSearchQuery, ProbeExitIP: m.opts.ProbeExitIP,
		OnLiveState: m.opts.OnLiveState,
	}
	sess, err := NewSession(cfg)
	if err != nil {
		return browserapi.State{}, err
	}
	m.mu.Lock()
	held := 0
	for _, s := range m.sessionsLocked() {
		if s.id() != req.TaskID && holdsSlot(s) {
			held++
		}
	}
	if held >= m.maxConcurrent {
		m.mu.Unlock()
		return browserapi.State{}, m.maxErr()
	}
	if _, exists := m.byID[req.TaskID]; exists {
		// Another start for the same task registered while this one was being built.
		m.mu.Unlock()
		return browserapi.State{}, browserapi.NewSlotError("this task already has a browser session")
	}
	m.byID[req.TaskID] = sess
	m.order = append(m.order, req.TaskID)
	m.focused = req.TaskID
	m.pruneLocked()
	m.mu.Unlock()
	return sess.Start(), nil
}

// VNCDisplay returns taskID's X display. VNC is served on a unix socket, never a TCP port, so the
// port is always 0; use VNCSocket for the socket path.
func (m *Manager) VNCDisplay(taskID string) (string, int, bool) {
	if m.opts.DisplayPool == nil || taskID == "" {
		return "", 0, false
	}
	d := m.opts.DisplayPool.EnsureVNC(taskID)
	if d == nil {
		return "", 0, false
	}
	return d.Name(), 0, true
}

// VNCSocket is browserapi.VNCSocketProvider: taskID's live display for the noVNC bridge
// (restarting a dead x11vnc), or nil when there is none. NoteInput records live-view input,
// which keeps a waiting session from being released as idle.
func (m *Manager) VNCSocket(taskID string) (*browserapi.LiveVNC, error) {
	if m.opts.DisplayPool == nil || taskID == "" {
		return nil, nil
	}
	d := m.opts.DisplayPool.EnsureVNC(taskID)
	if d == nil {
		return nil, nil
	}
	return &browserapi.LiveVNC{Socket: d.VNCSocket(), NoteInput: d.NoteInput}, nil
}

// HasDisplayPool reports per-session displays.
func (m *Manager) HasDisplayPool() bool { return m.opts.DisplayPool != nil }

// Shutdown stops every session and releases every display.
func (m *Manager) Shutdown() {
	_, _ = m.Stop("")
	if m.opts.DisplayPool != nil {
		m.opts.DisplayPool.CloseAll()
	}
}

// OwnsCurrentGoroutine is true when called from one of the sessions' goroutines.
func (m *Manager) OwnsCurrentGoroutine() bool {
	m.mu.Lock()
	all := m.sessionsLocked()
	m.mu.Unlock()
	for _, s := range all {
		if sess, ok := s.(*Session); ok && sess.OwnsCurrentGoroutine() {
			return true
		}
	}
	return false
}

// Focus makes taskID the default session and brings its window to the front.
//
// Raising the window runs on the session goroutine, which only serves commands between
// browser steps (not while it acquires the display or launches the browser), so it can
// take seconds. It is fire-and-forget: the panel must not wait on it to open the live view.
// Before the page exists there is no window to raise.
func (m *Manager) Focus(taskID string) (browserapi.State, error) {
	m.mu.Lock()
	s, ok := m.byID[taskID]
	if !ok {
		m.mu.Unlock()
		return browserapi.State{}, fmt.Errorf("%w: %s", ErrSessionNotFound, taskID)
	}
	m.focused = taskID
	m.mu.Unlock()
	if sess, ok := s.(*Session); ok && sess.IsAlive() && sess.getPage() != nil {
		go sess.BringToFront()
	}
	return s.snapshot(), nil
}

func (m *Manager) Pause(taskID string) (browserapi.State, error) {
	if s := m.resolve(taskID); s != nil {
		return s.Pause(), nil
	}
	return m.Snapshot(taskID), nil
}

func (m *Manager) Resume(taskID string, advance bool) (browserapi.State, error) {
	if s := m.resolve(taskID); s != nil {
		return s.Resume(advance), nil
	}
	return m.Snapshot(taskID), nil
}

func (m *Manager) RetryStage(taskID, stageID string) (browserapi.State, error) {
	if s := m.resolve(taskID); s != nil {
		return s.RetryStage(stageID)
	}
	return m.Snapshot(taskID), nil
}

func (m *Manager) SkipStage(taskID, stageID string) (browserapi.State, error) {
	if s := m.resolve(taskID); s != nil {
		return s.SkipStage(stageID)
	}
	return m.Snapshot(taskID), nil
}

// TakeMilestoneScreenshot returns (nil, nil) when there is no session or the capture failed.
func (m *Manager) TakeMilestoneScreenshot(taskID, label, caption string) (map[string]any, error) {
	s := m.resolve(taskID)
	if s == nil {
		return nil, nil
	}
	if label == "" {
		label = "manual"
	}
	return s.TakeMilestoneScreenshot(label, caption), nil
}

func (m *Manager) ProvideVerificationLink(taskID, link string) bool {
	if s := m.resolve(taskID); s != nil {
		return s.ProvideVerificationLink(link)
	}
	return false
}

func (m *Manager) InspectLive(taskID string) (map[string]any, error) {
	s := m.resolve(taskID)
	if s == nil {
		return map[string]any{"task_id": taskID, "status": "idle", "page_open": false, "stage_outputs": map[string]any{}, "frames": []any{}}, nil
	}
	return s.InspectLive(0)
}

func (m *Manager) DebugAction(taskID string, payload map[string]any) (map[string]any, error) {
	s := m.resolve(taskID)
	if s == nil {
		return nil, errors.New("No active browser session to debug")
	}
	return s.DebugAction(payload, 0)
}

// Stop stops taskID's session, or every session when taskID is "".
func (m *Manager) Stop(taskID string) (browserapi.State, error) {
	if taskID != "" {
		m.mu.Lock()
		s, ok := m.byID[taskID]
		m.mu.Unlock()
		if !ok {
			return m.Snapshot(taskID), nil
		}
		snap := s.stop()
		m.mu.Lock()
		if m.focused == taskID {
			for _, x := range m.sessionsLocked() {
				if x.id() != taskID && isActive(x) {
					m.focused = x.id()
					break
				}
			}
		}
		m.mu.Unlock()
		return snap, nil
	}
	m.mu.Lock()
	all := m.sessionsLocked()
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func() { defer wg.Done(); s.stop() }()
	}
	wg.Wait()
	return m.Snapshot(""), nil
}

// ScreenshotBytes returns a live PNG of taskID's page, else its last saved screenshot.
func (m *Manager) ScreenshotBytes(taskID string) []byte {
	s := m.resolve(taskID)
	if s != nil && (taskID == "" || s.TaskID == taskID) {
		if data := s.CaptureScreenshot(0); len(data) > 0 {
			return data
		}
	}
	tid := taskID
	if tid == "" && s != nil {
		tid = s.TaskID
	}
	if tid != "" && m.opts.ScreenshotsDir != "" {
		if b, err := os.ReadFile(filepath.Join(m.opts.ScreenshotsDir, tid+".png")); err == nil {
			return b
		}
	}
	return nil
}

// Snapshot returns taskID's state (focused session for ""), or the idle snapshot.
func (m *Manager) Snapshot(taskID string) browserapi.State {
	if taskID != "" {
		m.mu.Lock()
		s, ok := m.byID[taskID]
		m.mu.Unlock()
		if ok {
			return s.snapshot()
		}
		return m.idleSnapshot()
	}
	if s := m.current(); s != nil {
		return s.snapshot()
	}
	return m.idleSnapshot()
}

// SessionsSnapshot returns all tracked sessions: active first (focused first, then newest),
// then recently finished, capped at MaxSessionsSnapshot. Each carries Extra["focused"].
func (m *Manager) SessionsSnapshot() []browserapi.State {
	m.mu.Lock()
	all := m.sessionsLocked()
	focused := m.focused
	m.mu.Unlock()
	var active, inactive []browserapi.State
	for _, s := range all {
		snap := s.snapshot()
		if snap.Extra == nil {
			snap.Extra = map[string]any{}
		}
		snap.Extra["focused"] = s.id() == focused
		if inList(snap.Status, ActiveStatuses) {
			active = append(active, snap)
		} else {
			inactive = append(inactive, snap)
		}
	}
	isFocused := func(s browserapi.State) bool { b, _ := s.Extra["focused"].(bool); return b }
	sort.SliceStable(active, func(i, j int) bool { return active[i].UpdatedAt > active[j].UpdatedAt })
	sort.SliceStable(active, func(i, j int) bool { return isFocused(active[i]) && !isFocused(active[j]) })
	sort.SliceStable(inactive, func(i, j int) bool { return inactive[i].UpdatedAt > inactive[j].UpdatedAt })
	out := append(active, inactive...)
	if len(out) > MaxSessionsSnapshot {
		out = out[:MaxSessionsSnapshot]
	}
	if out == nil {
		out = []browserapi.State{}
	}
	return out
}

// Session returns taskID's session (nil if unknown).
func (m *Manager) Session(taskID string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, _ := m.byID[taskID].(*Session)
	return s
}
