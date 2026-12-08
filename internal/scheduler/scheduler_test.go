package scheduler

import (
	"errors"
	"testing"
	"time"
)

func utc(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, time.UTC)
}

func mustNormalize(t *testing.T, raw map[string]any, now time.Time) map[string]any {
	t.Helper()
	s, err := NormalizeSchedule(raw, nil, now)
	if err != nil {
		t.Fatalf("normalize %v: %v", raw, err)
	}
	return s
}

func mustDue(t *testing.T, s map[string]any, now time.Time) bool {
	t.Helper()
	ok, err := IsDue(s, now)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func mustMark(t *testing.T, s map[string]any, now time.Time) map[string]any {
	t.Helper()
	out, err := MarkTriggered(s, now)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Port of test_scheduler_modes_and_cron_evaluation.
func TestSchedulerModesAndCronEvaluation(t *testing.T) {
	now := utc(2026, 12, 6, 10, 30, 0)

	// Interval schedule
	sInt := mustNormalize(t, map[string]any{"enabled": true, "mode": "interval", "interval_minutes": 45.0}, now)
	if sInt["next_run_at"] != "2026-12-06T11:15:00.000000Z" {
		t.Fatalf("interval next_run_at = %v", sInt["next_run_at"])
	}
	if mustDue(t, sInt, now) {
		t.Fatal("interval should not be due yet")
	}
	if !mustDue(t, sInt, utc(2026, 12, 6, 11, 15, 0)) {
		t.Fatal("interval should be due")
	}

	// Once schedule disables after triggering
	sOnce := mustNormalize(t, map[string]any{"enabled": true, "mode": "once", "run_at": "2026-12-06T12:00:00.000000Z"}, now)
	if sOnce["next_run_at"] != "2026-12-06T12:00:00.000000Z" {
		t.Fatalf("once next_run_at = %v", sOnce["next_run_at"])
	}
	afterOnce := mustMark(t, sOnce, utc(2026, 12, 6, 12, 0, 5))
	if afterOnce["enabled"] != false || afterOnce["next_run_at"] != nil || afterOnce["run_count"] != 1 {
		t.Fatalf("after once = %v", afterOnce)
	}
	if afterOnce["last_triggered_at"] != "2026-12-06T12:00:05.000000Z" {
		t.Fatalf("last_triggered_at = %v", afterOnce["last_triggered_at"])
	}

	// Daily schedule wraps to next day if time already passed today
	sDaily := mustNormalize(t, map[string]any{"enabled": true, "mode": "daily", "daily_time": "08:15"}, now)
	if sDaily["next_run_at"] != "2026-12-07T08:15:00.000000Z" {
		t.Fatalf("daily next_run_at = %v", sDaily["next_run_at"])
	}

	sunEvening := utc(2026, 12, 6, 19, 10, 0)
	cronCases := []struct {
		expr  string
		after time.Time
		want  time.Time
	}{
		{"0 14 * * *", now, utc(2026, 12, 6, 14, 0, 0)},
		// 2026-12-06 is Sunday; wildcard dow '*' must advance to Monday, NOT next Sunday
		{"0 4,12 * * *", sunEvening, utc(2026, 12, 7, 4, 0, 0)},
		{"0 16,20 * * *", sunEvening, utc(2026, 12, 6, 20, 0, 0)},
		{"0 16,20 * * *", utc(2026, 12, 6, 20, 0, 0), utc(2026, 12, 7, 16, 0, 0)},
		// Explicit Sunday=7 and range 5-7 (Fri, Sat, Sun)
		{"0 9 * * 7", utc(2026, 12, 7, 0, 0, 0), utc(2026, 12, 13, 9, 0, 0)},
		{"0 9 * * 5-7", utc(2026, 12, 10, 12, 0, 0), utc(2026, 12, 11, 9, 0, 0)},
		// extra: month rollover and year wrap
		{"30 6 1 1 *", utc(2026, 12, 6, 0, 0, 0), utc(2027, 1, 1, 6, 30, 0)},
		{"*/20 * * * 0", utc(2026, 12, 6, 23, 59, 30), utc(2026, 12, 13, 0, 0, 0)},
	}
	for _, c := range cronCases {
		got, err := NextCronTime(c.expr, c.after)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("NextCronTime(%q, %v) = %v, %v; want %v", c.expr, c.after, got, err, c.want)
		}
	}

	// Cron step & max_runs
	sCron := mustNormalize(t, map[string]any{"enabled": true, "mode": "cron", "cron": "*/15 * * * *", "max_runs": 2.0}, now)
	if sCron["next_run_at"] != "2026-12-06T10:45:00.000000Z" {
		t.Fatalf("cron next_run_at = %v", sCron["next_run_at"])
	}
	t1 := mustMark(t, sCron, utc(2026, 12, 6, 10, 45, 0))
	if t1["enabled"] != true || t1["next_run_at"] != "2026-12-06T11:00:00.000000Z" {
		t.Fatalf("t1 = %v", t1)
	}
	t2 := mustMark(t, t1, utc(2026, 12, 6, 11, 0, 0))
	if t2["enabled"] != false || t2["next_run_at"] != nil {
		t.Fatalf("t2 = %v", t2)
	}

	_, err := ComputeNextRun(map[string]any{"enabled": true, "mode": "cron", "cron": "bad cron"}, now)
	var se *ScheduleError
	if !errors.As(err, &se) {
		t.Fatalf("bad cron err = %v", err)
	}
}

func TestScheduleErrors(t *testing.T) {
	now := utc(2026, 12, 6, 10, 30, 0)
	cases := []struct {
		raw  any
		want string
	}{
		{"x", "schedule must be a JSON object"},
		{map[string]any{"mode": "weekly"}, "invalid schedule mode: weekly"},
		{map[string]any{"mode": "interval", "interval_minutes": 50000.0}, "interval_minutes must be between 1 and 43200"},
		{map[string]any{"mode": "cron", "cron": "* * *"}, "cron expression must have 5 fields: min hour dom mon dow"},
		{map[string]any{"mode": "cron", "cron": "61 * * * *"}, "cron value out of range (0-59) in \"61\""},
		{map[string]any{"mode": "cron", "cron": "*/0 * * * *"}, "invalid cron step in \"*/0\""},
		{map[string]any{"mode": "cron", "cron": "a-b * * * *"}, "invalid cron range in \"a-b\""},
		{map[string]any{"mode": "cron", "cron": "x * * * *"}, "invalid cron token \"x\""},
		{map[string]any{"mode": "cron", "cron": "1,,2 * * * *"}, "empty cron segment in \"1,,2\""},
		{map[string]any{"mode": "cron", "cron": "0 0 31 2 *", "enabled": true}, "cron expression has no matching run time within 366 days"},
		{map[string]any{"mode": "daily", "daily_time": "0800", "enabled": true}, "daily_time must be HH:MM (24h UTC)"},
		{map[string]any{"mode": "daily", "daily_time": "24:00", "enabled": true}, "daily_time out of range (00:00 - 23:59)"},
		{map[string]any{"mode": "once", "enabled": true}, "run_at is required for one-time schedule"},
		{map[string]any{"mode": "once", "run_at": "tomorrow"}, "invalid ISO datetime: \"tomorrow\""},
		{map[string]any{"mode": "once", "max_runs": -1.0}, "max_runs cannot be negative"},
		{map[string]any{"mode": "interval", "interval_minutes": "abc"}, "interval_minutes must be an integer"},
		{map[string]any{"mode": "interval", "max_runs": "1.5"}, "max_runs must be an integer"},
	}
	for _, c := range cases {
		_, err := NormalizeSchedule(c.raw, nil, now)
		var se *ScheduleError
		if !errors.As(err, &se) || se.Msg != c.want {
			t.Errorf("NormalizeSchedule(%v) err = %v; want %q", c.raw, err, c.want)
		}
	}
}

func TestNormalizeKeepsExistingAndResetsOnce(t *testing.T) {
	now := utc(2026, 12, 6, 10, 30, 0)
	if s, _ := NormalizeSchedule(nil, nil, now); s["mode"] != "manual" || len(s) != 10 {
		t.Fatalf("default = %v", s)
	}
	existing := map[string]any{"enabled": true, "mode": "once", "run_at": "2026-12-06T12:00:00Z",
		"run_count": 1.0, "last_triggered_at": "2026-12-06T12:00:00.000000Z", "max_runs": 0.0}
	// unchanged run_at (in another ISO spelling) keeps run_count -> no next run
	s, err := NormalizeSchedule(map[string]any{"enabled": true, "mode": "once", "run_at": "2026-12-06T12:00:00.000Z"}, existing, now)
	if err != nil || s["run_count"] != 1 || s["next_run_at"] != nil {
		t.Fatalf("same run_at: %v %v", s, err)
	}
	// changed run_at resets
	s, err = NormalizeSchedule(map[string]any{"enabled": true, "mode": "once", "run_at": "2026-12-07T09:00:00+02:00"}, existing, now)
	if err != nil || s["run_count"] != 0 || s["last_triggered_at"] != nil || s["next_run_at"] != "2026-12-07T07:00:00.000000Z" || s["run_at"] != "2026-12-07T07:00:00.000000Z" {
		t.Fatalf("new run_at: %v %v", s, err)
	}
	// manual forces disabled
	s, _ = NormalizeSchedule(map[string]any{"enabled": true, "mode": "MANUAL"}, nil, now)
	if s["enabled"] != false || s["mode"] != "manual" {
		t.Fatalf("manual: %v", s)
	}
}

func TestParseISOValue(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", false},
		{"2026-12-06T12:00:00.000000Z", "2026-12-06T12:00:00.000000Z", true},
		{"2026-12-06T12:00:00.123Z", "2026-12-06T12:00:00.000000Z", true},
		{"2026-12-06T12:00", "2026-12-06T12:00:00.000000Z", true},
		{"2026-12-06", "2026-12-06T00:00:00.000000Z", true},
		{"2026-12-06 08:00:00-05:00", "2026-12-06T13:00:00.000000Z", true},
	}
	for _, c := range cases {
		got, ok, err := parseISOValue(c.in)
		if err != nil || ok != c.ok || (ok && toISO(got) != c.want) {
			t.Errorf("parseISOValue(%q) = %v %v %v", c.in, got, ok, err)
		}
	}
	for _, bad := range []string{"2026-02-30T00:00:00", "2026-12-06T25:00", "nope", "2026-12-06T12:00+1"} {
		if _, _, err := parseISOValue(bad); err == nil {
			t.Errorf("parseISOValue(%q) should fail", bad)
		}
	}
}
