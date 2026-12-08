package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/config"
)

func TestServerLoggersAreRedactedAndUseDefaultSlog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// Installed after Logger was created: lines must still reach the current default.
	Logger.Printf("card 4111 1111 1111 1111 seen")
	cfg := &config.Config{ListenHost: "127.0.0.1", AdminPassword: "x", DataDir: t.TempDir()}
	s := NewServer(cfg, newFakeEngine(), []byte("k"), nil)
	s.httpSrv.ErrorLog.Printf("http: TLS handshake error from 127.0.0.1:1: Bearer abcdefghijklmnop")

	out := buf.String()
	if strings.Contains(out, "4111 1111 1111 1111") || strings.Contains(out, "abcdefghijklmnop") {
		t.Fatalf("secret leaked: %s", out)
	}
	if !strings.Contains(out, "logger=backend.server\n") || !strings.Contains(out, "logger=backend.server.http") {
		t.Fatalf("logger names missing: %s", out)
	}
	if s.httpSrv.IdleTimeout != 120*time.Second || s.httpSrv.WriteTimeout != 0 {
		t.Fatalf("timeouts: idle=%v write=%v", s.httpSrv.IdleTimeout, s.httpSrv.WriteTimeout)
	}
}
