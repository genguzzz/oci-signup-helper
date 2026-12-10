package engine

import (
	"errors"
	"fmt"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
)

// fakeBrowser is the Go port of tests/test_api_integration.py FakeBrowserManager.
type fakeBrowser struct {
	mu       sync.Mutex
	onState  browserapi.StateListener
	max      int
	calls    []string
	seeds    []int    // FingerprintSeed of each Start
	kernels  []string // BrowserKernel of each Start
	sessions map[string]*browserapi.State
	order    []string
	focused  string
	// errs injects an error into an operation ("start", "stop", "pause", "resume", "retry", "skip").
	errs map[string]error
}

func (f *fakeBrowser) injected(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.errs[op]
}

func newFakeBrowser(onState browserapi.StateListener) *fakeBrowser {
	return &fakeBrowser{onState: onState, max: 4, sessions: map[string]*browserapi.State{}, errs: map[string]error{}}
}

var fakeActive = map[string]bool{"starting": true, "running": true, "awaiting_human": true, "paused": true}

func idleState() browserapi.State {
	return browserapi.State{Status: "idle", Detail: "Browser idle", UpdatedAt: "2026-12-06T10:00:00Z",
		NovncURL: "/novnc/vnc.html?autoconnect=1", Display: ":99"}
}

func (f *fakeBrowser) emit(st *browserapi.State) browserapi.State {
	snap := *st
	if f.onState != nil {
		f.onState(snap)
	}
	return snap
}

func (f *fakeBrowser) resolve(id string) *browserapi.State {
	if id != "" {
		return f.sessions[id]
	}
	if s, ok := f.sessions[f.focused]; ok {
		return s
	}
	for _, tid := range f.order {
		if fakeActive[f.sessions[tid].Status] {
			return f.sessions[tid]
		}
	}
	if len(f.order) > 0 {
		return f.sessions[f.order[len(f.order)-1]]
	}
	return nil
}

func (f *fakeBrowser) Start(req browserapi.StartRequest) (browserapi.State, error) {
	if err := f.injected("start"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	other := 0
	for tid, s := range f.sessions {
		if tid != req.TaskID && fakeActive[s.Status] {
			other++
		}
	}
	if other >= f.max {
		f.mu.Unlock()
		return browserapi.State{}, browserapi.NewSlotError(fmt.Sprintf("maximum concurrent browser sessions (%d) reached", f.max))
	}
	f.calls = append(f.calls, "start:"+req.TaskID+":"+req.StartStage)
	f.seeds = append(f.seeds, req.FingerprintSeed)
	f.kernels = append(f.kernels, req.BrowserKernel)
	stage := req.StartStage
	if stage == "" {
		stage = "stage1_basic"
	}
	st := idleState()
	st.TaskID, st.RunID, st.Status = req.TaskID, req.RunID, "running"
	st.Detail, st.CurrentStage = "Running "+stage, stage
	st.StageStates = map[string]map[string]any{stage: {"id": stage, "status": "running", "attempts": 1.0}}
	st.ProxyURL = req.ProxyURL
	st.Log = []map[string]any{{"level": "info", "stage": stage, "message": "Started stage " + stage}}
	if _, ok := f.sessions[req.TaskID]; !ok {
		f.order = append(f.order, req.TaskID)
	}
	f.sessions[req.TaskID] = &st
	f.focused = req.TaskID
	f.mu.Unlock()
	return f.emit(&st), nil
}

func (f *fakeBrowser) Stop(taskID string) (browserapi.State, error) {
	if err := f.injected("stop"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	var targets []*browserapi.State
	if taskID != "" {
		if s, ok := f.sessions[taskID]; ok {
			targets = append(targets, s)
		}
	} else {
		for _, tid := range f.order {
			targets = append(targets, f.sessions[tid])
		}
	}
	f.calls = append(f.calls, "stop:"+taskID)
	for _, s := range targets {
		s.Status, s.Detail = "stopped", "Stopped by operator"
	}
	f.mu.Unlock()
	for _, s := range targets {
		f.emit(s)
	}
	return f.Snapshot(taskID), nil
}

func (f *fakeBrowser) Pause(taskID string) (browserapi.State, error) {
	if err := f.injected("pause"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	s := f.resolve(taskID)
	if s == nil {
		f.mu.Unlock()
		return f.Snapshot(taskID), nil
	}
	s.Status, s.Detail = "paused", "Paused by operator"
	s.Blocker = map[string]any{"stage": s.CurrentStage, "reason": "Paused by operator"}
	f.mu.Unlock()
	return f.emit(s), nil
}

func (f *fakeBrowser) Resume(taskID string, advance bool) (browserapi.State, error) {
	if err := f.injected("resume"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	s := f.resolve(taskID)
	if s == nil {
		f.mu.Unlock()
		return f.Snapshot(taskID), nil
	}
	f.calls = append(f.calls, fmt.Sprintf("resume:%s:%v", s.TaskID, advance))
	s.Status, s.Blocker, s.Detail = "running", nil, "Resumed"
	f.mu.Unlock()
	return f.emit(s), nil
}

func (f *fakeBrowser) RetryStage(taskID, stageID string) (browserapi.State, error) {
	if err := f.injected("retry"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	s := f.resolve(taskID)
	if s == nil {
		f.mu.Unlock()
		return f.Snapshot(taskID), nil
	}
	target := stageID
	if target == "" {
		target = s.CurrentStage
	}
	f.calls = append(f.calls, "retry:"+target)
	s.CurrentStage, s.Status, s.Blocker, s.Detail = target, "running", nil, "Retrying "+target
	f.mu.Unlock()
	return f.emit(s), nil
}

func (f *fakeBrowser) SkipStage(taskID, stageID string) (browserapi.State, error) {
	if err := f.injected("skip"); err != nil {
		return browserapi.State{}, err
	}
	f.mu.Lock()
	s := f.resolve(taskID)
	if s == nil {
		f.mu.Unlock()
		return f.Snapshot(taskID), nil
	}
	target := stageID
	if target == "" {
		target = s.CurrentStage
	}
	s.CompletedStages = append(s.CompletedStages, target)
	s.Status = "running"
	f.mu.Unlock()
	return f.emit(s), nil
}

func (f *fakeBrowser) Focus(taskID string) (browserapi.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[taskID]
	if !ok {
		return browserapi.State{}, errors.New("browser session not found: " + taskID)
	}
	f.focused = taskID
	return *s, nil
}

func (f *fakeBrowser) ProvideVerificationLink(taskID, url string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "open_link:"+taskID)
	return f.resolve(taskID) != nil
}

func (f *fakeBrowser) InspectLive(string) (map[string]any, error) { return map[string]any{}, nil }
func (f *fakeBrowser) DebugAction(string, map[string]any) (map[string]any, error) {
	return map[string]any{}, nil
}

func (f *fakeBrowser) TakeMilestoneScreenshot(taskID, label, caption string) (map[string]any, error) {
	f.mu.Lock()
	s := f.resolve(taskID)
	if s == nil {
		f.mu.Unlock()
		return nil, nil
	}
	fname := fmt.Sprintf("01_%s_%s.png", s.CurrentStage, label)
	meta := map[string]any{"id": "shot-01", "filename": fname, "stage": s.CurrentStage, "label": label,
		"caption": caption, "url": fmt.Sprintf("/api/screenshots/%s/%s/%s", s.TaskID, s.RunID, fname)}
	s.Screenshots = append(s.Screenshots, meta)
	s.HasScreenshot = true
	f.mu.Unlock()
	f.emit(s)
	return meta, nil
}

func (f *fakeBrowser) ScreenshotBytes(string) []byte { return nil }

func (f *fakeBrowser) Snapshot(taskID string) browserapi.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	if taskID != "" {
		if s, ok := f.sessions[taskID]; ok {
			return *s
		}
		return idleState()
	}
	if s := f.resolve(""); s != nil {
		return *s
	}
	return idleState()
}

func (f *fakeBrowser) SessionsSnapshot() []browserapi.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []browserapi.State
	for _, tid := range f.order {
		out = append(out, *f.sessions[tid])
	}
	return out
}

func (f *fakeBrowser) ActiveTaskIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, tid := range f.order {
		if fakeActive[f.sessions[tid].Status] {
			out = append(out, tid)
		}
	}
	return out
}

func (f *fakeBrowser) ActiveCount() int   { return len(f.ActiveTaskIDs()) }
func (f *fakeBrowser) MaxConcurrent() int { return f.max }
func (f *fakeBrowser) CanStartMore() bool { return f.ActiveCount() < f.max }
func (f *fakeBrowser) HasSession(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	return ok && s.Status != "idle" && s.Status != "closed" && s.Status != "stopped"
}
func (f *fakeBrowser) VNCDisplay(string) (string, int, bool) { return "", 0, false }
func (f *fakeBrowser) Shutdown()                             {}

var _ browserapi.Manager = (*fakeBrowser)(nil)
