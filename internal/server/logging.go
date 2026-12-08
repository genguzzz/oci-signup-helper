package server

import (
	"context"
	"log"
	"log/slog"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

// slogLineWriter forwards *log.Logger lines to the default slog logger, looked up per line so the
// redacting handler installed by main applies even to loggers created before it. Lines are also
// passed through privacy.RedactText, so nothing bypasses redaction before that handler exists.
type slogLineWriter struct {
	logger string
	level  slog.Level
}

func (w slogLineWriter) Write(p []byte) (int, error) {
	msg := privacy.RedactText(strings.TrimRight(string(p), "\n"))
	slog.Default().With("logger", w.logger).Log(context.Background(), w.level, msg)
	return len(p), nil
}

func newSlogLogger(name string, level slog.Level) *log.Logger {
	return log.New(slogLineWriter{logger: name, level: level}, "", 0)
}
