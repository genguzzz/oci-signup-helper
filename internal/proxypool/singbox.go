package proxypool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// logger is logging.getLogger("backend.proxy_pool"); resolved per call so a default logger
// installed by main after package init is honoured.
func logger() *slog.Logger { return slog.Default().With("logger", "backend.proxy_pool") }

func logWarning(format string, a ...any) { logger().Warn(fmt.Sprintf(format, a...)) }

// ---------------------------------------------------------------------------- exit-IP probe

type probeEndpoint struct {
	url    string
	fields [][2]string // output key, source key
}

// ProbeEndpoints are the exit-IP lookups, tried in order: ipinfo.io rate-limits shared IPs,
// ip.sb is the fallback.
var ProbeEndpoints = []probeEndpoint{
	{"https://ipinfo.io/json", [][2]string{{"ip", "ip"}, {"city", "city"}, {"region", "region"},
		{"country", "country"}, {"org", "org"}, {"timezone", "timezone"}}},
	{"https://api.ip.sb/geoip", [][2]string{{"ip", "ip"}, {"city", "city"}, {"region", "region"},
		{"country", "country_code"}, {"org", "organization"}, {"timezone", "timezone"}}},
}

// pyCmdRepr is str(list_of_args) as Python prints a command in TimeoutExpired.
func pyCmdRepr(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = pyQuoteRepr(a)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// runCapture is subprocess.run(cmd, capture_output=True, text=True, timeout=...). err is set
// only when Python would raise (start failure or timeout); a non-zero exit is reported in code.
func runCapture(args []string, timeout time.Duration) (stdout, stderr string, code int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	runErr := cmd.Run()
	stdout, stderr = decodeUTF8Replace(so.Bytes()), decodeUTF8Replace(se.Bytes())
	if ctx.Err() == context.DeadlineExceeded {
		return stdout, stderr, -1, fmt.Errorf("Command '%s' timed out after %s seconds", pyCmdRepr(args), pyFloatOrInt(timeout))
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return stdout, stderr, exitCode(ee.ProcessState), nil
		}
		// TODO(port): Python prints "[Errno 2] No such file or directory: '<cmd>'" here.
		return stdout, stderr, -1, runErr
	}
	return stdout, stderr, 0, nil
}

func pyFloatOrInt(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprint(int(d / time.Second))
	}
	return pyFloatRepr(d.Seconds())
}

// exitCode is Popen.returncode: negative signal number when killed by a signal.
func exitCode(ps *os.ProcessState) int {
	if ps == nil {
		return -1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return ps.ExitCode()
}

func probeOnce(url, endpoint string, timeout int) (map[string]any, int, string) {
	cmd := []string{"curl", "-sS", "--max-time", fmt.Sprint(timeout), "-A", "curl/8"}
	if url != "" {
		proxy := url
		if strings.HasPrefix(url, "socks5://") {
			proxy = strings.Replace(url, "socks5://", "socks5h://", 1)
		}
		cmd = append(cmd, "--proxy", proxy)
	}
	cmd = append(cmd, "--", endpoint)
	t0 := time.Now()
	stdout, stderr, code, err := runCapture(cmd, time.Duration(timeout+2)*time.Second)
	if err != nil {
		return nil, 0, truncRunes("probe failed: "+err.Error(), 200)
	}
	latencyMS := int(time.Since(t0) / time.Millisecond)
	if code != 0 {
		msg := stderr
		if msg == "" {
			msg = stdout
		}
		if msg == "" {
			msg = fmt.Sprintf("exit %d", code)
		}
		return nil, latencyMS, truncRunes(pyStrip(msg), 200)
	}
	v, jerr := decodeJSON(stdout)
	if jerr != nil {
		return nil, latencyMS, "unexpected response from the IP lookup service"
	}
	info, ok := asMap(v)
	if !ok || !pyTruthy(info["ip"]) {
		return nil, latencyMS, "IP lookup service refused the request (rate limited?)"
	}
	return info, latencyMS, ""
}

// ProbeProxy looks up the exit IP through url (empty = direct) with curl and returns location
// and latency: {"ok", "url", "latency_ms", "ip", "city", "region", "country", "org",
// "timezone"} or {"ok": false, "url", "latency_ms", "error"}. A transport failure (proxy down)
// stops at the first endpoint; a lookup-service refusal tries the next. timeout <= 0 means 10.
func ProbeProxy(url string, timeout int) map[string]any {
	if timeout <= 0 {
		timeout = 10
	}
	errText := ""
	latencyMS := 0
	for _, ep := range ProbeEndpoints {
		var info map[string]any
		info, latencyMS, errText = probeOnce(url, ep.url, timeout)
		if info != nil {
			out := map[string]any{"ok": true, "url": url, "latency_ms": latencyMS}
			for _, f := range ep.fields {
				out[f[0]] = strOr(info[f[1]])
			}
			return out
		}
		if !strings.HasPrefix(errText, "IP lookup") && !strings.HasPrefix(errText, "unexpected response") {
			break
		}
	}
	return map[string]any{"ok": false, "url": url, "latency_ms": latencyMS, "error": errText}
}

// ---------------------------------------------------------------------------- sing-box process

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	return syscall.Access(path, 0x1 /* X_OK */) == nil
}

// ResolveSingboxBinary returns the first executable of: explicit, sing-box on PATH,
// <dataDir>/bin/sing-box; "" when none.
func ResolveSingboxBinary(explicit, dataDir string) string {
	onPath, err := exec.LookPath("sing-box")
	if err != nil {
		onPath = ""
	}
	for _, c := range []string{explicit, onPath, filepath.Join(dataDir, "bin", "sing-box")} {
		if c != "" && isExecutableFile(c) {
			return c
		}
	}
	return ""
}

// BuildSingboxConfig generates the sing-box config: one loopback "mixed" inbound per node, routed
// to that node's outbound. Each node needs "id", "local_port" and "outbound".
func BuildSingboxConfig(nodes []map[string]any, logPath string) map[string]any {
	inbounds := []any{}
	outbounds := []any{}
	rules := []any{}
	for _, node := range nodes {
		nid := pyStr(node["id"])
		port, _ := pyInt(node["local_port"])
		inbounds = append(inbounds, map[string]any{
			"type":        "mixed",
			"tag":         "in-" + nid,
			"listen":      "127.0.0.1",
			"listen_port": port,
		})
		ob := map[string]any{}
		if src, ok := asMap(node["outbound"]); ok {
			for k, v := range src {
				ob[k] = v
			}
		}
		ob["tag"] = "out-" + nid
		outbounds = append(outbounds, ob)
		rules = append(rules, map[string]any{"inbound": []any{"in-" + nid}, "action": "route", "outbound": "out-" + nid})
	}
	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})
	logCfg := map[string]any{"level": "warn", "timestamp": true}
	if logPath != "" {
		logCfg["output"] = logPath
	}
	return map[string]any{
		"log": logCfg,
		"dns": map[string]any{
			"servers": []any{map[string]any{"type": "local", "tag": "local"}},
			"final":   "local",
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route":     map[string]any{"rules": rules, "final": "direct", "default_domain_resolver": "local"},
	}
}

// Runner is what ProxyPool needs from a sing-box runner (SingBoxRunner, or a fake in tests).
type Runner interface {
	Available() bool
	LogPath() string
	Status() map[string]any
	// Apply starts, restarts or stops sing-box for config (nil = no nodes); returns an error text or "".
	Apply(config map[string]any) string
	Shutdown()
}

// SingBoxRunner owns one sing-box child process; config changes restart it after
// `sing-box check` passes.
type SingBoxRunner struct {
	Binary     string
	WorkDir    string
	ConfigPath string
	logPath    string

	mu          sync.Mutex
	proc        *exec.Cmd
	procDone    chan struct{}
	wantRunning bool
	lastError   string
	startedAt   string
	restarts    []time.Time
	version     string
	stop        chan struct{} // non-nil while the watchdog runs
}

// NewSingBoxRunner is SingBoxRunner(binary, work_dir).
func NewSingBoxRunner(binary, workDir string) *SingBoxRunner {
	return &SingBoxRunner{
		Binary:     binary,
		WorkDir:    workDir,
		ConfigPath: filepath.Join(workDir, "config.json"),
		logPath:    filepath.Join(workDir, "sing-box.log"),
	}
}

func (r *SingBoxRunner) Available() bool { return r.Binary != "" }
func (r *SingBoxRunner) LogPath() string { return r.logPath }

// Version is the sing-box version string ("" when unknown); cached once found.
func (r *SingBoxRunner) Version() string {
	if r.version != "" || r.Binary == "" {
		return r.version
	}
	stdout, _, _, err := runCapture([]string{r.Binary, "version"}, 5*time.Second)
	if err != nil {
		r.version = ""
		return r.version
	}
	firstLine := ""
	if lines := pySplitlines(stdout); len(lines) > 0 {
		firstLine = lines[0]
	}
	r.version = pyStrip(strings.ReplaceAll(firstLine, "sing-box version", ""))
	return r.version
}

func (r *SingBoxRunner) runningLocked() bool {
	if r.proc == nil {
		return false
	}
	select {
	case <-r.procDone:
		return false
	default:
		return true
	}
}

// Status is {"available", "version", "running", "pid", "started_at", "error"}.
func (r *SingBoxRunner) Status() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	running := r.runningLocked()
	var pid any
	startedAt := ""
	if running {
		pid = r.proc.Process.Pid
		startedAt = r.startedAt
	}
	return map[string]any{
		"available":  r.Available(),
		"version":    r.Version(),
		"running":    running,
		"pid":        pid,
		"started_at": startedAt,
		"error":      r.lastError,
	}
}

func (r *SingBoxRunner) writeConfig(config map[string]any, path string) error {
	if err := os.MkdirAll(r.WorkDir, 0o777); err != nil {
		return err
	}
	if err := os.Chmod(r.WorkDir, 0o700); err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	data, err := marshalNoEscape(config, " ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Check returns "" when sing-box accepts the config, else its error text.
func (r *SingBoxRunner) Check(config map[string]any) string {
	candidate := filepath.Join(r.WorkDir, "candidate.json")
	if err := r.writeConfig(config, candidate); err != nil {
		// TODO(port): Python lets this OSError propagate.
		return fmt.Sprintf("sing-box check failed to run: %v", err)
	}
	defer os.Remove(candidate)
	stdout, stderr, code, err := runCapture([]string{r.Binary, "check", "-c", candidate}, 20*time.Second)
	if err != nil {
		return fmt.Sprintf("sing-box check failed to run: %v", err)
	}
	if code != 0 {
		msg := stderr
		if msg == "" {
			msg = stdout
		}
		if msg == "" {
			msg = "sing-box check failed"
		}
		return lastRunes(pyStrip(msg), 600)
	}
	return ""
}

// Apply starts, restarts or stops sing-box for config (nil = no nodes). Returns an error or "".
func (r *SingBoxRunner) Apply(config map[string]any) string {
	if !r.Available() {
		return "sing-box binary not found"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if config == nil {
		r.wantRunning = false
		r.terminateLocked()
		r.lastError = ""
		_ = os.Remove(r.ConfigPath)
		return ""
	}
	if err := r.Check(config); err != "" {
		r.lastError = err
		lines := pySplitlines(err)
		last := err
		if len(lines) > 0 {
			last = lines[len(lines)-1]
		}
		logWarning("sing-box rejected the generated config: %s", last)
		return err
	}
	if err := r.writeConfig(config, r.ConfigPath); err != nil {
		// TODO(port): Python lets this OSError propagate.
		r.lastError = err.Error()
		return r.lastError
	}
	r.restarts = nil
	r.wantRunning = true
	r.terminateLocked()
	r.spawnLocked()
	r.ensureWatchdogLocked()
	return r.lastError
}

func (r *SingBoxRunner) spawnLocked() {
	_ = os.MkdirAll(filepath.Dir(r.logPath), 0o777)
	logFH, err := os.OpenFile(r.logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		// TODO(port): Python lets this OSError propagate.
		r.proc = nil
		r.lastError = fmt.Sprintf("cannot start sing-box: %v", err)
		return
	}
	cmd := exec.Command(r.Binary, "run", "-c", r.ConfigPath, "-D", r.WorkDir)
	cmd.Stdin = nil // /dev/null
	cmd.Stdout, cmd.Stderr = logFH, logFH
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // start_new_session=True
	err = cmd.Start()
	logFH.Close()
	if err != nil {
		r.proc = nil
		r.lastError = fmt.Sprintf("cannot start sing-box: %v", err)
		return
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	r.proc, r.procDone = cmd, done
	r.startedAt = nowISO()
	r.lastError = ""
	// Give it a moment so a bind error surfaces in status rather than later.
	select {
	case <-done:
	case <-time.After(400 * time.Millisecond):
	}
	select {
	case <-done:
		r.lastError = fmt.Sprintf("sing-box exited with code %d; %s", exitCode(cmd.ProcessState), r.TailLog(3))
	default:
	}
}

func (r *SingBoxRunner) terminateLocked() {
	proc, done := r.proc, r.procDone
	r.proc, r.procDone = nil, nil
	if proc == nil {
		return
	}
	select {
	case <-done:
		return
	default:
	}
	_ = proc.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
		return
	case <-time.After(5 * time.Second):
	}
	_ = proc.Process.Kill()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// TailLog returns the last lines of the sing-box log (from its last 8 KiB).
func (r *SingBoxRunner) TailLog(lines int) string {
	data, err := os.ReadFile(r.logPath)
	if err != nil {
		return ""
	}
	if len(data) > 8192 {
		data = data[len(data)-8192:]
	}
	all := pySplitlines(pyStrip(decodeUTF8Replace(data)))
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

func (r *SingBoxRunner) ensureWatchdogLocked() {
	if r.stop != nil {
		return
	}
	r.stop = make(chan struct{})
	go r.watch(r.stop)
}

func (r *SingBoxRunner) watch(stop chan struct{}) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		r.mu.Lock()
		if !r.wantRunning || r.runningLocked() {
			r.mu.Unlock()
			continue
		}
		now := time.Now()
		kept := r.restarts[:0]
		for _, t := range r.restarts {
			if now.Sub(t) < RestartWindowSeconds*time.Second {
				kept = append(kept, t)
			}
		}
		r.restarts = kept
		if len(r.restarts) >= MaxRestartsInWindow {
			r.lastError = "sing-box keeps exiting; automatic restart paused. " + r.TailLog(3)
			r.mu.Unlock()
			continue
		}
		r.restarts = append(r.restarts, now)
		logWarning("sing-box exited; restarting")
		r.spawnLocked()
		r.mu.Unlock()
	}
}

// Restart restarts sing-box with the current config file.
func (r *SingBoxRunner) Restart() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := os.Stat(r.ConfigPath); err != nil {
		return "no sing-box config yet"
	}
	r.restarts = nil
	r.wantRunning = true
	r.terminateLocked()
	r.spawnLocked()
	r.ensureWatchdogLocked()
	return r.lastError
}

// Shutdown stops the watchdog and sing-box and removes the config (it holds node credentials).
func (r *SingBoxRunner) Shutdown() {
	r.mu.Lock()
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
	r.wantRunning = false
	r.terminateLocked()
	r.mu.Unlock()
	_ = os.Remove(r.ConfigPath)
}
