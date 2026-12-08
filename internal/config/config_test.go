package config

import (
	"strings"
	"testing"
)

func baseEnv(kv ...string) Env {
	env := Env{"SELFHOST_PASSWORD": "vault-password", "SELFHOST_DATA_DIR": "/tmp/selfhost-test"}
	for i := 0; i+1 < len(kv); i += 2 {
		env[kv[i]] = kv[i+1]
	}
	return env
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(baseEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenHost != "127.0.0.1" || cfg.AdminPassword != "vault-password" {
		t.Fatalf("listen=%q admin password should default to the vault password", cfg.ListenHost)
	}
}

func TestLoadRejects(t *testing.T) {
	cases := []struct {
		name string
		env  Env
		want string
	}{
		{"missing vault password", Env{}, "SELFHOST_PASSWORD is required"},
		{"short vault password", baseEnv("SELFHOST_PASSWORD", "short"), "SELFHOST_PASSWORD is required"},
		{"short admin password", baseEnv("SELFHOST_ADMIN_PASSWORD", "short"), "SELFHOST_ADMIN_PASSWORD"},
		{"public listen", baseEnv("SELFHOST_LISTEN", "0.0.0.0:8098"), "bind to localhost only"},
		{"listen without port", baseEnv("SELFHOST_LISTEN", "localhost"), "host:port"},
		{"listen port range", baseEnv("SELFHOST_LISTEN", "127.0.0.1:70000"), "out of range"},
		{"ttl range", baseEnv("SELFHOST_DATA_TTL_MINUTES", "1"), "SELFHOST_DATA_TTL_MINUTES"},
		{"remote mailhub", baseEnv("MAILHUB_URL", "https://mail.example.com"), "MAILHUB_URL must point to a local host"},
		{"mailhub scheme", baseEnv("MAILHUB_URL", "ftp://127.0.0.1"), "MAILHUB_URL must use http or https"},
		{"telegram token without chat", baseEnv("TELEGRAM_BOT_TOKEN", "1:abc"), "TELEGRAM_ALLOWED_CHAT_ID is required"},
		{"telegram chat not numeric", baseEnv("TELEGRAM_BOT_TOKEN", "1:abc", "TELEGRAM_ALLOWED_CHAT_ID", "@me"), "numeric"},
		{"telegram api host", baseEnv("TELEGRAM_API_BASE", "https://evil.example.com"), "TELEGRAM_API_BASE"},
		{"remote browser proxy", baseEnv("SELFHOST_BROWSER_PROXY_URL", "socks5://203.0.113.5:1080"), "loopback"},
		{"display mode", baseEnv("SELFHOST_DISPLAY_MODE", "remote"), "SELFHOST_DISPLAY_MODE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Load(c.env)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want containing %q", err, c.want)
			}
		})
	}
}

func TestLoadAllowNonLocal(t *testing.T) {
	env := baseEnv(
		"SELFHOST_ALLOW_NON_LOCAL", "true",
		"SELFHOST_LISTEN", "0.0.0.0:8098",
		"MAILHUB_URL", "http://192.168.1.10:8096/",
		"SELFHOST_BROWSER_PROXY_URL", "socks5://10.0.0.2:1080",
	)
	cfg, err := Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MailhubURL != "http://192.168.1.10:8096" {
		t.Fatalf("mailhub url %q (trailing slash should be trimmed)", cfg.MailhubURL)
	}
	// Private hosts only: a public mailhub stays rejected even with non-local allowed.
	env["MAILHUB_URL"] = "https://mail.example.com"
	if _, err := Load(env); err == nil {
		t.Fatal("public MAILHUB_URL accepted with SELFHOST_ALLOW_NON_LOCAL")
	}
}

func TestValidateLoopbackProxyURL(t *testing.T) {
	cases := []struct {
		raw        string
		allowEmpty bool
		ok         bool
	}{
		{"", true, true},
		{"", false, false},
		{"socks5://127.0.0.1:10808", false, true},
		{"http://localhost:8080", false, true},
		{"socks5h://user:pass@127.0.0.1:1080", false, true},
		{"ftp://127.0.0.1:21", false, false},
		{"socks5://127.0.0.1", false, false},
		{"socks5://192.168.1.2:1080", false, false},
		{"socks5://127.0.0.1:1080\n", false, true}, // trimmed
		{"socks5://127.0.0.1:10 80", false, false},
	}
	for _, c := range cases {
		_, err := ValidateLoopbackProxyURL(c.raw, c.allowEmpty, false)
		if (err == nil) != c.ok {
			t.Errorf("ValidateLoopbackProxyURL(%q, %v) err = %v, want ok=%v", c.raw, c.allowEmpty, err, c.ok)
		}
	}
}

func TestValidateHTTPURL(t *testing.T) {
	cases := map[string]bool{
		"":                         true,
		"https://example.com/":     true,
		"http://127.0.0.1:8317/v1": true,
		"ftp://example.com":        false,
		"https://":                 false,
		"https://exa mple.com":     false,
		"https://example.com\r\nX": false,
	}
	for raw, ok := range cases {
		got, err := ValidateHTTPURL(raw, "X_URL")
		if (err == nil) != ok {
			t.Errorf("ValidateHTTPURL(%q) err = %v, want ok=%v", raw, err, ok)
		}
		if err == nil && strings.HasSuffix(got, "/") {
			t.Errorf("ValidateHTTPURL(%q) = %q, trailing slash kept", raw, got)
		}
	}
}
