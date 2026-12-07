"""Multi-session concurrent browser management.

Manages up to ``max_concurrent`` live Patchright / Playwright Chromium sessions
concurrently (each with its own proxy and browser process/thread), while keeping
backwards-compatible single-session accessors pointing at the focused session.
"""

from __future__ import annotations

import logging
import threading
from pathlib import Path
from typing import Any, Callable

from .browser_engine import ACTIVE_STATUSES, FormSession, _make_initial_stage_states

log = logging.getLogger("selfhost_helper.browser_manager")

MAX_TRACKED_SESSIONS = 20
MAX_SESSIONS_SNAPSHOT = 10


class BrowserManager:
    """Concurrent multi-session manager for live browser tasks."""

    def __init__(
        self,
        *,
        proxy_url: str = "",
        novnc_url: str = "",
        display: str = ":99",
        headless: bool = False,
        browser_kernel: str = "cloakbrowser",
        data_dir: Path | None = None,
        screenshots_dir: Path | None = None,
        on_event: Callable[[str, str], None] | None = None,
        on_state: Callable[[dict[str, Any]], None] | None = None,
        bridge: Any = None,
        solver: Any = None,
        mail: Any = None,
        playwright_factory: Callable[[], Any] | None = None,
        wait_scale: float = 1.0,
        max_concurrent: int = 4,
    ) -> None:
        self.proxy_url = proxy_url
        self.novnc_url = novnc_url
        self.display = display
        self.headless = headless
        self.browser_kernel = browser_kernel
        self.data_dir = data_dir
        self.screenshots_dir = screenshots_dir
        self.on_event = on_event
        self.on_state = on_state
        self._bridge = bridge
        self._solver = solver
        self._mail = mail
        self._playwright_factory = playwright_factory
        self._wait_scale = wait_scale
        self.max_concurrent = max(1, int(max_concurrent))
        self._sessions: dict[str, FormSession] = {}
        self._focused_task_id: str = ""
        self._lock = threading.RLock()

    # -------------------------------------------------------------- properties

    @property
    def _session(self) -> FormSession | None:
        """Backwards-compatible accessor: focused session or most recent active session."""
        with self._lock:
            if self._focused_task_id and self._focused_task_id in self._sessions:
                return self._sessions[self._focused_task_id]
            for s in reversed(list(self._sessions.values())):
                if s.state.status in ACTIVE_STATUSES:
                    return s
            if self._sessions:
                return list(self._sessions.values())[-1]
            return None

    @property
    def active_task_ids(self) -> list[str]:
        with self._lock:
            return [
                tid
                for tid, sess in self._sessions.items()
                if sess.state.status in ACTIVE_STATUSES
            ]

    @property
    def active_count(self) -> int:
        return len(self.active_task_ids)

    @property
    def active(self) -> bool:
        return self.active_count > 0

    @property
    def can_start_more(self) -> bool:
        return self.active_count < self.max_concurrent

    @property
    def active_task_id(self) -> str:
        with self._lock:
            if (
                self._focused_task_id
                and self._focused_task_id in self._sessions
                and self._sessions[self._focused_task_id].state.status in ACTIVE_STATUSES
            ):
                return self._focused_task_id
            for tid, sess in self._sessions.items():
                if sess.state.status in ACTIVE_STATUSES:
                    return tid
            return ""

    def has_session(self, task_id: str) -> bool:
        if not task_id:
            return False
        with self._lock:
            sess = self._sessions.get(task_id)
            if sess is None:
                return False
            if sess.state.status in ACTIVE_STATUSES:
                return True
            return sess.is_alive

    # --------------------------------------------------------------- internals

    def _idle_snapshot(self) -> dict[str, Any]:
        return {
            "task_id": "",
            "run_id": "",
            "status": "idle",
            "detail": "Browser idle",
            "current_stage": "",
            "completed_stages": [],
            "stage_states": _make_initial_stage_states(),
            "blocker": None,
            "screenshots": [],
            "novnc_url": self.novnc_url,
            "display": self.display,
            "proxy_url": self.proxy_url,
            "filled_fields": [],
            "captcha_present": False,
            "captcha_solved": False,
            "result_summary": "",
            "error": "",
            "log": [],
            "has_screenshot": False,
        }

    def _resolve_session(self, task_id: str = "") -> FormSession | None:
        with self._lock:
            if task_id:
                return self._sessions.get(task_id)
            if self._focused_task_id and self._focused_task_id in self._sessions:
                return self._sessions[self._focused_task_id]
            for sess in self._sessions.values():
                if sess.state.status in ACTIVE_STATUSES:
                    return sess
            if self._sessions:
                return list(self._sessions.values())[-1]
            return None

    def _prune_old_sessions_unlocked(self) -> None:
        if len(self._sessions) <= MAX_TRACKED_SESSIONS:
            return
        inactive = [
            tid
            for tid, s in self._sessions.items()
            if tid != self._focused_task_id and s.state.status not in ACTIVE_STATUSES and not s.is_alive
        ]
        for tid in inactive:
            if len(self._sessions) <= MAX_TRACKED_SESSIONS:
                break
            self._sessions.pop(tid, None)

    # --------------------------------------------------------------- lifecycle

    def start(
        self,
        task_id: str,
        profile: dict[str, Any],
        *,
        card: dict[str, Any] | None = None,
        options: dict[str, Any] | None = None,
        proxy_url: str | None = None,
        start_stage: str = "",
        run_id: str = "",
    ) -> dict[str, Any]:
        with self._lock:
            other_active = sum(
                1
                for tid, sess in self._sessions.items()
                if tid != task_id and sess.state.status in ACTIVE_STATUSES
            )
            if other_active >= self.max_concurrent:
                raise RuntimeError(
                    f"maximum concurrent browser sessions ({self.max_concurrent}) reached"
                )
            old = self._sessions.pop(task_id, None)

        if old is not None:
            log.info(
                "Closing previous browser session for task %s before restarting it",
                old.task_id[:6],
            )
            old.close()

        effective_proxy = self.proxy_url if proxy_url is None else proxy_url
        ss_path = (self.screenshots_dir / f"{task_id}.png") if self.screenshots_dir else None

        session = FormSession(
            task_id,
            profile,
            card=card,
            options=options,
            proxy_url=effective_proxy,
            novnc_url=self.novnc_url,
            display=self.display,
            headless=self.headless,
            browser_kernel=self.browser_kernel,
            data_dir=self.data_dir,
            screenshot_path=ss_path,
            screenshots_dir=self.screenshots_dir,
            start_stage=start_stage,
            run_id=run_id,
            on_event=self.on_event,
            on_state=self.on_state,
            bridge=self._bridge,
            solver=self._solver,
            mail=self._mail,
            playwright_factory=self._playwright_factory,
            wait_scale=self._wait_scale,
        )
        with self._lock:
            other_active = sum(
                1
                for tid, sess in self._sessions.items()
                if tid != task_id and sess.state.status in ACTIVE_STATUSES
            )
            if other_active >= self.max_concurrent:
                raise RuntimeError(
                    f"maximum concurrent browser sessions ({self.max_concurrent}) reached"
                )
            if task_id in self._sessions:
                # Another start for the same task registered while this one was being built.
                raise RuntimeError("this task already has a browser session")
            self._sessions[task_id] = session
            self._focused_task_id = task_id
            self._prune_old_sessions_unlocked()
        return session.start()

    def owns_current_thread(self) -> bool:
        """True when called from one of the sessions' own worker threads."""
        cur = threading.current_thread()
        with self._lock:
            return any(s.worker_thread is cur for s in self._sessions.values())

    def focus(self, task_id: str) -> dict[str, Any]:
        with self._lock:
            session = self._sessions.get(task_id)
            if session is None:
                raise KeyError(f"browser session not found: {task_id}")
            self._focused_task_id = task_id
        if session.is_alive:
            session.bring_to_front()
        return session.snapshot()

    def pause(self, task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            return self.snapshot(task_id)
        return session.pause()

    def resume(self, advance: bool = False, task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            return self.snapshot(task_id)
        return session.resume(advance=advance)

    def retry_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            return self.snapshot(task_id)
        return session.retry_stage(stage_id)

    def skip_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            return self.snapshot(task_id)
        return session.skip_stage(stage_id)

    def take_milestone_screenshot(
        self,
        label: str = "manual",
        caption: str = "",
        task_id: str = "",
    ) -> dict[str, Any] | None:
        session = self._resolve_session(task_id)
        if session is None:
            return None
        return session.take_milestone_screenshot(label=label, caption=caption)

    def provide_verification_link(self, url: str, task_id: str = "") -> bool:
        session = self._resolve_session(task_id)
        if session is None:
            return False
        return session.provide_verification_link(url)

    def inspect_live(self, task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            return {
                "task_id": task_id,
                "status": "idle",
                "page_open": False,
                "stage_outputs": {},
                "frames": [],
            }
        return session.inspect_live()

    def debug_action(self, payload: dict[str, Any], task_id: str = "") -> dict[str, Any]:
        session = self._resolve_session(task_id)
        if session is None:
            raise RuntimeError("No active browser session to debug")
        return session.debug_action(payload)

    def stop(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            with self._lock:
                session = self._sessions.get(task_id)
            if session is None:
                return self.snapshot(task_id)
            snap = session.stop()
            with self._lock:
                if self._focused_task_id == task_id:
                    for tid, s in self._sessions.items():
                        if tid != task_id and s.state.status in ACTIVE_STATUSES:
                            self._focused_task_id = tid
                            break
            return snap

        with self._lock:
            sessions = list(self._sessions.values())
        for sess in sessions:
            sess.stop()
        return self.snapshot()

    def screenshot_bytes(self, task_id: str = "") -> bytes | None:
        session = self._resolve_session(task_id)
        if session and (not task_id or session.task_id == task_id):
            data = session.capture_screenshot()
            if data:
                return data
        effective_tid = task_id or (session.task_id if session else "")
        if effective_tid and self.screenshots_dir:
            p = self.screenshots_dir / f"{effective_tid}.png"
            if p.is_file():
                try:
                    return p.read_bytes()
                except OSError:
                    return None
        return None

    def snapshot(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            with self._lock:
                session = self._sessions.get(task_id)
            return session.snapshot() if session is not None else self._idle_snapshot()
        session = self._resolve_session("")
        return session.snapshot() if session is not None else self._idle_snapshot()

    def sessions_snapshot(self) -> list[dict[str, Any]]:
        """Return snapshots for all tracked sessions (active first, then recently finished, capped at 10)."""
        with self._lock:
            items = list(self._sessions.items())
            focused_id = self._focused_task_id

        active_snaps: list[dict[str, Any]] = []
        inactive_snaps: list[dict[str, Any]] = []
        for tid, sess in items:
            snap = sess.snapshot()
            snap["focused"] = tid == focused_id
            if snap.get("status") in ACTIVE_STATUSES:
                active_snaps.append(snap)
            else:
                inactive_snaps.append(snap)

        # Keep active sorted with focused first, then newest updated_at descending
        active_snaps.sort(key=lambda s: str(s.get("updated_at") or ""), reverse=True)
        active_snaps.sort(key=lambda s: 0 if s.get("focused") else 1)

        inactive_snaps.sort(key=lambda s: str(s.get("updated_at") or ""), reverse=True)
        return (active_snaps + inactive_snaps)[:MAX_SESSIONS_SNAPSHOT]
