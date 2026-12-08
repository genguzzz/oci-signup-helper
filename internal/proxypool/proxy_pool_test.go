package proxypool

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/store"
)

// Port of tests/test_proxy_pool.py. The runner, fetcher, and prober are fakes.

const portBase = 26000

func makeStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "vault"), "test-vault-secret-1234")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func ss(host, name string) string {
	secret := strings.SplitN(host, ".", 2)[0]
	return fmt.Sprintf("ss://aes-256-gcm:%s@%s:8388#%s", secret, host, name)
}

type fakeFetcher struct {
	byURL map[string]struct {
		body string
		hdr  map[string]string
	}
	calls []string
	err   error
}

func newFetcher() *fakeFetcher {
	return &fakeFetcher{byURL: map[string]struct {
		body string
		hdr  map[string]string
	}{}}
}

func (f *fakeFetcher) set(url, body string, hdr map[string]string) {
	f.byURL[url] = struct {
		body string
		hdr  map[string]string
	}{body, hdr}
}

func (f *fakeFetcher) fetch(url string) (string, map[string]string, error) {
	f.calls = append(f.calls, url)
	if f.err != nil {
		return "", nil, f.err
	}
	v := f.byURL[url]
	if v.hdr == nil {
		v.hdr = map[string]string{}
	}
	return v.body, v.hdr, nil
}

type fakeRunner struct {
	applied []map[string]any
	running bool
	log     string
}

func (r *fakeRunner) Available() bool { return true }
func (r *fakeRunner) LogPath() string { return r.log }
func (r *fakeRunner) Status() map[string]any {
	return map[string]any{"available": true, "running": r.running, "version": "1.14.8", "error": ""}
}
func (r *fakeRunner) Apply(cfg map[string]any) string { r.applied = append(r.applied, cfg); return "" }
func (r *fakeRunner) Shutdown()                       {}

func newRunner(t *testing.T) *fakeRunner {
	return &fakeRunner{running: true, log: filepath.Join(t.TempDir(), "sing-box.log")}
}

func newPool(t *testing.T, st *store.Store, runner Runner, opts Options) *ProxyPool {
	t.Helper()
	opts.PortBase = portBase
	var p *ProxyPool
	var err error
	if runner == nil {
		p, err = NewProxyPool(st, nil, opts)
	} else {
		p, err = NewProxyPool(st, runner, opts)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case int64:
		return int(x)
	}
	return -1
}

func byPort(nodes []map[string]any) []map[string]any {
	sort.Slice(nodes, func(i, j int) bool { return toInt(nodes[i]["local_port"]) < toInt(nodes[j]["local_port"]) })
	return nodes
}

func byServer(nodes []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, n := range nodes {
		out[n["server"].(string)] = n
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestImportTextAssignsSequentialPorts(t *testing.T) {
	p := newPool(t, makeStore(t), nil, Options{})
	res := must(p.ImportText(strings.Join([]string{ss("a.example.com", "one"), ss("b.example.com", "two"), ss("c.example.com", "three")}, "\n")))
	if toInt(res["added"]) != 3 {
		t.Fatal(res)
	}
	nodes := byPort(p.ListNodes())
	for i, want := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if nodes[i]["server"] != want || toInt(nodes[i]["local_port"]) != portBase+i {
			t.Fatal(nodes[i])
		}
		if nodes[i]["url"] != fmt.Sprintf("http://127.0.0.1:%d", portBase+i) {
			t.Fatal(nodes[i]["url"])
		}
	}
}

func TestDuplicates(t *testing.T) {
	text := strings.Join([]string{ss("a.example.com", "one"), ss("b.example.com", "two"), ss("c.example.com", "three")}, "\n")
	p := newPool(t, makeStore(t), nil, Options{})
	must(p.ImportText(text))
	again := must(p.ImportText(text))
	if toInt(again["added"]) != 0 || toInt(again["duplicates"]) != 3 {
		t.Fatal(again)
	}
	renamed := must(p.ImportText(ss("a.example.com", "other")))
	if toInt(renamed["added"]) != 0 || toInt(renamed["duplicates"]) != 1 {
		t.Fatal(renamed)
	}
	p2 := newPool(t, makeStore(t), nil, Options{})
	link := ss("d.example.com", "dup")
	r := must(p2.ImportText(link + "\n" + link))
	if toInt(r["added"]) != 1 || toInt(r["duplicates"]) != 1 || len(p2.ListNodes()) != 1 {
		t.Fatal(r)
	}
}

func TestAddSubscriptionDedupsAndRejectsBadURLs(t *testing.T) {
	url := "https://sub.example.com/abc"
	f := newFetcher()
	f.set(url, ss("a.example.com", "from-sub")+"\n"+ss("b.example.com", "new"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.ImportText(ss("a.example.com", "manual")))
	out := must(p.AddSubscription(map[string]any{"name": "S", "url": url}))
	res := out["result"].(map[string]any)
	if toInt(res["added"]) != 1 || toInt(res["duplicates"]) != 1 {
		t.Fatal(res)
	}
	var pe *PoolError
	if _, err := p.AddSubscription(map[string]any{"name": "S", "url": url}); !errors.As(err, &pe) {
		t.Fatal(err)
	}
	if _, err := p.AddSubscription(map[string]any{"name": "S", "url": "ftp://x"}); !errors.As(err, &pe) {
		t.Fatal(err)
	}
}

func TestRefreshReplacesNodesAndReusesLowestFreePort(t *testing.T) {
	url := "https://sub.example.com/changing"
	f := newFetcher()
	f.set(url, ss("a.example.com", "A")+"\n"+ss("b.example.com", "B"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.AddSubscription(map[string]any{"name": "S", "url": url}))
	before := byServer(p.ListNodes())
	if toInt(before["a.example.com"]["local_port"]) != portBase || toInt(before["b.example.com"]["local_port"]) != portBase+1 {
		t.Fatal(before)
	}
	keptID, keptPort := before["b.example.com"]["id"], toInt(before["b.example.com"]["local_port"])
	f.set(url, ss("b.example.com", "B")+"\n"+ss("c.example.com", "C"), nil)
	must(p.RefreshSubscription(before["b.example.com"]["source_id"].(string)))
	after := byServer(p.ListNodes())
	if _, ok := after["a.example.com"]; ok {
		t.Fatal("a kept")
	}
	if after["b.example.com"]["id"] != keptID || toInt(after["b.example.com"]["local_port"]) != keptPort {
		t.Fatal(after["b.example.com"])
	}
	if toInt(after["c.example.com"]["local_port"]) != portBase {
		t.Fatal(after["c.example.com"]["local_port"])
	}
}

func TestRefreshFailureKeepsNodesAndRecordsError(t *testing.T) {
	url := "https://sub.example.com/flaky"
	f := newFetcher()
	f.set(url, ss("a.example.com", "A"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.AddSubscription(map[string]any{"name": "S", "url": url}))
	snap := func() string { b, _ := json.Marshal(p.ListNodes()); return string(b) }
	before := snap()
	f.err = &PoolError{"boom"}
	var pe *PoolError
	if _, err := p.RefreshSubscription(p.ListSubscriptions()[0]["id"].(string)); !errors.As(err, &pe) {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(p.ListSubscriptions()[0]["last_error"]), "boom") {
		t.Fatal(p.ListSubscriptions()[0])
	}
	if snap() != before {
		t.Fatal("nodes changed")
	}
}

func TestSubscriptionViewUserinfoAndMask(t *testing.T) {
	url := "https://sub.example.com/info"
	f := newFetcher()
	f.set(url, ss("a.example.com", "A"), map[string]string{"subscription-userinfo": "upload=1; download=2; total=3; expire=1700000000"})
	secret := "https://sub.example.com/api/v1/client/subscribe?token=SECRET123"
	f.set(secret, ss("b.example.com", "B"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.AddSubscription(map[string]any{"name": "S", "url": url}))
	must(p.AddSubscription(map[string]any{"name": "T", "url": secret}))
	views := map[string]map[string]any{}
	for _, v := range p.ListSubscriptions() {
		views[v["name"].(string)] = v
	}
	ui, _ := json.Marshal(views["S"]["userinfo"])
	if string(ui) != `{"download":2,"expire":1700000000,"total":3,"upload":1}` {
		t.Fatal(string(ui))
	}
	if strings.Contains(fmt.Sprint(views["T"]["url_masked"]), "SECRET123") {
		t.Fatal("token leaked")
	}
	if _, ok := views["T"]["url"]; ok {
		t.Fatal("url exposed")
	}
}

func TestDeleteSubscriptionRemovesItsNodes(t *testing.T) {
	url := "https://sub.example.com/gone"
	f := newFetcher()
	f.set(url, ss("a.example.com", "A")+"\n"+ss("b.example.com", "B"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.AddSubscription(map[string]any{"name": "S", "url": url}))
	sid := p.ListSubscriptions()[0]["id"].(string)
	if n := must(p.DeleteSubscription(sid)); n != 2 {
		t.Fatal(n)
	}
	if len(p.ListNodes()) != 0 || len(p.ListSubscriptions()) != 0 {
		t.Fatal("left over")
	}
	var nf *PoolNotFound
	if _, err := p.DeleteSubscription(sid); !errors.As(err, &nf) {
		t.Fatal(err)
	}
}

func TestDisablingNodesUpdatesRunnerConfig(t *testing.T) {
	r := newRunner(t)
	p := newPool(t, makeStore(t), r, Options{})
	must(p.ImportText(ss("a.example.com", "A") + "\n" + ss("b.example.com", "B")))
	nodes := byPort(p.ListNodes())
	before := len(r.applied[len(r.applied)-1]["inbounds"].([]any))
	must(p.UpdateNode(nodes[0]["id"].(string), map[string]any{"enabled": false}))
	last := r.applied[len(r.applied)-1]
	if last == nil || len(last["inbounds"].([]any)) != before-1 {
		t.Fatal(last)
	}
	entries := p.ProxyEntries()
	if len(entries) != 1 || entries[0]["id"] == "pool-"+nodes[0]["id"].(string) {
		t.Fatal(entries)
	}
	must(p.UpdateNode(nodes[1]["id"].(string), map[string]any{"enabled": false}))
	if r.applied[len(r.applied)-1] != nil || len(p.ProxyEntries()) != 0 {
		t.Fatal("still applied")
	}
}

func TestProxyEntriesAndPersistence(t *testing.T) {
	st := makeStore(t)
	p := newPool(t, st, nil, Options{})
	must(p.ImportText(ss("a.example.com", "A") + "\n" + ss("b.example.com", "B")))
	e := p.ProxyEntries()[0]
	if !strings.HasPrefix(e["id"].(string), "pool-") || e["source"] != "pool" || !strings.HasPrefix(e["url"].(string), "http://127.0.0.1:") {
		t.Fatal(e)
	}
	key := func(nodes []map[string]any) [][2]any {
		var out [][2]any
		for _, n := range nodes {
			out = append(out, [2]any{n["id"], toInt(n["local_port"])})
		}
		return out
	}
	first := key(p.ListNodes())
	second := key(newPool(t, st, nil, Options{}).ListNodes())
	if !reflect.DeepEqual(first, second) || len(second) != 2 {
		t.Fatal(first, second)
	}
}

func TestTestNodes(t *testing.T) {
	prober := func(url string) map[string]any {
		if strings.HasSuffix(url, fmt.Sprintf(":%d", portBase)) {
			return map[string]any{"ok": false, "url": url, "latency_ms": 5, "error": "down"}
		}
		return map[string]any{"ok": true, "url": url, "latency_ms": 42, "ip": "1.1.1.1"}
	}
	r := newRunner(t)
	p := newPool(t, makeStore(t), r, Options{Prober: prober})
	must(p.ImportText(strings.Join([]string{ss("a.example.com", "A"), ss("b.example.com", "B"), ss("c.example.com", "C")}, "\n")))
	nodes := byPort(p.ListNodes())
	must(p.TestNodes([]string{nodes[0]["id"].(string), nodes[1]["id"].(string)}, false))
	for _, n := range p.ListNodes() {
		if n["id"] == nodes[1]["id"] {
			test := n["test"].(map[string]any)
			if test["ok"] != true || toInt(test["latency_ms"]) != 42 || test["tested_at"] == nil {
				t.Fatal(test)
			}
			if _, ok := test["url"]; ok {
				t.Fatal("url recorded")
			}
		}
	}
	if n := must(p.DeleteFailed()); n != 1 {
		t.Fatal(n)
	}
	remaining := map[any]bool{}
	for _, n := range p.ListNodes() {
		remaining[n["id"]] = true
	}
	if remaining[nodes[0]["id"]] || !remaining[nodes[1]["id"]] || !remaining[nodes[2]["id"]] {
		t.Fatal(remaining)
	}

	r.running = false
	var pe *PoolError
	if _, err := p.TestNodes(nil, false); !errors.As(err, &pe) {
		t.Fatal(err)
	}
	noSB := newPool(t, makeStore(t), nil, Options{Prober: prober})
	must(noSB.ImportText(ss("a.example.com", "A")))
	if _, err := noSB.TestNodes(nil, false); !errors.As(err, &pe) {
		t.Fatal(err)
	}
	if noSB.ListNodes()[0]["test"] != nil {
		t.Fatal("test recorded")
	}
}

func TestRefreshDueRespectsAutoUpdateHours(t *testing.T) {
	due, idle := "https://sub.example.com/due", "https://sub.example.com/idle"
	f := newFetcher()
	f.set(due, ss("due.example.com", "due"), nil)
	f.set(idle, ss("idle.example.com", "idle"), nil)
	p := newPool(t, makeStore(t), nil, Options{Fetcher: f.fetch})
	must(p.AddSubscription(map[string]any{"name": "due", "url": due, "auto_update_hours": 1}))
	must(p.AddSubscription(map[string]any{"name": "idle", "url": idle, "auto_update_hours": 0}))
	views := map[string]map[string]any{}
	for _, v := range p.ListSubscriptions() {
		views[v["name"].(string)] = v
	}
	if toInt(views["due"]["auto_update_hours"]) != 1 || toInt(views["idle"]["auto_update_hours"]) != 0 {
		t.Fatal(views)
	}
	f.calls = nil
	updated, err := time.Parse(time.RFC3339, views["due"]["updated_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	got := must(p.RefreshDueAt(updated.Add(2 * time.Hour)))
	if !reflect.DeepEqual(got, []string{views["due"]["id"].(string)}) || !reflect.DeepEqual(f.calls, []string{due}) {
		t.Fatal(got, f.calls)
	}
}

func TestBuildSingboxConfigForTwoNodes(t *testing.T) {
	nodes := []map[string]any{
		{"id": "n1", "local_port": 27001, "outbound": map[string]any{"type": "socks", "server": "1.1.1.1", "server_port": 1080}},
		{"id": "n2", "local_port": 27002, "outbound": map[string]any{"type": "http", "server": "2.2.2.2", "server_port": 8080}},
	}
	raw, _ := json.Marshal(BuildSingboxConfig(nodes, ""))
	var cfg map[string]any
	_ = json.Unmarshal(raw, &cfg)
	inbounds := cfg["inbounds"].([]any)
	rules := cfg["route"].(map[string]any)["rules"].([]any)
	if len(inbounds) != 2 || len(rules) != 2 {
		t.Fatal(cfg)
	}
	outs, _ := json.Marshal(cfg["outbounds"])
	for _, n := range nodes {
		found := false
		for _, in := range inbounds {
			im := in.(map[string]any)
			if toInt(im["listen_port"]) == n["local_port"] {
				found = im["type"] == "mixed" && im["listen"] == "127.0.0.1"
			}
		}
		if !found || !strings.Contains(string(outs), `"out-`+n["id"].(string)+`"`) {
			t.Fatal(n)
		}
		ok := false
		for _, rule := range rules {
			rb, _ := json.Marshal(rule)
			if strings.Contains(string(rb), "in-"+n["id"].(string)) && strings.Contains(string(rb), "out-"+n["id"].(string)) {
				ok = true
			}
		}
		if !ok {
			t.Fatal("rule missing")
		}
	}
	if !strings.Contains(string(outs), `"direct"`) || cfg["route"].(map[string]any)["default_domain_resolver"] != "local" {
		t.Fatal(cfg)
	}
}

func TestMaskURL(t *testing.T) {
	m := MaskURL("https://sub.example.com/api/v1/client/subscribe?token=SECRET")
	if !strings.Contains(m, "sub.example.com") || strings.Contains(m, "SECRET") {
		t.Fatal(m)
	}
}

// blockingRunner blocks its first Apply until release is closed.
type blockingRunner struct {
	fakeRunner
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (r *blockingRunner) Apply(cfg map[string]any) string {
	r.mu.Lock()
	first := len(r.applied) == 0
	r.applied = append(r.applied, cfg)
	r.mu.Unlock()
	if first {
		close(r.entered)
		<-r.release
	}
	return ""
}

// Concurrent Applies never land an outdated config last: one built before a newer one is
// skipped once the newer exists.
func TestConcurrentApplySkipsStaleConfig(t *testing.T) {
	r := &blockingRunner{entered: make(chan struct{}), release: make(chan struct{})}
	p := newPool(t, makeStore(t), r, Options{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); p.Apply() }()
	<-r.entered
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); p.Apply() }()
	}
	for {
		p.mu.Lock()
		gen := p.configGen
		p.mu.Unlock()
		if gen == 3 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(r.release)
	wg.Wait()
	if len(r.applied) != 2 {
		t.Fatalf("applied %d configs, want 2 (the stale one skipped)", len(r.applied))
	}
}
