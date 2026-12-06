"""Task schedule validation and next-run calculation (manual, once, interval, daily, cron).

Pure-Python implementation with zero external dependencies. All stored
timestamps are ISO-8601 UTC (`...Z`).
"""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
from typing import Any

VALID_MODES = {"manual", "once", "interval", "daily", "cron"}


class ScheduleError(ValueError):
    """Raised when a task schedule configuration is invalid."""


def utc_now() -> datetime:
    return datetime.now(timezone.utc)


def to_utc_iso(dt: datetime | None) -> str | None:
    if dt is None:
        return None
    return dt.astimezone(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def parse_iso_utc(raw: str | None) -> datetime | None:
    s = (raw or "").strip()
    if not s:
        return None
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    try:
        dt = datetime.fromisoformat(s)
    except ValueError as exc:
        raise ScheduleError(f"invalid ISO datetime: {raw!r}") from exc
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def default_schedule() -> dict[str, Any]:
    return {
        "enabled": False,
        "mode": "manual",
        "run_at": None,
        "interval_minutes": 60,
        "daily_time": "08:00",
        "cron": "",
        "next_run_at": None,
        "last_triggered_at": None,
        "run_count": 0,
        "max_runs": 0,
    }


def _parse_cron_field(expr: str, lo: int, hi: int, *, dow: bool = False) -> set[int]:
    values: set[int] = set()
    for part in expr.split(","):
        part = part.strip()
        if not part:
            raise ScheduleError(f"empty cron segment in {expr!r}")
        step = 1
        if "/" in part:
            base, step_s = part.split("/", 1)
            if not step_s.isdigit() or int(step_s) <= 0:
                raise ScheduleError(f"invalid cron step in {part!r}")
            step = int(step_s)
        else:
            base = part

        if base == "*":
            start, end = lo, hi
        elif "-" in base:
            a, b = base.split("-", 1)
            if not (a.isdigit() and b.isdigit()):
                raise ScheduleError(f"invalid cron range in {part!r}")
            start, end = int(a), int(b)
        else:
            if not base.isdigit():
                raise ScheduleError(f"invalid cron token {part!r}")
            start = end = int(base)

        if dow:
            if start == 7:
                start = 0
            if end == 7:
                end = 0
        if start < lo or end > hi or start > end:
            raise ScheduleError(f"cron value out of range ({lo}-{hi}) in {part!r}")
        for v in range(start, end + 1, step):
            values.add(0 if (dow and v == 7) else v)
    if not values:
        raise ScheduleError(f"cron field {expr!r} matched no values")
    return values


def parse_cron(expr: str) -> tuple[set[int], set[int], set[int], set[int], set[int]]:
    parts = (expr or "").strip().split()
    if len(parts) != 5:
        raise ScheduleError("cron expression must have 5 fields: min hour dom mon dow")
    mins = _parse_cron_field(parts[0], 0, 59)
    hours = _parse_cron_field(parts[1], 0, 23)
    doms = _parse_cron_field(parts[2], 1, 31)
    mons = _parse_cron_field(parts[3], 1, 12)
    dows = _parse_cron_field(parts[4], 0, 7, dow=True)
    return mins, hours, doms, mons, dows


def next_cron_time(expr: str, after: datetime) -> datetime:
    mins, hours, doms, mons, dows = parse_cron(expr)
    # Start searching from the next whole minute
    cur = after.astimezone(timezone.utc).replace(second=0, microsecond=0) + timedelta(minutes=1)
    limit = cur + timedelta(days=366)
    while cur <= limit:
        if cur.month not in mons:
            # Advance to first day of next month
            if cur.month == 12:
                cur = cur.replace(year=cur.year + 1, month=1, day=1, hour=0, minute=0)
            else:
                cur = cur.replace(month=cur.month + 1, day=1, hour=0, minute=0)
            continue
        # Python weekday: Mon=0..Sun=6; cron dow: Sun=0, Mon=1..Sat=6
        cron_dow = (cur.weekday() + 1) % 7
        if cur.day not in doms or cron_dow not in dows:
            cur = (cur + timedelta(days=1)).replace(hour=0, minute=0)
            continue
        if cur.hour not in hours:
            cur = (cur + timedelta(hours=1)).replace(minute=0)
            continue
        if cur.minute not in mins:
            cur = cur + timedelta(minutes=1)
            continue
        return cur
    raise ScheduleError("cron expression has no matching run time within 366 days")


def compute_next_run(schedule: dict[str, Any], *, now: datetime | None = None) -> str | None:
    ref = (now or utc_now()).astimezone(timezone.utc)
    if not schedule.get("enabled"):
        return None
    mode = str(schedule.get("mode") or "manual").lower()
    if mode == "manual":
        return None
    max_runs = int(schedule.get("max_runs") or 0)
    run_count = int(schedule.get("run_count") or 0)
    if max_runs > 0 and run_count >= max_runs:
        return None

    if mode == "once":
        target = parse_iso_utc(schedule.get("run_at"))
        if target is None:
            raise ScheduleError("run_at is required for one-time schedule")
        if schedule.get("last_triggered_at") and run_count >= 1:
            return None
        return to_utc_iso(target)

    if mode == "interval":
        mins = int(schedule.get("interval_minutes") or 0)
        if mins < 1 or mins > 43200:
            raise ScheduleError("interval_minutes must be between 1 and 43200")
        return to_utc_iso(ref + timedelta(minutes=mins))

    if mode == "daily":
        raw = str(schedule.get("daily_time") or "").strip()
        if ":" not in raw:
            raise ScheduleError("daily_time must be HH:MM (24h UTC)")
        h_s, m_s = raw.split(":", 1)
        if not (h_s.isdigit() and m_s.isdigit()):
            raise ScheduleError("daily_time must be HH:MM (24h UTC)")
        hh, mm = int(h_s), int(m_s)
        if not (0 <= hh <= 23 and 0 <= mm <= 59):
            raise ScheduleError("daily_time out of range (00:00 - 23:59)")
        cand = ref.replace(hour=hh, minute=mm, second=0, microsecond=0)
        if cand <= ref:
            cand += timedelta(days=1)
        return to_utc_iso(cand)

    if mode == "cron":
        expr = str(schedule.get("cron") or "").strip()
        if not expr:
            raise ScheduleError("cron expression is required")
        return to_utc_iso(next_cron_time(expr, ref))

    raise ScheduleError(f"unsupported schedule mode: {mode}")


def normalize_schedule(
    raw: dict[str, Any] | None,
    *,
    existing: dict[str, Any] | None = None,
    now: datetime | None = None,
) -> dict[str, Any]:
    base = dict(default_schedule())
    if existing:
        base.update(existing)
    if not raw:
        return base
    if not isinstance(raw, dict):
        raise ScheduleError("schedule must be a JSON object")

    mode = str(raw.get("mode", base["mode"]) or "manual").strip().lower()
    if mode not in VALID_MODES:
        raise ScheduleError(f"invalid schedule mode: {mode}")

    enabled = bool(raw.get("enabled", base["enabled"]))
    if mode == "manual":
        enabled = False

    run_at_raw = raw.get("run_at", base.get("run_at"))
    run_at = to_utc_iso(parse_iso_utc(str(run_at_raw))) if run_at_raw else None

    interval_minutes = int(raw.get("interval_minutes", base.get("interval_minutes", 60)) or 60)
    daily_time = str(raw.get("daily_time", base.get("daily_time", "08:00")) or "08:00").strip()
    cron = str(raw.get("cron", base.get("cron", "")) or "").strip()
    max_runs = int(raw.get("max_runs", base.get("max_runs", 0)) or 0)
    if max_runs < 0:
        raise ScheduleError("max_runs cannot be negative")

    # Reset run_count if schedule config changed or user explicitly re-enabled a once schedule
    run_count = int(base.get("run_count") or 0)
    last_triggered_at = base.get("last_triggered_at")
    if mode == "once" and enabled and (
        raw.get("run_at") != base.get("run_at") or not base.get("enabled")
    ):
        run_count = 0
        last_triggered_at = None

    sched = {
        "enabled": enabled,
        "mode": mode,
        "run_at": run_at,
        "interval_minutes": interval_minutes,
        "daily_time": daily_time,
        "cron": cron,
        "next_run_at": None,
        "last_triggered_at": last_triggered_at,
        "run_count": run_count,
        "max_runs": max_runs,
    }

    # Validate parameters even when disabled if mode requires them, or always when enabled
    if enabled:
        sched["next_run_at"] = compute_next_run(sched, now=now)
    elif mode == "cron" and cron:
        parse_cron(cron)
    elif mode == "interval" and not (1 <= interval_minutes <= 43200):
        raise ScheduleError("interval_minutes must be between 1 and 43200")
    return sched


def is_due(schedule: dict[str, Any], *, now: datetime | None = None) -> bool:
    if not schedule or not schedule.get("enabled"):
        return False
    next_raw = schedule.get("next_run_at")
    if not next_raw:
        return False
    ref = (now or utc_now()).astimezone(timezone.utc)
    target = parse_iso_utc(next_raw)
    return target is not None and target <= ref


def mark_triggered(schedule: dict[str, Any], *, now: datetime | None = None) -> dict[str, Any]:
    ref = (now or utc_now()).astimezone(timezone.utc)
    updated = dict(schedule)
    updated["run_count"] = int(updated.get("run_count") or 0) + 1
    updated["last_triggered_at"] = to_utc_iso(ref)

    mode = str(updated.get("mode") or "manual").lower()
    max_runs = int(updated.get("max_runs") or 0)
    if mode == "once" or (max_runs > 0 and updated["run_count"] >= max_runs):
        updated["enabled"] = False
        updated["next_run_at"] = None
    else:
        updated["next_run_at"] = compute_next_run(updated, now=ref)
    return updated
