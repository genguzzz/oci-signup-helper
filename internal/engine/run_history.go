package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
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
		if v := strings.TrimSpace(jsonval.String(profile[k])); v != "" {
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
		if jsonval.Bool(item) {
			s = jsonval.String(item)
		}
		tag := jsonval.TruncRunes(strings.Join(strings.Fields(s), " "), MaxTagLen)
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
		"email":        strings.ToLower(strings.TrimSpace(jsonval.String(profile["email"]))),
		"address":      AddressLabel(profile),
		"task_name":    jsonval.String(task["name"]),
		"preset_id":    jsonval.String(task["preset_id"]),
		"country":      jsonval.String(profile["country"]),
		"home_region":  jsonval.String(profile["home_region"]),
		"account_type": jsonval.String(profile["account_type"]),
		"proxy":        ProxyLabel(jsonval.String(task["proxy_url"])),
		"card_brand":   cardBrand,
		"tags":         tagsAny(NormalizeTags(task["tags"])),
	}
}

func clip(v any) string {
	text := strings.TrimSpace(jsonval.String(v))
	r := []rune(text)
	if len(r) <= SummaryTextLimit {
		return text
	}
	return string(r[:SummaryTextLimit-1]) + "…"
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
		ms, err := jsonval.Int(st["duration_ms"])
		if err != nil || ms <= 0 {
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
	started, okS := jsonval.ParseISO(jsonval.String(run["started_at"]))
	finished, okF := jsonval.ParseISO(jsonval.String(run["finished_at"]))
	if okS && okF && !finished.Before(started) {
		duration = float64(finished.Sub(started).Milliseconds())
	}
	taskID := jsonval.String(run["task_id"])
	if taskID == "" && task != nil {
		taskID = jsonval.String(task["id"])
	}
	trigger := jsonval.String(run["trigger"])
	if trigger == "" {
		trigger = "manual"
	}
	startStage := jsonval.String(run["start_stage"])
	if startStage == "" {
		startStage = FirstStage
	}
	completed := []any{}
	seen := map[string]bool{}
	for _, s := range AsList(run["completed_stages"]) {
		c := CanonicalStage(jsonval.String(s))
		if !seen[c] {
			seen[c] = true
			completed = append(completed, c)
		}
	}
	blockerStage := ""
	if b := AsMap(run["blocker"]); b != nil {
		blockerStage = CanonicalStage(jsonval.String(b["stage"]))
	}
	return M{
		"run_id":           jsonval.String(run["run_id"]),
		"task_id":          taskID,
		"task_name":        jsonval.String(meta["task_name"]),
		"task_exists":      task != nil,
		"trigger":          trigger,
		"start_stage":      CanonicalStage(startStage),
		"status":           jsonval.String(run["status"]),
		"current_stage":    CanonicalStage(jsonval.String(run["current_stage"])),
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
		"preset_id":        jsonval.String(meta["preset_id"]),
		"country":          jsonval.String(meta["country"]),
		"home_region":      jsonval.String(meta["home_region"]),
		"email":            jsonval.String(meta["email"]),
		"address":          jsonval.String(meta["address"]),
		"account_type":     jsonval.String(meta["account_type"]),
		"proxy":            jsonval.String(meta["proxy"]),
		"card_brand":       jsonval.String(meta["card_brand"]),
		"tags":             tagsAny(NormalizeTags(meta["tags"])),
	}
}

// ArchiveSummary is the summary kept after the full run record leaves its task.
func ArchiveSummary(run, task M, endedAt string) M {
	s := SummarizeRun(run, task)
	s["task_exists"] = false
	st := jsonval.String(s["status"])
	if ActiveRunStatuses[st] || st == "" {
		s["status"] = "stopped"
		if !jsonval.Bool(s["finished_at"]) {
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
		seen[key{jsonval.String(r["task_id"]), jsonval.String(r["run_id"])}] = true
	}
	rows := append([]M{}, live...)
	for _, item := range archived {
		k := key{jsonval.String(item["task_id"]), jsonval.String(item["run_id"])}
		if seen[k] {
			continue
		}
		seen[k] = true
		row := CopyMap(item)
		row["task_exists"] = false
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return jsonval.String(rows[i]["started_at"]) > jsonval.String(rows[j]["started_at"])
	})
	return rows
}
