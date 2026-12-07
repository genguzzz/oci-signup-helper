package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

// Aggregated run history (backend/run_history.py): run metadata snapshots and light summaries.

const (
	MaxArchivedRuns  = 2000
	SummaryTextLimit = 240
	FirstStage       = "stage1_basic"
	MaxTags          = 8
	MaxTagLen        = 24
)

var ActiveRunStatuses = map[string]bool{"queued": true, "starting": true, "running": true, "awaiting_human": true, "paused": true}

// ProxyLabel returns scheme, host, and port only; "" means a direct connection.
func ProxyLabel(url string) string {
	raw := strings.TrimSpace(url)
	if raw == "" {
		return ""
	}
	p := pyurl.Split(raw)
	host := p.Hostname()
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port, err := p.Port()
	if err != nil {
		port = 0
	}
	netloc := host
	if port != 0 {
		netloc = fmt.Sprintf("%s:%d", host, port)
	}
	if p.Scheme != "" {
		return p.Scheme + "://" + netloc
	}
	return netloc
}

// AddressLabel is street, city and state only.
func AddressLabel(profile M) string {
	var parts []string
	for _, k := range []string{"address_line1", "city", "state_province"} {
		if v := strings.TrimSpace(S(profile[k])); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, ", ")
}

// NormalizeTags: trimmed, single-spaced, at most MaxTags, case-insensitively unique.
func NormalizeTags(raw any) []string {
	var items []any
	switch x := raw.(type) {
	case string:
		for _, p := range strings.Split(strings.ReplaceAll(x, "，", ","), ",") {
			items = append(items, p)
		}
	default:
		if !isList(raw) {
			return []string{}
		}
		items = AsList(raw)
	}
	out := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		var s string
		if Truthy(item) {
			s = Str(item)
		}
		tag := truncRunes(strings.Join(strings.Fields(s), " "), MaxTagLen)
		low := strings.ToLower(tag)
		if tag != "" && !seen[low] {
			seen[low] = true
			out = append(out, tag)
		}
		if len(out) >= MaxTags {
			break
		}
	}
	return out
}

func tagsAny(tags []string) []any {
	out := make([]any, len(tags))
	for i, t := range tags {
		out[i] = t
	}
	return out
}

// RunMeta snapshots the task fields the history page filters on, taken when a run starts.
func RunMeta(task M, cardBrand string) M {
	profile := AsMap(task["profile"])
	if profile == nil {
		profile = M{}
	}
	return M{
		"email":        strings.ToLower(strings.TrimSpace(S(profile["email"]))),
		"address":      AddressLabel(profile),
		"task_name":    S(task["name"]),
		"preset_id":    S(task["preset_id"]),
		"country":      S(profile["country"]),
		"home_region":  S(profile["home_region"]),
		"account_type": S(profile["account_type"]),
		"proxy":        ProxyLabel(S(task["proxy_url"])),
		"card_brand":   cardBrand,
		"tags":         tagsAny(NormalizeTags(task["tags"])),
	}
}

func clip(v any) string {
	text := strings.TrimSpace(S(v))
	r := []rune(text)
	if len(r) <= SummaryTextLimit {
		return text
	}
	return string(r[:SummaryTextLimit-1]) + "…"
}

func pyIntOf(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case float64:
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		if x == "" {
			return 0, true
		}
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%d", &n); err != nil || fmt.Sprint(n) != strings.TrimLeft(strings.TrimSpace(x), "+") {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func stageMS(stageStates any) M {
	out := M{}
	ss := AsMap(stageStates)
	if ss == nil {
		return out
	}
	for id, v := range ss {
		st := AsMap(v)
		if st == nil {
			continue
		}
		ms, ok := pyIntOf(st["duration_ms"])
		if !ok || ms <= 0 {
			continue
		}
		key := CanonicalStage(id)
		prev, _ := out[key].(float64)
		out[key] = prev + float64(ms)
	}
	return out
}

func lenList(v any) int { return len(AsList(v)) }

// SummarizeRun is the light history row for one run. task is nil for archived summaries.
func SummarizeRun(run M, task M) M {
	meta := CopyMap(AsMap(run["meta"]))
	if task != nil {
		for k, v := range RunMeta(task, "") {
			if k == "card_brand" {
				continue
			}
			setDefault(meta, k, v)
		}
	}
	var duration any
	started, okS := ParseISO(run["started_at"])
	finished, okF := ParseISO(run["finished_at"])
	if okS && okF && !finished.Before(started) {
		duration = float64(finished.Sub(started).Milliseconds())
	}
	taskID := S(run["task_id"])
	if taskID == "" && task != nil {
		taskID = S(task["id"])
	}
	trigger := S(run["trigger"])
	if trigger == "" {
		trigger = "manual"
	}
	startStage := S(run["start_stage"])
	if startStage == "" {
		startStage = FirstStage
	}
	completed := []any{}
	seen := map[string]bool{}
	for _, s := range AsList(run["completed_stages"]) {
		c := CanonicalStage(Str(s))
		if !seen[c] {
			seen[c] = true
			completed = append(completed, c)
		}
	}
	blockerStage := ""
	if b := AsMap(run["blocker"]); b != nil {
		blockerStage = CanonicalStage(S(b["stage"]))
	}
	return M{
		"run_id":           S(run["run_id"]),
		"task_id":          taskID,
		"task_name":        S(meta["task_name"]),
		"task_exists":      task != nil,
		"trigger":          trigger,
		"start_stage":      CanonicalStage(startStage),
		"status":           S(run["status"]),
		"current_stage":    CanonicalStage(S(run["current_stage"])),
		"completed_stages": completed,
		"blocker_stage":    blockerStage,
		"error":            clip(run["error"]),
		"result_summary":   clip(run["result_summary"]),
		"started_at":       run["started_at"],
		"finished_at":      run["finished_at"],
		"duration_ms":      duration,
		"stage_ms":         stageMS(run["stage_states"]),
		"log_count":        float64(lenList(run["logs"])),
		"screenshot_count": float64(lenList(run["screenshots"])),
		"preset_id":        S(meta["preset_id"]),
		"country":          S(meta["country"]),
		"home_region":      S(meta["home_region"]),
		"email":            S(meta["email"]),
		"address":          S(meta["address"]),
		"account_type":     S(meta["account_type"]),
		"proxy":            S(meta["proxy"]),
		"card_brand":       S(meta["card_brand"]),
		"tags":             tagsAny(NormalizeTags(meta["tags"])),
	}
}

// ArchiveSummary is the summary kept after the full run record leaves its task.
func ArchiveSummary(run, task M, endedAt string) M {
	s := SummarizeRun(run, task)
	s["task_exists"] = false
	st := S(s["status"])
	if ActiveRunStatuses[st] || st == "" {
		s["status"] = "stopped"
		if !Truthy(s["finished_at"]) {
			s["finished_at"] = endedAt
		}
	}
	return s
}

// MergeHistory: live summaries win over archived ones with the same run id; newest first.
func MergeHistory(live []M, archived []M) []M {
	type key struct{ t, r string }
	seen := map[key]bool{}
	for _, r := range live {
		seen[key{S(r["task_id"]), S(r["run_id"])}] = true
	}
	rows := append([]M{}, live...)
	for _, item := range archived {
		k := key{S(item["task_id"]), S(item["run_id"])}
		if seen[k] {
			continue
		}
		seen[k] = true
		row := CopyMap(item)
		row["task_exists"] = false
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return S(rows[i]["started_at"]) > S(rows[j]["started_at"]) })
	return rows
}
