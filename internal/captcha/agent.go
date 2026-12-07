package captcha

// Port of backend/captcha_agent.py: a direct Vision API hCaptcha solver for OpenAI-compatible
// (/chat/completions) and Anthropic (/v1/messages) endpoints. It reads the open board on the
// browser goroutine through the Bridge, sends the prompt, example images and numbered tiles to
// the model, selects the returned 1-based tiles and submits until hCaptcha accepts.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// SystemPrompt is the Vision model system prompt.
const SystemPrompt = "You are an expert visual classifier solving an hCaptcha image tile challenge. " +
	"You receive the challenge prompt, optional example images of the target object, " +
	"and numbered tile images (Tile 1..Tile N in reading order: left to right, top to bottom). " +
	"Inspect every tile carefully and be strict: only select tiles that clearly match the prompt. " +
	"Never guess randomly because a wrong answer triggers a harder board. " +
	`Respond with STRICT JSON only (no markdown code fences, no extra text): ` +
	`{"tiles": [1, 4, 7], "reason": "short summary"}`

// VisionAPIError is raised when the configured Vision API fails (VisionApiError).
type VisionAPIError struct{ Msg string }

func (e *VisionAPIError) Error() string { return e.Msg }

func vErr(format string, a ...any) error { return &VisionAPIError{Msg: fmt.Sprintf(format, a...)} }

// LocalHosts mirrors config.LOCAL_HOSTS.
var LocalHosts = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}

var dockerInternalHosts = map[string]bool{"host.docker.internal": true, "gateway.docker.internal": true}

// IsLocalOrPrivateHost mirrors config.is_local_or_private_host: loopback, a Docker service name,
// or an RFC1918 / private IP (link-local excluded).
// TODO(port): share with internal/config once the platform half lands.
func IsLocalOrPrivateHost(hostname string) bool {
	host := strings.Trim(strings.ToLower(strings.TrimSpace(hostname)), "[]")
	if host == "" {
		return false
	}
	if LocalHosts[host] || dockerInternalHosts[host] {
		return true
	}
	// Single-label Docker Compose service hostnames (e.g. "mailhub", "novnc", "xray")
	if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		stripped := strings.NewReplacer("-", "", "_", "").Replace(host)
		if stripped != "" && isAlnum(stripped) {
			return true
		}
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	if ip.IsLinkLocalUnicast() || inAny(ip, linkLocal) {
		return false
	}
	return ip.IsLoopback() || PyIsPrivate(ip)
}

func isAlnum(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

var pyPrivateV4 = mustPrefixes("0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/29", "192.0.0.170/31", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32")
var pyPrivateV6 = mustPrefixes("::1/128", "::/128", "::ffff:0:0/96", "100::/64", "2001::/23", "2001:2::/48",
	"2001:db8::/32", "2001:10::/28", "fc00::/7", "fe80::/10")
var sharedV4 = mustPrefixes("100.64.0.0/10")
var linkLocal = mustPrefixes("169.254.0.0/16", "fe80::/10")

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

func inAny(ip netip.Addr, nets []netip.Prefix) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// PyIsPrivate mirrors Python ipaddress is_private (3.10 tables). An IPv4-mapped IPv6 address is
// IPv6 here, as in Python.
func PyIsPrivate(ip netip.Addr) bool {
	if ip.Is4() {
		return inAny(ip, pyPrivateV4)
	}
	return inAny(ip.WithZone(""), pyPrivateV6)
}

// PyIsGlobal mirrors Python ipaddress is_global.
func PyIsGlobal(ip netip.Addr) bool {
	if ip.Is4() {
		return !inAny(ip, sharedV4) && !PyIsPrivate(ip)
	}
	return !PyIsPrivate(ip)
}

// ResolveProvider picks "openai" or "anthropic".
func ResolveProvider(apiBase, provider string) string {
	mode := strings.ToLower(strings.TrimSpace(provider))
	if mode == "" {
		mode = "auto"
	}
	if mode == "openai" || mode == "anthropic" {
		return mode
	}
	lower := strings.ToLower(strings.TrimSpace(apiBase))
	if strings.Contains(lower, "anthropic.com") || strings.HasSuffix(strings.TrimRight(lower, "/"), "/messages") {
		return "anthropic"
	}
	return "openai"
}

// BuildEndpointURL returns the completions / messages endpoint for apiBase.
func BuildEndpointURL(apiBase, provider string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		return "", vErr("CAPTCHA_API_BASE is empty")
	}
	if provider == "anthropic" {
		switch {
		case strings.HasSuffix(base, "/messages"):
			return base, nil
		case strings.HasSuffix(base, "/v1"):
			return base + "/messages", nil
		}
		return base + "/v1/messages", nil
	}
	switch {
	case strings.HasSuffix(base, "/chat/completions"):
		return base, nil
	case strings.HasSuffix(base, "/v1"):
		return base + "/chat/completions", nil
	}
	return base + "/v1/chat/completions", nil
}

// BuildModelsURL returns the standard model-list endpoint (GET /v1/models).
func BuildModelsURL(apiBase, provider string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		return "", vErr("API base URL is empty")
	}
	for _, suffix := range []string{"/chat/completions", "/messages"} {
		base = strings.TrimSuffix(base, suffix)
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/models", nil
	}
	return base + "/v1/models", nil
}

var (
	fenceRE  = regexp.MustCompile("(?i)```(?:json)?\\s*([\\s\\S]*?)```")
	objRE    = regexp.MustCompile(`\{[\s\S]*\}`)
	arrRE    = regexp.MustCompile(`\[\s*\d+(?:\s*,\s*\d+)*\s*\]`)
	numberRE = regexp.MustCompile(`\b(\d{1,2})\b`)
)

func cleanTiles(items any, tileCount int) []int {
	set := map[int]bool{}
	if list, ok := items.([]any); ok {
		for _, x := range list {
			n, ok := pyInt(x)
			if ok && 1 <= n && n <= tileCount {
				set[n] = true
			}
		}
	}
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// pyInt mirrors int(x) for JSON values.
func pyInt(x any) (int, bool) {
	switch v := x.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return int(i), true
		}
		if f, err := v.Float64(); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return int(f), true
		}
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return i, true
		}
	}
	return 0, false
}

func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case json.Number:
		f, _ := t.Float64()
		return f != 0
	}
	return true
}

func firstTruthy(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && pyTruthy(v) {
			return v
		}
	}
	return nil
}

func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "True"
		}
		return "False"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func loadJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false // trailing data: json.loads rejects it
	}
	return v, true
}

func fromDict(m map[string]any, tileCount int) ([]int, string) {
	tiles := cleanTiles(firstTruthy(m, "tiles", "indices", "selected"), tileCount)
	reason := truncate(strings.TrimSpace(pyStr(firstTruthy(m, "reason", "explanation"))), 160)
	return tiles, reason
}

// ParseTileSelection extracts sorted unique 1-based tile indices (1..tileCount) and a reason.
func ParseTileSelection(text string, tileCount int) ([]int, string) {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return []int{}, ""
	}
	candidate := raw
	if m := fenceRE.FindStringSubmatch(raw); m != nil {
		candidate = strings.TrimSpace(m[1])
	}
	for _, blob := range []string{candidate, raw} {
		if v, ok := loadJSON(blob); ok {
			switch t := v.(type) {
			case map[string]any:
				return fromDict(t, tileCount)
			case []any:
				return cleanTiles(t, tileCount), ""
			}
		}
	}
	if m := objRE.FindString(candidate); m != "" {
		if v, ok := loadJSON(m); ok {
			if t, ok := v.(map[string]any); ok {
				return fromDict(t, tileCount)
			}
		}
	}
	if m := arrRE.FindString(candidate); m != "" {
		if v, ok := loadJSON(m); ok {
			return cleanTiles(v, tileCount), truncate(candidate, 120)
		}
	}
	set := map[int]bool{}
	for _, m := range numberRE.FindAllStringSubmatch(candidate, -1) {
		n, _ := strconv.Atoi(m[1])
		if 1 <= n && n <= tileCount {
			set[n] = true
		}
	}
	nums := make([]int, 0, len(set))
	for n := range set {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	return nums, truncate(candidate, 120)
}

// TileDecision is VisionClient.select_tiles' result.
type TileDecision struct {
	Tiles    []int
	Reason   string
	RawText  string
	Provider string
	Model    string
}

// Vision is what the solver needs from a vision client (tests use fakes).
type Vision interface {
	Provider() string
	Model() string
	Configured() bool
	SelectTiles(ch Challenge) (TileDecision, error)
}

// VisionClient is the standard OpenAI Chat Completions & Anthropic Messages vision client.
type VisionClient struct {
	APIBase  string
	APIKey   string
	ModelID  string
	provider string
	Endpoint string
	ProxyURL string
	Timeout  time.Duration
}

// NewVisionClient builds a client. An unconfigured client is allowed (the panel fills it in
// later); it fails only when used.
func NewVisionClient(apiBase, apiKey, model, provider, proxyURL string) *VisionClient {
	c := &VisionClient{
		APIBase:  strings.TrimRight(strings.TrimSpace(apiBase), "/"),
		APIKey:   strings.TrimSpace(apiKey),
		ModelID:  strings.TrimSpace(model),
		ProxyURL: strings.TrimSpace(proxyURL),
		Timeout:  90 * time.Second,
	}
	c.provider = ResolveProvider(c.APIBase, provider)
	if c.APIBase != "" {
		c.Endpoint, _ = BuildEndpointURL(c.APIBase, c.provider)
	}
	return c
}

func (c *VisionClient) Provider() string { return c.provider }
func (c *VisionClient) Model() string    { return c.ModelID }

// Configured reports an endpoint, a key and a model.
func (c *VisionClient) Configured() bool { return c.APIBase != "" && c.APIKey != "" && c.ModelID != "" }

func (c *VisionClient) httpClient(target string, timeout time.Duration) *http.Client {
	host := ""
	if u, err := url.Parse(target); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	tr := &http.Transport{Proxy: nil}
	// Never proxy local/container endpoints (e.g. a local API proxy on 127.0.0.1).
	if c.ProxyURL != "" && !LocalHosts[host] && !IsLocalOrPrivateHost(host) {
		if pu, err := url.Parse(c.ProxyURL); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

func (c *VisionClient) headers(withContentType bool) http.Header {
	h := http.Header{}
	if withContentType {
		h.Set("Content-Type", "application/json")
	}
	h.Set("User-Agent", "selfhost-helper/1.0")
	if c.provider == "anthropic" {
		h.Set("x-api-key", c.APIKey)
		h.Set("anthropic-version", "2023-06-01")
	} else {
		h.Set("Authorization", "Bearer "+c.APIKey)
	}
	return h
}

func readLimited(r io.Reader, n int64) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, n))
	return b
}

func urlReason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

// ListModels returns model ids from the provider's model-list endpoint, sorted.
func (c *VisionClient) ListModels(timeout time.Duration) ([]string, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	u, err := BuildModelsURL(c.APIBase, c.provider)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, vErr("model list endpoint must use http:// or https://")
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, vErr("model list failed: %v", err)
	}
	req.Header = c.headers(false)
	resp, err := c.httpClient(u, timeout).Do(req)
	if err != nil {
		return nil, vErr("model list unreachable: %s", urlReason(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		detail := string(readLimited(resp.Body, 300))
		return nil, vErr("model list HTTP %d: %s", resp.StatusCode, detail)
	}
	body := readLimited(resp.Body, 2*1024*1024)
	payload, ok := loadJSON(string(bytes.ToValidUTF8(body, []byte("�"))))
	if !ok {
		return nil, vErr("model list failed: invalid JSON")
	}
	m, _ := payload.(map[string]any)
	items, ok := m["data"].([]any)
	if m == nil || !ok {
		return nil, vErr("model list response has no data array")
	}
	set := map[string]bool{}
	for _, it := range items {
		if d, ok := it.(map[string]any); ok && pyTruthy(d["id"]) {
			set[pyStr(d["id"])] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func (c *VisionClient) userContent(ch Challenge) []map[string]any {
	n := len(ch.Tiles)
	content := []map[string]any{{
		"type": "text",
		"text": fmt.Sprintf("Challenge prompt: %s\nGrid: %s (%d tiles, numbered 1..%d in reading order: left to right, top to bottom).",
			ch.Prompt, ch.Grid, n, n),
	}}
	img := func(raw []byte) map[string]any {
		if c.provider == "anthropic" {
			return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": B64(raw)}}
		}
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + B64(raw), "detail": "high"}}
	}
	for i, raw := range ch.Examples {
		content = append(content, map[string]any{"type": "text", "text": fmt.Sprintf("Example %d of the target:", i+1)}, img(raw))
	}
	for i, raw := range ch.Tiles {
		content = append(content, map[string]any{"type": "text", "text": fmt.Sprintf("Tile %d:", i+1)}, img(raw))
	}
	content = append(content, map[string]any{
		"type": "text",
		"text": `Return ONLY JSON: {"tiles": [<1-based integers>], "reason": "<short note>"}.`,
	})
	return content
}

func (c *VisionClient) payload(ch Challenge) map[string]any {
	if c.provider == "anthropic" {
		return map[string]any{
			"model": c.ModelID, "temperature": 0, "max_tokens": 256, "system": SystemPrompt,
			"messages": []any{map[string]any{"role": "user", "content": c.userContent(ch)}},
		}
	}
	return map[string]any{
		"model": c.ModelID, "temperature": 0, "max_tokens": 256,
		"messages": []any{
			map[string]any{"role": "system", "content": SystemPrompt},
			map[string]any{"role": "user", "content": c.userContent(ch)},
		},
	}
}

func extractResponseText(provider string, payload map[string]any) string {
	textParts := func(blocks any) string {
		var parts []string
		list, _ := blocks.([]any)
		for _, b := range list {
			if d, ok := b.(map[string]any); ok && d["type"] == "text" && pyTruthy(d["text"]) {
				parts = append(parts, pyStr(d["text"]))
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	if provider == "anthropic" {
		return textParts(payload["content"])
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		return ""
	}
	first, ok := choices[0].(map[string]any)
	if !ok {
		return ""
	}
	msg, _ := first["message"].(map[string]any)
	switch content := msg["content"].(type) {
	case string:
		return strings.TrimSpace(content)
	case []any:
		return textParts(content)
	}
	return ""
}

// SelectTiles queries the vision model and returns the chosen tiles.
func (c *VisionClient) SelectTiles(ch Challenge) (TileDecision, error) {
	if !strings.HasPrefix(c.Endpoint, "http://") && !strings.HasPrefix(c.Endpoint, "https://") {
		return TileDecision{}, vErr("vision API endpoint must use http:// or https://")
	}
	body, err := json.Marshal(c.payload(ch))
	if err != nil {
		return TileDecision{}, vErr("%s request failed: %v", c.provider, err)
	}
	req, err := http.NewRequest(http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return TileDecision{}, vErr("%s request failed: %v", c.provider, err)
	}
	req.Header = c.headers(true)
	resp, err := c.httpClient(c.Endpoint, c.Timeout).Do(req)
	if err != nil {
		return TileDecision{}, vErr("%s unreachable: %s", c.provider, urlReason(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		detail := string(bytes.ToValidUTF8(readLimited(resp.Body, 1500), []byte("�")))
		return TileDecision{}, vErr("%s HTTP %d: %s", c.provider, resp.StatusCode, detail)
	}
	raw := string(bytes.ToValidUTF8(readLimited(resp.Body, 512*1024), []byte("�")))
	v, ok := loadJSON(raw)
	if !ok {
		return TileDecision{}, vErr("%s returned invalid JSON", c.provider)
	}
	payload, _ := v.(map[string]any)
	text := extractResponseText(c.provider, payload)
	tiles, reason := ParseTileSelection(text, len(ch.Tiles))
	return TileDecision{Tiles: tiles, Reason: reason, RawText: truncate(text, 300), Provider: c.provider, Model: c.ModelID}, nil
}

// SolveResult is CaptchaSolver.solve's outcome.
type SolveResult struct {
	Solved    bool
	Cancelled bool
	Closed    bool
	Rounds    []map[string]any
}

// Solver drives the open hCaptcha tile challenge via Vision API calls (CaptchaSolver).
type Solver struct {
	Bridge *Bridge
	Board  Board
	// Sleep replaces time.Sleep (tests make it a no-op).
	Sleep func(time.Duration)

	mu        sync.Mutex
	client    Vision
	maxRounds int
	enabled   bool
}

// NewSolver returns an enabled solver.
func NewSolver(bridge *Bridge, client Vision, maxRounds int) *Solver {
	return &Solver{Bridge: bridge, Board: NativeBoard{}, client: client, maxRounds: max(1, maxRounds), enabled: true}
}

// Client returns the current vision client.
func (s *Solver) Client() Vision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// MaxRounds returns the configured round limit.
func (s *Solver) MaxRounds() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxRounds
}

// Ready is true when the solver is switched on and has an endpoint, key and model.
func (s *Solver) Ready() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled && s.client != nil && s.client.Configured()
}

// Reconfigure swaps in new settings; a solve already running keeps the client it started with.
func (s *Solver) Reconfigure(client Vision, maxRounds int, enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = client
	s.maxRounds = max(1, maxRounds)
	s.enabled = enabled
}

func (s *Solver) sleep(d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(d)
		return
	}
	time.Sleep(d)
}

type boardRead struct {
	alreadySolved bool
	missingFrame  bool
	challenge     *Challenge
}

var errNoPage = errors.New("No active browser page is bound to the captcha bridge")

func (s *Solver) readBoard(attempt int) (boardRead, error) {
	v, err := s.Bridge.Commands().Call(func() (any, error) {
		page := s.Bridge.Page()
		if page == nil {
			return nil, errNoPage
		}
		if s.Board.TokenLength(page) > 20 {
			return boardRead{alreadySolved: true}, nil
		}
		// Only the visibly open board counts: a hidden or stale challenge iframe has no tiles.
		frame := s.Board.FindOpenChallengeFrame(page)
		if frame == nil || !IsFrameAttached(frame) {
			if s.Board.TokenLength(page) > 20 {
				return boardRead{alreadySolved: true}, nil
			}
			return boardRead{missingFrame: true}, nil
		}
		ch := s.Board.ReadChallenge(frame, attempt)
		return boardRead{challenge: &ch}, nil
	}, 60*time.Second)
	if err != nil {
		return boardRead{}, err
	}
	return v.(boardRead), nil
}

func (s *Solver) applyAndSubmit(indices []int) (map[string]any, error) {
	v, err := s.Bridge.Commands().Call(func() (any, error) {
		page := s.Bridge.Page()
		if page == nil {
			return nil, errNoPage
		}
		frame := s.Board.FindOpenChallengeFrame(page)
		if frame == nil || !IsFrameAttached(frame) {
			tok := s.Board.TokenLength(page)
			return map[string]any{"accepted": tok > 20, "token_length": tok, "challenge_gone": true}, nil
		}
		sel := s.Board.SelectTiles(frame, indices)
		res := s.Board.Submit(frame)
		res["selected"] = sel["selected"]
		res["token_length"] = s.Board.TokenLength(page)
		s.Bridge.setLastSubmit(res)
		if b, _ := res["accepted"].(bool); b {
			s.Bridge.Solved.Set()
		}
		return res, nil
	}, 60*time.Second)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func boolOf(m map[string]any, k string) bool { b, _ := m[k].(bool); return b }

func pyList(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pyRepr renders a string like Python repr() (single quotes unless the text has one).
func pyRepr(s string) string {
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`) + "'"
}

// Solve runs up to maxRounds rounds. onEvent receives (level, message) progress lines.
// A returned error mirrors an exception escaping CaptchaSolver.solve.
func (s *Solver) Solve(onEvent func(level, message string)) (SolveResult, error) {
	emit := func(level, message string) {
		// The session's own event log already writes to the process log.
		s.Bridge.Note(message, onEvent == nil)
		if onEvent != nil {
			onEvent(level, message)
		}
	}
	s.mu.Lock()
	client, maxRounds := s.client, s.maxRounds
	s.mu.Unlock()
	rounds := []map[string]any{}
	emptyRounds := 0
	for n := 1; n <= maxRounds; n++ {
		if s.Bridge.Cancelled.IsSet() {
			return SolveResult{Cancelled: true, Rounds: rounds}, nil
		}
		s.Bridge.setAttempt(n)
		board, err := s.readBoard(n)
		if err != nil {
			return SolveResult{Rounds: rounds}, err
		}
		if board.alreadySolved {
			s.Bridge.Solved.Set()
			emit("info", "hCaptcha already cleared")
			return SolveResult{Solved: true, Rounds: rounds}, nil
		}
		if board.missingFrame {
			// The board closed without a token (hCaptcha resets it after too many misses).
			emit("warn", fmt.Sprintf("Round %d/%d: challenge closed without a token", n, maxRounds))
			rounds = append(rounds, map[string]any{"round": n, "error": "challenge closed"})
			return SolveResult{Closed: true, Rounds: rounds}, nil
		}
		ch := board.challenge
		if ch == nil || len(ch.Tiles) == 0 {
			// Brief grace wait in case hCaptcha is still swapping tiles between boards.
			s.sleep(1200 * time.Millisecond)
			board, err = s.readBoard(n)
			if err != nil {
				return SolveResult{Rounds: rounds}, err
			}
			if board.alreadySolved {
				s.Bridge.Solved.Set()
				return SolveResult{Solved: true, Rounds: rounds}, nil
			}
			ch = board.challenge
			if ch == nil || len(ch.Tiles) == 0 {
				emit("warn", fmt.Sprintf("Round %d/%d: no challenge tiles visible", n, maxRounds))
				rounds = append(rounds, map[string]any{"round": n, "error": "no tiles visible"})
				emptyRounds++
				if emptyRounds >= 2 {
					return SolveResult{Closed: true, Rounds: rounds}, nil
				}
				continue
			}
		}
		emptyRounds = 0

		if ch.BlankTiles*2 > len(ch.Tiles) {
			// Answering a board of loading placeholders costs a round; let the images load.
			emit("warn", fmt.Sprintf("Round %d/%d: %d tiles still loading; re-reading", n, maxRounds, ch.BlankTiles))
			s.sleep(1500 * time.Millisecond)
			board, err = s.readBoard(n)
			if err != nil {
				return SolveResult{Rounds: rounds}, err
			}
			if board.alreadySolved {
				s.Bridge.Solved.Set()
				return SolveResult{Solved: true, Rounds: rounds}, nil
			}
			if board.challenge != nil {
				ch = board.challenge
			}
			if ch.BlankTiles*2 > len(ch.Tiles) {
				rounds = append(rounds, map[string]any{"round": n, "error": "tiles still loading"})
				continue
			}
		}

		emit("info", fmt.Sprintf("Vision solver (%s/%s) round %d/%d: %s (%d tiles, %d examples)",
			client.Provider(), client.Model(), n, maxRounds, pyRepr(ch.Prompt), len(ch.Tiles), len(ch.Examples)))
		if s.Bridge.Cancelled.IsSet() {
			return SolveResult{Cancelled: true, Rounds: rounds}, nil
		}
		decision, err := client.SelectTiles(*ch)
		if err != nil {
			var ve *VisionAPIError
			if !errors.As(err, &ve) {
				return SolveResult{Rounds: rounds}, err
			}
			emit("error", fmt.Sprintf("Vision API failed on round %d: %s", n, err))
			rounds = append(rounds, map[string]any{"round": n, "error": truncate(err.Error(), 300)})
			break
		}
		picked := decision.Tiles
		if picked == nil {
			picked = []int{}
		}
		msg := "Vision solver selected tiles " + pyList(picked)
		if decision.Reason != "" {
			msg += " — " + decision.Reason
		}
		emit("info", msg)

		res, err := s.applyAndSubmit(picked)
		if err != nil {
			return SolveResult{Rounds: rounds}, err
		}
		selected := res["selected"]
		if selected == nil {
			selected = []int{}
		}
		button, _ := res["button"].(string)
		rounds = append(rounds, map[string]any{
			"round":      n,
			"prompt":     ch.Prompt,
			"tile_count": len(ch.Tiles),
			"picked":     picked,
			"selected":   selected,
			"reason":     decision.Reason,
			"accepted":   boolOf(res, "accepted"),
			"button":     button,
			"retry":      boolOf(res, "retry"),
		})
		if boolOf(res, "accepted") || s.Bridge.Solved.IsSet() {
			s.Bridge.Solved.Set()
			emit("info", "hCaptcha accepted the answer")
			return SolveResult{Solved: true, Rounds: rounds}, nil
		}
		if boolOf(res, "retry") {
			emit("warn", "hCaptcha asked to try again; reading fresh images")
		} else {
			emit("info", "hCaptcha served another board; continuing")
		}
		s.sleep(time.Second)
	}
	return SolveResult{Solved: s.Bridge.Solved.IsSet(), Rounds: rounds}, nil
}
