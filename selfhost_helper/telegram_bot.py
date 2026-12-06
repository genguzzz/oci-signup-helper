"""Single-user Telegram bot for status notifications and safe guided-flow control.

Security and compliance guarantees:
- Strictly restricted to one TELEGRAM_ALLOWED_CHAT_ID; all other chats are ignored.
- Supports ONLY safe control commands: /status, /resume, /pause, /purge, /help.
- Never collects, stores, logs, or relays CAPTCHA answers, verification codes,
  passwords, payment credentials, or identity documents. Any free-text message,
  photo, or document receives a warning and is immediately discarded.
- Optional outbound proxy (SOCKS5/HTTP) is strictly allowlisted to api.telegram.org
  (and localhost in unit tests) — it is not a general-purpose browser.
"""

from __future__ import annotations

import http.client
import json
import logging
import socket
import ssl
import struct
import threading
import time
from typing import Any, Callable
from urllib.parse import urlparse

from .config import ALLOWED_TELEGRAM_HOSTS, LOCAL_HOSTS
from .privacy import redact_text

log = logging.getLogger("selfhost_helper.telegram")


class ProxyPolicyError(ValueError):
    """Raised if code ever attempts to route a non-allowlisted host through the proxy."""


def assert_telegram_host_allowed(target_url: str) -> tuple[str, str, int, str]:
    """Ensure the outbound Telegram client ONLY connects to api.telegram.org (or localhost in tests)."""
    parsed = urlparse(target_url)
    scheme = parsed.scheme.lower()
    host = (parsed.hostname or "").lower()
    if scheme not in {"http", "https"}:
        raise ProxyPolicyError(f"unsupported scheme: {scheme}")
    if host not in ALLOWED_TELEGRAM_HOSTS and host not in LOCAL_HOSTS:
        raise ProxyPolicyError(
            f"proxy host policy violation: '{host}' is not allowed; "
            "the optional outbound proxy is strictly limited to api.telegram.org"
        )
    port = parsed.port or (443 if scheme == "https" else 80)
    path = parsed.path or "/"
    if parsed.query:
        path = f"{path}?{parsed.query}"
    return scheme, host, port, path


def _socks5_connect(proxy_host: str, proxy_port: int, dest_host: str, dest_port: int, timeout: float) -> socket.socket:
    """Minimal RFC 1928 SOCKS5 TCP connect (no-auth, remote DNS resolution)."""
    sock = socket.create_connection((proxy_host, proxy_port), timeout=timeout)
    try:
        sock.settimeout(timeout)
        # Greeting: VER=5, NMETHODS=1, METHOD=0 (no auth)
        sock.sendall(b"\x05\x01\x00")
        resp = _recv_exact(sock, 2)
        if resp != b"\x05\x00":
            raise OSError(f"SOCKS5 handshake rejected: {resp!r}")

        host_bytes = dest_host.encode("idna")
        if len(host_bytes) > 255:
            raise ValueError("destination hostname too long")
        # Request: VER=5, CMD=1 (CONNECT), RSV=0, ATYP=3 (DOMAINNAME)
        req = b"\x05\x01\x00\x03" + bytes([len(host_bytes)]) + host_bytes + struct.pack("!H", dest_port)
        sock.sendall(req)

        header = _recv_exact(sock, 4)
        if header[0] != 5 or header[1] != 0:
            raise OSError(f"SOCKS5 connect failed (reply={header[1]})")
        atyp = header[3]
        if atyp == 1:
            _recv_exact(sock, 4 + 2)
        elif atyp == 3:
            alen = _recv_exact(sock, 1)[0]
            _recv_exact(sock, alen + 2)
        elif atyp == 4:
            _recv_exact(sock, 16 + 2)
        else:
            raise OSError(f"SOCKS5 unknown ATYP {atyp}")
        return sock
    except Exception:
        sock.close()
        raise


def _recv_exact(sock: socket.socket, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = sock.recv(n - len(buf))
        if not chunk:
            raise OSError("unexpected EOF from SOCKS5 proxy")
        buf.extend(chunk)
    return bytes(buf)


def _http_proxy_connect(proxy_host: str, proxy_port: int, dest_host: str, dest_port: int, timeout: float) -> socket.socket:
    """Minimal HTTP CONNECT tunnel."""
    sock = socket.create_connection((proxy_host, proxy_port), timeout=timeout)
    try:
        sock.settimeout(timeout)
        connect_req = (
            f"CONNECT {dest_host}:{dest_port} HTTP/1.1\r\n"
            f"Host: {dest_host}:{dest_port}\r\n"
            "Proxy-Connection: Keep-Alive\r\n\r\n"
        ).encode("ascii")
        sock.sendall(connect_req)
        buf = b""
        while b"\r\n\r\n" not in buf and len(buf) < 8192:
            chunk = sock.recv(1024)
            if not chunk:
                break
            buf += chunk
        status_line = buf.split(b"\r\n", 1)[0].decode("latin1", errors="replace")
        if " 200 " not in status_line:
            raise OSError(f"HTTP proxy CONNECT failed: {status_line}")
        return sock
    except Exception:
        sock.close()
        raise


class _ProxiedHTTPSConnection(http.client.HTTPSConnection):
    def __init__(self, host: str, port: int, proxy_url: str, timeout: float, context: ssl.SSLContext) -> None:
        super().__init__(host, port=port, timeout=timeout, context=context)
        self._proxy_url = proxy_url

    def connect(self) -> None:
        p = urlparse(self._proxy_url)
        scheme = p.scheme.lower()
        if scheme in {"socks5", "socks5h"}:
            raw_sock = _socks5_connect(p.hostname or "", p.port or 1080, self.host, self.port, float(self.timeout or 15))
        elif scheme in {"http", "https"}:
            raw_sock = _http_proxy_connect(p.hostname or "", p.port or 8080, self.host, self.port, float(self.timeout or 15))
        else:
            raise ProxyPolicyError(f"unsupported proxy scheme: {scheme}")
        self.sock = self._context.wrap_socket(raw_sock, server_hostname=self.host)


class TelegramClient:
    """Low-level Telegram Bot API client with token redaction and strict host policy."""

    def __init__(self, token: str, api_base: str = "https://api.telegram.org", proxy_url: str = "") -> None:
        self.token = token
        self.api_base = api_base.rstrip("/")
        self.proxy_url = proxy_url.strip()
        assert_telegram_host_allowed(self.api_base)

    def call(self, method: str, payload: dict[str, Any] | None = None, timeout: float = 15.0) -> dict[str, Any]:
        target_url = f"{self.api_base}/bot{self.token}/{method}"
        scheme, host, port, path = assert_telegram_host_allowed(target_url)
        body = json.dumps(payload or {}).encode("utf-8")
        headers = {"Content-Type": "application/json", "Accept": "application/json"}

        use_proxy = bool(self.proxy_url) and host not in LOCAL_HOSTS
        conn: http.client.HTTPConnection
        if scheme == "https":
            ctx = ssl.create_default_context()
            if use_proxy:
                conn = _ProxiedHTTPSConnection(host, port, self.proxy_url, timeout, ctx)
            else:
                conn = http.client.HTTPSConnection(host, port=port, timeout=timeout, context=ctx)
        else:
            conn = http.client.HTTPConnection(host, port=port, timeout=timeout)

        try:
            conn.request("POST", path, body=body, headers=headers)
            resp = conn.getresponse()
            raw = resp.read(256 * 1024).decode("utf-8", errors="replace")
            if resp.status != 200:
                raise RuntimeError(redact_text(f"telegram HTTP {resp.status}: {raw[:200]}", (self.token,)))
            data = json.loads(raw)
            if not data.get("ok"):
                raise RuntimeError(redact_text(f"telegram API error: {data.get('description', 'unknown')}", (self.token,)))
            return data
        except Exception as exc:
            raise RuntimeError(redact_text(str(exc), (self.token,))) from None
        finally:
            conn.close()

    def send_message(self, chat_id: str, text: str) -> None:
        self.call(
            "sendMessage",
            {
                "chat_id": chat_id,
                "text": text,
                "disable_web_page_preview": True,
            },
            timeout=15.0,
        )

    def get_updates(self, offset: int, poll_seconds: int) -> list[dict[str, Any]]:
        data = self.call(
            "getUpdates",
            {
                "offset": offset,
                "timeout": poll_seconds,
                "allowed_updates": ["message"],
            },
            timeout=float(poll_seconds) + 10.0,
        )
        result = data.get("result")
        return result if isinstance(result, list) else []


class TelegramBot:
    """Single-user Telegram bot for status alerts and safe /status /resume /pause /purge commands."""

    SAFETY_WARNING = (
        "For your security, this bot only accepts commands (/status, /resume, /pause, /purge, /help). "
        "Please never send CAPTCHA answers, one-time verification codes, passwords, payment card details, "
        "or identity documents here. Your message was not stored or logged."
    )

    HELP_TEXT = (
        "Self-hosted helper bot (single-user, accessibility mode)\n\n"
        "Commands:\n"
        "/status - Show current step and voice-friendly guidance\n"
        "/resume - Resume after you complete a human verification step on the site page\n"
        "/pause  - Pause the guided workflow\n"
        "/purge  - Immediately delete all temporary saved details from the server\n"
        "/help   - Show this message\n\n"
        "Security reminder: Never send CAPTCHA answers, OTP codes, passwords, card numbers, or ID documents."
    )

    def __init__(
        self,
        *,
        client: TelegramClient,
        allowed_chat_id: str,
        on_status: Callable[[], str],
        on_resume: Callable[[], str],
        on_pause: Callable[[], str],
        on_purge: Callable[[], str],
        poll_seconds: int = 25,
    ) -> None:
        self.client = client
        self.allowed_chat_id = str(allowed_chat_id).strip()
        self._on_status = on_status
        self._on_resume = on_resume
        self._on_pause = on_pause
        self._on_purge = on_purge
        self.poll_seconds = poll_seconds
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._offset = 0

    def notify(self, text: str) -> None:
        try:
            self.client.send_message(self.allowed_chat_id, text)
        except Exception as exc:
            log.warning("telegram notify failed: %s", exc)

    def handle_update(self, update: dict[str, Any]) -> str | None:
        """Process a single Telegram update safely. Returns reply text (or None if ignored)."""
        msg = update.get("message")
        if not isinstance(msg, dict):
            return None
        chat = msg.get("chat") or {}
        chat_id = str(chat.get("id", "")).strip()
        if chat_id != self.allowed_chat_id:
            # Strict single-user isolation: ignore unauthorized chats completely.
            log.info("ignored telegram update from unauthorized chat")
            return None

        # Reject photos, documents, voice clips, contacts, etc. without logging content.
        for forbidden_media in ("photo", "document", "video", "audio", "voice", "contact"):
            if forbidden_media in msg:
                return self.SAFETY_WARNING

        raw_text = msg.get("text")
        if not isinstance(raw_text, str):
            return self.SAFETY_WARNING

        cmd = raw_text.strip().split()[0].lower() if raw_text.strip() else ""
        # Strip optional @botusername suffix
        if "@" in cmd:
            cmd = cmd.split("@", 1)[0]

        if cmd in {"/start", "/help"}:
            return self.HELP_TEXT
        if cmd == "/status":
            return self._on_status()
        if cmd == "/resume":
            return self._on_resume()
        if cmd == "/pause":
            return self._on_pause()
        if cmd == "/purge":
            return self._on_purge()

        # Any free-form text (could accidentally be an OTP code or CAPTCHA answer) is never echoed or logged.
        return self.SAFETY_WARNING

    def start(self) -> None:
        if self._thread and self._thread.is_alive():
            return
        self._stop.clear()
        self._thread = threading.Thread(target=self._poll_loop, name="telegram-bot", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        if self._thread:
            self._thread.join(timeout=3.0)

    def _poll_loop(self) -> None:
        log.info("telegram bot polling started (single authorized chat)")
        while not self._stop.is_set():
            try:
                updates = self.client.get_updates(self._offset, self.poll_seconds)
                for upd in updates:
                    uid = upd.get("update_id")
                    if isinstance(uid, int) and uid >= self._offset:
                        self._offset = uid + 1
                    reply = self.handle_update(upd)
                    if reply:
                        self.notify(reply)
            except Exception as exc:
                log.warning("telegram poll error: %s", exc)
                self._stop.wait(5.0)
