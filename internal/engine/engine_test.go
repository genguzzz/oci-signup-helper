package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

// Minimal in-memory card and resource doubles; the real vaults have their own tests.
type fakeCards struct{ cards map[string]M }

func (f *fakeCards) GetPublic(id string) M {
	if c, ok := f.cards[id]; ok {
		return M{"id": id, "brand": c["brand"], "last4": "1111"}
	}
	return nil
}
func (f *fakeCards) GetSecret(id string) M { return f.cards[id] }
func (f *fakeCards) ListCards() []M {
	out := []M{}
	for id := range f.cards {
		out = append(out, f.GetPublic(id))
	}
	return out
}
func (f *fakeCards) MarkUsed(string) {}
func (f *fakeCards) PurgeAll() error { f.cards = map[string]M{}; return nil }

type fakeResources struct {
	presets map[string]M
	emails  []string
	phones  []string
	addrs   []string
}

func (f *fakeResources) ListPresets() []M { return nil }
func (f *fakeResources) GetPreset(id string) M {
	if p, ok := f.presets[id]; ok {
		return CopyMap(p)
	}
	return nil
}
func (f *fakeResources) AddPreset(d M, _ func(string) bool, _ string) (M, error) {
	p := CopyMap(d)
	id := fmt.Sprintf("prs-%d", len(f.presets)+1)
	p["id"] = id
	f.presets[id] = CopyMap(p)
	return p, nil
}
func (f *fakeResources) UpdatePreset(id string, d M, _ func(string) bool, _ string) (M, error) {
	return d, nil
}
func (f *fakeResources) ClonePreset(id string) (M, error)   { return nil, nil }
func (f *fakeResources) DeletePreset(id string) error       { return nil }
func (f *fakeResources) ListAddresses() []M                 { return nil }
func (f *fakeResources) AddAddress(d M) (M, error)          { return d, nil }
func (f *fakeResources) UpdateAddress(string, M) (M, error) { return nil, nil }
func (f *fakeResources) DeleteAddress(string) error         { return nil }
func (f *fakeResources) FindOrCreateAddress(d M) (M, error) {
	f.addrs = append(f.addrs, jsonval.String(d["address_line1"]))
	return M{"id": "a1"}, nil
}
func (f *fakeResources) ListPhones() []M                  { return nil }
func (f *fakeResources) AddPhone(d M) (M, error)          { return d, nil }
func (f *fakeResources) UpdatePhone(string, M) (M, error) { return nil, nil }
func (f *fakeResources) DeletePhone(string) error         { return nil }
func (f *fakeResources) FindOrCreatePhone(n, _ string) (M, error) {
	f.phones = append(f.phones, n)
	return M{"id": "p1"}, nil
}
func (f *fakeResources) ListEmails() []M                  { return nil }
func (f *fakeResources) GetEmail(string) M                { return nil }
func (f *fakeResources) AddEmail(d M) (M, error)          { return d, nil }
func (f *fakeResources) UpdateEmail(string, M) (M, error) { return nil, nil }
func (f *fakeResources) DeleteEmail(string) error         { return nil }
func (f *fakeResources) FindOrCreateEmail(a, _ string) (M, error) {
	f.emails = append(f.emails, a)
	return M{"id": "e1"}, nil
}
func (f *fakeResources) RecordEmailCheck(string, string) (M, error) { return nil, nil }
func (f *fakeResources) PurgeAll() error                            { return nil }

const testPass = "history-vault-pass"

func newTestEngine(t *testing.T) (*Engine, *fakeBrowser) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load(config.Env{"SELFHOST_PASSWORD": testPass, "SELFHOST_DATA_DIR": dir})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DataDir, cfg.VaultPassword)
	if err != nil {
		t.Fatal(err)
	}
	return newEngineOn(t, cfg, st)
}

func newEngineOn(t *testing.T, cfg *config.Config, st *store.Store) (*Engine, *fakeBrowser) {
	eng, err := New(cfg, st, &fakeCards{cards: map[string]M{"c1": {"brand": "visa", "number": "4111111111111111"}}},
		&fakeResources{presets: map[string]M{}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := newFakeBrowser(eng.OnBrowserState)
	eng.SetBrowser(b)
	// Runs before t.TempDir's removal (cleanups run last-in first-out): background dispatches
	// must finish writing state first.
	t.Cleanup(eng.StopReaper)
	return eng, b
}

func samplePayload(name, email, phone, street, proxy string) M {
	return M{
		"name": name, "proxy_url": proxy,
		"profile": M{
			"country": "United States", "account_type": "Individual", "first_name": "Alex",
			"last_name": "Rivera", "email": email, "password": "Str0ng!Password#2026",
			"account_name": "acct-" + strings.ToLower(strings.ReplaceAll(name, " ", "-")),
			"home_region":  "US West (San Jose)", "address_line1": street, "city": "San Jose",
			"state_province": "California", "postal_code": "95113", "phone": phone,
		},
	}
}

func mkTask(t *testing.T, eng *Engine, n int, proxy string) string {
	t.Helper()
	d := string(rune('0' + n))
	task, err := eng.CreateTask(samplePayload("H"+d, "h"+d+"@example.com", "1408555020"+d, d+" Oak St", proxy))
	if err != nil {
		t.Fatal(err)
	}
	return task["id"].(string)
}

func runOnce(t *testing.T, eng *Engine, id string) {
	t.Helper()
	if _, err := eng.StartTask(id, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StopTask(id); err != nil {
		t.Fatal(err)
	}
}

func TestTaskValidation(t *testing.T) {
	eng, _ := newTestEngine(t)
	cases := []struct {
		mut  func(M)
		want string
	}{
		{func(p M) { delete(p["profile"].(M), "email") }, "missing required fields: email"},
		{func(p M) { p["profile"].(M)["email"] = "nope" }, "invalid email address format"},
		{func(p M) { p["profile"].(M)["password"] = "short" }, "password must be 8-40 characters"},
		{func(p M) { p["card_id"] = "missing" }, "selected payment card does not exist: missing"},
		{func(p M) { p["proxy_url"] = "socks5://8.8.8.8:1080" }, "proxy URL must point to a loopback address on this server (127.0.0.1 / localhost)"},
		{func(p M) { p["preset_id"] = "nope" }, "selected preset does not exist: nope"},
		{func(p M) { p["schedule"] = M{"mode": "weird"} }, "invalid schedule mode: weird"},
	}
	for _, c := range cases {
		p := samplePayload("V", "v@example.com", "14085550201", "1 Oak St", "")
		c.mut(p)
		_, err := eng.CreateTask(p)
		if err == nil || err.Error() != c.want {
			t.Errorf("want %q got %v", c.want, err)
		}
	}
	if _, err := eng.CreateTask(nil); err == nil || err.Error() != "task payload must be a JSON object" {
		t.Error(err)
	}
}

func TestTaskCRUDAndDefaults(t *testing.T) {
	eng, _ := newTestEngine(t)
	p := samplePayload("T1", "t1@example.com", "14085550201", "1 Oak St", "socks5://127.0.0.1:10808")
	p["tags"] = []any{"akn", " 日区 ", "akn"}
	delete(p, "name")
	task, err := eng.CreateTask(p)
	if err != nil {
		t.Fatal(err)
	}
	if task["name"] != "acct-t1 (US West (San Jose))" || task["status"] != "draft" {
		t.Fatal(task["name"], task["status"])
	}
	if !reflect.DeepEqual(task["tags"], []any{"akn", "日区"}) {
		t.Fatal(task["tags"])
	}
	prof := task["profile"].(M)
	if prof["locale"] == "" {
		t.Fatal("locale default not applied")
	}
	// timezone_id is intentionally left empty so the browser aligns it to the proxy exit IP.
	if prof["timezone_id"] != "" {
		t.Fatal("timezone_id should stay empty for exit-IP alignment, got", prof["timezone_id"])
	}
	opts := task["options"].(M)
	if opts["auto_solve_captcha"] != true || opts["auto_start_trial"] != true {
		t.Fatal(opts)
	}
	id := task["id"].(string)
	up, err := eng.UpdateTask(id, M{"name": "T1b"})
	if err != nil || up["name"] != "T1b" || !reflect.DeepEqual(up["tags"], []any{"akn", "日区"}) {
		t.Fatal(err, up["name"], up["tags"])
	}
	up, _ = eng.UpdateTask(id, M{"tags": []any{"gvm"}, "options": M{"auto_start_trial": false}})
	if !reflect.DeepEqual(up["tags"], []any{"gvm"}) || up["options"].(M)["auto_start_trial"] != false || up["options"].(M)["auto_solve_captcha"] != true {
		t.Fatal(up["tags"], up["options"])
	}
	clone, _ := eng.CloneTask(id)
	if clone["name"] != "T1b (Copy)" || !reflect.DeepEqual(clone["tags"], []any{"gvm"}) {
		t.Fatal(clone["name"])
	}
	list, _ := eng.ListTasks()
	if len(list) != 2 {
		t.Fatal(len(list))
	}
	if err := eng.DeleteTask(clone["id"].(string)); err != nil {
		t.Fatal(err)
	}
	var nf *NotFoundError
	if _, err := eng.GetTask(clone["id"].(string)); !errors.As(err, &nf) {
		t.Fatal(err)
	}
	f := up["facets"].(M)
	if f["proxy"] != "socks5://127.0.0.1:10808" || f["email"] != "t1@example.com" || f["address"] != "1 Oak St, San Jose, California" {
		t.Fatal(f)
	}
}

func TestRunMetadataAndHistory(t *testing.T) {
	eng, _ := newTestEngine(t)
	tid := mkTask(t, eng, 1, "socks5://127.0.0.1:10808")
	if _, err := eng.StartTask(tid, "", ""); err != nil {
		t.Fatal(err)
	}
	runs, _ := eng.GetTaskRuns(tid)
	meta := runs[0]["meta"].(M)
	if meta["task_name"] != "H1" || meta["country"] != "United States" || meta["proxy"] != "socks5://127.0.0.1:10808" ||
		meta["email"] != "h1@example.com" || meta["address"] != "1 Oak St, San Jose, California" {
		t.Fatal(meta)
	}
	task, _ := eng.GetTask(tid)
	if task["status"] != "running" || task["current_stage"] != "stage1_basic" {
		t.Fatal(task["status"], task["current_stage"])
	}
	if _, err := eng.StartTask(tid, "", ""); err == nil || err.Error() != "This task is already active in a browser session" {
		t.Fatal(err)
	}
	stopped, _ := eng.StopTask(tid)
	if stopped["status"] != "stopped" {
		t.Fatal(stopped["status"])
	}
	run := stopped["runs"].([]any)[0].(M)
	if run["status"] != "stopped" || !jsonval.Bool(run["finished_at"]) {
		t.Fatal(run)
	}
}

func TestRunsTrimmedAndDeletedStayInHistory(t *testing.T) {
	old := MaxRunsPerTask
	MaxRunsPerTask = 2
	defer func() { MaxRunsPerTask = old }()
	eng, _ := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")
	for i := 0; i < 4; i++ {
		runOnce(t, eng, tid)
		time.Sleep(2 * time.Millisecond)
	}
	runs, _ := eng.GetTaskRuns(tid)
	if len(runs) != 2 {
		t.Fatal(len(runs))
	}
	rows, _ := eng.ListRunHistory()
	var exists []bool
	for _, r := range rows {
		exists = append(exists, r["task_exists"].(bool))
		if r["task_name"] != "H1" {
			t.Fatal(r["task_name"])
		}
	}
	if !reflect.DeepEqual(exists, []bool{true, true, false, false}) {
		t.Fatal(exists)
	}

	gone := mkTask(t, eng, 2, "")
	runOnce(t, eng, gone)
	_ = eng.DeleteTask(gone)
	reloaded, _ := newEngineOn(t, eng.Cfg, eng.Store)
	rows, _ = reloaded.ListRunHistory()
	found := false
	for _, r := range rows {
		if r["task_name"] == "H2" && r["task_exists"] == false {
			found = true
		}
	}
	if !found || len(rows) != 5 {
		t.Fatal(len(rows))
	}
	_, _ = reloaded.PurgeAll(false, false)
	if rows, _ := reloaded.ListRunHistory(); len(rows) != 0 {
		t.Fatal("purge kept history")
	}
}

func TestRestartResetsActiveTasks(t *testing.T) {
	eng, _ := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")
	_, _ = eng.StartTask(tid, "stage2_account", "")
	reloaded, _ := newEngineOn(t, eng.Cfg, eng.Store)
	task, _ := reloaded.GetTask(tid)
	if task["status"] != "stopped" || task["detail"] != "Reset to stopped after service restart" {
		t.Fatal(task["status"], task["detail"])
	}
	ss := task["stage_states"].(M)["stage2_account"].(M)
	if ss["status"] != "stopped" || ss["detail"] != "Stopped before the stage finished" {
		t.Fatal(ss)
	}
}

func TestStageControlsAndLinks(t *testing.T) {
	eng, b := newTestEngine(t)
	tid := mkTask(t, eng, 1, "")
	if _, err := eng.PauseTask(tid); err == nil {
		t.Fatal("pause without session")
	}
	if _, err := eng.StartTask(tid, "stage1_captcha", ""); err != nil {
		t.Fatal(err)
	}
	if b.calls[0] != "start:"+tid+":stage1_basic" {
		t.Fatal(b.calls)
	}
	if task, _ := eng.PauseTask(tid); task["status"] != "paused" {
		t.Fatal(task["status"])
	}
	if task, _ := eng.ResumeTask(tid, true); task["status"] != "running" {
		t.Fatal(task["status"])
	}
	if _, err := eng.RetryTaskStage(tid, "bogus"); err == nil || err.Error() != "invalid stage_id: bogus" {
		t.Fatal(err)
	}
	if task, _ := eng.RetryTaskStage(tid, "stage2_account"); task["current_stage"] != "stage2_account" {
		t.Fatal(task["current_stage"])
	}
	meta, err := eng.CaptureTaskScreenshot(tid, "", "")
	if err != nil || meta["label"] != "manual" {
		t.Fatal(err, meta)
	}
	for url, want := range map[string]string{
		"http://signup.oraclecloud.com/x":                     "verification link must be a valid https URL without credentials",
		"https://u:p@oraclecloud.com/x":                       "verification link must be a valid https URL without credentials",
		"https://127.0.0.1/x":                                 "verification link cannot target loopback hosts",
		"https://10.0.0.1/x":                                  "verification link cannot target private or internal IPs",
		"https://evil.example.com/x":                          "verification link host must belong to oraclecloud.com",
		"https://a b":                                         "please provide a valid https verification link",
		"https://evil.example.com\\@signup.oraclecloud.com/x": "please provide a valid https verification link",
		"https://evil.example.com\\.oraclecloud.com/x":        "please provide a valid https verification link",
	} {
		if _, err := eng.OpenTaskLink(tid, url); err == nil || err.Error() != want {
			t.Errorf("%s: %v", url, err)
		}
	}
	if res, err := eng.OpenTaskLink(tid, "https://signup.oraclecloud.com/verify?token=x"); err != nil || res["ok"] != true {
		t.Fatal(err)
	}
}

func TestSchedulerQueuesAndDispatches(t *testing.T) {
	eng, b := newTestEngine(t)
	b.max = 1
	var ids []string
	for i := 1; i <= 2; i++ {
		p := samplePayload("S"+string(rune('0'+i)), "s@example.com", "14085550201", "1 Oak St", "")
		p["schedule"] = M{"mode": "interval", "enabled": true, "interval_minutes": 5}
		task, err := eng.CreateTask(p)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task["id"].(string))
	}
	acted := eng.RunSchedulerTick(time.Now().UTC().Add(10 * time.Minute))
	if len(acted) != 2 {
		t.Fatal(acted)
	}
	if n := len(b.ActiveTaskIDs()); n != 1 {
		t.Fatal(n)
	}
	queued := 0
	for _, id := range ids {
		task, _ := eng.GetTask(id)
		if task["status"] == "queued" {
			queued++
		}
	}
	if queued != 1 {
		t.Fatal("expected one queued task")
	}
	// Stopping the running one frees the slot and dispatches the queued task.
	_, _ = eng.StopTask(b.ActiveTaskIDs()[0])
	deadline := time.Now().Add(2 * time.Second)
	for len(b.ActiveTaskIDs()) != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(b.ActiveTaskIDs()) != 1 {
		t.Fatal("queued task did not start")
	}
}

func TestProxiesAndBootstrap(t *testing.T) {
	eng, _ := newTestEngine(t)
	if _, err := eng.AddProxy(M{"label": "", "url": "socks5://127.0.0.1:1"}); err == nil || err.Error() != "proxy label is required" {
		t.Fatal(err)
	}
	p, err := eng.AddProxy(M{"label": "Local", "url": "socks5://127.0.0.1:1080"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AddProxy(M{"label": "Dup", "url": "socks5://127.0.0.1:1080"}); err == nil || err.Error() != "this proxy address is already in the list" {
		t.Fatal(err)
	}
	list, _ := eng.ListProxies()
	// The default presets already include the env default proxy, so no "env-default" row.
	if list[0]["url"] != "socks5://127.0.0.1:10808" || list[0]["id"] == "env-default" {
		t.Fatal(list[0])
	}
	if err := eng.DeleteProxy(p["id"].(string)); err != nil {
		t.Fatal(err)
	}
	if err := eng.DeleteProxy("nope"); err == nil || err.Error() != "custom proxy not found: nope" {
		t.Fatal(err)
	}
	snap, _ := eng.BootstrapSnapshot()
	for _, k := range []string{"stages", "catalog", "proxies", "cards", "addresses", "phones", "emails", "presets", "tasks", "browser", "sessions", "events", "proxy_pool", "notify", "solver", "features"} {
		if _, ok := snap[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
	feats := snap["features"].(M)
	if feats["scheduler"] != true || feats["max_concurrent_sessions"] != 4 {
		t.Fatal(feats)
	}
	if browser := snap["browser"].(M); browser["status"] != "idle" {
		t.Fatal(browser)
	}
	_ = browserapi.Stages
}

func TestSchedulerGlobalSwitch(t *testing.T) {
	eng, _ := newTestEngine(t)
	p := samplePayload("G1", "g@example.com", "14085550201", "1 Oak St", "")
	p["schedule"] = M{"mode": "interval", "enabled": true, "interval_minutes": 5}
	task, err := eng.CreateTask(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SetSchedulerEnabled(false); err != nil {
		t.Fatal(err)
	}
	if acted := eng.RunSchedulerTick(time.Now().UTC().Add(time.Hour)); len(acted) != 0 {
		t.Fatal("paused scheduler fired", acted)
	}
	// The switch is persisted.
	eng2, err := New(eng.Cfg, eng.Store, eng.Cards, eng.Resources, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if eng2.SchedulerEnabled() {
		t.Fatal("paused state not persisted")
	}
	// Re-enabling re-plans from now instead of firing the missed run.
	if _, err := eng.SetSchedulerEnabled(true); err != nil {
		t.Fatal(err)
	}
	if acted := eng.RunSchedulerTick(time.Now().UTC()); len(acted) != 0 {
		t.Fatal("missed run fired right after resume", acted)
	}
	if acted := eng.RunSchedulerTick(time.Now().UTC().Add(10 * time.Minute)); len(acted) != 1 || acted[0] != task["id"] {
		t.Fatal(acted)
	}
}
