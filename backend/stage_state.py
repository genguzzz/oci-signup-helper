"""Stage-state helpers shared by the browser session and the task engine."""

from __future__ import annotations

from typing import Any

SESSION_END_STATUSES = ("completed", "failed", "stopped", "error")

# Stage ids from older releases, kept so stored runs, schedules and API calls still resolve.
LEGACY_STAGE_ALIASES = {"stage1_captcha": "stage1_basic"}


def canonical_stage(stage_id: str) -> str:
    cleaned = (stage_id or "").strip()
    return LEGACY_STAGE_ALIASES.get(cleaned, cleaned)


def settle_stage_states(stage_states: dict[str, Any], session_status: str, finished_at: str) -> bool:
    """Mark stages left ``running`` by an ended session as stopped (or failed after an error).

    A stop, crash or service restart ends the session without finishing its current stage,
    which otherwise keeps showing 运行中 forever. Returns True when anything changed.
    """
    final = "failed" if session_status in ("failed", "error") else "stopped"
    changed = False
    for st in stage_states.values():
        if isinstance(st, dict) and st.get("status") == "running":
            st["status"] = final
            st["finished_at"] = st.get("finished_at") or finished_at
            st["detail"] = "Stopped before the stage finished" if final == "stopped" else (st.get("detail") or "Session ended with an error")
            changed = True
    return changed
