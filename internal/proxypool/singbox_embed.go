package proxypool

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	sblog "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	sjson "github.com/sagernet/sing/common/json"

	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

// SingBoxRunner runs sing-box embedded as a library (Python's SingBoxRunner owned a child
// process). The config is built and decoded in memory with sing-box's context-aware option
// decoding; nothing is written to disk, so node credentials never touch the disk. Config
// changes are validated by constructing a new instance first (what `sing-box check` does),
// then the old instance is closed and the new one started on the same loopback ports.
//
// Build with the tags in BuildTags (see GO_PORT.md) so Hysteria2/TUIC (with_quic) and
// REALITY/uTLS fingerprints (with_utls) are available.
type SingBoxRunner struct {
	mu        sync.Mutex
	instance  *box.Box
	cancel    context.CancelFunc
	config    map[string]any // last applied config (memory only), for Restart
	lastError string
	startedAt string

	logMu    sync.Mutex
	logLines []string
	logLevel sblog.Level
}

// BuildTags are the Go build tags the binary needs for every protocol sub_parser emits.
const BuildTags = "with_quic,with_utls"

const maxLogLines = 400

// NewSingBoxRunner returns the embedded runner.
func NewSingBoxRunner() *SingBoxRunner { return &SingBoxRunner{logLevel: sblog.LevelWarn} }

// Available is always true: sing-box is linked into the binary.
func (r *SingBoxRunner) Available() bool { return true }

// LogPath is empty: sing-box logs go to the panel logger and an in-memory tail.
func (r *SingBoxRunner) LogPath() string { return "" }

var singboxVersion = func() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == "github.com/sagernet/sing-box" {
				return strings.TrimPrefix(d.Version, "v")
			}
		}
	}
	return ""
}()

// Version is the linked sing-box module version (Python parsed `sing-box version`).
func (r *SingBoxRunner) Version() string { return singboxVersion }

// Status has the Python keys. pid is this process's pid while sing-box runs (it runs in-process).
func (r *SingBoxRunner) Status() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	running := r.instance != nil
	var pid any
	started := ""
	if running {
		pid = os.Getpid()
		started = r.startedAt
	}
	return map[string]any{
		"available":  true,
		"version":    r.Version(),
		"running":    running,
		"pid":        pid,
		"started_at": started,
		"error":      r.lastError,
	}
}

// WriteMessage implements sing-box's log.PlatformWriter: messages at or above the configured
// level go to the panel logger (redacted) and the in-memory tail.
func (r *SingBoxRunner) WriteMessage(level sblog.Level, message string) {
	r.logMu.Lock()
	min := r.logLevel
	r.logMu.Unlock()
	if level > min {
		return
	}
	msg := privacy.RedactText(cleanSingboxLine(message))
	r.logMu.Lock()
	r.logLines = append(r.logLines, strings.Split(msg, "\n")...)
	if len(r.logLines) > maxLogLines {
		r.logLines = r.logLines[len(r.logLines)-maxLogLines:]
	}
	r.logMu.Unlock()
	l := slog.Default().With("logger", "backend.proxy_pool.sing-box")
	if level <= sblog.LevelError {
		l.Error(msg)
	} else if level <= sblog.LevelWarn {
		l.Warn(msg)
	} else {
		l.Info(msg)
	}
}

// build decodes config and constructs (but does not start) a sing-box instance.
func (r *SingBoxRunner) build(config map[string]any) (*box.Box, context.CancelFunc, sblog.Level, error) {
	level := sblog.LevelWarn
	cfg := make(map[string]any, len(config))
	for k, v := range config {
		cfg[k] = v
	}
	if lc, ok := asMap(cfg["log"]); ok {
		if lv, ok := lc["level"].(string); ok && lv != "" {
			if parsed, err := sblog.ParseLevel(lv); err == nil {
				level = parsed
			}
		}
	}
	// Console output stays silent (panic level); messages reach WriteMessage, which applies
	// the configured level. Output must be empty: a file path would write a log to disk.
	cfg["log"] = map[string]any{"level": "panic"}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, level, err
	}
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	opts, err := sjson.UnmarshalExtendedContext[option.Options](ctx, raw)
	if err != nil {
		cancel()
		return nil, nil, level, err
	}
	instance, err := box.New(box.Options{Context: ctx, Options: opts})
	if err != nil {
		cancel()
		return nil, nil, level, err
	}
	// Attaching after New avoids box.Options.PlatformLogWriter, which would also enable the
	// on-disk cache file.
	if f, ok := instance.LogFactory().(interface{ AttachPlatformWriter(sblog.PlatformWriter) }); ok {
		f.AttachPlatformWriter(r)
	}
	return instance, cancel, level, nil
}

func clip600(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 600 {
		return string(r[len(r)-600:])
	}
	return s
}

// Check returns "" when sing-box accepts config, else its error text (`sing-box check`).
func (r *SingBoxRunner) Check(config map[string]any) string {
	instance, cancel, _, err := r.build(config)
	if err != nil {
		return clip600(privacy.RedactText(err.Error()))
	}
	_ = instance.Close()
	cancel()
	return ""
}

// Apply starts, restarts or stops sing-box for config (nil = no nodes). Returns an error or "".
func (r *SingBoxRunner) Apply(config map[string]any) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if config == nil {
		r.config = nil
		r.terminateLocked()
		r.lastError = ""
		return ""
	}
	if err := r.Check(config); err != "" {
		r.lastError = err
		lines := strings.Split(err, "\n")
		logWarning("sing-box rejected the generated config: %s", lines[len(lines)-1])
		return err
	}
	r.config = config
	r.terminateLocked()
	r.startLocked()
	return r.lastError
}

func (r *SingBoxRunner) startLocked() {
	instance, cancel, level, err := r.build(r.config)
	if err != nil {
		r.lastError = "cannot start sing-box: " + clip600(privacy.RedactText(err.Error()))
		return
	}
	r.logMu.Lock()
	r.logLevel = level
	r.logMu.Unlock()
	if err := instance.Start(); err != nil {
		_ = instance.Close()
		cancel()
		r.lastError = "sing-box failed to start: " + clip600(privacy.RedactText(err.Error()))
		return
	}
	r.instance, r.cancel = instance, cancel
	r.startedAt = nowISO()
	r.lastError = ""
}

func (r *SingBoxRunner) terminateLocked() {
	if r.instance == nil {
		return
	}
	if err := r.instance.Close(); err != nil {
		logWarning("sing-box close: %s", privacy.RedactText(err.Error()))
	}
	r.cancel()
	r.instance, r.cancel = nil, nil
}

// TailLog returns the last lines of sing-box's log (kept in memory).
func (r *SingBoxRunner) TailLog(lines int) string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	out := r.logLines
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Restart rebuilds the instance from the last applied config.
func (r *SingBoxRunner) Restart() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.config == nil {
		return "no sing-box config yet"
	}
	r.terminateLocked()
	r.startLocked()
	return r.lastError
}

// Shutdown stops sing-box.
func (r *SingBoxRunner) Shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.config = nil
	r.terminateLocked()
}

var _ Runner = (*SingBoxRunner)(nil)

var (
	ansiRE     = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	sbPrefixRE = regexp.MustCompile(`^(?:[+-]\d{4} \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} )?(?:TRACE|DEBUG|INFO|WARN|ERROR|FATAL|PANIC)\[\d+\] `)
)

// cleanSingboxLine drops colours and sing-box's own "LEVEL[secs] " prefix; our logger adds
// time and level.
func cleanSingboxLine(m string) string {
	m = ansiRE.ReplaceAllString(strings.TrimRight(m, "\n"), "")
	return sbPrefixRE.ReplaceAllString(m, "")
}
