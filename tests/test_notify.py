"""Unit tests for notification settings and Bark delivery to a loopback server."""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Iterator
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

import pytest

from selfhost_helper.notify import Message, NotifyError, NotifyHub, task_message
from selfhost_helper.store import EncryptedStateStore

TOKEN = "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ"
DEFAULT_EVENTS = ["task_started", "task_awaiting_human", "task_completed", "task_failed"]


def _make_store(tmp_path: Path) -> EncryptedStateStore:
    return EncryptedStateStore(tmp_path / "vault", "test-vault-secret-1234")


def _close(hub: NotifyHub) -> None:
    hub.shutdown()
    hub._pool.shutdown(wait=True)


class _Server(ThreadingHTTPServer):
    requests: list[tuple[str, bytes]]
    status: int
    payload: dict[str, Any]


class _Handler(BaseHTTPRequestHandler):
    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length", "0") or 0)
        raw = self.rfile.read(length)
        server = self.server
        if not isinstance(server, _Server):
            raise AssertionError("expected recording server")
        server.requests.append((self.path, raw))
        body = json.dumps(server.payload).encode()
        self.send_response(server.status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format: str, *args: Any) -> None:
        return


@contextmanager
def _bark_server(status: int = 200, payload: dict[str, Any] | None = None) -> Iterator[_Server]:
    server = _Server(("127.0.0.1", 0), _Handler)
    server.requests = []
    server.status = status
    server.payload = {"code": 200, "message": "success"} if payload is None else payload
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        thread.join(timeout=3)
        server.server_close()


def _wait(server: _Server, count: int, timeout: float) -> None:
    deadline = time.monotonic() + timeout
    while len(server.requests) < count and time.monotonic() < deadline:
        time.sleep(0.02)


def _device_url(server: _Server) -> str:
    port = server.server_address[1]
    return f"http://127.0.0.1:{port}/DEVICEKEY"


def test_default_public_settings(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        public = hub.public_settings()
    finally:
        _close(hub)
    for channel in ("telegram", "bark"):
        assert public[channel]["enabled"] is False
        assert public[channel]["state"] == "disabled"
    assert public["events"] == DEFAULT_EVENTS


def test_telegram_token_is_write_only(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        hub.update({"telegram": {"enabled": True, "bot_token": TOKEN, "chat_id": "42"}})
        public = hub.public_settings()
        assert public["telegram"]["has_token"] is True
        assert public["telegram"]["state"] == "ok"
        assert TOKEN not in json.dumps(public)
        hub.update({"telegram": {"enabled": True, "chat_id": "42"}})
        assert hub.public_settings()["telegram"]["has_token"] is True
        hub.update({"telegram": {"clear_token": True}})
        cleared = hub.public_settings()["telegram"]
        assert cleared["enabled"] is True
        assert cleared["has_token"] is False
        assert cleared["state"] == "not_configured"
    finally:
        _close(hub)


def test_invalid_settings_raise(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with pytest.raises(NotifyError):
            hub.update({"telegram": {"chat_id": "abc"}})
        with pytest.raises(NotifyError):
            hub.update({"telegram": {"bot_token": "nocolon"}})
        with pytest.raises(NotifyError):
            hub.update({"bark": {"device_urls": "not a url"}})
        with pytest.raises(NotifyError):
            hub.update({"bark": {"icon": "http://x/icon.png"}})
        with pytest.raises(NotifyError):
            hub.update({"telegram": {"proxy_url": "socks5://8.8.8.8:1080"}})
    finally:
        _close(hub)


def test_settings_persist(tmp_path: Path) -> None:
    store = _make_store(tmp_path)
    hub = NotifyHub(store)
    try:
        hub.update({"telegram": {"enabled": True, "bot_token": TOKEN, "chat_id": "42"}})
        snapshot = hub.public_settings()
    finally:
        _close(hub)
    reopened = NotifyHub(store)
    try:
        assert reopened.public_settings() == snapshot
    finally:
        _close(reopened)


def test_bark_send_test_posts_time_sensitive_message(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with _bark_server() as server:
            hub.update({"bark": {"enabled": True, "device_urls": _device_url(server)}})
            assert hub.send_test("bark") == {"ok": True, "error": ""}
            assert len(server.requests) == 1
            path, raw = server.requests[0]
            assert path == "/DEVICEKEY"
            payload = json.loads(raw)
            assert isinstance(payload["title"], str) and payload["title"]
            assert isinstance(payload["body"], str) and payload["body"]
            assert isinstance(payload["group"], str) and payload["group"]
            assert payload["level"] == "timeSensitive"
    finally:
        _close(hub)


def test_bark_http_error_hides_device_key(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with _bark_server(500, {"code": 500, "message": "DEVICEKEY failed"}) as server:
            hub.update({"bark": {"enabled": True, "device_urls": _device_url(server)}})
            result = hub.send_test("bark")
            assert result["ok"] is False
            assert "DEVICEKEY" not in result["error"]
    finally:
        _close(hub)


def test_emit_respects_event_switches(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with _bark_server() as server:
            hub.update(
                {
                    "bark": {"enabled": True, "device_urls": _device_url(server)},
                    "events": ["task_completed"],
                }
            )
            assert hub.emit(task_message("task_started", "T", "no")) is False
            _wait(server, 1, 0.4)
            assert server.requests == []
            assert hub.emit(task_message("task_completed", "T", "yes")) is True
            _wait(server, 1, 3.0)
            assert len(server.requests) == 1
    finally:
        _close(hub)


def test_emit_redacts_email_and_card(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with _bark_server() as server:
            hub.update({"bark": {"enabled": True, "device_urls": _device_url(server)}})
            message = Message(
                "task_completed",
                "Notice",
                "mail alice.smith@example.com pan 4111 1111 1111 1111",
            )
            assert hub.emit(message) is True
            _wait(server, 1, 3.0)
            payload = json.loads(server.requests[0][1])
            assert "alice.smith" not in payload["body"]
            assert "4111 1111 1111 1111" not in payload["body"]
    finally:
        _close(hub)


def test_include_detail_false_sends_title_as_body(tmp_path: Path) -> None:
    hub = NotifyHub(_make_store(tmp_path))
    try:
        with _bark_server() as server:
            hub.update(
                {
                    "bark": {"enabled": True, "device_urls": _device_url(server)},
                    "include_detail": False,
                }
            )
            message = Message("task_completed", "PlainTitle", "detail that must be omitted")
            assert hub.emit(message) is True
            _wait(server, 1, 3.0)
            payload = json.loads(server.requests[0][1])
            assert payload["body"] == "PlainTitle"
            assert "detail that must be omitted" not in payload["body"]
    finally:
        _close(hub)


def test_task_message_includes_name_detail_and_stage() -> None:
    message = task_message("task_failed", "T1", "boom", "一阶段 · 基础信息")
    assert "T1" in message.title
    assert "boom" in message.body
    assert "阶段：一阶段 · 基础信息" in message.body
