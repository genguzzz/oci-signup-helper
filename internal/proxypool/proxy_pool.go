// Package proxypool is the Go port of backend/proxy_pool.py and backend/sub_parser.py.
//
// Proxy pool: subscriptions and pasted share links, served as local sing-box inbounds.
//
// Every enabled node gets its own loopback "mixed" inbound (HTTP + SOCKS5 on one port) routed to
// that node's outbound. Tasks then use http://127.0.0.1:<port> like any other loopback proxy, so
// the browser, the probe and the per-task proxy picker need no knowledge of the remote protocol.
//
// Ports are stored on the node and survive restarts, so a task pinned to a node keeps working
// after the subscription is refreshed. Nodes are de-duplicated by NodeKey across all sources: a
// server imported twice is kept once.
//
// Node credentials live in the encrypted store; the generated sing-box config is written mode
// 0600 under the runtime directory and removed on shutdown.
//
// Construction (Python: ProxyPool(store, runner, port_base=..., fetcher=..., prober=...,
// on_change=..., on_alert=...)):
//
//	var runner proxypool.Runner // nil when no sing-box binary was found
//	if bin := proxypool.ResolveSingboxBinary(cfg.SingboxBin, cfg.DataDir); bin != "" {
//		runner = proxypool.NewSingBoxRunner() // embedded sing-box
//	}
//	pool, err := proxypool.NewProxyPool(st, runner, proxypool.Options{
//		PortBase: cfg.SingboxPortBase,
//		OnChange: func() { ... },
//		OnAlert:  func(title, body string) { ... },
//	})
//	if e := pool.Apply(); e != "" { ... }
//	pool.StartAutoUpdate(0)
//	defer pool.Shutdown()
//
// Methods that return Python dicts return map[string]any with the same keys. Numbers inside
// values loaded from the store are json.Number (exact, as Python ints); fresh values are int.
// Errors: *PoolError (HTTP 400), *PoolNotFound (HTTP 404); any other error is unexpected (500).
package proxypool

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

const (
	StoreName            = "proxy_pool"
	ManualSource         = "manual"
	DefaultPortBase      = 21000
	MaxNodes             = 500
	MaxSubscriptions     = 30
	MaxSubBytes          = 5 * 1024 * 1024
	SubFetchTimeout      = 25 // seconds
	SubUserAgent         = "v2rayN/7.10 sing-box"
	TestWorkers          = 8
	RestartWindowSeconds = 300
	MaxRestartsInWindow  = 5
)

// PoolError is bad input for the proxy pool (maps to HTTP 400).
type PoolError struct{ Msg string }

func (e *PoolError) Error() string { return e.Msg }

// PoolNotFound is an unknown subscription or node (maps to HTTP 404).
type PoolNotFound struct{ Msg string }

func (e *PoolNotFound) Error() string { return e.Msg }

func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

// parseISO is _parse_iso: epoch seconds of an ISO timestamp, 0 when unparsable.
func parseISO(raw string) float64 {
	s := strings.Replace(raw, "Z", "+00:00", 1)
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02T15:04-07:00", "2006-01-02T15-07:00",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return float64(t.UnixNano()) / 1e9
		}
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return float64(t.UnixNano()) / 1e9
		}
	}
	return 0
}

func validateSubURL(raw string) (string, error) {
	u := pyStrip(raw)
	parts := pyurl.Split(u)
	if checkNetloc(parts.Netloc) != nil {
		return "", errors.New("Invalid IPv6 URL") // a ValueError in Python, not a PoolError
	}
	if (parts.Scheme != "http" && parts.Scheme != "https") || parts.Hostname() == "" {
		return "", &PoolError{"subscription URL must be an http(s) URL"}
	}
	for _, c := range u {
		if c < 33 {
			return "", &PoolError{"subscription URL contains whitespace or control characters"}
		}
	}
	return u, nil
}

// MaskURL shows scheme and host only: subscription URLs embed an account token (in the path or
// the query).
func MaskURL(u string) string {
	parts := pyurl.Split(u)
	if parts.Hostname() == "" {
		return "…"
	}
	netloc := parts.Netloc
	if i := strings.LastIndex(netloc, "@"); i >= 0 {
		netloc = netloc[i+1:]
	}
	return parts.Scheme + "://" + netloc + "/…"
}

// Fetcher downloads a subscription: body text and lower-cased response headers.
type Fetcher func(url string) (string, map[string]string, error)

// Prober probes a proxy URL (see ProbeProxy).
type Prober func(url string) map[string]any

// Options are ProxyPool's keyword arguments. Zero values mean the Python defaults.
type Options struct {
	PortBase int // DefaultPortBase when 0
	Fetcher  Fetcher
	Prober   Prober
	OnChange func()
	OnAlert  func(title, body string)
}

// ordered is an insertion-ordered dict of records.
type ordered struct {
	keys []string
	m    map[string]map[string]any
}

func newOrdered() *ordered { return &ordered{m: map[string]map[string]any{}} }

func (o *ordered) get(k string) (map[string]any, bool) { v, ok := o.m[k]; return v, ok }
func (o *ordered) has(k string) bool                   { _, ok := o.m[k]; return ok }
func (o *ordered) len() int                            { return len(o.keys) }

func (o *ordered) set(k string, v map[string]any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *ordered) del(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, key := range o.keys {
		if key == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *ordered) values() []map[string]any {
	out := make([]map[string]any, len(o.keys))
	for i, k := range o.keys {
		out[i] = o.m[k]
	}
	return out
}

// ProxyPool is the goroutine-safe store of subscriptions and nodes, kept in sync with a Runner.
type ProxyPool struct {
	store    *store.Store
	runner   Runner
	PortBase int
	fetch    Fetcher
	probe    Prober
	onChange func()
	onAlert  func(title, body string)

	mu         sync.Mutex
	subs       *ordered
	nodes      *ordered
	testing    bool
	applyError string
	configGen  uint64 // bumped each time Apply builds a config (under mu)

	applyMu sync.Mutex // serializes runner.Apply so a stale config never lands last

	autoMu  sync.Mutex
	autoStop chan struct{}
}

// NewProxyPool loads the pool from the store. runner may be nil (no sing-box binary); a typed
// nil *SingBoxRunner is treated as nil too.
func NewProxyPool(st *store.Store, runner Runner, opts Options) (*ProxyPool, error) {
	if r, ok := runner.(*SingBoxRunner); ok && r == nil {
		runner = nil
	}
	p := &ProxyPool{
		store:    st,
		runner:   runner,
		PortBase: opts.PortBase,
		fetch:    opts.Fetcher,
		probe:    opts.Prober,
		onChange: opts.OnChange,
		onAlert:  opts.OnAlert,
		subs:     newOrdered(),
		nodes:    newOrdered(),
	}
	if p.PortBase == 0 {
		p.PortBase = DefaultPortBase
	}
	if p.fetch == nil {
		p.fetch = HTTPFetch
	}
	if p.probe == nil {
		p.probe = func(u string) map[string]any { return ProbeProxy(u, 10) }
	}
	if err := p.load(); err != nil {
		return nil, err
	}
	return p, nil
}

// Runner is the sing-box runner, nil when sing-box is unavailable.
func (p *ProxyPool) Runner() Runner { return p.runner }

// ---------------------------------------------------------------- persistence

func (p *ProxyPool) load() error {
	raw, err := p.store.LoadNamedRaw(StoreName)
	if err != nil || raw == nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return err
	}
	m, ok := asMap(data)
	if !ok {
		return nil
	}
	if subs, ok := m["subscriptions"].([]any); ok {
		for _, s := range subs {
			if sub, ok := asMap(s); ok && pyTruthy(sub["id"]) && pyTruthy(sub["url"]) {
				p.subs.set(pyStr(sub["id"]), sub)
			}
		}
	}
	if nodes, ok := m["nodes"].([]any); ok {
		for _, n := range nodes {
			node, ok := asMap(n)
			if !ok || !pyTruthy(node["id"]) {
				continue
			}
			if _, ok := asMap(node["outbound"]); !ok {
				continue
			}
			if _, ok := node["enabled"]; !ok {
				node["enabled"] = true
			}
			if _, ok := node["test"]; !ok {
				node["test"] = nil
			}
			if port, err := pyInt(node["local_port"]); err == nil {
				node["local_port"] = port
			}
			p.nodes.set(pyStr(node["id"]), node)
		}
	}
	return nil
}

func (p *ProxyPool) saveLocked() error {
	return p.store.SaveNamed(StoreName, map[string]any{
		"subscriptions": p.subs.values(),
		"nodes":         p.nodes.values(),
	})
}

func (p *ProxyPool) changed() {
	if p.onChange == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logWarning("proxy pool change hook failed: %v", r)
		}
	}()
	p.onChange()
}

// ---------------------------------------------------------------- views

func nodePort(node map[string]any) int {
	port, _ := pyInt(node["local_port"])
	return port
}

func enabled(rec map[string]any) bool {
	v, ok := rec["enabled"]
	return !ok || pyTruthy(v)
}

func getOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// NodeURL is the loopback proxy URL of a stored node.
func NodeURL(node map[string]any) string {
	return fmt.Sprintf("http://127.0.0.1:%d", nodePort(node))
}

// copyValue deep-copies maps and slices so a view handed out (and JSON-encoded outside p.mu)
// never shares a map with the pool.
func copyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = copyValue(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = copyValue(e)
		}
		return out
	}
	return v
}

func (p *ProxyPool) nodeViewLocked(node map[string]any) map[string]any {
	ob, _ := asMap(node["outbound"])
	tlsOn := false
	if t, ok := asMap(ob["tls"]); ok {
		tlsOn = pyTruthy(t["enabled"])
	}
	var transport any = ""
	if t, ok := asMap(ob["transport"]); ok {
		transport = getOr(t, "type", "")
	}
	sourceName := "手动导入"
	if sub, ok := p.subs.get(strOr(node["source_id"])); ok {
		sourceName = pyStr(sub["name"])
	}
	return map[string]any{
		"id":          node["id"],
		"name":        node["name"],
		"protocol":    getOr(ob, "type", ""),
		"server":      getOr(ob, "server", ""),
		"server_port": getOr(ob, "server_port", 0),
		"tls":         tlsOn,
		"transport":   transport,
		"local_port":  node["local_port"],
		"url":         NodeURL(node),
		"enabled":     enabled(node),
		"source_id":   getOr(node, "source_id", ""),
		"source_name": sourceName,
		"test":        copyValue(node["test"]),
		"created_at":  getOr(node, "created_at", ""),
	}
}

func (p *ProxyPool) subViewLocked(sub map[string]any) map[string]any {
	count := 0
	for _, n := range p.nodes.values() {
		if n["source_id"] == sub["id"] {
			count++
		}
	}
	hours, _ := pyInt(pyOr(sub["auto_update_hours"], 0))
	userinfo := sub["userinfo"]
	if !pyTruthy(userinfo) {
		userinfo = map[string]any{}
	}
	return map[string]any{
		"id":                sub["id"],
		"name":              sub["name"],
		"url_masked":        MaskURL(pyStr(sub["url"])),
		"auto_update_hours": hours,
		"enabled":           enabled(sub),
		"node_count":        count,
		"updated_at":        getOr(sub, "updated_at", ""),
		"last_error":        getOr(sub, "last_error", ""),
		"last_result":       copyValue(sub["last_result"]),
		"userinfo":          copyValue(userinfo),
		"created_at":        getOr(sub, "created_at", ""),
	}
}

func (p *ProxyPool) listNodesLocked() []map[string]any {
	nodes := p.nodes.values()
	sort.SliceStable(nodes, func(i, j int) bool {
		ai, aj := nodes[i]["source_id"] != ManualSource, nodes[j]["source_id"] != ManualSource
		if ai != aj {
			return !ai
		}
		return nodePort(nodes[i]) < nodePort(nodes[j])
	})
	out := make([]map[string]any, len(nodes))
	for i, n := range nodes {
		out[i] = p.nodeViewLocked(n)
	}
	return out
}

// ListNodes returns node views: manual nodes first, then by local port.
func (p *ProxyPool) ListNodes() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listNodesLocked()
}

// ListSubscriptions returns subscription views ordered by creation time. The URL is masked.
func (p *ProxyPool) ListSubscriptions() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	subs := p.subs.values()
	sort.SliceStable(subs, func(i, j int) bool {
		return pyStr(getOr(subs[i], "created_at", "")) < pyStr(getOr(subs[j], "created_at", ""))
	})
	out := make([]map[string]any, len(subs))
	for i, s := range subs {
		out[i] = p.subViewLocked(s)
	}
	return out
}

// Status is the runner status plus pool counters.
func (p *ProxyPool) Status() map[string]any {
	var runner map[string]any
	if p.runner != nil {
		runner = p.runner.Status()
	} else {
		runner = map[string]any{"available": false, "running": false, "version": ""}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	enabledCount := 0
	for _, n := range p.nodes.values() {
		if enabled(n) {
			enabledCount++
		}
	}
	out := make(map[string]any, len(runner)+6)
	for k, v := range runner {
		out[k] = v
	}
	if p.applyError != "" {
		out["error"] = p.applyError
	} else {
		out["error"] = getOr(runner, "error", "")
	}
	out["node_count"] = p.nodes.len()
	out["enabled_count"] = enabledCount
	out["subscription_count"] = p.subs.len()
	out["testing"] = p.testing
	out["port_base"] = p.PortBase
	return out
}

// Snapshot is {"status", "subscriptions", "nodes"}.
func (p *ProxyPool) Snapshot() map[string]any {
	return map[string]any{"status": p.Status(), "subscriptions": p.ListSubscriptions(), "nodes": p.ListNodes()}
}

// ProxyEntries returns the enabled nodes in the shape of the panel's proxy list
// ({"id": "pool-<id>", "label", "url", "custom", "source", "group", "protocol", "test"}).
func (p *ProxyPool) ProxyEntries() []map[string]any {
	out := []map[string]any{}
	for _, node := range p.ListNodes() {
		if node["enabled"] != true {
			continue
		}
		out = append(out, map[string]any{
			"id":       "pool-" + pyStr(node["id"]),
			"label":    node["name"],
			"url":      node["url"],
			"custom":   false,
			"source":   "pool",
			"group":    node["source_name"],
			"protocol": node["protocol"],
			"test":     node["test"],
		})
	}
	return out
}

// TimezoneForURL returns the cached probe IANA timezone for a pool node URL, or "" if unknown.
func (p *ProxyPool) TimezoneForURL(u string) string {
	target := pyStrip(u)
	if target == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, node := range p.nodes.values() {
		if NodeURL(node) == target {
			if test, ok := asMap(node["test"]); ok && pyTruthy(test["ok"]) && pyTruthy(test["timezone"]) {
				return pyStrip(pyStr(test["timezone"]))
			}
			break
		}
	}
	return ""
}

// ---------------------------------------------------------------- mutation helpers

func (p *ProxyPool) allocPort(used map[int]bool) (int, error) {
	port := p.PortBase
	for used[port] {
		port++
	}
	if port > 65535 {
		return 0, &PoolError{"no free local port left for the proxy pool"}
	}
	used[port] = true
	return port, nil
}

// merge merges parsed nodes into sourceID. With replace the source's vanished nodes are dropped.
func (p *ProxyPool) merge(sourceID string, parsed []Node, replace bool) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := 0
	if replace {
		// Drop vanished nodes first so their ports are free for the newcomers.
		incoming := map[string]bool{}
		for _, item := range parsed {
			incoming[NodeKey(item.Outbound)] = true
		}
		var gone []string
		for _, n := range p.nodes.values() {
			if n["source_id"] == sourceID && !incoming[pyStr(n["key"])] {
				gone = append(gone, pyStr(n["id"]))
			}
		}
		for _, nid := range gone {
			p.nodes.del(nid)
			removed++
		}
	}
	byKey := map[string]map[string]any{}
	used := map[int]bool{}
	for _, n := range p.nodes.values() {
		byKey[pyStr(n["key"])] = n
		used[nodePort(n)] = true
	}
	seen := map[string]bool{}
	added, duplicates, updated, overflow := 0, 0, 0, 0
	for _, item := range parsed {
		key := NodeKey(item.Outbound)
		if seen[key] {
			duplicates++
			continue
		}
		seen[key] = true
		if existing, ok := byKey[key]; ok {
			// A subscription refresh keeps its own nodes (and follows renames); anything else is a duplicate.
			if replace && existing["source_id"] == sourceID {
				if existing["name"] != item.Name && existing["name_locked"] != true {
					existing["name"] = item.Name
					updated++
				}
			} else {
				duplicates++
			}
			continue
		}
		if p.nodes.len() >= MaxNodes {
			overflow++
			continue
		}
		port, err := p.allocPort(used)
		if err != nil {
			return nil, err
		}
		nid := key[:12]
		node := map[string]any{
			"id":         nid,
			"key":        key,
			"name":       item.Name,
			"outbound":   item.Outbound,
			"source_id":  sourceID,
			"local_port": port,
			"enabled":    true,
			"test":       nil,
			"created_at": nowISO(),
		}
		p.nodes.set(nid, node)
		byKey[key] = node
		added++
	}
	if err := p.saveLocked(); err != nil {
		return nil, err
	}
	return map[string]any{"added": added, "duplicates": duplicates, "removed": removed, "renamed": updated, "overflow": overflow}, nil
}

// Apply regenerates the sing-box config from enabled nodes and (re)starts the process. Returns an
// error text or "".
func (p *ProxyPool) Apply() string {
	if p.runner == nil {
		return ""
	}
	p.mu.Lock()
	var nodes []map[string]any
	for _, n := range p.nodes.values() {
		if enabled(n) {
			nodes = append(nodes, n)
		}
	}
	var config map[string]any
	if len(nodes) > 0 {
		config = BuildSingboxConfig(nodes, p.runner.LogPath())
	}
	p.configGen++
	gen := p.configGen
	p.mu.Unlock()

	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	p.mu.Lock()
	stale, current := gen != p.configGen, p.applyError
	p.mu.Unlock()
	if stale {
		// A concurrent Apply built a newer config and will apply it; this one is outdated.
		return current
	}
	err := p.runner.Apply(config)
	p.mu.Lock()
	p.applyError = err
	p.mu.Unlock()
	return err
}

func (p *ProxyPool) commit() string {
	err := p.Apply()
	p.changed()
	return err
}

// ---------------------------------------------------------------- subscriptions

type idleReader struct {
	r     io.Reader
	timer *time.Timer
}

func (ir *idleReader) Read(b []byte) (int, error) {
	n, err := ir.r.Read(b)
	ir.timer.Reset(SubFetchTimeout * time.Second)
	return n, err
}

// subClient is shared by every subscription fetch: a transport per call would leave its idle
// keep-alive connections (and their goroutines) behind. The proxy comes from the environment,
// which is fixed for the process.
var subClient = &http.Client{Transport: &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	DisableCompression:  true,
	ForceAttemptHTTP2:   true,
	MaxIdleConnsPerHost: 2,
	IdleConnTimeout:     90 * time.Second,
}}

// HTTPFetch is the default Fetcher (urllib with a 25 s socket timeout, 5 MB cap).
func HTTPFetch(rawURL string) (string, map[string]string, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var fired atomic.Bool
	timer := time.AfterFunc(SubFetchTimeout*time.Second, func() {
		fired.Store(true)
		cancel()
	})
	defer timer.Stop()
	fail := func(err error) error {
		timer.Stop()
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // never echo the URL: it carries the account token
		}
		reason := err.Error()
		if fired.Load() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			reason = "timed out"
		}
		// TODO(port): other reasons are Go's network error texts, not urllib's.
		return &PoolError{"cannot fetch subscription: " + reason}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, fail(err)
	}
	req.Header.Set("User-Agent", SubUserAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := subClient.Do(req)
	if err != nil {
		return "", nil, fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, &PoolError{fmt.Sprintf("subscription server answered HTTP %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(&idleReader{r: resp.Body, timer: timer}, MaxSubBytes+1))
	if err != nil {
		return "", nil, fail(err)
	}
	if len(body) > MaxSubBytes {
		return "", nil, &PoolError{"subscription is larger than 5 MB"}
	}
	headers := map[string]string{}
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			headers[strings.ToLower(k)] = vals[len(vals)-1]
		}
	}
	return decodeUTF8Replace(body), headers, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func clampHours(v any) (int, error) {
	h, err := pyInt(pyOr(v, 0))
	if err != nil {
		return 0, err
	}
	return max(0, min(168, h)), nil
}

// AddSubscription adds a subscription ({"url", "name", "auto_update_hours"}) and fetches it once.
// Returns {"subscription": view|nil, "result": refresh result}.
func (p *ProxyPool) AddSubscription(data map[string]any) (map[string]any, error) {
	u, err := validateSubURL(strOr(data["url"]))
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.subs.len() >= MaxSubscriptions {
		p.mu.Unlock()
		return nil, &PoolError{fmt.Sprintf("at most %d subscriptions", MaxSubscriptions)}
	}
	for _, s := range p.subs.values() {
		if s["url"] == u {
			p.mu.Unlock()
			return nil, &PoolError{"this subscription URL is already added"}
		}
	}
	sid := "sub-" + randomHex(4)
	fallback := pyurl.Split(u).Hostname()
	if fallback == "" {
		fallback = "订阅"
	}
	name := CleanName(data["name"], fallback)
	hours, err := clampHours(data["auto_update_hours"])
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	sub := map[string]any{
		"id":                sid,
		"name":              name,
		"url":               u,
		"auto_update_hours": hours,
		"enabled":           true,
		"created_at":        nowISO(),
		"updated_at":        "",
		"last_error":        "",
	}
	p.subs.set(sid, sub)
	err = p.saveLocked()
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	result, err := p.RefreshSubscription(sid)
	if err != nil {
		var pe *PoolError
		if errors.As(err, &pe) {
			// First fetch failed: forget it so the same URL can be retried after fixing the cause.
			p.mu.Lock()
			p.subs.del(sid)
			serr := p.saveLocked()
			p.mu.Unlock()
			if serr != nil {
				return nil, serr
			}
			p.changed()
		}
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var view any
	if s, ok := p.subs.get(sid); ok {
		view = p.subViewLocked(s)
	}
	return map[string]any{"subscription": view, "result": result}, nil
}

// UpdateSubscription changes name, url, auto_update_hours and/or enabled; returns the view.
func (p *ProxyPool) UpdateSubscription(sid string, data map[string]any) (map[string]any, error) {
	p.mu.Lock()
	sub, ok := p.subs.get(sid)
	if !ok {
		p.mu.Unlock()
		return nil, &PoolNotFound{"subscription not found: " + sid}
	}
	if _, ok := data["name"]; ok {
		sub["name"] = CleanName(data["name"], pyStr(sub["name"]))
	}
	if pyTruthy(data["url"]) {
		u, err := validateSubURL(pyStr(data["url"]))
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		for _, s := range p.subs.values() {
			if s["url"] == u && s["id"] != sid {
				p.mu.Unlock()
				return nil, &PoolError{"this subscription URL is already added"}
			}
		}
		sub["url"] = u
	}
	if _, ok := data["auto_update_hours"]; ok {
		hours, err := clampHours(data["auto_update_hours"])
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		sub["auto_update_hours"] = hours
	}
	if v, ok := data["enabled"]; ok {
		sub["enabled"] = pyTruthy(v)
	}
	err := p.saveLocked()
	view := p.subViewLocked(sub)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	p.changed()
	return view, nil
}

// DeleteSubscription removes a subscription and its nodes; returns the number of nodes removed.
func (p *ProxyPool) DeleteSubscription(sid string) (int, error) {
	p.mu.Lock()
	if !p.subs.has(sid) {
		p.mu.Unlock()
		return 0, &PoolNotFound{"subscription not found: " + sid}
	}
	p.subs.del(sid)
	var gone []string
	for _, n := range p.nodes.values() {
		if n["source_id"] == sid {
			gone = append(gone, pyStr(n["id"]))
		}
	}
	for _, nid := range gone {
		p.nodes.del(nid)
	}
	err := p.saveLocked()
	p.mu.Unlock()
	if err != nil {
		return 0, err
	}
	p.commit()
	return len(gone), nil
}

func isPoolOrParseError(err error) bool {
	var pe *PoolError
	var pa *ParseError
	return errors.As(err, &pe) || errors.As(err, &pa)
}

// RefreshSubscription fetches and merges one subscription. Returns {"added", "duplicates",
// "removed", "renamed", "overflow", "skipped", "info_nodes", "format", "apply_error"}.
func (p *ProxyPool) RefreshSubscription(sid string) (map[string]any, error) {
	p.mu.Lock()
	sub, ok := p.subs.get(sid)
	if !ok {
		p.mu.Unlock()
		return nil, &PoolNotFound{"subscription not found: " + sid}
	}
	u := pyStr(sub["url"])
	p.mu.Unlock()

	var parsed *ParseResult
	var counts map[string]any
	text, headers, err := p.fetch(u)
	if err == nil {
		parsed, err = ParseSubscription(text)
	}
	if err == nil && len(parsed.Nodes) == 0 {
		err = &PoolError{"subscription contains no usable nodes"}
	}
	if err == nil {
		counts, err = p.merge(sid, parsed.Nodes, true)
	}
	if err != nil {
		if !isPoolOrParseError(err) {
			return nil, err
		}
		p.mu.Lock()
		var serr error
		if s, ok := p.subs.get(sid); ok {
			s["last_error"] = err.Error()
			s["updated_at"] = nowISO()
			serr = p.saveLocked()
		}
		p.mu.Unlock()
		if serr != nil {
			return nil, serr
		}
		p.changed()
		return nil, &PoolError{err.Error()}
	}
	result := map[string]any{}
	for k, v := range counts {
		result[k] = v
	}
	result["skipped"] = len(parsed.Skipped)
	result["info_nodes"] = parsed.InfoNodes
	result["format"] = parsed.Fmt
	p.mu.Lock()
	var serr error
	if s, ok := p.subs.get(sid); ok {
		s["last_error"] = ""
		s["updated_at"] = nowISO()
		s["last_result"] = copyValue(result)
		info := map[string]any{}
		for k, v := range ParseUserinfoHeader(headers["subscription-userinfo"]) {
			info[k] = v
		}
		s["userinfo"] = info
		serr = p.saveLocked()
	}
	p.mu.Unlock()
	if serr != nil {
		return nil, serr
	}
	applyErr := p.commit()
	result["apply_error"] = applyErr
	// The stored last_result gains apply_error in memory only (as in Python, where the saved
	// copy predates the apply). Store a fresh map: views may be encoding the previous one.
	p.mu.Lock()
	if s, ok := p.subs.get(sid); ok {
		s["last_result"] = copyValue(result)
	}
	p.mu.Unlock()
	return result, nil
}

// RefreshDue refreshes subscriptions whose auto-update interval elapsed.
func (p *ProxyPool) RefreshDue() ([]string, error) { return p.RefreshDueAt(time.Now()) }

// RefreshDueAt is refresh_due(now=...). Failures are logged and alerted; an unexpected error
// (e.g. the store cannot be written) stops the run and is returned.
func (p *ProxyPool) RefreshDueAt(now time.Time) ([]string, error) {
	ts := float64(now.UnixNano()) / 1e9
	p.mu.Lock()
	var due []string
	for _, s := range p.subs.values() {
		hours, _ := pyInt(pyOr(s["auto_update_hours"], 0))
		if enabled(s) && hours > 0 && ts-parseISO(strOr(s["updated_at"])) >= float64(hours*3600) {
			due = append(due, pyStr(s["id"]))
		}
	}
	p.mu.Unlock()
	done := []string{}
	for _, sid := range due {
		if _, err := p.RefreshSubscription(sid); err != nil {
			var pe *PoolError
			var nf *PoolNotFound
			if !errors.As(err, &pe) && !errors.As(err, &nf) {
				return done, err
			}
			logWarning("auto-update of subscription %s failed: %s", sid, err)
			if p.onAlert != nil {
				p.mu.Lock()
				name := sid
				if s, ok := p.subs.get(sid); ok {
					name = pyStr(getOr(s, "name", sid))
				}
				p.mu.Unlock()
				func() {
					defer func() {
						if r := recover(); r != nil {
							logWarning("proxy pool alert hook failed: %v", r)
						}
					}()
					p.onAlert("订阅自动更新失败 · "+name, err.Error())
				}()
			}
			continue
		}
		done = append(done, sid)
	}
	return done, nil
}

// ---------------------------------------------------------------- manual import & nodes

// ImportText imports pasted links / a pasted subscription body into the manual source. Returns
// {"added", "duplicates", "removed", "renamed", "overflow", "skipped", "skip_reasons",
// "info_nodes", "format"[, "apply_error"]}.
func (p *ProxyPool) ImportText(text string) (map[string]any, error) {
	parsed, err := ParseSubscription(text)
	if err != nil {
		return nil, &PoolError{err.Error()}
	}
	if len(parsed.Nodes) == 0 {
		reasons := sortedSet(parsed.Skipped)
		if len(reasons) > 3 {
			reasons = reasons[:3]
		}
		msg := "no usable nodes"
		if len(reasons) > 0 {
			msg += ": " + strings.Join(reasons, "; ")
		}
		return nil, &PoolError{msg}
	}
	counts, err := p.merge(ManualSource, parsed.Nodes, false)
	if err != nil {
		return nil, err
	}
	reasons := sortedSet(parsed.Skipped)
	if len(reasons) > 5 {
		reasons = reasons[:5]
	}
	result := map[string]any{}
	for k, v := range counts {
		result[k] = v
	}
	result["skipped"] = len(parsed.Skipped)
	result["skip_reasons"] = reasons
	result["info_nodes"] = parsed.InfoNodes
	result["format"] = parsed.Fmt
	if counts["added"].(int) > 0 {
		result["apply_error"] = p.commit()
	}
	return result, nil
}

// UpdateNode renames ({"name"}) and/or enables/disables ({"enabled"}) a node; returns its view.
func (p *ProxyPool) UpdateNode(nid string, data map[string]any) (map[string]any, error) {
	p.mu.Lock()
	node, ok := p.nodes.get(nid)
	if !ok {
		p.mu.Unlock()
		return nil, &PoolNotFound{"node not found: " + nid}
	}
	restart := false
	if _, ok := data["name"]; ok {
		node["name"] = CleanName(data["name"], pyStr(node["name"]))
		node["name_locked"] = true
	}
	if v, ok := data["enabled"]; ok && pyTruthy(v) != enabled(node) {
		node["enabled"] = pyTruthy(v)
		restart = true
	}
	err := p.saveLocked()
	view := p.nodeViewLocked(node)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if restart {
		p.commit()
	} else {
		p.changed()
	}
	return view, nil
}

// DeleteNodes removes nodes by id; returns how many existed.
func (p *ProxyPool) DeleteNodes(ids []string) (int, error) {
	p.mu.Lock()
	var gone []string
	seen := map[string]bool{}
	for _, nid := range ids {
		// TODO(port): Python raises KeyError when an id is listed twice; duplicates are ignored here.
		if p.nodes.has(nid) && !seen[nid] {
			seen[nid] = true
			gone = append(gone, nid)
		}
	}
	for _, nid := range gone {
		p.nodes.del(nid)
	}
	var err error
	if len(gone) > 0 {
		err = p.saveLocked()
	}
	p.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if len(gone) > 0 {
		p.commit()
	}
	return len(gone), nil
}

// DeleteFailed removes the nodes whose last test failed.
func (p *ProxyPool) DeleteFailed() (int, error) {
	p.mu.Lock()
	var ids []string
	for _, n := range p.nodes.values() {
		if test, ok := asMap(n["test"]); ok && !pyTruthy(test["ok"]) {
			ids = append(ids, pyStr(n["id"]))
		}
	}
	p.mu.Unlock()
	return p.DeleteNodes(ids)
}

// ---------------------------------------------------------------- testing

// TestNodes probes enabled nodes (all when ids is empty) through their local inbounds, on a
// goroutine when background is true (the HTTP API uses true). Returns {"started": n}.
func (p *ProxyPool) TestNodes(ids []string, background bool) (map[string]any, error) {
	if p.runner == nil || !pyTruthy(p.runner.Status()["running"]) {
		return nil, &PoolError{"sing-box is not running; nothing to test"}
	}
	p.mu.Lock()
	if p.testing {
		p.mu.Unlock()
		return nil, &PoolError{"a node test is already running"}
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	type target struct{ id, url string }
	var targets []target
	for _, n := range p.nodes.values() {
		if enabled(n) && (len(ids) == 0 || want[pyStr(n["id"])]) {
			targets = append(targets, target{pyStr(n["id"]), NodeURL(n)})
		}
	}
	if len(targets) == 0 {
		p.mu.Unlock()
		return nil, &PoolError{"no enabled nodes to test"}
	}
	p.testing = true
	p.mu.Unlock()
	p.changed()

	run := func() {
		defer func() {
			if r := recover(); r != nil {
				logWarning("proxy pool test failed: %v", r)
			}
			p.mu.Lock()
			p.testing = false
			p.mu.Unlock()
			p.changed()
		}()
		sem := make(chan struct{}, TestWorkers)
		var wg sync.WaitGroup
		for _, t := range targets {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				res := p.probe(t.url)
				out := make(map[string]any, len(res)+1)
				for k, v := range res {
					if k != "url" {
						out[k] = v
					}
				}
				out["tested_at"] = nowISO()
				p.mu.Lock()
				if node, ok := p.nodes.get(t.id); ok {
					node["test"] = out
				}
				p.mu.Unlock()
			}()
		}
		wg.Wait()
		p.mu.Lock()
		err := p.saveLocked()
		p.mu.Unlock()
		if err != nil {
			logWarning("proxy pool test results not saved: %s", err)
		}
	}
	if background {
		go run()
	} else {
		run()
	}
	return map[string]any{"started": len(targets)}, nil
}

// StartAutoUpdate checks subscriptions for due auto-updates on a goroutine (network I/O stays off
// the task scheduler). interval <= 0 means 300 s.
func (p *ProxyPool) StartAutoUpdate(interval time.Duration) {
	if interval <= 0 {
		interval = 300 * time.Second
	}
	p.autoMu.Lock()
	defer p.autoMu.Unlock()
	if p.autoStop != nil {
		return
	}
	stop := make(chan struct{})
	p.autoStop = stop
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						logWarning("subscription auto-update failed: %v", r)
					}
				}()
				if _, err := p.RefreshDue(); err != nil {
					logWarning("subscription auto-update failed: %s", err)
				}
			}()
		}
	}()
}

// Shutdown stops the auto-update goroutine and sing-box.
func (p *ProxyPool) Shutdown() {
	p.autoMu.Lock()
	if p.autoStop != nil {
		close(p.autoStop)
		p.autoStop = nil
	}
	p.autoMu.Unlock()
	if p.runner != nil {
		p.runner.Shutdown()
	}
}
