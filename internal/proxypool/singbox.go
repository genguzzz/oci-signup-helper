package proxypool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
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

// runCapture runs args with a timeout and captures its output. err is set when the command
// cannot start or times out; a non-zero exit is reported in code.
func runCapture(args []string, timeout time.Duration) (stdout, stderr string, code int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	runErr := cmd.Run()
	stdout, stderr = decodeUTF8Replace(so.Bytes()), decodeUTF8Replace(se.Bytes())
	if ctx.Err() == context.DeadlineExceeded {
		return stdout, stderr, -1, fmt.Errorf("%s timed out after %s", args[0], timeout)
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return stdout, stderr, ee.ExitCode(), nil
		}
		return stdout, stderr, -1, runErr
	}
	return stdout, stderr, 0, nil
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
		return nil, 0, jsonval.TruncRunes("probe failed: "+err.Error(), 200)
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
		return nil, latencyMS, jsonval.TruncRunes(jsonval.Strip(msg), 200)
	}
	v, jerr := decodeJSON(stdout)
	if jerr != nil {
		return nil, latencyMS, "unexpected response from the IP lookup service"
	}
	info, ok := asMap(v)
	if !ok || !jsonval.Bool(info["ip"]) {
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
				out[f[0]] = jsonval.StringOr(info[f[1]], "")
			}
			return out
		}
		if !strings.HasPrefix(errText, "IP lookup") && !strings.HasPrefix(errText, "unexpected response") {
			break
		}
	}
	return map[string]any{"ok": false, "url": url, "latency_ms": latencyMS, "error": errText}
}

// ---------------------------------------------------------------------------- sing-box config

// BuildSingboxConfig generates the sing-box config: one loopback "mixed" inbound per node, routed
// to that node's outbound. Each node needs "id", "local_port" and "outbound".
func BuildSingboxConfig(nodes []map[string]any) map[string]any {
	inbounds := []any{}
	outbounds := []any{}
	rules := []any{}
	for _, node := range nodes {
		nid := jsonval.String(node["id"])
		port, _ := jsonval.Int(node["local_port"])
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
	return map[string]any{
		"log": map[string]any{"level": "warn", "timestamp": true},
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
	Status() map[string]any
	// Apply starts, restarts or stops sing-box for config (nil = no nodes); returns an error text or "".
	Apply(config map[string]any) string
	Shutdown()
}
