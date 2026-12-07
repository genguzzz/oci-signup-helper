// Package telegram is backend/telegram_bot.py: a single-user Telegram bot for status
// notifications and safe guided-flow control.
//
// Security and compliance guarantees:
//   - Strictly restricted to one TELEGRAM_ALLOWED_CHAT_ID; all other chats are ignored.
//   - Supports ONLY safe control commands: /status, /resume, /pause, /purge, /help.
//   - Never collects, stores, logs, or relays CAPTCHA answers, verification codes,
//     passwords, payment credentials, or identity documents. Any free-text message,
//     photo, or document receives a warning and is immediately discarded.
//   - Optional outbound proxy (SOCKS5/HTTP) is strictly allowlisted to api.telegram.org
//     (and localhost in unit tests) — it is not a general-purpose browser.
package telegram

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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

func logger() *slog.Logger { return slog.Default().With("logger", "backend.telegram") }

// ProxyPolicyError is raised if code ever attempts to route a non-allowlisted host through the proxy.
type ProxyPolicyError struct{ Msg string }

func (e *ProxyPolicyError) Error() string { return e.Msg }

// AssertTelegramHostAllowed ensures the outbound Telegram client ONLY connects to api.telegram.org
// (or localhost in tests). Returns scheme, host, port, path(+query).
// TODO(port): Python's urlparse also strips ";params" from the last path segment; pyurl.Split keeps them.
func AssertTelegramHostAllowed(targetURL string) (scheme, host string, port int, path string, err error) {
	parsed := pyurl.Split(targetURL)
	scheme = strings.ToLower(parsed.Scheme)
	host = strings.ToLower(parsed.Hostname())
	if scheme != "http" && scheme != "https" {
		return "", "", 0, "", &ProxyPolicyError{fmt.Sprintf("unsupported scheme: %s", scheme)}
	}
	if !config.AllowedTelegramHosts[host] && !config.LocalHosts[host] {
		return "", "", 0, "", &ProxyPolicyError{fmt.Sprintf(
			"proxy host policy violation: '%s' is not allowed; "+
				"the optional outbound proxy is strictly limited to api.telegram.org", host)}
	}
	port, err = parsed.Port()
	if err != nil {
		return "", "", 0, "", err
	}
	if port == 0 {
		port = 80
		if scheme == "https" {
			port = 443
		}
	}
	path = parsed.Path
	if path == "" {
		path = "/"
	}
	if parsed.Query != "" {
		path = path + "?" + parsed.Query
	}
	return scheme, host, port, path, nil
}

// proxyDialer is _ProxiedHTTPSConnection.connect: tunnel through socks5/socks5h or HTTP CONNECT.
func proxyDialer(proxyURL string, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(_ context.Context, _, addr string) (net.Conn, error) {
		host, portS, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, _ := strconv.Atoi(portS)
		p := pyurl.Split(proxyURL)
		pport, err := p.Port()
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(p.Scheme) {
		case "socks5", "socks5h":
			if pport == 0 {
				pport = 1080
			}
			return Socks5Connect(p.Hostname(), pport, host, port, timeout)
		case "http", "https":
			if pport == 0 {
				pport = 8080
			}
			return HTTPProxyConnect(p.Hostname(), pport, host, port, timeout)
		}
		return nil, &ProxyPolicyError{fmt.Sprintf("unsupported proxy scheme: %s", strings.ToLower(p.Scheme))}
	}
}

// NewHTTPClient builds a client that behaves like a one-shot http.client connection: no
// environment proxy, no keep-alive, no redirects, no transparent gzip. dial may be nil.
func NewHTTPClient(timeout time.Duration, dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	tr := &http.Transport{
		Proxy:              nil,
		DisableKeepAlives:  true,
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
	}
	if dial != nil {
		tr.DialContext = dial
	} else {
		tr.DialContext = (&net.Dialer{Timeout: timeout}).DialContext
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// UnwrapURLError strips net/http's `Post "<url>": ` prefix so messages read like Python's socket errors.
func UnwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// DecodeReplace is bytes.decode("utf-8", errors="replace").
func DecodeReplace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		sb.WriteRune(r)
		b = b[size:]
	}
	return sb.String()
}

// TelegramClient is the low-level Telegram Bot API client with token redaction and strict host policy.
type TelegramClient struct {
	Token    string
	APIBase  string
	ProxyURL string
}

// NewTelegramClient is TelegramClient(token, api_base, proxy_url). An empty apiBase means
// https://api.telegram.org.
func NewTelegramClient(token, apiBase, proxyURL string) (*TelegramClient, error) {
	if apiBase == "" {
		apiBase = "https://api.telegram.org"
	}
	c := &TelegramClient{Token: token, APIBase: strings.TrimRight(apiBase, "/"), ProxyURL: strings.TrimFunc(proxyURL, unicode.IsSpace)}
	if _, _, _, _, err := AssertTelegramHostAllowed(c.APIBase); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *TelegramClient) wrap(err error) error {
	return errors.New(privacy.RedactText(UnwrapURLError(err).Error(), c.Token))
}

// Call is TelegramClient.call. payload nil means {}.
func (c *TelegramClient) Call(method string, payload map[string]any, timeout time.Duration) (map[string]any, error) {
	targetURL := fmt.Sprintf("%s/bot%s/%s", c.APIBase, c.Token, method)
	scheme, host, port, path, err := AssertTelegramHostAllowed(targetURL)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		payload = map[string]any{}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, c.wrap(err)
	}
	useProxy := c.ProxyURL != "" && !config.LocalHosts[host]
	var dial func(ctx context.Context, network, addr string) (net.Conn, error)
	if scheme == "https" && useProxy {
		dial = proxyDialer(c.ProxyURL, timeout)
	}
	client := NewHTTPClient(timeout, dial)
	req, err := http.NewRequest(http.MethodPost, scheme+"://"+net.JoinHostPort(host, strconv.Itoa(port))+path, bytes.NewReader(body))
	if err != nil {
		return nil, c.wrap(err)
	}
	req.Host = hostHeader(host, port, scheme)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "")
	resp, err := client.Do(req)
	if err != nil {
		return nil, c.wrap(err)
	}
	defer resp.Body.Close()
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, c.wrap(err)
	}
	raw := DecodeReplace(rawBytes)
	if resp.StatusCode != 200 {
		return nil, errors.New(privacy.RedactText(fmt.Sprintf("telegram HTTP %d: %s", resp.StatusCode, runePrefix(raw, 200)), c.Token))
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, c.wrap(err)
	}
	data, ok := decoded.(map[string]any)
	if !ok {
		return nil, c.wrap(fmt.Errorf("'%s' object has no attribute 'get'", pyTypeName(decoded)))
	}
	if !truthy(data["ok"]) {
		desc, has := data["description"]
		if !has {
			desc = "unknown"
		}
		return nil, errors.New(privacy.RedactText(fmt.Sprintf("telegram API error: %s", pyStr(desc)), c.Token))
	}
	return data, nil
}

// hostHeader is what http.client sends as Host: the port only when it is not the default.
func hostHeader(host string, port int, scheme string) string {
	h := host
	if strings.Contains(host, ":") {
		h = "[" + host + "]"
	}
	if (scheme == "https" && port == 443) || (scheme == "http" && port == 80) {
		return h
	}
	return h + ":" + strconv.Itoa(port)
}

// SendMessage is send_message.
func (c *TelegramClient) SendMessage(chatID, text string) error {
	_, err := c.Call("sendMessage", map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}, 15*time.Second)
	return err
}

// GetUpdates is get_updates.
func (c *TelegramClient) GetUpdates(offset, pollSeconds int) ([]any, error) {
	data, err := c.Call("getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         pollSeconds,
		"allowed_updates": []string{"message"},
	}, time.Duration(pollSeconds)*time.Second+10*time.Second)
	if err != nil {
		return nil, err
	}
	if result, ok := data["result"].([]any); ok {
		return result, nil
	}
	return []any{}, nil
}

// API is the client surface TelegramBot needs (TelegramClient, or a fake in tests).
type API interface {
	SendMessage(chatID, text string) error
	GetUpdates(offset, pollSeconds int) ([]any, error)
}

const (
	// SafetyWarning is TelegramBot.SAFETY_WARNING.
	SafetyWarning = "For your security, this bot only accepts commands (/status, /resume, /pause, /purge, /help). " +
		"Please never send CAPTCHA answers, one-time verification codes, passwords, payment card details, " +
		"or identity documents here. Your message was not stored or logged."
	// HelpText is TelegramBot.HELP_TEXT.
	HelpText = "Self-hosted helper bot (single-user, accessibility mode)\n\n" +
		"Commands:\n" +
		"/status - Show current step and voice-friendly guidance\n" +
		"/resume - Resume after you complete a human verification step on the site page\n" +
		"/pause  - Pause the guided workflow\n" +
		"/purge  - Immediately delete all temporary saved details from the server\n" +
		"/help   - Show this message\n\n" +
		"Security reminder: Never send CAPTCHA answers, OTP codes, passwords, card numbers, or ID documents."
	// DefaultPollSeconds is the poll_seconds default.
	DefaultPollSeconds = 25
)

// TelegramBotOptions are the TelegramBot keyword arguments.
type TelegramBotOptions struct {
	Client        API
	AllowedChatID string
	OnStatus      func() string
	OnResume      func() string
	OnPause       func() string
	OnPurge       func() string
	PollSeconds   int // 0 means DefaultPollSeconds
}

// TelegramBot is the single-user bot for status alerts and safe /status /resume /pause /purge commands.
type TelegramBot struct {
	Client        API
	AllowedChatID string
	PollSeconds   int

	onStatus, onResume, onPause, onPurge func() string

	mu      sync.Mutex
	stopCh  chan struct{}
	stopped bool
	done    chan struct{}
	offset  int
}

// NewTelegramBot is TelegramBot(...).
func NewTelegramBot(o TelegramBotOptions) *TelegramBot {
	poll := o.PollSeconds
	if poll == 0 {
		poll = DefaultPollSeconds
	}
	return &TelegramBot{
		Client:        o.Client,
		AllowedChatID: strings.TrimFunc(o.AllowedChatID, unicode.IsSpace),
		PollSeconds:   poll,
		onStatus:      o.OnStatus,
		onResume:      o.OnResume,
		onPause:       o.OnPause,
		onPurge:       o.OnPurge,
	}
}

// Notify sends text to the allowed chat; failures are logged, never raised.
func (b *TelegramBot) Notify(text string) {
	if err := b.Client.SendMessage(b.AllowedChatID, text); err != nil {
		logger().Warn(fmt.Sprintf("telegram notify failed: %s", err))
	}
}

func call(f func() string) string {
	if f == nil {
		return ""
	}
	return f()
}

// HandleUpdate processes a single Telegram update safely. Returns the reply text, ok=false if ignored.
func (b *TelegramBot) HandleUpdate(update map[string]any) (string, bool) {
	msg, ok := update["message"].(map[string]any)
	if !ok {
		return "", false
	}
	chat, _ := msg["chat"].(map[string]any)
	var chatID string
	if v, has := chat["id"]; has {
		chatID = strings.TrimFunc(pyStr(v), unicode.IsSpace)
	}
	if chatID != b.AllowedChatID {
		// Strict single-user isolation: ignore unauthorized chats completely.
		logger().Info("ignored telegram update from unauthorized chat")
		return "", false
	}

	// Reject photos, documents, voice clips, contacts, etc. without logging content.
	for _, forbidden := range []string{"photo", "document", "video", "audio", "voice", "contact"} {
		if _, has := msg[forbidden]; has {
			return SafetyWarning, true
		}
	}

	rawText, isStr := msg["text"].(string)
	if !isStr {
		return SafetyWarning, true
	}
	cmd := ""
	if fields := strings.FieldsFunc(rawText, unicode.IsSpace); len(fields) > 0 {
		cmd = strings.ToLower(fields[0])
	}
	// Strip optional @botusername suffix
	if i := strings.Index(cmd, "@"); i >= 0 {
		cmd = cmd[:i]
	}

	switch cmd {
	case "/start", "/help":
		return HelpText, true
	case "/status":
		return call(b.onStatus), true
	case "/resume":
		return call(b.onResume), true
	case "/pause":
		return call(b.onPause), true
	case "/purge":
		return call(b.onPurge), true
	}
	// Any free-form text (could accidentally be an OTP code or CAPTCHA answer) is never echoed or logged.
	return SafetyWarning, true
}

// Start starts the polling goroutine (no-op while it is running).
func (b *TelegramBot) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done != nil {
		select {
		case <-b.done:
		default:
			return
		}
	}
	b.stopCh = make(chan struct{})
	b.stopped = false
	b.done = make(chan struct{})
	go b.pollLoop(b.stopCh, b.done)
}

// Stop signals the polling goroutine and waits up to 3 s for it to exit.
func (b *TelegramBot) Stop() {
	b.mu.Lock()
	if b.stopCh != nil && !b.stopped {
		close(b.stopCh)
		b.stopped = true
	}
	done := b.done
	b.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (b *TelegramBot) pollLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	logger().Info("telegram bot polling started (single authorized chat)")
	for {
		select {
		case <-stop:
			return
		default:
		}
		if err := b.pollOnce(); err != nil {
			logger().Warn(fmt.Sprintf("telegram poll error: %s", err))
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Second):
			}
		}
	}
}

func (b *TelegramBot) pollOnce() error {
	updates, err := b.Client.GetUpdates(b.offset, b.PollSeconds)
	if err != nil {
		return err
	}
	for _, u := range updates {
		upd, ok := u.(map[string]any)
		if !ok {
			return fmt.Errorf("'%s' object has no attribute 'get'", pyTypeName(u))
		}
		if uid, isInt := pyIntValue(upd["update_id"]); isInt && uid >= b.offset {
			b.offset = uid + 1
		}
		if reply, ok := b.HandleUpdate(upd); ok && reply != "" {
			b.Notify(reply)
		}
	}
	return nil
}
