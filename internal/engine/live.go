package engine

import (
	"fmt"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

// OpenTaskLink hands a verification link (validated against SSRF) to the live session.
func (e *Engine) OpenTaskLink(taskID, url string) (M, error) {
	cleaned := strings.TrimSpace(url)
	bad := cleaned == ""
	for _, ch := range cleaned {
		// A backslash is a path separator to Chromium but not to pyurl.Split, so
		// "https://evil.example\@allowed/" would pass the host check yet open evil.example.
		if ch <= 0x20 || ch == 0x7f || ch == '\\' {
			bad = true
		}
	}
	if bad {
		return nil, &ValidationError{"please provide a valid https verification link"}
	}
	p := pyurl.Split(cleaned)
	host := strings.Trim(p.Hostname(), "[]")
	user, _ := p.Username()
	pass, _ := p.Password()
	if p.Scheme != "https" || host == "" || user != "" || pass != "" {
		return nil, &ValidationError{"verification link must be a valid https URL without credentials"}
	}
	if config.LocalHosts[host] {
		return nil, &ValidationError{"verification link cannot target loopback hosts"}
	}
	if ip, ok := pyurl.ParseIP(host); ok {
		if pyurl.IsLoopback(ip) || pyurl.IsPrivate(ip) || pyurl.IsLinkLocal(ip) || pyurl.IsReserved(ip) || pyurl.IsMulticast(ip) {
			return nil, &ValidationError{"verification link cannot target private or internal IPs"}
		}
	}
	allowed := config.SiteLinkHost()
	if allowed != "" && host != allowed && !strings.HasSuffix(host, "."+allowed) {
		return nil, &ValidationError{"verification link host must belong to " + allowed}
	}
	if e.browser == nil || e.sessionSnapshot(taskID)["task_id"] != taskID {
		return nil, &ConflictError{"No live browser session exists for this task"}
	}
	e.browser.ProvideVerificationLink(taskID, cleaned)
	e.recordEvent("verification_link_provided", "Provided verification link for task "+taskID, taskID, "info")
	return M{"ok": true}, nil
}

func (e *Engine) CheckEmailArrival(taskID string) (M, error) {
	if e.MailLocator == nil {
		return nil, &ValidationError{"Mailhub is not configured"}
	}
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	email := strings.TrimSpace(jsonval.String(AsMap(task["profile"])["email"]))
	e.mu.Unlock()
	if email == "" {
		return nil, &ValidationError{"Task has no email address configured"}
	}
	result, err := e.MailLocator.LocateVerificationMail(email)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if t, ok := e.tasks[taskID]; ok {
		t["last_email_check"] = result
		t["updated_at"] = jsonval.NowISO()
		_ = e.mustSave()
	}
	e.mu.Unlock()
	what := "not found yet"
	if jsonval.Bool(result["found"]) {
		what = "found"
	}
	e.recordEvent("email_checked", fmt.Sprintf("Checked verification mail for %s: %s", email, what), taskID, "info")
	e.publishState()
	return result, nil
}

// maybeDispatchQueue starts queued tasks while slots are free. fromSession=true when called
// from a browser state callback: start in a new goroutine so a session never waits on itself
// (Python checks owns_current_thread for the same reason).
func (e *Engine) maybeDispatchQueue(fromSession bool) {
	e.mu.Lock()
	hasQueued := len(e.queue) > 0
	e.mu.Unlock()
	if !hasQueued || e.browser == nil || !e.browserHasCapacity() {
		return
	}
	if fromSession {
		e.background.Add(1)
		go func() {
			defer e.background.Done()
			e.dispatchAvailableQueued()
		}()
		return
	}
	e.dispatchAvailableQueued()
}

func last(l []any, n int) []any {
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return append([]any{}, l...)
}

func dropDebugLogs(l []any) []any {
	out := make([]any, 0, len(l))
	for _, v := range l {
		if m := AsMap(v); m != nil && jsonval.String(m["level"]) == "debug" {
			continue
		}
		out = append(out, v)
	}
	return out
}

// OnBrowserState is the browserapi.StateListener: persists live state into the task and run.
func (e *Engine) OnBrowserState(st browserapi.State) {
	bstate := browserapi.StateMap(st)
	e.onBrowserStateMap(bstate, true)
}

func (e *Engine) onBrowserStateMap(bstate M, fromSession bool) {
	tid := jsonval.String(bstate["task_id"])
	if tid == "" {
		return
	}
	runID := jsonval.String(bstate["run_id"])
	var notifyEvent []string
	isTerminal := false
	e.mu.Lock()
	if task, ok := e.tasks[tid]; ok {
		now := jsonval.NowISO()
		prev := jsonval.String(task["status"])
		newStatus := jsonval.String(bstate["status"])
		if newStatus == "" {
			newStatus = prev
		}
		isTerminal = TerminalStatuses[newStatus]
		task["status"] = newStatus
		task["detail"] = jsonval.String(bstate["detail"])
		task["current_stage"] = jsonval.String(bstate["current_stage"])
		task["completed_stages"] = copyList(bstate["completed_stages"])
		if ss := AsMap(bstate["stage_states"]); ss != nil {
			task["stage_states"] = CopyMap(ss)
		}
		if b, ok := bstate["blocker"]; ok {
			if bm := AsMap(b); bm != nil {
				task["blocker"] = CopyMap(bm)
			} else {
				task["blocker"] = b
			}
		}
		if isList(bstate["network_errors"]) {
			task["network_errors"] = last(AsList(bstate["network_errors"]), 25)
		}
		if jsonval.Bool(bstate["result_summary"]) {
			task["result_summary"] = jsonval.String(bstate["result_summary"])
		}
		if jsonval.Bool(bstate["error"]) {
			task["last_error"] = jsonval.String(bstate["error"])
		}
		task["updated_at"] = now
		if isTerminal {
			if !jsonval.Bool(task["finished_at"]) {
				task["finished_at"] = now
			}
		} else {
			task["finished_at"] = nil
		}
		if !isList(task["runs"]) {
			task["runs"] = []any{}
		}
		runs := AsList(task["runs"])
		target := runID
		if target == "" {
			target = jsonval.String(task["last_run_id"])
		}
		var matched M
		if target != "" {
			for _, r := range runs {
				if rm := AsMap(r); rm != nil && rm["run_id"] == target {
					matched = rm
					break
				}
			}
		}
		if matched == nil && len(runs) > 0 {
			matched = AsMap(runs[0])
		}
		if matched != nil {
			matched["status"] = newStatus
			matched["detail"] = jsonval.String(bstate["detail"])
			matched["current_stage"] = jsonval.String(bstate["current_stage"])
			matched["completed_stages"] = copyList(bstate["completed_stages"])
			if ss := AsMap(bstate["stage_states"]); ss != nil {
				matched["stage_states"] = CopyMap(ss)
			}
			if b, ok := bstate["blocker"]; ok {
				if bm := AsMap(b); bm != nil {
					matched["blocker"] = CopyMap(bm)
				} else {
					matched["blocker"] = b
				}
			}
			if isList(bstate["network_errors"]) {
				matched["network_errors"] = last(AsList(bstate["network_errors"]), 25)
			}
			if isList(bstate["log"]) {
				// Per-action debug lines are live-view only; keep them out of the persisted run log.
				matched["logs"] = last(dropDebugLogs(AsList(bstate["log"])), MaxRunLogs)
			}
			if isList(bstate["screenshots"]) {
				matched["screenshots"] = copyList(bstate["screenshots"])
			}
			if jsonval.Bool(bstate["result_summary"]) {
				matched["result_summary"] = jsonval.String(bstate["result_summary"])
			}
			if jsonval.Bool(bstate["error"]) {
				matched["error"] = jsonval.String(bstate["error"])
			}
			if isTerminal {
				if !jsonval.Bool(matched["finished_at"]) {
					matched["finished_at"] = now
				}
			} else {
				matched["finished_at"] = nil
			}
		}
		if ev, ok := StatusEvents[newStatus]; ok && prev != newStatus {
			notifyEvent = []string{ev, jsonval.String(task["name"]), jsonval.String(task["detail"]), jsonval.String(task["current_stage"])}
		}
		_ = e.mustSave()
	}
	e.mu.Unlock()

	e.Bus.Publish("browser", bstate)
	e.publishState()
	if notifyEvent != nil {
		e.emitTaskEvent(notifyEvent[0], notifyEvent[1], notifyEvent[2], notifyEvent[3])
	}
	if isTerminal {
		e.maybeDispatchQueue(fromSession)
		if e.CacheTrim != nil {
			e.CacheTrim.ScheduleWhenIdle()
		}
	}
}

func (e *Engine) stopAllSessions() {
	if e.browser == nil {
		return
	}
	_, _ = e.browser.Stop("")
}

func (e *Engine) PurgeAll(includeCards, includeResources bool) (M, error) {
	e.stopAllSessions()
	e.mu.Lock()
	e.queue = nil
	e.tasks = map[string]M{}
	e.runArchive = nil
	err := e.saveState()
	if err == nil && includeCards {
		err = e.Cards.PurgeAll()
	}
	if err == nil && includeResources {
		err = e.Resources.PurgeAll()
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	parts := []string{"all tasks"}
	if includeCards {
		parts = append(parts, "payment cards")
	}
	if includeResources {
		parts = append(parts, "resource vaults")
	}
	e.recordEvent("purged", "Purged "+strings.Join(parts, ", "), "", "info")
	snap, _ := e.BootstrapSnapshot()
	e.Bus.Publish("state", snap)
	return snap, nil
}

func (e *Engine) Events() ([]M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]M{}, e.events...), nil
}

func (e *Engine) hasDisplayPool() bool {
	if dp, ok := e.browser.(browserapi.DisplayPoolReporter); ok && e.browser != nil {
		return dp.HasDisplayPool()
	}
	return false
}

// BootstrapSnapshot is the full panel state.
func (e *Engine) BootstrapSnapshot() (M, error) {
	var solver M
	if e.SolverSettings != nil {
		solver = e.SolverSettings.PublicSettings()
	} else {
		solver = M{"ready": false, "provider": "", "model": ""}
	}
	proxies, _ := e.ListProxies()
	presets, _ := e.ListPresets()
	tasks, _ := e.ListTasks()
	events, _ := e.Events()
	if len(events) > 50 {
		events = events[:50]
	}
	var browser any
	if e.browser != nil {
		browser = browserapi.StateMap(e.browser.Snapshot(""))
	}
	var pool, notify, solverOut any
	if e.ProxyPool != nil {
		pool = e.ProxyPool.Snapshot()
	}
	if e.NotifyHub != nil {
		notify = e.NotifyHub.PublicSettings()
	}
	if e.SolverSettings != nil {
		solverOut = solver
	}
	ready := jsonval.Bool(solver["ready"])
	provider, model := "", ""
	if ready {
		provider, model = jsonval.String(solver["provider"]), jsonval.String(solver["model"])
	}
	singbox := false
	if e.ProxyPool != nil {
		if r := e.ProxyPool.SingBox(); r != nil {
			singbox = r.Available()
		}
	}
	stages := make([]any, len(StageMeta))
	for i, s := range StageMeta {
		stages[i] = s
	}
	return M{
		"stages":     stages,
		"catalog":    catalog.CatalogPayload(),
		"proxies":    proxies,
		"cards":      nonNil(e.Cards.ListCards()),
		"addresses":  nonNil(e.Resources.ListAddresses()),
		"phones":     nonNil(e.Resources.ListPhones()),
		"emails":     nonNil(e.Resources.ListEmails()),
		"presets":    presets,
		"tasks":      tasks,
		"browser":    browser,
		"sessions":   e.sessionsSnapshot(),
		"events":     events,
		"proxy_pool": pool,
		"notify":     notify,
		"solver":     solverOut,
		"features": M{
			"mailhub":                 e.Cfg.MailhubEnabled(),
			"captcha_solver":          ready,
			"captcha_provider":        provider,
			"captcha_model":           model,
			"novnc":                   e.Cfg.NovncURL != "" || e.hasDisplayPool(),
			"telegram":                e.Cfg.TelegramEnabled() || (e.NotifyHub != nil && e.NotifyHub.ChannelState("telegram") == "ok"),
			"bark":                    e.NotifyHub != nil && e.NotifyHub.ChannelState("bark") == "ok",
			"singbox":                 singbox,
			"default_proxy":           e.Cfg.BrowserProxyURL,
			"default_browser_kernel":  e.Cfg.BrowserKernel,
			"available_kernels":       e.availableKernels(),
			"scheduler":               e.SchedulerEnabled(),
			"max_concurrent_sessions": e.browserMaxConcurrent(),
		},
	}, nil
}

// ------------------------------------------------------------ Telegram compat

func (e *Engine) TelegramStatusText() string {
	tasks, _ := e.ListTasks()
	presets, _ := e.ListPresets()
	br := M{}
	if e.browser != nil {
		br = browserapi.StateMap(e.browser.Snapshot(""))
	}
	lines := []string{fmt.Sprintf("Helper Panel · Tasks: %d · Presets: %d · Cards: %d", len(tasks), len(presets), len(e.Cards.ListCards()))}
	if jsonval.Bool(br["task_id"]) {
		lines = append(lines, fmt.Sprintf("Active: %s / %s — %s", jsonval.String(br["status"]), jsonval.String(br["current_stage"]), jsonval.String(br["detail"])))
	} else {
		lines = append(lines, "No active browser task.")
	}
	if e.Cfg.PublicURL != "" {
		lines = append(lines, "Panel: "+e.Cfg.PublicURL)
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) activeTaskID() string {
	if e.browser == nil {
		return ""
	}
	if r, ok := e.browser.(browserapi.ActiveTaskReporter); ok {
		return r.ActiveTaskID()
	}
	if ids := e.browser.ActiveTaskIDs(); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func (e *Engine) TelegramResumeText() string {
	if e.browser != nil && e.browser.ActiveCount() > 0 {
		if tid := e.activeTaskID(); tid != "" {
			if _, err := e.ResumeTask(tid, false); err != nil {
				return fmt.Sprintf("Failed to resume task %s: %s", tid, err)
			}
			return fmt.Sprintf("Resumed active task %s.", tid)
		}
	}
	return "Use the web panel to manage or resume tasks."
}

func (e *Engine) TelegramPauseText() string {
	if e.browser != nil && e.browser.ActiveCount() > 0 {
		if tid := e.activeTaskID(); tid != "" {
			if _, err := e.PauseTask(tid); err != nil {
				return fmt.Sprintf("Failed to pause task %s: %s", tid, err)
			}
			return fmt.Sprintf("Paused active task %s.", tid)
		}
		e.stopAllSessions()
		return "Stopped active browser session."
	}
	return "No active browser task."
}

func (e *Engine) TelegramPurgeText() string {
	_, _ = e.PurgeAll(false, false)
	return "Purged all task data."
}

// BrowserIdle reports no active or starting browser session (the cache trimmer's is_idle).
func (e *Engine) BrowserIdle() bool { return len(e.browserBusyTaskIDs()) == 0 }
