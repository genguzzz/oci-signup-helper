"""Panel-configured push notifications: Telegram and Bark (iOS), modelled on restockd's notify hub.

Settings live in the encrypted store (``notify.enc``) and are edited from the panel. The bot token
and Bark device URLs are write-only through the API: reads return ``has_*`` flags and a masked hint.

Messages are built from task names, stage names and status text only. Every body passes through
:func:`privacy.redact_text`, so a stray e-mail address or card number never leaves the server.
Sends run on a small worker pool so a slow push service never blocks the task engine.
"""

from __future__ import annotations

import http.client
import json
import logging
import ssl
import threading
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from typing import Any
from urllib.parse import urlsplit

from .config import validate_loopback_proxy_url
from .privacy import redact_text
from .store import EncryptedStateStore
from .telegram_bot import _http_proxy_connect, _socks5_connect

log = logging.getLogger("selfhost_helper.notify")

STORE_NAME = "notify"
TELEGRAM_API = "https://api.telegram.org"
SEND_TIMEOUT = 15.0

# Event ids (also the keys of the per-event switches in the panel).
EV_STARTED = "task_started"
EV_HUMAN = "task_awaiting_human"
EV_COMPLETED = "task_completed"
EV_FAILED = "task_failed"
EV_STOPPED = "task_stopped"
EV_PROXY = "proxy_pool"
ALL_EVENTS = (EV_STARTED, EV_HUMAN, EV_COMPLETED, EV_FAILED, EV_STOPPED, EV_PROXY)
DEFAULT_EVENTS = (EV_STARTED, EV_HUMAN, EV_COMPLETED, EV_FAILED)
# Bark "timeSensitive" breaks through iOS Focus: only for events that need the person now.
TIME_SENSITIVE = {EV_HUMAN, EV_COMPLETED, EV_FAILED}
EVENT_EMOJI = {EV_STARTED: "▶️", EV_HUMAN: "🙋", EV_COMPLETED: "✅", EV_FAILED: "❌", EV_STOPPED: "⏹", EV_PROXY: "🌐"}


class NotifyError(ValueError):
    """Bad notification settings (maps to HTTP 400)."""


@dataclass
class Message:
    event: str
    title: str
    body: str = ""
    url: str = ""


def _default_settings() -> dict[str, Any]:
    return {
        "telegram": {"enabled": False, "bot_token": "", "chat_id": "", "proxy_url": ""},
        "bark": {"enabled": False, "device_urls": "", "group": "表单助手", "sound": "", "icon": "", "proxy_url": ""},
        "events": list(DEFAULT_EVENTS),
        "include_detail": True,
    }


def _split_list(raw: str) -> list[str]:
    out = []
    for item in str(raw or "").replace(",", "\n").replace(";", "\n").split():
        item = item.strip().rstrip("/")
        if item.startswith(("https://", "http://")):
            out.append(item)
    return out


def _mask_bark(url: str) -> str:
    parts = urlsplit(url)
    return f"{parts.scheme}://{parts.netloc}/…" if parts.netloc else "…"


def _mask_token(token: str) -> str:
    return f"{token[:4]}…{token[-3:]}" if len(token) > 10 else ("已设置" if token else "")


# ------------------------------------------------------------------------------- transport


def post_json(url: str, payload: dict[str, Any], *, proxy_url: str = "", timeout: float = SEND_TIMEOUT) -> tuple[int, str]:
    """POST JSON to ``url``, optionally tunnelled through a loopback SOCKS5/HTTP proxy."""
    parts = urlsplit(url)
    if parts.scheme not in {"http", "https"} or not parts.hostname:
        raise NotifyError("push URL must be http(s)")
    host = parts.hostname
    port = parts.port or (443 if parts.scheme == "https" else 80)
    path = (parts.path or "/") + (f"?{parts.query}" if parts.query else "")
    body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    conn: http.client.HTTPConnection
    if parts.scheme == "https":
        conn = http.client.HTTPSConnection(host, port, timeout=timeout, context=ssl.create_default_context())
    else:
        conn = http.client.HTTPConnection(host, port, timeout=timeout)
    if proxy_url:
        proxy = urlsplit(proxy_url)
        if proxy.scheme in {"socks5", "socks5h"}:
            raw = _socks5_connect(proxy.hostname or "", proxy.port or 1080, host, port, timeout)
        else:
            raw = _http_proxy_connect(proxy.hostname or "", proxy.port or 8080, host, port, timeout)
        if parts.scheme == "https":
            conn.sock = ssl.create_default_context().wrap_socket(raw, server_hostname=host)
        else:
            conn.sock = raw
    try:
        conn.request("POST", path, body=body, headers={"Content-Type": "application/json; charset=utf-8"})
        resp = conn.getresponse()
        return resp.status, resp.read(4096).decode("utf-8", errors="replace")
    finally:
        conn.close()


def send_telegram(cfg: dict[str, Any], msg: Message) -> None:
    token = str(cfg.get("bot_token") or "")
    text = f"{msg.title}"
    if msg.body:
        text += f"\n{msg.body}"
    if msg.url:
        text += f"\n{msg.url}"
    payload = {"chat_id": cfg.get("chat_id"), "text": text[:4000], "disable_web_page_preview": True}
    try:
        status, raw = post_json(f"{TELEGRAM_API}/bot{token}/sendMessage", payload, proxy_url=cfg.get("proxy_url") or "")
    except Exception as exc:
        raise RuntimeError(redact_text(f"telegram: {exc}", (token,))) from None
    if status != 200:
        raise RuntimeError(redact_text(f"telegram: HTTP {status} {raw[:160]}", (token,)))


def send_bark(cfg: dict[str, Any], msg: Message) -> None:
    targets = _split_list(cfg.get("device_urls") or "")
    if not targets:
        raise RuntimeError("bark: no device URL")
    payload: dict[str, Any] = {
        "title": msg.title,
        "body": msg.body or msg.title,
        "group": cfg.get("group") or "表单助手",
        "level": "timeSensitive" if msg.event in TIME_SENSITIVE else "active",
    }
    for key in ("sound", "icon"):
        if cfg.get(key):
            payload[key] = cfg[key]
    if msg.url:
        payload["url"] = msg.url
    failures = []
    for target in targets:
        try:
            status, raw = post_json(target, payload, proxy_url=cfg.get("proxy_url") or "")
            code = json.loads(raw).get("code") if raw.strip().startswith("{") else None
            if status != 200 or (code is not None and code != 200):
                failures.append(f"{_mask_bark(target)} HTTP {status}")
        except Exception as exc:
            failures.append(f"{_mask_bark(target)} {redact_text(str(exc), (target,))[:120]}")
    if failures:
        raise RuntimeError("bark: " + "; ".join(failures))


SENDERS = {"telegram": send_telegram, "bark": send_bark}


# ------------------------------------------------------------------------------- hub


class NotifyHub:
    """Holds settings, validates updates, and fans messages out to ready channels."""

    def __init__(self, store: EncryptedStateStore, *, allow_non_local: bool = False, public_url: str = "") -> None:
        self._store = store
        self._allow_non_local = allow_non_local
        self.public_url = public_url.rstrip("/")
        self._lock = threading.RLock()
        self._settings = _default_settings()
        self._last: dict[str, dict[str, str]] = {}
        self._pool = ThreadPoolExecutor(max_workers=2, thread_name_prefix="notify")
        raw = store.load_named(STORE_NAME)
        if isinstance(raw, dict):
            for key in ("telegram", "bark"):
                if isinstance(raw.get(key), dict):
                    self._settings[key].update(raw[key])
            if isinstance(raw.get("events"), list):
                self._settings["events"] = [e for e in raw["events"] if e in ALL_EVENTS]
            if "include_detail" in raw:
                self._settings["include_detail"] = bool(raw["include_detail"])

    # ---------------------------------------------------------------- settings

    def _ready(self, channel: str) -> bool:
        cfg = self._settings[channel]
        if channel == "telegram":
            return bool(cfg.get("bot_token") and cfg.get("chat_id"))
        return bool(_split_list(cfg.get("device_urls") or ""))

    def channel_state(self, channel: str) -> str:
        if not self._settings[channel].get("enabled"):
            return "disabled"
        return "ok" if self._ready(channel) else "not_configured"

    def public_settings(self) -> dict[str, Any]:
        with self._lock:
            tg = self._settings["telegram"]
            bark = self._settings["bark"]
            return {
                "telegram": {
                    "enabled": bool(tg.get("enabled")),
                    "chat_id": tg.get("chat_id", ""),
                    "proxy_url": tg.get("proxy_url", ""),
                    "has_token": bool(tg.get("bot_token")),
                    "token_hint": _mask_token(str(tg.get("bot_token") or "")),
                    "state": self.channel_state("telegram"),
                    "last": self._last.get("telegram"),
                },
                "bark": {
                    "enabled": bool(bark.get("enabled")),
                    "group": bark.get("group", ""),
                    "sound": bark.get("sound", ""),
                    "icon": bark.get("icon", ""),
                    "proxy_url": bark.get("proxy_url", ""),
                    "device_count": len(_split_list(bark.get("device_urls") or "")),
                    "device_hints": [_mask_bark(u) for u in _split_list(bark.get("device_urls") or "")],
                    "state": self.channel_state("bark"),
                    "last": self._last.get("bark"),
                },
                "events": list(self._settings["events"]),
                "all_events": list(ALL_EVENTS),
                "include_detail": bool(self._settings["include_detail"]),
            }

    def _proxy(self, raw: Any) -> str:
        try:
            return validate_loopback_proxy_url(str(raw or ""), allow_empty=True, allow_non_local=self._allow_non_local)
        except ValueError as exc:
            raise NotifyError(str(exc)) from None

    def update(self, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            new = json.loads(json.dumps(self._settings))
            tg_in = data.get("telegram")
            if isinstance(tg_in, dict):
                tg = new["telegram"]
                if "enabled" in tg_in:
                    tg["enabled"] = bool(tg_in["enabled"])
                if "chat_id" in tg_in:
                    chat = str(tg_in.get("chat_id") or "").strip()
                    if chat and not chat.lstrip("-").isdigit():
                        raise NotifyError("Telegram chat ID must be numeric (groups start with -100)")
                    tg["chat_id"] = chat
                token = str(tg_in.get("bot_token") or "").strip()
                if token:
                    if ":" not in token or any(c.isspace() for c in token) or len(token) > 100:
                        raise NotifyError("Telegram bot token looks wrong (expected 123456:ABC...)")
                    tg["bot_token"] = token
                if tg_in.get("clear_token"):
                    tg["bot_token"] = ""
                if "proxy_url" in tg_in:
                    tg["proxy_url"] = self._proxy(tg_in.get("proxy_url"))
            bark_in = data.get("bark")
            if isinstance(bark_in, dict):
                bark = new["bark"]
                if "enabled" in bark_in:
                    bark["enabled"] = bool(bark_in["enabled"])
                urls_raw = str(bark_in.get("device_urls") or "").strip()
                if urls_raw:
                    urls = _split_list(urls_raw)
                    if not urls:
                        raise NotifyError("Bark device URL must look like https://api.day.app/<device key>")
                    bark["device_urls"] = "\n".join(urls)
                if bark_in.get("clear_devices"):
                    bark["device_urls"] = ""
                for key, limit in (("group", 40), ("sound", 40), ("icon", 300)):
                    if key in bark_in:
                        bark[key] = str(bark_in.get(key) or "").strip()[:limit]
                if bark.get("icon") and not str(bark["icon"]).startswith("https://"):
                    raise NotifyError("Bark icon must be an https:// URL")
                if "proxy_url" in bark_in:
                    bark["proxy_url"] = self._proxy(bark_in.get("proxy_url"))
            if isinstance(data.get("events"), list):
                new["events"] = [e for e in ALL_EVENTS if e in data["events"]]
            if "include_detail" in data:
                new["include_detail"] = bool(data["include_detail"])
            self._settings = new
            self._store.save_named(STORE_NAME, new)
        return self.public_settings()

    @property
    def secrets(self) -> tuple[str, ...]:
        with self._lock:
            return tuple(
                s
                for s in (self._settings["telegram"].get("bot_token"), *_split_list(self._settings["bark"].get("device_urls")))
                if s
            )

    @property
    def any_enabled(self) -> bool:
        with self._lock:
            return any(self.channel_state(c) == "ok" for c in SENDERS)

    # ---------------------------------------------------------------- sending

    def _send_now(self, channel: str, cfg: dict[str, Any], msg: Message) -> str:
        try:
            SENDERS[channel](cfg, msg)
            self._last[channel] = {"ok": "1", "event": msg.event, "error": ""}
            return ""
        except Exception as exc:
            err = redact_text(str(exc), self.secrets)[:300]
            self._last[channel] = {"ok": "", "event": msg.event, "error": err}
            log.warning("%s notification failed: %s", channel, err)
            return err

    def _clean(self, msg: Message) -> Message:
        body = msg.body if self._settings.get("include_detail", True) else ""
        return Message(
            event=msg.event,
            title=redact_text(msg.title, ())[:200],
            body=redact_text(body, ())[:1500],
            url=msg.url or self.public_url,
        )

    def emit(self, msg: Message) -> bool:
        """Queue ``msg`` for every ready channel when its event is switched on. Returns True if queued."""
        with self._lock:
            if msg.event not in self._settings["events"]:
                return False
            targets = [(c, dict(self._settings[c])) for c in SENDERS if self.channel_state(c) == "ok"]
            clean = self._clean(msg)
        for channel, cfg in targets:
            self._pool.submit(self._send_now, channel, cfg, clean)
        return bool(targets)

    def send_test(self, channel: str) -> dict[str, Any]:
        if channel not in SENDERS:
            raise NotifyError(f"unknown channel: {channel}")
        with self._lock:
            if not self._ready(channel):
                raise NotifyError("fill in and save this channel first")
            cfg = dict(self._settings[channel])
        msg = self._clean(Message(EV_COMPLETED, "🔔 表单助手测试通知", "通知通道工作正常。"))
        err = self._send_now(channel, cfg, msg)
        return {"ok": not err, "error": err}

    def shutdown(self) -> None:
        self._pool.shutdown(wait=False, cancel_futures=True)


def task_message(event: str, task_name: str, detail: str = "", stage: str = "") -> Message:
    titles = {
        EV_STARTED: "任务开始",
        EV_HUMAN: "需要人工处理",
        EV_COMPLETED: "任务完成",
        EV_FAILED: "任务失败",
        EV_STOPPED: "任务已停止",
    }
    emoji = EVENT_EMOJI.get(event, "")
    title = f"{emoji} {titles.get(event, event)} · {task_name}".strip()
    lines = []
    if stage:
        lines.append(f"阶段：{stage}")
    if detail:
        lines.append(detail)
    return Message(event=event, title=title, body="\n".join(lines))
