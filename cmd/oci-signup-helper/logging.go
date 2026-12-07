package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

// pyLogHandler writes records like the Python root handler:
// "%(asctime)s level=%(levelname)s logger=%(name)s msg=%(message)s", with every message passed
// through privacy.RedactText (RedactingFilter) and the runtime secrets (_DynamicSecretsFilter).
type pyLogHandler struct {
	mu      *sync.Mutex
	w       io.Writer
	logger  string
	attrs   []slog.Attr
	secrets func() []string
	min     slog.Level
}

func newPyLogHandler(w io.Writer, secrets func() []string) *pyLogHandler {
	return &pyLogHandler{mu: &sync.Mutex{}, w: w, logger: "root", secrets: secrets, min: minLogLevel()}
}

// minLogLevel is the lowest level emitted. Default DEBUG (everything to the console, tagged with
// its level so the log platform can filter); SELFHOST_LOG_LEVEL=info|warn|error raises it.
func minLogLevel() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SELFHOST_LOG_LEVEL"))) {
	case "info":
		return slog.LevelInfo
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelDebug
}

func (h *pyLogHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.min }

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARNING"
	case l >= slog.LevelInfo:
		return "INFO"
	}
	return "DEBUG"
}

func (h *pyLogHandler) Handle(_ context.Context, r slog.Record) error {
	name := h.logger
	var extra []string
	add := func(a slog.Attr) {
		if a.Key == "logger" {
			name = a.Value.String()
			return
		}
		extra = append(extra, fmt.Sprintf("%s=%v", a.Key, a.Value.Any()))
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool { add(a); return true })
	msg := r.Message
	if len(extra) > 0 {
		msg += " " + strings.Join(extra, " ")
	}
	msg = privacy.RedactText(msg, h.secrets()...)
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	line := fmt.Sprintf("%s,%03d level=%s logger=%s msg=%s\n", ts.Format("2006-01-02 15:04:05"), ts.Nanosecond()/1e6, levelName(r.Level), name, msg)
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, line)
	return err
}

func (h *pyLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &c
}

func (h *pyLogHandler) WithGroup(string) slog.Handler { return h }

// slogWriter turns a *log.Logger's lines into slog records (used for server.Logger).
type slogWriter struct{ l *slog.Logger }

func (w slogWriter) Write(p []byte) (int, error) {
	w.l.Info(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
