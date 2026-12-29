package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/sso"
	"github.com/genguzzz/oci-signup-helper/internal/version"
)

// errHandled: the handler already sent its response (Python "return" after _send_*).
var errHandled = errors.New("handled")

// try runs fn like the try/except around the API routes: errors and panics go to _send_api_error.
func (q *request) try(method string, fn func() error) {
	defer func() {
		if rec := recover(); rec != nil {
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			q.sendAPIError(method, q.path, fmt.Errorf("panic: %v", rec))
		}
	}()
	if err := fn(); err != nil && !errors.Is(err, errHandled) {
		q.sendAPIError(method, q.path, err)
	}
}

// withState sends {...fields, "state": bootstrap_snapshot()}.
func (q *request) withState(status int, fields map[string]any) error {
	state, err := q.s.Engine.BootstrapSnapshot()
	if err != nil {
		return err
	}
	fields["state"] = state
	q.sendJSON(status, fields)
	return nil
}

// withPresets sends {...fields, "presets": list_presets(), "state": bootstrap_snapshot()}.
func (q *request) withList(status int, fields map[string]any, key string, list func() ([]map[string]any, error)) error {
	items, err := list()
	if err != nil {
		return err
	}
	fields[key] = nonNilList(items)
	return q.withState(status, fields)
}

func nonNilList(v []map[string]any) []map[string]any {
	if v == nil {
		return []map[string]any{}
	}
	return v
}

func (q *request) taskState(status int, task map[string]any, err error) error {
	if err != nil {
		return err
	}
	return q.withState(status, map[string]any{"task": task})
}

func (q *request) publishState() error {
	snap, err := q.s.Engine.BootstrapSnapshot()
	if err != nil {
		return err
	}
	q.s.Engine.Publish("state", snap)
	return nil
}

func (q *request) pool() error {
	if !q.s.Engine.HasProxyPool() {
		return validationError("proxy pool is not enabled")
	}
	return nil
}

func (q *request) solverSettings() (browserapi.SolverSettings, error) {
	st := q.s.Engine.Solver()
	if st == nil {
		return nil, validationError("the browser is disabled, so there is no captcha solver")
	}
	return st, nil
}

func (q *request) hub() error {
	if !q.s.Engine.HasNotifyHub() {
		return validationError("notifications are not enabled")
	}
	return nil
}

func statesList(states []browserapi.State) []map[string]any {
	out := make([]map[string]any, 0, len(states))
	for _, st := range states {
		out = append(out, browserapi.StateMap(st))
	}
	return out
}

// ------------------------------------------------------------------ GET

func (q *request) doGET() {
	path := q.path
	if path == "/healthz" {
		q.sendBody(200, "text/plain; charset=utf-8", "", []byte("ok"), false, nil)
		return
	}
	if path == "/api/me" {
		if !q.requireAuth() {
			return
		}
		q.sendJSON(200, map[string]any{"ok": true, "version": version.Version()})
		return
	}
	if strings.HasPrefix(path, "/novnc/") || path == "/novnc" {
		if !q.requireAuth() {
			return
		}
		q.proxyNovnc(path, q.query)
		return
	}
	if path == sso.Path || strings.HasPrefix(path, sso.Path+"/") {
		q.s.sso.ServeHTTP(q.w, q.r)
		return
	}
	if strings.HasPrefix(path, "/api/") {
		if !q.requireAuth() {
			return
		}
		q.try("GET", q.apiGET)
		return
	}
	q.serveStatic(path)
}

func (q *request) apiGET() error {
	path, eng := q.path, q.s.Engine
	send := func(key string, v any, err error) error {
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{key: v})
		return nil
	}
	sendList := func(key string, v []map[string]any, err error) error {
		return send(key, nonNilList(v), err)
	}
	sendMap := func(v map[string]any, err error) error {
		if err != nil {
			return err
		}
		q.sendJSON(200, v)
		return nil
	}

	if path == "/api/bootstrap" {
		return sendMap(eng.BootstrapSnapshot())
	}

	// ---- Tasks ----
	if path == "/api/tasks" {
		v, err := eng.ListTasks()
		return sendList("tasks", v, err)
	}
	if strings.HasPrefix(path, "/api/tasks/") {
		parts := splitNonEmpty(path[len("/api/tasks/"):])
		if len(parts) == 1 {
			return sendMap(eng.GetTask(parts[0]))
		}
		if len(parts) == 2 && parts[1] == "runs" {
			v, err := eng.GetTaskRuns(parts[0])
			return sendList("runs", v, err)
		}
		if len(parts) == 3 && parts[1] == "runs" {
			return sendMap(eng.GetTaskRun(parts[0], parts[2]))
		}
	}

	// ---- Aggregated run history ----
	if path == "/api/runs" {
		v, err := eng.ListRunHistory()
		return sendList("runs", v, err)
	}

	// ---- Presets ----
	if path == "/api/presets" {
		v, err := eng.ListPresets()
		return sendList("presets", v, err)
	}
	if strings.HasPrefix(path, "/api/presets/") {
		if id, ok := singleID(path, "/api/presets/"); ok {
			return sendMap(eng.GetPreset(id))
		}
	}

	// ---- Resource Vaults ----
	switch path {
	case "/api/addresses":
		v, err := eng.ListAddresses()
		return sendList("addresses", v, err)
	case "/api/phones":
		v, err := eng.ListPhones()
		return sendList("phones", v, err)
	case "/api/emails":
		v, err := eng.ListEmails()
		return sendList("emails", v, err)

	// ---- Cards / Proxies / Events ----
	case "/api/cards":
		v, err := eng.CardsListCards()
		return sendList("cards", v, err)
	case "/api/proxies":
		v, err := eng.ListProxies()
		return sendList("proxies", v, err)
	case "/api/proxy-pool":
		if err := q.pool(); err != nil {
			return err
		}
		v, err := eng.PoolSnapshot()
		return send("pool", v, err)
	case "/api/proxy-pool/log":
		if err := q.pool(); err != nil {
			return err
		}
		logText := ""
		if eng.PoolHasRunner() {
			var err error
			if logText, err = eng.PoolTailLog(60); err != nil {
				return err
			}
		}
		return send("log", logText, nil)
	case "/api/settings/notify":
		if err := q.hub(); err != nil {
			return err
		}
		v, err := eng.NotifyPublicSettings()
		return send("notify", v, err)
	case "/api/settings/solver":
		st, err := q.solverSettings()
		if err != nil {
			return err
		}
		return send("solver", st.PublicSettings(), nil)
	case "/api/system":
		v, err := eng.SystemStatus()
		return send("system", v, err)
	case "/api/events":
		v, err := eng.Events()
		return sendList("events", v, err)

	// ---- Browser & Screenshots ----
	case "/api/browser":
		var br any
		sessions := []map[string]any{}
		if q.s.Browser != nil {
			br = browserapi.StateMap(q.s.Browser.Snapshot(""))
			sessions = statesList(q.s.Browser.SessionsSnapshot())
		}
		q.sendJSON(200, map[string]any{"browser": br, "sessions": sessions})
		return nil
	case "/api/browser/debug/inspect":
		if !q.requireDirectLoopbackDebug() {
			return errHandled
		}
		if q.s.Browser == nil {
			q.sendErrorJSON(404, "browser not enabled")
			return nil
		}
		info, err := q.s.Browser.InspectLive(parseQSFirst(q.query, "task_id"))
		return sendMap(info, err)
	case "/api/browser/screenshot":
		if q.s.Browser == nil {
			q.sendErrorJSON(404, "browser not enabled")
			return nil
		}
		data := q.s.Browser.ScreenshotBytes(parseQSFirst(q.query, "task_id"))
		if len(data) == 0 {
			q.sendErrorJSON(404, "no screenshot available yet")
			return nil
		}
		q.sendBody(200, "image/png", "no-store", data, false, nil)
		return nil
	}
	if strings.HasPrefix(path, "/api/screenshots/") {
		q.serveRunScreenshot(path)
		return nil
	}
	if path == "/api/stream" {
		q.handleSSE()
		return nil
	}
	q.sendErrorJSON(404, "not found")
	return nil
}

// ------------------------------------------------------------------ POST

func (q *request) doPOST() {
	if !q.checkSameOrigin(false) {
		return
	}
	q.try("POST", q.apiPOST)
}

func (q *request) apiPOST() error {
	path, eng := q.path, q.s.Engine
	if path == "/api/login" {
		return q.handleLogin()
	}
	if path == "/api/logout" {
		if !q.requireAuth() {
			return nil
		}
		q.handleLogout()
		return nil
	}
	if !q.requireAuth() {
		return nil
	}

	// ---- Tasks ----
	if path == "/api/tasks" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		task, err := eng.CreateTask(body)
		return q.taskState(201, task, err)
	}
	if path == "/api/tasks/generate-password" {
		q.sendJSON(200, map[string]any{"password": catalog.GenerateAutoPassword()})
		return nil
	}
	if strings.HasPrefix(path, "/api/tasks/") {
		parts := splitNonEmpty(path[len("/api/tasks/"):])
		if len(parts) == 2 {
			if handled, err := q.taskAction(parts[0], parts[1]); handled {
				return err
			}
		}
	}

	// ---- Presets ----
	if path == "/api/presets" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		preset, err := eng.CreatePreset(body)
		if err != nil {
			return err
		}
		return q.withList(201, map[string]any{"preset": preset}, "presets", eng.ListPresets)
	}
	if strings.HasPrefix(path, "/api/presets/") {
		parts := splitNonEmpty(path[len("/api/presets/"):])
		if len(parts) == 2 {
			presetID, action := parts[0], parts[1]
			if action == "clone" {
				preset, err := eng.ClonePreset(presetID)
				if err != nil {
					return err
				}
				return q.withList(201, map[string]any{"preset": preset}, "presets", eng.ListPresets)
			}
			if action == "create-task" {
				body, err := q.readJSON()
				if err != nil {
					return err
				}
				task, err := eng.CreateTaskFromPreset(presetID, body)
				return q.taskState(201, task, err)
			}
		}
	}

	// ---- Resource Vaults ----
	if path == "/api/addresses" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		addr, err := eng.AddAddress(body)
		if err != nil {
			return err
		}
		return q.withList(201, map[string]any{"address": addr}, "addresses", eng.ListAddresses)
	}
	if path == "/api/phones" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		phone, err := eng.AddPhone(body)
		if err != nil {
			return err
		}
		return q.withList(201, map[string]any{"phone": phone}, "phones", eng.ListPhones)
	}
	if path == "/api/emails" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		email, err := eng.AddEmail(body)
		if err != nil {
			return err
		}
		return q.withList(201, map[string]any{"email": email}, "emails", eng.ListEmails)
	}
	if strings.HasPrefix(path, "/api/emails/") {
		parts := splitNonEmpty(path[len("/api/emails/"):])
		if len(parts) == 2 && parts[1] == "check" {
			res, err := eng.CheckEmailResource(parts[0])
			if err != nil {
				return err
			}
			email, ok1 := res["email"]
			result, ok2 := res["result"]
			if !ok1 || !ok2 {
				return fmt.Errorf("check_email_resource: missing key") // Python KeyError -> 500
			}
			return q.withList(200, map[string]any{"email": email, "result": result}, "emails", eng.ListEmails)
		}
	}

	// ---- Cards ----
	if path == "/api/cards" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		card, err := eng.CardsAddCard(body)
		if err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		cards, err := eng.CardsListCards()
		if err != nil {
			return err
		}
		q.sendJSON(201, map[string]any{"card": card, "cards": nonNilList(cards)})
		return nil
	}
	if path == "/api/cards/import" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		res, err := eng.CardsImportText(jsonval.StringOr(body["text"], ""))
		if err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		cards, err := eng.CardsListCards()
		if err != nil {
			return err
		}
		out := map[string]any{}
		for k, v := range res {
			out[k] = v
		}
		out["cards"] = nonNilList(cards)
		q.sendJSON(200, out)
		return nil
	}

	// ---- Proxies ----
	if path == "/api/proxies" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		proxy, err := eng.AddProxy(body)
		if err != nil {
			return err
		}
		proxies, err := eng.ListProxies()
		if err != nil {
			return err
		}
		q.sendJSON(201, map[string]any{"proxy": proxy, "proxies": nonNilList(proxies)})
		return nil
	}
	if path == "/api/proxies/test" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		res, err := eng.TestProxy(jsonval.StringOr(body["url"], ""))
		if err != nil {
			return err
		}
		q.sendJSON(200, res)
		return nil
	}

	// ---- Proxy pool (sing-box) ----
	if strings.HasPrefix(path, "/api/proxy-pool/") {
		return q.handlePoolPost(strings.Trim(path[len("/api/proxy-pool/"):], "/"))
	}

	// ---- Notifications ----
	if path == "/api/system/trim-cache" {
		res, err := eng.TrimCache()
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"result": res})
		return nil
	}
	if path == "/api/settings/solver/models" {
		st, err := q.solverSettings()
		if err != nil {
			return err
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		models, err := st.ListModels(body)
		if err != nil {
			return err
		}
		if models == nil {
			models = []string{}
		}
		q.sendJSON(200, map[string]any{"models": models})
		return nil
	}
	if path == "/api/settings/notify/test" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		if err := q.hub(); err != nil {
			return err
		}
		res, err := eng.NotifySendTest(jsonval.StringOr(body["channel"], ""))
		if err != nil {
			return err
		}
		q.sendJSON(200, res)
		return nil
	}

	// ---- Browser / Purge ----
	if path == "/api/browser/debug/action" {
		if !q.requireDirectLoopbackDebug() {
			return nil
		}
		if q.s.Browser == nil {
			return validationError("browser not enabled")
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		tid := jsonval.Strip(jsonval.StringOr(body["task_id"], ""))
		res, err := q.s.Browser.DebugAction(tid, body)
		if err != nil {
			// Python maps ValueError/RuntimeError/TimeoutError to ValidationError.
			// TODO(port): other Python exception types were a 500 there.
			return validationError(err.Error())
		}
		q.sendJSON(200, res)
		return nil
	}
	if path == "/api/browser/focus" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		snap, err := eng.FocusBrowserSession(jsonval.Strip(jsonval.StringOr(body["task_id"], "")))
		if err != nil {
			return err
		}
		return q.browserState(snap)
	}
	if path == "/api/browser/stop" {
		if q.s.Browser == nil {
			return validationError("browser not enabled")
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		taskID := jsonval.Strip(jsonval.StringOr(body["task_id"], ""))
		var snap browserapi.State
		if taskID != "" {
			if _, err := eng.StopTask(taskID); err != nil {
				var nf *engine.NotFoundError
				if !errors.As(err, &nf) {
					return err
				}
				if _, err := q.s.Browser.Stop(taskID); err != nil {
					return err
				}
			}
			snap = q.s.Browser.Snapshot("")
		} else {
			if snap, err = q.s.Browser.Stop(""); err != nil {
				return err
			}
		}
		return q.browserState(browserapi.StateMap(snap))
	}
	if path == "/api/purge" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		snap, err := eng.PurgeAll(jsonval.Bool(body["include_cards"]), jsonval.Bool(body["include_resources"]))
		if err != nil {
			return err
		}
		q.sendJSON(200, snap)
		return nil
	}
	q.sendErrorJSON(404, "not found")
	return nil
}

func (q *request) browserState(snap map[string]any) error {
	state, err := q.s.Engine.BootstrapSnapshot()
	if err != nil {
		return err
	}
	sessions, ok := state["sessions"]
	if !ok {
		sessions = []any{}
	}
	q.sendJSON(200, map[string]any{"browser": snap, "sessions": sessions, "state": state})
	return nil
}

// taskAction is POST /api/tasks/<id>/<action>. handled=false falls through (Python if-chain).
func (q *request) taskAction(taskID, action string) (bool, error) {
	eng := q.s.Engine
	stageOf := func(body map[string]any) string {
		v := body["stage"]
		if !jsonval.Bool(v) {
			v = body["stage_id"]
		}
		if !jsonval.Bool(v) {
			return ""
		}
		return jsonval.Strip(jsonval.String(v))
	}
	switch action {
	case "start":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		task, err := eng.StartTask(taskID, jsonval.Strip(jsonval.StringOr(body["start_stage"], "")), "manual")
		return true, q.taskState(200, task, err)
	case "stop":
		task, err := eng.StopTask(taskID)
		return true, q.taskState(200, task, err)
	case "pause":
		task, err := eng.PauseTask(taskID)
		return true, q.taskState(200, task, err)
	case "resume":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		advance := false
		if v, ok := body["advance"]; ok {
			advance = jsonval.Bool(v)
		}
		task, err := eng.ResumeTask(taskID, advance)
		return true, q.taskState(200, task, err)
	case "retry-stage":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		task, err := eng.RetryTaskStage(taskID, stageOf(body))
		return true, q.taskState(200, task, err)
	case "skip-stage":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		task, err := eng.SkipTaskStage(taskID, stageOf(body))
		return true, q.taskState(200, task, err)
	case "screenshot":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		label := jsonval.Strip(jsonval.StringOr(body["label"], "manual"))
		caption := jsonval.Strip(jsonval.StringOr(body["caption"], "Manual snapshot"))
		shot, err := eng.CaptureTaskScreenshot(taskID, label, caption)
		if err != nil {
			return true, err
		}
		return true, q.withState(200, map[string]any{"screenshot": shot})
	case "schedule":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		task, err := eng.UpdateTaskSchedule(taskID, body)
		return true, q.taskState(200, task, err)
	case "to-preset":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		extract := true
		if v, ok := body["extract_resources"]; ok {
			extract = jsonval.Bool(v)
		}
		preset, err := eng.TaskToPreset(taskID, jsonval.StringOr(body["name"], ""), jsonval.StringOr(body["description"], ""), extract)
		if err != nil {
			return true, err
		}
		return true, q.withList(201, map[string]any{"preset": preset}, "presets", eng.ListPresets)
	case "clone":
		task, err := eng.CloneTask(taskID)
		return true, q.taskState(201, task, err)
	case "open-link":
		body, err := q.readJSON()
		if err != nil {
			return true, err
		}
		res, err := eng.OpenTaskLink(taskID, jsonval.StringOr(body["url"], ""))
		if err != nil {
			return true, err
		}
		q.sendJSON(200, res)
		return true, nil
	case "check-email":
		res, err := eng.CheckEmailArrival(taskID)
		if err != nil {
			return true, err
		}
		return true, q.withState(200, map[string]any{"result": res})
	}
	return false, nil
}

// handlePoolPost is _handle_pool_post.
func (q *request) handlePoolPost(subPath string) error {
	eng := q.s.Engine
	if err := q.pool(); err != nil {
		return err
	}
	body, err := q.readJSON()
	if err != nil {
		return err
	}
	withPool := func(status int, fields map[string]any) error {
		snap, err := eng.PoolSnapshot()
		if err != nil {
			return err
		}
		fields["pool"] = snap
		q.sendJSON(status, fields)
		return nil
	}
	strList := func(v any) ([]string, bool) {
		list, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]string, 0, len(list))
		for _, i := range list {
			out = append(out, jsonval.String(i))
		}
		return out, true
	}
	parts := splitNonEmpty(subPath)
	join := strings.Join(parts, "/")
	switch {
	case join == "subscriptions" && len(parts) == 1:
		res, err := eng.PoolAddSubscription(body)
		if err != nil {
			return err
		}
		out := map[string]any{}
		for k, v := range res {
			out[k] = v
		}
		return withPool(201, out)
	case len(parts) == 3 && parts[0] == "subscriptions" && parts[2] == "refresh":
		res, err := eng.PoolRefreshSubscription(parts[1])
		if err != nil {
			return err
		}
		return withPool(200, map[string]any{"result": res})
	case join == "import" && len(parts) == 1:
		res, err := eng.PoolImportText(jsonval.StringOr(body["text"], ""))
		if err != nil {
			return err
		}
		return withPool(200, map[string]any{"result": res})
	case join == "test" && len(parts) == 1:
		ids, _ := strList(body["ids"])
		res, err := eng.PoolTestNodes(ids)
		if err != nil {
			return err
		}
		out := map[string]any{}
		for k, v := range res {
			out[k] = v
		}
		return withPool(202, out)
	case len(parts) == 2 && parts[0] == "nodes" && parts[1] == "delete":
		var removed int
		if jsonval.Bool(body["failed"]) {
			removed, err = eng.PoolDeleteFailed()
		} else {
			ids, ok := strList(body["ids"])
			if !ok || len(ids) == 0 {
				return validationError("ids is required")
			}
			removed, err = eng.PoolDeleteNodes(ids)
		}
		if err != nil {
			return err
		}
		return withPool(200, map[string]any{"removed": removed})
	case join == "restart" && len(parts) == 1:
		msg := "sing-box binary not found"
		if eng.PoolHasRunner() {
			if msg, err = eng.PoolApply(); err != nil {
				return err
			}
		}
		return withPool(200, map[string]any{"error": msg})
	}
	q.sendErrorJSON(404, "not found")
	return nil
}

// ------------------------------------------------------------------ PUT

func (q *request) doPUT() {
	if !q.checkSameOrigin(false) {
		return
	}
	if !q.requireAuth() {
		return
	}
	q.try("PUT", q.apiPUT)
}

func (q *request) apiPUT() error {
	path, eng := q.path, q.s.Engine
	if id, ok := singleID(path, "/api/tasks/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		task, err := eng.UpdateTask(id, body)
		return q.taskState(200, task, err)
	}
	if id, ok := singleID(path, "/api/presets/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		preset, err := eng.UpdatePreset(id, body)
		if err != nil {
			return err
		}
		return q.withList(200, map[string]any{"preset": preset}, "presets", eng.ListPresets)
	}
	if id, ok := singleID(path, "/api/addresses/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		addr, err := eng.UpdateAddress(id, body)
		if err != nil {
			return err
		}
		return q.withList(200, map[string]any{"address": addr}, "addresses", eng.ListAddresses)
	}
	if id, ok := singleID(path, "/api/phones/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		phone, err := eng.UpdatePhone(id, body)
		if err != nil {
			return err
		}
		return q.withList(200, map[string]any{"phone": phone}, "phones", eng.ListPhones)
	}
	if id, ok := singleID(path, "/api/emails/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		email, err := eng.UpdateEmail(id, body)
		if err != nil {
			return err
		}
		return q.withList(200, map[string]any{"email": email}, "emails", eng.ListEmails)
	}
	if id, ok := singleID(path, "/api/cards/"); ok {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		card, err := eng.CardsUpdateCard(id, body)
		if err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		cards, err := eng.CardsListCards()
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"card": card, "cards": nonNilList(cards)})
		return nil
	}
	if path == "/api/settings/solver" {
		st, err := q.solverSettings()
		if err != nil {
			return err
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		solver, err := st.Update(body)
		if err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"solver": solver})
		return nil
	}
	if path == "/api/settings/scheduler" {
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		v, ok := body["enabled"].(bool)
		if !ok {
			return &engine.ValidationError{Msg: "enabled must be a boolean"}
		}
		sched, err := eng.SetSchedulerEnabled(v)
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"scheduler": sched})
		return nil
	}
	if path == "/api/settings/notify" {
		if err := q.hub(); err != nil {
			return err
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		notify, err := eng.NotifyUpdate(body)
		if err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"notify": notify})
		return nil
	}
	if id, ok := singleID(path, "/api/proxy-pool/subscriptions/"); ok {
		if err := q.pool(); err != nil {
			return err
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		if _, err := eng.PoolUpdateSubscription(id, body); err != nil {
			return err
		}
		return q.sendPool(map[string]any{})
	}
	if id, ok := singleID(path, "/api/proxy-pool/nodes/"); ok {
		if err := q.pool(); err != nil {
			return err
		}
		body, err := q.readJSON()
		if err != nil {
			return err
		}
		if _, err := eng.PoolUpdateNode(id, body); err != nil {
			return err
		}
		return q.sendPool(map[string]any{})
	}
	q.sendErrorJSON(404, "not found")
	return nil
}

func (q *request) sendPool(fields map[string]any) error {
	snap, err := q.s.Engine.PoolSnapshot()
	if err != nil {
		return err
	}
	fields["pool"] = snap
	q.sendJSON(200, fields)
	return nil
}

// ------------------------------------------------------------------ DELETE

func (q *request) doDELETE() {
	if !q.checkSameOrigin(false) {
		return
	}
	if !q.requireAuth() {
		return
	}
	q.try("DELETE", q.apiDELETE)
}

func (q *request) apiDELETE() error {
	path, eng := q.path, q.s.Engine
	if id, ok := singleID(path, "/api/tasks/"); ok {
		if err := eng.DeleteTask(id); err != nil {
			return err
		}
		return q.withState(200, map[string]any{"ok": true})
	}
	if id, ok := singleID(path, "/api/presets/"); ok {
		if err := eng.DeletePreset(id); err != nil {
			return err
		}
		return q.withList(200, map[string]any{"ok": true}, "presets", eng.ListPresets)
	}
	if id, ok := singleID(path, "/api/addresses/"); ok {
		if err := eng.DeleteAddress(id); err != nil {
			return err
		}
		return q.withList(200, map[string]any{"ok": true}, "addresses", eng.ListAddresses)
	}
	if id, ok := singleID(path, "/api/phones/"); ok {
		if err := eng.DeletePhone(id); err != nil {
			return err
		}
		return q.withList(200, map[string]any{"ok": true}, "phones", eng.ListPhones)
	}
	if id, ok := singleID(path, "/api/emails/"); ok {
		if err := eng.DeleteEmail(id); err != nil {
			return err
		}
		return q.withList(200, map[string]any{"ok": true}, "emails", eng.ListEmails)
	}
	if id, ok := singleID(path, "/api/cards/"); ok {
		if err := eng.CardsDeleteCard(id); err != nil {
			return err
		}
		if err := q.publishState(); err != nil {
			return err
		}
		cards, err := eng.CardsListCards()
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"ok": true, "cards": nonNilList(cards)})
		return nil
	}
	if id, ok := singleID(path, "/api/proxies/"); ok {
		if err := eng.DeleteProxy(id); err != nil {
			return err
		}
		proxies, err := eng.ListProxies()
		if err != nil {
			return err
		}
		q.sendJSON(200, map[string]any{"ok": true, "proxies": nonNilList(proxies)})
		return nil
	}
	if id, ok := singleID(path, "/api/proxy-pool/subscriptions/"); ok {
		if err := q.pool(); err != nil {
			return err
		}
		removed, err := eng.PoolDeleteSubscription(id)
		if err != nil {
			return err
		}
		return q.sendPool(map[string]any{"removed_nodes": removed})
	}
	q.sendErrorJSON(404, "not found")
	return nil
}
