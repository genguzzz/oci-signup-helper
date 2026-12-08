// Package scheduler is backend/scheduler.py: task schedule validation and next-run calculation
// (manual, once, interval, daily, cron). All stored timestamps are ISO-8601 UTC ("...Z").
//
// Schedules are map[string]any with exactly the Python dict keys, because they are stored in
// tasks.enc and returned to the SPA. A Python None is a nil value in the map.
package scheduler

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ValidModes is VALID_MODES.
var ValidModes = map[string]bool{"manual": true, "once": true, "interval": true, "daily": true, "cron": true}

// ScheduleError is raised when a task schedule configuration is invalid (a ValueError in Python).
type ScheduleError struct{ Msg string }

func (e *ScheduleError) Error() string { return e.Msg }

func schedErr(format string, a ...any) error { return &ScheduleError{fmt.Sprintf(format, a...)} }

// fieldInt is int(value) for schedule field name. Python let int()'s ValueError escape, which
// the panel reported as HTTP 500; a non-integer field is a bad schedule, so it is a ScheduleError
// (HTTP 400) carrying int()'s message.
func fieldInt(name string, v any) (int, error) {
	n, err := pyInt(v)
	if err != nil {
		return 0, schedErr("%s must be an integer: %s", name, err)
	}
	return n, nil
}

// UtcNow is utc_now().
func UtcNow() time.Time { return time.Now().UTC() }

// ToUTCISO is to_utc_iso for a non-None datetime: second precision with a "Z" suffix.
func ToUTCISO(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05") + "Z"
}

// isoOrNil returns ToUTCISO(t) or nil for the zero time (Python None).
func isoOrNil(t time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return ToUTCISO(t)
}

// ParseISOUTC is parse_iso_utc: ok=false for an empty input (Python None).
func ParseISOUTC(raw string) (t time.Time, ok bool, err error) {
	s := strings.TrimFunc(raw, unicode.IsSpace)
	if s == "" {
		return time.Time{}, false, nil
	}
	if strings.HasSuffix(s, "Z") {
		s = s[:len(s)-1] + "+00:00"
	}
	dt, _, perr := pyFromISOFormat(s)
	if perr != nil {
		return time.Time{}, false, schedErr("invalid ISO datetime: %s", pyRepr(raw))
	}
	// naive datetimes are taken as UTC (pyFromISOFormat already returns UTC for them)
	return dt.UTC(), true, nil
}

// parseISOValue is parse_iso_utc(value) for an arbitrary stored value (None -> not ok).
func parseISOValue(v any) (time.Time, bool, error) {
	if !truthy(v) {
		return time.Time{}, false, nil
	}
	return ParseISOUTC(pyStr(v))
}

// DefaultSchedule is default_schedule().
func DefaultSchedule() map[string]any {
	return map[string]any{
		"enabled":           false,
		"mode":              "manual",
		"run_at":            nil,
		"interval_minutes":  60,
		"daily_time":        "08:00",
		"cron":              "",
		"next_run_at":       nil,
		"last_triggered_at": nil,
		"run_count":         0,
		"max_runs":          0,
	}
}

// parseCronInt is int() of an all-digit token; overflow saturates (Python ints are unbounded,
// and such values then fail the range check with the same message).
func parseCronInt(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return math.MaxInt
	}
	return n
}

func pyIsDigit(s string) bool { return isDigits(s) }

func parseCronField(expr string, lo, hi int, dow bool) (map[int]bool, error) {
	values := map[int]bool{}
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimFunc(part, unicode.IsSpace)
		if part == "" {
			return nil, schedErr("empty cron segment in %s", pyRepr(expr))
		}
		step := 1
		base := part
		if i := strings.Index(part, "/"); i >= 0 {
			stepS := part[i+1:]
			base = part[:i]
			if !pyIsDigit(stepS) || parseCronInt(stepS) <= 0 {
				return nil, schedErr("invalid cron step in %s", pyRepr(part))
			}
			step = parseCronInt(stepS)
		}
		var start, end int
		switch {
		case base == "*":
			start, end = lo, hi
			if dow {
				end = 6
			}
		case strings.Contains(base, "-"):
			i := strings.Index(base, "-")
			a, b := base[:i], base[i+1:]
			if !(pyIsDigit(a) && pyIsDigit(b)) {
				return nil, schedErr("invalid cron range in %s", pyRepr(part))
			}
			start, end = parseCronInt(a), parseCronInt(b)
		default:
			if !pyIsDigit(base) {
				return nil, schedErr("invalid cron token %s", pyRepr(part))
			}
			start = parseCronInt(base)
			end = start
		}
		if start < lo || end > hi || start > end {
			return nil, schedErr("cron value out of range (%d-%d) in %s", lo, hi, pyRepr(part))
		}
		for v := start; v <= end; v += step {
			if dow && v == 7 {
				values[0] = true
			} else {
				values[v] = true
			}
			if v > math.MaxInt-step {
				break
			}
		}
	}
	if len(values) == 0 {
		return nil, schedErr("cron field %s matched no values", pyRepr(expr))
	}
	return values, nil
}

// Cron is the parsed result of parse_cron: minutes, hours, days of month, months, days of week
// (cron numbering, Sunday=0).
type Cron struct {
	Minutes, Hours, Doms, Months, Dows map[int]bool
}

// ParseCron is parse_cron.
func ParseCron(expr string) (*Cron, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return nil, schedErr("cron expression must have 5 fields: min hour dom mon dow")
	}
	var c Cron
	var err error
	if c.Minutes, err = parseCronField(parts[0], 0, 59, false); err != nil {
		return nil, err
	}
	if c.Hours, err = parseCronField(parts[1], 0, 23, false); err != nil {
		return nil, err
	}
	if c.Doms, err = parseCronField(parts[2], 1, 31, false); err != nil {
		return nil, err
	}
	if c.Months, err = parseCronField(parts[3], 1, 12, false); err != nil {
		return nil, err
	}
	if c.Dows, err = parseCronField(parts[4], 0, 7, true); err != nil {
		return nil, err
	}
	return &c, nil
}

// NextCronTime is next_cron_time: the first matching minute strictly after `after` (UTC).
func NextCronTime(expr string, after time.Time) (time.Time, error) {
	c, err := ParseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	a := after.UTC()
	cur := time.Date(a.Year(), a.Month(), a.Day(), a.Hour(), a.Minute(), 0, 0, time.UTC).Add(time.Minute)
	limit := cur.AddDate(0, 0, 366)
	for !cur.After(limit) {
		if !c.Months[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		cronDow := int(cur.Weekday()) // Go: Sunday=0, same as cron
		if !c.Doms[cur.Day()] || !c.Dows[cronDow] {
			n := cur.AddDate(0, 0, 1)
			cur = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
			continue
		}
		if !c.Hours[cur.Hour()] {
			n := cur.Add(time.Hour)
			cur = time.Date(n.Year(), n.Month(), n.Day(), n.Hour(), 0, 0, 0, time.UTC)
			continue
		}
		if !c.Minutes[cur.Minute()] {
			cur = cur.Add(time.Minute)
			continue
		}
		return cur, nil
	}
	return time.Time{}, schedErr("cron expression has no matching run time within 366 days")
}

func refNow(now time.Time) time.Time {
	if now.IsZero() {
		return UtcNow()
	}
	return now.UTC()
}

// ComputeNextRun is compute_next_run. A zero `now` means utc_now(). The result is the ISO string
// or nil (Python None).
func ComputeNextRun(schedule map[string]any, now time.Time) (any, error) {
	ref := refNow(now)
	if !truthy(schedule["enabled"]) {
		return nil, nil
	}
	mode := strings.ToLower(pyStr(or(schedule["mode"], "manual")))
	if mode == "manual" {
		return nil, nil
	}
	maxRuns, err := fieldInt("max_runs", or(schedule["max_runs"], 0))
	if err != nil {
		return nil, err
	}
	runCount, err := fieldInt("run_count", or(schedule["run_count"], 0))
	if err != nil {
		return nil, err
	}
	if maxRuns > 0 && runCount >= maxRuns {
		return nil, nil
	}

	switch mode {
	case "once":
		target, ok, err := parseISOValue(schedule["run_at"])
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, schedErr("run_at is required for one-time schedule")
		}
		if truthy(schedule["last_triggered_at"]) && runCount >= 1 {
			return nil, nil
		}
		return ToUTCISO(target), nil
	case "interval":
		mins, err := fieldInt("interval_minutes", or(schedule["interval_minutes"], 0))
		if err != nil {
			return nil, err
		}
		if mins < 1 || mins > 43200 {
			return nil, schedErr("interval_minutes must be between 1 and 43200")
		}
		return ToUTCISO(ref.Add(time.Duration(mins) * time.Minute)), nil
	case "daily":
		raw := strings.TrimFunc(pyStr(or(schedule["daily_time"], "")), unicode.IsSpace)
		i := strings.Index(raw, ":")
		if i < 0 {
			return nil, schedErr("daily_time must be HH:MM (24h UTC)")
		}
		hS, mS := raw[:i], raw[i+1:]
		if !(pyIsDigit(hS) && pyIsDigit(mS)) {
			return nil, schedErr("daily_time must be HH:MM (24h UTC)")
		}
		hh, mm := parseCronInt(hS), parseCronInt(mS)
		if !(0 <= hh && hh <= 23 && 0 <= mm && mm <= 59) {
			return nil, schedErr("daily_time out of range (00:00 - 23:59)")
		}
		cand := time.Date(ref.Year(), ref.Month(), ref.Day(), hh, mm, 0, 0, time.UTC)
		if !cand.After(ref) {
			cand = cand.AddDate(0, 0, 1)
		}
		return ToUTCISO(cand), nil
	case "cron":
		expr := strings.TrimFunc(pyStr(or(schedule["cron"], "")), unicode.IsSpace)
		if expr == "" {
			return nil, schedErr("cron expression is required")
		}
		next, err := NextCronTime(expr, ref)
		if err != nil {
			return nil, err
		}
		return ToUTCISO(next), nil
	}
	return nil, schedErr("unsupported schedule mode: %s", mode)
}

// NormalizeSchedule is normalize_schedule(raw, existing=existing, now=now). raw is the decoded
// request value (any JSON type; falsy values return the base unchanged). A zero `now` means utc_now().
func NormalizeSchedule(raw any, existing map[string]any, now time.Time) (map[string]any, error) {
	base := DefaultSchedule()
	for k, v := range existing {
		base[k] = v
	}
	if !truthy(raw) {
		return base, nil
	}
	in, ok := raw.(map[string]any)
	if !ok {
		return nil, schedErr("schedule must be a JSON object")
	}

	mode := strings.ToLower(strings.TrimFunc(pyStr(or(get(in, "mode", base["mode"]), "manual")), unicode.IsSpace))
	if !ValidModes[mode] {
		return nil, schedErr("invalid schedule mode: %s", mode)
	}

	enabled := truthy(get(in, "enabled", base["enabled"]))
	if mode == "manual" {
		enabled = false
	}

	var runAt any
	if runAtRaw := get(in, "run_at", base["run_at"]); truthy(runAtRaw) {
		t, ok, err := ParseISOUTC(pyStr(runAtRaw))
		if err != nil {
			return nil, err
		}
		runAt = isoOrNil(t, ok)
	}

	intervalMinutes, err := fieldInt("interval_minutes", or(get(in, "interval_minutes", get(base, "interval_minutes", 60)), 60))
	if err != nil {
		return nil, err
	}
	dailyTime := strings.TrimFunc(pyStr(or(get(in, "daily_time", get(base, "daily_time", "08:00")), "08:00")), unicode.IsSpace)
	cron := strings.TrimFunc(pyStr(or(get(in, "cron", get(base, "cron", "")), "")), unicode.IsSpace)
	maxRuns, err := fieldInt("max_runs", or(get(in, "max_runs", get(base, "max_runs", 0)), 0))
	if err != nil {
		return nil, err
	}
	if maxRuns < 0 {
		return nil, schedErr("max_runs cannot be negative")
	}

	// Reset run_count if schedule config changed or user explicitly re-enabled a once schedule
	runCount, err := fieldInt("run_count", or(base["run_count"], 0))
	if err != nil {
		return nil, err
	}
	lastTriggeredAt := base["last_triggered_at"]
	if mode == "once" && enabled && (!pyEqual(in["run_at"], base["run_at"]) || !truthy(base["enabled"])) {
		runCount = 0
		lastTriggeredAt = nil
	}

	sched := map[string]any{
		"enabled":           enabled,
		"mode":              mode,
		"run_at":            runAt,
		"interval_minutes":  intervalMinutes,
		"daily_time":        dailyTime,
		"cron":              cron,
		"next_run_at":       nil,
		"last_triggered_at": lastTriggeredAt,
		"run_count":         runCount,
		"max_runs":          maxRuns,
	}

	// Validate parameters even when disabled if mode requires them, or always when enabled
	switch {
	case enabled:
		next, err := ComputeNextRun(sched, now)
		if err != nil {
			return nil, err
		}
		sched["next_run_at"] = next
	case mode == "cron" && cron != "":
		if _, err := ParseCron(cron); err != nil {
			return nil, err
		}
	case mode == "interval" && !(1 <= intervalMinutes && intervalMinutes <= 43200):
		return nil, schedErr("interval_minutes must be between 1 and 43200")
	}
	return sched, nil
}

// IsDue is is_due. A zero `now` means utc_now(). An unparsable next_run_at is a ScheduleError.
func IsDue(schedule map[string]any, now time.Time) (bool, error) {
	if len(schedule) == 0 || !truthy(schedule["enabled"]) {
		return false, nil
	}
	nextRaw := schedule["next_run_at"]
	if !truthy(nextRaw) {
		return false, nil
	}
	ref := refNow(now)
	target, ok, err := ParseISOUTC(pyStr(nextRaw))
	if err != nil {
		return false, err
	}
	return ok && !target.After(ref), nil
}

// MarkTriggered is mark_triggered: returns an updated copy of the schedule.
func MarkTriggered(schedule map[string]any, now time.Time) (map[string]any, error) {
	ref := refNow(now)
	updated := make(map[string]any, len(schedule))
	for k, v := range schedule {
		updated[k] = v
	}
	runCount, err := fieldInt("run_count", or(updated["run_count"], 0))
	if err != nil {
		return nil, err
	}
	runCount++
	updated["run_count"] = runCount
	updated["last_triggered_at"] = ToUTCISO(ref)

	mode := strings.ToLower(pyStr(or(updated["mode"], "manual")))
	maxRuns, err := fieldInt("max_runs", or(updated["max_runs"], 0))
	if err != nil {
		return nil, err
	}
	if mode == "once" || (maxRuns > 0 && runCount >= maxRuns) {
		updated["enabled"] = false
		updated["next_run_at"] = nil
	} else {
		next, err := ComputeNextRun(updated, ref)
		if err != nil {
			return nil, err
		}
		updated["next_run_at"] = next
	}
	return updated, nil
}
