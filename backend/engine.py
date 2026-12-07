"""Multi-task engine, scheduler, resource vaults integration, run history, and SSE event bus."""

from __future__ import annotations

import json
import logging
import queue
import secrets
import subprocess
import threading
import time
from datetime import datetime, timezone
from typing import Any, Callable

from .cache_trim import CacheTrimmer, default_roots
from .cards import CardNotFoundError, CardVault, CardVaultError
from .catalog import (
    catalog_payload,
    country_defaults,
    generate_auto_password,
    parse_proxy_presets,
)
from .config import Config, validate_loopback_proxy_url
from .mail_locator import MailLocator
from .notify import EV_COMPLETED, EV_FAILED, EV_HUMAN, EV_STARTED, EV_STOPPED, NotifyHub, task_message
from .proxy_pool import ProxyPool, probe_proxy
from .resources import (
    EMAIL_RE,
    ResourceError,
    ResourceNotFoundError,
    ResourceVault,
    clean_phone_digits,
)
from .scheduler import (
    ScheduleError,
    compute_next_run,
    default_schedule,
    is_due,
    mark_triggered,
    normalize_schedule,
)
from ._version import __version__
from .run_history import MAX_ARCHIVED_RUNS, archive_summary, merge_history, normalize_tags, run_meta, summarize_run
from .stage_state import canonical_stage, settle_stage_states
from .store import EncryptedStateStore
from .sysinfo import SystemStatus

log = logging.getLogger("backend.engine")

MAX_EVENTS = 120
MAX_RUNS_PER_TASK = 15
MAX_RUN_LOGS = 150
SCHEDULER_POLL_SECONDS = 5.0

PROFILE_FIELDS = (
    # Stage 1
    "country",
    "first_name",
    "last_name",
    "alternate_name",
    "email",
    # Stage 2 Account
    "password",
    "account_type",
    "department_name",
    "job_title",
    "account_name",
    "home_region",
    # Stage 2 Address
    "address_line1",
    "address_line2",
    "city",
    "state_province",
    "postal_code",
    "county",
    "phone",
    # Locale / TZ overrides
    "locale",
    "timezone_id",
)

REQUIRED_FIELDS = (
    "country",
    "first_name",
    "last_name",
    "email",
    "password",
    "account_name",
    "home_region",
    "address_line1",
    "city",
    "postal_code",
    "phone",
)

STAGE_META: list[dict[str, Any]] = [
    {"id": "stage1_basic", "phase": 1, "label": "Stage 1 · Identity & hCaptcha", "zh_label": "一阶段 · 基础信息与人机验证"},
    {"id": "stage1_email", "phase": 1, "label": "Stage 1 · Verification Link", "zh_label": "一阶段 · 邮箱验证"},
    {"id": "stage2_account", "phase": 2, "label": "Stage 2 · Account & Region", "zh_label": "二阶段 · 账号与区域"},
    {"id": "stage2_address", "phase": 2, "label": "Stage 2 · Billing Address & Phone", "zh_label": "二阶段 · 地址与电话"},
    {"id": "stage3_payment", "phase": 3, "label": "Stage 3 · Payment Verification", "zh_label": "三阶段 · 支付卡验证"},
    {"id": "stage3_submit", "phase": 3, "label": "Stage 3 · Agreement & Submit", "zh_label": "三阶段 · 提交试用"},
]

VALID_STAGE_IDS = {s["id"] for s in STAGE_META}
STAGE_ZH = {s["id"]: s["zh_label"] for s in STAGE_META}
# Old runs, notifications and API calls may still name stage1_captcha (merged into stage1_basic).
STAGE_ZH["stage1_captcha"] = STAGE_ZH["stage1_basic"]
# Task status → notification event (first entry into the status only).
STATUS_EVENTS = {
    "awaiting_human": EV_HUMAN,
    "paused": EV_HUMAN,
    "completed": EV_COMPLETED,
    "failed": EV_FAILED,
    "error": EV_FAILED,
    "stopped": EV_STOPPED,
}
TERMINAL_STATUSES = {"completed", "failed", "stopped", "error"}
ACTIVE_STATUSES = {"starting", "running", "awaiting_human", "paused"}


class ConflictError(ValueError):
    """HTTP 409 state conflict."""


class ValidationError(ValueError):
    """HTTP 400 validation error."""


class NotFoundError(KeyError):
    """HTTP 404 resource not found."""


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


class EventBus:
    """Thread-safe pub/sub bus for Server-Sent Events."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._subs: set[queue.Queue[tuple[str, Any]]] = set()

    def subscribe(self) -> tuple[queue.Queue[tuple[str, Any]], Callable[[], None]]:
        q: queue.Queue[tuple[str, Any]] = queue.Queue(maxsize=64)
        with self._lock:
            self._subs.add(q)

        def unsubscribe() -> None:
            with self._lock:
                self._subs.discard(q)

        return q, unsubscribe

    def publish(self, event_name: str, payload: Any) -> None:
        with self._lock:
            subs = list(self._subs)
        for q in subs:
            try:
                q.put_nowait((event_name, payload))
            except queue.Full:
                pass


class TaskEngine:
    """Manages multiple tasks, resource vaults, schedules, run history, and live browser execution."""

    def __init__(
        self,
        cfg: Config,
        store: EncryptedStateStore,
        cards: CardVault,
        *,
        resources: ResourceVault | None = None,
        mail_locator: MailLocator | None = None,
        notifier: Callable[[str], None] | None = None,
        browser: Any | None = None,
    ) -> None:
        self.cfg = cfg
        self.store = store
        self.cards = cards
        self.resources = resources if resources is not None else ResourceVault(store)
        self.mail_locator = mail_locator
        self._notifier = notifier
        self._browser = browser
        self._sysinfo = SystemStatus()
        self.cache_trimmer = CacheTrimmer(default_roots(cfg.data_dir), is_idle=lambda: not self._browser_busy_task_ids())
        self.proxy_pool: ProxyPool | None = None
        self.notify_hub: NotifyHub | None = None
        self.solver_settings: Any = None
        self.bus = EventBus()
        self._lock = threading.RLock()
        self._events: list[dict[str, Any]] = []
        self._tasks: dict[str, dict[str, Any]] = {}
        self._custom_proxies: list[dict[str, Any]] = []
        # Summaries of runs that no longer sit in a task (trimmed or task deleted); newest first.
        self._run_archive: list[dict[str, Any]] = []
        self._queue: list[str] = []
        # Tasks between "slot reserved" and "browser session registered"; guarded by _lock.
        self._starting: set[str] = set()
        self._scheduler_stop = threading.Event()
        self._scheduler_thread: threading.Thread | None = None
        self._load_state()

    def _load_state(self) -> None:
        raw = self.store.load()
        if not isinstance(raw, dict):
            return
        dirty = False
        for item in raw.get("tasks") or []:
            if not isinstance(item, dict) or not item.get("id"):
                continue

            # Backfill new fields gracefully for 100% backwards compatibility with existing tasks.enc
            if "preset_id" not in item or item["preset_id"] is None:
                item["preset_id"] = ""
            else:
                item["preset_id"] = str(item["preset_id"])

            raw_sched = item.get("schedule")
            if isinstance(raw_sched, dict):
                try:
                    item["schedule"] = normalize_schedule(raw_sched, existing=raw_sched)
                except (ScheduleError, ValueError, TypeError):
                    item["schedule"] = default_schedule()
            else:
                item["schedule"] = default_schedule()

            if not isinstance(item.get("stage_states"), dict):
                item["stage_states"] = {}
            if "blocker" not in item:
                item["blocker"] = None
            if not isinstance(item.get("runs"), list):
                item["runs"] = []
            if "last_run_id" not in item or item["last_run_id"] is None:
                item["last_run_id"] = ""
            else:
                item["last_run_id"] = str(item["last_run_id"])
            if not isinstance(item.get("completed_stages"), list):
                item["completed_stages"] = []
            item.setdefault("current_stage", "")
            item.setdefault("result_summary", "")
            item.setdefault("last_error", "")
            item.setdefault("last_email_check", None)

            # Any task stuck in an active/queued state before restart becomes stopped
            if item.get("status") in ("starting", "running", "awaiting_human", "paused", "queued"):
                now = _utc_iso()
                item["status"] = "stopped"
                item["detail"] = "Reset to stopped after service restart"
                item["blocker"] = None
                item["finished_at"] = item.get("finished_at") or now
                item["updated_at"] = now
                if item["runs"]:
                    latest_run = item["runs"][0]
                    if isinstance(latest_run, dict) and latest_run.get("status") in (
                        "starting",
                        "running",
                        "awaiting_human",
                        "paused",
                        "queued",
                    ):
                        latest_run["status"] = "stopped"
                        latest_run["detail"] = "Reset to stopped after service restart"
                        latest_run["blocker"] = None
                        latest_run["finished_at"] = latest_run.get("finished_at") or now
                dirty = True

            # A stage cannot still be running once its task has ended (stop, crash, restart).
            if item.get("status") not in ACTIVE_STATUSES:
                ended_at = str(item.get("finished_at") or item.get("updated_at") or _utc_iso())
                for rec in [item, *[r for r in item.get("runs") or [] if isinstance(r, dict)]]:
                    if isinstance(rec.get("stage_states"), dict) and rec.get("status") not in ACTIVE_STATUSES:
                        dirty = settle_stage_states(rec["stage_states"], str(rec.get("status") or "stopped"), ended_at) or dirty

            self._tasks[str(item["id"])] = item

        for p in raw.get("custom_proxies") or []:
            if isinstance(p, dict) and p.get("id") and p.get("label"):
                self._custom_proxies.append({
                    "id": str(p["id"]),
                    "label": str(p["label"]),
                    "url": str(p.get("url") or ""),
                    "custom": True,
                })

        self._run_archive = [r for r in raw.get("run_archive") or [] if isinstance(r, dict) and r.get("run_id")][
            :MAX_ARCHIVED_RUNS
        ]

        if dirty:
            try:
                self._save_state()
            except Exception as exc:
                log.warning("failed saving reset state on startup: %s", exc)

    def _save_state(self) -> None:
        ordered = sorted(self._tasks.values(), key=lambda t: t.get("created_at", ""))
        self.store.save({
            "tasks": ordered,
            "custom_proxies": self._custom_proxies,
            "run_archive": self._run_archive,
        })

    def _archive_runs_unlocked(self, task: dict[str, Any], runs: list[Any]) -> None:
        now = _utc_iso()
        summaries = [archive_summary(r, task, now) for r in runs if isinstance(r, dict) and r.get("run_id")]
        if not summaries:
            return
        self._run_archive = (summaries + self._run_archive)[:MAX_ARCHIVED_RUNS]

    def set_notifier(self, notifier: Callable[[str], None] | None) -> None:
        self._notifier = notifier

    def set_proxy_pool(self, pool: ProxyPool | None) -> None:
        self.proxy_pool = pool

    def set_solver_settings(self, settings: Any) -> None:
        self.solver_settings = settings

    def set_notify_hub(self, hub: NotifyHub | None) -> None:
        self.notify_hub = hub

    def set_browser(self, browser: Any | None) -> None:
        self._browser = browser

    # -------------------------------------------------------- browser helpers

    def _browser_active_task_ids(self) -> list[str]:
        if not self._browser:
            return []
        ids = getattr(self._browser, "active_task_ids", None)
        if ids is not None:
            return [str(x) for x in ids if x]
        tid = getattr(self._browser, "active_task_id", "")
        return [str(tid)] if tid else []

    def _browser_max_concurrent(self) -> int:
        if not self._browser:
            return 4
        return max(1, int(getattr(self._browser, "max_concurrent", 4)))

    def _browser_busy_task_ids(self) -> set[str]:
        """Active browser sessions plus tasks whose start is still in flight."""
        with self._lock:
            return set(self._browser_active_task_ids()) | self._starting

    def _browser_has_capacity(self) -> bool:
        if not self._browser:
            return False
        return len(self._browser_busy_task_ids()) < self._browser_max_concurrent()

    def _browser_session_snapshot(self, task_id: str) -> dict[str, Any]:
        if not self._browser:
            return {}
        try:
            snap = self._browser.snapshot(task_id)
        except TypeError:
            snap = self._browser.snapshot()
        return snap if isinstance(snap, dict) else {}

    def _browser_sessions_snapshot(self) -> list[dict[str, Any]]:
        if not self._browser:
            return []
        fn = getattr(self._browser, "sessions_snapshot", None)
        if callable(fn):
            return list(fn())
        snap = self._browser.snapshot()
        return [snap] if isinstance(snap, dict) and snap.get("task_id") else []

    def system_status(self) -> dict[str, Any]:
        """Process, memory and session status for the 系统 page."""
        pool = getattr(self, "proxy_pool", None)
        runner = getattr(pool, "runner", None) if pool is not None else None
        singbox = runner.status() if runner is not None else None
        snap = self._sysinfo.snapshot(self._browser_sessions_snapshot(), self._browser_max_concurrent(), singbox)
        snap["version"] = __version__
        snap["cache_trim"] = dict(self.cache_trimmer.last) or None
        return snap

    def trim_cache(self) -> dict[str, Any]:
        """Drop page cache of files the panel is done with; report the container's file cache before and after."""
        before = self._sysinfo.file_cache_bytes()
        res = self.cache_trimmer.trim_now("manual")
        after = self._sysinfo.file_cache_bytes()
        freed = before - after if before is not None and after is not None else None
        return {**res, "file_cache_before": before, "file_cache_after": after, "freed": max(0, freed) if freed is not None else None}

    # ------------------------------------------------------------ scheduler & queue

    def start_reaper(self) -> None:
        """Start the background task scheduler daemon thread."""
        with self._lock:
            if self._scheduler_thread is not None and self._scheduler_thread.is_alive():
                return
            self._scheduler_stop.clear()
            t = threading.Thread(target=self._scheduler_loop, name="task-scheduler", daemon=True)
            self._scheduler_thread = t
            t.start()

    def stop_reaper(self) -> None:
        """Stop the background task scheduler daemon thread."""
        self._scheduler_stop.set()
        with self._lock:
            t = self._scheduler_thread
            self._scheduler_thread = None
        if t is not None and t.is_alive() and t is not threading.current_thread():
            t.join(timeout=2.5)

    start_scheduler = start_reaper
    stop_scheduler = stop_reaper

    def _scheduler_loop(self) -> None:
        while not self._scheduler_stop.wait(SCHEDULER_POLL_SECONDS):
            try:
                self.run_scheduler_tick()
            except Exception as exc:
                log.exception("scheduler tick failed: %s", exc)

    def run_scheduler_tick(self, now: datetime | None = None) -> list[str]:
        """Evaluate due scheduled tasks and dispatch queued tasks while browser slots are available.

        Returns the list of task IDs triggered or started during this tick.
        """
        due_ids: list[str] = []
        queued_events: list[tuple[str, str]] = []
        ref_now = now or datetime.now(timezone.utc)

        with self._lock:
            candidates = sorted(
                self._tasks.values(),
                key=lambda t: (
                    str((t.get("schedule") or {}).get("next_run_at") or ""),
                    str(t.get("created_at") or ""),
                ),
            )
            active_ids = self._browser_busy_task_ids()
            max_conc = self._browser_max_concurrent()

            changed = False
            for task in candidates:
                tid = str(task.get("id") or "")
                if not tid:
                    continue
                if tid in active_ids or tid in self._queue:
                    continue
                if task.get("status") in ACTIVE_STATUSES or task.get("status") == "queued":
                    continue
                sched = task.get("schedule")
                if not isinstance(sched, dict) or not is_due(sched, now=ref_now):
                    continue

                task["schedule"] = mark_triggered(sched, now=ref_now)
                task["updated_at"] = _utc_iso()
                self._queue.append(tid)
                due_ids.append(tid)
                changed = True

                # Mark queued if no browser is attached or no free concurrent slot remains.
                if self._browser is None or (len(active_ids) + len(self._queue) > max_conc):
                    task["status"] = "queued"
                    task["detail"] = "Queued: waiting for an available browser slot"
                    queued_events.append((tid, str(task.get("name") or tid)))

            if changed:
                self._save_state()

        for tid, tname in queued_events:
            self._record_event("task_queued", f"Scheduled task queued: {tname}", tid)

        if due_ids and queued_events:
            self.bus.publish("state", self.bootstrap_snapshot())

        started_ids = self._dispatch_available_queued()

        acted = list(due_ids)
        for sid in started_ids:
            if sid not in acted:
                acted.append(sid)
        return acted

    def _dispatch_available_queued(self) -> list[str]:
        started: list[str] = []
        while True:
            sid = self._dispatch_next_queued()
            if not sid:
                break
            started.append(sid)
        return started

    def _dispatch_next_queued(self) -> str | None:
        """Pop the next valid queued task and start it if a browser slot is available."""
        while True:
            with self._lock:
                if not self._browser or not self._browser_has_capacity() or not self._queue:
                    return None
                next_id = self._queue.pop(0)
                if next_id not in self._tasks:
                    continue
                task_name = str(self._tasks[next_id].get("name") or next_id)

            try:
                self.start_task(next_id, trigger="scheduled")
                return next_id
            except ConflictError:
                # All browser slots became busy concurrently; put back at front of queue
                with self._lock:
                    if next_id in self._tasks and next_id not in self._queue:
                        self._queue.insert(0, next_id)
                        self._tasks[next_id]["status"] = "queued"
                        self._tasks[next_id]["detail"] = "Queued: waiting for an available browser slot"
                        self._save_state()
                return None
            except Exception as exc:
                log.warning("failed starting scheduled task %s: %s", next_id, exc)
                with self._lock:
                    task = self._tasks.get(next_id)
                    if task:
                        now = _utc_iso()
                        task["status"] = "error"
                        task["detail"] = f"Scheduled start failed: {exc}"
                        task["last_error"] = str(exc)
                        task["finished_at"] = now
                        task["updated_at"] = now
                        self._save_state()
                self._record_event(
                    "task_error",
                    f"Scheduled start failed for {task_name}: {exc}",
                    next_id,
                    level="error",
                )
                self.bus.publish("state", self.bootstrap_snapshot())

    def _emit_task_event(self, event: str, task_name: str, detail: str = "", stage: str = "") -> None:
        """Push a task lifecycle event to the panel channels; fall back to the env Telegram bot."""
        msg = task_message(event, task_name, detail, STAGE_ZH.get(stage, stage))
        hub_tg = bool(self.notify_hub and self.notify_hub.channel_state("telegram") == "ok")
        if self.notify_hub:
            try:
                self.notify_hub.emit(msg)
            except Exception as exc:
                log.warning("notify hub failed: %s", exc)
        if not hub_tg:
            self._notify(f"{msg.title}\n{msg.body}".strip())

    def _notify(self, message: str) -> None:
        if self._notifier:
            try:
                self._notifier(message)
            except Exception as exc:
                log.warning("notifier failed: %s", exc)

    def _record_event(self, ev_type: str, summary: str, task_id: str = "", level: str = "info") -> dict[str, Any]:
        ev = {
            "id": secrets.token_hex(6),
            "type": ev_type,
            "task_id": task_id,
            "level": level,
            "summary": summary,
            "created_at": _utc_iso(),
        }
        with self._lock:
            self._events.insert(0, ev)
            if len(self._events) > MAX_EVENTS:
                self._events = self._events[:MAX_EVENTS]
        self.bus.publish("event", ev)
        return ev

    # ------------------------------------------------------------ proxies

    def list_proxies(self) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        seen_urls: set[str] = set()
        for p in parse_proxy_presets(self.cfg.proxy_presets_raw):
            out.append({**p, "custom": False})
            seen_urls.add(p["url"])
        if self.cfg.browser_proxy_url and self.cfg.browser_proxy_url not in seen_urls:
            out.insert(0, {
                "id": "env-default",
                "label": f"Environment default proxy ({self.cfg.browser_proxy_url})",
                "url": self.cfg.browser_proxy_url,
                "custom": False,
            })
            seen_urls.add(self.cfg.browser_proxy_url)
        with self._lock:
            for p in self._custom_proxies:
                out.append({**p, "custom": True, "source": "custom"})
        if self.proxy_pool:
            out.extend(self.proxy_pool.proxy_entries())
        return out

    def add_proxy(self, data: dict[str, Any]) -> dict[str, Any]:
        label = str(data.get("label") or "").strip()
        if not label:
            raise ValidationError("proxy label is required")
        url = validate_loopback_proxy_url(
            str(data.get("url") or ""),
            allow_empty=False,
            allow_non_local=self.cfg.allow_non_local,
        )
        if any(p.get("url") == url for p in self.list_proxies()):
            raise ValidationError("this proxy address is already in the list")
        entry = {
            "id": f"custom-{secrets.token_hex(4)}",
            "label": label[:80],
            "url": url,
            "custom": True,
        }
        with self._lock:
            self._custom_proxies.append(entry)
            self._save_state()
        self._record_event("proxy_added", f"Added proxy preset: {label}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return entry

    def delete_proxy(self, proxy_id: str) -> None:
        with self._lock:
            before = len(self._custom_proxies)
            self._custom_proxies = [p for p in self._custom_proxies if p["id"] != proxy_id]
            if len(self._custom_proxies) == before:
                raise NotFoundError(f"custom proxy not found: {proxy_id}")
            self._save_state()
        self._record_event("proxy_deleted", f"Deleted proxy preset: {proxy_id}")
        self.bus.publish("state", self.bootstrap_snapshot())

    def test_proxy(self, url: str) -> dict[str, Any]:
        cleaned = validate_loopback_proxy_url(
            url,
            allow_empty=True,
            allow_non_local=self.cfg.allow_non_local,
        )
        return probe_proxy(cleaned)

    # ------------------------------------------------------------ resources & presets

    def _card_exists(self, card_id: str) -> bool:
        return self.cards.get_public(card_id) is not None

    def _preset_view(self, preset: dict[str, Any]) -> dict[str, Any]:
        out = dict(preset)
        cid = str(out.get("card_id") or "")
        out["card_summary"] = self.cards.get_public(cid) if cid else None
        return out

    def list_presets(self) -> list[dict[str, Any]]:
        return [self._preset_view(p) for p in self.resources.list_presets()]

    def get_preset(self, preset_id: str) -> dict[str, Any]:
        preset = self.resources.get_preset(preset_id)
        if not preset:
            raise ResourceNotFoundError(f"preset not found: {preset_id}")
        return self._preset_view(preset)

    def _auto_save_profile_resources(self, profile: dict[str, str]) -> tuple[str, str, str]:
        """Auto-upsert typed email, phone, and address into ResourceVault without duplicates."""
        email_id = ""
        phone_id = ""
        address_id = ""

        raw_email = str(profile.get("email") or "").strip().lower()
        if raw_email and EMAIL_RE.match(raw_email):
            try:
                eml = self.resources.find_or_create_email(raw_email)
                email_id = str(eml.get("id") or "")
            except ResourceError:
                pass

        raw_phone = str(profile.get("phone") or "").strip()
        digits = clean_phone_digits(raw_phone)
        if 7 <= len(digits) <= 16:
            try:
                holder = f"{profile.get('first_name', '')} {profile.get('last_name', '')}".strip()
                phn = self.resources.find_or_create_phone(digits, label=holder)
                phone_id = str(phn.get("id") or "")
            except ResourceError:
                pass

        addr1 = str(profile.get("address_line1") or "").strip()
        city = str(profile.get("city") or "").strip()
        postal = str(profile.get("postal_code") or "").strip()
        if addr1 and city and postal:
            try:
                addr = self.resources.find_or_create_address({
                    "country": profile.get("country") or "United States",
                    "address_line1": addr1,
                    "address_line2": profile.get("address_line2") or "",
                    "city": city,
                    "state_province": profile.get("state_province") or "",
                    "postal_code": postal,
                    "county": profile.get("county") or "",
                    "locale": profile.get("locale") or "",
                    "timezone_id": profile.get("timezone_id") or "",
                })
                address_id = str(addr.get("id") or "")
            except ResourceError:
                pass

        return email_id, phone_id, address_id

    def create_preset(self, payload: dict[str, Any]) -> dict[str, Any]:
        preset = self.resources.add_preset(
            payload,
            card_exists=self._card_exists,
            default_proxy=self.cfg.browser_proxy_url,
        )
        if isinstance(payload, dict) and payload.get("auto_save_resources", True) is not False:
            email_id, phone_id, address_id = self._auto_save_profile_resources(preset.get("profile") or {})
            link_patch: dict[str, str] = {}
            if email_id and not preset.get("email_id"):
                link_patch["email_id"] = email_id
            if phone_id and not preset.get("phone_id"):
                link_patch["phone_id"] = phone_id
            if address_id and not preset.get("address_id"):
                link_patch["address_id"] = address_id
            if link_patch:
                preset = self.resources.update_preset(
                    preset["id"],
                    link_patch,
                    card_exists=self._card_exists,
                    default_proxy=self.cfg.browser_proxy_url,
                )
        view = self._preset_view(preset)
        self._record_event("preset_created", f"Created preset: {view['name']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def update_preset(self, preset_id: str, payload: dict[str, Any]) -> dict[str, Any]:
        preset = self.resources.update_preset(
            preset_id,
            payload,
            card_exists=self._card_exists,
            default_proxy=self.cfg.browser_proxy_url,
        )
        if isinstance(payload, dict) and payload.get("auto_save_resources", True) is not False:
            email_id, phone_id, address_id = self._auto_save_profile_resources(preset.get("profile") or {})
            link_patch: dict[str, str] = {}
            if email_id and preset.get("email_id") != email_id:
                link_patch["email_id"] = email_id
            if phone_id and preset.get("phone_id") != phone_id:
                link_patch["phone_id"] = phone_id
            if address_id and preset.get("address_id") != address_id:
                link_patch["address_id"] = address_id
            if link_patch:
                preset = self.resources.update_preset(
                    preset["id"],
                    link_patch,
                    card_exists=self._card_exists,
                    default_proxy=self.cfg.browser_proxy_url,
                )
        view = self._preset_view(preset)
        self._record_event("preset_updated", f"Updated preset: {view['name']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def clone_preset(self, preset_id: str) -> dict[str, Any]:
        preset = self.resources.clone_preset(preset_id)
        view = self._preset_view(preset)
        self._record_event("preset_cloned", f"Cloned preset: {view['name']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def delete_preset(self, preset_id: str) -> None:
        self.resources.delete_preset(preset_id)
        self._record_event("preset_deleted", f"Deleted preset: {preset_id}")
        self.bus.publish("state", self.bootstrap_snapshot())

    def create_task_from_preset(
        self,
        preset_id: str,
        overrides: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        preset = self.resources.get_preset(preset_id)
        if not preset:
            raise ResourceNotFoundError(f"preset not found: {preset_id}")
        ov = overrides if isinstance(overrides, dict) else {}

        profile = dict(preset.get("profile") or {})
        ov_profile = ov.get("profile") if isinstance(ov.get("profile"), dict) else {}
        for key in PROFILE_FIELDS:
            if key in ov_profile and ov_profile[key] is not None and str(ov_profile[key]).strip() != "":
                profile[key] = str(ov_profile[key]).strip()
            elif key in ov and ov[key] is not None and str(ov[key]).strip() != "":
                profile[key] = str(ov[key]).strip()

        options = dict(preset.get("options") or {})
        if isinstance(ov.get("options"), dict):
            options.update(ov["options"])

        payload: dict[str, Any] = {
            "name": str(ov.get("name") or preset.get("name") or "").strip(),
            "preset_id": preset_id,
            "profile": profile,
            "card_id": ov["card_id"] if "card_id" in ov else preset.get("card_id", ""),
            "proxy_url": ov["proxy_url"] if "proxy_url" in ov else preset.get("proxy_url", ""),
            "options": options,
        }
        if "schedule" in ov:
            payload["schedule"] = ov["schedule"]
        return self.create_task(payload)

    # ---- Addresses ----

    def list_addresses(self) -> list[dict[str, Any]]:
        return self.resources.list_addresses()

    def add_address(self, payload: dict[str, Any]) -> dict[str, Any]:
        addr = self.resources.add_address(payload)
        self._record_event("address_added", f"Added address: {addr['label']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return addr

    def update_address(self, addr_id: str, payload: dict[str, Any]) -> dict[str, Any]:
        addr = self.resources.update_address(addr_id, payload)
        self._record_event("address_updated", f"Updated address: {addr['label']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return addr

    def delete_address(self, addr_id: str) -> None:
        self.resources.delete_address(addr_id)
        self._record_event("address_deleted", f"Deleted address: {addr_id}")
        self.bus.publish("state", self.bootstrap_snapshot())

    # ---- Phones ----

    def list_phones(self) -> list[dict[str, Any]]:
        return self.resources.list_phones()

    def add_phone(self, payload: dict[str, Any]) -> dict[str, Any]:
        phone = self.resources.add_phone(payload)
        self._record_event("phone_added", f"Added phone: {phone['label']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return phone

    def update_phone(self, phone_id: str, payload: dict[str, Any]) -> dict[str, Any]:
        phone = self.resources.update_phone(phone_id, payload)
        self._record_event("phone_updated", f"Updated phone: {phone['label']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return phone

    def delete_phone(self, phone_id: str) -> None:
        self.resources.delete_phone(phone_id)
        self._record_event("phone_deleted", f"Deleted phone: {phone_id}")
        self.bus.publish("state", self.bootstrap_snapshot())

    # ---- Emails ----

    def list_emails(self) -> list[dict[str, Any]]:
        return self.resources.list_emails()

    def add_email(self, payload: dict[str, Any]) -> dict[str, Any]:
        email = self.resources.add_email(payload)
        self._record_event("email_added", f"Added email: {email['address']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return email

    def update_email(self, email_id: str, payload: dict[str, Any]) -> dict[str, Any]:
        email = self.resources.update_email(email_id, payload)
        self._record_event("email_updated", f"Updated email: {email['address']}")
        self.bus.publish("state", self.bootstrap_snapshot())
        return email

    def delete_email(self, email_id: str) -> None:
        self.resources.delete_email(email_id)
        self._record_event("email_deleted", f"Deleted email: {email_id}")
        self.bus.publish("state", self.bootstrap_snapshot())

    def check_email_resource(self, email_id: str) -> dict[str, Any]:
        if not self.mail_locator:
            raise ValidationError("Mailhub is not configured")
        email = self.resources.get_email(email_id)
        if not email:
            raise ResourceNotFoundError(f"email not found: {email_id}")
        result = self.mail_locator.locate_verification_mail(email["address"])
        notice = str(result.get("notice") or "")
        updated = self.resources.record_email_check(email_id, notice)
        self._record_event(
            "email_checked",
            f"Checked mailbox {email['address']}: {'mail found' if result.get('found') else 'no new mail'}",
        )
        self.bus.publish("state", self.bootstrap_snapshot())
        return {"email": updated, "result": result}

    # ------------------------------------------------------------ tasks

    def _sanitize_task_payload(
        self,
        raw: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
    ) -> tuple[str, dict[str, str], str, str, dict[str, bool], str, dict[str, Any]]:
        if not isinstance(raw, dict):
            raise ValidationError("task payload must be a JSON object")

        preset_id = str(
            raw.get("preset_id") if "preset_id" in raw else (existing.get("preset_id") if existing else "")
            or ""
        ).strip()

        preset_defaults: dict[str, Any] | None = None
        if preset_id and existing is None:
            preset_defaults = self.resources.get_preset(preset_id)
            if not preset_defaults:
                raise ValidationError(f"selected preset does not exist: {preset_id}")

        src_profile = raw.get("profile") if isinstance(raw.get("profile"), dict) else raw
        prev_profile = (
            (existing.get("profile") or {})
            if existing is not None
            else ((preset_defaults.get("profile") or {}) if preset_defaults else {})
        )

        profile: dict[str, str] = {}
        for key in PROFILE_FIELDS:
            if key in src_profile and src_profile[key] is not None and (
                existing is not None or preset_defaults is None or str(src_profile[key]).strip() != ""
            ):
                val = str(src_profile[key]).strip()
            else:
                val = str(prev_profile.get(key) or "").strip()
            profile[key] = val

        if not profile["country"]:
            profile["country"] = "United States"
        if not profile["account_type"]:
            profile["account_type"] = "Individual"
        if not profile["home_region"]:
            profile["home_region"] = "US West (San Jose)"
        if not profile["password"]:
            profile["password"] = generate_auto_password()

        cdef = country_defaults(profile["country"])
        if not profile["locale"]:
            profile["locale"] = cdef["locale"]
        if not profile["timezone_id"]:
            profile["timezone_id"] = cdef["timezone"]

        missing = [k for k in REQUIRED_FIELDS if not profile.get(k)]
        if missing:
            raise ValidationError(f"missing required fields: {', '.join(missing)}")
        if "@" not in profile["email"] or "." not in profile["email"].split("@", 1)[-1]:
            raise ValidationError("invalid email address format")
        if len(profile["password"]) < 8 or len(profile["password"]) > 40:
            raise ValidationError("password must be 8-40 characters")

        if "card_id" in raw:
            card_id = str(raw.get("card_id") or "").strip()
        elif existing is not None:
            card_id = str(existing.get("card_id") or "").strip()
        elif preset_defaults is not None:
            card_id = str(preset_defaults.get("card_id") or "").strip()
        else:
            card_id = ""

        if card_id and self.cards.get_public(card_id) is None:
            raise ValidationError(f"selected payment card does not exist: {card_id}")

        if "proxy_url" in raw:
            proxy_url = validate_loopback_proxy_url(
                str(raw.get("proxy_url") or ""),
                allow_empty=True,
                allow_non_local=self.cfg.allow_non_local,
            )
        elif existing is not None:
            proxy_url = str(existing.get("proxy_url") or "")
        elif preset_defaults is not None:
            proxy_url = str(preset_defaults.get("proxy_url") or "")
        else:
            proxy_url = self.cfg.browser_proxy_url

        prev_opts = (
            (existing.get("options") or {})
            if existing is not None
            else ((preset_defaults.get("options") or {}) if preset_defaults else {})
        )
        src_opts = raw.get("options") if isinstance(raw.get("options"), dict) else raw
        options = {
            "auto_solve_captcha": bool(
                src_opts.get("auto_solve_captcha", prev_opts.get("auto_solve_captcha", True))
            ),
            "auto_email_verify": bool(
                src_opts.get("auto_email_verify", prev_opts.get("auto_email_verify", True))
            ),
            "auto_submit_payment": bool(
                src_opts.get("auto_submit_payment", prev_opts.get("auto_submit_payment", True))
            ),
            "auto_start_trial": bool(
                src_opts.get("auto_start_trial", prev_opts.get("auto_start_trial", True))
            ),
        }

        if "schedule" in raw and raw["schedule"] is not None:
            schedule = normalize_schedule(
                raw["schedule"],
                existing=(existing.get("schedule") if existing else None),
            )
        elif existing is not None:
            schedule = normalize_schedule(None, existing=existing.get("schedule"))
        else:
            schedule = default_schedule()

        if "name" in raw and str(raw.get("name") or "").strip():
            name = str(raw["name"]).strip()
        elif existing is not None and str(existing.get("name") or "").strip():
            name = str(existing["name"]).strip()
        elif preset_defaults is not None and str(preset_defaults.get("name") or "").strip():
            name = str(preset_defaults["name"]).strip()
        else:
            name = f"{profile['account_name']} ({profile['home_region']})"

        return name[:100], profile, card_id, proxy_url, options, preset_id, schedule

    def _task_view(self, task: dict[str, Any]) -> dict[str, Any]:
        out = dict(task)
        cid = out.get("card_id") or ""
        out["card_summary"] = self.cards.get_public(cid) if cid else None
        out["profile"] = dict(task.get("profile") or {})
        out["options"] = dict(task.get("options") or {})
        out["schedule"] = dict(task.get("schedule") or default_schedule())
        out["stage_states"] = dict(task.get("stage_states") or {})
        out["completed_stages"] = list(task.get("completed_stages") or [])
        out["runs"] = [dict(r) for r in (task.get("runs") or [])]
        out["tags"] = normalize_tags(task.get("tags"))
        # The values the task list filters on, computed exactly as for the run history page.
        card = out["card_summary"] or {}
        facets = run_meta(task, card_brand=str(card.get("brand") or ""))
        out["facets"] = {k: facets[k] for k in ("email", "address", "country", "home_region", "proxy", "card_brand")}
        return out

    def list_tasks(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._tasks.values(), key=lambda t: t.get("created_at", ""), reverse=True)
            return [self._task_view(t) for t in ordered]

    def get_task(self, task_id: str) -> dict[str, Any]:
        with self._lock:
            t = self._tasks.get(task_id)
            if not t:
                raise NotFoundError(f"task not found: {task_id}")
            return self._task_view(t)

    def list_run_history(self) -> list[dict[str, Any]]:
        """Every known run across tasks, live and archived, as light summaries (newest first)."""
        with self._lock:
            live = [
                summarize_run(r, t)
                for t in self._tasks.values()
                for r in (t.get("runs") or [])
                if isinstance(r, dict) and r.get("run_id")
            ]
            return merge_history(live, self._run_archive)

    def get_task_run(self, task_id: str, run_id: str) -> dict[str, Any]:
        with self._lock:
            t = self._tasks.get(task_id)
            if not t:
                raise NotFoundError(f"task not found: {task_id}")
            for r in t.get("runs") or []:
                if isinstance(r, dict) and r.get("run_id") == run_id:
                    out = dict(r)
                    out["task_id"] = task_id
                    out["task_name"] = str(t.get("name") or "")
                    return out
            raise NotFoundError(f"run not found: {run_id}")

    def get_task_runs(self, task_id: str) -> list[dict[str, Any]]:
        with self._lock:
            t = self._tasks.get(task_id)
            if not t:
                raise NotFoundError(f"task not found: {task_id}")
            return [dict(r) for r in (t.get("runs") or [])]

    def create_task(self, payload: dict[str, Any]) -> dict[str, Any]:
        name, profile, card_id, proxy_url, options, preset_id, schedule = self._sanitize_task_payload(payload)
        now = _utc_iso()
        task = {
            "id": secrets.token_hex(6),
            "name": name,
            "tags": normalize_tags(payload.get("tags") if isinstance(payload, dict) else None),
            "preset_id": preset_id,
            "status": "draft",  # draft | queued | starting | running | paused | awaiting_human | completed | failed | stopped | error
            "detail": "Ready to start",
            "current_stage": "",
            "completed_stages": [],
            "stage_states": {},
            "blocker": None,
            "schedule": schedule,
            "runs": [],
            "last_run_id": "",
            "profile": profile,
            "card_id": card_id,
            "proxy_url": proxy_url,
            "options": options,
            "result_summary": "",
            "last_error": "",
            "last_email_check": None,
            "created_at": now,
            "updated_at": now,
            "started_at": None,
            "finished_at": None,
        }
        with self._lock:
            self._tasks[task["id"]] = task
            self._save_state()
            view = self._task_view(task)
        if isinstance(payload, dict) and payload.get("auto_save_resources", True) is not False:
            self._auto_save_profile_resources(profile)
        self._record_event("task_created", f"Created task: {name}", task["id"])
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def update_task(self, task_id: str, payload: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            existing = self._tasks.get(task_id)
            if not existing:
                raise NotFoundError(f"task not found: {task_id}")
            if existing.get("status") in ("starting", "running"):
                raise ConflictError("Task is currently running; stop it before editing")
            name, profile, card_id, proxy_url, options, preset_id, schedule = self._sanitize_task_payload(
                payload, existing=existing
            )
            existing["name"] = name
            if isinstance(payload, dict) and "tags" in payload:
                existing["tags"] = normalize_tags(payload.get("tags"))
            existing["preset_id"] = preset_id
            existing["profile"] = profile
            existing["card_id"] = card_id
            existing["proxy_url"] = proxy_url
            existing["options"] = options
            existing["schedule"] = schedule
            existing["updated_at"] = _utc_iso()
            self._save_state()
            view = self._task_view(existing)
        if isinstance(payload, dict) and payload.get("auto_save_resources", True) is not False:
            self._auto_save_profile_resources(profile)
        self._record_event("task_updated", f"Updated task: {name}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def update_task_schedule(self, task_id: str, schedule_payload: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                raise NotFoundError(f"task not found: {task_id}")
            sched = normalize_schedule(schedule_payload, existing=task.get("schedule"))
            task["schedule"] = sched
            task["updated_at"] = _utc_iso()
            if not sched.get("enabled") and task_id in self._queue:
                self._queue = [tid for tid in self._queue if tid != task_id]
                if task.get("status") == "queued":
                    task["status"] = "draft"
                    task["detail"] = "Schedule disabled"
            self._save_state()
            task_name = str(task.get("name") or task_id)
            view = self._task_view(task)
        self._record_event(
            "schedule_updated",
            f"Updated schedule for {task_name}: mode={sched['mode']} enabled={sched['enabled']}",
            task_id,
        )
        self.bus.publish("state", self.bootstrap_snapshot())
        return view

    def clone_task(self, task_id: str) -> dict[str, Any]:
        with self._lock:
            src = self._tasks.get(task_id)
            if not src:
                raise NotFoundError(f"task not found: {task_id}")
            payload = {
                "name": f"{src['name']} (Copy)",
                "tags": list(src.get("tags") or []),
                "preset_id": src.get("preset_id", ""),
                "profile": dict(src["profile"]),
                "card_id": src.get("card_id", ""),
                "proxy_url": src.get("proxy_url", ""),
                "options": dict(src.get("options") or {}),
                "schedule": default_schedule(),
            }
        return self.create_task(payload)

    def task_to_preset(
        self,
        task_id: str,
        *,
        name: str = "",
        description: str = "",
        extract_resources: bool = True,
    ) -> dict[str, Any]:
        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                raise NotFoundError(f"task not found: {task_id}")
            profile = dict(task.get("profile") or {})
            card_id = str(task.get("card_id") or "")
            proxy_url = str(task.get("proxy_url") or "")
            options = dict(task.get("options") or {})
            preset_name = (name or "").strip() or f"{task.get('name', 'Preset')} Preset"
            preset_desc = (description or "").strip()

        email_id = ""
        phone_id = ""
        address_id = ""
        if extract_resources:
            email_id, phone_id, address_id = self._auto_save_profile_resources(profile)

        return self.create_preset({
            "name": preset_name,
            "description": preset_desc,
            "profile": profile,
            "card_id": card_id,
            "address_id": address_id,
            "phone_id": phone_id,
            "email_id": email_id,
            "proxy_url": proxy_url,
            "options": options,
            "auto_save_resources": extract_resources,
        })

    def delete_task(self, task_id: str) -> None:
        with self._lock:
            t = self._tasks.get(task_id)
            if not t:
                raise NotFoundError(f"task not found: {task_id}")
            self._queue = [tid for tid in self._queue if tid != task_id]
            has_browser_sess = self._browser is not None and (
                task_id in self._browser_active_task_ids()
                or self._browser_session_snapshot(task_id).get("task_id") == task_id
            )
        if has_browser_sess and self._browser is not None:
            self._browser.stop(task_id=task_id)
        with self._lock:
            removed = self._tasks.pop(task_id, None)
            if removed:
                self._archive_runs_unlocked(removed, list(removed.get("runs") or []))
            self._save_state()
        self._record_event("task_deleted", f"Deleted task {task_id}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())

    # ------------------------------------------------------------ live execution & stage controls

    def focus_browser_session(self, task_id: str) -> dict[str, Any]:
        if not self._browser:
            raise ValidationError("Browser engine is not enabled")
        tid = (task_id or "").strip()
        if not tid:
            raise ValidationError("task_id is required")
        try:
            snap = self._browser.focus(tid)
        except KeyError:
            raise NotFoundError(f"browser session not found for task: {tid}") from None
        self.bus.publish("browser", snap)
        self.bus.publish("state", self.bootstrap_snapshot())
        return snap

    def start_task(
        self,
        task_id: str,
        *,
        start_stage: str = "",
        trigger: str = "manual",
    ) -> dict[str, Any]:
        if not self._browser:
            raise ValidationError("Browser engine is not enabled")
        stage_clean = canonical_stage(start_stage)
        if stage_clean and stage_clean not in VALID_STAGE_IDS:
            raise ValidationError(f"invalid start_stage: {stage_clean}")

        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                raise NotFoundError(f"task not found: {task_id}")
            busy_ids = self._browser_busy_task_ids()
            if task_id in busy_ids:
                raise ConflictError("This task is already active in a browser session")
            max_conc = self._browser_max_concurrent()
            if len(busy_ids) >= max_conc:
                raise ConflictError(
                    f"Maximum concurrent browser sessions ({max_conc}) reached; stop a session before starting a new task"
                )

            card_secret: dict[str, Any] | None = None
            cid = task.get("card_id") or ""
            if cid:
                card_secret = self.cards.get_secret(cid)
                if not card_secret:
                    raise ValidationError("Associated payment card no longer exists; please select another card")

            self._queue = [tid for tid in self._queue if tid != task_id]
            self._starting.add(task_id)

            now = _utc_iso()
            run_id = f"run-{datetime.now(timezone.utc).strftime('%Y%m%d-%H%M%S')}-{secrets.token_hex(3)}"
            effective_stage = stage_clean or "stage1_basic"

            run_record: dict[str, Any] = {
                "run_id": run_id,
                "task_id": task_id,
                "trigger": trigger or "manual",
                "start_stage": effective_stage,
                "status": "starting",
                "detail": "Starting browser session...",
                "current_stage": effective_stage,
                "completed_stages": [],
                "stage_states": {},
                "blocker": None,
                "logs": [],
                "screenshots": [],
                "result_summary": "",
                "error": "",
                "started_at": now,
                "finished_at": None,
                "meta": run_meta(task, card_brand=str(card_secret.get("brand") or "") if card_secret else ""),
            }
            runs = list(task.get("runs") or [])
            runs.insert(0, run_record)
            self._archive_runs_unlocked(task, runs[MAX_RUNS_PER_TASK:])
            task["runs"] = runs[:MAX_RUNS_PER_TASK]
            task["last_run_id"] = run_id

            task["status"] = "starting"
            task["detail"] = "Starting browser session..."
            task["current_stage"] = effective_stage
            task["completed_stages"] = []
            task["stage_states"] = {}
            task["blocker"] = None
            task["result_summary"] = ""
            task["last_error"] = ""
            task["started_at"] = now
            task["finished_at"] = None
            task["updated_at"] = now
            self._save_state()

            profile_copy = dict(task["profile"])
            opts_copy = dict(task.get("options") or {})
            proxy_url = str(task.get("proxy_url") or "")
            if proxy_url and not profile_copy.get("timezone_id") and self.proxy_pool is not None:
                cached_tz = self.proxy_pool.timezone_for_url(proxy_url)
                if cached_tz:
                    profile_copy["timezone_id"] = cached_tz
            task_name = str(task["name"])

        suffix = f" from {stage_clean}" if stage_clean else ""
        self._record_event("task_started", f"Started task ({trigger}): {task_name}{suffix}", task_id)
        try:
            self._browser.start(
                task_id,
                profile_copy,
                card=card_secret,
                options=opts_copy,
                proxy_url=proxy_url,
                start_stage=stage_clean,
                run_id=run_id,
            )
        except Exception as exc:
            self._fail_start(task_id, run_id, exc)
            if isinstance(exc, RuntimeError):
                raise ConflictError(str(exc)) from None
            raise
        finally:
            with self._lock:
                self._starting.discard(task_id)
        if cid:
            self.cards.mark_used(cid)
        self._emit_task_event(EV_STARTED, task_name, stage=effective_stage)
        snap = self.bootstrap_snapshot()
        self.bus.publish("state", snap)
        return self.get_task(task_id)

    def _fail_start(self, task_id: str, run_id: str, exc: Exception) -> None:
        """Roll a task back out of "starting" when its browser session never came up."""
        now = _utc_iso()
        message = f"Browser start failed: {exc}"
        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                return
            task["status"] = "error"
            task["detail"] = message
            task["last_error"] = str(exc)
            task["finished_at"] = now
            task["updated_at"] = now
            run = (task.get("runs") or [None])[0]
            if isinstance(run, dict) and run.get("run_id") == run_id:
                run["status"] = "error"
                run["detail"] = message
                run["error"] = str(exc)
                run["finished_at"] = now
            self._save_state()
        self._record_event("task_error", message, task_id, level="error")
        self._emit_task_event(EV_FAILED, str(task.get("name") or task_id), message)
        self.bus.publish("state", self.bootstrap_snapshot())

    def stop_task(self, task_id: str) -> dict[str, Any]:
        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                raise NotFoundError(f"task not found: {task_id}")
            self._queue = [tid for tid in self._queue if tid != task_id]

        if self._browser and (
            task_id in self._browser_active_task_ids()
            or self._browser_session_snapshot(task_id).get("task_id") == task_id
        ):
            self._browser.stop(task_id=task_id)

        stopped_name = ""
        with self._lock:
            task = self._tasks.get(task_id)
            if task and task["status"] not in ("completed", "failed"):
                if task["status"] != "stopped":
                    stopped_name = str(task.get("name") or task_id)
                now = _utc_iso()
                task["status"] = "stopped"
                task["detail"] = "Stopped manually"
                task["blocker"] = None
                task["finished_at"] = now
                task["updated_at"] = now
                if task.get("runs"):
                    run = task["runs"][0]
                    if isinstance(run, dict) and run.get("run_id") == task.get("last_run_id"):
                        run["status"] = "stopped"
                        run["detail"] = "Stopped manually"
                        run["blocker"] = None
                        run["finished_at"] = run.get("finished_at") or now
                self._save_state()

        self._record_event("task_stopped", f"Stopped task {task_id}", task_id)
        if stopped_name:
            self._emit_task_event(EV_STOPPED, stopped_name, "已手动停止")
        self.bus.publish("state", self.bootstrap_snapshot())
        self._maybe_dispatch_queue()
        return self.get_task(task_id)

    def _require_live_session(self, task_id: str, *, allow_terminal: bool = False) -> dict[str, Any]:
        if not self._browser:
            raise ValidationError("Browser engine is not enabled")
        with self._lock:
            if task_id not in self._tasks:
                raise NotFoundError(f"task not found: {task_id}")
        snap = self._browser_session_snapshot(task_id)
        snap_tid = str(snap.get("task_id") or "")
        snap_status = str(snap.get("status") or "")
        if allow_terminal:
            if snap_tid != task_id or snap_status in ("", "idle", "closed"):
                raise ConflictError("No live browser session exists for this task")
        else:
            if task_id not in self._browser_active_task_ids() and not (
                snap_tid == task_id and snap_status in ACTIVE_STATUSES
            ):
                raise ConflictError("This task does not have an active browser session")
        return snap

    def _sync_if_returned(self, bstate: Any, task_id: str) -> None:
        if isinstance(bstate, dict) and str(bstate.get("task_id") or "") == task_id:
            with self._lock:
                task = self._tasks.get(task_id)
                needs_sync = bool(
                    task
                    and (
                        task.get("status") != bstate.get("status")
                        or task.get("detail") != bstate.get("detail")
                        or task.get("current_stage") != bstate.get("current_stage")
                    )
                )
            if needs_sync:
                self.on_browser_state(bstate)

    def pause_task(self, task_id: str) -> dict[str, Any]:
        self._require_live_session(task_id, allow_terminal=False)
        bstate = self._browser.pause(task_id=task_id)
        self._sync_if_returned(bstate, task_id)
        self._record_event("task_paused", f"Paused task {task_id}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())
        return self.get_task(task_id)

    def resume_task(self, task_id: str, *, advance: bool = False) -> dict[str, Any]:
        self._require_live_session(task_id, allow_terminal=False)
        bstate = self._browser.resume(advance=bool(advance), task_id=task_id)
        self._sync_if_returned(bstate, task_id)
        mode = " (advance stage)" if advance else ""
        self._record_event("task_resumed", f"Resumed task {task_id}{mode}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())
        return self.get_task(task_id)

    def retry_task_stage(self, task_id: str, stage_id: str = "") -> dict[str, Any]:
        if not self._browser:
            raise ValidationError("Browser engine is not enabled")
        stage_clean = canonical_stage(stage_id)
        if stage_clean and stage_clean not in VALID_STAGE_IDS:
            raise ValidationError(f"invalid stage_id: {stage_clean}")
        with self._lock:
            if task_id not in self._tasks:
                raise NotFoundError(f"task not found: {task_id}")

        snap = self._browser_session_snapshot(task_id)
        snap_tid = str(snap.get("task_id") or "")
        snap_status = str(snap.get("status") or "")
        live_statuses = {"starting", "running", "paused", "awaiting_human", "completed", "failed", "error"}

        if snap_tid == task_id and snap_status in live_statuses:
            bstate = self._browser.retry_stage(stage_id=stage_clean, task_id=task_id)
            self._sync_if_returned(bstate, task_id)
            label = stage_clean or str(snap.get("current_stage") or "current stage")
            self._record_event("stage_retried", f"Retrying stage {label} for task {task_id}", task_id)
            self.bus.publish("state", self.bootstrap_snapshot())
            return self.get_task(task_id)

        if self._browser_has_capacity():
            return self.start_task(task_id, start_stage=stage_clean or "stage1_basic", trigger="retry")

        raise ConflictError(
            f"Maximum concurrent browser sessions ({self._browser_max_concurrent()}) reached; stop a session before retrying this task"
        )

    def skip_task_stage(self, task_id: str, stage_id: str = "") -> dict[str, Any]:
        stage_clean = canonical_stage(stage_id)
        if stage_clean and stage_clean not in VALID_STAGE_IDS:
            raise ValidationError(f"invalid stage_id: {stage_clean}")
        snap = self._require_live_session(task_id, allow_terminal=False)
        bstate = self._browser.skip_stage(stage_id=stage_clean, task_id=task_id)
        self._sync_if_returned(bstate, task_id)
        label = stage_clean or str(snap.get("current_stage") or "current stage")
        self._record_event("stage_skipped", f"Skipped stage {label} for task {task_id}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())
        return self.get_task(task_id)

    def capture_task_screenshot(
        self,
        task_id: str,
        label: str = "manual",
        caption: str = "Manual snapshot",
    ) -> dict[str, Any]:
        self._require_live_session(task_id, allow_terminal=True)
        meta = self._browser.take_milestone_screenshot(
            label=(label or "manual").strip() or "manual",
            caption=(caption or "Manual snapshot").strip() or "Manual snapshot",
            task_id=task_id,
        )
        if not meta:
            raise ConflictError("Unable to capture screenshot right now")
        with self._lock:
            task = self._tasks.get(task_id)
            if task and task.get("runs"):
                run = task["runs"][0]
                if isinstance(run, dict):
                    shots = list(run.get("screenshots") or [])
                    if not any(s.get("url") == meta.get("url") and s.get("filename") == meta.get("filename") for s in shots if isinstance(s, dict)):
                        shots.append(meta)
                        run["screenshots"] = shots
                        self._save_state()
        self._record_event("screenshot_captured", f"Captured screenshot ({label}) for task {task_id}", task_id)
        self.bus.publish("state", self.bootstrap_snapshot())
        return meta

    def open_task_link(self, task_id: str, url: str) -> dict[str, Any]:
        import ipaddress
        from urllib.parse import urlparse

        from .config import LOCAL_HOSTS
        from .targets import site_link_host

        cleaned = (url or "").strip()
        if not cleaned or any(ord(ch) <= 0x20 or ord(ch) == 0x7F for ch in cleaned):
            raise ValidationError("please provide a valid https verification link")
        parsed = urlparse(cleaned)
        host = (parsed.hostname or "").lower().strip("[]")
        if parsed.scheme != "https" or not host or parsed.username or parsed.password:
            raise ValidationError("verification link must be a valid https URL without credentials")
        if host in LOCAL_HOSTS:
            raise ValidationError("verification link cannot target loopback hosts")
        try:
            ip: ipaddress.IPv4Address | ipaddress.IPv6Address | None = ipaddress.ip_address(host)
        except ValueError:
            ip = None
        if ip is not None and (ip.is_loopback or ip.is_private or ip.is_link_local or ip.is_reserved or ip.is_multicast):
            raise ValidationError("verification link cannot target private or internal IPs")
        allowed_host = site_link_host()
        if allowed_host and host != allowed_host and not host.endswith("." + allowed_host):
            raise ValidationError(f"verification link host must belong to {allowed_host}")
        if not self._browser or self._browser_session_snapshot(task_id).get("task_id") != task_id:
            raise ConflictError("No live browser session exists for this task")
        self._browser.provide_verification_link(cleaned, task_id=task_id)
        self._record_event("verification_link_provided", f"Provided verification link for task {task_id}", task_id)
        return {"ok": True}

    def check_email_arrival(self, task_id: str) -> dict[str, Any]:
        if not self.mail_locator:
            raise ValidationError("Mailhub is not configured")
        with self._lock:
            task = self._tasks.get(task_id)
            if not task:
                raise NotFoundError(f"task not found: {task_id}")
            email = str((task.get("profile") or {}).get("email") or "").strip()
            if not email:
                raise ValidationError("Task has no email address configured")
        result = self.mail_locator.locate_verification_mail(email)
        with self._lock:
            if task_id in self._tasks:
                self._tasks[task_id]["last_email_check"] = result
                self._tasks[task_id]["updated_at"] = _utc_iso()
                self._save_state()
        self._record_event(
            "email_checked",
            f"Checked verification mail for {email}: {'found' if result.get('found') else 'not found yet'}",
            task_id,
        )
        self.bus.publish("state", self.bootstrap_snapshot())
        return result

    def _maybe_dispatch_queue(self) -> None:
        with self._lock:
            has_queued = bool(self._queue)
        if not has_queued or not self._browser or not self._browser_has_capacity():
            return
        # Starting a session from a session's own worker thread would join itself; hand off instead.
        owns_thread = getattr(self._browser, "owns_current_thread", None)
        if callable(owns_thread) and owns_thread():
            threading.Thread(
                target=self._dispatch_available_queued,
                name="queue-dispatch",
                daemon=True,
            ).start()
        else:
            self._dispatch_available_queued()

    def on_browser_state(self, bstate: dict[str, Any]) -> None:
        """Called by BrowserManager whenever live browser state changes."""
        tid = str(bstate.get("task_id") or "")
        if not tid:
            return
        run_id = str(bstate.get("run_id") or "")
        notify_event: tuple[str, str, str, str] | None = None
        is_terminal = False
        with self._lock:
            task = self._tasks.get(tid)
            if task:
                now = _utc_iso()
                prev_status = task.get("status")
                new_status = str(bstate.get("status") or prev_status)
                is_terminal = new_status in TERMINAL_STATUSES

                task["status"] = new_status
                task["detail"] = str(bstate.get("detail") or "")
                task["current_stage"] = str(bstate.get("current_stage") or "")
                task["completed_stages"] = list(bstate.get("completed_stages") or [])
                if "stage_states" in bstate and isinstance(bstate["stage_states"], dict):
                    task["stage_states"] = dict(bstate["stage_states"])
                if "blocker" in bstate:
                    blocker = bstate["blocker"]
                    task["blocker"] = dict(blocker) if isinstance(blocker, dict) else blocker
                if isinstance(bstate.get("network_errors"), list):
                    task["network_errors"] = list(bstate["network_errors"])[-25:]
                if bstate.get("result_summary"):
                    task["result_summary"] = str(bstate["result_summary"])
                if bstate.get("error"):
                    task["last_error"] = str(bstate["error"])
                task["updated_at"] = now
                if is_terminal:
                    if not task.get("finished_at"):
                        task["finished_at"] = now
                else:
                    task["finished_at"] = None

                # Update matching run history record
                runs = task.get("runs")
                if not isinstance(runs, list):
                    runs = []
                    task["runs"] = runs
                target_run_id = run_id or str(task.get("last_run_id") or "")
                matched_run: dict[str, Any] | None = None
                if target_run_id:
                    for r in runs:
                        if isinstance(r, dict) and r.get("run_id") == target_run_id:
                            matched_run = r
                            break
                if matched_run is None and runs and isinstance(runs[0], dict):
                    matched_run = runs[0]

                if matched_run is not None:
                    matched_run["status"] = new_status
                    matched_run["detail"] = str(bstate.get("detail") or "")
                    matched_run["current_stage"] = str(bstate.get("current_stage") or "")
                    matched_run["completed_stages"] = list(bstate.get("completed_stages") or [])
                    if "stage_states" in bstate and isinstance(bstate["stage_states"], dict):
                        matched_run["stage_states"] = dict(bstate["stage_states"])
                    if "blocker" in bstate:
                        blocker = bstate["blocker"]
                        matched_run["blocker"] = dict(blocker) if isinstance(blocker, dict) else blocker
                    if isinstance(bstate.get("network_errors"), list):
                        matched_run["network_errors"] = list(bstate["network_errors"])[-25:]
                    if isinstance(bstate.get("log"), list):
                        matched_run["logs"] = list(bstate["log"])[-MAX_RUN_LOGS:]
                    if isinstance(bstate.get("screenshots"), list):
                        matched_run["screenshots"] = list(bstate["screenshots"])
                    if bstate.get("result_summary"):
                        matched_run["result_summary"] = str(bstate["result_summary"])
                    if bstate.get("error"):
                        matched_run["error"] = str(bstate["error"])
                    if is_terminal:
                        matched_run["finished_at"] = matched_run.get("finished_at") or now
                    else:
                        matched_run["finished_at"] = None

                if prev_status != new_status and new_status in STATUS_EVENTS:
                    notify_event = (
                        STATUS_EVENTS[new_status],
                        str(task["name"]),
                        str(task.get("detail") or ""),
                        str(task.get("current_stage") or ""),
                    )
                self._save_state()

        self.bus.publish("browser", bstate)
        self.bus.publish("state", self.bootstrap_snapshot())
        if notify_event:
            self._emit_task_event(*notify_event)
        if is_terminal:
            self._maybe_dispatch_queue()
            self.cache_trimmer.schedule_when_idle()

    def purge_all(self, *, include_cards: bool = False, include_resources: bool = False) -> dict[str, Any]:
        if self._browser:
            self._browser.stop()
        with self._lock:
            self._queue.clear()
            self._tasks.clear()
            self._run_archive = []
            self._save_state()
            if include_cards:
                self.cards.purge_all()
            if include_resources:
                self.resources.purge_all()
        parts = ["all tasks"]
        if include_cards:
            parts.append("payment cards")
        if include_resources:
            parts.append("resource vaults")
        self._record_event("purged", "Purged " + ", ".join(parts))
        snap = self.bootstrap_snapshot()
        self.bus.publish("state", snap)
        return snap

    # ------------------------------------------------------------ snapshots

    def events(self) -> list[dict[str, Any]]:
        with self._lock:
            return list(self._events)

    def bootstrap_snapshot(self) -> dict[str, Any]:
        solver = (
            self.solver_settings.public_settings()
            if self.solver_settings
            else {"ready": False, "provider": "", "model": ""}
        )
        return {
            "stages": STAGE_META,
            "catalog": catalog_payload(),
            "proxies": self.list_proxies(),
            "cards": self.cards.list_cards(),
            "addresses": self.list_addresses(),
            "phones": self.list_phones(),
            "emails": self.list_emails(),
            "presets": self.list_presets(),
            "tasks": self.list_tasks(),
            "browser": self._browser.snapshot() if self._browser else None,
            "sessions": self._browser_sessions_snapshot(),
            "events": self.events()[:50],
            "proxy_pool": self.proxy_pool.snapshot() if self.proxy_pool else None,
            "notify": self.notify_hub.public_settings() if self.notify_hub else None,
            "solver": solver if self.solver_settings else None,
            "features": {
                "mailhub": self.cfg.mailhub_enabled,
                "captcha_solver": solver["ready"],
                "captcha_provider": solver["provider"] if solver["ready"] else "",
                "captcha_model": solver["model"] if solver["ready"] else "",
                "novnc": bool(self.cfg.novnc_url) or bool(getattr(self._browser, "display_pool", None)),
                "telegram": self.cfg.telegram_enabled
                or bool(self.notify_hub and self.notify_hub.channel_state("telegram") == "ok"),
                "bark": bool(self.notify_hub and self.notify_hub.channel_state("bark") == "ok"),
                "singbox": bool(self.proxy_pool and self.proxy_pool.runner and self.proxy_pool.runner.available),
                "default_proxy": self.cfg.browser_proxy_url,
                "scheduler": True,
                "max_concurrent_sessions": self._browser_max_concurrent(),
            },
        }

    # ------------------------------------------------------------ Telegram compat

    def telegram_status_text(self) -> str:
        tasks = self.list_tasks()
        br = self._browser.snapshot() if self._browser else {}
        lines = [
            f"Helper Panel · Tasks: {len(tasks)} · Presets: {len(self.list_presets())} · Cards: {len(self.cards.list_cards())}"
        ]
        if br.get("task_id"):
            lines.append(f"Active: {br.get('status')} / {br.get('current_stage')} — {br.get('detail')}")
        else:
            lines.append("No active browser task.")
        if self.cfg.public_url:
            lines.append(f"Panel: {self.cfg.public_url}")
        return "\n".join(lines)

    def telegram_resume_text(self) -> str:
        if self._browser and self._browser.active:
            tid = self._browser.active_task_id
            if tid:
                self.resume_task(tid)
                return f"Resumed active task {tid}."
        return "Use the web panel to manage or resume tasks."

    def telegram_pause_text(self) -> str:
        if self._browser and self._browser.active:
            tid = self._browser.active_task_id
            if tid:
                self.pause_task(tid)
                return f"Paused active task {tid}."
            self._browser.stop()
            return "Stopped active browser session."
        return "No active browser task."

    def telegram_purge_text(self) -> str:
        self.purge_all(include_cards=False)
        return "Purged all task data."
