// Package config is backend/config.py: environment-based configuration with strict localhost,
// Docker, and proxy guardrails. Site hostnames live in targets.go.
package config

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
	"github.com/genguzzz/oci-signup-helper/internal/sso"
)

var (
	LocalHosts            = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}
	DockerInternalHosts   = map[string]bool{"host.docker.internal": true, "gateway.docker.internal": true}
	AllowedTelegramHosts  = map[string]bool{"api.telegram.org": true}
	ValidCaptchaProviders = map[string]bool{"auto": true, "openai": true, "anthropic": true}
)

func isAlnumASCIIOrUnicode(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r > 127) {
			return false
		}
	}
	return true
}

// IsLocalOrPrivateHost: loopback, a Docker service name, or RFC1918/private IP.
func IsLocalOrPrivateHost(hostname string) bool {
	host := strings.Trim(strings.ToLower(strings.TrimSpace(hostname)), "[]")
	if host == "" {
		return false
	}
	if LocalHosts[host] || DockerInternalHosts[host] {
		return true
	}
	if !strings.Contains(host, ".") && !strings.Contains(host, ":") &&
		isAlnumASCIIOrUnicode(strings.NewReplacer("-", "", "_", "").Replace(host)) {
		return true
	}
	ip, ok := pyurl.ParseIP(host)
	if !ok {
		return false
	}
	if pyurl.IsLinkLocal(ip) {
		return false
	}
	return pyurl.IsLoopback(ip) || pyurl.IsPrivate(ip)
}

// Config mirrors the Python Config dataclass.
type Config struct {
	ListenHost            string
	ListenPort            int
	VaultPassword         string
	AdminPassword         string
	SSO                   sso.Config // SELFHOST_SSO_*: optional sign-in through an OpenID Connect provider
	DataDir               string
	DataTTLMinutes        int
	PublicURL             string
	DraftProfileFile      string // "" = None
	PurgeDraftFile        bool
	MailhubURL            string
	MailhubToken          string
	TelegramBotToken      string
	TelegramAllowedChatID string
	TelegramProxyURL      string
	TelegramAPIBase       string
	TelegramPollSeconds   int
	BrowserProxyURL       string
	NovncURL              string
	NovncDisplay          string
	BrowserEnabled        bool
	BrowserHeadless       bool
	BrowserKernel         string
	CaptchaAPIProvider    string
	CaptchaAPIBase        string
	CaptchaAPIKey         string
	CaptchaModel          string
	CaptchaAPIProxy       string
	CaptchaMaxRounds      int
	CaptchaSolveEnabled   bool
	AllowNonLocal         bool
	DisplayMode           string
	NovncWebRoot          string
	RuntimeDir            string
	OperatorIdleMinutes   int
	ProxyPresetsRaw       string
	SingboxPortBase       int
}

// Defaults matching the dataclass defaults (used by tests that build a Config directly).
func Defaults() Config {
	return Config{DisplayMode: "shared", NovncWebRoot: "/usr/share/novnc", RuntimeDir: "run",
		OperatorIdleMinutes: 30, SingboxPortBase: 21000}
}

func (c *Config) CaptchaSolverConfigured() bool {
	return c.CaptchaAPIBase != "" && c.CaptchaAPIKey != "" && c.CaptchaModel != ""
}
func (c *Config) CaptchaSolverActive() bool {
	return c.CaptchaSolveEnabled && c.CaptchaSolverConfigured()
}
func (c *Config) MailhubEnabled() bool { return c.MailhubURL != "" && c.MailhubToken != "" }
func (c *Config) TelegramEnabled() bool {
	return c.TelegramBotToken != "" && c.TelegramAllowedChatID != ""
}
func (c *Config) BrowserProxyAllowed() bool {
	if c.BrowserProxyURL == "" {
		return false
	}
	host := pyurl.Split(c.BrowserProxyURL).Hostname()
	if LocalHosts[host] {
		return true
	}
	return c.AllowNonLocal && IsLocalOrPrivateHost(host)
}

// ParseBool is _parse_bool.
func ParseBool(raw string, def bool) bool {
	if raw == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func assertNoCtrlOrWS(val, name string) error {
	for _, ch := range val {
		if ch <= 0x20 || ch == 0x7f {
			return fmt.Errorf("%s must not contain whitespace or control characters", name)
		}
	}
	return nil
}

func validateServiceURL(raw, name string, allowNonLocal bool) (string, error) {
	if raw == "" {
		return "", nil
	}
	if err := assertNoCtrlOrWS(raw, name); err != nil {
		return "", err
	}
	p := pyurl.Split(raw)
	if p.Scheme != "http" && p.Scheme != "https" {
		return "", fmt.Errorf("%s must use http or https", name)
	}
	host := p.Hostname()
	if !LocalHosts[host] && !(allowNonLocal && IsLocalOrPrivateHost(host)) {
		return "", fmt.Errorf("%s must point to a local host on this server", name)
	}
	return strings.TrimRight(raw, "/"), nil
}

// ValidateServiceURL is exported for the mail locator / browser half.
func ValidateServiceURL(raw, name string, allowNonLocal bool) (string, error) {
	return validateServiceURL(raw, name, allowNonLocal)
}

func validateHTTPURL(raw, name string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if err := assertNoCtrlOrWS(raw, name); err != nil {
		return "", err
	}
	p := pyurl.Split(raw)
	if (p.Scheme != "http" && p.Scheme != "https") || p.Hostname() == "" {
		return "", fmt.Errorf("%s must be a valid http or https URL", name)
	}
	return strings.TrimRight(raw, "/"), nil
}

// ValidateHTTPURL is _validate_http_url.
func ValidateHTTPURL(raw, name string) (string, error) { return validateHTTPURL(raw, name) }

func validateTelegramAPIBase(raw string) (string, error) {
	base := raw
	if base == "" {
		base = "https://api.telegram.org"
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	p := pyurl.Split(base)
	host := p.Hostname()
	if p.Scheme != "http" && p.Scheme != "https" {
		return "", errors.New("TELEGRAM_API_BASE must use http or https")
	}
	if !AllowedTelegramHosts[host] && !LocalHosts[host] {
		return "", errors.New("TELEGRAM_API_BASE must be https://api.telegram.org (or localhost in tests)")
	}
	return base, nil
}

// ValidateLoopbackProxyURL is validate_loopback_proxy_url.
func ValidateLoopbackProxyURL(raw string, allowEmpty, allowNonLocal bool) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		if allowEmpty {
			return "", nil
		}
		return "", errors.New("proxy URL is required")
	}
	if err := assertNoCtrlOrWS(val, "proxy URL"); err != nil {
		return "", err
	}
	p := pyurl.Split(val)
	switch p.Scheme {
	case "socks5", "socks5h", "http", "https":
	default:
		return "", errors.New("proxy URL must use socks5, socks5h, http, or https")
	}
	port, err := p.Port()
	if err != nil {
		return "", err
	}
	if p.Hostname() == "" || port == 0 {
		return "", errors.New("proxy URL must include host and port")
	}
	host := p.Hostname()
	if !LocalHosts[host] && !(allowNonLocal && IsLocalOrPrivateHost(host)) {
		return "", errors.New("proxy URL must point to a loopback address on this server (127.0.0.1 / localhost)")
	}
	return val, nil
}

// ValidateProxyURL is _validate_proxy_url (any host).
func ValidateProxyURL(raw, name string) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", nil
	}
	if err := assertNoCtrlOrWS(val, name); err != nil {
		return "", err
	}
	p := pyurl.Split(val)
	switch p.Scheme {
	case "socks5", "socks5h", "http", "https":
	default:
		return "", fmt.Errorf("%s must use socks5, socks5h, http, or https", name)
	}
	port, err := p.Port()
	if err != nil {
		return "", err
	}
	if p.Hostname() == "" || port == 0 {
		return "", fmt.Errorf("%s must include host and port", name)
	}
	return val, nil
}

// Env is a lookup function (os.Getenv-like); missing keys read as "".
type Env map[string]string

func (e Env) get(k string) string { return e[k] }

// ResolveCaptchaConfig resolves provider, api_base, api_key, model.
func ResolveCaptchaConfig(env Env) (provider, apiBase, apiKey, model string, err error) {
	provider = strings.ToLower(strings.TrimSpace(env.get("CAPTCHA_API_PROVIDER")))
	if provider == "" {
		provider = "auto"
	}
	if !ValidCaptchaProviders[provider] {
		return "", "", "", "", errors.New("CAPTCHA_API_PROVIDER must be one of: auto, openai, anthropic")
	}
	apiBase = strings.TrimSpace(env.get("CAPTCHA_API_BASE"))
	apiKey = strings.TrimSpace(env.get("CAPTCHA_API_KEY"))
	model = strings.TrimSpace(env.get("CAPTCHA_MODEL"))
	ts := func(k string) string { return strings.TrimSpace(env.get(k)) }
	or := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	if apiBase == "" {
		switch provider {
		case "anthropic":
			apiBase = strings.TrimSpace(or(env.get("ANTHROPIC_BASE_URL"), "https://api.anthropic.com"))
		case "openai":
			apiBase = ts("OPENAI_BASE_URL")
		default:
			apiBase = or(ts("OPENAI_BASE_URL"), ts("ANTHROPIC_BASE_URL"))
		}
	}
	if apiKey == "" {
		switch provider {
		case "anthropic":
			apiKey = ts("ANTHROPIC_API_KEY")
		case "openai":
			apiKey = ts("OPENAI_API_KEY")
		default:
			apiKey = or(ts("OPENAI_API_KEY"), ts("ANTHROPIC_API_KEY"))
		}
	}
	if model == "" {
		model = or(ts("OPENAI_MODEL"), ts("ANTHROPIC_MODEL"))
	}
	if apiBase == "" && apiKey != "" {
		if provider == "anthropic" || (provider == "auto" && ts("OPENAI_API_KEY") == "" && ts("ANTHROPIC_API_KEY") != "") {
			apiBase = "https://api.anthropic.com"
		} else {
			apiBase = "https://api.openai.com/v1"
		}
	}
	if apiBase != "" {
		if apiBase, err = validateHTTPURL(apiBase, "CAPTCHA_API_BASE"); err != nil {
			return "", "", "", "", err
		}
	}
	if provider == "auto" && apiBase != "" {
		lower := strings.ToLower(apiBase)
		if strings.Contains(lower, "anthropic.com") || strings.HasSuffix(lower, "/messages") {
			provider = "anthropic"
		} else {
			provider = "openai"
		}
	}
	return provider, apiBase, apiKey, model, nil
}

// OSEnv snapshots the process environment.
func OSEnv() Env {
	out := Env{}
	for _, kv := range os.Environ() {
		if i := strings.Index(kv, "="); i >= 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out
}

func envDefault(env Env, k, def string) string {
	if v, ok := env[k]; ok {
		return v
	}
	return def
}

// envInt parses an integer setting (surrounding whitespace allowed).
func envInt(name, s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", name, s)
	}
	return n, nil
}

func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func which(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// Load is load_config. Pass nil to read the process environment.
func Load(env Env) (*Config, error) {
	if env == nil {
		env = OSEnv()
	}
	allowNonLocal := ParseBool(env.get("SELFHOST_ALLOW_NON_LOCAL"), false)

	listen := strings.TrimSpace(envDefault(env, "SELFHOST_LISTEN", "127.0.0.1:8098"))
	i := strings.LastIndex(listen, ":")
	if i < 0 {
		return nil, errors.New("SELFHOST_LISTEN must be host:port (e.g. 127.0.0.1:8098)")
	}
	host := strings.Trim(listen[:i], "[]")
	if !LocalHosts[host] && !(allowNonLocal && (host == "0.0.0.0" || host == "::")) {
		return nil, errors.New("SELFHOST_LISTEN must bind to localhost only (127.0.0.1, localhost, or ::1)")
	}
	port, err := envInt("SELFHOST_LISTEN port", listen[i+1:])
	if err != nil {
		return nil, err
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("SELFHOST_LISTEN port out of range")
	}

	vaultPassword := strings.TrimSpace(env.get("SELFHOST_PASSWORD"))
	if len([]rune(vaultPassword)) < 8 {
		return nil, errors.New("SELFHOST_PASSWORD is required and must be at least 8 characters")
	}
	adminPassword := strings.TrimSpace(env.get("SELFHOST_ADMIN_PASSWORD"))
	if adminPassword == "" {
		adminPassword = vaultPassword
	}
	if len([]rune(adminPassword)) < 8 {
		return nil, errors.New("SELFHOST_ADMIN_PASSWORD must be at least 8 characters")
	}

	dataDir := expandUser(envDefault(env, "SELFHOST_DATA_DIR", "/var/lib/selfhost"))
	ttl, err := envInt("SELFHOST_DATA_TTL_MINUTES", envDefault(env, "SELFHOST_DATA_TTL_MINUTES", "120"))
	if err != nil {
		return nil, err
	}
	if ttl < 5 || ttl > 43200 {
		return nil, errors.New("SELFHOST_DATA_TTL_MINUTES must be between 5 and 43200")
	}
	draft := strings.TrimSpace(env.get("SELFHOST_DRAFT_PROFILE_FILE"))
	if draft != "" {
		draft = expandUser(draft)
	}

	mailhubURL, err := validateServiceURL(strings.TrimSpace(env.get("MAILHUB_URL")), "MAILHUB_URL", allowNonLocal)
	if err != nil {
		return nil, err
	}
	mailhubToken := strings.TrimSpace(env.get("MAILHUB_TOKEN"))

	tgToken := strings.TrimSpace(env.get("TELEGRAM_BOT_TOKEN"))
	tgChat := strings.TrimSpace(env.get("TELEGRAM_ALLOWED_CHAT_ID"))
	if tgToken != "" && tgChat == "" {
		return nil, errors.New("TELEGRAM_ALLOWED_CHAT_ID is required whenever TELEGRAM_BOT_TOKEN is set")
	}
	if tgChat != "" {
		d := strings.TrimLeft(tgChat, "-")
		ok := d != ""
		for _, c := range d {
			if c < '0' || c > '9' {
				ok = false
			}
		}
		if !ok {
			return nil, errors.New("TELEGRAM_ALLOWED_CHAT_ID must be a numeric Telegram chat ID")
		}
	}
	tgProxy, err := ValidateProxyURL(env.get("TELEGRAM_PROXY_URL"), "TELEGRAM_PROXY_URL")
	if err != nil {
		return nil, err
	}
	tgBase, err := validateTelegramAPIBase(env.get("TELEGRAM_API_BASE"))
	if err != nil {
		return nil, err
	}
	tgPoll, err := envInt("TELEGRAM_POLL_SECONDS", envDefault(env, "TELEGRAM_POLL_SECONDS", "25"))
	if err != nil {
		return nil, err
	}
	if tgPoll < 1 || tgPoll > 50 {
		return nil, errors.New("TELEGRAM_POLL_SECONDS must be between 1 and 50")
	}

	browserProxy, err := ValidateLoopbackProxyURL(envDefault(env, "SELFHOST_BROWSER_PROXY_URL", "socks5://127.0.0.1:10808"), true, allowNonLocal)
	if err != nil {
		return nil, err
	}

	novnc := strings.TrimRight(strings.TrimSpace(env.get("SELFHOST_NOVNC_URL")), "/")
	if novnc != "" {
		if novnc, err = validateServiceURL(novnc, "SELFHOST_NOVNC_URL", allowNonLocal); err != nil {
			return nil, err
		}
		p := pyurl.Split(novnc)
		nh := p.Hostname()
		if nh == "" {
			nh = "127.0.0.1"
		}
		np, perr := p.Port()
		if perr != nil {
			return nil, perr
		}
		if np == 0 {
			np = 6080
		}
		novnc = fmt.Sprintf("%s://%s:%d%s", p.Scheme, nh, np, p.Path)
	}
	novncDisplay := strings.TrimSpace(envDefault(env, "SELFHOST_NOVNC_DISPLAY", ":99"))
	browserEnabled := ParseBool(env.get("SELFHOST_BROWSER_ENABLED"), true)
	webRoot := strings.TrimSpace(envDefault(env, "SELFHOST_NOVNC_WEB_ROOT", "/usr/share/novnc"))
	if webRoot == "" {
		webRoot = "/usr/share/novnc"
	}
	hasVNC := which("Xvnc") || (which("Xvfb") && which("x11vnc"))
	st, serr := os.Stat(filepath.Join(webRoot, "vnc.html"))
	sessionCapable := hasVNC && serr == nil && st.Mode().IsRegular()
	displayMode := strings.ToLower(strings.TrimSpace(env.get("SELFHOST_DISPLAY_MODE")))
	if displayMode == "" {
		if sessionCapable {
			displayMode = "session"
		} else {
			displayMode = "shared"
		}
	}
	if displayMode != "session" && displayMode != "shared" {
		return nil, errors.New("SELFHOST_DISPLAY_MODE must be 'session' or 'shared'")
	}
	idle, err := envInt("SELFHOST_OPERATOR_IDLE_MINUTES", envDefault(env, "SELFHOST_OPERATOR_IDLE_MINUTES", "30"))
	if err != nil {
		return nil, err
	}
	if idle < 0 || idle > 1440 {
		return nil, errors.New("SELFHOST_OPERATOR_IDLE_MINUTES must be between 0 and 1440")
	}
	headless := ParseBool(env.get("SELFHOST_BROWSER_HEADLESS"), !(novnc != "" || displayMode == "session"))
	kernel := strings.ToLower(strings.TrimSpace(envDefault(env, "SELFHOST_BROWSER_KERNEL", "cloakbrowser")))
	if kernel != "cloakbrowser" && kernel != "camoufox" && kernel != "chromium" {
		kernel = "cloakbrowser"
	}
	sbBase := 21000
	if raw := envDefault(env, "SELFHOST_SINGBOX_PORT_BASE", "21000"); raw != "" {
		if sbBase, err = envInt("SELFHOST_SINGBOX_PORT_BASE", raw); err != nil {
			return nil, err
		}
	}
	if sbBase < 1024 || sbBase > 65000 {
		return nil, errors.New("SELFHOST_SINGBOX_PORT_BASE must be between 1024 and 65000")
	}

	provider, base, key, model, err := ResolveCaptchaConfig(env)
	if err != nil {
		return nil, err
	}
	captchaProxy, err := ValidateProxyURL(env.get("CAPTCHA_API_PROXY"), "CAPTCHA_API_PROXY")
	if err != nil {
		return nil, err
	}
	rounds, err := envInt("CAPTCHA_MAX_ROUNDS", envDefault(env, "CAPTCHA_MAX_ROUNDS", "5"))
	if err != nil {
		return nil, err
	}
	if rounds < 1 || rounds > 10 {
		return nil, errors.New("CAPTCHA_MAX_ROUNDS must be between 1 and 10")
	}
	solve := ParseBool(env.get("SELFHOST_CAPTCHA_SOLVE"), base != "" && key != "" && model != "")

	runtimeDir := strings.TrimSpace(env.get("SELFHOST_RUNTIME_DIR"))
	if runtimeDir == "" {
		runtimeDir = filepath.Join(dataDir, "run")
	}
	return &Config{
		ListenHost: host, ListenPort: port, VaultPassword: vaultPassword, AdminPassword: adminPassword,
		SSO:     sso.FromEnv(env.get, "SELFHOST_"),
		DataDir: dataDir, DataTTLMinutes: ttl,
		PublicURL:        strings.TrimRight(strings.TrimSpace(env.get("SELFHOST_PUBLIC_URL")), "/"),
		DraftProfileFile: draft, PurgeDraftFile: ParseBool(env.get("SELFHOST_PURGE_DRAFT_FILE"), false),
		MailhubURL: mailhubURL, MailhubToken: mailhubToken,
		TelegramBotToken: tgToken, TelegramAllowedChatID: tgChat, TelegramProxyURL: tgProxy,
		TelegramAPIBase: tgBase, TelegramPollSeconds: tgPoll,
		BrowserProxyURL: browserProxy, NovncURL: novnc, NovncDisplay: novncDisplay,
		DisplayMode: displayMode, NovncWebRoot: webRoot, RuntimeDir: runtimeDir,
		OperatorIdleMinutes: idle, BrowserEnabled: browserEnabled, BrowserHeadless: headless,
		BrowserKernel: kernel, CaptchaAPIProvider: provider, CaptchaAPIBase: base, CaptchaAPIKey: key,
		CaptchaModel: model, CaptchaAPIProxy: captchaProxy, CaptchaMaxRounds: rounds,
		CaptchaSolveEnabled: solve, AllowNonLocal: allowNonLocal,
		ProxyPresetsRaw: strings.TrimSpace(env.get("SELFHOST_PROXY_PRESETS")),
		SingboxPortBase: sbBase,
	}, nil
}
