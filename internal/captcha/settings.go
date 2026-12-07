package captcha

// Port of backend/solver_settings.py: panel-editable settings for the hCaptcha Vision solver.
// The environment supplies the defaults; values saved in the panel override them and live in the
// encrypted store. The API key is write-only: the panel only learns whether one is set. Saving
// swaps the running solver's client at once.

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
)

const (
	StoreName      = "solver_settings"
	MaxModelLength = 200
	MaxKeyLength   = 512
	MinRounds      = 1
	MaxRounds      = 10
)

var settingsLog = NamedLogger("backend.captcha")

// SettingsError is a bad solver setting (maps to HTTP 400).
type SettingsError struct{ Msg string }

func (e *SettingsError) Error() string { return e.Msg }

// SolverSettingsError marks it as browserapi.SolverSettingsError (HTTP 400).
func (e *SettingsError) SolverSettingsError() {}

func sErr(format string, a ...any) error { return &SettingsError{Msg: fmt.Sprintf(format, a...)} }

// SettingsConfig carries the environment defaults (Config.captcha_* in Python).
type SettingsConfig struct {
	Provider     string // CAPTCHA_API_PROVIDER (auto | openai | anthropic)
	APIBase      string
	APIKey       string
	Model        string
	APIProxy     string // CAPTCHA_API_PROXY
	MaxRounds    int
	SolveEnabled bool // captcha_solve_enabled
}

func (c SettingsConfig) solverActive() bool {
	return c.SolveEnabled && c.APIBase != "" && c.APIKey != "" && c.Model != ""
}

var settingKeys = []string{"enabled", "provider", "api_base", "api_key", "model", "max_rounds"}

func maskKey(key string) string {
	r := []rune(key)
	if len(r) > 12 {
		return string(r[:3]) + "…" + string(r[len(r)-4:])
	}
	if key != "" {
		return "已设置"
	}
	return ""
}

func cleanToken(raw any, name string, limit int) (string, error) {
	v := strings.TrimSpace(anyStr(raw))
	if len([]rune(v)) > limit {
		return "", sErr("%s is invalid", name)
	}
	for _, c := range v {
		if c < 32 || isPySpace(c) {
			return "", sErr("%s is invalid", name)
		}
	}
	return v, nil
}

func isPySpace(c rune) bool {
	return strings.ContainsRune(" \t\n\r\v\f\x1c\x1d\x1e\x1f\x85                 　", c)
}

func anyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if !t {
			return ""
		}
		return "True"
	case float64:
		if t == 0 {
			return ""
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		if t == 0 {
			return ""
		}
		return strconv.Itoa(t)
	}
	return fmt.Sprint(v)
}

// validateHTTPURL mirrors config._validate_http_url.
func validateHTTPURL(raw, name string) (string, error) {
	if raw == "" {
		return "", nil
	}
	for _, ch := range raw {
		if ch <= 0x20 || ch == 0x7F {
			return "", fmt.Errorf("%s must not contain whitespace or control characters", name)
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("%s must be a valid http or https URL", name)
	}
	return strings.TrimRight(raw, "/"), nil
}

// Settings are the effective solver settings: environment defaults overlaid with panel values.
type Settings struct {
	store    browserapi.SecretStore
	proxyURL string
	mu       sync.Mutex
	defaults map[string]any
	saved    map[string]any
	Solver   *Solver
}

// NewSettings loads saved overrides from store and applies them to solver (if not nil).
func NewSettings(store browserapi.SecretStore, cfg SettingsConfig, solver *Solver) (*Settings, error) {
	provider := cfg.Provider
	if provider != "openai" && provider != "anthropic" {
		provider = "openai"
	}
	s := &Settings{
		store:    store,
		proxyURL: cfg.APIProxy,
		defaults: map[string]any{
			"enabled":    cfg.solverActive() || cfg.APIBase == "",
			"provider":   provider,
			"api_base":   cfg.APIBase,
			"api_key":    cfg.APIKey,
			"model":      cfg.Model,
			"max_rounds": cfg.MaxRounds,
		},
		saved:  map[string]any{},
		Solver: solver,
	}
	var raw any
	found, err := store.LoadNamed(StoreName, &raw)
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); found && ok {
		for _, k := range settingKeys {
			if v, ok := m[k]; ok {
				s.saved[k] = normalize(k, v)
			}
		}
	}
	if solver != nil {
		s.apply()
	}
	return s, nil
}

func normalize(k string, v any) any {
	switch k {
	case "enabled":
		b, _ := v.(bool)
		return b
	case "max_rounds":
		switch t := v.(type) {
		case float64:
			return int(t)
		case int:
			return t
		}
		return 0
	}
	return anyStr(v)
}

func (s *Settings) effective() map[string]any {
	out := maps.Clone(s.defaults)
	maps.Copy(out, s.saved)
	return out
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func intv(m map[string]any, k string) int   { v, _ := m[k].(int); return v }
func boolv(m map[string]any, k string) bool { v, _ := m[k].(bool); return v }

// BuildClient builds a vision client from values (nil = effective settings).
func (s *Settings) BuildClient(values map[string]any) *VisionClient {
	eff := values
	if eff == nil {
		s.mu.Lock()
		eff = s.effective()
		s.mu.Unlock()
	}
	return NewVisionClient(str(eff, "api_base"), str(eff, "api_key"), str(eff, "model"), str(eff, "provider"), s.proxyURL)
}

// Secrets returns values to redact from logs (the API key).
func (s *Settings) Secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []string{str(s.effective(), "api_key")}
}

func ready(eff map[string]any) bool {
	return boolv(eff, "enabled") && str(eff, "api_base") != "" && str(eff, "api_key") != "" && str(eff, "model") != ""
}

// Ready reports enabled + endpoint + key + model.
func (s *Settings) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ready(s.effective())
}

// PublicSettings is what the panel sees; never the key.
func (s *Settings) PublicSettings() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	eff := s.effective()
	source := "env"
	if len(s.saved) > 0 {
		source = "panel"
	}
	return map[string]any{
		"enabled":    boolv(eff, "enabled"),
		"provider":   str(eff, "provider"),
		"api_base":   str(eff, "api_base"),
		"model":      str(eff, "model"),
		"max_rounds": intv(eff, "max_rounds"),
		"has_key":    str(eff, "api_key") != "",
		"key_hint":   maskKey(str(eff, "api_key")),
		"ready":      ready(eff),
		"source":     source,
	}
}

func pyBool(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	}
	return true
}

func (s *Settings) validated(data, base map[string]any) (map[string]any, error) {
	nw := maps.Clone(base)
	if v, ok := data["enabled"]; ok {
		nw["enabled"] = pyBool(v)
	}
	if v, ok := data["provider"]; ok {
		p := strings.ToLower(strings.TrimSpace(anyStr(v)))
		if p != "openai" && p != "anthropic" {
			return nil, sErr("provider must be openai or anthropic")
		}
		nw["provider"] = p
	}
	if v, ok := data["api_base"]; ok {
		u, err := validateHTTPURL(strings.TrimSpace(anyStr(v)), "API base URL")
		if err != nil {
			return nil, sErr("%s", err.Error())
		}
		nw["api_base"] = u
	}
	if v, ok := data["model"]; ok {
		m, err := cleanToken(v, "model", MaxModelLength)
		if err != nil {
			return nil, err
		}
		nw["model"] = m
	}
	key, err := cleanToken(data["api_key"], "API key", MaxKeyLength)
	if err != nil {
		return nil, err
	}
	if key != "" {
		nw["api_key"] = key
	} else if _, ok := data["api_base"]; ok && str(nw, "api_base") != str(base, "api_base") {
		// Never send the stored key to a different host the operator has not given a key for.
		return nil, sErr("API base URL changed: enter the API key for the new endpoint")
	}
	if v, ok := data["max_rounds"]; ok {
		rounds, ok := toInt(v)
		if !ok {
			return nil, sErr("max_rounds must be a number")
		}
		if rounds < MinRounds || rounds > MaxRounds {
			return nil, sErr("max_rounds must be between %d and %d", MinRounds, MaxRounds)
		}
		nw["max_rounds"] = rounds
	}
	return nw, nil
}

// toInt mirrors int(x) for JSON-decoded values.
func toInt(v any) (int, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case float64:
		return int(t), true
	case int:
		return t, true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	}
	return 0, false
}

// Update validates data, persists the overrides and reconfigures the running solver.
func (s *Settings) Update(data map[string]any) (map[string]any, error) {
	s.mu.Lock()
	nw, err := s.validated(data, s.effective())
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	saved := map[string]any{}
	for k, v := range nw {
		if !reflect.DeepEqual(v, s.defaults[k]) {
			saved[k] = v
		}
	}
	if err := s.store.SaveNamed(StoreName, saved); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.saved = saved
	s.applyLocked()
	settingsLog.Info(fmt.Sprintf("hCaptcha solver settings saved: enabled=%s provider=%s model=%s max_rounds=%d",
		pyBoolStr(boolv(nw, "enabled")), str(nw, "provider"), str(nw, "model"), intv(nw, "max_rounds")))
	s.mu.Unlock()
	return s.PublicSettings(), nil
}

func pyBoolStr(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func (s *Settings) apply() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyLocked()
}

func (s *Settings) applyLocked() {
	if s.Solver == nil {
		return
	}
	eff := s.effective()
	c := NewVisionClient(str(eff, "api_base"), str(eff, "api_key"), str(eff, "model"), str(eff, "provider"), s.proxyURL)
	s.Solver.Reconfigure(c, intv(eff, "max_rounds"), boolv(eff, "enabled"))
}

// ListModels lists models for the given (unsaved) endpoint, falling back to the saved values.
func (s *Settings) ListModels(data map[string]any) ([]string, error) {
	s.mu.Lock()
	eff := s.effective()
	probeIn := map[string]any{}
	for _, k := range []string{"provider", "api_base", "api_key"} {
		if v, ok := data[k]; ok {
			probeIn[k] = v
		}
	}
	probe, err := s.validated(probeIn, eff)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if str(probe, "api_base") == "" || str(probe, "api_key") == "" {
		return nil, sErr("enter the API base URL and key first")
	}
	models, err := s.BuildClient(probe).ListModels(20 * time.Second)
	if err != nil {
		var ve *VisionAPIError
		if errors.As(err, &ve) {
			return nil, sErr("%s", truncate(err.Error(), 300))
		}
		return nil, err
	}
	return models, nil
}
