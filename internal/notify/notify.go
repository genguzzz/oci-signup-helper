// Package notify is backend/notify.py: panel-configured push notifications (Telegram and Bark).
//
// Settings live in the encrypted store (notify.enc) and are edited from the panel. The bot token
// and Bark device URLs are write-only through the API: reads return has_* flags and a masked hint.
//
// Messages are built from task names, stage names and status text only. Every body passes through
// privacy.RedactText, so a stray e-mail address or card number never leaves the server. Sends run
// on a small worker pool so a slow push service never blocks the task engine.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
	"github.com/genguzzz/oci-signup-helper/internal/telegram"
)

func logger() *slog.Logger { return slog.Default().With("logger", "backend.notify") }

const (
	StoreName   = "notify"
	TelegramAPI = "https://api.telegram.org"
	SendTimeout = 15 * time.Second
)

// Event ids (also the keys of the per-event switches in the panel).
const (
	EvStarted   = "task_started"
	EvHuman     = "task_awaiting_human"
	EvCompleted = "task_completed"
	EvFailed    = "task_failed"
	EvStopped   = "task_stopped"
	EvProxy     = "proxy_pool"
)

var (
	AllEvents     = []string{EvStarted, EvHuman, EvCompleted, EvFailed, EvStopped, EvProxy}
	DefaultEvents = []string{EvStarted, EvHuman, EvCompleted, EvFailed}
	// TimeSensitive: Bark "timeSensitive" breaks through iOS Focus: only for events that need the person now.
	TimeSensitive = map[string]bool{EvHuman: true, EvCompleted: true, EvFailed: true}
	EventEmoji    = map[string]string{EvStarted: "▶️", EvHuman: "🙋", EvCompleted: "✅", EvFailed: "❌", EvStopped: "⏹", EvProxy: "🌐"}
)

// NotifyError is a bad notification setting (maps to HTTP 400).
type NotifyError struct{ Msg string }

func (e *NotifyError) Error() string { return e.Msg }

// Message is one notification.
type Message struct {
	Event string
	Title string
	Body  string
	URL   string
}

func defaultSettings() map[string]any {
	events := make([]any, len(DefaultEvents))
	for i, e := range DefaultEvents {
		events[i] = e
	}
	return map[string]any{
		"telegram":       map[string]any{"enabled": false, "bot_token": "", "chat_id": "", "proxy_url": ""},
		"bark":           map[string]any{"enabled": false, "device_urls": "", "group": "表单助手", "sound": "", "icon": "", "proxy_url": ""},
		"events":         events,
		"include_detail": true,
	}
}

func isAllEvent(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, e := range AllEvents {
		if e == s {
			return true
		}
	}
	return false
}

// splitList is _split_list: comma/semicolon/whitespace separated http(s) URLs without trailing "/".
func splitList(raw any) []string {
	s := jsonval.StringOr(raw, "")
	s = strings.NewReplacer(",", "\n", ";", "\n").Replace(s)
	out := []string{}
	for _, item := range strings.FieldsFunc(s, jsonval.IsSpace) {
		item = strings.TrimRight(jsonval.Strip(item), "/")
		if strings.HasPrefix(item, "https://") || strings.HasPrefix(item, "http://") {
			out = append(out, item)
		}
	}
	return out
}

func maskBark(u string) string {
	parts := pyurl.Split(u)
	if parts.Netloc != "" {
		return parts.Scheme + "://" + parts.Netloc + "/…"
	}
	return "…"
}

func maskToken(token string) string {
	n := utf8.RuneCountInString(token)
	if n > 10 {
		r := []rune(token)
		return string(r[:4]) + "…" + string(r[n-3:])
	}
	if token != "" {
		return "已设置"
	}
	return ""
}

// ------------------------------------------------------------------------------- transport

// PostJSON is post_json: POST JSON to url, optionally tunnelled through a loopback SOCKS5/HTTP proxy.
// Returns the status and up to 4096 bytes of the body.
func PostJSON(rawURL string, payload any, proxyURL string, timeout time.Duration) (int, string, error) {
	parts := pyurl.Split(rawURL)
	if (parts.Scheme != "http" && parts.Scheme != "https") || parts.Hostname() == "" {
		return 0, "", &NotifyError{"push URL must be http(s)"}
	}
	host := parts.Hostname()
	port, err := parts.Port()
	if err != nil {
		return 0, "", err
	}
	if port == 0 {
		port = 80
		if parts.Scheme == "https" {
			port = 443
		}
	}
	path := parts.Path
	if path == "" {
		path = "/"
	}
	if parts.Query != "" {
		path += "?" + parts.Query
	}
	body, err := marshalNoEscape(payload)
	if err != nil {
		return 0, "", err
	}
	var dial func(ctx context.Context, network, addr string) (net.Conn, error)
	if proxyURL != "" {
		proxy := pyurl.Split(proxyURL)
		pport, perr := proxy.Port()
		dial = func(_ context.Context, _, _ string) (net.Conn, error) {
			if perr != nil {
				return nil, perr
			}
			if proxy.Scheme == "socks5" || proxy.Scheme == "socks5h" {
				if pport == 0 {
					pport = 1080
				}
				return telegram.Socks5Connect(proxy.Hostname(), pport, host, port, timeout)
			}
			if pport == 0 {
				pport = 8080
			}
			return telegram.HTTPProxyConnect(proxy.Hostname(), pport, host, port, timeout)
		}
	}
	client := telegram.NewHTTPClient(timeout, dial)
	hostport := net.JoinHostPort(host, strconv.Itoa(port))
	req, err := http.NewRequest(http.MethodPost, parts.Scheme+"://"+hostport+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if (parts.Scheme == "https" && port == 443) || (parts.Scheme == "http" && port == 80) {
		if strings.Contains(host, ":") {
			req.Host = "[" + host + "]"
		} else {
			req.Host = host
		}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", telegram.UnwrapURLError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return 0, "", err
	}
	return resp.StatusCode, telegram.DecodeReplace(raw), nil
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SendTelegram is send_telegram.
func SendTelegram(cfg map[string]any, msg Message) error {
	token := jsonval.StringOr(cfg["bot_token"], "")
	text := msg.Title
	if msg.Body != "" {
		text += "\n" + msg.Body
	}
	if msg.URL != "" {
		text += "\n" + msg.URL
	}
	payload := map[string]any{"chat_id": cfg["chat_id"], "text": jsonval.TruncRunes(text, 4000), "disable_web_page_preview": true}
	status, raw, err := PostJSON(fmt.Sprintf("%s/bot%s/sendMessage", TelegramAPI, token), payload, jsonval.StringOr(cfg["proxy_url"], ""), SendTimeout)
	if err != nil {
		return errors.New(privacy.RedactText(fmt.Sprintf("telegram: %s", err), token))
	}
	if status != 200 {
		return errors.New(privacy.RedactText(fmt.Sprintf("telegram: HTTP %d %s", status, jsonval.TruncRunes(raw, 160)), token))
	}
	return nil
}

// SendBark is send_bark.
func SendBark(cfg map[string]any, msg Message) error {
	targets := splitList(cfg["device_urls"])
	if len(targets) == 0 {
		return errors.New("bark: no device URL")
	}
	body := msg.Body
	if body == "" {
		body = msg.Title
	}
	level := "active"
	if TimeSensitive[msg.Event] {
		level = "timeSensitive"
	}
	payload := map[string]any{
		"title": msg.Title,
		"body":  body,
		"group": jsonval.Or(cfg["group"], "表单助手"),
		"level": level,
	}
	for _, key := range []string{"sound", "icon"} {
		if jsonval.Bool(cfg[key]) {
			payload[key] = cfg[key]
		}
	}
	if msg.URL != "" {
		payload["url"] = msg.URL
	}
	var failures []string
	for _, target := range targets {
		status, raw, err := PostJSON(target, payload, jsonval.StringOr(cfg["proxy_url"], ""), SendTimeout)
		if err == nil {
			var code any
			if strings.HasPrefix(jsonval.Strip(raw), "{") {
				var decoded any
				if jerr := json.Unmarshal([]byte(raw), &decoded); jerr != nil {
					// TODO(port): json.JSONDecodeError text differs from Go's decoder message.
					err = jerr
				} else if m, ok := decoded.(map[string]any); ok {
					code = m["code"]
				}
			}
			if err == nil {
				codeOK := code == nil
				if f, isNum := code.(float64); isNum && f == 200 {
					codeOK = true
				}
				if status != 200 || !codeOK {
					failures = append(failures, fmt.Sprintf("%s HTTP %d", maskBark(target), status))
				}
				continue
			}
		}
		failures = append(failures, fmt.Sprintf("%s %s", maskBark(target), jsonval.TruncRunes(privacy.RedactText(err.Error(), target), 120)))
	}
	if len(failures) > 0 {
		return errors.New("bark: " + strings.Join(failures, "; "))
	}
	return nil
}

// Senders is SENDERS (iteration order: telegram, bark).
var senderOrder = []string{"telegram", "bark"}

var senders = map[string]func(map[string]any, Message) error{"telegram": SendTelegram, "bark": SendBark}

// ------------------------------------------------------------------------------- hub

// Store is the part of store.Store the hub uses.
type Store interface {
	Load(name string) (any, error)
	SaveNamed(name string, state any) error
}

// NotifyHub holds settings, validates updates, and fans messages out to ready channels.
type NotifyHub struct {
	store         Store
	allowNonLocal bool
	PublicURL     string

	mu       sync.Mutex
	settings map[string]any
	last     map[string]map[string]string
	pool     *workerPool
}

// NewNotifyHub is NotifyHub(store, allow_non_local=..., public_url=...).
func NewNotifyHub(st Store, allowNonLocal bool, publicURL string) (*NotifyHub, error) {
	h := &NotifyHub{
		store:         st,
		allowNonLocal: allowNonLocal,
		PublicURL:     strings.TrimRight(publicURL, "/"),
		settings:      defaultSettings(),
		last:          map[string]map[string]string{},
		pool:          newWorkerPool(2),
	}
	raw, err := st.Load(StoreName)
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); ok {
		for _, key := range senderOrder {
			if in, ok := m[key].(map[string]any); ok {
				dst := h.settings[key].(map[string]any)
				for k, v := range in {
					dst[k] = v
				}
			}
		}
		if evs, ok := m["events"].([]any); ok {
			filtered := []any{}
			for _, e := range evs {
				if isAllEvent(e) {
					filtered = append(filtered, e)
				}
			}
			h.settings["events"] = filtered
		}
		if v, has := m["include_detail"]; has {
			h.settings["include_detail"] = jsonval.Bool(v)
		}
	}
	return h, nil
}

// ---------------------------------------------------------------- settings

func (h *NotifyHub) channel(name string) map[string]any { return h.settings[name].(map[string]any) }

func (h *NotifyHub) ready(channel string) bool {
	cfg := h.channel(channel)
	if channel == "telegram" {
		return jsonval.Bool(cfg["bot_token"]) && jsonval.Bool(cfg["chat_id"])
	}
	return len(splitList(cfg["device_urls"])) > 0
}

func (h *NotifyHub) channelState(channel string) string {
	if !jsonval.Bool(h.channel(channel)["enabled"]) {
		return "disabled"
	}
	if h.ready(channel) {
		return "ok"
	}
	return "not_configured"
}

// ChannelState is channel_state: "disabled", "ok" or "not_configured".
func (h *NotifyHub) ChannelState(channel string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.channelState(channel)
}

func lastOrNil(m map[string]map[string]string, k string) any {
	if v, ok := m[k]; ok {
		cp := make(map[string]any, len(v))
		for kk, vv := range v {
			cp[kk] = vv
		}
		return cp
	}
	return nil
}

func eventsList(v any) []any {
	evs, _ := v.([]any)
	out := make([]any, len(evs))
	copy(out, evs)
	return out
}

// PublicSettings is public_settings(): never contains the token or device URLs.
func (h *NotifyHub) PublicSettings() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	tg := h.channel("telegram")
	bark := h.channel("bark")
	devices := splitList(bark["device_urls"])
	hints := make([]any, len(devices))
	for i, u := range devices {
		hints[i] = maskBark(u)
	}
	all := make([]any, len(AllEvents))
	for i, e := range AllEvents {
		all[i] = e
	}
	return map[string]any{
		"telegram": map[string]any{
			"enabled":    jsonval.Bool(tg["enabled"]),
			"chat_id":    jsonval.Get(tg, "chat_id", ""),
			"proxy_url":  jsonval.Get(tg, "proxy_url", ""),
			"has_token":  jsonval.Bool(tg["bot_token"]),
			"token_hint": maskToken(jsonval.StringOr(tg["bot_token"], "")),
			"state":      h.channelState("telegram"),
			"last":       lastOrNil(h.last, "telegram"),
		},
		"bark": map[string]any{
			"enabled":      jsonval.Bool(bark["enabled"]),
			"group":        jsonval.Get(bark, "group", ""),
			"sound":        jsonval.Get(bark, "sound", ""),
			"icon":         jsonval.Get(bark, "icon", ""),
			"proxy_url":    jsonval.Get(bark, "proxy_url", ""),
			"device_count": len(devices),
			"device_hints": hints,
			"state":        h.channelState("bark"),
			"last":         lastOrNil(h.last, "bark"),
		},
		"events":         eventsList(h.settings["events"]),
		"all_events":     all,
		"include_detail": jsonval.Bool(h.settings["include_detail"]),
	}
}

func (h *NotifyHub) proxy(raw any) (string, error) {
	v, err := config.ValidateLoopbackProxyURL(jsonval.StringOr(raw, ""), true, h.allowNonLocal)
	if err != nil {
		return "", &NotifyError{err.Error()}
	}
	return v, nil
}

func deepCopy(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func isNumericChat(chat string) bool {
	s := strings.TrimLeft(chat, "-")
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// Update is update(data): validates and saves new settings, returns PublicSettings().
func (h *NotifyHub) Update(data map[string]any) (map[string]any, error) {
	if err := h.update(data); err != nil {
		return nil, err
	}
	return h.PublicSettings(), nil
}

func (h *NotifyHub) update(data map[string]any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	newSettings := deepCopy(h.settings).(map[string]any)
	if tgIn, ok := data["telegram"].(map[string]any); ok {
		tg := newSettings["telegram"].(map[string]any)
		if v, has := tgIn["enabled"]; has {
			tg["enabled"] = jsonval.Bool(v)
		}
		if _, has := tgIn["chat_id"]; has {
			chat := jsonval.Strip(jsonval.StringOr(tgIn["chat_id"], ""))
			if chat != "" && !isNumericChat(chat) {
				return &NotifyError{"Telegram chat ID must be numeric (groups start with -100)"}
			}
			tg["chat_id"] = chat
		}
		token := jsonval.Strip(jsonval.StringOr(tgIn["bot_token"], ""))
		if token != "" {
			if !strings.Contains(token, ":") || strings.IndexFunc(token, jsonval.IsSpace) >= 0 || utf8.RuneCountInString(token) > 100 {
				return &NotifyError{"Telegram bot token looks wrong (expected 123456:ABC...)"}
			}
			tg["bot_token"] = token
		}
		if jsonval.Bool(tgIn["clear_token"]) {
			tg["bot_token"] = ""
		}
		if _, has := tgIn["proxy_url"]; has {
			p, err := h.proxy(tgIn["proxy_url"])
			if err != nil {
				return err
			}
			tg["proxy_url"] = p
		}
	}
	if barkIn, ok := data["bark"].(map[string]any); ok {
		bark := newSettings["bark"].(map[string]any)
		if v, has := barkIn["enabled"]; has {
			bark["enabled"] = jsonval.Bool(v)
		}
		urlsRaw := jsonval.Strip(jsonval.StringOr(barkIn["device_urls"], ""))
		if urlsRaw != "" {
			urls := splitList(urlsRaw)
			if len(urls) == 0 {
				return &NotifyError{"Bark device URL must look like https://api.day.app/<device key>"}
			}
			bark["device_urls"] = strings.Join(urls, "\n")
		}
		if jsonval.Bool(barkIn["clear_devices"]) {
			bark["device_urls"] = ""
		}
		for _, kl := range []struct {
			key   string
			limit int
		}{{"group", 40}, {"sound", 40}, {"icon", 300}} {
			if _, has := barkIn[kl.key]; has {
				bark[kl.key] = jsonval.TruncRunes(jsonval.Strip(jsonval.StringOr(barkIn[kl.key], "")), kl.limit)
			}
		}
		if jsonval.Bool(bark["icon"]) && !strings.HasPrefix(jsonval.String(bark["icon"]), "https://") {
			return &NotifyError{"Bark icon must be an https:// URL"}
		}
		if _, has := barkIn["proxy_url"]; has {
			p, err := h.proxy(barkIn["proxy_url"])
			if err != nil {
				return err
			}
			bark["proxy_url"] = p
		}
	}
	if evs, ok := data["events"].([]any); ok {
		filtered := []any{}
		for _, e := range AllEvents {
			for _, in := range evs {
				if s, isStr := in.(string); isStr && s == e {
					filtered = append(filtered, e)
					break
				}
			}
		}
		newSettings["events"] = filtered
	}
	if v, has := data["include_detail"]; has {
		newSettings["include_detail"] = jsonval.Bool(v)
	}
	h.settings = newSettings
	return h.store.SaveNamed(StoreName, newSettings)
}

func (h *NotifyHub) secrets() []string {
	var out []string
	if tok := h.channel("telegram")["bot_token"]; jsonval.Bool(tok) {
		out = append(out, jsonval.String(tok))
	}
	for _, u := range splitList(h.channel("bark")["device_urls"]) {
		if u != "" {
			out = append(out, u)
		}
	}
	return out
}

// Secrets is the secrets property: bot token and Bark device URLs (for log redaction).
func (h *NotifyHub) Secrets() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.secrets()
}

// AnyEnabled is the any_enabled property.
func (h *NotifyHub) AnyEnabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range senderOrder {
		if h.channelState(c) == "ok" {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- sending

func (h *NotifyHub) sendNow(channel string, cfg map[string]any, msg Message) (errText string) {
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%v", r)
			}
		}()
		return senders[channel](cfg, msg)
	}()
	if err == nil {
		h.mu.Lock()
		h.last[channel] = map[string]string{"ok": "1", "event": msg.Event, "error": ""}
		h.mu.Unlock()
		return ""
	}
	errText = jsonval.TruncRunes(privacy.RedactText(err.Error(), h.Secrets()...), 300)
	h.mu.Lock()
	h.last[channel] = map[string]string{"ok": "", "event": msg.Event, "error": errText}
	h.mu.Unlock()
	logger().Warn(fmt.Sprintf("%s notification failed: %s", channel, errText))
	return errText
}

func (h *NotifyHub) clean(msg Message) Message {
	body := msg.Body
	if v, has := h.settings["include_detail"]; has && !jsonval.Bool(v) {
		body = ""
	}
	u := msg.URL
	if u == "" {
		u = h.PublicURL
	}
	return Message{
		Event: msg.Event,
		Title: jsonval.TruncRunes(privacy.RedactText(msg.Title), 200),
		Body:  jsonval.TruncRunes(privacy.RedactText(body), 1500),
		URL:   u,
	}
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Emit queues msg for every ready channel when its event is switched on. Returns true if queued.
func (h *NotifyHub) Emit(msg Message) bool {
	h.mu.Lock()
	on := false
	for _, e := range eventsList(h.settings["events"]) {
		if s, ok := e.(string); ok && s == msg.Event {
			on = true
			break
		}
	}
	if !on {
		h.mu.Unlock()
		return false
	}
	type target struct {
		channel string
		cfg     map[string]any
	}
	var targets []target
	for _, c := range senderOrder {
		if h.channelState(c) == "ok" {
			targets = append(targets, target{c, copyMap(h.channel(c))})
		}
	}
	clean := h.clean(msg)
	h.mu.Unlock()
	for _, t := range targets {
		t := t
		h.pool.submit(func() { h.sendNow(t.channel, t.cfg, clean) })
	}
	return len(targets) > 0
}

// SendTest is send_test(channel): sends synchronously and returns {"ok": bool, "error": str}.
func (h *NotifyHub) SendTest(channel string) (map[string]any, error) {
	if _, ok := senders[channel]; !ok {
		return nil, &NotifyError{fmt.Sprintf("unknown channel: %s", channel)}
	}
	h.mu.Lock()
	if !h.ready(channel) {
		h.mu.Unlock()
		return nil, &NotifyError{"fill in and save this channel first"}
	}
	cfg := copyMap(h.channel(channel))
	msg := h.clean(Message{Event: EvCompleted, Title: "🔔 表单助手测试通知", Body: "通知通道工作正常。"})
	h.mu.Unlock()
	errText := h.sendNow(channel, cfg, msg)
	return map[string]any{"ok": errText == "", "error": errText}, nil
}

// Shutdown is shutdown(): queued sends are cancelled, running ones are not waited for.
func (h *NotifyHub) Shutdown() { h.pool.shutdown() }

// TaskMessage is task_message(event, task_name, detail, stage).
func TaskMessage(event, taskName, detail, stage string) Message {
	titles := map[string]string{
		EvStarted:   "任务开始",
		EvHuman:     "需要人工处理",
		EvCompleted: "任务完成",
		EvFailed:    "任务失败",
		EvStopped:   "任务已停止",
	}
	name, ok := titles[event]
	if !ok {
		name = event
	}
	title := jsonval.Strip(fmt.Sprintf("%s %s · %s", EventEmoji[event], name, taskName))
	var lines []string
	if stage != "" {
		lines = append(lines, "阶段："+stage)
	}
	if detail != "" {
		lines = append(lines, detail)
	}
	return Message{Event: event, Title: title, Body: strings.Join(lines, "\n")}
}

// ------------------------------------------------------------------------------- worker pool

// workerPool is ThreadPoolExecutor(max_workers=n) with shutdown(wait=False, cancel_futures=True).
type workerPool struct {
	sem  chan struct{}
	stop chan struct{}
	once sync.Once
	wg   sync.WaitGroup
}

func newWorkerPool(n int) *workerPool {
	return &workerPool{sem: make(chan struct{}, n), stop: make(chan struct{})}
}

func (p *workerPool) stopped() bool {
	select {
	case <-p.stop:
		return true
	default:
		return false
	}
}

func (p *workerPool) submit(f func()) {
	if p.stopped() {
		// Python raises "cannot schedule new futures after shutdown"; callers never rely on it.
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		select {
		case p.sem <- struct{}{}:
		case <-p.stop:
			return
		}
		defer func() { <-p.sem }()
		if p.stopped() {
			return
		}
		f()
	}()
}

func (p *workerPool) shutdown() { p.once.Do(func() { close(p.stop) }) }

// wait blocks until every submitted job finished or was cancelled (tests).
func (p *workerPool) wait() { p.wg.Wait() }
