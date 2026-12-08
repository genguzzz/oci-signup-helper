package browser

// Live inspection and the loopback-only live debugger (FormSession.inspect_live / debug_action and
// backend/live_debugger.py). Kept apart from the stage flow; everything uses native locators.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/debugeval"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

type indexedFrame struct {
	idx int
	fr  dom.Target
}

// framesOf returns page.frames, or [page] when the page has none.
func framesOf(page dom.Page) []dom.Target {
	frames := page.Frames()
	if len(frames) == 0 {
		return []dom.Target{page}
	}
	out := make([]dom.Target, len(frames))
	for i, f := range frames {
		out[i] = f
	}
	return out
}

func attached(t dom.Target) bool {
	if f, ok := t.(dom.Frame); ok {
		return captcha.IsFrameAttached(f)
	}
	return t != nil
}

func payloadInt(v any) (int, bool) {
	switch t := v.(type) {
	case nil:
		return 0, false
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func payloadStr(p map[string]any, k string) string {
	v, ok := p[k]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func payloadBool(p map[string]any, k string) bool {
	switch t := p[k].(type) {
	case bool:
		return t
	case nil:
		return false
	case string:
		return t != ""
	case float64:
		return t != 0
	}
	return true
}

// checkFrameIndex rejects a frame_index that is set but not an integer (it used to match every
// frame silently). Empty means "all frames".
func checkFrameIndex(v any) error {
	if v == nil {
		return nil
	}
	if str, ok := v.(string); ok && strings.TrimSpace(str) == "" {
		return nil
	}
	if _, ok := payloadInt(v); !ok {
		return dErr("frame_index must be an integer")
	}
	return nil
}

// selectFrames filters attached frames by index and URL substring.
func selectFrames(page dom.Page, frameIndex any, urlContains string) []indexedFrame {
	needle := strings.ToLower(strings.TrimSpace(urlContains))
	want, hasIdx := payloadInt(frameIndex)
	var out []indexedFrame
	for idx, fr := range framesOf(page) {
		if !attached(fr) {
			continue
		}
		if hasIdx && want != idx {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(fr.URL()), needle) {
			continue
		}
		out = append(out, indexedFrame{idx, fr})
	}
	return out
}

func frameName(t dom.Target) string {
	if f, ok := t.(dom.Frame); ok {
		return jsonval.TruncRunes(f.Name(), 80)
	}
	return ""
}

func (s *Session) inspectLiveOnThread() map[string]any {
	page := s.getPage()
	snap := s.Snapshot()
	stageOutputs := map[string]any{}
	for sid, st := range snap.StageStates {
		if out := asMap(st["output"]); len(out) > 0 {
			stageOutputs[sid] = out
		}
	}
	if page == nil {
		return map[string]any{
			"task_id": s.TaskID, "run_id": s.RunID, "status": snap.Status, "current_stage": snap.CurrentStage,
			"proxy_url": s.ProxyURL, "page_open": false, "stage_outputs": stageOutputs, "frames": []any{},
		}
	}
	pageURL := SafeURL(page.URL())
	title, err := page.Title()
	if err != nil {
		title = ""
	}
	title = jsonval.TruncRunes(title, 200)
	main := page.MainFrame()
	frames := []any{}
	for idx, fr := range framesOf(page) {
		if !attached(fr) {
			continue
		}
		buttons := []any{}
		btnLoc := fr.Locator("button, input[type='submit'], [role='button']")
		for i := range min(dom.Count(btnLoc), 25) {
			item := btnLoc.Nth(i)
			if !dom.Visible(item) {
				continue
			}
			bid, _ := item.GetAttribute("id", 400)
			btxt, err := item.InnerText(400)
			if err != nil {
				btxt = ""
			}
			btxt = jsonval.TruncRunes(strings.ReplaceAll(strings.TrimSpace(btxt), "\n", " "), 80)
			if btxt == "" {
				v, _ := item.GetAttribute("value", 400)
				btxt = jsonval.TruncRunes(v, 80)
			}
			dis, err := item.IsDisabled(400)
			if err != nil {
				dis = false
			}
			buttons = append(buttons, map[string]any{"id": bid, "text": btxt, "disabled": dis})
		}
		inputs := []any{}
		inpLoc := fr.Locator("input, select, textarea")
		for i := range min(dom.Count(inpLoc), 30) {
			item := inpLoc.Nth(i)
			if !dom.Visible(item) {
				continue
			}
			iid, e1 := item.GetAttribute("id", 400)
			iname, e2 := item.GetAttribute("name", 400)
			itype, e3 := item.GetAttribute("type", 400)
			if e1 != nil || e2 != nil || e3 != nil {
				iid, iname, itype = "", "", ""
			}
			inputs = append(inputs, map[string]any{"id": iid, "name": iname, "type": itype})
		}
		alerts := []any{}
		seen := map[string]bool{}
		alLoc := fr.Locator("[role='alert'], .oj-message-summary, .oj-message-detail, .error, [class*='error']")
		for i := range min(dom.Count(alLoc), 10) {
			item := alLoc.Nth(i)
			if !dom.Visible(item) {
				continue
			}
			txt, err := item.InnerText(400)
			if err != nil {
				continue
			}
			txt = jsonval.TruncRunes(strings.ReplaceAll(strings.TrimSpace(txt), "\n", " "), 180)
			if txt != "" && !seen[txt] {
				seen[txt] = true
				alerts = append(alerts, txt)
			}
		}
		isMain := idx == 0 || (main != nil && fr == dom.Target(main))
		frames = append(frames, map[string]any{
			"index": idx, "name": frameName(fr), "url": SafeURL(fr.URL()), "is_main": isMain,
			"buttons": buttons, "inputs": inputs, "alerts": alerts,
		})
	}
	var blocker any
	if snap.Blocker != nil {
		blocker = snap.Blocker
	}
	return map[string]any{
		"task_id": s.TaskID, "run_id": s.RunID, "status": snap.Status, "current_stage": snap.CurrentStage,
		"completed_stages": snap.CompletedStages, "proxy_url": s.ProxyURL, "page_open": true, "page_url": pageURL,
		"title": title, "blocker": blocker, "stage_outputs": stageOutputs, "frames": frames,
	}
}

// InspectLive inspects live frames, visible controls, alerts and stage outputs.
func (s *Session) InspectLive(timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if s.onOwnGoroutine() || !s.IsAlive() {
		return s.inspectLiveOnThread(), nil
	}
	v, err := s.commands.Call(func() (any, error) { return s.inspectLiveOnThread(), nil }, timeout)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

// DebugAction runs a native live-debugging action on the session goroutine.
func (s *Session) DebugAction(payload map[string]any, timeout time.Duration) (map[string]any, error) {
	s.NoteOperatorActivity()
	if timeout <= 0 {
		timeout = 35 * time.Second
	}
	if s.onOwnGoroutine() {
		return s.debugActionOnThread(payload)
	}
	if !s.IsAlive() {
		return nil, errNotRunning
	}
	v, err := s.commands.Call(func() (any, error) { return s.debugActionOnThread(payload) }, timeout)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

// DebugActionError is a ValueError from a debug action (HTTP 400).
type DebugActionError struct{ Msg string }

func (e *DebugActionError) Error() string { return e.Msg }

func dErr(format string, a ...any) error { return &DebugActionError{Msg: fmt.Sprintf(format, a...)} }

func (s *Session) debugActionOnThread(payload map[string]any) (res map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, panicErr(r)
		}
	}()
	page := s.getPage()
	if page == nil {
		return nil, errors.New("No active page in this browser session")
	}
	action := strings.ToLower(strings.TrimSpace(payloadStr(payload, "action")))
	if action == "" {
		action = "query"
	}
	if action == "screenshot_b64" || action == "eval_js" || action == "hittest" || action == "exec_python" {
		if ext, err := RunExtendedDebugAction(s, page, payload); ext != nil || err != nil {
			return ext, err
		}
	}
	selector := strings.TrimSpace(payloadStr(payload, "selector"))
	frameIndex := payload["frame_index"]
	if err := checkFrameIndex(frameIndex); err != nil {
		return nil, err
	}
	urlContains := strings.ToLower(strings.TrimSpace(payloadStr(payload, "frame_url_contains")))
	timeoutMs := 8000
	if n, ok := payloadInt(payload["timeout_ms"]); ok && n != 0 {
		timeoutMs = n
	}
	timeoutMs = max(500, min(30_000, timeoutMs))
	tms := float64(timeoutMs)

	switch action {
	case "screenshot":
		lbl := strings.TrimSpace(payloadStr(payload, "label"))
		if lbl == "" {
			lbl = "debug"
		}
		meta := s.captureMilestone(lbl, "Debug screenshot ("+lbl+")", "")
		return map[string]any{"ok": true, "action": "screenshot", "screenshot": nilIfEmpty(meta)}, nil
	case "goto":
		u, err := ValidateDebugGotoURL(payloadStr(payload, "url"))
		if err != nil {
			return nil, &DebugActionError{Msg: err.Error()}
		}
		must(page.Goto(u, math.Max(tms, 30_000)))
		safe := SafeURL(u)
		s.emit("info", "[debug] Navigated to "+safe)
		return map[string]any{"ok": true, "action": "goto", "url": safe}, nil
	case "press":
		key := strings.TrimSpace(payloadStr(payload, "key"))
		if key == "" {
			key = strings.TrimSpace(payloadStr(payload, "value"))
		}
		if key == "" {
			return nil, dErr("key is required for press action")
		}
		kb, ok := page.Keyboard().(dom.KeyPresser)
		if !ok {
			return nil, errors.New("keyboard is not available")
		}
		must(kb.Press(key))
		s.emit("info", "[debug] Pressed key "+key)
		return map[string]any{"ok": true, "action": "press", "key": key}, nil
	case "text":
		results := []any{}
		for _, c := range selectFrames(page, frameIndex, urlContains) {
			target := c.fr.Locator("body").First()
			if selector != "" {
				target = c.fr.Locator(selector).First()
			}
			if dom.Count(target) > 0 {
				txt, err := target.InnerText(math.Min(tms, 3000))
				if err != nil {
					continue
				}
				results = append(results, map[string]any{"frame_index": c.idx, "frame_url": SafeURL(c.fr.URL()), "text": jsonval.TruncRunes(txt, 1500)})
			}
		}
		shown := selector
		if shown == "" {
			shown = "body"
		}
		return map[string]any{"ok": true, "action": "text", "selector": shown, "matches": results}, nil
	}
	if selector == "" {
		return nil, dErr("selector is required for debug action '%s'", action)
	}
	if action == "query" {
		matches := []any{}
		for _, c := range selectFrames(page, frameIndex, urlContains) {
			loc := c.fr.Locator(selector)
			cnt := dom.Count(loc)
			if cnt <= 0 {
				continue
			}
			samples := []any{}
			for i := range min(cnt, 5) {
				item := loc.Nth(i)
				dis, err := item.IsDisabled(500)
				if err != nil {
					dis = false
				}
				txt, err := item.InnerText(500)
				if err != nil {
					txt = ""
				}
				samples = append(samples, map[string]any{
					"index": i, "visible": dom.Visible(item), "disabled": dis,
					"text": jsonval.TruncRunes(strings.ReplaceAll(strings.TrimSpace(txt), "\n", " "), 120),
				})
			}
			matches = append(matches, map[string]any{"frame_index": c.idx, "frame_url": SafeURL(c.fr.URL()), "count": cnt, "samples": samples})
		}
		return map[string]any{"ok": true, "action": "query", "selector": selector, "matches": matches}, nil
	}

	// First matching visible (or existing) element across candidate frames.
	chosenIdx := -1
	var chosen dom.Locator
	chosenURL := ""
	var fbIdx int
	var fbLoc dom.Locator
	fbURL := ""
	for _, c := range selectFrames(page, frameIndex, urlContains) {
		loc := c.fr.Locator(selector).First()
		if dom.Count(loc) <= 0 {
			continue
		}
		if fbLoc == nil {
			fbIdx, fbLoc, fbURL = c.idx, loc, SafeURL(c.fr.URL())
		}
		if dom.Visible(loc) {
			chosenIdx, chosen, chosenURL = c.idx, loc, SafeURL(c.fr.URL())
			break
		}
	}
	if chosen == nil && fbLoc != nil {
		chosenIdx, chosen, chosenURL = fbIdx, fbLoc, fbURL
	}
	if chosen == nil {
		return nil, fmt.Errorf("Selector '%s' not found in any matching frame", selector)
	}
	switch action {
	case "click":
		_ = chosen.ScrollIntoViewIfNeeded(math.Min(tms, 4000))
		must(chosen.Click(dom.ClickOptions{Timeout: tms, Force: payloadBool(payload, "force")}))
		s.emit("info", fmt.Sprintf("[debug] Clicked '%s' in frame #%d", selector, chosenIdx))
	case "fill":
		must(chosen.Fill(payloadStr(payload, "value"), tms))
		s.emit("info", fmt.Sprintf("[debug] Filled '%s' in frame #%d [redacted]", selector, chosenIdx))
	case "select":
		must(chosen.SelectOption(payloadStr(payload, "value"), tms))
		s.emit("info", fmt.Sprintf("[debug] Selected option on '%s' in frame #%d", selector, chosenIdx))
	default:
		return nil, dErr("Unsupported debug action: %s", action)
	}
	var shot any
	if payloadBool(payload, "screenshot") {
		shot = nilIfEmpty(s.captureMilestone("debug_"+action, "After debug "+action+" on "+jsonval.TruncRunes(selector, 40), ""))
	}
	return map[string]any{"ok": true, "action": action, "selector": selector, "frame_index": chosenIdx, "frame_url": chosenURL, "screenshot": shot}, nil
}

func nilIfEmpty(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

// ------------------------------------------------------------------ live_debugger.py

func debugEvalEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SELFHOST_DEBUG_EVAL"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// CaptureCompressedB64 captures a live screenshot and returns a compressed base64 JPEG.
func CaptureCompressedB64(page dom.Page, selector string, frameIndex any, urlContains string, quality, maxWidth int, fullPage bool) (map[string]any, error) {
	if quality == 0 {
		quality = 72
	}
	if maxWidth == 0 {
		maxWidth = 1024
	}
	quality = max(25, min(95, quality))
	maxWidth = max(320, min(1920, maxWidth))
	var raw []byte
	mime := "image/jpeg"
	if selector != "" {
		var target dom.Locator
		for _, c := range selectFrames(page, frameIndex, urlContains) {
			loc := c.fr.Locator(selector).First()
			if dom.Count(loc) > 0 {
				target = loc
				break
			}
		}
		if target == nil {
			return nil, fmt.Errorf("Selector '%s' not found for screenshot_b64", selector)
		}
		b, err := target.Screenshot(10_000, quality)
		if err != nil {
			return nil, err
		}
		raw = b
	} else {
		b, err := page.Screenshot(dom.ScreenshotOptions{JPEG: true, Quality: quality, FullPage: fullPage, Timeout: 12_000})
		if err != nil {
			b, err = page.Screenshot(dom.ScreenshotOptions{FullPage: fullPage, Timeout: 12_000})
			if err != nil {
				return nil, err
			}
			mime = "image/png"
		}
		raw = b
	}
	width, height := 0, 0
	if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		b := img.Bounds()
		var out image.Image = img
		if b.Dx() > maxWidth {
			ratio := float64(maxWidth) / float64(b.Dx())
			nh := max(1, int(math.RoundToEven(float64(b.Dy())*ratio)))
			dst := image.NewRGBA(image.Rect(0, 0, maxWidth, nh))
			draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
			out = dst
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err == nil {
			width, height = out.Bounds().Dx(), out.Bounds().Dy()
			raw = buf.Bytes()
			mime = "image/jpeg"
		}
	}
	return map[string]any{
		"ok": true, "action": "screenshot_b64", "mime_type": mime, "width": width, "height": height,
		"bytes_len": len(raw), "base64": base64.StdEncoding.EncodeToString(raw),
	}, nil
}

// RunExtendedDebugAction handles screenshot_b64, hittest (a fixed read-only probe) and the
// opt-in eval_js; (nil, nil) means "not
// handled here" so the caller falls through to the native actions.
func RunExtendedDebugAction(s *Session, page dom.Page, payload map[string]any) (map[string]any, error) {
	action := strings.ToLower(strings.TrimSpace(payloadStr(payload, "action")))
	frameIndex := payload["frame_index"]
	if err := checkFrameIndex(frameIndex); err != nil {
		return nil, err
	}
	urlContains := strings.TrimSpace(payloadStr(payload, "frame_url_contains"))
	switch action {
	case "screenshot_b64":
		q, _ := payloadInt(payload["quality"])
		w, _ := payloadInt(payload["max_width"])
		return CaptureCompressedB64(page, strings.TrimSpace(payloadStr(payload, "selector")), frameIndex, urlContains, q, w, payloadBool(payload, "full_page"))
	case "eval_js":
		if !debugEvalEnabled() {
			return nil, dErr("eval_js is disabled (set SELFHOST_DEBUG_EVAL=true to opt in)")
		}
		script := strings.TrimSpace(payloadStr(payload, "script"))
		if script == "" {
			script = strings.TrimSpace(payloadStr(payload, "expression"))
		}
		if script == "" {
			return nil, dErr("script is required for eval_js")
		}
		frames := selectFrames(page, frameIndex, urlContains)
		if len(frames) == 0 {
			return nil, dErr("no matching frame for eval_js")
		}
		c := frames[0]
		result, err := debugeval.Eval(c.fr, script)
		if err != nil {
			return nil, dErr("eval_js failed: %s", jsonval.TruncRunes(err.Error(), 300))
		}
		return map[string]any{"ok": true, "action": "eval_js", "frame_index": c.idx, "frame_url": SafeURL(c.fr.URL()), "result": result}, nil
	case "hittest":
		selector := strings.TrimSpace(payloadStr(payload, "selector"))
		if selector == "" {
			return nil, dErr("selector is required for hittest")
		}
		frames := selectFrames(page, frameIndex, urlContains)
		if len(frames) == 0 {
			return nil, dErr("no matching frame for hittest")
		}
		var matches []any
		for _, c := range frames {
			res, err := debugeval.HitTest(c.fr, selector)
			if err != nil {
				return nil, dErr("hittest failed: %s", jsonval.TruncRunes(err.Error(), 300))
			}
			if m, ok := res.(map[string]any); ok {
				if els, _ := m["elements"].([]any); len(els) == 0 {
					continue
				}
				m["frame_index"], m["frame_url"] = c.idx, SafeURL(c.fr.URL())
			}
			matches = append(matches, res)
		}
		return map[string]any{"ok": true, "action": "hittest", "selector": selector, "matches": matches}, nil
	case "exec_python":
		return nil, dErr("exec_python is permanently disabled for security")
	}
	return nil, nil
}
