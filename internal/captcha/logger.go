package captcha

import "log/slog"

// NamedLogger logs through the current slog.Default() with a "logger" attribute (the Python
// logger name). It resolves the default logger on every call, so package-level loggers pick up
// the handler main installs after package initialisation (slog.Default().With at init time
// would keep the startup handler and bypass the panel's format and redaction).
type NamedLogger string

func (n NamedLogger) logger() *slog.Logger { return slog.Default().With("logger", string(n)) }

func (n NamedLogger) Debug(msg string, args ...any) { n.logger().Debug(msg, args...) }
func (n NamedLogger) Info(msg string, args ...any)  { n.logger().Info(msg, args...) }
func (n NamedLogger) Warn(msg string, args ...any)  { n.logger().Warn(msg, args...) }
func (n NamedLogger) Error(msg string, args ...any) { n.logger().Error(msg, args...) }
