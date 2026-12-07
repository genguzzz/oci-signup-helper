package proxypool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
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

// Runner is what ProxyPool needs from a sing-box runner (the embedded SingBoxRunner, or a fake in tests).
type Runner interface {
	Available() bool
	LogPath() string
	Status() map[string]any
	// Apply starts, restarts or stops sing-box for config (nil = no nodes); returns an error text or "".
	Apply(config map[string]any) string
	Shutdown()
}
