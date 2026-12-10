package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/scheduler"
	"github.com/genguzzz/oci-signup-helper/internal/store"
	"github.com/genguzzz/oci-signup-helper/internal/version"
)

// log resolves the default logger on each call so cmd's handler (set after init) applies.
type engineLog struct{}

var log engineLog

func (engineLog) Warn(msg string)  { slog.Default().With("logger", "backend.engine").Warn(msg) }
func (engineLog) Error(msg string) { slog.Default().With("logger", "backend.engine").Error(msg) }

const (
	MaxEvents            = 120
	MaxRunLogs           = 150
	SchedulerPollSeconds = 5.0
)

// MaxRunsPerTask is a var so tests can lower it (Python monkeypatches MAX_RUNS_PER_TASK).
var MaxRunsPerTask = 15

// Notification events (notify.EV_*).
const (
	EvStarted   = "task_started"
	EvHuman     = "task_awaiting_human"
	EvCompleted = "task_completed"
	EvFailed    = "task_failed"
	EvStopped   = "task_stopped"
)

var ProfileFields = []string{
	"country", "first_name", "last_name", "alternate_name", "email",
	"password", "account_type", "department_name", "job_title", "account_name", "home_region",
	"address_line1", "address_line2", "city", "state_province", "postal_code", "county", "phone",
	"locale", "timezone_id",
}

var RequiredFields = []string{
	"country", "first_name", "last_name", "email", "password", "account_name", "home_region",
	"address_line1", "city", "postal_code", "phone",
}

var StageMeta = []M{
	{"id": "stage1_basic", "phase": 1, "label": "Stage 1 · Identity & hCaptcha", "zh_label": "一阶段 · 基础信息与人机验证"},
	{"id": "stage1_email", "phase": 1, "label": "Stage 1 · Verification Link", "zh_label": "一阶段 · 邮箱验证"},
	{"id": "stage2_account", "phase": 2, "label": "Stage 2 · Account & Region", "zh_label": "二阶段 · 账号与区域"},
	{"id": "stage2_address", "phase": 2, "label": "Stage 2 · Billing Address & Phone", "zh_label": "二阶段 · 地址与电话"},
	{"id": "stage3_payment", "phase": 3, "label": "Stage 3 · Payment Verification", "zh_label": "三阶段 · 支付卡验证"},
	{"id": "stage3_submit", "phase": 3, "label": "Stage 3 · Agreement & Submit", "zh_label": "三阶段 · 提交试用"},
}

var (
	ValidStageIDs = map[string]bool{}
	StageZH       = map[string]string{}
)

func init() {
	for _, s := range StageMeta {
		ValidStageIDs[s["id"].(string)] = true
		StageZH[s["id"].(string)] = s["zh_label"].(string)
	}
	StageZH["stage1_captcha"] = StageZH["stage1_basic"]
}

// StatusEvents maps a task status to its notification event (first entry into the status only).
var StatusEvents = map[string]string{
	"awaiting_human": EvHuman, "paused": EvHuman, "completed": EvCompleted,
	"failed": EvFailed, "error": EvFailed, "stopped": EvStopped,
}

var (
	TerminalStatuses = map[string]bool{"completed": true, "failed": true, "stopped": true, "error": true}
	ActiveStatuses   = map[string]bool{"starting": true, "running": true, "awaiting_human": true, "paused": true}
)

// BusEvent is one SSE event.
type BusEvent struct {
	Name    string
	Payload any
}

// EventBus is the thread-safe pub/sub bus for Server-Sent Events.
type EventBus struct {
	mu   sync.Mutex
	subs map[chan BusEvent]struct{}
}

func NewEventBus() *EventBus { return &EventBus{subs: map[chan BusEvent]struct{}{}} }

// Subscribe returns a queue (capacity 64) and its unsubscribe function.
func (b *EventBus) Subscribe() (<-chan BusEvent, func()) {
	q := make(chan BusEvent, 64)
	b.mu.Lock()
	b.subs[q] = struct{}{}
	b.mu.Unlock()
	return q, func() {
		b.mu.Lock()
		delete(b.subs, q)
		b.mu.Unlock()
	}
}

// Publish drops the event for subscribers whose queue is full.
func (b *EventBus) Publish(name string, payload any) {
	b.mu.Lock()
	subs := make([]chan BusEvent, 0, len(b.subs))
	for q := range b.subs {
		subs = append(subs, q)
	}
	b.mu.Unlock()
	for _, q := range subs {
		select {
		case q <- BusEvent{name, payload}:
		default:
		}
	}
}

// Engine is TaskEngine: tasks, resource vaults, schedules, run history and live browser execution.
type Engine struct {
	Cfg            *config.Config
	Store          *store.Store
	Cards          CardStore
	Resources      ResourceStore
	MailLocator    browserapi.MailChecker
	ProxyPool      ProxyPool
	NotifyHub      NotifyHub
	SolverSettings browserapi.SolverSettings
	Sysinfo        SystemInfo
	CacheTrim      CacheTrimmer
	Probe          ProbeFunc
	Bus            *EventBus

	notifier    func(string)
	browser     browserapi.Manager
	kernelProbe func() map[string]bool

	mu            sync.Mutex
	events        []M
	tasks         map[string]M
	customProxies []M
	runArchive    []M
	queue         []string
	starting      map[string]bool
	// schedulerPaused is the panel's global switch: while set, no schedule fires.
	schedulerPaused bool

	schedStop chan struct{}
	schedDone chan struct{}
	// background tracks queue dispatches started from browser callbacks; StopReaper waits for them.
	background sync.WaitGroup
}

// Options are the optional constructor arguments (Python keyword arguments).
type Options struct {
	MailLocator browserapi.MailChecker
	Notifier    func(string)
	Browser     browserapi.Manager
	Sysinfo     SystemInfo
	CacheTrim   CacheTrimmer
	Probe       ProbeFunc
}

// New is TaskEngine(cfg, store, cards, resources=..., ...).
func New(cfg *config.Config, st *store.Store, cards CardStore, resources ResourceStore, opt Options) (*Engine, error) {
	e := &Engine{
		Cfg: cfg, Store: st, Cards: cards, Resources: resources,
		MailLocator: opt.MailLocator, notifier: opt.Notifier, browser: opt.Browser,
		Sysinfo: opt.Sysinfo, CacheTrim: opt.CacheTrim, Probe: opt.Probe,
		Bus:      NewEventBus(),
		tasks:    map[string]M{},
		starting: map[string]bool{},
	}
	if err := e.loadState(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Engine) loadState() error {
	v, err := e.Store.Load("tasks")
	if err != nil {
		return err
	}
	raw := AsMap(v)
	if raw == nil {
		return nil
	}
	e.schedulerPaused = jsonval.Bool(raw["scheduler_paused"])
	dirty := false
	for _, it := range AsList(raw["tasks"]) {
		item := AsMap(it)
		if item == nil || !jsonval.Bool(item["id"]) {
			continue
		}
		if pid, ok := item["preset_id"]; !ok || pid == nil {
			item["preset_id"] = ""
		} else {
			item["preset_id"] = jsonval.String(pid)
		}
		if rs := AsMap(item["schedule"]); rs != nil {
			if s, err := scheduler.NormalizeSchedule(rs, rs, time.Time{}); err == nil {
				item["schedule"] = s
			} else {
				item["schedule"] = scheduler.DefaultSchedule()
			}
		} else {
			item["schedule"] = scheduler.DefaultSchedule()
		}
		if AsMap(item["stage_states"]) == nil {
			item["stage_states"] = M{}
		}
		setDefault(item, "blocker", nil)
		if !isList(item["runs"]) {
			item["runs"] = []any{}
		}
		if lr, ok := item["last_run_id"]; !ok || lr == nil {
			item["last_run_id"] = ""
		} else {
			item["last_run_id"] = jsonval.String(lr)
		}
		if !isList(item["completed_stages"]) {
			item["completed_stages"] = []any{}
		}
		setDefault(item, "current_stage", "")
		setDefault(item, "result_summary", "")
		setDefault(item, "last_error", "")
		setDefault(item, "last_email_check", nil)

		switch jsonval.String(item["status"]) {
		case "starting", "running", "awaiting_human", "paused", "queued":
			now := jsonval.NowISO()
			item["status"] = "stopped"
			item["detail"] = "Reset to stopped after service restart"
			item["blocker"] = nil
			if !jsonval.Bool(item["finished_at"]) {
				item["finished_at"] = now
			}
			item["updated_at"] = now
			if runs := AsList(item["runs"]); len(runs) > 0 {
				if latest := AsMap(runs[0]); latest != nil {
					switch jsonval.String(latest["status"]) {
					case "starting", "running", "awaiting_human", "paused", "queued":
						latest["status"] = "stopped"
						latest["detail"] = "Reset to stopped after service restart"
						latest["blocker"] = nil
						if !jsonval.Bool(latest["finished_at"]) {
							latest["finished_at"] = now
						}
					}
				}
			}
			dirty = true
		}

		if !ActiveStatuses[jsonval.String(item["status"])] {
			endedAt := jsonval.String(item["finished_at"])
			if endedAt == "" {
				endedAt = jsonval.String(item["updated_at"])
			}
			if endedAt == "" {
				endedAt = jsonval.NowISO()
			}
			recs := []M{item}
			for _, r := range AsList(item["runs"]) {
				if rm := AsMap(r); rm != nil {
					recs = append(recs, rm)
				}
			}
			for _, rec := range recs {
				if ss := AsMap(rec["stage_states"]); ss != nil && !ActiveStatuses[jsonval.String(rec["status"])] {
					st := jsonval.String(rec["status"])
					if st == "" {
						st = "stopped"
					}
					dirty = SettleStageStates(ss, st, endedAt) || dirty
				}
			}
		}
		e.tasks[jsonval.String(item["id"])] = item
	}
	for _, pv := range AsList(raw["custom_proxies"]) {
		p := AsMap(pv)
		if p != nil && jsonval.Bool(p["id"]) && jsonval.Bool(p["label"]) {
			e.customProxies = append(e.customProxies, M{
				"id": jsonval.String(p["id"]), "label": jsonval.String(p["label"]), "url": jsonval.String(p["url"]), "custom": true,
			})
		}
	}
	for _, rv := range AsList(raw["run_archive"]) {
		if r := AsMap(rv); r != nil && jsonval.Bool(r["run_id"]) {
			e.runArchive = append(e.runArchive, r)
			if len(e.runArchive) >= MaxArchivedRuns {
				break
			}
		}
	}
	if dirty {
		if err := e.saveState(); err != nil {
			log.Warn(fmt.Sprintf("failed saving reset state on startup: %s", err))
		}
	}
	return nil
}

// tasksInOrderUnlocked returns the tasks oldest first (created_at, then id), the order Python
// kept them in its insertion-ordered dict; the id tie-break keeps Go map iteration out of it.
func (e *Engine) tasksInOrderUnlocked() []M {
	ordered := make([]M, 0, len(e.tasks))
	for _, t := range e.tasks {
		ordered = append(ordered, t)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := jsonval.String(ordered[i]["created_at"]), jsonval.String(ordered[j]["created_at"])
		if a != b {
			return a < b
		}
		return jsonval.String(ordered[i]["id"]) < jsonval.String(ordered[j]["id"])
	})
	return ordered
}

func (e *Engine) saveState() error {
	ordered := e.tasksInOrderUnlocked()
	cp := e.customProxies
	if cp == nil {
		cp = []M{}
	}
	ra := e.runArchive
	if ra == nil {
		ra = []M{}
	}
	return e.Store.SaveNamed("tasks", M{
		"tasks": ordered, "custom_proxies": cp, "run_archive": ra,
		"scheduler_paused": e.schedulerPaused,
	})
}

// save logs instead of propagating, for paths where Python would raise from inside the lock
// after the in-memory change was already made.
func (e *Engine) mustSave() error {
	if err := e.saveState(); err != nil {
		log.Error(fmt.Sprintf("saving state failed: %s", err))
		return err
	}
	return nil
}

func (e *Engine) archiveRunsUnlocked(task M, runs []any) {
	now := jsonval.NowISO()
	var summaries []M
	for _, r := range runs {
		if rm := AsMap(r); rm != nil && jsonval.Bool(rm["run_id"]) {
			summaries = append(summaries, ArchiveSummary(rm, task, now))
		}
	}
	if len(summaries) == 0 {
		return
	}
	e.runArchive = append(summaries, e.runArchive...)
	if len(e.runArchive) > MaxArchivedRuns {
		e.runArchive = e.runArchive[:MaxArchivedRuns]
	}
}

func (e *Engine) SetNotifier(n func(string))                    { e.notifier = n }
func (e *Engine) SetProxyPool(p ProxyPool)                      { e.ProxyPool = p }
func (e *Engine) SetSolverSettings(s browserapi.SolverSettings) { e.SolverSettings = s }

// SetKernelProbe registers a callback that reports which browser kernels are installed/available.
func (e *Engine) SetKernelProbe(fn func() map[string]bool) { e.kernelProbe = fn }

func (e *Engine) availableKernels() map[string]bool {
	if e.kernelProbe != nil {
		return e.kernelProbe()
	}
	return map[string]bool{"cloakbrowser": true, "camoufox": false, "chromium": true}
}
func (e *Engine) SetNotifyHub(h NotifyHub)                      { e.NotifyHub = h }
func (e *Engine) SetBrowser(b browserapi.Manager)               { e.browser = b }
func (e *Engine) Browser() browserapi.Manager                   { return e.browser }

// ------------------------------------------------------------ browser helpers

func (e *Engine) browserActiveTaskIDs() []string {
	if e.browser == nil {
		return nil
	}
	var out []string
	for _, id := range e.browser.ActiveTaskIDs() {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

func (e *Engine) browserMaxConcurrent() int {
	if e.browser == nil {
		return 4
	}
	if n := e.browser.MaxConcurrent(); n > 1 {
		return n
	}
	return 1
}

// busyUnlocked: active browser sessions plus tasks whose start is still in flight (lock held).
func (e *Engine) busyUnlocked() map[string]bool {
	out := map[string]bool{}
	for _, id := range e.browserActiveTaskIDs() {
		out[id] = true
	}
	for id := range e.starting {
		out[id] = true
	}
	return out
}

func (e *Engine) browserBusyTaskIDs() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busyUnlocked()
}

func (e *Engine) hasCapacityUnlocked() bool {
	if e.browser == nil {
		return false
	}
	return len(e.busyUnlocked()) < e.browserMaxConcurrent()
}

func (e *Engine) browserHasCapacity() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hasCapacityUnlocked()
}

func (e *Engine) sessionSnapshot(taskID string) M {
	if e.browser == nil {
		return M{}
	}
	return browserapi.StateMap(e.browser.Snapshot(taskID))
}

func (e *Engine) sessionsSnapshot() []M {
	out := []M{}
	if e.browser == nil {
		return out
	}
	for _, s := range e.browser.SessionsSnapshot() {
		out = append(out, browserapi.StateMap(s))
	}
	return out
}

// SystemStatus is the process, memory and session status for the 系统 page.
func (e *Engine) SystemStatus() (M, error) {
	var singbox M
	if e.ProxyPool != nil {
		if r := e.ProxyPool.SingBox(); r != nil {
			singbox = r.Status()
		}
	}
	snap := M{}
	if e.Sysinfo != nil {
		snap = e.Sysinfo.Snapshot(e.sessionsSnapshot(), e.browserMaxConcurrent(), singbox)
	}
	snap["version"] = version.Version()
	snap["cache_trim"] = nil
	if e.CacheTrim != nil {
		if last := e.CacheTrim.Last(); len(last) > 0 {
			snap["cache_trim"] = CopyMap(last)
		}
	}
	return snap, nil
}

// TrimCache drops page cache of files the panel is done with.
func (e *Engine) TrimCache() (M, error) {
	if e.CacheTrim == nil || e.Sysinfo == nil {
		return M{}, nil
	}
	before, okB := e.Sysinfo.FileCacheBytes()
	res := e.CacheTrim.TrimNow("manual")
	after, okA := e.Sysinfo.FileCacheBytes()
	out := CopyMap(res)
	out["file_cache_before"], out["file_cache_after"], out["freed"] = nil, nil, nil
	if okB {
		out["file_cache_before"] = before
	}
	if okA {
		out["file_cache_after"] = after
	}
	if okB && okA {
		freed := before - after
		if freed < 0 {
			freed = 0
		}
		out["freed"] = freed
	}
	return out, nil
}

// ------------------------------------------------------------ scheduler & queue

// StartReaper starts the background task scheduler.
func (e *Engine) StartReaper() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.schedStop != nil {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	e.schedStop, e.schedDone = stop, done
	go func() {
		defer close(done)
		t := time.NewTicker(time.Duration(SchedulerPollSeconds * float64(time.Second)))
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				func() {
					defer func() {
						if r := recover(); r != nil {
							log.Error(fmt.Sprintf("scheduler tick failed: %v", r))
						}
					}()
					e.RunSchedulerTick(time.Time{})
				}()
			}
		}
	}()
}

// StopReaper stops the scheduler (waiting up to 2.5 s for it) and waits for background queue
// dispatches, so nothing writes state after shutdown.
func (e *Engine) StopReaper() {
	e.mu.Lock()
	stop, done := e.schedStop, e.schedDone
	e.schedStop, e.schedDone = nil, nil
	e.mu.Unlock()
	if stop != nil {
		close(stop)
		select {
		case <-done:
		case <-time.After(2500 * time.Millisecond):
		}
	}
	e.background.Wait()
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func removeStr(list []string, s string) []string {
	out := list[:0:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// RunSchedulerTick evaluates due scheduled tasks and dispatches queued tasks while slots are
// available. Returns the task ids triggered or started. Zero now means the current time.
func (e *Engine) RunSchedulerTick(now time.Time) []string {
	var dueIDs []string
	type qev struct{ id, name string }
	var queued []qev
	ref := now
	if ref.IsZero() {
		ref = time.Now().UTC()
	}
	e.mu.Lock()
	cands := e.tasksInOrderUnlocked()
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := jsonval.String(AsMap(cands[i]["schedule"])["next_run_at"]), jsonval.String(AsMap(cands[j]["schedule"])["next_run_at"])
		if a != b {
			return a < b
		}
		return jsonval.String(cands[i]["created_at"]) < jsonval.String(cands[j]["created_at"])
	})
	active := e.busyUnlocked()
	maxConc := e.browserMaxConcurrent()
	changed := false
	if e.schedulerPaused {
		cands = nil // global switch off: queued tasks still dispatch, no schedule fires
	}
	for _, task := range cands {
		tid := jsonval.String(task["id"])
		if tid == "" || active[tid] || containsStr(e.queue, tid) {
			continue
		}
		st := jsonval.String(task["status"])
		if ActiveStatuses[st] || st == "queued" {
			continue
		}
		sched := AsMap(task["schedule"])
		if sched == nil {
			continue
		}
		// Python lets an unparsable next_run_at fail the whole tick; here it only skips the task.
		if due, err := scheduler.IsDue(sched, ref); err != nil || !due {
			continue
		}
		marked, err := scheduler.MarkTriggered(sched, ref)
		if err != nil {
			// A schedule that cannot advance would fail again on every tick: disable it so
			// the error is logged once instead of every few seconds forever.
			log.Error(fmt.Sprintf("scheduler tick failed for task %s, schedule disabled: %s", tid, err))
			disabled := CopyMap(sched)
			disabled["enabled"] = false
			disabled["next_run_at"] = nil
			task["schedule"] = disabled
			task["updated_at"] = jsonval.NowISO()
			changed = true
			continue
		}
		task["schedule"] = marked
		task["updated_at"] = jsonval.NowISO()
		e.queue = append(e.queue, tid)
		dueIDs = append(dueIDs, tid)
		changed = true
		if e.browser == nil || len(active)+len(e.queue) > maxConc {
			task["status"] = "queued"
			task["detail"] = "Queued: waiting for an available browser slot"
			name := jsonval.String(task["name"])
			if name == "" {
				name = tid
			}
			queued = append(queued, qev{tid, name})
		}
	}
	if changed {
		_ = e.mustSave()
	}
	e.mu.Unlock()

	for _, q := range queued {
		e.recordEvent("task_queued", "Scheduled task queued: "+q.name, q.id, "info")
	}
	if len(dueIDs) > 0 && len(queued) > 0 {
		e.publishState()
	}
	started := e.dispatchAvailableQueued()
	acted := append([]string{}, dueIDs...)
	for _, sid := range started {
		if !containsStr(acted, sid) {
			acted = append(acted, sid)
		}
	}
	return acted
}

// SchedulerEnabled reports the global schedule switch.
func (e *Engine) SchedulerEnabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.schedulerPaused
}

// SetSchedulerEnabled flips the global schedule switch. Turning it back on re-plans every
// enabled recurring schedule from now, so runs missed while it was off do not all fire at once.
// One-time schedules keep their run_at.
func (e *Engine) SetSchedulerEnabled(enabled bool) (M, error) {
	e.mu.Lock()
	if e.schedulerPaused == !enabled {
		e.mu.Unlock()
		return M{"enabled": enabled}, nil
	}
	e.schedulerPaused = !enabled
	if enabled {
		now := time.Now().UTC()
		for tid, task := range e.tasks {
			sched := AsMap(task["schedule"])
			if sched == nil || !jsonval.Bool(sched["enabled"]) || jsonval.String(sched["mode"]) == "once" {
				continue
			}
			next, err := scheduler.ComputeNextRun(sched, now)
			if err != nil {
				log.Error(fmt.Sprintf("re-planning schedule of task %s failed: %s", tid, err))
				continue
			}
			upd := CopyMap(sched)
			upd["next_run_at"] = next
			task["schedule"] = upd
		}
	}
	err := e.saveState()
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if enabled {
		e.recordEvent("scheduler_enabled", "Scheduled tasks enabled globally", "", "info")
	} else {
		e.recordEvent("scheduler_paused", "All scheduled tasks paused globally", "", "warn")
	}
	e.publishState()
	return M{"enabled": enabled}, nil
}

func (e *Engine) dispatchAvailableQueued() []string {
	var started []string
	for {
		sid := e.dispatchNextQueued()
		if sid == "" {
			return started
		}
		started = append(started, sid)
	}
}

func (e *Engine) dispatchNextQueued() string {
	for {
		e.mu.Lock()
		if e.browser == nil || !e.hasCapacityUnlocked() || len(e.queue) == 0 {
			e.mu.Unlock()
			return ""
		}
		nextID := e.queue[0]
		e.queue = e.queue[1:]
		t, ok := e.tasks[nextID]
		if !ok {
			e.mu.Unlock()
			continue
		}
		taskName := jsonval.String(t["name"])
		if taskName == "" {
			taskName = nextID
		}
		e.mu.Unlock()

		_, err := e.StartTask(nextID, "", "scheduled")
		if err == nil {
			return nextID
		}
		var ce *ConflictError
		if errors.As(err, &ce) {
			e.mu.Lock()
			if t, ok := e.tasks[nextID]; ok && !containsStr(e.queue, nextID) {
				e.queue = append([]string{nextID}, e.queue...)
				t["status"] = "queued"
				t["detail"] = "Queued: waiting for an available browser slot"
				_ = e.mustSave()
			}
			e.mu.Unlock()
			return ""
		}
		log.Warn(fmt.Sprintf("failed starting scheduled task %s: %s", nextID, err))
		e.mu.Lock()
		if t, ok := e.tasks[nextID]; ok {
			now := jsonval.NowISO()
			t["status"] = "error"
			t["detail"] = fmt.Sprintf("Scheduled start failed: %s", err)
			t["last_error"] = err.Error()
			t["finished_at"] = now
			t["updated_at"] = now
			_ = e.mustSave()
		}
		e.mu.Unlock()
		e.recordEvent("task_error", fmt.Sprintf("Scheduled start failed for %s: %s", taskName, err), nextID, "error")
		e.publishState()
	}
}

func (e *Engine) emitTaskEvent(event, taskName, detail, stage string) {
	stageZH := stage
	if v, ok := StageZH[stage]; ok {
		stageZH = v
	}
	hubTG := e.NotifyHub != nil && e.NotifyHub.ChannelState("telegram") == "ok"
	var title, body string
	if e.NotifyHub != nil {
		var err error
		title, body, err = e.NotifyHub.EmitTask(event, taskName, detail, stageZH)
		if err != nil {
			log.Warn(fmt.Sprintf("notify hub failed: %s", err))
		}
	} else {
		title, body = defaultTaskMessage(event, taskName, detail, stageZH)
	}
	if !hubTG {
		e.notify(strings.TrimSpace(title + "\n" + body))
	}
}

// TaskMessageFunc builds (title, body) without a hub; cmd sets it to notify.TaskMessage.
var TaskMessageFunc func(event, taskName, detail, stage string) (string, string)

func defaultTaskMessage(event, taskName, detail, stage string) (string, string) {
	if TaskMessageFunc != nil {
		return TaskMessageFunc(event, taskName, detail, stage)
	}
	return event + " " + taskName, detail
}

func (e *Engine) notify(message string) {
	if e.notifier == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Warn(fmt.Sprintf("notifier failed: %v", r))
		}
	}()
	e.notifier(message)
}

func (e *Engine) recordEvent(evType, summary, taskID, level string) M {
	ev := M{
		"id": TokenHex(6), "type": evType, "task_id": taskID, "level": level,
		"summary": summary, "created_at": jsonval.NowISO(),
	}
	e.mu.Lock()
	e.events = append([]M{ev}, e.events...)
	if len(e.events) > MaxEvents {
		e.events = e.events[:MaxEvents]
	}
	e.mu.Unlock()
	e.Bus.Publish("event", ev)
	return ev
}

// RecordEvent is exported for the server (Python callers use engine._record_event).
func (e *Engine) RecordEvent(evType, summary, taskID, level string) M {
	if level == "" {
		level = "info"
	}
	return e.recordEvent(evType, summary, taskID, level)
}

func (e *Engine) publishState() {
	snap, _ := e.BootstrapSnapshot()
	e.Bus.Publish("state", snap)
}

// ------------------------------------------------------------ proxies

func (e *Engine) ListProxies() ([]M, error) {
	out := []M{}
	seen := map[string]bool{}
	for _, p := range catalog.ParseProxyPresets(e.Cfg.ProxyPresetsRaw) {
		row := M{}
		for k, v := range p {
			row[k] = v
		}
		row["custom"] = false
		out = append(out, row)
		seen[jsonval.String(row["url"])] = true
	}
	if e.Cfg.BrowserProxyURL != "" && !seen[e.Cfg.BrowserProxyURL] {
		out = append([]M{{
			"id": "env-default", "label": fmt.Sprintf("Environment default proxy (%s)", e.Cfg.BrowserProxyURL),
			"url": e.Cfg.BrowserProxyURL, "custom": false,
		}}, out...)
		seen[e.Cfg.BrowserProxyURL] = true
	}
	e.mu.Lock()
	for _, p := range e.customProxies {
		row := CopyMap(p)
		row["custom"] = true
		row["source"] = "custom"
		out = append(out, row)
	}
	e.mu.Unlock()
	if e.ProxyPool != nil {
		out = append(out, e.ProxyPool.ProxyEntries()...)
	}
	return out, nil
}

func (e *Engine) AddProxy(data M) (M, error) {
	label := strings.TrimSpace(jsonval.String(data["label"]))
	if label == "" {
		return nil, &ValidationError{"proxy label is required"}
	}
	url, err := config.ValidateLoopbackProxyURL(jsonval.String(data["url"]), false, e.Cfg.AllowNonLocal)
	if err != nil {
		return nil, &ValidationError{err.Error()}
	}
	list, _ := e.ListProxies()
	for _, p := range list {
		if p["url"] == url {
			return nil, &ValidationError{"this proxy address is already in the list"}
		}
	}
	entry := M{"id": "custom-" + TokenHex(4), "label": jsonval.TruncRunes(label, 80), "url": url, "custom": true}
	e.mu.Lock()
	e.customProxies = append(e.customProxies, entry)
	err = e.saveState()
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	e.recordEvent("proxy_added", "Added proxy preset: "+label, "", "info")
	e.publishState()
	return entry, nil
}

func (e *Engine) DeleteProxy(proxyID string) error {
	e.mu.Lock()
	before := len(e.customProxies)
	var keep []M
	for _, p := range e.customProxies {
		if p["id"] != proxyID {
			keep = append(keep, p)
		}
	}
	if len(keep) == before {
		e.mu.Unlock()
		return &NotFoundError{"custom proxy not found: " + proxyID}
	}
	e.customProxies = keep
	err := e.saveState()
	e.mu.Unlock()
	if err != nil {
		return err
	}
	e.recordEvent("proxy_deleted", "Deleted proxy preset: "+proxyID, "", "info")
	e.publishState()
	return nil
}

func (e *Engine) TestProxy(url string) (M, error) {
	cleaned, err := config.ValidateLoopbackProxyURL(url, true, e.Cfg.AllowNonLocal)
	if err != nil {
		return nil, &ValidationError{err.Error()}
	}
	if e.Probe == nil {
		return nil, &RuntimeError{"proxy probe is not available"}
	}
	return e.Probe(cleaned), nil
}

// ------------------------------------------------------------ resources & presets

func (e *Engine) cardExists(id string) bool { return e.Cards.GetPublic(id) != nil }

func (e *Engine) cardSummary(id string) any {
	if id == "" {
		return nil
	}
	if c := e.Cards.GetPublic(id); c != nil {
		return c
	}
	return nil
}

func (e *Engine) presetView(p M) M {
	out := CopyMap(p)
	out["card_summary"] = e.cardSummary(jsonval.String(out["card_id"]))
	return out
}

func (e *Engine) ListPresets() ([]M, error) {
	out := []M{}
	for _, p := range e.Resources.ListPresets() {
		out = append(out, e.presetView(p))
	}
	return out, nil
}

// ResourceNotFound builds the resources package's not-found error (set by cmd) so the HTTP
// mapping matches Python's ResourceNotFoundError; defaults to NotFoundError.
var ResourceNotFound = func(msg string) error { return &NotFoundError{msg} }

func (e *Engine) GetPreset(id string) (M, error) {
	p := e.Resources.GetPreset(id)
	if p == nil {
		return nil, ResourceNotFound("preset not found: " + id)
	}
	return e.presetView(p), nil
}

// ResourceErrorCheck reports whether err is a resources.ResourceError (set by cmd).
var ResourceErrorCheck = func(err error) bool { return false }

func (e *Engine) autoSaveProfileResources(profile M) (emailID, phoneID, addressID string) {
	rawEmail := strings.ToLower(strings.TrimSpace(jsonval.String(profile["email"])))
	if rawEmail != "" && emailRE.MatchString(rawEmail) {
		if eml, err := e.Resources.FindOrCreateEmail(rawEmail, ""); err == nil {
			emailID = jsonval.String(eml["id"])
		}
	}
	digits := cleanPhoneDigits(strings.TrimSpace(jsonval.String(profile["phone"])))
	if n := len(digits); n >= 7 && n <= 16 {
		holder := strings.TrimSpace(fmt.Sprintf("%s %s", jsonval.String(profile["first_name"]), jsonval.String(profile["last_name"])))
		if phn, err := e.Resources.FindOrCreatePhone(digits, holder); err == nil {
			phoneID = jsonval.String(phn["id"])
		}
	}
	addr1 := strings.TrimSpace(jsonval.String(profile["address_line1"]))
	city := strings.TrimSpace(jsonval.String(profile["city"]))
	postal := strings.TrimSpace(jsonval.String(profile["postal_code"]))
	if addr1 != "" && city != "" && postal != "" {
		country := profile["country"]
		if !jsonval.Bool(country) {
			country = "United States"
		}
		or := func(k string) any {
			if jsonval.Bool(profile[k]) {
				return profile[k]
			}
			return ""
		}
		if addr, err := e.Resources.FindOrCreateAddress(M{
			"country": country, "address_line1": addr1, "address_line2": or("address_line2"),
			"city": city, "state_province": or("state_province"), "postal_code": postal,
			"county": or("county"), "locale": or("locale"), "timezone_id": or("timezone_id"),
		}); err == nil {
			addressID = jsonval.String(addr["id"])
		}
	}
	return
}

func autoSave(payload M) bool {
	v, ok := payload["auto_save_resources"]
	return !ok || v != false
}

func (e *Engine) CreatePreset(payload M) (M, error) {
	preset, err := e.Resources.AddPreset(payload, e.cardExists, e.Cfg.BrowserProxyURL)
	if err != nil {
		return nil, err
	}
	if payload != nil && autoSave(payload) {
		emailID, phoneID, addressID := e.autoSaveProfileResources(AsMap(preset["profile"]))
		patch := M{}
		if emailID != "" && !jsonval.Bool(preset["email_id"]) {
			patch["email_id"] = emailID
		}
		if phoneID != "" && !jsonval.Bool(preset["phone_id"]) {
			patch["phone_id"] = phoneID
		}
		if addressID != "" && !jsonval.Bool(preset["address_id"]) {
			patch["address_id"] = addressID
		}
		if len(patch) > 0 {
			if preset, err = e.Resources.UpdatePreset(jsonval.String(preset["id"]), patch, e.cardExists, e.Cfg.BrowserProxyURL); err != nil {
				return nil, err
			}
		}
	}
	view := e.presetView(preset)
	e.recordEvent("preset_created", "Created preset: "+jsonval.String(view["name"]), "", "info")
	e.publishState()
	return view, nil
}

func (e *Engine) UpdatePreset(id string, payload M) (M, error) {
	preset, err := e.Resources.UpdatePreset(id, payload, e.cardExists, e.Cfg.BrowserProxyURL)
	if err != nil {
		return nil, err
	}
	if payload != nil && autoSave(payload) {
		emailID, phoneID, addressID := e.autoSaveProfileResources(AsMap(preset["profile"]))
		patch := M{}
		if emailID != "" && preset["email_id"] != emailID {
			patch["email_id"] = emailID
		}
		if phoneID != "" && preset["phone_id"] != phoneID {
			patch["phone_id"] = phoneID
		}
		if addressID != "" && preset["address_id"] != addressID {
			patch["address_id"] = addressID
		}
		if len(patch) > 0 {
			if preset, err = e.Resources.UpdatePreset(jsonval.String(preset["id"]), patch, e.cardExists, e.Cfg.BrowserProxyURL); err != nil {
				return nil, err
			}
		}
	}
	view := e.presetView(preset)
	e.recordEvent("preset_updated", "Updated preset: "+jsonval.String(view["name"]), "", "info")
	e.publishState()
	return view, nil
}

func (e *Engine) ClonePreset(id string) (M, error) {
	preset, err := e.Resources.ClonePreset(id)
	if err != nil {
		return nil, err
	}
	view := e.presetView(preset)
	e.recordEvent("preset_cloned", "Cloned preset: "+jsonval.String(view["name"]), "", "info")
	e.publishState()
	return view, nil
}

func (e *Engine) DeletePreset(id string) error {
	if err := e.Resources.DeletePreset(id); err != nil {
		return err
	}
	e.recordEvent("preset_deleted", "Deleted preset: "+id, "", "info")
	e.publishState()
	return nil
}

func (e *Engine) CreateTaskFromPreset(presetID string, overrides M) (M, error) {
	preset := e.Resources.GetPreset(presetID)
	if preset == nil {
		return nil, ResourceNotFound("preset not found: " + presetID)
	}
	ov := overrides
	if ov == nil {
		ov = M{}
	}
	profile := CopyMap(AsMap(preset["profile"]))
	ovProfile := AsMap(ov["profile"])
	if ovProfile == nil {
		ovProfile = M{}
	}
	for _, key := range ProfileFields {
		if v, ok := ovProfile[key]; ok && v != nil && strings.TrimSpace(jsonval.String(v)) != "" {
			profile[key] = strings.TrimSpace(jsonval.String(v))
		} else if v, ok := ov[key]; ok && v != nil && strings.TrimSpace(jsonval.String(v)) != "" {
			profile[key] = strings.TrimSpace(jsonval.String(v))
		}
	}
	options := CopyMap(AsMap(preset["options"]))
	if o := AsMap(ov["options"]); o != nil {
		for k, v := range o {
			options[k] = v
		}
	}
	name := jsonval.String(ov["name"])
	if name == "" {
		name = jsonval.String(preset["name"])
	}
	payload := M{
		"name": strings.TrimSpace(name), "preset_id": presetID, "profile": profile, "options": options,
	}
	if v, ok := ov["card_id"]; ok {
		payload["card_id"] = v
	} else {
		payload["card_id"] = getOr(preset, "card_id", "")
	}
	if v, ok := ov["proxy_url"]; ok {
		payload["proxy_url"] = v
	} else {
		payload["proxy_url"] = getOr(preset, "proxy_url", "")
	}
	if v, ok := ov["browser_kernel"]; ok {
		payload["browser_kernel"] = v
	} else {
		payload["browser_kernel"] = getOr(preset, "browser_kernel", "")
	}
	if v, ok := ov["schedule"]; ok {
		payload["schedule"] = v
	}
	return e.CreateTask(payload)
}

func getOr(m M, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

// ---- Addresses / phones / emails ----

func (e *Engine) ListAddresses() ([]M, error) { return nonNil(e.Resources.ListAddresses()), nil }
func (e *Engine) ListPhones() ([]M, error)    { return nonNil(e.Resources.ListPhones()), nil }
func (e *Engine) ListEmails() ([]M, error)    { return nonNil(e.Resources.ListEmails()), nil }

func nonNil(l []M) []M {
	if l == nil {
		return []M{}
	}
	return l
}

func (e *Engine) resourceChanged(rec M, err error, evType, verb, field string) (M, error) {
	if err != nil {
		return nil, err
	}
	e.recordEvent(evType, verb+jsonval.String(rec[field]), "", "info")
	e.publishState()
	return rec, nil
}

func (e *Engine) resourceDeleted(err error, evType, verb, id string) error {
	if err != nil {
		return err
	}
	e.recordEvent(evType, verb+id, "", "info")
	e.publishState()
	return nil
}

func (e *Engine) AddAddress(p M) (M, error) {
	r, err := e.Resources.AddAddress(p)
	return e.resourceChanged(r, err, "address_added", "Added address: ", "label")
}
func (e *Engine) UpdateAddress(id string, p M) (M, error) {
	r, err := e.Resources.UpdateAddress(id, p)
	return e.resourceChanged(r, err, "address_updated", "Updated address: ", "label")
}
func (e *Engine) DeleteAddress(id string) error {
	return e.resourceDeleted(e.Resources.DeleteAddress(id), "address_deleted", "Deleted address: ", id)
}
func (e *Engine) AddPhone(p M) (M, error) {
	r, err := e.Resources.AddPhone(p)
	return e.resourceChanged(r, err, "phone_added", "Added phone: ", "label")
}
func (e *Engine) UpdatePhone(id string, p M) (M, error) {
	r, err := e.Resources.UpdatePhone(id, p)
	return e.resourceChanged(r, err, "phone_updated", "Updated phone: ", "label")
}
func (e *Engine) DeletePhone(id string) error {
	return e.resourceDeleted(e.Resources.DeletePhone(id), "phone_deleted", "Deleted phone: ", id)
}
func (e *Engine) AddEmail(p M) (M, error) {
	r, err := e.Resources.AddEmail(p)
	return e.resourceChanged(r, err, "email_added", "Added email: ", "address")
}
func (e *Engine) UpdateEmail(id string, p M) (M, error) {
	r, err := e.Resources.UpdateEmail(id, p)
	return e.resourceChanged(r, err, "email_updated", "Updated email: ", "address")
}
func (e *Engine) DeleteEmail(id string) error {
	return e.resourceDeleted(e.Resources.DeleteEmail(id), "email_deleted", "Deleted email: ", id)
}

func (e *Engine) CheckEmailResource(emailID string) (M, error) {
	if e.MailLocator == nil {
		return nil, &ValidationError{"Mailhub is not configured"}
	}
	email := e.Resources.GetEmail(emailID)
	if email == nil {
		return nil, ResourceNotFound("email not found: " + emailID)
	}
	result, err := e.MailLocator.LocateVerificationMail(jsonval.String(email["address"]))
	if err != nil {
		return nil, err
	}
	updated, err := e.Resources.RecordEmailCheck(emailID, jsonval.String(result["notice"]))
	if err != nil {
		return nil, err
	}
	what := "no new mail"
	if jsonval.Bool(result["found"]) {
		what = "mail found"
	}
	e.recordEvent("email_checked", fmt.Sprintf("Checked mailbox %s: %s", jsonval.String(email["address"]), what), "", "info")
	e.publishState()
	return M{"email": updated, "result": result}, nil
}
