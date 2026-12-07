"""Aggregated run history: run metadata snapshots and lightweight run summaries.

Full run records (logs, screenshots) live inside each task and are capped per task.
The history page needs every run, including ones trimmed from a task or left behind
by a deleted task, so those are kept as summaries in a separate capped archive.
Summaries never carry logs, screenshots, credentials, or proxy userinfo.
"""

from __future__ import annotations

from datetime import datetime
from typing import Any
from urllib.parse import urlparse

from .stage_state import canonical_stage

MAX_ARCHIVED_RUNS = 2000
SUMMARY_TEXT_LIMIT = 240
FIRST_STAGE = "stage1_basic"
ACTIVE_RUN_STATUSES = {"queued", "starting", "running", "awaiting_human", "paused"}


def proxy_label(url: str) -> str:
    """Scheme, host, and port only; empty string means a direct connection."""
    raw = (url or "").strip()
    if not raw:
        return ""
    parsed = urlparse(raw)
    host = parsed.hostname or ""
    if not host:
        return ""
    if ":" in host:
        host = f"[{host}]"
    try:
        port = parsed.port
    except ValueError:
        port = None
    scheme = (parsed.scheme or "").lower()
    netloc = f"{host}:{port}" if port else host
    return f"{scheme}://{netloc}" if scheme else netloc


def address_label(profile: dict[str, Any]) -> str:
    """Street and city only, enough to tell billing addresses apart."""
    parts = [str(profile.get(k) or "").strip() for k in ("address_line1", "city", "state_province")]
    return ", ".join(p for p in parts if p)


MAX_TAGS = 8
MAX_TAG_LEN = 24


def normalize_tags(raw: Any) -> list[str]:
    """Clean a task's tags: trimmed, single-spaced, at most MAX_TAGS, case-insensitively unique."""
    if isinstance(raw, str):
        raw = raw.replace("，", ",").split(",")
    if not isinstance(raw, (list, tuple)):
        return []
    out: list[str] = []
    seen: set[str] = set()
    for item in raw:
        tag = " ".join(str(item or "").split())[:MAX_TAG_LEN]
        if tag and tag.lower() not in seen:
            seen.add(tag.lower())
            out.append(tag)
        if len(out) >= MAX_TAGS:
            break
    return out


def run_meta(task: dict[str, Any], *, card_brand: str = "") -> dict[str, Any]:
    """Snapshot the task fields the history page filters on, taken when a run starts.

    The task list filters on the same values (see the task view's ``facets``), so both pages
    group tasks the same way.
    """
    profile = task.get("profile") or {}
    return {
        "email": str(profile.get("email") or "").strip().lower(),
        "address": address_label(profile),
        "task_name": str(task.get("name") or ""),
        "preset_id": str(task.get("preset_id") or ""),
        "country": str(profile.get("country") or ""),
        "home_region": str(profile.get("home_region") or ""),
        "account_type": str(profile.get("account_type") or ""),
        "proxy": proxy_label(str(task.get("proxy_url") or "")),
        "card_brand": str(card_brand or ""),
        "tags": normalize_tags(task.get("tags")),
    }


def _parse_iso(value: Any) -> datetime | None:
    if not value:
        return None
    try:
        return datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    except ValueError:
        return None


def _clip(value: Any) -> str:
    text = str(value or "").strip()
    return text if len(text) <= SUMMARY_TEXT_LIMIT else text[: SUMMARY_TEXT_LIMIT - 1] + "…"


def _stage_ms(stage_states: Any) -> dict[str, int]:
    out: dict[str, int] = {}
    if not isinstance(stage_states, dict):
        return out
    for stage_id, state in stage_states.items():
        if not isinstance(state, dict):
            continue
        try:
            ms = int(state.get("duration_ms") or 0)
        except (TypeError, ValueError):
            continue
        if ms > 0:
            key = canonical_stage(str(stage_id))
            out[key] = out.get(key, 0) + ms
    return out


def summarize_run(run: dict[str, Any], task: dict[str, Any] | None) -> dict[str, Any]:
    """Light history row for one run.

    ``task`` is the owning task when it still exists; it fills metadata for runs
    recorded before metadata snapshots existed. Archived summaries pass ``None``.
    """
    meta = dict(run.get("meta") or {})
    if task is not None:
        fallback = run_meta(task)
        for key, value in fallback.items():
            if key == "card_brand":
                continue
            meta.setdefault(key, value)
    started = _parse_iso(run.get("started_at"))
    finished = _parse_iso(run.get("finished_at"))
    duration_ms: int | None = None
    if started and finished and finished >= started:
        duration_ms = int((finished - started).total_seconds() * 1000)
    blocker = run.get("blocker")
    return {
        "run_id": str(run.get("run_id") or ""),
        "task_id": str(run.get("task_id") or (task or {}).get("id") or ""),
        "task_name": str(meta.get("task_name") or ""),
        "task_exists": task is not None,
        "trigger": str(run.get("trigger") or "manual"),
        # Runs recorded before start_stage existed always began at the first stage.
        "start_stage": canonical_stage(str(run.get("start_stage") or FIRST_STAGE)),
        "status": str(run.get("status") or ""),
        # Older runs name stage1_captcha, now part of stage1_basic.
        "current_stage": canonical_stage(str(run.get("current_stage") or "")),
        "completed_stages": list(dict.fromkeys(canonical_stage(str(s)) for s in (run.get("completed_stages") or []))),
        "blocker_stage": canonical_stage(str(blocker.get("stage") or "")) if isinstance(blocker, dict) else "",
        "error": _clip(run.get("error")),
        "result_summary": _clip(run.get("result_summary")),
        "started_at": run.get("started_at"),
        "finished_at": run.get("finished_at"),
        "duration_ms": duration_ms,
        "stage_ms": _stage_ms(run.get("stage_states")),
        "log_count": len(run.get("logs") or []),
        "screenshot_count": len(run.get("screenshots") or []),
        "preset_id": str(meta.get("preset_id") or ""),
        "country": str(meta.get("country") or ""),
        "home_region": str(meta.get("home_region") or ""),
        "email": str(meta.get("email") or ""),
        "address": str(meta.get("address") or ""),
        "account_type": str(meta.get("account_type") or ""),
        "proxy": str(meta.get("proxy") or ""),
        "card_brand": str(meta.get("card_brand") or ""),
        "tags": normalize_tags(meta.get("tags")),
    }


def archive_summary(run: dict[str, Any], task: dict[str, Any], ended_at: str) -> dict[str, Any]:
    """Summary kept after the full run record leaves its task (trimmed or task deleted)."""
    summary = summarize_run(run, task)
    summary["task_exists"] = False
    if summary["status"] in ACTIVE_RUN_STATUSES or not summary["status"]:
        summary["status"] = "stopped"
        summary["finished_at"] = summary["finished_at"] or ended_at
    return summary


def merge_history(live: list[dict[str, Any]], archived: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Live summaries win over archived ones with the same run id; newest first."""
    seen = {(r["task_id"], r["run_id"]) for r in live}
    rows = list(live)
    for item in archived:
        key = (str(item.get("task_id") or ""), str(item.get("run_id") or ""))
        if key in seen:
            continue
        seen.add(key)
        row = dict(item)
        row["task_exists"] = False
        rows.append(row)
    rows.sort(key=lambda r: str(r.get("started_at") or ""), reverse=True)
    return rows
