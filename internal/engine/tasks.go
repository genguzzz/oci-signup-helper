package engine

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/scheduler"
)

// resources.EMAIL_RE and clean_phone_digits (duplicated to keep the engine free of the vault type).
var (
	emailRE    = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	nonDigitRE = regexp.MustCompile(`\D`)
)

func cleanPhoneDigits(raw string) string {
	return nonDigitRE.ReplaceAllString(strings.TrimSpace(raw), "")
}

type sanitized struct {
	name, cardID, proxyURL, browserKernel, presetID string
	profile, options, schedule                      M
}

func (e *Engine) sanitizeTaskPayload(raw M, existing M) (*sanitized, error) {
	if raw == nil {
		return nil, &ValidationError{"task payload must be a JSON object"}
	}
	var presetID string
	if v, ok := raw["preset_id"]; ok {
		presetID = jsonval.String(v)
	} else if existing != nil {
		presetID = jsonval.String(existing["preset_id"])
	}
	presetID = strings.TrimSpace(presetID)

	var presetDefaults M
	if presetID != "" && existing == nil {
		presetDefaults = e.Resources.GetPreset(presetID)
		if presetDefaults == nil {
			return nil, &ValidationError{"selected preset does not exist: " + presetID}
		}
	}
	srcProfile := AsMap(raw["profile"])
	if srcProfile == nil {
		srcProfile = raw
	}
	var prevProfile M
	if existing != nil {
		prevProfile = AsMap(existing["profile"])
	} else if presetDefaults != nil {
		prevProfile = AsMap(presetDefaults["profile"])
	}
	if prevProfile == nil {
		prevProfile = M{}
	}
	profile := M{}
	for _, key := range ProfileFields {
		var val string
		if v, ok := srcProfile[key]; ok && v != nil && (existing != nil || presetDefaults == nil || strings.TrimSpace(jsonval.String(v)) != "") {
			val = strings.TrimSpace(jsonval.String(v))
		} else {
			val = strings.TrimSpace(jsonval.String(prevProfile[key]))
		}
		profile[key] = val
	}
	if profile["country"] == "" {
		profile["country"] = "United States"
	}
	if profile["account_type"] == "" {
		profile["account_type"] = "Individual"
	}
	if profile["home_region"] == "" {
		profile["home_region"] = "US West (San Jose)"
	}
	if profile["password"] == "" {
		profile["password"] = catalog.GenerateAutoPassword(16)
	}
	cdef := catalog.CountryDefaults(profile["country"].(string))
	if profile["locale"] == "" {
		profile["locale"] = cdef["locale"]
	}
	// timezone_id is left empty on purpose when the user did not set one: the browser then aligns
	// the timezone to the proxy exit IP, keeping timezone consistent with where the proxy exits
	// (see internal/browser buildFingerprint). An explicit value still wins.
	var missing []string
	for _, k := range RequiredFields {
		if !jsonval.Bool(profile[k]) {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, &ValidationError{"missing required fields: " + strings.Join(missing, ", ")}
	}
	email := profile["email"].(string)
	if !strings.Contains(email, "@") || !strings.Contains(strings.SplitN(email, "@", 2)[1], ".") {
		return nil, &ValidationError{"invalid email address format"}
	}
	if n := utf8.RuneCountInString(profile["password"].(string)); n < 8 || n > 40 {
		return nil, &ValidationError{"password must be 8-40 characters"}
	}
	if err := catalog.CheckLocaleTimezone(profile["locale"].(string), profile["timezone_id"].(string)); err != nil {
		return nil, &ValidationError{err.Error()}
	}

	var cardID string
	switch {
	case has(raw, "card_id"):
		cardID = strings.TrimSpace(jsonval.String(raw["card_id"]))
	case existing != nil:
		cardID = strings.TrimSpace(jsonval.String(existing["card_id"]))
	case presetDefaults != nil:
		cardID = strings.TrimSpace(jsonval.String(presetDefaults["card_id"]))
	}
	if cardID != "" && e.Cards.GetPublic(cardID) == nil {
		return nil, &ValidationError{"selected payment card does not exist: " + cardID}
	}

	var proxyURL string
	switch {
	case has(raw, "proxy_url"):
		u, err := config.ValidateLoopbackProxyURL(jsonval.String(raw["proxy_url"]), true, e.Cfg.AllowNonLocal)
		if err != nil {
			return nil, &ValidationError{err.Error()}
		}
		proxyURL = u
	case existing != nil:
		proxyURL = jsonval.String(existing["proxy_url"])
	case presetDefaults != nil:
		proxyURL = jsonval.String(presetDefaults["proxy_url"])
	default:
		proxyURL = e.Cfg.BrowserProxyURL
	}

	var browserKernel string
	switch {
	case has(raw, "browser_kernel"):
		k, err := catalog.NormalizeBrowserKernel(jsonval.String(raw["browser_kernel"]), true)
		if err != nil {
			return nil, &ValidationError{err.Error()}
		}
		browserKernel = k
	case existing != nil:
		browserKernel = strings.TrimSpace(jsonval.String(existing["browser_kernel"]))
	case presetDefaults != nil:
		browserKernel = strings.TrimSpace(jsonval.String(presetDefaults["browser_kernel"]))
	}

	var prevOpts M
	if existing != nil {
		prevOpts = AsMap(existing["options"])
	} else if presetDefaults != nil {
		prevOpts = AsMap(presetDefaults["options"])
	}
	if prevOpts == nil {
		prevOpts = M{}
	}
	srcOpts := AsMap(raw["options"])
	if srcOpts == nil {
		srcOpts = raw
	}
	options := M{}
	for _, k := range []string{"auto_solve_captcha", "auto_email_verify", "auto_submit_payment", "auto_start_trial"} {
		var v any = true
		if pv, ok := prevOpts[k]; ok {
			v = pv
		}
		if sv, ok := srcOpts[k]; ok {
			v = sv
		}
		options[k] = jsonval.Bool(v)
	}

	var schedule M
	var err error
	var existingSched M
	if existing != nil {
		existingSched = AsMap(existing["schedule"])
	}
	if v, ok := raw["schedule"]; ok && v != nil {
		schedule, err = scheduler.NormalizeSchedule(v, existingSched, time.Time{})
	} else if existing != nil {
		schedule, err = scheduler.NormalizeSchedule(nil, existingSched, time.Time{})
	} else {
		schedule = scheduler.DefaultSchedule()
	}
	if err != nil {
		return nil, err
	}

	var name string
	switch {
	case has(raw, "name") && strings.TrimSpace(jsonval.String(raw["name"])) != "":
		name = strings.TrimSpace(jsonval.String(raw["name"]))
	case existing != nil && strings.TrimSpace(jsonval.String(existing["name"])) != "":
		name = strings.TrimSpace(jsonval.String(existing["name"]))
	case presetDefaults != nil && strings.TrimSpace(jsonval.String(presetDefaults["name"])) != "":
		name = strings.TrimSpace(jsonval.String(presetDefaults["name"]))
	default:
		name = fmt.Sprintf("%s (%s)", profile["account_name"], profile["home_region"])
	}
	return &sanitized{
		name: jsonval.TruncRunes(name, 100), profile: profile, cardID: cardID, proxyURL: proxyURL,
		browserKernel: browserKernel, options: options, presetID: presetID, schedule: schedule,
	}, nil
}

func copyList(v any) []any {
	l := AsList(v)
	out := make([]any, len(l))
	copy(out, l)
	return out
}

func (e *Engine) taskView(task M) M {
	out := CopyMap(task)
	cid := jsonval.String(out["card_id"])
	out["card_summary"] = e.cardSummary(cid)
	out["profile"] = CopyMap(AsMap(task["profile"]))
	out["options"] = CopyMap(AsMap(task["options"]))
	if s := AsMap(task["schedule"]); len(s) > 0 {
		out["schedule"] = CopyMap(s)
	} else {
		out["schedule"] = scheduler.DefaultSchedule()
	}
	out["stage_states"] = CopyMap(AsMap(task["stage_states"]))
	out["completed_stages"] = copyList(task["completed_stages"])
	runs := []any{}
	for _, r := range AsList(task["runs"]) {
		runs = append(runs, CopyMap(AsMap(r)))
	}
	out["runs"] = runs
	out["tags"] = tagsAny(NormalizeTags(task["tags"]))
	brand := ""
	if c, ok := out["card_summary"].(M); ok {
		brand = jsonval.String(c["brand"])
	}
	facets := RunMeta(task, brand)
	f := M{}
	for _, k := range []string{"email", "address", "country", "home_region", "proxy", "card_brand"} {
		f[k] = facets[k]
	}
	out["facets"] = f
	return out
}

func (e *Engine) ListTasks() ([]M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ordered := e.tasksInOrderUnlocked()
	// Newest first; equal created_at keeps the id order (Python: stable sort, reverse=True).
	sort.SliceStable(ordered, func(i, j int) bool {
		return jsonval.String(ordered[i]["created_at"]) > jsonval.String(ordered[j]["created_at"])
	})
	out := make([]M, 0, len(ordered))
	for _, t := range ordered {
		out = append(out, e.taskView(t))
	}
	return out, nil
}

func (e *Engine) GetTask(taskID string) (M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.tasks[taskID]
	if !ok {
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	return e.taskView(t), nil
}

// ListRunHistory returns every known run across tasks, live and archived, newest first.
func (e *Engine) ListRunHistory() ([]M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var live []M
	for _, t := range e.tasksInOrderUnlocked() {
		for _, r := range AsList(t["runs"]) {
			if rm := AsMap(r); rm != nil && jsonval.Bool(rm["run_id"]) {
				live = append(live, SummarizeRun(rm, t))
			}
		}
	}
	// Tasks are visited oldest first and MergeHistory's sort is stable, so runs with equal
	// started_at keep a deterministic order.
	return MergeHistory(live, e.runArchive), nil
}

func (e *Engine) GetTaskRun(taskID, runID string) (M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.tasks[taskID]
	if !ok {
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	for _, r := range AsList(t["runs"]) {
		if rm := AsMap(r); rm != nil && rm["run_id"] == runID {
			out := CopyMap(rm)
			out["task_id"] = taskID
			out["task_name"] = jsonval.String(t["name"])
			return out, nil
		}
	}
	return nil, &NotFoundError{"run not found: " + runID}
}

func (e *Engine) GetTaskRuns(taskID string) ([]M, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.tasks[taskID]
	if !ok {
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	out := []M{}
	for _, r := range AsList(t["runs"]) {
		out = append(out, CopyMap(AsMap(r)))
	}
	return out, nil
}

func (e *Engine) CreateTask(payload M) (M, error) {
	s, err := e.sanitizeTaskPayload(payload, nil)
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	var tags any
	if payload != nil {
		tags = payload["tags"]
	}
	task := M{
		"id": TokenHex(6), "name": s.name, "tags": tagsAny(NormalizeTags(tags)), "preset_id": s.presetID,
		"status": "draft", "detail": "Ready to start", "current_stage": "", "completed_stages": []any{},
		"stage_states": M{}, "blocker": nil, "schedule": s.schedule, "runs": []any{}, "last_run_id": "",
		"profile": s.profile, "card_id": s.cardID, "proxy_url": s.proxyURL, "browser_kernel": s.browserKernel, "options": s.options,
		"result_summary": "", "last_error": "", "last_email_check": nil,
		"created_at": now, "updated_at": now, "started_at": nil, "finished_at": nil,
	}
	e.mu.Lock()
	e.tasks[task["id"].(string)] = task
	err = e.saveState()
	view := e.taskView(task)
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if autoSave(payload) {
		e.autoSaveProfileResources(s.profile)
	}
	e.recordEvent("task_created", "Created task: "+s.name, task["id"].(string), "info")
	e.publishState()
	return view, nil
}

func (e *Engine) UpdateTask(taskID string, payload M) (M, error) {
	e.mu.Lock()
	existing, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	if st := jsonval.String(existing["status"]); st == "starting" || st == "running" {
		e.mu.Unlock()
		return nil, &ConflictError{"Task is currently running; stop it before editing"}
	}
	s, err := e.sanitizeTaskPayload(payload, existing)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	existing["name"] = s.name
	if payload != nil && has(payload, "tags") {
		existing["tags"] = tagsAny(NormalizeTags(payload["tags"]))
	}
	existing["preset_id"] = s.presetID
	existing["profile"] = s.profile
	existing["card_id"] = s.cardID
	existing["proxy_url"] = s.proxyURL
	existing["browser_kernel"] = s.browserKernel
	existing["options"] = s.options
	existing["schedule"] = s.schedule
	existing["updated_at"] = jsonval.NowISO()
	err = e.saveState()
	view := e.taskView(existing)
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if autoSave(payload) {
		e.autoSaveProfileResources(s.profile)
	}
	e.recordEvent("task_updated", "Updated task: "+s.name, taskID, "info")
	e.publishState()
	return view, nil
}

func (e *Engine) UpdateTaskSchedule(taskID string, schedulePayload any) (M, error) {
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	sched, err := scheduler.NormalizeSchedule(schedulePayload, AsMap(task["schedule"]), time.Time{})
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	task["schedule"] = sched
	task["updated_at"] = jsonval.NowISO()
	if !jsonval.Bool(sched["enabled"]) && containsStr(e.queue, taskID) {
		e.queue = removeStr(e.queue, taskID)
		if task["status"] == "queued" {
			task["status"] = "draft"
			task["detail"] = "Schedule disabled"
		}
	}
	err = e.saveState()
	name := jsonval.String(task["name"])
	if name == "" {
		name = taskID
	}
	view := e.taskView(task)
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	e.recordEvent("schedule_updated", fmt.Sprintf("Updated schedule for %s: mode=%s enabled=%s", name, jsonval.String(sched["mode"]), jsonval.String(sched["enabled"])), taskID, "info")
	e.publishState()
	return view, nil
}

func (e *Engine) CloneTask(taskID string) (M, error) {
	e.mu.Lock()
	src, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	payload := M{
		"name":      fmt.Sprintf("%s (Copy)", jsonval.String(src["name"])),
		"tags":      copyList(src["tags"]),
		"preset_id": getOr(src, "preset_id", ""),
		"profile":   CopyMap(AsMap(src["profile"])),
		"card_id":        getOr(src, "card_id", ""),
		"proxy_url":      getOr(src, "proxy_url", ""),
		"browser_kernel": getOr(src, "browser_kernel", ""),
		"options":        CopyMap(AsMap(src["options"])),
		"schedule":  scheduler.DefaultSchedule(),
	}
	e.mu.Unlock()
	return e.CreateTask(payload)
}

func (e *Engine) TaskToPreset(taskID, name, description string, extractResources bool) (M, error) {
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	profile := CopyMap(AsMap(task["profile"]))
	cardID := jsonval.String(task["card_id"])
	proxyURL := jsonval.String(task["proxy_url"])
	browserKernel := jsonval.String(task["browser_kernel"])
	options := CopyMap(AsMap(task["options"]))
	presetName := strings.TrimSpace(name)
	if presetName == "" {
		presetName = fmt.Sprintf("%s Preset", jsonval.String(getOr(task, "name", "Preset")))
	}
	presetDesc := strings.TrimSpace(description)
	e.mu.Unlock()

	var emailID, phoneID, addressID string
	if extractResources {
		emailID, phoneID, addressID = e.autoSaveProfileResources(profile)
	}
	return e.CreatePreset(M{
		"name": presetName, "description": presetDesc, "profile": profile, "card_id": cardID,
		"address_id": addressID, "phone_id": phoneID, "email_id": emailID, "proxy_url": proxyURL,
		"browser_kernel": browserKernel, "options": options, "auto_save_resources": extractResources,
	})
}

func (e *Engine) hasBrowserSession(taskID string) bool {
	if e.browser == nil {
		return false
	}
	if containsStr(e.browserActiveTaskIDs(), taskID) {
		return true
	}
	return e.sessionSnapshot(taskID)["task_id"] == taskID
}

func (e *Engine) DeleteTask(taskID string) error {
	e.mu.Lock()
	if _, ok := e.tasks[taskID]; !ok {
		e.mu.Unlock()
		return &NotFoundError{"task not found: " + taskID}
	}
	e.queue = removeStr(e.queue, taskID)
	e.mu.Unlock()
	if e.hasBrowserSession(taskID) {
		// Like Python, keep the task when its browser could not be stopped: deleting it would
		// orphan a running session that nothing references any more.
		if _, err := e.browser.Stop(taskID); err != nil {
			return err
		}
	}
	e.mu.Lock()
	if removed, ok := e.tasks[taskID]; ok {
		delete(e.tasks, taskID)
		e.archiveRunsUnlocked(removed, AsList(removed["runs"]))
	}
	err := e.saveState()
	e.mu.Unlock()
	if err != nil {
		return err
	}
	e.recordEvent("task_deleted", "Deleted task "+taskID, taskID, "info")
	e.publishState()
	return nil
}

// ------------------------------------------------------------ live execution & stage controls

func (e *Engine) FocusBrowserSession(taskID string) (M, error) {
	if e.browser == nil {
		return nil, &ValidationError{"Browser engine is not enabled"}
	}
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return nil, &ValidationError{"task_id is required"}
	}
	st, err := e.browser.Focus(tid)
	if err != nil {
		return nil, &NotFoundError{"browser session not found for task: " + tid}
	}
	snap := browserapi.StateMap(st)
	e.Bus.Publish("browser", snap)
	e.publishState()
	return snap, nil
}

// StartTask starts a browser session for the task. trigger "" means "manual".
func (e *Engine) StartTask(taskID, startStage, trigger string) (M, error) {
	if e.browser == nil {
		return nil, &ValidationError{"Browser engine is not enabled"}
	}
	if trigger == "" {
		trigger = "manual"
	}
	stageClean := CanonicalStage(startStage)
	if stageClean != "" && !ValidStageIDs[stageClean] {
		return nil, &ValidationError{"invalid start_stage: " + stageClean}
	}
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	busy := e.busyUnlocked()
	if busy[taskID] {
		e.mu.Unlock()
		return nil, &ConflictError{"This task is already active in a browser session"}
	}
	maxConc := e.browserMaxConcurrent()
	if len(busy) >= maxConc {
		e.mu.Unlock()
		return nil, &ConflictError{fmt.Sprintf("Maximum concurrent browser sessions (%d) reached; stop a session before starting a new task", maxConc)}
	}
	var cardSecret M
	cid := jsonval.String(task["card_id"])
	if cid != "" {
		cardSecret = e.Cards.GetSecret(cid)
		if cardSecret == nil {
			e.mu.Unlock()
			return nil, &ValidationError{"Associated payment card no longer exists; please select another card"}
		}
	}
	e.queue = removeStr(e.queue, taskID)
	e.starting[taskID] = true

	nowT := time.Now().UTC()
	now := jsonval.FormatISO(nowT)
	runID := fmt.Sprintf("run-%s-%s", nowT.Format("20060102-150405"), TokenHex(3))
	effective := stageClean
	if effective == "" {
		effective = "stage1_basic"
	}
	brand := ""
	if cardSecret != nil {
		brand = jsonval.String(cardSecret["brand"])
	}
	run := M{
		"run_id": runID, "task_id": taskID, "trigger": trigger, "start_stage": effective,
		"status": "starting", "detail": "Starting browser session...", "current_stage": effective,
		"completed_stages": []any{}, "stage_states": M{}, "blocker": nil, "logs": []any{},
		"screenshots": []any{}, "result_summary": "", "error": "", "started_at": now,
		"finished_at": nil, "meta": RunMeta(task, brand),
	}
	runs := append([]any{run}, AsList(task["runs"])...)
	if len(runs) > MaxRunsPerTask {
		e.archiveRunsUnlocked(task, runs[MaxRunsPerTask:])
		runs = runs[:MaxRunsPerTask]
	}
	task["runs"] = runs
	task["last_run_id"] = runID
	task["status"] = "starting"
	// One signup attempt is one device: a run that resumes part-way keeps the task's fingerprint
	// seed; a run from the first stage is a new attempt and gets a new one.
	seed, _ := jsonval.Int(task["fingerprint_seed"])
	if stageClean == "" || stageClean == FirstStage || seed < browserapi.FingerprintSeedMin || seed > browserapi.FingerprintSeedMax {
		seed = browserapi.FingerprintSeedMin + rand.IntN(browserapi.FingerprintSeedMax-browserapi.FingerprintSeedMin+1)
	}
	task["fingerprint_seed"] = seed
	task["detail"] = "Starting browser session..."
	task["current_stage"] = effective
	task["completed_stages"] = []any{}
	task["stage_states"] = M{}
	task["blocker"] = nil
	task["result_summary"] = ""
	task["last_error"] = ""
	task["started_at"] = now
	task["finished_at"] = nil
	task["updated_at"] = now
	_ = e.mustSave()

	profile := browserapi.Profile{}
	for k, v := range AsMap(task["profile"]) {
		profile[k] = jsonval.String(v)
	}
	opts := browserapi.Options{}
	for k, v := range AsMap(task["options"]) {
		opts[k] = v
	}
	proxyURL := jsonval.String(task["proxy_url"])
	browserKernel := strings.TrimSpace(jsonval.String(task["browser_kernel"]))
	taskName := jsonval.String(task["name"])
	e.mu.Unlock()

	suffix := ""
	if stageClean != "" {
		suffix = " from " + stageClean
	}
	e.recordEvent("task_started", fmt.Sprintf("Started task (%s): %s%s", trigger, taskName, suffix), taskID, "info")
	var card browserapi.Card
	if cardSecret != nil {
		card = browserapi.Card(cardSecret)
	}
	_, err := e.browser.Start(browserapi.StartRequest{
		TaskID: taskID, RunID: runID, StartStage: stageClean, Profile: profile, Card: card,
		Options: opts, ProxyURL: proxyURL, FingerprintSeed: seed, BrowserKernel: browserKernel,
	})
	e.mu.Lock()
	delete(e.starting, taskID)
	e.mu.Unlock()
	if err != nil {
		e.failStart(taskID, runID, err)
		// Python maps the manager's RuntimeError (no free slot, or the task already has a
		// session) to ConflictError and re-raises everything else. Only conflicts are re-queued
		// by the scheduler, so a persistent launch failure must not become one.
		var ce *ConflictError
		if errors.As(err, &ce) {
			return nil, err
		}
		if errors.Is(err, browserapi.ErrNoSlot) {
			return nil, &ConflictError{err.Error()}
		}
		return nil, err
	}
	if cid != "" {
		e.Cards.MarkUsed(cid)
	}
	e.emitTaskEvent(EvStarted, taskName, "", effective)
	e.publishState()
	return e.GetTask(taskID)
}

func (e *Engine) failStart(taskID, runID string, exc error) {
	now := jsonval.NowISO()
	message := fmt.Sprintf("Browser start failed: %s", exc)
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	if !ok {
		e.mu.Unlock()
		return
	}
	task["status"] = "error"
	task["detail"] = message
	task["last_error"] = exc.Error()
	task["finished_at"] = now
	task["updated_at"] = now
	if runs := AsList(task["runs"]); len(runs) > 0 {
		if run := AsMap(runs[0]); run != nil && run["run_id"] == runID {
			run["status"] = "error"
			run["detail"] = message
			run["error"] = exc.Error()
			run["finished_at"] = now
		}
	}
	_ = e.mustSave()
	name := jsonval.String(task["name"])
	if name == "" {
		name = taskID
	}
	e.mu.Unlock()
	e.recordEvent("task_error", message, taskID, "error")
	e.emitTaskEvent(EvFailed, name, message, "")
	e.publishState()
}

func (e *Engine) StopTask(taskID string) (M, error) {
	e.mu.Lock()
	if _, ok := e.tasks[taskID]; !ok {
		e.mu.Unlock()
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	e.queue = removeStr(e.queue, taskID)
	e.mu.Unlock()
	if e.hasBrowserSession(taskID) {
		// Like Python, a failed stop aborts before the task is marked stopped.
		if _, err := e.browser.Stop(taskID); err != nil {
			return nil, err
		}
	}
	stoppedName := ""
	e.mu.Lock()
	if task, ok := e.tasks[taskID]; ok {
		st := jsonval.String(task["status"])
		if st != "completed" && st != "failed" {
			if st != "stopped" {
				stoppedName = jsonval.String(task["name"])
				if stoppedName == "" {
					stoppedName = taskID
				}
			}
			now := jsonval.NowISO()
			task["status"] = "stopped"
			task["detail"] = "Stopped manually"
			task["blocker"] = nil
			task["finished_at"] = now
			task["updated_at"] = now
			if runs := AsList(task["runs"]); len(runs) > 0 {
				if run := AsMap(runs[0]); run != nil && run["run_id"] == task["last_run_id"] {
					run["status"] = "stopped"
					run["detail"] = "Stopped manually"
					run["blocker"] = nil
					if !jsonval.Bool(run["finished_at"]) {
						run["finished_at"] = now
					}
				}
			}
			_ = e.mustSave()
		}
	}
	e.mu.Unlock()
	e.recordEvent("task_stopped", "Stopped task "+taskID, taskID, "info")
	if stoppedName != "" {
		e.emitTaskEvent(EvStopped, stoppedName, "已手动停止", "")
	}
	e.publishState()
	e.maybeDispatchQueue(false)
	return e.GetTask(taskID)
}

func (e *Engine) requireLiveSession(taskID string, allowTerminal bool) (M, error) {
	if e.browser == nil {
		return nil, &ValidationError{"Browser engine is not enabled"}
	}
	e.mu.Lock()
	_, ok := e.tasks[taskID]
	e.mu.Unlock()
	if !ok {
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	snap := e.sessionSnapshot(taskID)
	tid, status := jsonval.String(snap["task_id"]), jsonval.String(snap["status"])
	if allowTerminal {
		if tid != taskID || status == "" || status == "idle" || status == "closed" {
			return nil, &ConflictError{"No live browser session exists for this task"}
		}
	} else if !containsStr(e.browserActiveTaskIDs(), taskID) && !(tid == taskID && ActiveStatuses[status]) {
		return nil, &ConflictError{"This task does not have an active browser session"}
	}
	return snap, nil
}

func (e *Engine) syncIfReturned(st browserapi.State, taskID string) {
	if st.TaskID != taskID {
		return
	}
	e.mu.Lock()
	task, ok := e.tasks[taskID]
	needs := ok && (jsonval.String(task["status"]) != st.Status || jsonval.String(task["detail"]) != st.Detail || jsonval.String(task["current_stage"]) != st.CurrentStage)
	e.mu.Unlock()
	if needs {
		e.OnBrowserState(st)
	}
}

func (e *Engine) PauseTask(taskID string) (M, error) {
	if _, err := e.requireLiveSession(taskID, false); err != nil {
		return nil, err
	}
	st, err := e.browser.Pause(taskID)
	if err != nil {
		return nil, err
	}
	e.syncIfReturned(st, taskID)
	e.recordEvent("task_paused", "Paused task "+taskID, taskID, "info")
	e.publishState()
	return e.GetTask(taskID)
}

func (e *Engine) ResumeTask(taskID string, advance bool) (M, error) {
	if _, err := e.requireLiveSession(taskID, false); err != nil {
		return nil, err
	}
	st, err := e.browser.Resume(taskID, advance)
	if err != nil {
		return nil, err
	}
	e.syncIfReturned(st, taskID)
	mode := ""
	if advance {
		mode = " (advance stage)"
	}
	e.recordEvent("task_resumed", fmt.Sprintf("Resumed task %s%s", taskID, mode), taskID, "info")
	e.publishState()
	return e.GetTask(taskID)
}

func (e *Engine) RetryTaskStage(taskID, stageID string) (M, error) {
	if e.browser == nil {
		return nil, &ValidationError{"Browser engine is not enabled"}
	}
	stageClean := CanonicalStage(stageID)
	if stageClean != "" && !ValidStageIDs[stageClean] {
		return nil, &ValidationError{"invalid stage_id: " + stageClean}
	}
	e.mu.Lock()
	_, ok := e.tasks[taskID]
	e.mu.Unlock()
	if !ok {
		return nil, &NotFoundError{"task not found: " + taskID}
	}
	snap := e.sessionSnapshot(taskID)
	live := map[string]bool{"starting": true, "running": true, "paused": true, "awaiting_human": true, "completed": true, "failed": true, "error": true}
	if jsonval.String(snap["task_id"]) == taskID && live[jsonval.String(snap["status"])] {
		st, err := e.browser.RetryStage(taskID, stageClean)
		if err != nil {
			return nil, err
		}
		e.syncIfReturned(st, taskID)
		label := stageClean
		if label == "" {
			label = jsonval.String(snap["current_stage"])
		}
		if label == "" {
			label = "current stage"
		}
		e.recordEvent("stage_retried", fmt.Sprintf("Retrying stage %s for task %s", label, taskID), taskID, "info")
		e.publishState()
		return e.GetTask(taskID)
	}
	if e.browserHasCapacity() {
		s := stageClean
		if s == "" {
			s = "stage1_basic"
		}
		return e.StartTask(taskID, s, "retry")
	}
	return nil, &ConflictError{fmt.Sprintf("Maximum concurrent browser sessions (%d) reached; stop a session before retrying this task", e.browserMaxConcurrent())}
}

func (e *Engine) SkipTaskStage(taskID, stageID string) (M, error) {
	stageClean := CanonicalStage(stageID)
	if stageClean != "" && !ValidStageIDs[stageClean] {
		return nil, &ValidationError{"invalid stage_id: " + stageClean}
	}
	snap, err := e.requireLiveSession(taskID, false)
	if err != nil {
		return nil, err
	}
	st, serr := e.browser.SkipStage(taskID, stageClean)
	if serr != nil {
		return nil, serr
	}
	e.syncIfReturned(st, taskID)
	label := stageClean
	if label == "" {
		label = jsonval.String(snap["current_stage"])
	}
	if label == "" {
		label = "current stage"
	}
	e.recordEvent("stage_skipped", fmt.Sprintf("Skipped stage %s for task %s", label, taskID), taskID, "info")
	e.publishState()
	return e.GetTask(taskID)
}

func (e *Engine) CaptureTaskScreenshot(taskID, label, caption string) (M, error) {
	if _, err := e.requireLiveSession(taskID, true); err != nil {
		return nil, err
	}
	l := strings.TrimSpace(label)
	if l == "" {
		l = "manual"
	}
	c := strings.TrimSpace(caption)
	if c == "" {
		c = "Manual snapshot"
	}
	meta, err := e.browser.TakeMilestoneScreenshot(taskID, l, c)
	if err != nil || len(meta) == 0 {
		return nil, &ConflictError{"Unable to capture screenshot right now"}
	}
	e.mu.Lock()
	if task, ok := e.tasks[taskID]; ok {
		if runs := AsList(task["runs"]); len(runs) > 0 {
			if run := AsMap(runs[0]); run != nil {
				shots := copyList(run["screenshots"])
				dup := false
				for _, s := range shots {
					if sm := AsMap(s); sm != nil && sm["url"] == meta["url"] && sm["filename"] == meta["filename"] {
						dup = true
					}
				}
				if !dup {
					run["screenshots"] = append(shots, meta)
					_ = e.mustSave()
				}
			}
		}
	}
	e.mu.Unlock()
	if label == "" {
		label = "manual"
	}
	e.recordEvent("screenshot_captured", fmt.Sprintf("Captured screenshot (%s) for task %s", label, taskID), taskID, "info")
	e.publishState()
	return meta, nil
}
