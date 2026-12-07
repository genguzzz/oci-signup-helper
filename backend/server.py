"""HTTP server, HMAC cookie auth, login rate limiter, REST API, SSE stream, SPA serving, and noVNC WS proxy."""

from __future__ import annotations

import hashlib
import hmac
import http.client
import json
import logging
import mimetypes
import os
import queue
import re
import secrets
import socket
import sys
import threading
import time
import urllib.parse
from http import cookies
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import TYPE_CHECKING, Any
from urllib.parse import urlparse

from . import __version__
from .cards import CardNotFoundError, CardVaultError
from .catalog import generate_auto_password
from .config import Config
from .engine import ConflictError, NotFoundError, TaskEngine, ValidationError
from .privacy import ProhibitedDataError
from .notify import NotifyError
from .solver_settings import SolverSettingsError
from .proxy_pool import PoolError, PoolNotFound
from .resources import ResourceError, ResourceNotFoundError
from .scheduler import ScheduleError
from . import novnc_assets, vnc_bridge

if TYPE_CHECKING:
    from .browser_manager import BrowserManager

log = logging.getLogger("backend.server")

SESSION_COOKIE = "selfhost_session"
SESSION_TTL_SECONDS = 24 * 3600
MAX_BODY_BYTES = 256 * 1024
_BUNDLE_ROOT = Path(getattr(sys, "_MEIPASS", Path(__file__).resolve().parent.parent))
# A dev source overlay (see scripts/entry_bin.py) points this at its own SPA build.
WEB_DIST_DIR = Path(os.environ.get("SELFHOST_WEB_DIST") or _BUNDLE_ROOT / "web" / "dist")

SAFE_PATH_SEGMENT_RE = re.compile(r"^[A-Za-z0-9_.-]+$")
WS_KEY_RE = re.compile(r"^[A-Za-z0-9+/=]{16,64}$")
WS_VERSION_RE = re.compile(r"^\d{1,3}$")
SESSION_WS_RE = re.compile(r"^/novnc(?:/v)?(?:/novnc)?/websockify/([A-Za-z0-9_-]{1,64})$")
# Session-mode viewer files live under a path no browser has cached: older builds served
# /novnc/* as immutable, and a stale ui.js from another noVNC version hangs vnc.html.
SESSION_VIEWER_PREFIX = "/novnc/v/"
WS_PROTO_RE = re.compile(r"^[A-Za-z0-9_., -]{1,128}$")
SESSION_ID_RE = re.compile(r"^[0-9a-f]{24}$")
MAX_SSE_CLIENTS = 32
MAX_LIMITER_IPS = 4096

EXTRA_MIME_TYPES: dict[str, str] = {
    ".html": "text/html; charset=utf-8",
    ".js": "text/javascript; charset=utf-8",
    ".mjs": "text/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".json": "application/json; charset=utf-8",
    ".map": "application/json; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".webp": "image/webp",
    ".gif": "image/gif",
    ".ico": "image/x-icon",
    ".woff": "font/woff",
    ".woff2": "font/woff2",
    ".ttf": "font/ttf",
    ".wasm": "application/wasm",
}

BAD_REQUEST_ERRORS = (
    ProhibitedDataError,
    PoolError,
    NotifyError,
    SolverSettingsError,
    ValidationError,
    CardVaultError,
    ResourceError,
    ScheduleError,
)
NOT_FOUND_ERRORS = (
    NotFoundError,
    CardNotFoundError,
    ResourceNotFoundError,
    PoolNotFound,
)


def _static_root() -> Path:
    return WEB_DIST_DIR


def _guess_content_type(target: Path) -> str:
    ext = target.suffix.lower()
    if ext in EXTRA_MIME_TYPES:
        return EXTRA_MIME_TYPES[ext]
    ctype, _ = mimetypes.guess_type(str(target))
    if not ctype:
        return "application/octet-stream"
    if ctype.startswith("text/") or ctype in ("application/javascript", "application/json"):
        return f"{ctype}; charset=utf-8"
    return ctype


class LoginLimiter:
    """Sliding-window brute-force limiter (max 8 failures per 5 minutes per IP)."""

    def __init__(self, max_attempts: int = 8, window_seconds: int = 300) -> None:
        self._lock = threading.Lock()
        self._attempts: dict[str, list[float]] = {}
        self.max_attempts = max_attempts
        self.window = window_seconds

    def _prune_unlocked(self, now: float) -> None:
        stale = [k for k, ts in self._attempts.items() if not any(now - t < self.window for t in ts)]
        for k in stale:
            self._attempts.pop(k, None)
        if len(self._attempts) > MAX_LIMITER_IPS:
            # Evict least-active entries so actively locked-out IPs are never evicted by flooding
            ordered = sorted(self._attempts.items(), key=lambda kv: (len(kv[1]), kv[1][-1] if kv[1] else 0.0))
            for k, _ in ordered[: len(self._attempts) - MAX_LIMITER_IPS]:
                self._attempts.pop(k, None)

    def allowed(self, key: str) -> bool:
        now = time.monotonic()
        with self._lock:
            hits = [t for t in self._attempts.get(key, []) if now - t < self.window]
            if hits:
                self._attempts[key] = hits
            else:
                self._attempts.pop(key, None)
            return len(hits) < self.max_attempts

    def record_failure(self, key: str) -> None:
        now = time.monotonic()
        with self._lock:
            self._prune_unlocked(now)
            hits = [t for t in self._attempts.get(key, []) if now - t < self.window]
            hits.append(now)
            self._attempts[key] = hits

    def reset(self, key: str) -> None:
        with self._lock:
            self._attempts.pop(key, None)


class AssistantHTTPServer(ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True
    # The default listen backlog of 5 drops connections when a page opens many at once
    # (noVNC alone loads ~45 modules); the dropped SYNs come back 1-3 s later.
    request_queue_size = 128

    def __init__(
        self,
        cfg: Config,
        engine: TaskEngine,
        session_secret: bytes,
        browser: BrowserManager | None = None,
    ) -> None:
        self.cfg = cfg
        self.engine = engine
        self.session_secret = session_secret
        self.browser = browser
        self.limiter = LoginLimiter()
        self.streams_closed = threading.Event()
        self._novnc_cache_lock = threading.Lock()
        self._novnc_cache: dict[str, tuple[int, str, bytes]] = {}
        self._sse_lock = threading.Lock()
        self._sse_active = 0
        # Bind cookies to the current admin password: changing it logs every session out.
        self._session_key = hmac.new(
            session_secret, b"admin:" + cfg.admin_password.encode("utf-8"), hashlib.sha256
        ).digest()
        self._revoked_lock = threading.Lock()
        self._revoked: dict[str, int] = {}
        super().__init__((cfg.listen_host, cfg.listen_port), RequestHandler)

    def close_streams(self) -> None:
        self.streams_closed.set()

    def sign_session(self, expires_unix: int, session_id: str = "") -> str:
        sid = session_id or secrets.token_hex(12)
        raw = f"{expires_unix}.{sid}".encode("ascii")
        sig = hmac.new(self._session_key, raw, hashlib.sha256).hexdigest()
        return f"{expires_unix}.{sid}.{sig}"

    def _parse_session(self, cookie_header: str) -> tuple[str, int] | None:
        """Return (session_id, expiry) for a valid, unexpired, unrevoked session cookie."""
        if not cookie_header:
            return None
        jar = cookies.SimpleCookie()
        try:
            jar.load(cookie_header)
        except cookies.CookieError:
            return None
        morsel = jar.get(SESSION_COOKIE)
        if not morsel:
            return None
        parts = morsel.value.split(".")
        if len(parts) != 3 or not parts[0].isdigit() or not SESSION_ID_RE.match(parts[1]):
            return None
        exp, sid = int(parts[0]), parts[1]
        if int(time.time()) > exp:
            return None
        if not hmac.compare_digest(morsel.value, self.sign_session(exp, sid)):
            return None
        with self._revoked_lock:
            if sid in self._revoked:
                return None
        return sid, exp

    def valid_session(self, cookie_header: str) -> bool:
        return self._parse_session(cookie_header) is not None

    def revoke_session(self, cookie_header: str) -> None:
        parsed = self._parse_session(cookie_header)
        if parsed is None:
            return
        sid, exp = parsed
        now = int(time.time())
        with self._revoked_lock:
            self._revoked = {k: v for k, v in self._revoked.items() if v >= now}
            self._revoked[sid] = exp


class RequestHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server: AssistantHTTPServer

    def log_message(self, fmt: str, *args: Any) -> None:
        log.info("http %s", fmt % args)

    def _client_ip(self) -> str:
        peer = self.client_address[0]
        # Only trust reverse-proxy X-Real-IP when the direct TCP peer is loopback.
        if peer in ("127.0.0.1", "::1"):
            real_ip = (self.headers.get("X-Real-IP") or "").strip()
            if real_ip and len(real_ip) <= 64 and not any(c.isspace() for c in real_ip):
                return real_ip
        return peer

    def _is_direct_loopback(self) -> bool:
        """True only for direct local loopback callers (not proxied through nginx/reverse proxy)."""
        if self.client_address[0] not in ("127.0.0.1", "::1"):
            return False
        for hdr in ("X-Forwarded-For", "X-Real-IP", "Forwarded"):
            if self.headers.get(hdr):
                return False
        return True

    def _require_direct_loopback_debug(self) -> bool:
        if not self._is_direct_loopback():
            self._send_error_json(403, "debug API is restricted to direct local loopback connections")
            return False
        return True

    def _check_same_origin(self, *, require_origin: bool = False) -> bool:
        """Defense-in-depth CSRF & CSWSH check on state-changing and WebSocket requests."""
        fetch_site = (self.headers.get("Sec-Fetch-Site") or "").strip().lower()
        if fetch_site and fetch_site not in ("same-origin", "none"):
            self._send_error_json(403, "cross-site request rejected")
            return False
        origin = (self.headers.get("Origin") or "").strip()
        if require_origin and not origin:
            self._send_error_json(403, "missing Origin header")
            return False
        if origin:
            o_parsed = urlparse(origin)
            o_scheme = (o_parsed.scheme or "").lower()
            o_netloc = (o_parsed.netloc or "").lower()
            allowed: set[tuple[str, str]] = set()
            host_hdr = (self.headers.get("Host") or "").strip().lower()
            req_scheme = (self.headers.get("X-Forwarded-Proto") or "").strip().lower()
            if req_scheme not in ("http", "https"):
                req_scheme = "https" if (not self._is_direct_loopback() and self.server.cfg.public_url.startswith("https://")) else "http"
            if host_hdr:
                allowed.add((req_scheme, host_hdr))
            if self.server.cfg.public_url:
                pub = urlparse(self.server.cfg.public_url)
                if pub.scheme and pub.netloc:
                    allowed.add((pub.scheme.lower(), pub.netloc.lower()))
            if not o_scheme or not o_netloc or (o_scheme, o_netloc) not in allowed:
                self._send_error_json(403, "origin mismatch")
                return False
        return True

    def _security_headers(self, *, allow_novnc: bool = False) -> None:
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("X-Frame-Options", "SAMEORIGIN")
        self.send_header("Referrer-Policy", "no-referrer")
        if allow_novnc:
            self.send_header("Content-Security-Policy", "frame-ancestors 'self'")
        else:
            self.send_header(
                "Content-Security-Policy",
                "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "
                "connect-src 'self' ws: wss:; img-src 'self' data: blob:; font-src 'self' data:; "
                "frame-src 'self'; base-uri 'none'; frame-ancestors 'self'",
            )

    def _send_json(self, status: int, data: Any, extra_headers: list[tuple[str, str]] | None = None) -> None:
        body = json.dumps(data, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self._security_headers()
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(body)))
        for k, v in (extra_headers or []):
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def _send_error_json(self, status: int, message: str) -> None:
        self._send_json(status, {"error": message})

    def _send_api_error(self, method: str, path: str, exc: Exception) -> None:
        """Map domain errors to HTTP statuses; anything unexpected is a sanitized 500."""
        if isinstance(exc, BAD_REQUEST_ERRORS):
            status, message = 400, str(exc)
        elif isinstance(exc, NOT_FOUND_ERRORS):
            status, message = 404, str(exc.args[0]) if exc.args else "not found"
        elif isinstance(exc, ConflictError):
            status, message = 409, str(exc)
        elif isinstance(exc, RuntimeError):
            status, message = 502, str(exc)
        else:
            log.exception("%s %s failed", method, path)
            status, message = 500, "internal server error"
        try:
            self._send_error_json(status, message)
        except OSError:
            pass

    def _read_json(self) -> dict[str, Any]:
        length_raw = self.headers.get("Content-Length", "0").strip()
        try:
            length = int(length_raw)
        except ValueError:
            raise ValidationError("invalid Content-Length") from None
        if length < 0 or length > MAX_BODY_BYTES:
            raise ValidationError("request body too large")
        if length == 0:
            return {}
        raw = self.rfile.read(length)
        if not raw.strip():
            return {}
        try:
            parsed = json.loads(raw.decode("utf-8"))
        except Exception:
            raise ValidationError("body must be valid JSON") from None
        if not isinstance(parsed, dict):
            raise ValidationError("body must be a JSON object")
        return parsed

    def _is_authenticated(self) -> bool:
        return self.server.valid_session(self.headers.get("Cookie", ""))

    def _require_auth(self) -> bool:
        if not self._is_authenticated():
            self._send_error_json(401, "authentication required")
            return False
        return True

    # ------------------------------------------------------------ GET

    def do_GET(self) -> None:
        parsed = urlparse(self.path)
        path = parsed.path
        qs = urllib.parse.parse_qs(parsed.query)

        if path == "/healthz":
            body = b"ok"
            self.send_response(200)
            self._security_headers()
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return

        if path == "/api/me":
            if not self._require_auth():
                return
            self._send_json(200, {"ok": True, "version": __version__})
            return

        if path.startswith("/novnc/") or path == "/novnc":
            if not self._require_auth():
                return
            self._proxy_novnc(path, parsed.query)
            return

        if path.startswith("/api/"):
            if not self._require_auth():
                return
            try:
                if path == "/api/bootstrap":
                    self._send_json(200, self.server.engine.bootstrap_snapshot())
                    return

                # ---- Tasks ----
                if path == "/api/tasks":
                    self._send_json(200, {"tasks": self.server.engine.list_tasks()})
                    return
                if path.startswith("/api/tasks/"):
                    parts = [p for p in path[len("/api/tasks/"):].split("/") if p]
                    if len(parts) == 1:
                        self._send_json(200, self.server.engine.get_task(parts[0]))
                        return
                    if len(parts) == 2 and parts[1] == "runs":
                        self._send_json(200, {"runs": self.server.engine.get_task_runs(parts[0])})
                        return
                    if len(parts) == 3 and parts[1] == "runs":
                        self._send_json(200, self.server.engine.get_task_run(parts[0], parts[2]))
                        return

                # ---- Aggregated run history ----
                if path == "/api/runs":
                    self._send_json(200, {"runs": self.server.engine.list_run_history()})
                    return

                # ---- Presets ----
                if path == "/api/presets":
                    self._send_json(200, {"presets": self.server.engine.list_presets()})
                    return
                if path.startswith("/api/presets/"):
                    preset_id = path[len("/api/presets/"):].strip("/")
                    if "/" not in preset_id and preset_id:
                        self._send_json(200, self.server.engine.get_preset(preset_id))
                        return

                # ---- Resource Vaults ----
                if path == "/api/addresses":
                    self._send_json(200, {"addresses": self.server.engine.list_addresses()})
                    return
                if path == "/api/phones":
                    self._send_json(200, {"phones": self.server.engine.list_phones()})
                    return
                if path == "/api/emails":
                    self._send_json(200, {"emails": self.server.engine.list_emails()})
                    return

                # ---- Cards / Proxies / Events ----
                if path == "/api/cards":
                    self._send_json(200, {"cards": self.server.engine.cards.list_cards()})
                    return
                if path == "/api/proxies":
                    self._send_json(200, {"proxies": self.server.engine.list_proxies()})
                    return
                if path == "/api/proxy-pool":
                    self._send_json(200, {"pool": self._pool().snapshot()})
                    return
                if path == "/api/proxy-pool/log":
                    runner = self._pool().runner
                    self._send_json(200, {"log": runner.tail_log(60) if runner else ""})
                    return
                if path == "/api/settings/notify":
                    self._send_json(200, {"notify": self._hub().public_settings()})
                    return
                if path == "/api/settings/solver":
                    self._send_json(200, {"solver": self._solver_settings().public_settings()})
                    return
                if path == "/api/system":
                    self._send_json(200, {"system": self.server.engine.system_status()})
                    return
                if path == "/api/events":
                    self._send_json(200, {"events": self.server.engine.events()})
                    return

                # ---- Browser & Screenshots ----
                if path == "/api/browser":
                    br = self.server.browser.snapshot() if self.server.browser else None
                    sessions = (
                        self.server.browser.sessions_snapshot()
                        if self.server.browser and hasattr(self.server.browser, "sessions_snapshot")
                        else ([br] if br and br.get("task_id") else [])
                    )
                    self._send_json(200, {"browser": br, "sessions": sessions})
                    return
                if path == "/api/browser/debug/inspect":
                    if not self._require_direct_loopback_debug():
                        return
                    if not self.server.browser:
                        self._send_error_json(404, "browser not enabled")
                        return
                    tid = (qs.get("task_id") or [""])[0]
                    info = self.server.browser.inspect_live(task_id=tid)
                    self._send_json(200, info)
                    return
                if path == "/api/browser/screenshot":
                    if not self.server.browser:
                        self._send_error_json(404, "browser not enabled")
                        return
                    tid = (qs.get("task_id") or [""])[0]
                    data = self.server.browser.screenshot_bytes(tid)
                    if not data:
                        self._send_error_json(404, "no screenshot available yet")
                        return
                    self.send_response(200)
                    self._security_headers()
                    self.send_header("Content-Type", "image/png")
                    self.send_header("Cache-Control", "no-store")
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    self.wfile.write(data)
                    return
                if path.startswith("/api/screenshots/"):
                    self._serve_run_screenshot(path)
                    return

                if path == "/api/stream":
                    self._handle_sse()
                    return

                self._send_error_json(404, "not found")
            except Exception as exc:
                self._send_api_error("GET", path, exc)
            return

        self._serve_static(path)

    # ------------------------------------------------------------ POST

    def do_POST(self) -> None:
        path = urlparse(self.path).path
        if not self._check_same_origin():
            return
        try:
            if path == "/api/login":
                self._handle_login()
                return
            if path == "/api/logout":
                if not self._require_auth():
                    return
                self._handle_logout()
                return

            if not self._require_auth():
                return

            # ---- Tasks ----
            if path == "/api/tasks":
                body = self._read_json()
                task = self.server.engine.create_task(body)
                self._send_json(201, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                return

            if path == "/api/tasks/generate-password":
                self._send_json(200, {"password": generate_auto_password()})
                return

            if path.startswith("/api/tasks/"):
                parts = [p for p in path[len("/api/tasks/"):].split("/") if p]
                if len(parts) == 2:
                    task_id, action = parts
                    if action == "start":
                        body = self._read_json()
                        start_stage = str(body.get("start_stage") or "").strip()
                        task = self.server.engine.start_task(task_id, start_stage=start_stage)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "stop":
                        task = self.server.engine.stop_task(task_id)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "pause":
                        task = self.server.engine.pause_task(task_id)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "resume":
                        body = self._read_json()
                        advance = bool(body.get("advance", False))
                        task = self.server.engine.resume_task(task_id, advance=advance)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "retry-stage":
                        body = self._read_json()
                        stage = str(body.get("stage") or body.get("stage_id") or "").strip()
                        task = self.server.engine.retry_task_stage(task_id, stage)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "skip-stage":
                        body = self._read_json()
                        stage = str(body.get("stage") or body.get("stage_id") or "").strip()
                        task = self.server.engine.skip_task_stage(task_id, stage)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "screenshot":
                        body = self._read_json()
                        label = str(body.get("label") or "manual").strip()
                        caption = str(body.get("caption") or "Manual snapshot").strip()
                        shot = self.server.engine.capture_task_screenshot(
                            task_id,
                            label=label,
                            caption=caption,
                        )
                        self._send_json(200, {"screenshot": shot, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "schedule":
                        body = self._read_json()
                        task = self.server.engine.update_task_schedule(task_id, body)
                        self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "to-preset":
                        body = self._read_json()
                        preset = self.server.engine.task_to_preset(
                            task_id,
                            name=str(body.get("name") or ""),
                            description=str(body.get("description") or ""),
                            extract_resources=bool(body.get("extract_resources", True)),
                        )
                        self._send_json(
                            201,
                            {
                                "preset": preset,
                                "presets": self.server.engine.list_presets(),
                                "state": self.server.engine.bootstrap_snapshot(),
                            },
                        )
                        return
                    if action == "clone":
                        task = self.server.engine.clone_task(task_id)
                        self._send_json(201, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return
                    if action == "open-link":
                        body = self._read_json()
                        res = self.server.engine.open_task_link(task_id, str(body.get("url") or ""))
                        self._send_json(200, res)
                        return
                    if action == "check-email":
                        res = self.server.engine.check_email_arrival(task_id)
                        self._send_json(200, {"result": res, "state": self.server.engine.bootstrap_snapshot()})
                        return

            # ---- Presets ----
            if path == "/api/presets":
                body = self._read_json()
                preset = self.server.engine.create_preset(body)
                self._send_json(
                    201,
                    {
                        "preset": preset,
                        "presets": self.server.engine.list_presets(),
                        "state": self.server.engine.bootstrap_snapshot(),
                    },
                )
                return

            if path.startswith("/api/presets/"):
                parts = [p for p in path[len("/api/presets/"):].split("/") if p]
                if len(parts) == 2:
                    preset_id, action = parts
                    if action == "clone":
                        preset = self.server.engine.clone_preset(preset_id)
                        self._send_json(
                            201,
                            {
                                "preset": preset,
                                "presets": self.server.engine.list_presets(),
                                "state": self.server.engine.bootstrap_snapshot(),
                            },
                        )
                        return
                    if action == "create-task":
                        body = self._read_json()
                        task = self.server.engine.create_task_from_preset(preset_id, overrides=body)
                        self._send_json(201, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                        return

            # ---- Resource Vaults ----
            if path == "/api/addresses":
                body = self._read_json()
                addr = self.server.engine.add_address(body)
                self._send_json(
                    201,
                    {
                        "address": addr,
                        "addresses": self.server.engine.list_addresses(),
                        "state": self.server.engine.bootstrap_snapshot(),
                    },
                )
                return

            if path == "/api/phones":
                body = self._read_json()
                phone = self.server.engine.add_phone(body)
                self._send_json(
                    201,
                    {
                        "phone": phone,
                        "phones": self.server.engine.list_phones(),
                        "state": self.server.engine.bootstrap_snapshot(),
                    },
                )
                return

            if path == "/api/emails":
                body = self._read_json()
                email = self.server.engine.add_email(body)
                self._send_json(
                    201,
                    {
                        "email": email,
                        "emails": self.server.engine.list_emails(),
                        "state": self.server.engine.bootstrap_snapshot(),
                    },
                )
                return

            if path.startswith("/api/emails/"):
                parts = [p for p in path[len("/api/emails/"):].split("/") if p]
                if len(parts) == 2 and parts[1] == "check":
                    res = self.server.engine.check_email_resource(parts[0])
                    self._send_json(
                        200,
                        {
                            "email": res["email"],
                            "result": res["result"],
                            "emails": self.server.engine.list_emails(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            # ---- Cards ----
            if path == "/api/cards":
                body = self._read_json()
                card = self.server.engine.cards.add_card(body)
                self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                self._send_json(201, {"card": card, "cards": self.server.engine.cards.list_cards()})
                return

            if path == "/api/cards/import":
                body = self._read_json()
                res = self.server.engine.cards.import_text(str(body.get("text") or ""))
                self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                self._send_json(200, {**res, "cards": self.server.engine.cards.list_cards()})
                return

            # ---- Proxies ----
            if path == "/api/proxies":
                body = self._read_json()
                proxy = self.server.engine.add_proxy(body)
                self._send_json(201, {"proxy": proxy, "proxies": self.server.engine.list_proxies()})
                return

            if path == "/api/proxies/test":
                body = self._read_json()
                res = self.server.engine.test_proxy(str(body.get("url") or ""))
                self._send_json(200, res)
                return

            # ---- Proxy pool (sing-box) ----
            if path.startswith("/api/proxy-pool/"):
                self._handle_pool_post(path[len("/api/proxy-pool/"):].strip("/"))
                return

            # ---- Notifications ----
            if path == "/api/system/trim-cache":
                self._send_json(200, {"result": self.server.engine.trim_cache()})
                return
            if path == "/api/settings/solver/models":
                models = self._solver_settings().list_models(self._read_json())
                self._send_json(200, {"models": models})
                return
            if path == "/api/settings/notify/test":
                body = self._read_json()
                res = self._hub().send_test(str(body.get("channel") or ""))
                self._send_json(200, res)
                return

            # ---- Browser / Purge ----
            if path == "/api/browser/debug/action":
                if not self._require_direct_loopback_debug():
                    return
                if not self.server.browser:
                    raise ValidationError("browser not enabled")
                body = self._read_json()
                tid = str(body.get("task_id") or "").strip()
                try:
                    res = self.server.browser.debug_action(body, task_id=tid)
                except (ValueError, RuntimeError, TimeoutError) as exc:
                    raise ValidationError(str(exc)) from None
                self._send_json(200, res)
                return

            if path == "/api/browser/focus":
                body = self._read_json()
                task_id = str(body.get("task_id") or "").strip()
                snap = self.server.engine.focus_browser_session(task_id)
                state = self.server.engine.bootstrap_snapshot()
                self._send_json(
                    200,
                    {"browser": snap, "sessions": state.get("sessions", []), "state": state},
                )
                return

            if path == "/api/browser/stop":
                if not self.server.browser:
                    raise ValidationError("browser not enabled")
                body = self._read_json()
                task_id = str(body.get("task_id") or "").strip()
                if task_id:
                    try:
                        self.server.engine.stop_task(task_id)
                    except NotFoundError:
                        self.server.browser.stop(task_id=task_id)
                    snap = self.server.browser.snapshot()
                else:
                    snap = self.server.browser.stop()
                state = self.server.engine.bootstrap_snapshot()
                self._send_json(
                    200,
                    {"browser": snap, "sessions": state.get("sessions", []), "state": state},
                )
                return

            if path == "/api/purge":
                body = self._read_json()
                snap = self.server.engine.purge_all(
                    include_cards=bool(body.get("include_cards", False)),
                    include_resources=bool(body.get("include_resources", False)),
                )
                self._send_json(200, snap)
                return

            self._send_error_json(404, "not found")
        except Exception as exc:
            self._send_api_error("POST", path, exc)

    # ------------------------------------------------------------ proxy pool / notify helpers

    def _pool(self) -> Any:
        pool = getattr(self.server.engine, "proxy_pool", None)
        if pool is None:
            raise ValidationError("proxy pool is not enabled")
        return pool

    def _solver_settings(self) -> Any:
        settings = getattr(self.server.engine, "solver_settings", None)
        if settings is None:
            raise ValidationError("the browser is disabled, so there is no captcha solver")
        return settings

    def _hub(self) -> Any:
        hub = getattr(self.server.engine, "notify_hub", None)
        if hub is None:
            raise ValidationError("notifications are not enabled")
        return hub

    def _handle_pool_post(self, sub_path: str) -> None:
        pool = self._pool()
        body = self._read_json()
        parts = [p for p in sub_path.split("/") if p]
        if parts == ["subscriptions"]:
            res = pool.add_subscription(body)
            self._send_json(201, {**res, "pool": pool.snapshot()})
        elif len(parts) == 3 and parts[0] == "subscriptions" and parts[2] == "refresh":
            res = pool.refresh_subscription(parts[1])
            self._send_json(200, {"result": res, "pool": pool.snapshot()})
        elif parts == ["import"]:
            res = pool.import_text(str(body.get("text") or ""))
            self._send_json(200, {"result": res, "pool": pool.snapshot()})
        elif parts == ["test"]:
            ids = body.get("ids")
            res = pool.test_nodes([str(i) for i in ids] if isinstance(ids, list) else None)
            self._send_json(202, {**res, "pool": pool.snapshot()})
        elif parts == ["nodes", "delete"]:
            if body.get("failed"):
                removed = pool.delete_failed()
            else:
                ids = body.get("ids")
                if not isinstance(ids, list) or not ids:
                    raise ValidationError("ids is required")
                removed = pool.delete_nodes([str(i) for i in ids])
            self._send_json(200, {"removed": removed, "pool": pool.snapshot()})
        elif parts == ["restart"]:
            err = pool.apply() if pool.runner else "sing-box binary not found"
            self._send_json(200, {"error": err, "pool": pool.snapshot()})
        else:
            self._send_error_json(404, "not found")

    # ------------------------------------------------------------ PUT

    def do_PUT(self) -> None:
        path = urlparse(self.path).path
        if not self._check_same_origin():
            return
        if not self._require_auth():
            return
        try:
            if path.startswith("/api/tasks/"):
                task_id = path[len("/api/tasks/"):].strip("/")
                if "/" not in task_id and task_id:
                    body = self._read_json()
                    task = self.server.engine.update_task(task_id, body)
                    self._send_json(200, {"task": task, "state": self.server.engine.bootstrap_snapshot()})
                    return

            if path.startswith("/api/presets/"):
                preset_id = path[len("/api/presets/"):].strip("/")
                if "/" not in preset_id and preset_id:
                    body = self._read_json()
                    preset = self.server.engine.update_preset(preset_id, body)
                    self._send_json(
                        200,
                        {
                            "preset": preset,
                            "presets": self.server.engine.list_presets(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/addresses/"):
                addr_id = path[len("/api/addresses/"):].strip("/")
                if "/" not in addr_id and addr_id:
                    body = self._read_json()
                    addr = self.server.engine.update_address(addr_id, body)
                    self._send_json(
                        200,
                        {
                            "address": addr,
                            "addresses": self.server.engine.list_addresses(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/phones/"):
                phone_id = path[len("/api/phones/"):].strip("/")
                if "/" not in phone_id and phone_id:
                    body = self._read_json()
                    phone = self.server.engine.update_phone(phone_id, body)
                    self._send_json(
                        200,
                        {
                            "phone": phone,
                            "phones": self.server.engine.list_phones(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/emails/"):
                email_id = path[len("/api/emails/"):].strip("/")
                if "/" not in email_id and email_id:
                    body = self._read_json()
                    email = self.server.engine.update_email(email_id, body)
                    self._send_json(
                        200,
                        {
                            "email": email,
                            "emails": self.server.engine.list_emails(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/cards/"):
                card_id = path[len("/api/cards/"):].strip("/")
                if "/" not in card_id and card_id:
                    body = self._read_json()
                    card = self.server.engine.cards.update_card(card_id, body)
                    self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                    self._send_json(200, {"card": card, "cards": self.server.engine.cards.list_cards()})
                    return

            if path == "/api/settings/solver":
                solver = self._solver_settings().update(self._read_json())
                self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                self._send_json(200, {"solver": solver})
                return

            if path == "/api/settings/notify":
                notify = self._hub().update(self._read_json())
                self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                self._send_json(200, {"notify": notify})
                return

            if path.startswith("/api/proxy-pool/subscriptions/"):
                sid = path[len("/api/proxy-pool/subscriptions/"):].strip("/")
                if sid and "/" not in sid:
                    self._pool().update_subscription(sid, self._read_json())
                    self._send_json(200, {"pool": self._pool().snapshot()})
                    return

            if path.startswith("/api/proxy-pool/nodes/"):
                nid = path[len("/api/proxy-pool/nodes/"):].strip("/")
                if nid and "/" not in nid:
                    self._pool().update_node(nid, self._read_json())
                    self._send_json(200, {"pool": self._pool().snapshot()})
                    return

            self._send_error_json(404, "not found")
        except Exception as exc:
            self._send_api_error("PUT", path, exc)

    # ------------------------------------------------------------ DELETE

    def do_DELETE(self) -> None:
        path = urlparse(self.path).path
        if not self._check_same_origin():
            return
        if not self._require_auth():
            return
        try:
            if path.startswith("/api/tasks/"):
                task_id = path[len("/api/tasks/"):].strip("/")
                if "/" not in task_id and task_id:
                    self.server.engine.delete_task(task_id)
                    self._send_json(200, {"ok": True, "state": self.server.engine.bootstrap_snapshot()})
                    return

            if path.startswith("/api/presets/"):
                preset_id = path[len("/api/presets/"):].strip("/")
                if "/" not in preset_id and preset_id:
                    self.server.engine.delete_preset(preset_id)
                    self._send_json(
                        200,
                        {
                            "ok": True,
                            "presets": self.server.engine.list_presets(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/addresses/"):
                addr_id = path[len("/api/addresses/"):].strip("/")
                if "/" not in addr_id and addr_id:
                    self.server.engine.delete_address(addr_id)
                    self._send_json(
                        200,
                        {
                            "ok": True,
                            "addresses": self.server.engine.list_addresses(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/phones/"):
                phone_id = path[len("/api/phones/"):].strip("/")
                if "/" not in phone_id and phone_id:
                    self.server.engine.delete_phone(phone_id)
                    self._send_json(
                        200,
                        {
                            "ok": True,
                            "phones": self.server.engine.list_phones(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/emails/"):
                email_id = path[len("/api/emails/"):].strip("/")
                if "/" not in email_id and email_id:
                    self.server.engine.delete_email(email_id)
                    self._send_json(
                        200,
                        {
                            "ok": True,
                            "emails": self.server.engine.list_emails(),
                            "state": self.server.engine.bootstrap_snapshot(),
                        },
                    )
                    return

            if path.startswith("/api/cards/"):
                card_id = path[len("/api/cards/"):].strip("/")
                if "/" not in card_id and card_id:
                    self.server.engine.cards.delete_card(card_id)
                    self.server.engine.bus.publish("state", self.server.engine.bootstrap_snapshot())
                    self._send_json(200, {"ok": True, "cards": self.server.engine.cards.list_cards()})
                    return

            if path.startswith("/api/proxies/"):
                proxy_id = path[len("/api/proxies/"):].strip("/")
                if "/" not in proxy_id and proxy_id:
                    self.server.engine.delete_proxy(proxy_id)
                    self._send_json(200, {"ok": True, "proxies": self.server.engine.list_proxies()})
                    return

            if path.startswith("/api/proxy-pool/subscriptions/"):
                sid = path[len("/api/proxy-pool/subscriptions/"):].strip("/")
                if sid and "/" not in sid:
                    removed = self._pool().delete_subscription(sid)
                    self._send_json(200, {"removed_nodes": removed, "pool": self._pool().snapshot()})
                    return

            self._send_error_json(404, "not found")
        except Exception as exc:
            self._send_api_error("DELETE", path, exc)

    # ------------------------------------------------------------ run screenshots

    def _serve_run_screenshot(self, path: str) -> None:
        raw_rel = path[len("/api/screenshots/"):]
        parts = raw_rel.split("/")
        if len(parts) != 3 or any(not p for p in parts):
            self._send_error_json(400, "invalid screenshot path")
            return
        task_id, run_id, filename = parts
        for seg in (task_id, run_id, filename):
            if ".." in seg or seg in (".", "..") or not SAFE_PATH_SEGMENT_RE.match(seg):
                self._send_error_json(400, "invalid screenshot path")
                return

        base_dir = (self.server.cfg.data_dir / "screenshots").resolve()
        candidate = (base_dir / task_id / run_id / filename).resolve()
        if not candidate.is_relative_to(base_dir):
            self._send_error_json(400, "invalid screenshot path")
            return

        if not candidate.is_file():
            self._send_error_json(404, "screenshot not found")
            return

        try:
            data = candidate.read_bytes()
        except OSError:
            self._send_error_json(404, "screenshot not found")
            return

        self.send_response(200)
        self._security_headers()
        self.send_header("Content-Type", "image/png")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    # ------------------------------------------------------------ noVNC proxy

    def _proxy_novnc(self, path: str, query: str) -> None:
        browser = self.server.browser
        if browser is not None and getattr(browser, "display_pool", None) is not None:
            self._serve_session_novnc(path)
            return
        parsed = urllib.parse.urlparse(self.server.cfg.novnc_url or "")
        if not parsed.hostname:
            self._send_error_json(503, "noVNC is not configured")
            return
        host = parsed.hostname
        port = parsed.port or 6080
        clean_target = path[len("/novnc"):] or "/vnc.html"
        if not clean_target.startswith("/"):
            clean_target = "/" + clean_target
        decoded_target = urllib.parse.unquote(clean_target)
        if (
            ".." in decoded_target
            or "\\" in decoded_target
            or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in clean_target)
            or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in (query or ""))
            or any(ch.isspace() for ch in clean_target)
            or any(ch.isspace() for ch in (query or ""))
        ):
            self._send_error_json(400, "invalid noVNC path")
            return
        target = f"{clean_target}?{query}" if query else clean_target

        upgrade = (self.headers.get("Upgrade") or "").strip().lower()
        conn_tokens = {t.strip().lower() for t in (self.headers.get("Connection") or "").split(",")}
        if upgrade == "websocket":
            if clean_target != "/websockify" or "upgrade" not in conn_tokens:
                self._send_error_json(400, "invalid WebSocket upgrade target")
                return
            if not self._check_same_origin(require_origin=True):
                return
            self._tunnel_websocket(host, port, target)
            return

        cacheable = not clean_target.endswith(".html") and not query
        cached: tuple[int, str, bytes] | None = None
        if cacheable:
            with self.server._novnc_cache_lock:
                cached = self.server._novnc_cache.get(clean_target)

        if cached is not None:
            status_code, ctype, body = cached
        else:
            conn = http.client.HTTPConnection(host, port, timeout=20)
            try:
                conn.request("GET", target, headers={"Host": f"{host}:{port}", "Connection": "close"})
                resp = conn.getresponse()
                body = resp.read()
                status_code = resp.status
                ctype = resp.getheader("Content-Type", "application/octet-stream")
                if cacheable and status_code == 200 and len(body) <= 2 * 1024 * 1024:
                    with self.server._novnc_cache_lock:
                        if len(self.server._novnc_cache) < 256:
                            self.server._novnc_cache[clean_target] = (status_code, ctype, body)
            except Exception:
                try:
                    self._send_error_json(502, "noVNC backend unavailable")
                except Exception:
                    pass
                return
            finally:
                conn.close()

        self.send_response(status_code)
        self._security_headers(allow_novnc=True)
        self.send_header("Content-Type", ctype)
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _serve_session_novnc(self, path: str) -> None:
        """Per-session mode: noVNC static files from disk, WebSocket bridged to the session's unix socket."""
        ws = SESSION_WS_RE.match(path)
        if (self.headers.get("Upgrade") or "").strip().lower() == "websocket":
            if ws is None:
                self._send_error_json(400, "invalid WebSocket upgrade target")
                return
            if not self._check_same_origin(require_origin=True):
                return
            self._bridge_session_vnc(ws.group(1))
            return
        root = self.server.cfg.novnc_web_root
        prefix = SESSION_VIEWER_PREFIX if path.startswith(SESSION_VIEWER_PREFIX) else "/novnc/"
        rel = urllib.parse.unquote(path[len(prefix):]).lstrip("/") or "vnc.html"
        # /novnc/v/<version>/... is content-addressed: cache it for good (see novnc_assets).
        rel, immutable = novnc_assets.split_version(rel, novnc_assets.asset_version(root))
        cache_control = novnc_assets.IMMUTABLE_CACHE if immutable else "no-cache"
        try:
            base = root.resolve(strict=True)
            target = (base / rel).resolve(strict=True)
            target.relative_to(base)
            if not target.is_file():
                raise FileNotFoundError(rel)
            st = target.stat()
        except (OSError, ValueError):
            self._send_error_json(404, "not found")
            return
        etag = f'"{st.st_mtime_ns:x}-{st.st_size:x}"'
        # A compressing reverse proxy weakens the tag (W/"..."), so compare weakly (RFC 9110 13.1.2).
        offered = {t.strip().removeprefix("W/") for t in (self.headers.get("If-None-Match") or "").split(",")}
        if etag in offered or "*" in offered:
            self.send_response(304)
            self._security_headers(allow_novnc=True)
            self.send_header("ETag", etag)
            self.send_header("Cache-Control", cache_control)
            self.end_headers()
            return
        body = target.read_bytes()
        if rel == "vnc.html":
            body = novnc_assets.with_module_preload(body, novnc_assets.module_graph(root))
        ctype = mimetypes.guess_type(target.name)[0] or "application/octet-stream"
        if target.suffix == ".js":
            ctype = "text/javascript"
        encoded = novnc_assets.should_gzip(ctype, len(body), self.headers.get("Accept-Encoding") or "")
        if encoded:
            body = novnc_assets.gzipped(f"{rel}\0{etag}", body)
        self.send_response(200)
        self._security_headers(allow_novnc=True)
        self.send_header("Content-Type", ctype)
        if encoded:
            self.send_header("Content-Encoding", "gzip")
        self.send_header("Vary", "Accept-Encoding")
        self.send_header("ETag", etag)
        self.send_header("Cache-Control", cache_control)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _bridge_session_vnc(self, task_id: str) -> None:
        self.close_connection = True
        ws_key = (self.headers.get("Sec-WebSocket-Key") or "").strip()
        offered = [p.strip() for p in (self.headers.get("Sec-WebSocket-Protocol") or "").split(",") if p.strip()]
        if not WS_KEY_RE.match(ws_key) or (self.headers.get("Sec-WebSocket-Version") or "").strip() != "13":
            self._send_error_json(400, "invalid WebSocket upgrade headers")
            return
        try:
            disp = self.server.browser.vnc_display(task_id)
        except Exception:
            log.exception("vnc display lookup failed for %s", task_id[:6])
            disp = None
        if disp is None:
            self._send_error_json(404, "no live browser display for this task")
            return
        vnc = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            vnc.settimeout(5)
            vnc.connect(str(disp.vnc_socket))
        except OSError:
            vnc.close()
            self._send_error_json(502, "VNC display unavailable")
            return
        try:
            self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        except OSError:
            pass
        lines = [
            "HTTP/1.1 101 Switching Protocols",
            "Upgrade: websocket",
            "Connection: Upgrade",
            f"Sec-WebSocket-Accept: {vnc_bridge.accept_key(ws_key)}",
        ]
        if "binary" in offered:
            lines.append("Sec-WebSocket-Protocol: binary")
        try:
            self.connection.sendall(("\r\n".join(lines) + "\r\n\r\n").encode("latin1"))
            vnc_bridge.relay(
                self.connection, self.rfile, vnc, on_input=disp.note_input, stopping=self.server.streams_closed
            )
        except OSError:
            pass
        finally:
            vnc.close()

    def _tunnel_websocket(self, host: str, port: int, target: str) -> None:
        """Low-latency bidirectional WebSocket TCP tunnel for noVNC websockify."""
        self.close_connection = True
        ws_key = (self.headers.get("Sec-WebSocket-Key") or "").strip()
        ws_ver = (self.headers.get("Sec-WebSocket-Version") or "").strip()
        proto = (self.headers.get("Sec-WebSocket-Protocol") or "").strip()
        if (
            not WS_KEY_RE.match(ws_key)
            or ws_ver != "13"
            or (proto and not WS_PROTO_RE.match(proto))
            or any(ord(ch) < 0x20 or ord(ch) == 0x7F or ch.isspace() for ch in target)
        ):
            self._send_error_json(400, "invalid WebSocket upgrade headers")
            return

        try:
            upstream = socket.create_connection((host, port), timeout=15)
        except OSError:
            self._send_error_json(502, "noVNC backend unavailable")
            return
        try:
            for sock in (upstream, self.connection):
                try:
                    sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
                except OSError:
                    pass

            req_lines = [
                f"GET {target} HTTP/1.1",
                f"Host: {host}:{port}",
                "Upgrade: websocket",
                "Connection: Upgrade",
                f"Sec-WebSocket-Key: {ws_key}",
                "Sec-WebSocket-Version: 13",
            ]
            if proto:
                req_lines.append(f"Sec-WebSocket-Protocol: {proto}")
            upstream.sendall(("\r\n".join(req_lines) + "\r\n\r\n").encode("latin1"))

            # Read upstream HTTP upgrade response headers and verify genuine 101 Switching Protocols
            buf = b""
            while b"\r\n\r\n" not in buf and len(buf) < 16384:
                chunk = upstream.recv(4096)
                if not chunk:
                    break
                buf += chunk
            if b"\r\n\r\n" not in buf:
                self._send_error_json(502, "invalid WebSocket upstream response")
                return
            header_block = buf.split(b"\r\n\r\n", 1)[0].decode("latin1", errors="replace")
            header_lines = header_block.split("\r\n")
            status_line = header_lines[0] if header_lines else ""
            has_ws_upgrade = any(
                line.lower().startswith("upgrade:") and "websocket" in line.lower()
                for line in header_lines[1:]
            )
            if not status_line.startswith("HTTP/1.1 101 ") or not has_ws_upgrade:
                self._send_error_json(502, "noVNC upstream refused WebSocket upgrade")
                return
            self.connection.sendall(buf)

            client = self.connection
            upstream.settimeout(2.0)
            client.settimeout(2.0)
            closed = threading.Event()

            def _pump(src: socket.socket, dst: socket.socket) -> None:
                try:
                    while not closed.is_set() and not self.server.streams_closed.is_set():
                        try:
                            data = src.recv(65536)
                        except socket.timeout:
                            continue
                        if not data:
                            break
                        dst.sendall(data)
                except (BrokenPipeError, ConnectionResetError, OSError):
                    pass
                finally:
                    closed.set()
                    try:
                        dst.shutdown(socket.SHUT_WR)
                    except OSError:
                        pass

            t_down = threading.Thread(target=_pump, args=(upstream, client), name="novnc-down", daemon=True)
            t_down.start()
            _pump(client, upstream)
            t_down.join(timeout=3.0)
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass
        finally:
            try:
                upstream.close()
            except Exception:
                pass

    # ------------------------------------------------------------ auth & SSE

    def _handle_login(self) -> None:
        ip = self._client_ip()
        if not self.server.limiter.allowed(ip):
            self._send_error_json(429, "too many login failures; retry in 5 minutes")
            return
        body = self._read_json()
        candidate = str(body.get("password") or "")
        if not hmac.compare_digest(candidate.encode("utf-8"), self.server.cfg.admin_password.encode("utf-8")):
            self.server.limiter.record_failure(ip)
            self._send_error_json(401, "invalid password")
            return
        self.server.limiter.reset(ip)
        expires = int(time.time()) + SESSION_TTL_SECONDS
        token = self.server.sign_session(expires)
        cookie_parts = [
            f"{SESSION_COOKIE}={token}",
            "Path=/",
            "HttpOnly",
            "SameSite=Strict",
            f"Max-Age={SESSION_TTL_SECONDS}",
        ]
        if self._is_https():
            cookie_parts.append("Secure")
        self._send_json(200, {"ok": True}, extra_headers=[("Set-Cookie", "; ".join(cookie_parts))])

    def _is_https(self) -> bool:
        return self.headers.get("X-Forwarded-Proto", "").lower() == "https" or (
            not self._is_direct_loopback() and self.server.cfg.public_url.startswith("https://")
        )

    def _handle_logout(self) -> None:
        self.server.revoke_session(self.headers.get("Cookie", ""))
        cookie = f"{SESSION_COOKIE}=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0"
        if self._is_https():
            cookie += "; Secure"
        self._send_json(200, {"ok": True}, extra_headers=[("Set-Cookie", cookie)])

    def _handle_sse(self) -> None:
        with self.server._sse_lock:
            if self.server._sse_active >= MAX_SSE_CLIENTS:
                self._send_error_json(429, "too many active event streams")
                return
            self.server._sse_active += 1

        self.send_response(200)
        self._security_headers()
        self.send_header("Content-Type", "text/event-stream; charset=utf-8")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "keep-alive")
        self.send_header("X-Accel-Buffering", "no")
        self.end_headers()

        q, unsub = self.server.engine.bus.subscribe()
        try:
            self.wfile.write(b": connected\n\n")
            self.wfile.flush()
            while not self.server.streams_closed.is_set():
                try:
                    ev_name, payload = q.get(timeout=25.0)
                    line = f"event: {ev_name}\ndata: {json.dumps(payload, ensure_ascii=False)}\n\n"
                    self.wfile.write(line.encode("utf-8"))
                    self.wfile.flush()
                except queue.Empty:
                    self.wfile.write(b": ping\n\n")
                    self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass
        finally:
            unsub()
            with self.server._sse_lock:
                self.server._sse_active = max(0, self.server._sse_active - 1)

    # ------------------------------------------------------------ SPA static serving

    def _serve_static(self, req_path: str) -> None:
        root = _static_root().resolve()
        rel = urllib.parse.unquote(req_path).lstrip("/")
        is_index_fallback = False

        if not rel:
            target = root / "index.html"
            is_index_fallback = True
        else:
            candidate = (root / rel).resolve()
            if candidate.is_relative_to(root) and candidate.is_file():
                target = candidate
                is_index_fallback = target.name == "index.html"
            else:
                target = root / "index.html"
                is_index_fallback = True

        if not target.is_file():
            self._send_error_json(404, "not found")
            return

        data = target.read_bytes()
        ctype = _guess_content_type(target)
        is_hashed_asset = (not is_index_fallback) and (
            rel.startswith("assets/") or "/assets/" in f"/{rel}"
        )
        cache_control = "public, max-age=31536000, immutable" if is_hashed_asset else "no-cache"

        self.send_response(200)
        self._security_headers()
        self.send_header("Content-Type", ctype)
        self.send_header("Cache-Control", cache_control)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
