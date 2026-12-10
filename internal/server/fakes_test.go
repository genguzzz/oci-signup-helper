package server

import (
	"errors"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
)

type M = map[string]any

// fakeEngine implements Engine with canned results; errs injects an error per method name.
type fakeEngine struct {
	mu     sync.Mutex
	calls  []string
	args   map[string][]any
	errs   map[string]error
	bus    *engine.EventBus
	pool   bool
	runner bool
	hub    bool
	solver browserapi.SolverSettings
	panic  string
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{args: map[string][]any{}, errs: map[string]error{}, bus: engine.NewEventBus(), pool: true, runner: true, hub: true}
}

func (f *fakeEngine) rec(name string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	f.args[name] = args
	if f.panic == name {
		panic("boom")
	}
	return f.errs[name]
}

func (f *fakeEngine) argsOf(name string) []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.args[name]
}

func (f *fakeEngine) m(name string, args ...any) (map[string]any, error) {
	if err := f.rec(name, args...); err != nil {
		return nil, err
	}
	return M{"method": name}, nil
}

func (f *fakeEngine) l(name string, args ...any) ([]map[string]any, error) {
	if err := f.rec(name, args...); err != nil {
		return nil, err
	}
	return []map[string]any{{"method": name}}, nil
}

func (f *fakeEngine) BootstrapSnapshot() (map[string]any, error) {
	if err := f.rec("BootstrapSnapshot"); err != nil {
		return nil, err
	}
	return M{"tasks": []any{}, "sessions": []any{M{"task_id": "t1"}}}, nil
}
func (f *fakeEngine) Events() ([]map[string]any, error) { return f.l("Events") }
func (f *fakeEngine) SystemStatus() (map[string]any, error) {
	return f.m("SystemStatus")
}
func (f *fakeEngine) TrimCache() (map[string]any, error) {
	if err := f.rec("TrimCache"); err != nil {
		return nil, err
	}
	return M{"files": 0, "bytes": 0, "seconds": 0.0, "freed": 0}, nil
}
func (f *fakeEngine) SetSchedulerEnabled(enabled bool) (map[string]any, error) {
	if err := f.rec("SetSchedulerEnabled", enabled); err != nil {
		return nil, err
	}
	return M{"enabled": enabled}, nil
}
func (f *fakeEngine) ListTasks() ([]map[string]any, error) { return f.l("ListTasks") }
func (f *fakeEngine) GetTask(id string) (map[string]any, error) {
	return f.m("GetTask", id)
}
func (f *fakeEngine) GetTaskRuns(id string) ([]map[string]any, error) {
	return nil, f.rec("GetTaskRuns", id)
}
func (f *fakeEngine) GetTaskRun(id, run string) (map[string]any, error) {
	return f.m("GetTaskRun", id, run)
}
func (f *fakeEngine) ListRunHistory() ([]map[string]any, error) { return f.l("ListRunHistory") }
func (f *fakeEngine) CreateTask(p map[string]any) (map[string]any, error) {
	return f.m("CreateTask", p)
}
func (f *fakeEngine) UpdateTask(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdateTask", id, p)
}
func (f *fakeEngine) DeleteTask(id string) error { return f.rec("DeleteTask", id) }
func (f *fakeEngine) StartTask(id, stage, trigger string) (map[string]any, error) {
	return f.m("StartTask", id, stage, trigger)
}
func (f *fakeEngine) StopTask(id string) (map[string]any, error)  { return f.m("StopTask", id) }
func (f *fakeEngine) PauseTask(id string) (map[string]any, error) { return f.m("PauseTask", id) }
func (f *fakeEngine) ResumeTask(id string, adv bool) (map[string]any, error) {
	return f.m("ResumeTask", id, adv)
}
func (f *fakeEngine) RetryTaskStage(id, st string) (map[string]any, error) {
	return f.m("RetryTaskStage", id, st)
}
func (f *fakeEngine) SkipTaskStage(id, st string) (map[string]any, error) {
	return f.m("SkipTaskStage", id, st)
}
func (f *fakeEngine) CaptureTaskScreenshot(id, label, caption string) (map[string]any, error) {
	return f.m("CaptureTaskScreenshot", id, label, caption)
}
func (f *fakeEngine) UpdateTaskSchedule(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdateTaskSchedule", id, p)
}
func (f *fakeEngine) TaskToPreset(id, name, desc string, extract bool) (map[string]any, error) {
	return f.m("TaskToPreset", id, name, desc, extract)
}
func (f *fakeEngine) CloneTask(id string) (map[string]any, error) { return f.m("CloneTask", id) }
func (f *fakeEngine) OpenTaskLink(id, url string) (map[string]any, error) {
	return f.m("OpenTaskLink", id, url)
}
func (f *fakeEngine) CheckEmailArrival(id string) (map[string]any, error) {
	return f.m("CheckEmailArrival", id)
}
func (f *fakeEngine) FocusBrowserSession(id string) (map[string]any, error) {
	return f.m("FocusBrowserSession", id)
}
func (f *fakeEngine) PurgeAll(c, r bool) (map[string]any, error)  { return f.m("PurgeAll", c, r) }
func (f *fakeEngine) ListPresets() ([]map[string]any, error)      { return f.l("ListPresets") }
func (f *fakeEngine) GetPreset(id string) (map[string]any, error) { return f.m("GetPreset", id) }
func (f *fakeEngine) CreatePreset(p map[string]any) (map[string]any, error) {
	return f.m("CreatePreset", p)
}
func (f *fakeEngine) UpdatePreset(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdatePreset", id, p)
}
func (f *fakeEngine) DeletePreset(id string) error                  { return f.rec("DeletePreset", id) }
func (f *fakeEngine) ClonePreset(id string) (map[string]any, error) { return f.m("ClonePreset", id) }
func (f *fakeEngine) CreateTaskFromPreset(id string, o map[string]any) (map[string]any, error) {
	return f.m("CreateTaskFromPreset", id, o)
}
func (f *fakeEngine) ListAddresses() ([]map[string]any, error) { return f.l("ListAddresses") }
func (f *fakeEngine) AddAddress(p map[string]any) (map[string]any, error) {
	return f.m("AddAddress", p)
}
func (f *fakeEngine) UpdateAddress(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdateAddress", id, p)
}
func (f *fakeEngine) DeleteAddress(id string) error         { return f.rec("DeleteAddress", id) }
func (f *fakeEngine) ListPhones() ([]map[string]any, error) { return f.l("ListPhones") }
func (f *fakeEngine) AddPhone(p map[string]any) (map[string]any, error) {
	return f.m("AddPhone", p)
}
func (f *fakeEngine) UpdatePhone(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdatePhone", id, p)
}
func (f *fakeEngine) DeletePhone(id string) error           { return f.rec("DeletePhone", id) }
func (f *fakeEngine) ListEmails() ([]map[string]any, error) { return f.l("ListEmails") }
func (f *fakeEngine) AddEmail(p map[string]any) (map[string]any, error) {
	return f.m("AddEmail", p)
}
func (f *fakeEngine) UpdateEmail(id string, p map[string]any) (map[string]any, error) {
	return f.m("UpdateEmail", id, p)
}
func (f *fakeEngine) DeleteEmail(id string) error { return f.rec("DeleteEmail", id) }
func (f *fakeEngine) CheckEmailResource(id string) (map[string]any, error) {
	if err := f.rec("CheckEmailResource", id); err != nil {
		return nil, err
	}
	return M{"email": M{"id": id}, "result": M{"found": false}}, nil
}
func (f *fakeEngine) ListProxies() ([]map[string]any, error) { return f.l("ListProxies") }
func (f *fakeEngine) AddProxy(p map[string]any) (map[string]any, error) {
	return f.m("AddProxy", p)
}
func (f *fakeEngine) DeleteProxy(id string) error { return f.rec("DeleteProxy", id) }
func (f *fakeEngine) TestProxy(url string) (map[string]any, error) {
	return f.m("TestProxy", url)
}
func (f *fakeEngine) CardsListCards() ([]map[string]any, error) {
	if err := f.rec("CardsListCards"); err != nil {
		return nil, err
	}
	return []map[string]any{{"id": "c1", "brand": "visa", "last4": "1111"}}, nil
}
func (f *fakeEngine) CardsAddCard(p map[string]any) (map[string]any, error) {
	if err := f.rec("CardsAddCard", p); err != nil {
		return nil, err
	}
	return M{"id": "c1", "brand": "visa", "last4": "1111"}, nil
}
func (f *fakeEngine) CardsUpdateCard(id string, p map[string]any) (map[string]any, error) {
	return f.m("CardsUpdateCard", id, p)
}
func (f *fakeEngine) CardsDeleteCard(id string) error { return f.rec("CardsDeleteCard", id) }
func (f *fakeEngine) CardsImportText(t string) (map[string]any, error) {
	if err := f.rec("CardsImportText", t); err != nil {
		return nil, err
	}
	return M{"added": 1, "skipped": 0}, nil
}
func (f *fakeEngine) HasProxyPool() bool                    { return f.pool }
func (f *fakeEngine) PoolSnapshot() (map[string]any, error) { return f.m("PoolSnapshot") }
func (f *fakeEngine) PoolHasRunner() bool                   { return f.runner }
func (f *fakeEngine) PoolTailLog(n int) (string, error)     { return "log-tail", f.rec("PoolTailLog", n) }
func (f *fakeEngine) PoolAddSubscription(d map[string]any) (map[string]any, error) {
	return f.m("PoolAddSubscription", d)
}
func (f *fakeEngine) PoolUpdateSubscription(id string, d map[string]any) (map[string]any, error) {
	return f.m("PoolUpdateSubscription", id, d)
}
func (f *fakeEngine) PoolDeleteSubscription(id string) (int, error) {
	return 3, f.rec("PoolDeleteSubscription", id)
}
func (f *fakeEngine) PoolRefreshSubscription(id string) (map[string]any, error) {
	return f.m("PoolRefreshSubscription", id)
}
func (f *fakeEngine) PoolImportText(t string) (map[string]any, error) {
	return f.m("PoolImportText", t)
}
func (f *fakeEngine) PoolTestNodes(ids []string) (map[string]any, error) {
	if err := f.rec("PoolTestNodes", ids); err != nil {
		return nil, err
	}
	return M{"started": true}, nil
}
func (f *fakeEngine) PoolDeleteFailed() (int, error) { return 2, f.rec("PoolDeleteFailed") }
func (f *fakeEngine) PoolDeleteNodes(ids []string) (int, error) {
	return len(ids), f.rec("PoolDeleteNodes", ids)
}
func (f *fakeEngine) PoolUpdateNode(id string, d map[string]any) (map[string]any, error) {
	return f.m("PoolUpdateNode", id, d)
}
func (f *fakeEngine) PoolApply() (string, error) { return "", f.rec("PoolApply") }
func (f *fakeEngine) HasNotifyHub() bool         { return f.hub }
func (f *fakeEngine) NotifyPublicSettings() (map[string]any, error) {
	return f.m("NotifyPublicSettings")
}
func (f *fakeEngine) NotifyUpdate(d map[string]any) (map[string]any, error) {
	return f.m("NotifyUpdate", d)
}
func (f *fakeEngine) NotifySendTest(ch string) (map[string]any, error) {
	return f.m("NotifySendTest", ch)
}
func (f *fakeEngine) Solver() browserapi.SolverSettings           { return f.solver }
func (f *fakeEngine) Subscribe() (<-chan engine.BusEvent, func()) { return f.bus.Subscribe() }
func (f *fakeEngine) Publish(name string, payload any) {
	_ = f.rec("Publish", name)
	f.bus.Publish(name, payload)
}

// fakeSolverErr is a browserapi.SolverSettingsError.
type fakeSolverErr struct{ msg string }

func (e *fakeSolverErr) Error() string        { return e.msg }
func (e *fakeSolverErr) SolverSettingsError() {}

type fakeSolver struct{}

func (fakeSolver) PublicSettings() M { return M{"ready": true, "provider": "openai", "model": "m"} }
func (fakeSolver) Ready() bool       { return true }
func (fakeSolver) Secrets() []string { return nil }
func (fakeSolver) Update(d map[string]any) (map[string]any, error) {
	if d["model"] == "bad" {
		return nil, &fakeSolverErr{"unknown model"}
	}
	return M{"model": d["model"]}, nil
}
func (fakeSolver) ListModels(map[string]any) ([]string, error) { return []string{"a", "b"}, nil }

// fakeBrowser implements browserapi.Manager plus the optional server interfaces.
type fakeBrowser struct {
	displayPool bool
	socket      string
	inputs      int
	mu          sync.Mutex
	shot        []byte
	stopped     []string
}

var _ browserapi.Manager = (*fakeBrowser)(nil)

func (b *fakeBrowser) Start(browserapi.StartRequest) (browserapi.State, error) {
	return browserapi.State{}, nil
}
func (b *fakeBrowser) Stop(id string) (browserapi.State, error) {
	b.mu.Lock()
	b.stopped = append(b.stopped, id)
	b.mu.Unlock()
	return browserapi.State{Status: "stopped", TaskID: id}, nil
}
func (b *fakeBrowser) Pause(string) (browserapi.State, error)        { return browserapi.State{}, nil }
func (b *fakeBrowser) Resume(string, bool) (browserapi.State, error) { return browserapi.State{}, nil }
func (b *fakeBrowser) RetryStage(string, string) (browserapi.State, error) {
	return browserapi.State{}, nil
}
func (b *fakeBrowser) SkipStage(string, string) (browserapi.State, error) {
	return browserapi.State{}, nil
}
func (b *fakeBrowser) Focus(string) (browserapi.State, error)      { return browserapi.State{}, nil }
func (b *fakeBrowser) ProvideVerificationLink(string, string) bool { return false }
func (b *fakeBrowser) InspectLive(id string) (map[string]any, error) {
	return M{"ok": true, "task_id": id}, nil
}
func (b *fakeBrowser) DebugAction(id string, p map[string]any) (map[string]any, error) {
	if p["action"] == "exec_python" {
		return nil, errors.New("exec_python is permanently disabled")
	}
	return M{"ok": true}, nil
}
func (b *fakeBrowser) TakeMilestoneScreenshot(string, string, string) (map[string]any, error) {
	return nil, nil
}
func (b *fakeBrowser) ScreenshotBytes(string) []byte { return b.shot }
func (b *fakeBrowser) Snapshot(id string) browserapi.State {
	return browserapi.State{Status: "idle", TaskID: id}
}
func (b *fakeBrowser) SessionsSnapshot() []browserapi.State  { return nil }
func (b *fakeBrowser) ActiveTaskIDs() []string               { return nil }
func (b *fakeBrowser) ActiveCount() int                      { return 0 }
func (b *fakeBrowser) MaxConcurrent() int                    { return 4 }
func (b *fakeBrowser) CanStartMore() bool                    { return true }
func (b *fakeBrowser) HasSession(string) bool                { return false }
func (b *fakeBrowser) VNCDisplay(string) (string, int, bool) { return "", 0, false }
func (b *fakeBrowser) Shutdown()                             {}
func (b *fakeBrowser) HasDisplayPool() bool                  { return b.displayPool }
func (b *fakeBrowser) VNCSocket(id string) (*browserapi.LiveVNC, error) {
	if b.socket == "" || id != "t1" {
		return nil, nil
	}
	return &browserapi.LiveVNC{Socket: b.socket, NoteInput: func() {
		b.mu.Lock()
		b.inputs++
		b.mu.Unlock()
	}}, nil
}
