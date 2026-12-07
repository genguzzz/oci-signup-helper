"""Full-chain browser engine using native Patchright / Playwright Locator & Driver APIs.

Stages automated end-to-end:
  1. stage1_basic   - Country, First Name, Last Name, Email (trap inputs verified empty)
  2. stage1_captcha - hCaptcha via Vision API solver (or pause for human via noVNC) + Verify my email
  3. stage1_email   - Wait for verification link via mailhub (or manual link) + open it
  4. stage2_account - Password, Account Type, Account Name, Home Region, Ack + Continue
  5. stage2_address - Street 1/2, City, State/Province, Postal Code, County, Phone + Continue
  6. stage3_payment - CyberSource Credit Card iframe (Visa / Mastercard / Amex / Discover) + close success modal
  7. stage3_submit  - Agreement checkbox + #startMyTrialBtn + capture outcome

Sensitive values (passwords, card numbers, CVV, verification-link query strings) are never logged.
"""

from __future__ import annotations

import logging
import os
import re
import secrets
import threading
import time
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable
from urllib.parse import urlparse

from . import captcha_solver as cs
from .stage_state import SESSION_END_STATUSES, settle_stage_states
from .catalog import CARD_BRANDS, country_defaults, region_search_query
from .cloakbrowser_kernel import cloakbrowser_launch_options, ensure_cloakbrowser_binary
from .display_pool import DisplayPool, VirtualDisplay
from .human_input import HumanInput, jitter_ms
from .mcp_captcha import BrowserCommandQueue
from .net_errors import parse_network_error, should_inspect_response
from .targets import site_agreement_label, site_done_host, site_page_url, site_payment_host, site_welcome_marker

log = logging.getLogger("backend.browser")

def _probe_exit_ip(proxy_url: str, timeout: int = 4) -> dict[str, Any]:
    from .proxy_pool import probe_proxy

    return probe_proxy(proxy_url, timeout=timeout)


_VALID_TZ_RE = re.compile(r"^[A-Za-z_]+(?:/[A-Za-z0-9_+-]+)+$")
_PROXY_TZ_TTL_SECONDS = 600.0
_PROXY_TZ_LOCK = threading.Lock()
_PROXY_TZ_CACHE: dict[str, tuple[float, str]] = {}

TRAP_FIELD_MARKER = "_signup_"
# Each attempt clicks the checkbox afresh; a board hCaptcha closed after misses costs one attempt.
CAPTCHA_ATTEMPTS = 3

# The site styles its react-select widgets with emotion, so class names such as ``css-yk16xz``
# change with every site deploy and the focused option gets a different class from the others.
# Select by react-select's stable ids and class suffixes instead.
SEL_COUNTRY_INPUT = "input[id^='react-select-'][id$='-input'][aria-describedby='country-info-msg']"
SEL_COUNTRY_CONTROL = f"[class*='-control']:has({SEL_COUNTRY_INPUT})"
SEL_COUNTRY_VALUE = f"{SEL_COUNTRY_CONTROL} [class*='-singleValue']"
SEL_REACT_SELECT_OPTION = "[id^='react-select-'][id*='-option-']"
SEL_FIRST_NAME = "#firstName"
SEL_LAST_NAME = "#lastName"
SEL_ALTERNATE_NAME = "#alternateName"
SEL_DEPARTMENT_NAME = "input[name='departmentName']"
SEL_JOB_TITLE = "input[name='jobTitle']"
DEFAULT_DEPARTMENT_NAME = "IT Department"
DEFAULT_JOB_TITLE = "Backend Engineer"
SEL_EMAIL = "#email"
# The form's own heading; plain text with no links, in every page language.
SEL_FORM_HEADING = "form:has(#firstName) h2"
SEL_VERIFY_BUTTON = "#verifyMyEmail"

CAPTCHA_SELECTOR = (
    "[class*='h-captcha' i], [id*='h-captcha' i], "
    "[class*='hcaptcha' i], [id*='hcaptcha' i], "
    "iframe[src*='hcaptcha' i], iframe[title*='hCaptcha' i], "
    "[class*='recaptcha' i], iframe[src*='recaptcha' i], "
    "[class*='arkose' i], iframe[src*='arkose' i]"
)
EMAIL_RE = re.compile(r"^[^@\s]+@[^@\s]+\.[^@\s]+$")

STAGES: tuple[str, ...] = (
    "stage1_basic",
    "stage1_captcha",
    "stage1_email",
    "stage2_account",
    "stage2_address",
    "stage3_payment",
    "stage3_submit",
)

ACTIVE_STATUSES = ("starting", "running", "awaiting_human", "paused")
CHECKBOX_WAIT_SECONDS = 20.0
# The payment dialog loads the payment-host iframe and then the card processor; over a slow
# exit that alone took longer than 30 s in a live run, so wait longer and re-open once.
PAYMENT_MODAL_WAIT_SECONDS = 90.0
PAYMENT_MODAL_REOPEN_SECONDS = 25.0
PAYMENT_MODAL_PROGRESS_SECONDS = 15.0
PAYMENT_ATTEMPT_LIMIT_MARKERS = ("maximum number of attempts", "uco_maximum_tries")
PAYMENT_ATTEMPT_LIMIT_REASON = 'Payment attempt limit reached ("You have reached the maximum number of attempts")'
PAYMENT_ATTEMPT_LIMIT_HINT = (
    "The site has locked payment verification for this signup after too many tries. Retrying makes it worse: "
    "stop this task, then contact the site's support or start again later with a different email, card and exit IP."
)
STOP_JOIN_SECONDS = 8.0
FORCED_STOP_JOIN_SECONDS = 10.0


def _validate_debug_goto_url(raw_url: str) -> str:
    """Validate a debug `goto` target URL to prevent SSRF to internal/metadata services."""
    import ipaddress
    import socket

    url = (raw_url or "").strip()
    if not url or any(ord(ch) <= 0x20 or ord(ch) == 0x7F for ch in url):
        raise ValueError("url must not contain whitespace or control characters")
    parsed = urlparse(url)
    host = (parsed.hostname or "").lower().strip("[]").rstrip(".")
    if parsed.scheme not in ("http", "https") or not host:
        raise ValueError("url must start with http:// or https://")
    if parsed.username or parsed.password:
        raise ValueError("url must not contain embedded credentials")
    if (
        host in ("localhost", "127.0.0.1", "::1", "0.0.0.0", "host.docker.internal", "gateway.docker.internal", "metadata.google.internal")  # noqa: S104  # nosec B104
        or host.endswith(".localhost")
        or host.endswith(".local")
        or host.endswith(".internal")
    ):
        raise ValueError("debug goto cannot target local or metadata hosts")

    # Check canonical IP literal AND legacy non-canonical IPv4 forms (e.g. 127.1, 2130706433, 0x7f000001)
    ip = None
    try:
        ip = ipaddress.ip_address(host)
    except ValueError:
        try:
            ip = ipaddress.IPv4Address(socket.inet_aton(host))
        except OSError:
            ip = None

    if ip is not None:
        if getattr(ip, "ipv4_mapped", None) is not None:
            ip = ip.ipv4_mapped
        if not ip.is_global:
            raise ValueError("debug goto cannot target private or internal IPs")
        return url

    # Reject single-label internal/Docker service hostnames (e.g. "mailhub")
    if "." not in host:
        raise ValueError("debug goto requires a fully qualified public hostname")

    # Resolve DNS and verify resolved addresses are not loopback/RFC1918/link-local/metadata
    # (Allow 198.18.0.0/15 RFC2544 fake-IP pools used by transparent proxy TUNs such as Surge/Clash.)
    fake_ip_net = ipaddress.ip_network("198.18.0.0/15")
    try:
        infos = socket.getaddrinfo(host, parsed.port or (443 if parsed.scheme == "https" else 80), type=socket.SOCK_STREAM)
    except OSError:
        infos = []
    for info in infos:
        addr = str(info[4][0]).split("%", 1)[0]
        try:
            rip = ipaddress.ip_address(addr)
        except ValueError:
            continue
        if getattr(rip, "ipv4_mapped", None) is not None:
            rip = rip.ipv4_mapped
        if isinstance(rip, ipaddress.IPv4Address) and rip in fake_ip_net:
            continue
        if not rip.is_global:
            raise ValueError("debug goto resolved to a non-public IP address")
    return url
MAX_LOG_ENTRIES = 150

# Shared mutex so concurrent FormSessions serialize access to the shared captcha bridge.
_CAPTCHA_SOLVER_LOCK = threading.Lock()

PAYMENT_NET_ERROR_MARKERS = (
    "err_connection",
    "err_proxy",
    "err_timed_out",
    "err_tunnel_connection_failed",
    "err_name_not_resolved",
    "this site can't be reached",
    "this site can’t be reached",
    "unable to connect",
    "proxy server is refusing connections",
)
PAYMENT_DECLINE_MARKERS = (
    "declined",
    "invalid",
    "error",
    "unable",
    "refused",
    "rejected",
)
SITE_ERROR_PATTERNS = (
    "the number of requests has been exceeded",
    "too many requests",
    "session has expired",
    "link has expired",
    "verification link is invalid",
    "cannot be processed at this time",
)
CREDIT_CARD_BUTTON_SELECTORS = (
    "#ps-cc-button",
    "button:has-text('Credit Card')",
    "[role='button']:has-text('Credit Card')",
)


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _safe_url(url: str) -> str:
    """Return scheme + host + path only (strips query string and fragment)."""
    raw = (url or "").strip()
    if not raw:
        return ""
    parsed = urlparse(raw)
    if parsed.scheme and parsed.netloc:
        return f"{parsed.scheme}://{parsed.netloc}{parsed.path}"
    if parsed.scheme:
        return f"{parsed.scheme}:{parsed.path}"
    return parsed.path


def _safe_label(label: str) -> str:
    cleaned = re.sub(r"[^a-zA-Z0-9_-]+", "_", (label or "").strip().lower()).strip("_-")
    return (cleaned or "shot")[:40]


def _default_run_id() -> str:
    ts = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    return f"{ts}-{secrets.token_hex(3)}"


def _sanitize_run_id(run_id: str) -> str:
    cleaned = re.sub(r"[^a-zA-Z0-9_-]+", "-", (run_id or "").strip()).strip("-")
    return cleaned[:64] if cleaned else _default_run_id()


def _make_initial_stage_states() -> dict[str, dict[str, Any]]:
    return {
        stage_id: {
            "id": stage_id,
            "status": "pending",
            "attempts": 0,
            "started_at": None,
            "finished_at": None,
            "duration_ms": None,
            "detail": "",
            "blocker": None,
            "last_error": "",
            "screenshot_ids": [],
            "output": {},
        }
        for stage_id in STAGES
    }


class _SessionStopped(Exception):
    """Internal control-flow signal when operator stops the browser session."""


class _StageInterrupted(Exception):
    """Internal control-flow signal when operator pauses the active stage."""

    def __init__(self, reason: str = "Paused by operator") -> None:
        super().__init__(reason)
        self.reason = reason


class _StageBlocked(Exception):
    """Internal control-flow signal when a stage requires operator intervention."""

    def __init__(self, reason: str, hint: str = "") -> None:
        super().__init__(reason)
        self.reason = reason
        self.hint = hint


class _StageRedirect(Exception):
    """Internal control-flow signal when operator triggers retry/skip mid-stage."""

    def __init__(self, action: str, target_stage: str = "") -> None:
        super().__init__(f"{action}:{target_stage}")
        self.action = action
        self.target_stage = target_stage


@dataclass
class BrowserState:
    """Observable state of the live browser session."""

    task_id: str = ""
    run_id: str = ""
    status: str = "idle"  # idle | starting | running | paused | awaiting_human | completed | failed | stopped | error | closed
    detail: str = ""
    current_stage: str = ""
    completed_stages: list[str] = field(default_factory=list)
    stage_states: dict[str, dict[str, Any]] = field(default_factory=_make_initial_stage_states)
    blocker: dict[str, Any] | None = None
    network_errors: list[dict[str, Any]] = field(default_factory=list)
    screenshots: list[dict[str, Any]] = field(default_factory=list)
    log: list[dict[str, str]] = field(default_factory=list)
    updated_at: str = field(default_factory=_utc_iso)
    novnc_url: str = ""
    display: str = ""
    proxy_url: str = ""
    filled_fields: list[str] = field(default_factory=list)
    captcha_present: bool = False
    captcha_solved: bool = False
    result_summary: str = ""
    error: str = ""
    has_screenshot: bool = False

    def to_dict(self) -> dict[str, Any]:
        stage_states_copy: dict[str, dict[str, Any]] = {}
        for sid, st in self.stage_states.items():
            stage_states_copy[sid] = {
                **st,
                "blocker": dict(st["blocker"]) if isinstance(st.get("blocker"), dict) else None,
                "screenshot_ids": list(st.get("screenshot_ids") or []),
                "output": dict(st.get("output") or {}),
            }
        return {
            "task_id": self.task_id,
            "run_id": self.run_id,
            "status": self.status,
            "detail": self.detail,
            "current_stage": self.current_stage,
            "completed_stages": list(self.completed_stages),
            "stage_states": stage_states_copy,
            "blocker": dict(self.blocker) if isinstance(self.blocker, dict) else None,
            "network_errors": [dict(e) for e in self.network_errors[-25:]],
            "screenshots": [dict(s) for s in self.screenshots],
            "log": [dict(entry) for entry in self.log[-MAX_LOG_ENTRIES:]],
            "updated_at": self.updated_at,
            "novnc_url": self.novnc_url,
            "display": self.display,
            "proxy_url": self.proxy_url,
            "filled_fields": list(self.filled_fields),
            "captcha_present": self.captcha_present,
            "captcha_solved": self.captcha_solved,
            "result_summary": self.result_summary,
            "error": self.error,
            "has_screenshot": self.has_screenshot,
        }


def _load_playwright() -> Any:
    try:
        from patchright.sync_api import sync_playwright

        return sync_playwright
    except ImportError:
        from playwright.sync_api import sync_playwright

        return sync_playwright


class FormSession:
    """Drives a real Patchright / Playwright Chromium instance through all 7 stages."""

    def __init__(
        self,
        task_id: str,
        profile: dict[str, Any],
        *,
        card: dict[str, Any] | None = None,
        options: dict[str, Any] | None = None,
        proxy_url: str = "",
        novnc_url: str = "",
        display: str = ":99",
        headless: bool = False,
        browser_kernel: str = "cloakbrowser",
        data_dir: Path | None = None,
        screenshot_path: Path | None = None,
        screenshots_dir: Path | None = None,
        start_stage: str = "",
        run_id: str = "",
        on_event: Callable[[str, str], None] | None = None,
        on_state: Callable[[dict[str, Any]], None] | None = None,
        bridge: Any = None,
        solver: Any = None,
        mail: Any = None,
        keep_alive_seconds: int = 900,
        playwright_factory: Callable[[], Any] | None = None,
        wait_scale: float = 1.0,
        display_pool: DisplayPool | None = None,
        operator_idle_seconds: int = 1800,
    ) -> None:
        cleaned_start = (start_stage or "").strip()
        if cleaned_start and cleaned_start not in STAGES:
            raise ValueError(f"Unknown start stage: {cleaned_start}")

        self.task_id = task_id
        self.run_id = _sanitize_run_id(run_id)
        self.start_stage = cleaned_start or STAGES[0]
        self.profile = dict(profile or {})
        self.card = dict(card) if card else None
        self.options = dict(options or {})
        self.proxy_url = proxy_url
        self.novnc_url = novnc_url
        self.display = display
        self.headless = headless
        self.browser_kernel = (browser_kernel or "cloakbrowser").strip().lower()
        self.data_dir = data_dir
        self.screenshots_dir = screenshots_dir
        self.screenshot_path = screenshot_path or (
            (screenshots_dir / f"{task_id}.png") if screenshots_dir else None
        )
        self.on_event = on_event
        self.on_state = on_state
        self._bridge = bridge
        self._solver = solver
        self._mail = mail
        self.keep_alive_seconds = max(0, int(keep_alive_seconds))
        self._playwright_factory = playwright_factory or _load_playwright
        self._wait_scale = max(0.0, float(wait_scale))
        self._display_pool = display_pool if not headless else None
        self._display_handle: VirtualDisplay | None = None
        self.operator_idle_seconds = max(0, int(operator_idle_seconds))
        self._last_operator_at = time.monotonic()
        self._idle_released = False

        stage_states = _make_initial_stage_states()
        start_idx = STAGES.index(self.start_stage)
        for prior in STAGES[:start_idx]:
            stage_states[prior]["status"] = "skipped"
            stage_states[prior]["detail"] = f"Skipped (started at {self.start_stage})"

        self.state = BrowserState(
            task_id=task_id,
            run_id=self.run_id,
            current_stage=self.start_stage,
            stage_states=stage_states,
            novnc_url=novnc_url,
            display=display,
            proxy_url=proxy_url,
        )
        self._commands = BrowserCommandQueue()
        self._stop_event = threading.Event()
        self._pause_event = threading.Event()
        self._control_event = threading.Event()
        self._manual_link_event = threading.Event()
        self._manual_link: str = ""
        self._pending_action: tuple[str, Any] | None = None
        self._explicitly_skipped: set[str] = set()
        self._shot_seq: int = 0
        self._lock = threading.RLock()
        self._thread: threading.Thread | None = None
        self._page: Any = None
        self._browser: Any = None
        self._verify_ts_ms: int = 0
        self._verification_link: str = ""
        self._net_err_dedup: dict[tuple[str, str, str], float] = {}
        self._human = HumanInput(
            wait_scale=self._wait_scale,
            sleep_fn=self._sleep_exact,
            check_control=self._check_control,
        )

    # -------------------------------------------------------------- properties

    @property
    def active(self) -> bool:
        with self._lock:
            return self.state.status in ACTIVE_STATUSES

    @property
    def active_task_id(self) -> str:
        with self._lock:
            return self.task_id if self.state.status in ACTIVE_STATUSES else ""

    @property
    def is_alive(self) -> bool:
        t = self._thread
        return bool(t is not None and t.is_alive())

    @property
    def stop_requested(self) -> bool:
        return self._stop_event.is_set()

    @property
    def vnc_socket(self) -> Path | None:
        disp = self._display_handle
        return disp.vnc_socket if disp is not None else None

    def note_operator_activity(self) -> None:
        self._last_operator_at = time.monotonic()

    def note_vnc_input(self) -> None:
        disp = self._display_handle
        if disp is not None:
            disp.note_input()

    def _operator_idle_seconds(self) -> float:
        last = self._last_operator_at
        disp = self._display_handle
        if disp is not None:
            last = max(last, disp.last_input_at)
        return time.monotonic() - last

    @property
    def worker_thread(self) -> threading.Thread | None:
        return self._thread

    # ------------------------------------------------------------------- state

    def _notify_state(self) -> None:
        if self.on_state:
            try:
                self.on_state(self.snapshot())
            except Exception:
                log.debug("on_state callback failed", exc_info=True)

    def _emit(
        self,
        level: str,
        message: str,
        *,
        stage: str | None = None,
        screenshot_id: str = "",
    ) -> None:
        lvl = level if level in ("info", "warn", "error", "success") else "info"
        with self._lock:
            stage_id = stage if stage is not None else self.state.current_stage
            entry = {
                "at": _utc_iso(),
                "level": lvl,
                "stage": stage_id,
                "message": message,
                "screenshot_id": screenshot_id,
            }
            self.state.log.append(entry)
            self.state.log = self.state.log[-MAX_LOG_ENTRIES:]
            self.state.updated_at = entry["at"]
        log.info("[%s][%s] %s", self.task_id[:6], stage_id or "-", message)
        if self.on_event:
            try:
                self.on_event(lvl, message)
            except Exception:
                log.debug("on_event callback failed", exc_info=True)
        self._notify_state()

    def _set(self, **kw: Any) -> None:
        with self._lock:
            for k, v in kw.items():
                setattr(self.state, k, v)
            self.state.updated_at = _utc_iso()
            self._settle_open_stages()
        self._notify_state()

    def _settle_open_stages(self) -> None:
        """Once the session has ended, close any stage still marked running (caller holds the lock)."""
        if self.state.status not in SESSION_END_STATUSES:
            return
        settle_stage_states(self.state.stage_states, self.state.status, self.state.updated_at)

    def _begin_stage(self, stage_id: str, started_iso: str) -> None:
        with self._lock:
            st = self.state.stage_states[stage_id]
            st["status"] = "running"
            st["attempts"] = int(st.get("attempts", 0)) + 1
            st["started_at"] = started_iso
            st["finished_at"] = None
            st["duration_ms"] = None
            st["blocker"] = None
            st["last_error"] = ""
            self.state.current_stage = stage_id
            self.state.status = "running"
            self.state.blocker = None
            self.state.error = ""
            self.state.updated_at = started_iso
            attempt_no = st["attempts"]
        self._emit("info", f"Starting stage '{stage_id}' (attempt {attempt_no})", stage=stage_id)

    def _finish_stage_completed(self, stage_id: str, duration_ms: int, detail: str = "") -> None:
        now = _utc_iso()
        with self._lock:
            st = self.state.stage_states[stage_id]
            st["status"] = "completed"
            st["finished_at"] = now
            st["duration_ms"] = duration_ms
            st["blocker"] = None
            if detail:
                st["detail"] = detail
            elif not st["detail"]:
                st["detail"] = "Completed"
            if stage_id not in self.state.completed_stages:
                self.state.completed_stages.append(stage_id)
            self.state.blocker = None
            self.state.updated_at = now
        self._emit("success", f"Completed stage '{stage_id}' in {duration_ms}ms", stage=stage_id)

    def _mark_stage_skipped(self, stage_id: str, detail: str = "Skipped by operator") -> None:
        now = _utc_iso()
        with self._lock:
            st = self.state.stage_states[stage_id]
            st["status"] = "skipped"
            st["finished_at"] = now
            st["blocker"] = None
            st["detail"] = detail
            if self.state.blocker and self.state.blocker.get("stage") == stage_id:
                self.state.blocker = None
            self.state.updated_at = now
        self._emit("info", f"Skipped stage '{stage_id}': {detail}", stage=stage_id)

    def _mark_stage_paused(self, stage_id: str, duration_ms: int, blocker: dict[str, Any]) -> None:
        now = _utc_iso()
        with self._lock:
            st = self.state.stage_states[stage_id]
            st["status"] = "paused"
            st["finished_at"] = now
            st["duration_ms"] = duration_ms
            st["detail"] = blocker["reason"]
            st["blocker"] = dict(blocker)
            self.state.status = "paused"
            self.state.detail = blocker["reason"]
            self.state.blocker = dict(blocker)
            self.state.updated_at = now
        self._notify_state()

    def _mark_stage_blocked(
        self,
        stage_id: str,
        duration_ms: int,
        blocker: dict[str, Any],
        *,
        is_error: bool = False,
        error_text: str = "",
        session_status: str = "awaiting_human",
    ) -> None:
        now = _utc_iso()
        with self._lock:
            st = self.state.stage_states[stage_id]
            st["status"] = "failed" if is_error else "awaiting_human"
            st["finished_at"] = now
            st["duration_ms"] = duration_ms
            st["detail"] = blocker["reason"]
            st["blocker"] = dict(blocker)
            if error_text:
                st["last_error"] = error_text
            self.state.status = session_status
            self.state.detail = blocker["reason"]
            self.state.blocker = dict(blocker)
            if error_text:
                self.state.error = error_text
            self.state.updated_at = now
        self._notify_state()

    def snapshot(self) -> dict[str, Any]:
        with self._lock:
            return self.state.to_dict()

    # ------------------------------------------------------- external commands

    def start(self) -> dict[str, Any]:
        with self._lock:
            if self._thread and self._thread.is_alive():
                return self.snapshot()
            self._stop_event.clear()
            self._pause_event.clear()
            self._control_event.clear()
            self._pending_action = None
            self.state.status = "starting"
            self.state.detail = "Launching browser session"
            self.state.updated_at = _utc_iso()
            self._thread = threading.Thread(
                target=self._run,
                name=f"selfhost-browser-{self.task_id[:6]}",
                daemon=True,
            )
            self._thread.start()
        return self.snapshot()

    def pause(self) -> dict[str, Any]:
        self.note_operator_activity()
        with self._lock:
            if self.state.status in ("paused", "awaiting_human", "stopped", "completed", "failed", "closed"):
                return self.snapshot()
            self._pause_event.set()
            self._control_event.set()
        self._emit("info", "Operator requested pause")
        return self.snapshot()

    def resume(self, advance: bool = False) -> dict[str, Any]:
        self.note_operator_activity()
        with self._lock:
            self._pause_event.clear()
            self._pending_action = ("resume", bool(advance))
            self._control_event.set()
        action_desc = "advance to next stage" if advance else "retry/continue current stage"
        self._emit("info", f"Operator requested resume ({action_desc})")
        return self.snapshot()

    def retry_stage(self, stage_id: str = "") -> dict[str, Any]:
        self.note_operator_activity()
        with self._lock:
            target = (stage_id or "").strip() or self.state.current_stage or STAGES[0]
            if target not in STAGES:
                raise ValueError(f"Unknown stage: {target}")
            self._pause_event.clear()
            self._explicitly_skipped.discard(target)
            self._pending_action = ("retry", target)
            self._control_event.set()
        self._emit("info", f"Operator requested retry of stage '{target}'")
        return self.snapshot()

    def skip_stage(self, stage_id: str = "") -> dict[str, Any]:
        self.note_operator_activity()
        with self._lock:
            target = (stage_id or "").strip() or self.state.current_stage or STAGES[0]
            if target not in STAGES:
                raise ValueError(f"Unknown stage: {target}")
            self._pause_event.clear()
            self._pending_action = ("skip", target)
            self._control_event.set()
        self._emit("info", f"Operator requested skip of stage '{target}'")
        return self.snapshot()

    def stop(self) -> dict[str, Any]:
        """Stop the session and make sure its browser and display are gone.

        <p>The worker thread normally exits within a few seconds. If it is stuck in a
        long browser call, the session's display is torn down: Chromium exits with its
        X server, the pending call fails and the thread unwinds. A thread that is still
        alive keeps counting against the concurrency limit (see BrowserManager).</p>
        """
        self._stop_event.set()
        self._pause_event.clear()
        self._manual_link_event.set()
        self._control_event.set()
        t = self._thread
        if t and t.is_alive() and t is not threading.current_thread():
            t.join(timeout=STOP_JOIN_SECONDS * self._join_scale())
            if t.is_alive():
                log.warning("session %s did not stop in time; killing its browser", self.task_id[:6])
                self._force_release()
                t.join(timeout=FORCED_STOP_JOIN_SECONDS * self._join_scale())
        with self._lock:
            if self.state.status not in ("completed", "failed", "stopped", "error"):
                self.state.status = "stopped"
                self.state.detail = "Stopped by operator"
            self.state.updated_at = _utc_iso()
            self._settle_open_stages()
        self._notify_state()
        return self.snapshot()

    def _join_scale(self) -> float:
        return 1.0 if self._wait_scale >= 1.0 else max(0.05, self._wait_scale)

    def _force_release(self) -> None:
        """Tear down this session's display from outside its thread; Chromium exits with it."""
        disp = self._display_handle
        if disp is not None and self._display_pool is not None:
            self._display_pool.release(self.task_id, expected=disp)

    def close(self) -> dict[str, Any]:
        """Alias for stop() retained for backwards compatibility."""
        return self.stop()

    def provide_verification_link(self, url: str) -> bool:
        self.note_operator_activity()
        cleaned = (url or "").strip()
        if not cleaned:
            return False
        auto_wake = False
        with self._lock:
            self._manual_link = cleaned
            self._manual_link_event.set()
            if self.state.current_stage == "stage1_email" and self.state.status in ("awaiting_human", "paused"):
                self._pending_action = ("resume", False)
                self._control_event.set()
                auto_wake = True
        safe = _safe_url(cleaned) or "<url>"
        self._emit(
            "info",
            f"Received manual verification link ({safe})" + ("; auto-resuming stage1_email" if auto_wake else ""),
            stage="stage1_email",
        )
        return True

    def take_milestone_screenshot(self, label: str = "manual", caption: str = "") -> dict[str, Any] | None:
        """Capture and persist a milestone screenshot from outside the browser thread."""
        t = self._thread
        if t is threading.current_thread():
            return self._capture_milestone(label, caption=caption)
        if not (t and t.is_alive()):
            return None
        try:
            meta = self._commands.call(
                lambda: self._capture_milestone(label, caption=caption),
                timeout=15.0,
            )
            if meta:
                self._emit(
                    "info",
                    f"Captured milestone screenshot '{meta['id']}' ({label})",
                    stage=meta["stage"],
                    screenshot_id=meta["id"],
                )
            return meta
        except Exception as exc:
            log.debug("take_milestone_screenshot failed: %s", exc)
            return None

    def capture_screenshot(self, timeout: float = 12.0) -> bytes | None:
        """Capture current browser PNG safely on the browser thread, falling back to last saved file."""
        t = self._thread
        if t and t.is_alive():
            try:
                data = self._commands.call(self._take_screenshot_on_thread, timeout=timeout)
                if data:
                    return data
            except Exception:
                pass
        if self.screenshot_path and self.screenshot_path.is_file():
            try:
                return self.screenshot_path.read_bytes()
            except OSError:
                pass
        return None

    def screenshot_bytes(self, task_id: str = "") -> bytes | None:
        if task_id and task_id != self.task_id:
            return None
        return self.capture_screenshot()

    def _bring_to_front_on_thread(self) -> bool:
        if self._page is None:
            return False
        try:
            self._page.bring_to_front()
            return True
        except Exception as exc:
            log.debug("bring_to_front failed: %s", exc)
            return False

    def bring_to_front(self) -> bool:
        """Bring this session's browser window/page to the front via native Playwright API."""
        t = self._thread
        if t is threading.current_thread():
            return self._bring_to_front_on_thread()
        if not (t and t.is_alive()):
            return False
        try:
            return bool(self._commands.call(self._bring_to_front_on_thread, timeout=5.0))
        except Exception as exc:
            log.debug("bring_to_front command failed: %s", exc)
            return False

    # ------------------------------------------------- online live debugging

    def _set_stage_output(self, stage_id: str, output: dict[str, Any]) -> None:
        with self._lock:
            st = self.state.stage_states.get(stage_id)
            if st is not None:
                merged = dict(st.get("output") or {})
                merged.update(output)
                st["output"] = merged
                self.state.updated_at = _utc_iso()
        self._notify_state()

    def _get_stage_output(self, stage_id: str) -> dict[str, Any]:
        with self._lock:
            st = self.state.stage_states.get(stage_id)
            return dict(st.get("output") or {}) if st else {}

    def _inspect_live_on_thread(self) -> dict[str, Any]:
        page = self._page
        snap = self.snapshot()
        stage_outputs = {
            sid: dict(st.get("output") or {})
            for sid, st in (snap.get("stage_states") or {}).items()
            if st.get("output")
        }
        if page is None:
            return {
                "task_id": self.task_id,
                "run_id": self.run_id,
                "status": snap.get("status"),
                "current_stage": snap.get("current_stage"),
                "proxy_url": self.proxy_url,
                "page_open": False,
                "stage_outputs": stage_outputs,
                "frames": [],
            }

        try:
            page_url = _safe_url(page.url or "")
        except Exception:
            page_url = ""
        try:
            title = (page.title() or "")[:200]
        except Exception:
            title = ""

        frames_info: list[dict[str, Any]] = []
        raw_frames: list[Any] = []
        try:
            raw_frames = list(page.frames)
        except Exception:
            raw_frames = [page]

        main_frame = getattr(page, "main_frame", None)
        for idx, frame in enumerate(raw_frames):
            if not cs.is_frame_attached(frame):
                continue
            try:
                f_url = _safe_url(frame.url or "")
            except Exception:
                f_url = ""
            try:
                f_name = str(getattr(frame, "name", "") or "")[:80]
            except Exception:
                f_name = ""

            buttons: list[dict[str, Any]] = []
            try:
                btn_loc = frame.locator("button, input[type='submit'], [role='button']")
                b_cnt = min(btn_loc.count(), 25)
                for i in range(b_cnt):
                    item = btn_loc.nth(i)
                    try:
                        vis = bool(item.is_visible())
                    except Exception:
                        vis = False
                    if not vis:
                        continue
                    try:
                        bid = item.get_attribute("id", timeout=400) or ""
                    except Exception:
                        bid = ""
                    try:
                        btxt = (item.inner_text(timeout=400) or "").strip().replace("\n", " ")[:80]
                    except Exception:
                        btxt = ""
                    if not btxt:
                        try:
                            btxt = (item.get_attribute("value", timeout=400) or "")[:80]
                        except Exception:
                            btxt = ""
                    try:
                        dis = bool(item.is_disabled(timeout=400))
                    except Exception:
                        dis = False
                    buttons.append({"id": bid, "text": btxt, "disabled": dis})
            except Exception:
                pass

            inputs: list[dict[str, Any]] = []
            try:
                inp_loc = frame.locator("input, select, textarea")
                i_cnt = min(inp_loc.count(), 30)
                for i in range(i_cnt):
                    item = inp_loc.nth(i)
                    try:
                        vis = bool(item.is_visible())
                    except Exception:
                        vis = False
                    if not vis:
                        continue
                    try:
                        iid = item.get_attribute("id", timeout=400) or ""
                        iname = item.get_attribute("name", timeout=400) or ""
                        itype = item.get_attribute("type", timeout=400) or ""
                    except Exception:
                        iid, iname, itype = "", "", ""
                    inputs.append({"id": iid, "name": iname, "type": itype})
            except Exception:
                pass

            alerts: list[str] = []
            try:
                al_loc = frame.locator("[role='alert'], .oj-message-summary, .oj-message-detail, .error, [class*='error']")
                a_cnt = min(al_loc.count(), 10)
                for i in range(a_cnt):
                    item = al_loc.nth(i)
                    try:
                        if item.is_visible():
                            txt = (item.inner_text(timeout=400) or "").strip().replace("\n", " ")[:180]
                            if txt and txt not in alerts:
                                alerts.append(txt)
                    except Exception:
                        continue
            except Exception:
                pass

            frames_info.append(
                {
                    "index": idx,
                    "name": f_name,
                    "url": f_url,
                    "is_main": bool(frame is main_frame or idx == 0),
                    "buttons": buttons,
                    "inputs": inputs,
                    "alerts": alerts,
                }
            )

        return {
            "task_id": self.task_id,
            "run_id": self.run_id,
            "status": snap.get("status"),
            "current_stage": snap.get("current_stage"),
            "completed_stages": snap.get("completed_stages"),
            "proxy_url": self.proxy_url,
            "page_open": True,
            "page_url": page_url,
            "title": title,
            "blocker": snap.get("blocker"),
            "stage_outputs": stage_outputs,
            "frames": frames_info,
        }

    def inspect_live(self, timeout: float = 20.0) -> dict[str, Any]:
        """Inspect live frames, visible controls, alerts, and stage outputs on the browser thread."""
        t = self._thread
        if t is threading.current_thread():
            return self._inspect_live_on_thread()
        if not (t and t.is_alive()):
            return self._inspect_live_on_thread()
        return self._commands.call(self._inspect_live_on_thread, timeout=timeout)

    def _debug_action_on_thread(self, payload: dict[str, Any]) -> dict[str, Any]:
        page = self._page
        if page is None:
            raise RuntimeError("No active page in this browser session")

        action = str(payload.get("action") or "query").strip().lower()
        if action in ("screenshot_b64", "eval_js", "exec_python"):
            from .live_debugger import run_extended_debug_action

            ext = run_extended_debug_action(self, page, payload)
            if ext is not None:
                return ext

        selector = str(payload.get("selector") or "").strip()
        frame_index = payload.get("frame_index")
        frame_url_contains = str(payload.get("frame_url_contains") or "").strip().lower()
        timeout_ms = max(500, min(30_000, int(payload.get("timeout_ms") or 8000)))

        def _candidate_frames() -> list[tuple[int, Any]]:
            try:
                frames = list(page.frames)
            except Exception:
                frames = [page]
            out: list[tuple[int, Any]] = []
            for idx, fr in enumerate(frames):
                if not cs.is_frame_attached(fr):
                    continue
                if frame_index is not None and int(frame_index) != idx:
                    continue
                if frame_url_contains:
                    try:
                        fu = (fr.url or "").lower()
                    except Exception:
                        fu = ""
                    if frame_url_contains not in fu:
                        continue
                out.append((idx, fr))
            return out

        if action == "screenshot":
            lbl = str(payload.get("label") or "debug").strip() or "debug"
            meta = self._capture_milestone(lbl, caption=f"Debug screenshot ({lbl})")
            return {"ok": True, "action": "screenshot", "screenshot": meta}

        if action == "goto":
            url = _validate_debug_goto_url(str(payload.get("url") or ""))
            page.goto(url, wait_until="domcontentloaded", timeout=max(timeout_ms, 30_000))
            safe = _safe_url(url)
            self._emit("info", f"[debug] Navigated to {safe}")
            return {"ok": True, "action": "goto", "url": safe}

        if action == "press":
            key = str(payload.get("key") or payload.get("value") or "").strip()
            if not key:
                raise ValueError("key is required for press action")
            page.keyboard.press(key)
            self._emit("info", f"[debug] Pressed key {key}")
            return {"ok": True, "action": "press", "key": key}

        if action == "text":
            results = []
            for idx, fr in _candidate_frames():
                target = fr.locator(selector).first if selector else fr.locator("body").first
                try:
                    cnt = target.count()
                    if cnt > 0:
                        txt = (target.inner_text(timeout=min(timeout_ms, 3000)) or "")[:1500]
                        results.append({"frame_index": idx, "frame_url": _safe_url(fr.url or ""), "text": txt})
                except Exception:
                    continue
            return {"ok": True, "action": "text", "selector": selector or "body", "matches": results}

        if not selector:
            raise ValueError(f"selector is required for debug action '{action}'")

        if action == "query":
            matches = []
            for idx, fr in _candidate_frames():
                try:
                    loc = fr.locator(selector)
                    cnt = loc.count()
                except Exception:
                    cnt = 0
                if cnt <= 0:
                    continue
                samples = []
                for i in range(min(cnt, 5)):
                    item = loc.nth(i)
                    try:
                        vis = bool(item.is_visible())
                    except Exception:
                        vis = False
                    try:
                        dis = bool(item.is_disabled(timeout=500))
                    except Exception:
                        dis = False
                    try:
                        txt = (item.inner_text(timeout=500) or "").strip().replace("\n", " ")[:120]
                    except Exception:
                        txt = ""
                    samples.append({"index": i, "visible": vis, "disabled": dis, "text": txt})
                matches.append(
                    {
                        "frame_index": idx,
                        "frame_url": _safe_url(fr.url or ""),
                        "count": cnt,
                        "samples": samples,
                    }
                )
            return {"ok": True, "action": "query", "selector": selector, "matches": matches}

        # Find first matching visible (or existing) element across candidate frames
        chosen_idx = -1
        chosen_loc = None
        chosen_url = ""
        fallback = None
        for idx, fr in _candidate_frames():
            try:
                loc = fr.locator(selector).first
                if loc.count() <= 0:
                    continue
                if fallback is None:
                    fallback = (idx, loc, _safe_url(fr.url or ""))
                if loc.is_visible():
                    chosen_idx, chosen_loc, chosen_url = idx, loc, _safe_url(fr.url or "")
                    break
            except Exception:
                continue
        if chosen_loc is None and fallback is not None:
            chosen_idx, chosen_loc, chosen_url = fallback
        if chosen_loc is None:
            raise RuntimeError(f"Selector '{selector}' not found in any matching frame")

        if action == "click":
            try:
                chosen_loc.scroll_into_view_if_needed(timeout=min(timeout_ms, 4000))
            except Exception:
                pass
            chosen_loc.click(timeout=timeout_ms, force=bool(payload.get("force", False)))
            self._emit("info", f"[debug] Clicked '{selector}' in frame #{chosen_idx}")
        elif action == "fill":
            val = str(payload.get("value") or "")
            chosen_loc.fill(val, timeout=timeout_ms)
            self._emit("info", f"[debug] Filled '{selector}' in frame #{chosen_idx} [redacted]")
        elif action == "select":
            val = str(payload.get("value") or "")
            chosen_loc.select_option(val, timeout=timeout_ms)
            self._emit("info", f"[debug] Selected option on '{selector}' in frame #{chosen_idx}")
        else:
            raise ValueError(f"Unsupported debug action: {action}")

        shot = None
        if bool(payload.get("screenshot", False)):
            shot = self._capture_milestone(f"debug_{action}", caption=f"After debug {action} on {selector[:40]}")
        return {
            "ok": True,
            "action": action,
            "selector": selector,
            "frame_index": chosen_idx,
            "frame_url": chosen_url,
            "screenshot": shot,
        }

    def debug_action(self, payload: dict[str, Any], timeout: float = 35.0) -> dict[str, Any]:
        """Run a native Playwright live-debugging action on the browser thread."""
        self.note_operator_activity()
        t = self._thread
        if t is threading.current_thread():
            return self._debug_action_on_thread(payload)
        if not (t and t.is_alive()):
            raise RuntimeError("Browser session is not running")
        return self._commands.call(lambda: self._debug_action_on_thread(payload), timeout=timeout)

    # ------------------------------------------------------ browser-thread I/O

    def _take_screenshot_on_thread(self) -> bytes | None:
        if self._page is None:
            return None
        try:
            data: bytes = self._page.screenshot(type="png", full_page=False)
            if self.screenshot_path:
                self.screenshot_path.parent.mkdir(parents=True, exist_ok=True)
                self.screenshot_path.write_bytes(data)
                with self._lock:
                    self.state.has_screenshot = True
            return data
        except Exception:
            return None

    def _capture_milestone(
        self,
        label: str,
        *,
        caption: str = "",
        stage: str | None = None,
    ) -> dict[str, Any] | None:
        """Capture a numbered milestone PNG on the browser thread and record its metadata."""
        if self._page is None:
            return None
        try:
            data: bytes = self._page.screenshot(type="png", full_page=False)
        except Exception as exc:
            log.debug("milestone screenshot '%s' failed: %s", label, exc)
            return None

        with self._lock:
            self._shot_seq += 1
            seq = self._shot_seq
            stage_id = stage or self.state.current_stage or "session"

        safe_lbl = _safe_label(label)
        filename = f"{seq:02d}_{stage_id}_{safe_lbl}.png"
        shot_id = f"shot-{seq:02d}"
        taken_at = _utc_iso()

        if self.screenshots_dir:
            try:
                run_dir = self.screenshots_dir / self.task_id / self.run_id
                run_dir.mkdir(parents=True, exist_ok=True)
                (run_dir / filename).write_bytes(data)
            except OSError as exc:
                log.warning("Failed writing milestone screenshot %s: %s", filename, exc)

        if self.screenshot_path:
            try:
                self.screenshot_path.parent.mkdir(parents=True, exist_ok=True)
                self.screenshot_path.write_bytes(data)
            except OSError as exc:
                log.warning("Failed writing latest screenshot %s: %s", self.screenshot_path, exc)

        meta = {
            "id": shot_id,
            "filename": filename,
            "stage": stage_id,
            "label": label,
            "caption": caption or label,
            "taken_at": taken_at,
            "url": f"/api/screenshots/{self.task_id}/{self.run_id}/{filename}",
        }
        with self._lock:
            self.state.screenshots.append(meta)
            self.state.has_screenshot = True
            if stage_id in self.state.stage_states:
                self.state.stage_states[stage_id]["screenshot_ids"].append(shot_id)
            self.state.updated_at = taken_at
        self._notify_state()
        return meta

    # ---------------------------------------------------------- thread helpers

    def _check_control(self) -> None:
        """Check stop, mid-stage retry/skip redirect, and pause signals."""
        if self._stop_event.is_set():
            raise _SessionStopped()
        with self._lock:
            pending = self._pending_action
            if pending is not None and pending[0] in ("retry", "skip"):
                self._pending_action = None
                self._control_event.clear()
                raise _StageRedirect(pending[0], str(pending[1] or ""))
        if self._pause_event.is_set():
            self._pause_event.clear()
            raise _StageInterrupted("Paused by operator")

    def _sleep_exact(self, seconds: float) -> None:
        """Responsive sleep on the browser thread that serves commands and checks control signals."""
        if seconds <= 0:
            self._check_control()
            self._commands.serve(idle=0.0)
            return
        end = time.monotonic() + seconds
        while True:
            self._check_control()
            remaining = end - time.monotonic()
            if remaining <= 0:
                break
            slice_s = min(0.15, max(0.01, remaining))
            self._commands.serve(idle=slice_s)

    def _wait(self, ms: int) -> None:
        """Responsive wait with natural human-like jitter on the browser thread."""
        eff_ms = jitter_ms(ms, ratio=0.18) if (ms >= 300 and self._wait_scale >= 0.5) else ms
        scaled_s = (eff_ms / 1000.0) * self._wait_scale
        self._sleep_exact(scaled_s)

    def _errs(self, target: Any) -> list[str]:
        """Collect visible error/alert text using native Locator inspection."""
        out: list[str] = []
        seen: set[str] = set()
        try:
            elements = target.locator("[class*='error' i], [class*='invalid' i], [role='alert']").all()
        except Exception:
            return []
        for el in elements:
            try:
                if not el.is_visible():
                    continue
                txt = (el.inner_text(timeout=1500) or "").strip()
                if txt:
                    snippet = txt[:180]
                    if snippet not in seen:
                        seen.add(snippet)
                        out.append(snippet)
                        if len(out) >= 15:
                            break
            except Exception:
                continue
        return out

    def _typ(
        self,
        target: Any,
        selector: str,
        value: str,
        label: str,
        *,
        redact: bool = False,
        delay: int = 65,
        mode: str = "text",
    ) -> bool:
        self._check_control()
        try:
            loc = target.locator(selector).first
            page = self._page or target
            try:
                self._human.type_text(page, loc, value, base_delay_ms=delay, mode=mode)
            except (_SessionStopped, _StageInterrupted, _StageRedirect):
                raise
            except Exception as exc:
                # A floating label or overlay over an empty input fails the click's hit test
                # (e.g. Department Name in its error state). fill() needs no pointer hit.
                self._emit("warn", f"Could not type into {label} ({str(exc).splitlines()[0][:80]}); filling it directly")
                loc.fill(value, timeout=5_000)
            self._human.pause(150, 380)
            if not self._typed_value_matches(loc, value):
                # Human typing goes to whatever has focus; when the click did not focus this
                # input the text lands elsewhere or is cut short. Put the value in directly.
                self._emit("warn", f"{label} did not take the typed value; filling it directly")
                loc.fill(value, timeout=5_000)
                try:
                    if not (loc.input_value(timeout=2000) or ""):
                        raise RuntimeError("field is still empty")
                except RuntimeError:
                    raise
                except Exception:
                    pass
            self._emit("info", f"Filled {label}" + (" [redacted]" if redact else ""))
            return True
        except Exception as exc:
            self._emit("warn", f"Failed to fill {label}: {str(exc)[:140]}")
            return False

    @staticmethod
    def _typed_value_matches(loc: Any, value: str) -> bool:
        """True when the field holds ``value``, ignoring the spaces, dashes, brackets and prefixes
        that card and phone inputs add while formatting."""
        try:
            got = loc.input_value(timeout=2000) or ""
        except Exception:
            return True  # nothing to compare against (e.g. a non-input element)

        def norm(text: str) -> str:
            return "".join(ch for ch in text.lower() if ch.isalnum())

        return norm(value) in norm(got)

    @staticmethod
    def _label_checkbox(target: Any, label_loc: Any) -> Any:
        """Return the checkbox a label wraps or points at via its for= attribute, or None."""
        try:
            inner = label_loc.locator("input[type='checkbox']")
            if inner.count() > 0:
                return inner.first
            for_id = (label_loc.get_attribute("for", timeout=1500) or "").strip()
            if for_id and re.fullmatch(r"[A-Za-z0-9_:.-]+", for_id):
                box = target.locator(f"[id='{for_id}']")
                if box.count() > 0:
                    return box.first
        except Exception:
            pass
        return None

    def _typ_if_changed(
        self,
        target: Any,
        selector: str,
        value: str,
        label: str,
        *,
        redact: bool = False,
        delay: int = 65,
        mode: str = "text",
    ) -> bool:
        """Type only when the field does not already hold value.

        Retyping an unchanged value on a stage retry restarts the site's async checks
        (account-name availability) and can leave Continue disabled.
        """
        try:
            loc = target.locator(selector).first
            if loc.count() > 0 and loc.input_value(timeout=2000) == value:
                self._emit("info", f"{label} already filled" + (" [redacted]" if redact else ""))
                return True
        except Exception:
            pass
        return self._typ(target, selector, value, label, redact=redact, delay=delay, mode=mode)

    def _tick_box(
        self,
        target: Any,
        label_selectors: list[str],
        label: str,
        *,
        checkbox_selector: str = "input[type='checkbox']",
    ) -> bool:
        """Check a checkbox via its visible label or native check(force=True) fallback."""
        self._check_control()

        def _any_checked(box_loc: Any) -> bool:
            try:
                cnt = box_loc.count()
                for i in range(cnt):
                    if box_loc.nth(i).is_checked(timeout=1500):
                        return True
            except Exception:
                pass
            return False

        checkbox_loc = target.locator(checkbox_selector)
        for sel in label_selectors:
            try:
                loc = target.locator(sel).first
                if loc.count() == 0:
                    continue
                own_box = self._label_checkbox(target, loc)
                if own_box is None and checkbox_loc.count() == 1:
                    own_box = checkbox_loc.first
                if own_box is not None and _any_checked(own_box):
                    self._emit("info", f"{label} already checked")
                    return True
                self._human.click_locator(self._page or target, loc, timeout=5000)
                self._wait(300)
                if checkbox_loc.count() == 0 or _any_checked(checkbox_loc):
                    self._emit("info", f"Checked {label} via label")
                    return True
            except Exception:
                continue

        try:
            cnt = checkbox_loc.count()
            if cnt > 0:
                chosen = None
                for i in range(cnt - 1, -1, -1):
                    cand = checkbox_loc.nth(i)
                    try:
                        if not cand.is_checked(timeout=1500):
                            chosen = cand
                            break
                    except Exception:
                        continue
                if chosen is None:
                    chosen = checkbox_loc.last
                try:
                    chosen.scroll_into_view_if_needed(timeout=4000)
                except Exception:
                    pass
                chosen.check(force=True, timeout=5000)
                checked = bool(chosen.is_checked(timeout=1500))
                self._emit("info", f"Checked {label} via native fallback (checked={checked})")
                return checked
        except Exception as exc:
            self._emit("warn", f"Failed to check {label}: {str(exc)[:140]}")
        return False

    # ---------------------------------------------------------- main lifecycle

    def _run(self) -> None:
        try:
            self._drive()
        except _SessionStopped:
            if self._idle_released:
                minutes = max(1, self.operator_idle_seconds // 60)
                self._set(status="stopped", detail=f"Released after {minutes} min without operator activity")
                self._emit("warn", f"Browser and display released after {minutes} min without operator activity")
            else:
                self._set(status="stopped", detail="Session stopped by operator")
                self._emit("info", "Browser session stopped cleanly")
        except Exception as exc:
            if self._stop_event.is_set():
                # Expected: stop() tore the display down under a stuck browser call.
                self._set(status="stopped", detail="Session stopped by operator (browser force-closed)")
                self._emit("warn", f"Browser force-closed during stop: {str(exc)[:160]}")
                return
            log.exception("Browser session crashed")
            err = str(exc)[:300] or exc.__class__.__name__
            self._set(status="error", error=err, detail=f"Browser launch/session error: {err[:140]}")
            self._emit("error", f"Browser session terminated with error: {err[:240]}")

    def _stage_handler(self, stage_id: str) -> Callable[[Any], None]:
        return {
            "stage1_basic": self._stage1_basic,
            "stage1_captcha": self._stage1_captcha,
            "stage1_email": self._stage1_email,
            "stage2_account": self._stage2_account,
            "stage2_address": self._stage2_address,
            "stage3_payment": self._stage3_payment,
            "stage3_submit": self._stage3_submit,
        }[stage_id]

    def _is_stage_manually_completed(self, page: Any, stage_id: str) -> bool:
        """Best-effort check whether operator already completed the stage manually in noVNC."""
        if page is None:
            return False
        try:
            if stage_id == "stage1_captcha":
                return self._captcha_cleared(page)
            if stage_id == "stage1_email":
                return page.locator("input[name='password']").count() > 0
            if stage_id == "stage2_account":
                return page.locator("#address1").count() > 0
            if stage_id == "stage2_address":
                return page.locator("button:has-text('Add payment verification method')").count() > 0
            if stage_id == "stage3_payment":
                btn = page.locator("#startMyTrialBtn").first
                return btn.count() > 0 and btn.is_visible()
        except Exception:
            return False
        return False

    def _consume_pre_stage_action(self, current_idx: int) -> int | None:
        """Handle queued pause/skip/retry before starting STAGES[current_idx]."""
        stage_id = STAGES[current_idx]
        with self._lock:
            if stage_id in self._explicitly_skipped:
                self._explicitly_skipped.discard(stage_id)
                return current_idx + 1
            pending = self._pending_action
            if pending is not None:
                self._pending_action = None
                self._control_event.clear()
        if pending is not None:
            action, arg = pending
            if action == "retry":
                return STAGES.index(str(arg))
            if action == "skip":
                target = str(arg)
                self._mark_stage_skipped(target, "Skipped by operator")
                if target == stage_id:
                    return current_idx + 1
                with self._lock:
                    self._explicitly_skipped.add(target)
                return None
        return None

    def _handle_redirect(
        self,
        redir: _StageRedirect,
        current_stage: str,
        current_idx: int,
        duration_ms: int,
    ) -> int:
        if redir.action == "retry":
            target = redir.target_stage or current_stage
            self._emit("info", f"Interrupted '{current_stage}' to retry '{target}'", stage=current_stage)
            return STAGES.index(target)
        if redir.action == "skip":
            target = redir.target_stage or current_stage
            self._mark_stage_skipped(target, "Skipped by operator")
            if target == current_stage:
                return current_idx + 1
            with self._lock:
                self._explicitly_skipped.add(target)
            return current_idx
        return current_idx

    def _wait_for_operator(self, page: Any, current_idx: int, stage_id: str) -> int:
        """Interactive wait loop while paused or awaiting human intervention.

        <p>A session nobody touches for operator_idle_seconds (control actions, debug
        actions, or keyboard/mouse input through the live view) is released so a
        forgotten blocker cannot hold a browser, a display, and a slot forever.</p>
        """
        self.note_operator_activity()
        while not self._stop_event.is_set():
            self._commands.serve(idle=0.1)
            if self._stop_event.is_set():
                raise _SessionStopped()
            if self.operator_idle_seconds and self._operator_idle_seconds() > self.operator_idle_seconds:
                self._idle_released = True
                raise _SessionStopped()

            action: tuple[str, Any] | None = None
            with self._lock:
                if self._pending_action is not None:
                    action = self._pending_action
                    self._pending_action = None
                    self._control_event.clear()
                elif stage_id == "stage1_email" and self._manual_link:
                    action = ("resume", False)

            if action is None:
                continue

            kind, arg = action
            if kind == "resume":
                advance = bool(arg)
                with self._lock:
                    self.state.blocker = None
                    self.state.stage_states[stage_id]["blocker"] = None
                    self.state.status = "running"
                    self.state.updated_at = _utc_iso()
                if advance:
                    if self._is_stage_manually_completed(page, stage_id):
                        self._finish_stage_completed(stage_id, 0, "Completed manually by operator")
                    else:
                        self._mark_stage_skipped(stage_id, "Skipped via resume(advance=True)")
                    return current_idx + 1
                self._emit("info", f"Resuming stage '{stage_id}'", stage=stage_id)
                return current_idx

            if kind == "retry":
                target = str(arg or stage_id)
                with self._lock:
                    self.state.blocker = None
                    self.state.stage_states[stage_id]["blocker"] = None
                    self.state.stage_states[target]["blocker"] = None
                    self.state.status = "running"
                    self.state.updated_at = _utc_iso()
                self._emit("info", f"Jumping to retry stage '{target}'", stage=target)
                return STAGES.index(target)

            if kind == "skip":
                target = str(arg or stage_id)
                self._mark_stage_skipped(target, "Skipped by operator")
                if target == stage_id:
                    with self._lock:
                        self.state.blocker = None
                        self.state.status = "running"
                        self.state.updated_at = _utc_iso()
                    return current_idx + 1
                with self._lock:
                    self._explicitly_skipped.add(target)

        raise _SessionStopped()

    def _keep_alive_loop(self) -> int | None:
        """Keep browser alive after all stages finish; return stage index if operator triggers retry."""
        with self._lock:
            if self.state.status == "running":
                self.state.status = "completed"
                if not self.state.detail:
                    self.state.detail = "All stages completed"
                self.state.updated_at = _utc_iso()
        self._notify_state()

        if self.keep_alive_seconds <= 0:
            return None

        self._emit(
            "info",
            f"Workflow finished (status={self.state.status}); keeping browser alive for {self.keep_alive_seconds}s",
        )
        end_keep = time.monotonic() + self.keep_alive_seconds
        while time.monotonic() < end_keep and not self._stop_event.is_set():
            self._commands.serve(idle=0.15)
            action: tuple[str, Any] | None = None
            with self._lock:
                if self._pending_action is not None:
                    action = self._pending_action
                    self._pending_action = None
                    self._control_event.clear()
            if action is None:
                continue
            kind, arg = action
            if kind == "retry":
                target = str(arg or STAGES[-1])
                with self._lock:
                    self.state.blocker = None
                    self.state.error = ""
                    self.state.status = "running"
                    self.state.updated_at = _utc_iso()
                self._emit("info", f"Retrying stage '{target}' from keep-alive state", stage=target)
                return STAGES.index(target)
            if kind == "resume" and not bool(arg) and self.state.status in ("awaiting_human", "failed", "paused"):
                with self._lock:
                    self.state.blocker = None
                    self.state.status = "running"
                    self.state.updated_at = _utc_iso()
                return len(STAGES) - 1
        return None

    def _latest_network_error(self, stage_id: str = "") -> dict[str, Any] | None:
        with self._lock:
            if stage_id:
                for item in reversed(self.state.network_errors):
                    if item.get("stage") == stage_id:
                        return dict(item)
            if self.state.network_errors:
                return dict(self.state.network_errors[-1])
        return None

    def _on_request_finished(self, request: Any) -> None:
        """Observe completed Playwright requests (body already buffered) to avoid sync deadlocks."""
        try:
            rtype = str(getattr(request, "resource_type", "") or "").lower()
            if rtype and rtype not in ("xhr", "fetch", "document", "other"):
                return
            resp = request.response()
            if resp is None:
                return
            self._on_network_response(resp)
        except Exception:
            pass

    def _on_network_response(self, response: Any) -> None:
        """Parse a completed Playwright response and record redacted OCI/payment error codes."""
        try:
            url = str(getattr(response, "url", "") or "")
            status = int(getattr(response, "status", 0) or 0)
            if status < 200 or status == 204 or (300 <= status < 400):
                return
            headers = getattr(response, "headers", None) or {}
            ctype = ""
            clen_raw = ""
            if isinstance(headers, dict):
                ctype = str(headers.get("content-type") or headers.get("Content-Type") or "")
                clen_raw = str(headers.get("content-length") or headers.get("Content-Length") or "").strip()
            ct_low = ctype.lower()
            if any(skip in ct_low for skip in ("text/event-stream", "multipart/", "application/octet-stream")):
                return
            if not should_inspect_response(url, status, ctype):
                return
            body_text = ""
            too_large = clen_raw.isdigit() and int(clen_raw) > 524_288
            if not too_large:
                try:
                    body_text = str(response.text() or "")[:32768]
                except Exception:
                    body_text = ""
            with self._lock:
                cur_stage = self.state.current_stage or ""
            parsed = parse_network_error(url, status, ctype, body_text, stage=cur_stage)
            if not parsed:
                return
            self._record_network_error(parsed, cur_stage)
        except Exception:
            pass

    def _record_network_error(self, parsed: dict[str, Any], cur_stage: str) -> None:
        key = (parsed["code"], parsed["endpoint"], cur_stage)
        now_mono = time.monotonic()
        with self._lock:
            prev_ts = self._net_err_dedup.get(key, 0.0)
            if now_mono - prev_ts < 4.0:
                return
            self._net_err_dedup[key] = now_mono
            if len(self._net_err_dedup) > 128:
                self._net_err_dedup = {k: v for k, v in self._net_err_dedup.items() if now_mono - v < 60.0}
            self.state.network_errors.append(parsed)
            if len(self.state.network_errors) > 25:
                self.state.network_errors = self.state.network_errors[-25:]
            if cur_stage and cur_stage in self.state.stage_states:
                out = self.state.stage_states[cur_stage].setdefault("output", {})
                stage_errs = list(out.get("network_errors") or [])
                stage_errs.append(parsed)
                out["network_errors"] = stage_errs[-10:]
                out["latest_error_code"] = parsed["code"]
        self._emit(
            "error",
            f"[NET-ERR {parsed['code']}] HTTP {parsed['http_status']} {parsed['endpoint']} — {parsed['title']}: {parsed['message']}",
            stage=cur_stage,
        )

    def _drive(self) -> None:
        """Own the session's display for exactly the lifetime of its browser."""
        disp: VirtualDisplay | None = None
        if self._display_pool is not None:
            disp = self._display_pool.acquire(self.task_id)
            self._display_handle = disp
            self.display = disp.name
            self._set(display=disp.name)
        try:
            self._drive_browser()
        finally:
            if disp is not None and self._display_pool is not None:
                self._display_pool.release(self.task_id, expected=disp)
            self._display_handle = None

    def _resolve_timezone(self, country: str, fallback_tz: str) -> str:
        """Align browser timezone to explicit profile value, proxy exit IP, or country default."""
        explicit = str(self.profile.get("timezone_id") or "").strip()
        if explicit and _VALID_TZ_RE.fullmatch(explicit):
            return explicit

        # Only probe live exit IP when launching a real Playwright browser (keeps tests hermetic)
        if self._playwright_factory is _load_playwright:
            cache_key = self.proxy_url or "__direct__"
            now = time.monotonic()
            cached_tz: str | None = None
            with _PROXY_TZ_LOCK:
                entry = _PROXY_TZ_CACHE.get(cache_key)
                if entry is not None and now - entry[0] < _PROXY_TZ_TTL_SECONDS:
                    cached_tz = entry[1]
            if cached_tz is None:
                try:
                    info = _probe_exit_ip(self.proxy_url, timeout=4)
                    cand = str(info.get("timezone") or "").strip() if info.get("ok") else ""
                    cached_tz = cand if _VALID_TZ_RE.fullmatch(cand) else ""
                except Exception:
                    cached_tz = ""
                with _PROXY_TZ_LOCK:
                    _PROXY_TZ_CACHE[cache_key] = (now, cached_tz)
                    if len(_PROXY_TZ_CACHE) > 64:
                        oldest = min(_PROXY_TZ_CACHE, key=lambda k: _PROXY_TZ_CACHE[k][0])
                        _PROXY_TZ_CACHE.pop(oldest, None)
            if cached_tz:
                self._emit("info", f"Aligned browser timezone to exit IP: {cached_tz}")
                return cached_tz

        return fallback_tz

    def _drive_browser(self) -> None:
        sync_playwright = self._playwright_factory()

        self._set(status="starting", detail="Launching Chromium browser")
        self._emit(
            "info",
            f"Launching Chromium (proxy={self.proxy_url or 'direct'}, display={self.display or 'headless'}, start_stage={self.start_stage})",
        )

        country = str(self.profile.get("country") or "United States")
        cdef = country_defaults(country)
        locale = str(self.profile.get("locale") or cdef["locale"])
        tz = self._resolve_timezone(country, cdef["timezone"])

        with sync_playwright() as pw:
            launch_kwargs: dict[str, Any] = {
                "headless": self.headless,
                "args": [
                    "--no-sandbox",
                    "--disable-dev-shm-usage",
                    "--window-size=1280,900",
                    "--window-position=0,0",  # no window manager on per-session displays
                    "--disable-blink-features=AutomationControlled",
                    "--autoplay-policy=no-user-gesture-required",
                    "--start-maximized",
                    "--webrtc-ip-handling-policy=disable_non_proxied_udp",
                    "--force-webrtc-ip-handling-policy",
                ],
            }

            used_cloakbrowser = False
            if self.browser_kernel == "cloakbrowser" and self._playwright_factory is _load_playwright:
                cloak_bin = ensure_cloakbrowser_binary(self.data_dir)
                if cloak_bin is not None:
                    stealth_args, ignore_args, fp_seed = cloakbrowser_launch_options()
                    launch_kwargs["executable_path"] = str(cloak_bin)
                    extra = [a for a in stealth_args if a not in launch_kwargs["args"]]
                    launch_kwargs["args"] = [*launch_kwargs["args"], *extra]
                    launch_kwargs["ignore_default_args"] = ignore_args
                    used_cloakbrowser = True
                    self._emit(
                        "info",
                        f"Using CloakBrowser stealth Chromium kernel ({cloak_bin.parent.name}, seed={fp_seed})",
                    )
                else:
                    self._emit(
                        "warn",
                        "CloakBrowser kernel unavailable; falling back to default Chromium",
                    )

            if not used_cloakbrowser:
                chromium_path = os.environ.get("SELFHOST_CHROMIUM_PATH", "").strip()
                if chromium_path and os.path.exists(chromium_path):
                    launch_kwargs["executable_path"] = chromium_path
                elif os.path.exists("/usr/bin/chromium"):
                    launch_kwargs["executable_path"] = "/usr/bin/chromium"
            if self.proxy_url:
                launch_kwargs["proxy"] = {"server": self.proxy_url}
            env = dict(os.environ)
            if self.display and not self.headless:
                env["DISPLAY"] = self.display
            launch_kwargs["env"] = env

            browser = pw.chromium.launch(**launch_kwargs)
            self._browser = browser
            try:
                # Never hardcode user_agent: let CloakBrowser (or native Chromium) send its own
                # self-consistent UA, navigator.userAgentData, and Sec-CH-UA* headers.
                # In headed mode, pass no_viewport=True to avoid CDP Emulation.setDeviceMetricsOverride.
                context_kwargs: dict[str, Any] = {
                    "locale": locale,
                    "timezone_id": tz,
                }
                if self.headless:
                    context_kwargs["viewport"] = {"width": 1280, "height": 900}
                else:
                    context_kwargs["no_viewport"] = True
                ctx = browser.new_context(**context_kwargs)
                page = ctx.new_page()
                self._page = page
                if hasattr(page, "on"):
                    try:
                        page.on("requestfinished", self._on_request_finished)
                    except Exception:
                        pass

                current_idx = STAGES.index(self.start_stage)
                while not self._stop_event.is_set():
                    if current_idx >= len(STAGES):
                        redirect_idx = self._keep_alive_loop()
                        if redirect_idx is not None:
                            current_idx = redirect_idx
                            continue
                        break

                    stage_id = STAGES[current_idx]
                    pre_idx = self._consume_pre_stage_action(current_idx)
                    if pre_idx is not None:
                        current_idx = pre_idx
                        continue

                    stage_fn = self._stage_handler(stage_id)
                    started_mono = time.monotonic()
                    started_iso = _utc_iso()
                    self._begin_stage(stage_id, started_iso)

                    try:
                        self._check_control()
                        self._validate_stage_prerequisites(page, stage_id)
                        stage_fn(page)
                        duration_ms = int((time.monotonic() - started_mono) * 1000)
                        if stage_id == "stage3_submit" and self.state.status == "failed":
                            # Explicit site rejection on final submit: stage marked failed inside handler
                            current_idx += 1
                        else:
                            self._finish_stage_completed(stage_id, duration_ms)
                            current_idx += 1

                    except _SessionStopped:
                        raise

                    except _StageRedirect as redir:
                        duration_ms = int((time.monotonic() - started_mono) * 1000)
                        current_idx = self._handle_redirect(redir, stage_id, current_idx, duration_ms)

                    except _StageInterrupted as intr:
                        duration_ms = int((time.monotonic() - started_mono) * 1000)
                        shot = self._capture_milestone(
                            "paused",
                            caption=f"Paused during {stage_id}",
                            stage=stage_id,
                        )
                        shot_id = shot["id"] if shot else ""
                        shot_url = shot["url"] if shot else ""
                        blocker = {
                            "stage": stage_id,
                            "reason": intr.reason,
                            "hint": "Click Resume to retry this stage, Skip to advance, or choose another stage to retry.",
                            "screenshot_id": shot_id,
                            "screenshot_url": shot_url,
                            "occurred_at": _utc_iso(),
                        }
                        self._mark_stage_paused(stage_id, duration_ms, blocker)
                        self._emit(
                            "warn",
                            f"Stage '{stage_id}' paused: {intr.reason}",
                            stage=stage_id,
                            screenshot_id=shot_id,
                        )
                        current_idx = self._wait_for_operator(page, current_idx, stage_id)

                    except _StageBlocked as blk:
                        duration_ms = int((time.monotonic() - started_mono) * 1000)
                        shot = self._capture_milestone(
                            "blocked",
                            caption=f"Blocked in {stage_id}: {blk.reason[:80]}",
                            stage=stage_id,
                        )
                        shot_id = shot["id"] if shot else ""
                        shot_url = shot["url"] if shot else ""
                        blocker = {
                            "stage": stage_id,
                            "reason": blk.reason,
                            "hint": blk.hint or "Inspect the live browser view (noVNC), resolve the issue, then Resume or Skip.",
                            "screenshot_id": shot_id,
                            "screenshot_url": shot_url,
                            "occurred_at": _utc_iso(),
                        }
                        latest_net = self._latest_network_error(stage_id)
                        if latest_net:
                            blocker["error_code"] = latest_net["code"]
                            blocker["network_error"] = latest_net
                            if latest_net["code"] not in blocker["reason"]:
                                blocker["reason"] = f"[{latest_net['code']}] {blocker['reason']}"
                            if not blk.hint:
                                blocker["hint"] = latest_net["hint"]
                        self._mark_stage_blocked(stage_id, duration_ms, blocker, is_error=False)
                        self._emit(
                            "warn",
                            f"Stage '{stage_id}' blocked: {blk.reason}",
                            stage=stage_id,
                            screenshot_id=shot_id,
                        )
                        current_idx = self._wait_for_operator(page, current_idx, stage_id)

                    except Exception as exc:
                        duration_ms = int((time.monotonic() - started_mono) * 1000)
                        err_msg = str(exc)[:300] or exc.__class__.__name__
                        log.warning("Stage '%s' raised unexpected error: %s", stage_id, err_msg, exc_info=True)
                        shot = self._capture_milestone(
                            "error",
                            caption=f"Error in {stage_id}: {err_msg[:80]}",
                            stage=stage_id,
                        )
                        shot_id = shot["id"] if shot else ""
                        shot_url = shot["url"] if shot else ""
                        blocker = {
                            "stage": stage_id,
                            "reason": err_msg,
                            "hint": "Inspect the screenshot or noVNC view, then Retry this stage, Skip it, or Stop.",
                            "screenshot_id": shot_id,
                            "screenshot_url": shot_url,
                            "occurred_at": _utc_iso(),
                        }
                        self._mark_stage_blocked(
                            stage_id,
                            duration_ms,
                            blocker,
                            is_error=True,
                            error_text=err_msg,
                        )
                        self._emit(
                            "error",
                            f"Stage '{stage_id}' failed: {err_msg}",
                            stage=stage_id,
                            screenshot_id=shot_id,
                        )
                        current_idx = self._wait_for_operator(page, current_idx, stage_id)
            finally:
                self._page = None
                try:
                    browser.close()
                except Exception:
                    pass
                self._browser = None

    # --------------------------------------------------------------- Stage 1A

    def _dismiss_cookie_banner(self, page: Any) -> bool:
        """Dismiss EU/GDPR cookie consent overlay (e.g. TrustArc 'Accept all') if visible."""
        for sel in (
            "a:has-text('Accept all')",
            "button:has-text('Accept all')",
            "[role='button']:has-text('Accept all')",
            "text=Accept all",
        ):
            try:
                loc = page.locator(sel).first
                if loc.count() > 0 and loc.is_visible():
                    self._human.click_locator(page, loc, timeout=4000)
                    self._emit("info", f"Dismissed cookie consent banner ({sel})")
                    self._wait(600)
                    return True
            except Exception:
                continue
        return False

    def _stage1_basic(self, page: Any) -> None:
        self._set(detail="Stage 1: Opening page and filling identity fields")
        page_url = site_page_url()
        self._emit("info", f"Navigating to target page ({_safe_url(page_url)})")
        page.goto(page_url, wait_until="domcontentloaded", timeout=90_000)
        self._wait(6000)
        self._human.idle_wander(page)
        self._dismiss_cookie_banner(page)
        shot_open = self._capture_milestone("page_opened", caption="Initial signup page loaded", stage="stage1_basic")
        if shot_open:
            self._emit("info", "Signup page loaded", screenshot_id=shot_open["id"])

        country = (self.profile.get("country") or "United States").strip()
        if not self._select_country(page, country):
            raise _StageBlocked(
                f"Could not select country/territory '{country}'",
                "Pick the country in noVNC, then click Resume. The site may have changed its country list.",
            )

        filled: list[str] = []
        first = (self.profile.get("first_name") or "").strip()
        last = (self.profile.get("last_name") or "").strip()
        email = (self.profile.get("email") or "").strip().lower()

        if first and self._typ(page, SEL_FIRST_NAME, first, "First Name", delay=80):
            filled.append("first_name")
        if last and self._typ(page, SEL_LAST_NAME, last, "Last Name", delay=80):
            filled.append("last_name")
        if email and EMAIL_RE.match(email):
            if self._typ(page, SEL_EMAIL, email, "Email", delay=75):
                filled.append("email")
        else:
            self._emit("warn", "Email address is missing or invalid")

        self._set(filled_fields=filled)
        missing = [f for f in ("first_name", "last_name", "email") if f not in filled]
        if missing:
            raise _StageBlocked(
                f"Stage 1 fields not filled: {', '.join(missing)}",
                "Fill them in noVNC (or fix the task), then click Resume.",
            )
        self._verify_traps_empty(page)
        self._wait(2000)

        # Blur the last input so the site validates the form and renders hCaptcha.
        self._blur_stage1_form(page)
        self._wait(3500)
        shot_filled = self._capture_milestone("stage1_filled", caption="Stage 1 identity fields filled", stage="stage1_basic")
        if shot_filled:
            self._emit("info", f"Stage 1 fields filled ({', '.join(filled) or 'none'})", screenshot_id=shot_filled["id"])
        masked_email = (email[:3] + "***@" + email.split("@", 1)[1]) if "@" in email else ""
        self._set_stage_output(
            "stage1_basic",
            {
                "country": country,
                "email_masked": masked_email,
                "filled_fields": list(filled),
                "form_filled": bool(email and EMAIL_RE.match(email)),
            },
        )

    def _blur_stage1_form(self, page: Any) -> None:
        """Click the form heading (plain text, no links) to blur the last input.

        Never click fixed coordinates here: the window size follows the virtual display, and the
        bottom-right corner holds the site's chat popup with phone and country links.
        """
        try:
            heading = page.locator(SEL_FORM_HEADING).first
            if heading.count() > 0 and heading.is_visible():
                self._human.click_locator(page, heading, timeout=5_000)
                return
        except Exception:
            pass
        try:
            page.keyboard.press("Tab")
        except Exception:
            pass

    def _country_value(self, page: Any) -> str:
        try:
            loc = page.locator(SEL_COUNTRY_VALUE).first
            if loc.count() == 0:
                return ""
            return (loc.inner_text(timeout=2000) or "").strip()
        except Exception:
            return ""

    def _select_country(self, page: Any, country: str, *, attempts: int = 3) -> bool:
        """Open the country menu, click the option whose text is exactly ``country``, and confirm
        the control now shows it. Returns False only after every attempt failed."""
        if self._country_value(page) == country:
            self._emit("info", f"Country/territory already set: {country}")
            return True
        last_err = ""
        for attempt in range(1, attempts + 1):
            self._check_control()
            try:
                ctrl = page.locator(SEL_COUNTRY_CONTROL).first
                ctrl.wait_for(state="visible", timeout=20_000)
                self._human.click_locator(page, ctrl, timeout=10_000)
                options = page.locator(SEL_REACT_SELECT_OPTION)
                options.first.wait_for(state="visible", timeout=8_000)
                opt = options.filter(has_text=re.compile(rf"^\s*{re.escape(country)}\s*$")).first
                if opt.count() == 0:
                    raise RuntimeError(f"no option named '{country}' among {options.count()} options")
                opt.scroll_into_view_if_needed(timeout=5_000)
                self._human.click_locator(page, opt, timeout=8_000)
                self._wait(600)
                shown = self._country_value(page)
                if shown == country:
                    self._emit("info", f"Selected country/territory: {country}")
                    return True
                last_err = f"control shows '{shown or 'nothing'}' after clicking"
            except _StageBlocked:
                raise
            except Exception as exc:
                last_err = str(exc).splitlines()[0][:160]
            self._emit("warn", f"Country selection attempt {attempt}/{attempts} failed: {last_err}")
            try:
                page.keyboard.press("Escape")
            except Exception:
                pass
            self._wait(800 * attempt)
        return False

    def _stage1_form_issues(self, page: Any) -> list[str]:
        """Names of Stage 1 inputs that are empty, which keeps the Verify button disabled."""
        issues: list[str] = []
        if not self._country_value(page):
            issues.append("country")
        for sel, name in ((SEL_FIRST_NAME, "first_name"), (SEL_LAST_NAME, "last_name"), (SEL_EMAIL, "email")):
            try:
                if not (page.locator(sel).first.input_value(timeout=2000) or "").strip():
                    issues.append(name)
            except Exception:
                issues.append(name)
        return issues

    def _repair_stage1_form(self, page: Any, issues: list[str]) -> None:
        if "country" in issues:
            self._select_country(page, (self.profile.get("country") or "United States").strip())
        fields = {
            "first_name": (SEL_FIRST_NAME, "First Name", (self.profile.get("first_name") or "").strip()),
            "last_name": (SEL_LAST_NAME, "Last Name", (self.profile.get("last_name") or "").strip()),
            "email": (SEL_EMAIL, "Email", (self.profile.get("email") or "").strip().lower()),
        }
        for name in issues:
            if name in fields and fields[name][2]:
                sel, label, value = fields[name]
                self._typ(page, sel, value, label, delay=75)

    def _wait_verify_enabled(self, page: Any, timeout_s: float) -> bool:
        deadline = time.monotonic() + timeout_s * max(0.05, self._wait_scale)
        while True:
            try:
                if page.locator(SEL_VERIFY_BUTTON).first.is_enabled(timeout=1500):
                    return True
            except Exception:
                pass
            if time.monotonic() >= deadline:
                return False
            self._check_control()
            self._wait(500)

    def _verify_traps_empty(self, page: Any) -> None:
        try:
            traps = page.locator(f"input[id*='{TRAP_FIELD_MARKER}']").all()
        except Exception:
            return
        dirty: list[str] = []
        checked = 0
        for el in traps:
            try:
                el_id = el.get_attribute("id") or "<unknown>"
                val = el.input_value(timeout=1500) or ""
                checked += 1
                if val:
                    dirty.append(el_id)
            except Exception:
                continue
        if dirty:
            self._emit("warn", f"Warning: hidden trap inputs are non-empty: {dirty}")
        elif checked:
            self._emit("info", f"Verified {checked} off-screen trap inputs remain empty")

    # --------------------------------------------------------------- Stage 1B

    def _captcha_cleared(self, page: Any) -> bool:
        btn_enabled = False
        try:
            btn = page.locator(SEL_VERIFY_BUTTON).first
            if btn.count() > 0:
                btn_enabled = bool(btn.is_enabled(timeout=1500))
        except Exception:
            btn_enabled = False
        return bool(btn_enabled or cs.token_length(page) > 20)

    def _stage1_captcha(self, page: Any) -> None:
        self._set(detail="Stage 1: Solving hCaptcha and submitting email verification")
        auto_captcha = bool(self.options.get("auto_solve_captcha", True)) and bool(self._solver and self._solver.ready)

        # Wait up to 20s for either hCaptcha already cleared or widget to appear
        widget_deadline = time.monotonic() + (20.0 * max(0.05, self._wait_scale))
        appeared = False
        while True:
            self._check_control()
            if self._captcha_cleared(page):
                self._set(captcha_solved=True, captcha_present=False)
                self._emit("success", "hCaptcha already cleared")
                break
            try:
                present = page.locator(CAPTCHA_SELECTOR).count() > 0
            except Exception:
                present = False
            if present:
                appeared = True
                self._set(captcha_present=True)
                self._emit("info", "Detected hCaptcha widget on page")
                break
            if time.monotonic() >= widget_deadline:
                raise _StageBlocked(
                    "hCaptcha widget did not appear and Verify Email button is still disabled",
                    "Inspect the form in noVNC, ensure Stage 1 inputs are valid, then click Resume or Retry stage1_basic.",
                )
            self._wait(500)

        if not self._captcha_cleared(page):
            if not auto_captcha:
                raise _StageBlocked(
                    "hCaptcha requires manual completion (auto-solve disabled)",
                    "Complete the hCaptcha challenge in noVNC, then click Resume.",
                )

            solved = False
            for attempt in range(1, CAPTCHA_ATTEMPTS + 1):
                self._check_control()
                self._emit("info", f"Starting automated hCaptcha solve attempt {attempt}/{CAPTCHA_ATTEMPTS}")
                if self._solve_with_agent(page):
                    solved = True
                    break
                if attempt < CAPTCHA_ATTEMPTS:
                    self._wait(1500)

            if not solved and not self._captcha_cleared(page):
                raise _StageBlocked(
                    f"Automated hCaptcha solver did not pass after {CAPTCHA_ATTEMPTS} attempts",
                    "Complete the hCaptcha challenge manually in noVNC, then click Resume.",
                )

        self._set(captcha_solved=True, captcha_present=False)
        shot_cleared = self._capture_milestone(
            "captcha_cleared",
            caption="hCaptcha cleared before Verify Email",
            stage="stage1_captcha",
        )
        self._emit(
            "success",
            "hCaptcha solved; clicking Verify my email",
            screenshot_id=shot_cleared["id"] if shot_cleared else "",
        )

        self._set(detail="Stage 1: Clicking Verify my email (#verifyMyEmail)")
        if not self._wait_verify_enabled(page, 5.0):
            # The token is there but the form is not valid yet: say which field, fix it once.
            issues = self._stage1_form_issues(page)
            if issues:
                self._emit("warn", f"Verify my email is disabled; empty fields: {', '.join(issues)}. Refilling them")
                self._repair_stage1_form(page, issues)
            if not self._wait_verify_enabled(page, 10.0) and cs.token_length(page) <= 20 and auto_captcha:
                self._emit("warn", "hCaptcha token is gone (expired or reset); solving it again")
                self._solve_with_agent(page)
            if not self._wait_verify_enabled(page, 10.0):
                issues = self._stage1_form_issues(page)
                if cs.token_length(page) <= 20:
                    reason = "hCaptcha token expired before Verify my email could be clicked"
                elif issues:
                    reason = f"Verify my email stays disabled; empty fields: {', '.join(issues)}"
                else:
                    reason = "Verify my email stays disabled although the form looks complete"
                raise _StageBlocked(reason, "Check the form in noVNC, then click Retry stage1_captcha or Resume.")
        self._verify_ts_ms = int(time.time() * 1000) - 5000
        self._human.pause(280, 700)
        self._human.click_locator(page, page.locator(SEL_VERIFY_BUTTON).first, timeout=15_000)
        self._emit("info", "Clicked #verifyMyEmail; waiting for verification email")
        self._wait(6000)
        self._capture_milestone(
            "verify_email_clicked",
            caption="Clicked Verify my email button",
            stage="stage1_captcha",
        )
        self._set_stage_output(
            "stage1_captcha",
            {
                "captcha_cleared": True,
                "verify_email_clicked": True,
                "verify_ts_ms": self._verify_ts_ms,
            },
        )

    def _solve_with_agent(self, page: Any) -> bool:
        if self._captcha_cleared(page):
            self._set(captcha_solved=True, captcha_present=False)
            return True

        # Only treat an already-visible, open challenge frame as active; hCaptcha
        # pre-mounts a hidden `frame=challenge` iframe before the checkbox is clicked.
        challenge_frame = cs.find_open_challenge_frame(page)
        if challenge_frame is None or (
            cs.tile_count(challenge_frame) == 0 and not cs.has_canvas_challenge(challenge_frame)
        ):
            if not cs.wait_for_checkbox(page, timeout=CHECKBOX_WAIT_SECONDS * max(0.05, self._wait_scale)):
                self._emit("warn", f"hCaptcha checkbox did not render within {CHECKBOX_WAIT_SECONDS:.0f}s")
                return False
            if not cs.click_checkbox(page):
                self._emit("warn", "Failed to click hCaptcha checkbox")
                return False
            self._emit("info", "Clicked hCaptcha checkbox; polling up to 20s for token or image challenge")
            poll_deadline = time.monotonic() + (20.0 * max(0.05, self._wait_scale))
            challenge_frame = None
            while True:
                self._check_control()
                if self._captcha_cleared(page):
                    self._set(captcha_solved=True, captcha_present=False)
                    self._emit("success", "hCaptcha passed directly after checkbox click")
                    return True
                cand = cs.find_open_challenge_frame(page)
                if cand is not None:
                    challenge_frame = cand
                    if cs.tile_count(cand) > 0 or cs.has_canvas_challenge(cand):
                        break
                if time.monotonic() >= poll_deadline:
                    if challenge_frame is not None:
                        break
                    self._emit("warn", "hCaptcha challenge frame did not become visible within 20s")
                    return False
                self._wait(400)

        # Wait cleanly for tiles to render before invoking the Vision API solver
        _, tile_count = cs.wait_for_tiles(challenge_frame, timeout=10.0 * max(0.05, self._wait_scale))
        if tile_count == 0 and cs.has_canvas_challenge(challenge_frame):
            self._emit("info", "hCaptcha opened an interactive canvas challenge; clicking refresh to request a tile grid")
            if cs.click_refresh(challenge_frame):
                self._wait(1500)
                _, tile_count = cs.wait_for_tiles(challenge_frame, timeout=8.0 * max(0.05, self._wait_scale))
        if tile_count == 0:
            if self._captcha_cleared(page):
                self._set(captcha_solved=True, captcha_present=False)
                self._emit("success", "hCaptcha cleared while waiting for tiles")
                return True
            if cs.has_canvas_challenge(challenge_frame):
                self._capture_milestone(
                    "captcha_canvas",
                    caption="hCaptcha served non-tile canvas challenge",
                    stage="stage1_captcha",
                )
                self._emit("warn", "hCaptcha served a canvas/drag challenge (not a tile grid); manual completion needed")
            else:
                self._emit("warn", "hCaptcha challenge frame is visible but tiles did not render yet")
            return False

        shot_chal = self._capture_milestone(
            "captcha_challenge",
            caption=f"hCaptcha image challenge opened ({tile_count} tiles)",
            stage="stage1_captcha",
        )
        outcome: dict[str, Any] = {}

        # Acquire shared solver lock while staying responsive to stop/pause/commands every 0.25s.
        acquired = False
        waited_logged = False
        while not acquired:
            self._check_control()
            self._commands.serve(idle=0.0)
            if self._captcha_cleared(page):
                self._set(captcha_solved=True, captcha_present=False)
                return True
            acquired = _CAPTCHA_SOLVER_LOCK.acquire(timeout=0.25)
            if not acquired and not waited_logged:
                waited_logged = True
                self._emit("info", "Waiting for shared hCaptcha solver lock (another session is solving)")

        try:
            self._check_control()
            if self._captcha_cleared(page):
                self._set(captcha_solved=True, captcha_present=False)
                return True

            self._bridge.bind(page)
            self._emit(
                "info",
                f"Challenge ready ({tile_count} tiles); dispatching to Vision API solver",
                screenshot_id=shot_chal["id"] if shot_chal else "",
            )

            def _run_solver() -> None:
                try:
                    outcome.update(self._solver.solve(on_event=self._emit))
                except Exception as exc:
                    outcome["error"] = str(exc)[:300]
                    self._emit("error", f"Captcha solver exception: {exc}")

            worker = threading.Thread(
                target=_run_solver,
                name=f"captcha-solver-{self.task_id[:6]}",
                daemon=True,
            )
            worker.start()
            try:
                while worker.is_alive():
                    self._check_control()
                    self._bridge.commands.serve(idle=0.12)
                    self._commands.serve(idle=0.05)
            except BaseException:
                # Stop / pause / stage jump: tell the solver thread to give up before its next
                # Vision API call instead of letting it run against a dead page.
                cancelled = getattr(self._bridge, "cancelled", None)
                if cancelled is not None:
                    cancelled.set()
                raise
            worker.join(timeout=5)
        finally:
            _CAPTCHA_SOLVER_LOCK.release()

        if outcome.get("solved") or self._captcha_cleared(page):
            self._set(captcha_solved=True, captcha_present=False)
            self._emit("success", "hCaptcha verified successfully")
            return True
        self._emit("warn", "Captcha solver attempt did not clear hCaptcha")
        return False

    # --------------------------------------------------------------- Stage 1C

    def _stage1_email(self, page: Any) -> None:
        self._set(detail="Stage 1: Waiting for verification email link")
        email = (self.profile.get("email") or "").strip().lower()
        auto_mail = bool(self.options.get("auto_email_verify", True)) and (self._mail is not None)

        # If Stage 2 password page is already open, no need to re-fetch email
        try:
            if page.locator("input[name='password']").count() > 0:
                self._emit("info", "Stage 2 account page is already loaded; skipping link lookup")
                self._capture_milestone("email_already_verified", caption="Stage 2 already active", stage="stage1_email")
                self._set_stage_output(
                    "stage1_email",
                    {
                        "has_verification_link": True,
                        "link_host": urlparse(page.url or "").netloc or "active-page",
                        "stage2_loaded": True,
                    },
                )
                return
        except Exception:
            pass

        link = ""
        with self._lock:
            if self._manual_link:
                link = self._manual_link
                self._manual_link = ""
                self._manual_link_event.clear()

        if not link and auto_mail:
            self._emit("info", "Polling mailbox for verification email link")
            box: dict[str, Any] = {"link": "", "error": ""}

            def _poll_mail() -> None:
                try:
                    # Use stage1_captcha verify timestamp when available; otherwise look back 30m (link TTL).
                    cap_out = self._get_stage_output("stage1_captcha")
                    ts_ms = int(cap_out.get("verify_ts_ms") or self._verify_ts_ms or 0)
                    since_arg = str(ts_ms) if ts_ms else "1800"
                    box["link"] = self._mail.wait_for_verification_link(email, since=since_arg, timeout=240)
                except Exception as exc:
                    box["error"] = str(exc)[:240]

            t = threading.Thread(target=_poll_mail, name="mailhub-wait", daemon=True)
            t.start()
            while t.is_alive():
                self._check_control()
                with self._lock:
                    if self._manual_link:
                        link = self._manual_link
                        self._manual_link = ""
                        self._manual_link_event.clear()
                        break
                self._commands.serve(idle=0.2)
            if not link:
                if box["link"]:
                    link = box["link"]
                elif box["error"]:
                    self._emit("warn", f"Mailbox poll error: {box['error']}")

        if not link:
            self._set_stage_output(
                "stage1_email",
                {"has_verification_link": False, "stage2_loaded": False},
            )
            raise _StageBlocked(
                "Missing verification link: no verification email link received from mailbox or pasted",
                "Run stage1_captcha to trigger a fresh verification email, or paste the verification link in the panel.",
            )

        self._verification_link = link
        safe = _safe_url(link) or "<verification-link>"
        self._set(detail="Stage 1: Opening verification link")
        self._emit("info", f"Opening verification link ({safe})")
        page.goto(link, wait_until="domcontentloaded", timeout=90_000)

        # Wait for Stage 2 password input
        end = time.monotonic() + (35.0 * max(0.05, self._wait_scale))
        loaded = False
        while True:
            self._check_control()
            try:
                if page.locator("input[name='password']").count() > 0:
                    loaded = True
                    break
            except Exception:
                pass
            if time.monotonic() >= end:
                break
            self._wait(800)

        self._wait(1500)
        shot = self._capture_milestone(
            "email_link_opened",
            caption="Opened verification link for Stage 2",
            stage="stage1_email",
        )
        if not loaded:
            self._set_stage_output(
                "stage1_email",
                {"has_verification_link": True, "link_host": urlparse(link).netloc, "stage2_loaded": False},
            )
            raise _StageBlocked(
                "Stage 2 account form (input[name='password']) did not appear after opening verification link",
                "Check if the verification link expired (30-minute limit) or inspect noVNC, then provide a fresh link or Retry.",
            )
        self._set_stage_output(
            "stage1_email",
            {
                "has_verification_link": True,
                "link_host": urlparse(link).netloc,
                "stage2_loaded": True,
            },
        )
        self._emit(
            "success",
            "Verification link opened and Stage 2 account page loaded",
            screenshot_id=shot["id"] if shot else "",
        )

    # --------------------------------------------------------------- Stage 2A

    def _fill_alternate_name(self, page: Any) -> None:
        """Fill #alternateName, which the account page shows for some billing countries (e.g. China).

        The field is required when shown and accepts English letters and spaces only, so a
        blank value keeps Continue disabled. Falls back to "<first> <last>".
        """
        loc = page.locator(SEL_ALTERNATE_NAME).first
        try:
            if loc.count() == 0 or not loc.is_visible(timeout=1500):
                return
            if (loc.input_value(timeout=2000) or "").strip():
                return
        except Exception:
            return
        raw = str(self.profile.get("alternate_name") or "").strip() or (
            f"{self.profile.get('first_name') or ''} {self.profile.get('last_name') or ''}"
        )
        value = " ".join(re.sub(r"[^A-Za-z ]", " ", raw).split())[:200]
        if not value:
            self._emit("warn", "Alternate Name is required but no English name is available; fill it in noVNC")
            return
        self._typ(page, SEL_ALTERNATE_NAME, value, "Alternate Name")

    def _fill_department_name(self, page: Any) -> None:
        """Fill Department Name and Job Title when the account page shows them.

        Some countries (e.g. Japan) render both and require Department Name; leaving it blank
        keeps Continue disabled. Uses profile ``department_name`` / ``job_title`` or the defaults.
        """
        filled = False
        for selector, key, default, label in (
            (SEL_DEPARTMENT_NAME, "department_name", DEFAULT_DEPARTMENT_NAME, "Department Name"),
            (SEL_JOB_TITLE, "job_title", DEFAULT_JOB_TITLE, "Job Title"),
        ):
            loc = page.locator(selector).first
            try:
                if loc.count() == 0 or not loc.is_visible(timeout=1500):
                    continue
                if (loc.input_value(timeout=2000) or "").strip():
                    continue  # keep what is there (an earlier attempt or the operator)
            except Exception:
                continue
            value = str(self.profile.get(key) or "").strip()[:120] or default
            filled = self._typ(page, selector, value, label) or filled
        if filled:
            # Blur the last field so the site re-validates and enables Continue.
            try:
                page.keyboard.press("Tab")
            except Exception:
                pass

    @staticmethod
    def _region_selected(page: Any, home_region: str) -> bool:
        try:
            current = page.locator(
                "[class*='control']:has(#react-select-3-input) [class*='singleValue']"
            ).first
            return current.count() > 0 and current.inner_text(timeout=2000).strip() == home_region
        except Exception:
            return False

    def _recheck_account_name(self, page: Any, account_name: str) -> None:
        """Re-run the site's account-name availability check.

        After a retry the check can stay stale and keep Continue disabled with no message.
        Typing the same name again does not re-run it; a different name and then the
        original does.
        """
        self._emit("info", "Continue disabled; re-running the account name availability check")
        for value in (account_name + "x", account_name):
            self._typ(page, "#accountNameInput", value, "Account Name")
            try:
                self._human.click_locator(page, page.locator("input[name='matchPassword']").first, timeout=5000)
            except Exception:
                pass
            self._wait(2500)

    def _stage2_account(self, page: Any) -> None:
        self._set(detail="Stage 2: Filling password, account name, and home region")
        self._dismiss_cookie_banner(page)
        pw = str(self.profile.get("password") or "")
        if not pw:
            raise _StageBlocked(
                "Task profile is missing a Stage 2 password",
                "Update the task with a valid password, then retry stage2_account.",
            )

        self._fill_alternate_name(page)
        self._typ_if_changed(page, "input[name='password']", pw, "Password", redact=True, delay=80, mode="complex")
        self._typ_if_changed(
            page, "input[name='matchPassword']", pw, "Confirm Password", redact=True, delay=80, mode="complex"
        )

        acct_type = str(self.profile.get("account_type") or "Individual").strip().lower()
        radio_sel = "#corporate-customer-radio" if acct_type.startswith("corp") else "#individual-customer-radio"
        try:
            self._human.click_locator(page, page.locator(radio_sel).first, timeout=8000)
            self._emit("info", f"Selected account type: {'Corporate' if 'corp' in radio_sel else 'Individual'}")
        except Exception as exc:
            self._emit("warn", f"Account type selection failed: {str(exc)[:120]}")

        self._fill_department_name(page)

        account_name = str(self.profile.get("account_name") or "").strip()
        if account_name:
            self._typ_if_changed(page, "#accountNameInput", account_name, "Account Name")

        home_region = str(self.profile.get("home_region") or "US West (San Jose)").strip()
        if self._region_selected(page, home_region):
            self._emit("info", f"Home region already selected: {home_region}")
        else:
            r_query = region_search_query(home_region)
            try:
                self._human.click_locator(
                    page, page.locator("[class*='control']:has(#react-select-3-input)").first, timeout=8000
                )
                self._wait(500)
                self._human.type_text(page, None, r_query, base_delay_ms=75)
                self._wait(1200)
                opt = page.locator(f"[class*='-option']:has-text('{r_query}')").first
                if opt.count() == 0:
                    opt = page.locator("[class*='-option']").first
                self._human.click_locator(page, opt, timeout=8000)
                self._emit("info", f"Selected home region: {home_region} (query={r_query})")
            except Exception as exc:
                self._emit("warn", f"Home region selection failed: {str(exc)[:140]}")

        self._tick_box(
            page,
            ["label:has-text('home region cannot be changed')"],
            "home region acknowledgement checkbox",
        )
        self._wait(2000)
        shot_filled = self._capture_milestone(
            "account_filled",
            caption="Stage 2 account form filled",
            stage="stage2_account",
        )

        errors = self._errs(page)
        if errors:
            self._emit("warn", f"Account page validation messages: {'; '.join(errors[:3])}")

        cont = page.locator("button:has-text('Continue')").first
        if cont.is_disabled(timeout=6000) and account_name:
            self._recheck_account_name(page, account_name)
        if cont.is_disabled(timeout=6000):
            raise _StageBlocked(
                f"Account page Continue button is disabled: {'; '.join(errors[:3]) or 'check account fields'}",
                "Check Alternate Name (English letters only), Department Name / Job Title (required for some countries), "
                "account name availability, password rules and the region acknowledgement in noVNC, then click Resume.",
            )

        self._human.pause(220, 560)
        self._human.click_locator(page, cont, timeout=10_000)
        self._emit(
            "info",
            "Clicked Continue on account page",
            screenshot_id=shot_filled["id"] if shot_filled else "",
        )

        end = time.monotonic() + (30.0 * max(0.05, self._wait_scale))
        reached_address = False
        while True:
            self._check_control()
            try:
                if page.locator("#address1").count() > 0:
                    reached_address = True
                    break
            except Exception:
                pass
            if time.monotonic() >= end:
                break
            self._wait(800)

        self._wait(1500)
        self._capture_milestone("account_continued", caption="Proceeded to address page", stage="stage2_account")
        if not reached_address:
            after_errs = self._errs(page)
            raise _StageBlocked(
                f"Address form (#address1) did not appear after clicking Continue: {'; '.join(after_errs[:3]) or 'timed out'}",
                "Check the account page in noVNC for server-side errors, then click Resume or Retry stage2_account.",
            )
        self._set_stage_output(
            "stage2_account",
            {
                "account_type": "Corporate" if "corp" in radio_sel else "Individual",
                "account_name": account_name,
                "home_region": home_region,
                "address_page_loaded": True,
            },
        )

    # --------------------------------------------------------------- Stage 2B

    def _stage2_address(self, page: Any) -> None:
        self._set(detail="Stage 2: Filling billing address and phone number")

        addr1 = str(self.profile.get("address_line1") or "").strip()
        addr2 = str(self.profile.get("address_line2") or "").strip()
        city = str(self.profile.get("city") or "").strip()
        state_name = str(self.profile.get("state_province") or "").strip()
        zipcode = str(self.profile.get("postal_code") or "").strip()
        county = str(self.profile.get("county") or "").strip()
        phone = re.sub(r"[^\d+]", "", str(self.profile.get("phone") or "").strip())

        if addr1:
            self._typ(page, "#address1", addr1, "Address Line 1")
        if addr2:
            try:
                if page.locator("#address2").count() > 0:
                    self._typ(page, "#address2", addr2, "Address Line 2")
            except Exception:
                pass
        if city:
            self._typ(page, "#city", city, "City")
        if zipcode:
            self._typ(page, "#postalcode", zipcode, "Postal Code")
        if county:
            try:
                if page.locator("#county").count() > 0:
                    self._typ(page, "#county", county, "County")
            except Exception:
                pass
        if phone:
            clean_phone = phone.lstrip("+")
            self._typ(page, "#phoneNumber", clean_phone, "Phone Number", redact=True, delay=85, mode="phone")

        if state_name:
            try:
                sel4 = page.locator("[class*='control']:has(#react-select-4-input)").first
                if sel4.count() > 0:
                    self._human.click_locator(page, sel4, timeout=6000)
                    self._wait(500)
                    self._human.type_text(page, None, state_name, base_delay_ms=75)
                    self._wait(1200)
                    self._human.click_locator(
                        page, page.locator(f"[class*='-option']:has-text('{state_name}')").first, timeout=6000
                    )
                    self._emit("info", f"Selected state/province: {state_name}")
                else:
                    for alt in ("#state", "#province", "input[name*='state' i]", "input[name*='province' i]"):
                        if page.locator(alt).count() > 0:
                            self._typ(page, alt, state_name, "State/Province")
                            break
            except Exception as exc:
                self._emit("warn", f"State/province selection failed: {str(exc)[:140]}")

        self._wait(2000)
        shot_filled = self._capture_milestone(
            "address_filled",
            caption="Stage 2 address and phone filled",
            stage="stage2_address",
        )
        errors = self._errs(page)
        if errors:
            self._emit("warn", f"Address page validation messages: {'; '.join(errors[:3])}")

        cont = page.locator("button:has-text('Continue')").last
        if cont.is_disabled(timeout=6000):
            raise _StageBlocked(
                f"Address page Continue button is disabled: {'; '.join(errors[:3]) or 'check billing address fields'}",
                "Verify billing address and phone number in noVNC, then click Resume.",
            )

        self._human.pause(220, 560)
        self._human.click_locator(page, cont, timeout=10_000)
        self._emit(
            "info",
            "Clicked Continue on address page; waiting for payment step",
            screenshot_id=shot_filled["id"] if shot_filled else "",
        )

        end = time.monotonic() + (30.0 * max(0.05, self._wait_scale))
        reached_payment = False
        while True:
            self._check_control()
            try:
                if page.locator("button:has-text('Add payment verification method')").count() > 0:
                    reached_payment = True
                    break
            except Exception:
                pass
            if time.monotonic() >= end:
                break
            self._wait(800)

        self._wait(1500)
        self._capture_milestone("address_continued", caption="Proceeded to payment step", stage="stage2_address")
        if not reached_payment:
            after_errs = self._errs(page)
            raise _StageBlocked(
                f"Payment button did not appear after address Continue: {'; '.join(after_errs[:3]) or 'timed out'}",
                "Check address validation in noVNC, then click Resume or Retry stage2_address.",
            )
        self._set_stage_output(
            "stage2_address",
            {
                "city": city,
                "state_province": state_name,
                "postal_code": zipcode,
                "payment_step_loaded": True,
            },
        )

    # --------------------------------------------------------------- Stage 3A

    def _find_in_any_frame(
        self,
        page: Any,
        selectors: tuple[str, ...] | list[str],
        *,
        visible_only: bool = True,
    ) -> tuple[Any | None, Any | None, str]:
        """Search `page` and all attached non-captcha frames for the first matching locator."""
        targets: list[Any] = [page]
        try:
            for fr in list(page.frames):
                if fr is not page and cs.is_frame_attached(fr):
                    try:
                        fu = (fr.url or "").lower()
                    except Exception:
                        fu = ""
                    if "hcaptcha" in fu or "recaptcha" in fu:
                        continue
                    targets.append(fr)
        except Exception:
            pass

        for target in targets:
            for sel in selectors:
                try:
                    loc = target.locator(sel).first
                    if loc.count() <= 0:
                        continue
                    if not visible_only:
                        return (target, loc, sel)
                    if loc.is_visible():
                        return (target, loc, sel)
                except Exception:
                    continue
        return (None, None, "")

    def _detect_site_error_banner(self, page: Any) -> str | None:
        """Detect explicit rate-limit / forbidden / session error banners on page or modal frames."""
        targets: list[Any] = [page]
        try:
            for fr in list(page.frames):
                if fr is not page and cs.is_frame_attached(fr):
                    try:
                        fu = (fr.url or "").lower()
                    except Exception:
                        fu = ""
                    if "hcaptcha" in fu or "recaptcha" in fu:
                        continue
                    targets.append(fr)
        except Exception:
            pass

        for target in targets:
            try:
                body_loc = target.locator("body").first
                if body_loc.count() <= 0:
                    continue
                body_txt = (body_loc.inner_text(timeout=1000) or "")[:3000]
            except Exception:
                continue
            low = body_txt.lower()
            for pat in SITE_ERROR_PATTERNS:
                if pat in low:
                    for line in body_txt.splitlines():
                        cleaned = line.strip()
                        if cleaned and pat in cleaned.lower():
                            return cleaned[:220]
                    return pat
        return None

    def _validate_stage_prerequisites(self, page: Any, stage_id: str) -> None:
        """Verify that required outputs from the previous stage exist before running `stage_id`."""
        if stage_id == "stage1_basic":
            return

        if stage_id == "stage1_captcha":
            basic_out = self._get_stage_output("stage1_basic")
            if basic_out.get("form_filled"):
                return
            if self._captcha_cleared(page):
                return
            try:
                if page.locator(CAPTCHA_SELECTOR).count() > 0:
                    return
                email_loc = page.locator(SEL_EMAIL).first
                if email_loc.count() > 0 and (email_loc.input_value(timeout=1500) or "").strip():
                    return
            except Exception:
                pass
            raise _StageBlocked(
                "Missing required output from stage1_basic: Stage 1 identity form is not filled",
                "Run stage1_basic first so email and identity fields are populated before solving hCaptcha.",
            )

        if stage_id == "stage1_email":
            # stage1_email itself validates whether a verification link is available (mailhub / manual / active Stage 2)
            return

        if stage_id == "stage2_account":
            try:
                if page.locator("input[name='password']").count() > 0:
                    return
            except Exception:
                pass
            if self._verification_link:
                safe = _safe_url(self._verification_link) or "<verification-link>"
                self._emit("info", f"Using verification link output from stage1_email ({safe})")
                page.goto(self._verification_link, wait_until="domcontentloaded", timeout=90_000)
                end = time.monotonic() + (25.0 * max(0.05, self._wait_scale))
                while time.monotonic() < end:
                    self._check_control()
                    try:
                        if page.locator("input[name='password']").count() > 0:
                            return
                    except Exception:
                        pass
                    self._wait(600)
            raise _StageBlocked(
                "Missing required output from stage1_email: no verification link available and Stage 2 account page is not open",
                "Run stage1_email to fetch the verification email link, or paste the verification link in the panel first.",
            )

        if stage_id == "stage2_address":
            try:
                if page.locator("#address1").count() > 0:
                    return
            except Exception:
                pass
            acct_out = self._get_stage_output("stage2_account")
            if not acct_out.get("address_page_loaded"):
                raise _StageBlocked(
                    "Missing required output from stage2_account: address form (#address1) is not open",
                    "Complete stage2_account first so the billing address form is loaded.",
                )
            return

        if stage_id == "stage3_payment":
            addr_out = self._get_stage_output("stage2_address")
            if addr_out.get("payment_step_loaded"):
                return
            pframe, _ = self._inspect_payment_frames(page)
            if pframe is not None:
                return
            _, cc_loc, _ = self._find_in_any_frame(page, CREDIT_CARD_BUTTON_SELECTORS)
            if cc_loc is not None:
                return
            _, ctrl_loc, _ = self._find_in_any_frame(
                page,
                (
                    "button:has-text('Add payment verification method')",
                    "#ps-success-close-button",
                    "#startMyTrialBtn",
                ),
            )
            if ctrl_loc is not None:
                return
            raise _StageBlocked(
                "Missing required output from stage2_address: payment verification step is not open",
                "Complete stage2_address first so the payment verification button is visible.",
            )

        if stage_id == "stage3_submit":
            pay_out = self._get_stage_output("stage3_payment")
            if pay_out.get("payment_verified"):
                return
            try:
                btn = page.locator("#startMyTrialBtn").first
                if btn.count() > 0 and btn.is_visible():
                    return
            except Exception:
                pass
            raise _StageBlocked(
                "Missing required output from stage3_payment: payment has not been verified and #startMyTrialBtn is not visible",
                "Complete stage3_payment first (or verify payment manually in noVNC) before final submission.",
            )

    @staticmethod
    def _frame_mentions(target: Any, markers: tuple[str, ...]) -> bool:
        """True when the visible text of ``target`` (page or frame) contains any marker."""
        if target is None:
            return False
        try:
            body = target.locator("body").first
            text = (body.inner_text(timeout=1500) or "").lower() if body.count() > 0 else ""
        except Exception:
            return False
        return any(m in text for m in markers)

    @staticmethod
    def _payment_hint(reason: str, default: str) -> str:
        return PAYMENT_ATTEMPT_LIMIT_HINT if reason == PAYMENT_ATTEMPT_LIMIT_REASON else default

    def _payment_dialog_open(self, page: Any) -> bool:
        """True once the Pay dialog's payment-service iframe is attached, even while it is still loading."""
        try:
            frames = list(page.frames)
        except Exception:
            return False
        for fr in frames:
            try:
                url = (fr.url or "").lower()
            except Exception:
                continue
            if "paymentservice" in url or site_payment_host() in url:
                return True
        return False

    def _inspect_payment_frames(self, page: Any) -> tuple[Any | None, str | None]:
        """Return (payment_frame, error_reason) using native Frame & Locator checks."""
        err_target, err_close, _ = self._find_in_any_frame(page, ("#ps-error-close-button",))
        if err_close is not None:
            if self._frame_mentions(err_target, PAYMENT_ATTEMPT_LIMIT_MARKERS):
                return (None, PAYMENT_ATTEMPT_LIMIT_REASON)
            return (None, "Payment card declined or rejected by CyberSource")

        try:
            frames = list(page.frames)
        except Exception:
            frames = []

        for frame in frames:
            if frame == page.main_frame:
                continue
            try:
                f_url = (frame.url or "").lower()
            except Exception:
                f_url = ""

            if f_url.startswith("chrome-error://") or f_url.startswith("about:neterror"):
                return (None, "Payment iframe failed to load (proxy cannot reach payment host)")

            # Skip unrelated captcha frames when scanning for payment form or frame errors
            if "hcaptcha" in f_url or "recaptcha" in f_url:
                continue

            try:
                if frame.locator("#card_number").count() > 0 or frame.locator("#bill_to_forename").count() > 0:
                    return (frame, None)
            except Exception:
                continue

            # Check if a non-main payment frame rendered a browser/proxy network error document
            try:
                body_loc = frame.locator("body").first
                if body_loc.count() > 0:
                    body_txt = (body_loc.inner_text(timeout=1000) or "").lower()
                    if any(marker in body_txt for marker in PAYMENT_NET_ERROR_MARKERS):
                        return (None, "Payment iframe failed to load (proxy cannot reach payment host)")
            except Exception:
                continue

        return (None, None)

    def _wait_for_payment_form_ready(
        self,
        page: Any,
        pframe: Any,
        brand_info: dict[str, str],
    ) -> Any:
        """Wait until the CyberSource iframe finishes rendering card brand & card number inputs.

        CyberSource embedded checkout briefly shows a blank/redirecting iframe where
        `#bill_to_forename` or an intermediate DOM node exists before `#card_type_00X`
        and `#card_number` are interactive. Polling until both are visible prevents
        silently skipping cardholder name or card brand selection.
        """
        code = brand_info["code"]
        label_sel = f"label[for='card_type_{code}']"
        radio_sel = brand_info["selector"]
        deadline = time.monotonic() + (20.0 * max(0.05, self._wait_scale))
        active = pframe
        while True:
            self._check_control()
            fresh, frame_err = self._inspect_payment_frames(page)
            if frame_err:
                raise _StageBlocked(
                    frame_err,
                    self._payment_hint(
                        frame_err,
                        "Switch the task proxy if the payment host is unreachable, then click Retry on stage3_payment.",
                    ),
                )
            if fresh is not None:
                active = fresh
            try:
                num_loc = active.locator("#card_number").first
                brand_loc = active.locator(label_sel).first
                radio_loc = active.locator(radio_sel).first
                num_ready = num_loc.count() > 0 and num_loc.is_visible(timeout=500)
                brand_ready = (
                    (brand_loc.count() > 0 and brand_loc.is_visible(timeout=500))
                    or (radio_loc.count() > 0 and radio_loc.is_visible(timeout=500))
                )
                if num_ready and brand_ready:
                    return active
            except Exception:
                pass
            if time.monotonic() >= deadline:
                return active
            self._wait(400)

    def _select_card_brand(self, pframe: Any, brand_info: dict[str, str]) -> None:
        """Select CyberSource card brand radio via its visible label and verify selection."""
        code = brand_info["code"]
        label_sel = f"label[for='card_type_{code}']"
        radio_sel = brand_info["selector"]

        deadline = time.monotonic() + (12.0 * max(0.05, self._wait_scale))
        while True:
            self._check_control()
            try:
                if pframe.locator(label_sel).first.count() > 0 or pframe.locator(radio_sel).first.count() > 0:
                    break
            except Exception:
                pass
            if time.monotonic() >= deadline:
                raise _StageBlocked(
                    f"Card brand selector ({label_sel} / {radio_sel}) did not appear in CyberSource payment frame",
                    "Inspect the payment modal in noVNC and retry stage3_payment.",
                )
            self._wait(300)

        radio_loc = pframe.locator(radio_sel).first
        selected = False

        try:
            label_loc = pframe.locator(label_sel).first
            if label_loc.count() > 0:
                self._human.click_locator(self._page or pframe, label_loc, timeout=8000)
                self._wait(250)
                if radio_loc.count() > 0:
                    try:
                        selected = bool(radio_loc.is_checked(timeout=1500))
                    except Exception:
                        selected = True
                else:
                    selected = True
                if selected:
                    self._emit("info", f"Selected card brand: {brand_info['label']} via {label_sel}")
                    return
                self._emit("warn", f"Clicked {label_sel} but {radio_sel} stayed unchecked; trying radio fallback")
        except Exception as exc:
            self._emit("warn", f"Card brand label click ({label_sel}) failed: {str(exc)[:120]}")

        try:
            if radio_loc.count() > 0:
                radio_loc.scroll_into_view_if_needed(timeout=4000)
                radio_loc.check(force=True, timeout=8000)
                self._wait(250)
                try:
                    selected = bool(radio_loc.is_checked(timeout=1500))
                except Exception:
                    selected = True
                if selected:
                    self._emit("info", f"Selected card brand: {brand_info['label']} via fallback radio {radio_sel}")
                    return
        except Exception as exc:
            self._emit("warn", f"Card brand fallback check ({radio_sel}) failed: {str(exc)[:120]}")

        raise _StageBlocked(
            f"Unable to select card brand {brand_info['label']} ({radio_sel}) in CyberSource payment frame",
            "Select the card brand manually in noVNC or retry stage3_payment.",
        )

    def _stage3_payment(self, page: Any) -> None:
        self._set(detail="Stage 3: Completing payment verification (CyberSource)")
        auto_pay = bool(self.options.get("auto_submit_payment", True)) and (self.card is not None)

        if not auto_pay:
            # If user already verified payment manually, allow stage to succeed
            try:
                close_btn = page.locator("#ps-success-close-button").first
                if close_btn.count() > 0 and close_btn.is_visible():
                    self._human.click_locator(page, close_btn, timeout=10_000)
                    self._capture_milestone("payment_verified", caption="Payment verified manually", stage="stage3_payment")
                    return
                trial_btn = page.locator("#startMyTrialBtn").first
                if trial_btn.count() > 0 and trial_btn.is_visible():
                    self._emit("info", "Final submit button visible; assuming payment already completed")
                    return
            except Exception:
                pass
            raise _StageBlocked(
                "Automatic payment entry is disabled or no card is assigned",
                "Complete payment verification manually in noVNC, then click Resume or Skip.",
            )

        card = self.card or {}
        brand = str(card.get("brand") or "visa").lower()
        brand_info = CARD_BRANDS.get(brand, CARD_BRANDS["visa"])
        last4 = str(card.get("number") or "")[-4:]
        self._emit(
            "info",
            f"Preparing payment card: {brand_info['label']} ending in {last4} ({card.get('exp_month')}/{card.get('exp_year')})",
        )

        # Open payment modal & credit card form if not already open (supports clean retry)
        pframe, frame_err = self._inspect_payment_frames(page)
        if frame_err:
            raise _StageBlocked(
                frame_err,
                self._payment_hint(
                    frame_err, "Switch the task proxy or inspect the payment modal in noVNC, then retry stage3_payment."
                ),
            )

        if pframe is None:
            cc_target, cc_btn, cc_sel = self._find_in_any_frame(page, CREDIT_CARD_BUTTON_SELECTORS)
            if cc_btn is None:
                add_btn = page.locator("button:has-text('Add payment verification method')").first
                if add_btn.count() > 0:
                    add_btn.scroll_into_view_if_needed(timeout=5000)
                    if add_btn.is_disabled(timeout=4000):
                        site_err = self._detect_site_error_banner(page)
                        if site_err:
                            raise _StageBlocked(
                                f"Site returned error before opening payment modal: {site_err}",
                                "Switch proxy IP or wait before retrying stage3_payment.",
                            )
                    self._human.click_locator(page, add_btn, timeout=15_000)
                    self._emit("info", "Clicked 'Add payment verification method'")
                    self._wait(1500)

                # Poll across top page + all modal frames for Credit Card button, direct card form,
                # crashed iframe (proxy block), or explicit site error banner (e.g. Forbidden/rate-limit).
                scale = max(0.05, self._wait_scale)
                modal_started = time.monotonic()
                modal_deadline = modal_started + PAYMENT_MODAL_WAIT_SECONDS * scale
                next_progress = modal_started + PAYMENT_MODAL_PROGRESS_SECONDS * scale
                reopened = False
                while True:
                    self._check_control()
                    pframe, frame_err = self._inspect_payment_frames(page)
                    if frame_err:
                        raise _StageBlocked(
                            frame_err,
                            self._payment_hint(
                                frame_err,
                                "Payment modal iframe could not load via this proxy. Switch the task proxy and retry stage3_payment.",
                            ),
                        )
                    now = time.monotonic()
                    dialog_open = self._payment_dialog_open(page)
                    if not dialog_open and not reopened and now - modal_started >= PAYMENT_MODAL_REOPEN_SECONDS * scale:
                        reopened = True
                        try:
                            again = page.locator("button:has-text('Add payment verification method')").first
                            if again.count() > 0 and again.is_visible() and not again.is_disabled(timeout=2000):
                                self._human.click_locator(page, again, timeout=10_000)
                                self._emit("warn", "Payment dialog did not open; clicked 'Add payment verification method' again")
                        except Exception:
                            pass
                    if now >= next_progress:
                        next_progress = now + PAYMENT_MODAL_PROGRESS_SECONDS * scale
                        state = "still loading" if dialog_open else "not open yet"
                        self._emit("info", f"Waiting for the payment dialog ({state}, {int(now - modal_started)}s)")
                    if pframe is not None:
                        break
                    cc_target, cc_btn, cc_sel = self._find_in_any_frame(page, CREDIT_CARD_BUTTON_SELECTORS)
                    if cc_btn is not None:
                        break
                    site_err = self._detect_site_error_banner(page)
                    if site_err:
                        raise _StageBlocked(
                            f"Site error on payment step: {site_err}",
                            "The site rejected or rate-limited this request. Switch proxy IP or retry after reloading.",
                        )
                    if time.monotonic() >= modal_deadline:
                        raise _StageBlocked(
                            "Payment method selector (#ps-cc-button / Credit Card) did not appear in any frame "
                            f"within {PAYMENT_MODAL_WAIT_SECONDS:.0f}s",
                            "The payment dialog is loading slowly through this exit. Wait for it in noVNC and click "
                            "Retry, or switch the task proxy.",
                        )
                    self._wait(500)

            if pframe is None and cc_btn is not None:
                where = "top page" if cc_target is page else f"iframe ({_safe_url(getattr(cc_target, 'url', '') or '')})"
                self._human.pause(200, 520)
                self._human.click_locator(page, cc_btn, timeout=15_000)
                self._emit("info", f"Clicked Credit Card ({cc_sel}) in {where}; waiting for CyberSource iframe")

                end = time.monotonic() + (45.0 * max(0.05, self._wait_scale))
                while True:
                    self._check_control()
                    pframe, frame_err = self._inspect_payment_frames(page)
                    if frame_err:
                        raise _StageBlocked(
                            frame_err,
                            self._payment_hint(
                                frame_err,
                                "Switch the task proxy if the payment host is unreachable, then click Retry on stage3_payment.",
                            ),
                        )
                    if pframe is not None:
                        break
                    site_err = self._detect_site_error_banner(page)
                    if site_err:
                        raise _StageBlocked(
                            f"Site error loading CyberSource payment form: {site_err}",
                            "Switch proxy IP or wait before retrying stage3_payment.",
                        )
                    if time.monotonic() >= end:
                        raise _StageBlocked(
                            "Payment iframe failed to load (proxy cannot reach payment host)",
                            "Verify proxy connectivity to the payment host, switch proxy if needed, and retry stage3_payment.",
                        )
                    self._wait(800)

        pframe = self._wait_for_payment_form_ready(page, pframe, brand_info)
        self._wait(500)
        shot_open = self._capture_milestone(
            "payment_frame_opened",
            caption="CyberSource payment iframe loaded",
            stage="stage3_payment",
        )
        self._emit(
            "info",
            "CyberSource payment frame loaded",
            screenshot_id=shot_open["id"] if shot_open else "",
        )

        first = str(card.get("cardholder_first") or self.profile.get("first_name") or "").strip()
        last = str(card.get("cardholder_last") or self.profile.get("last_name") or "").strip()
        if first and pframe.locator("#bill_to_forename").count() > 0:
            self._typ(pframe, "#bill_to_forename", first, "Cardholder First Name", redact=True)
        if last and pframe.locator("#bill_to_surname").count() > 0:
            self._typ(pframe, "#bill_to_surname", last, "Cardholder Last Name", redact=True)

        self._select_card_brand(pframe, brand_info)
        self._wait(400)

        self._typ(pframe, "#card_number", str(card["number"]), "Card Number", redact=True, delay=95, mode="card")
        try:
            self._human.pause(180, 420)
            pframe.locator("#card_expiry_month").first.select_option(str(card["exp_month"]), timeout=8000)
            self._human.pause(180, 420)
            pframe.locator("#card_expiry_year").first.select_option(str(card["exp_year"]), timeout=8000)
            self._emit("info", "Selected card expiry [redacted]")
        except Exception as exc:
            self._emit("warn", f"Failed to select card expiry: {str(exc)[:120]}")

        self._typ(pframe, "#card_cvn", str(card["cvv"]), "Security Code (CVV)", redact=True, delay=105, mode="card")
        self._wait(900)

        # Submit CyberSource form (1st commit)
        commit = pframe.locator("input[type='submit'][name='commit']").first
        with self._lock:
            pre_submit_err_count = len(self.state.network_errors)

        self._human.click_locator(page, commit, timeout=15_000, no_wait_after=True)
        shot_sub = self._capture_milestone(
            "payment_submitted",
            caption="Submitted CyberSource payment form",
            stage="stage3_payment",
        )
        self._emit(
            "info",
            "Submitted CyberSource payment form (commit #1)",
            screenshot_id=shot_sub["id"] if shot_sub else "",
        )
        self._wait(4500)

        # Optional confirmation step (2nd commit) if CyberSource displays another submit button
        pframe2, frame_err2 = self._inspect_payment_frames(page)
        if frame_err2:
            raise _StageBlocked(
                frame_err2,
                "Inspect the payment error in noVNC, switch card or proxy if needed, and retry stage3_payment.",
            )
        _, already_ok, _ = self._find_in_any_frame(page, ("#ps-success-close-button",))
        if pframe2 is not None and already_ok is None:
            try:
                c2 = pframe2.locator("input[type='submit'][name='commit']").first
                if c2.count() > 0 and c2.is_visible():
                    self._human.pause(240, 620)
                    self._human.click_locator(page, c2, timeout=15_000, no_wait_after=True)
                    self._emit("info", "Clicked CyberSource confirmation button (commit #2)")
                    self._wait(4500)
            except Exception:
                pass

        # Wait strictly for #ps-success-close-button across page + modal frames
        end = time.monotonic() + (50.0 * max(0.05, self._wait_scale))
        close_btn = None
        verified = False
        while True:
            self._check_control()
            _, ok_loc, _ = self._find_in_any_frame(page, ("#ps-success-close-button",))
            if ok_loc is not None:
                close_btn = ok_loc
                verified = True
                break

            err_target, err_loc, _ = self._find_in_any_frame(page, ("#ps-error-close-button",))
            if err_loc is not None:
                if self._frame_mentions(err_target, PAYMENT_ATTEMPT_LIMIT_MARKERS):
                    raise _StageBlocked(PAYMENT_ATTEMPT_LIMIT_REASON, PAYMENT_ATTEMPT_LIMIT_HINT)
                raise _StageBlocked(
                    "Payment card declined or rejected by CyberSource",
                    "Inspect the decline modal in noVNC, try a different card, and retry stage3_payment.",
                )

            with self._lock:
                new_errs = list(self.state.network_errors[pre_submit_err_count:])
            fatal_net = next(
                (
                    e
                    for e in reversed(new_errs)
                    if str(e.get("category") or "")
                    in (
                        "payment_risk",
                        "payment_decline",
                        "payment_3ds",
                        "payment_invalid",
                        "risk_block",
                        "signup_reject",
                        "attempt_limit",
                    )
                ),
                None,
            )
            if fatal_net is not None:
                # Allow modal 2.5s to settle before declaring blocked; verify success did not also appear
                self._wait(2500)
                _, ok_after, _ = self._find_in_any_frame(page, ("#ps-success-close-button",))
                if ok_after is not None:
                    close_btn = ok_after
                    verified = True
                    break
                raise _StageBlocked(
                    f"Payment rejected ({fatal_net.get('code')}): {fatal_net.get('title')} — {fatal_net.get('message')}",
                    str(fatal_net.get("hint") or "Try another card (e.g. Visa) or proxy, then retry stage3_payment."),
                )

            pf, pf_err = self._inspect_payment_frames(page)
            if pf_err:
                raise _StageBlocked(
                    pf_err,
                    self._payment_hint(
                        pf_err, "Inspect the payment dialog in noVNC, switch proxy or card if needed, and retry stage3_payment."
                    ),
                )
            if pf is not None:
                ferrs = self._errs(pf)
                if ferrs:
                    joined = "; ".join(ferrs[:3])
                    if any(w in joined.lower() for w in PAYMENT_DECLINE_MARKERS):
                        raise _StageBlocked(
                            f"Payment card declined or rejected by CyberSource: {joined}",
                            "Review card details or try another card, then retry stage3_payment.",
                        )

            if time.monotonic() >= end:
                break
            self._wait(1200)

        if not verified or close_btn is None:
            raise _StageBlocked(
                "Timed out waiting for CyberSource success dialog (#ps-success-close-button)",
                "Check the payment dialog in noVNC to see if 3DS or manual action is required, then Resume or Retry.",
            )

        self._human.pause(240, 560)
        self._human.click_locator(page, close_btn, timeout=15_000)
        self._wait(3000)
        shot_ok = self._capture_milestone(
            "payment_verified",
            caption="Payment verified and success modal closed",
            stage="stage3_payment",
        )
        self._set_stage_output(
            "stage3_payment",
            {
                "card_brand": brand_info["label"],
                "card_last4": last4,
                "payment_verified": True,
            },
        )
        self._emit(
            "success",
            "Payment verification succeeded (#ps-success-close-button clicked)",
            screenshot_id=shot_ok["id"] if shot_ok else "",
        )

    # --------------------------------------------------------------- Stage 3B

    def _stage3_submit(self, page: Any) -> None:
        self._set(detail="Stage 3: Ticking agreement and submitting final form")

        btn = page.locator("#startMyTrialBtn").first
        btn.wait_for(state="visible", timeout=20_000)
        if btn.is_disabled(timeout=5000):
            self._tick_box(
                page,
                [
                    f"label:has-text('{site_agreement_label()}')",
                    "label:has-text('agree to the terms')",
                    "label:has-text('Start my free trial')",
                ],
                "service agreement checkbox",
            )
            self._wait(1200)

        if not bool(self.options.get("auto_start_trial", True)):
            shot_ready = self._capture_milestone(
                "ready_for_submit",
                caption="Ready before final submit (auto-submit disabled)",
                stage="stage3_submit",
            )
            self._emit(
                "info",
                "Auto-submit disabled; stopping before #startMyTrialBtn",
                screenshot_id=shot_ready["id"] if shot_ready else "",
            )
            raise _StageBlocked(
                "Ready for final submit (auto_start_trial is disabled)",
                "Click Start my free trial manually in noVNC, or click Skip to finish.",
            )

        if btn.is_disabled(timeout=5000):
            raise _StageBlocked(
                "#startMyTrialBtn remains disabled after ticking the agreement checkbox",
                "Confirm payment succeeded and the agreement is checked in noVNC, then click Resume.",
            )

        self._human.pause(260, 680)
        self._human.click_locator(page, btn, timeout=15_000, no_wait_after=True)
        self._emit("info", "Clicked #startMyTrialBtn; waiting for final site response")

        end = time.monotonic() + (45.0 * max(0.05, self._wait_scale))
        outcome_text = ""
        outcome_status = ""
        rejection_type = ""
        while True:
            self._check_control()
            try:
                url = _safe_url(page.url or "").lower()
                body = (page.locator("body").first.inner_text(timeout=3000) or "")[:5000]
            except Exception:
                url, body = "", ""

            bl = body.lower()
            if (
                site_done_host() in url
                or "setting up your account" in bl
                or "your account is being created" in bl
                or site_welcome_marker() in bl
            ):
                outcome_status = "completed"
                outcome_text = "Submitted successfully; account provisioning started."
                break
            if (
                "oops, we're sorry" in bl
                or "unable to complete your sign up" in bl
                or "transaction declined" in bl
                or "error processing transaction" in bl
            ):
                outcome_status = "failed"
                # Wait briefly so the full error paragraph (e.g. a/b/c list) finishes rendering
                self._wait(2500)
                try:
                    body = (page.locator("body").first.inner_text(timeout=3000) or "")[:5000]
                    bl = body.lower()
                except Exception:
                    pass
                m = re.search(
                    r"(Oops, we're sorry[\s\S]{0,520}?)(?:Contact Oracle|Try Again|Oracle uses third-party|$)",
                    body,
                    re.I,
                )
                if not m:
                    m = re.search(
                        r"(We're unable to complete[\s\S]{0,480}?|Transaction declined[^\n]*|Error processing transaction[^\n]*)",
                        body,
                        re.I,
                    )
                if m:
                    lines = [ln.strip() for ln in m.group(1).splitlines() if ln.strip()]
                    outcome_text = " | ".join(lines)[:520]
                else:
                    outcome_text = "Site rejected the final submission"

                if "common errors that prevent sign up" in bl or ("a)" in bl and "b)" in bl and "c)" in bl):
                    rejection_type = "abc_rejection"
                elif "transaction declined" in bl or "error processing transaction" in bl:
                    rejection_type = "transaction_declined"
                else:
                    rejection_type = "site_rejection"
                break
            if time.monotonic() >= end:
                break
            self._wait(2000)

        if outcome_status == "completed":
            # Wait briefly so provisioning screen renders completely before final milestone screenshot
            self._wait(2500)
            shot = self._capture_milestone(
                "submit_succeeded",
                caption="Final submission succeeded",
                stage="stage3_submit",
            )
            self._set_stage_output(
                "stage3_submit",
                {"submitted": True, "outcome": "accepted", "summary": outcome_text},
            )
            self._set(status="completed", detail=outcome_text, result_summary=outcome_text)
            self._emit("success", outcome_text, screenshot_id=shot["id"] if shot else "")
        elif outcome_status == "failed":
            latest_net = self._latest_network_error("stage3_submit")
            if latest_net is None and rejection_type == "abc_rejection":
                latest_net = {
                    "code": "ABC",
                    "http_status": 200,
                    "title": "OCI ABC · 账号注册/交易风控拒审",
                    "category": "signup_reject",
                    "endpoint": _safe_url(page.url or "") or "https://signup.oraclecloud.com/",
                    "message": outcome_text[:220],
                    "hint": "经典 OCI ABC 拒审错误（a/b/c 提示），建议切换银行卡或更换干净代理 IP 后重试。",
                    "stage": "stage3_submit",
                    "at": _utc_iso(),
                }
                self._record_network_error(latest_net, "stage3_submit")
            shot = self._capture_milestone(
                "submit_failed",
                caption=f"Final submission rejected ({rejection_type}): {outcome_text[:100]}",
                stage="stage3_submit",
            )
            submit_out: dict[str, Any] = {
                "submitted": True,
                "outcome": "rejected",
                "rejection_type": rejection_type,
                "summary": outcome_text,
            }
            if latest_net is not None:
                submit_out["latest_error_code"] = latest_net.get("code")
                submit_out["network_error"] = latest_net
            self._set_stage_output("stage3_submit", submit_out)
            shot_id = shot["id"] if shot else ""
            shot_url = shot["url"] if shot else ""
            reason_display = outcome_text
            if latest_net and latest_net.get("code") and f"[{latest_net['code']}]" not in reason_display:
                reason_display = f"[{latest_net['code']}] {reason_display}"
            blocker: dict[str, Any] = {
                "stage": "stage3_submit",
                "reason": reason_display,
                "hint": str(
                    (latest_net or {}).get("hint")
                    or "Inspect the rejection message in noVNC or retry with a different card/proxy."
                ),
                "screenshot_id": shot_id,
                "screenshot_url": shot_url,
                "occurred_at": _utc_iso(),
            }
            if latest_net is not None:
                blocker["error_code"] = latest_net.get("code")
                blocker["network_error"] = latest_net
            self._mark_stage_blocked(
                "stage3_submit",
                0,
                blocker,
                is_error=True,
                error_text=reason_display,
                session_status="failed",
            )
            self._set(result_summary=reason_display)
            self._emit("error", f"Final submission failed: {reason_display}", screenshot_id=shot_id)
        else:
            self._set(result_summary="Submitted; outcome unconfirmed")
            raise _StageBlocked(
                "Clicked #startMyTrialBtn but did not detect a definitive success or error message",
                "Inspect the screenshot or live browser view (noVNC) to verify the final result.",
            )
