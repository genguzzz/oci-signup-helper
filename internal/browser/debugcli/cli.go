// Package debugcli is tools/live_debug.py: a command-line client for the panel's live browser
// debugger. It logs in to the local panel API with the admin password (read from the environment
// or an env file, never printed) and inspects or drives running browser sessions.
//
// Usage: oci-signup-helper debug [--url URL] [--env-file PATH] [--task ID] <command> [args]
package debugcli

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// M is a JSON object.
type M = map[string]any

func loadEnvFile(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return out
}

// exitError ends the command with a message on stderr and status 1 (Python SystemExit(str)).
type exitError struct{ msg string }

func (e *exitError) Error() string { return e.msg }

// PanelClient is a logged-in session against the panel API.
type PanelClient struct {
	base string
	http *http.Client
}

// NewPanelClient logs in with SELFHOST_ADMIN_PASSWORD / SELFHOST_PASSWORD from the environment or
// envFile.
func NewPanelClient(baseURL, envFile string) (*PanelClient, error) {
	env := loadEnvFile(envFile)
	pw := firstNonEmpty(os.Getenv("SELFHOST_ADMIN_PASSWORD"), os.Getenv("SELFHOST_PASSWORD"),
		env["SELFHOST_ADMIN_PASSWORD"], env["SELFHOST_PASSWORD"])
	jar, _ := cookiejar.New(nil)
	c := &PanelClient{base: strings.TrimRight(baseURL, "/"), http: &http.Client{Jar: jar, Timeout: 45 * time.Second}}
	if pw == "" {
		return nil, errors.New("Admin password not found in environment or env file")
	}
	if _, err := c.Request("POST", "/api/login", M{"password": pw}); err != nil {
		return nil, err
	}
	return c, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func (c *PanelClient) do(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, &exitError{fmt.Sprintf("HTTP %d %s %s: %s", resp.StatusCode, method, path, data)}
	}
	return data, nil
}

// Request sends a JSON request and decodes the JSON object reply.
func (c *PanelClient) Request(method, path string, body any) (M, error) {
	data, err := c.do(method, path, body)
	if err != nil {
		return nil, err
	}
	out := M{}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Raw sends a request and returns the reply bytes.
func (c *PanelClient) Raw(method, path string) ([]byte, error) { return c.do(method, path, nil) }

func pp(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "True"
		}
		return "False"
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func isEmptyMap(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 0
}

func asMap(v any) M {
	m, _ := v.(M)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func pick(src M, keys ...string) M {
	out := M{}
	for _, k := range keys {
		out[k] = src[k]
	}
	return out
}

// parseInterleaved parses flags that may appear before, between or after positionals (argparse
// style) and returns the positionals.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

const usage = `usage: oci-signup-helper debug [--url URL] [--env-file PATH] [--task ID] <command> ...

commands:
  sessions                        List tasks and live browser sessions
  inspect [--task ID]             Inspect live frames, buttons, inputs, alerts, and stage outputs
  logs [--limit N]                Show recent structured English logs and blocker info
  query SELECTOR                  Query a CSS/Playwright selector across all frames
  click SELECTOR [--force] [--shot]
  fill SELECTOR VALUE
  text [SELECTOR]                 Read visible inner_text from selector (default body)
  screenshot [--out PATH] [--label L]
  snap [--selector S] [--quality Q] [--max-width W] [--full-page] [--out PATH] [--raw-b64]
  hittest SELECTOR                Show which points inside the matching elements are covered by
                                  another element (where a click would land elsewhere)
  eval SCRIPT                     Evaluate JavaScript in the page (debug only)
  start TASK_ID [--stage S]
  retry TASK_ID [--stage S]
  skip TASK_ID [--stage S]
  resume TASK_ID [--advance]
  pause TASK_ID
  stop [TASK_ID]
  focus TASK_ID
  set-proxy TASK_ID PROXY_URL

query/click/fill/text/snap/eval also take --frame-index N and --frame-url TEXT.
`

// Main runs the CLI and returns the process exit status.
func Main(args []string) int { return run(args, os.Stdout, os.Stderr) }

func run(args []string, stdout, stderr io.Writer) int {
	g := flag.NewFlagSet("debug", flag.ContinueOnError)
	g.SetOutput(stderr)
	g.Usage = func() { fmt.Fprint(stderr, usage) }
	base := g.String("url", "http://127.0.0.1:8098", "Panel base URL")
	envFile := g.String("env-file", "/etc/selfhost-helper/assist.env", "Env file for admin login")
	task := g.String("task", "", "Target task_id (defaults to focused session)")
	if err := g.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if g.NArg() == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := g.Arg(0), g.Args()[1:]
	c := &command{name: cmd, task: *task, stdout: stdout}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	c.define(fs)
	if c.unknown {
		fmt.Fprintf(stderr, "debug: unknown command %q\n%s", cmd, usage)
		return 2
	}
	pos, err := parseInterleaved(fs, rest)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if !c.bindPositionals(pos) {
		fmt.Fprintf(stderr, "debug %s: wrong number of arguments\n%s", cmd, usage)
		return 2
	}
	client, err := NewPanelClient(*base, *envFile)
	if err == nil {
		err = c.exec(client)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

type command struct {
	name    string
	task    string
	stdout  io.Writer
	unknown bool

	subTask, frameURL, frameIndex, out, label, selector, stage, value, script, taskID, proxyURL *string
	limit, quality, maxWidth                                                                    *int
	force, shot, fullPage, rawB64, advance                                                      *bool
}

func (c *command) frameFlags(fs *flag.FlagSet) {
	c.frameIndex = fs.String("frame-index", "", "Frame index")
	c.frameURL = fs.String("frame-url", "", "Frame URL substring")
}

func (c *command) define(fs *flag.FlagSet) {
	switch c.name {
	case "sessions", "pause", "focus", "set-proxy", "stop":
	case "inspect":
		c.subTask = fs.String("task", "", "Target task_id")
	case "logs":
		c.limit = fs.Int("limit", 30, "Number of log entries (0 = all)")
	case "query", "fill", "text", "eval", "hittest":
		c.frameFlags(fs)
	case "click":
		c.frameFlags(fs)
		c.force = fs.Bool("force", false, "Force the click")
		c.shot = fs.Bool("shot", false, "Take a screenshot after the click")
	case "screenshot":
		c.out = fs.String("out", "", "Write PNG bytes to this local path")
		c.label = fs.String("label", "debug", "Screenshot label")
	case "snap":
		c.frameFlags(fs)
		c.selector = fs.String("selector", "", "Element selector")
		c.quality = fs.Int("quality", 72, "JPEG quality")
		c.maxWidth = fs.Int("max-width", 1024, "Maximum width")
		c.fullPage = fs.Bool("full-page", false, "Full page")
		c.out = fs.String("out", "", "Decode base64 JPEG to this file instead of printing base64")
		c.rawB64 = fs.Bool("raw-b64", false, "Print raw base64 string only")
	case "start", "retry", "skip":
		c.stage = fs.String("stage", "", "Stage id")
	case "resume":
		c.advance = fs.Bool("advance", false, "Advance to the next stage")
	default:
		c.unknown = true
	}
}

func (c *command) bindPositionals(pos []string) bool {
	one := func(dst **string) bool {
		if len(pos) != 1 {
			return false
		}
		*dst = &pos[0]
		return true
	}
	switch c.name {
	case "query", "click", "eval", "hittest":
		if c.name == "eval" {
			return one(&c.script)
		}
		return one(&c.selector)
	case "fill":
		if len(pos) != 2 {
			return false
		}
		c.selector, c.value = &pos[0], &pos[1]
	case "text":
		sel := "body"
		if len(pos) > 1 {
			return false
		}
		if len(pos) == 1 {
			sel = pos[0]
		}
		c.selector = &sel
	case "start", "retry", "skip", "resume", "pause", "focus":
		return one(&c.taskID)
	case "stop":
		id := ""
		if len(pos) > 1 {
			return false
		}
		if len(pos) == 1 {
			id = pos[0]
		}
		c.taskID = &id
	case "set-proxy":
		if len(pos) != 2 {
			return false
		}
		c.taskID, c.proxyURL = &pos[0], &pos[1]
	default:
		return len(pos) == 0
	}
	return true
}

// frameIndexValue is the frame_index payload value (None when not given).
func (c *command) frameIndexValue() (any, error) {
	if c.frameIndex == nil || *c.frameIndex == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(*c.frameIndex)
	if err != nil {
		return nil, fmt.Errorf("--frame-index: invalid int value: %q", *c.frameIndex)
	}
	return n, nil
}

func (c *command) tid() string {
	if c.subTask != nil && *c.subTask != "" {
		return *c.subTask
	}
	return c.task
}

func taskQS(tid string) string {
	if tid == "" {
		return ""
	}
	return "?task_id=" + url.QueryEscape(tid)
}

func stageBody(stage string, key string) M {
	if stage == "" {
		return M{}
	}
	return M{key: stage}
}

func orCurrent(stage string) string {
	if stage == "" {
		return "current"
	}
	return stage
}

func (c *command) exec(client *PanelClient) error {
	tid := c.tid()
	w := c.stdout
	switch c.name {
	case "sessions":
		data, err := client.Request("GET", "/api/bootstrap", nil)
		if err != nil {
			return err
		}
		tasks, sessions := []any{}, []any{}
		for _, t := range asList(data["tasks"]) {
			tasks = append(tasks, pick(asMap(t), "id", "name", "status", "current_stage", "proxy_url", "card_id"))
		}
		for _, s := range asList(data["sessions"]) {
			sessions = append(sessions, pick(asMap(s), "task_id", "run_id", "status", "current_stage", "completed_stages", "proxy_url", "blocker"))
		}
		pp(w, M{"tasks": tasks, "sessions": sessions})
	case "inspect":
		res, err := client.Request("GET", "/api/browser/debug/inspect"+taskQS(tid), nil)
		if err != nil {
			return err
		}
		pp(w, res)
	case "logs":
		data, err := client.Request("GET", "/api/browser", nil)
		if err != nil {
			return err
		}
		b := asMap(data["browser"])
		if b == nil {
			b = M{}
		}
		if tid != "" {
			for _, s := range asList(data["sessions"]) {
				if sm := asMap(s); sm != nil && sm["task_id"] == tid {
					b = sm
					break
				}
			}
		}
		fmt.Fprintf(w, "TASK=%s RUN=%s STATUS=%s STAGE=%s PROXY=%s\n",
			str(b["task_id"]), str(b["run_id"]), str(b["status"]), str(b["current_stage"]), str(b["proxy_url"]))
		if b["blocker"] != nil && b["blocker"] != false {
			raw, _ := json.Marshal(b["blocker"])
			fmt.Fprintln(w, "BLOCKER:", string(raw))
		}
		states := asMap(b["stage_states"])
		for _, id := range slices.Sorted(maps.Keys(states)) {
			if out := asMap(states[id])["output"]; out != nil && out != "" && !isEmptyMap(out) {
				raw, _ := json.Marshal(out)
				fmt.Fprintf(w, "  OUTPUT %s: %s\n", id, raw)
			}
		}
		entries := asList(b["log"])
		if n := *c.limit; n > 0 && len(entries) > n { // 0 = all
			entries = entries[len(entries)-n:]
		}
		for _, e := range entries {
			em := asMap(e)
			if em == nil {
				continue
			}
			at := ""
			if s, ok := em["at"].(string); ok {
				// Python str(at)[-13:-1]: the time part without the trailing "Z".
				r := []rune(s)
				lo, hi := max(0, len(r)-13), max(0, len(r)-1)
				if lo < hi {
					at = string(r[lo:hi])
				}
			}
			level, _ := em["level"].(string)
			stage, _ := em["stage"].(string)
			msg, _ := em["message"].(string)
			fmt.Fprintf(w, "  [%s] %-7s (%s) %s\n", at, strings.ToUpper(level), stage, msg)
		}
	case "query", "click", "fill", "text":
		fi, err := c.frameIndexValue()
		if err != nil {
			return err
		}
		payload := M{"task_id": tid, "action": c.name, "selector": *c.selector, "frame_index": fi, "frame_url_contains": *c.frameURL}
		switch c.name {
		case "click":
			payload["force"] = *c.force
			payload["screenshot"] = *c.shot
		case "fill":
			payload["value"] = *c.value
		}
		res, err := client.Request("POST", "/api/browser/debug/action", payload)
		if err != nil {
			return err
		}
		pp(w, res)
	case "screenshot":
		if *c.out != "" {
			png, err := client.Raw("GET", "/api/browser/screenshot"+taskQS(tid))
			if err != nil {
				return err
			}
			if err := os.WriteFile(*c.out, png, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(w, "Saved %d bytes -> %s\n", len(png), *c.out)
			return nil
		}
		res, err := client.Request("POST", "/api/browser/debug/action", M{"task_id": tid, "action": "screenshot", "label": *c.label})
		if err != nil {
			return err
		}
		pp(w, res)
	case "snap":
		fi, err := c.frameIndexValue()
		if err != nil {
			return err
		}
		res, err := client.Request("POST", "/api/browser/debug/action", M{
			"task_id": tid, "action": "screenshot_b64", "selector": *c.selector, "frame_index": fi,
			"frame_url_contains": *c.frameURL, "quality": *c.quality, "max_width": *c.maxWidth, "full_page": *c.fullPage,
		})
		if err != nil {
			return err
		}
		b64, _ := res["base64"].(string)
		if *c.rawB64 {
			fmt.Fprint(w, b64)
			return nil
		}
		if *c.out != "" {
			raw, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return err
			}
			if err := os.WriteFile(*c.out, raw, 0o600); err != nil {
				return err
			}
			delete(res, "base64")
			res["saved_to"] = *c.out
		}
		pp(w, res)
	case "hittest":
		fi, err := c.frameIndexValue()
		if err != nil {
			return err
		}
		res, err := client.Request("POST", "/api/browser/debug/action", M{
			"task_id": tid, "action": "hittest", "selector": *c.selector, "frame_index": fi, "frame_url_contains": *c.frameURL,
		})
		if err != nil {
			return err
		}
		pp(w, res)
	case "eval":
		fi, err := c.frameIndexValue()
		if err != nil {
			return err
		}
		res, err := client.Request("POST", "/api/browser/debug/action", M{
			"task_id": tid, "action": "eval_js", "script": *c.script, "frame_index": fi, "frame_url_contains": *c.frameURL,
		})
		if err != nil {
			return err
		}
		pp(w, res)
	case "start":
		res, err := client.Request("POST", "/api/tasks/"+url.PathEscape(*c.taskID)+"/start", stageBody(*c.stage, "start_stage"))
		if err != nil {
			return err
		}
		b := asMap(asMap(res["state"])["browser"])
		pp(w, pick(nilToEmpty(b), "task_id", "run_id", "status", "current_stage"))
	case "retry", "skip":
		path := "/api/tasks/" + url.PathEscape(*c.taskID) + "/" + c.name + "-stage"
		res, err := client.Request("POST", path, stageBody(*c.stage, "stage"))
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "stage": orCurrent(*c.stage), "status": nilToEmpty(asMap(res["browser"]))["status"]})
	case "resume":
		res, err := client.Request("POST", "/api/tasks/"+url.PathEscape(*c.taskID)+"/resume", M{"advance": *c.advance})
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "status": nilToEmpty(asMap(res["browser"]))["status"]})
	case "pause":
		res, err := client.Request("POST", "/api/tasks/"+url.PathEscape(*c.taskID)+"/pause", M{})
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "status": nilToEmpty(asMap(res["browser"]))["status"]})
	case "stop":
		body := M{}
		if *c.taskID != "" {
			body["task_id"] = *c.taskID
		}
		res, err := client.Request("POST", "/api/browser/stop", body)
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "sessions": len(asList(res["sessions"]))})
	case "focus":
		res, err := client.Request("POST", "/api/browser/focus", M{"task_id": *c.taskID})
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "focused": nilToEmpty(asMap(res["browser"]))["task_id"]})
	case "set-proxy":
		res, err := client.Request("PUT", "/api/tasks/"+url.PathEscape(*c.taskID), M{"proxy_url": *c.proxyURL})
		if err != nil {
			return err
		}
		pp(w, M{"ok": true, "task_id": *c.taskID, "proxy_url": asMap(res["task"])["proxy_url"]})
	}
	return nil
}

func nilToEmpty(m M) M {
	if m == nil {
		return M{}
	}
	return m
}
