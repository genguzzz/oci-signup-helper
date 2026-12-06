"""Security regression tests covering RCE, SSRF, CSRF, CRLF/path traversal, auth, and redaction."""

from __future__ import annotations

import json
import threading
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

import pytest

from selfhost_helper.cards import CardVault
from selfhost_helper.config import load_config, validate_loopback_proxy_url
from selfhost_helper.engine import TaskEngine, ValidationError
from selfhost_helper.live_debugger import run_extended_debug_action
from selfhost_helper.privacy import redact_text
from selfhost_helper.resources import ResourceVault
from selfhost_helper.server import AssistantHTTPServer
from selfhost_helper.store import EncryptedStateStore


def _start_test_server(tmp_path: Path):
    cfg = load_config({
        "SELFHOST_LISTEN": "127.0.0.1:8098",
        "SELFHOST_PASSWORD": "vault-password-1234",
        "SELFHOST_ADMIN_PASSWORD": "admin-password-5678",
        "SELFHOST_DATA_DIR": str(tmp_path),
        "SELFHOST_NOVNC_URL": "http://127.0.0.1:6080/vnc.html",
        "SELFHOST_PUBLIC_URL": "https://panel.example.com",
    })
    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    cards = CardVault(store)
    resources = ResourceVault(store)
    engine = TaskEngine(cfg, store, cards, resources=resources)

    class _DummyBrowser:
        def snapshot(self):
            return {"status": "idle", "task_id": ""}

        def sessions_snapshot(self):
            return []

        def inspect_live(self, task_id: str = ""):
            return {"ok": True, "task_id": task_id}

        def debug_action(self, payload: dict[str, Any], task_id: str = ""):
            return run_extended_debug_action(None, None, payload) or {"ok": True}

    srv = AssistantHTTPServer(cfg, engine, store.session_secret, browser=_DummyBrowser())
    # Rebind to an ephemeral port for isolation
    srv.server_close()
    cfg_ephem = load_config({
        "SELFHOST_LISTEN": "127.0.0.1:18991",
        "SELFHOST_PASSWORD": "vault-password-1234",
        "SELFHOST_ADMIN_PASSWORD": "admin-password-5678",
        "SELFHOST_DATA_DIR": str(tmp_path),
        "SELFHOST_NOVNC_URL": "http://127.0.0.1:6080/vnc.html",
        "SELFHOST_PUBLIC_URL": "https://panel.example.com",
    })
    srv = AssistantHTTPServer(cfg_ephem, engine, store.session_secret, browser=_DummyBrowser())
    t = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
    t.start()
    return srv, engine, f"http://127.0.0.1:{srv.server_port}"


def _req(url: str, method: str = "GET", body: dict | None = None, headers: dict[str, str] | None = None):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    hdrs = {"Content-Type": "application/json"} if body is not None else {}
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=10) as resp:
            return resp.status, dict(resp.headers), resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read().decode("utf-8", "replace")


def _login_cookie(base: str) -> str:
    # Reverse-proxied request must receive Secure cookie even without X-Forwarded-Proto when public_url is https
    st_p, hdrs_p, _ = _req(
        f"{base}/api/login",
        "POST",
        {"password": "admin-password-5678"},
        headers={"X-Forwarded-For": "203.0.113.10"},
    )
    assert st_p == 200
    sc_p = hdrs_p.get("Set-Cookie") or hdrs_p.get("set-cookie") or ""
    assert "HttpOnly" in sc_p and "SameSite=Strict" in sc_p and "Secure" in sc_p

    # Direct HTTP loopback login keeps CookieJar compatibility for local tools/live_debug.py
    st, hdrs, _ = _req(f"{base}/api/login", "POST", {"password": "admin-password-5678"})
    assert st == 200
    sc = hdrs.get("Set-Cookie") or hdrs.get("set-cookie") or ""
    assert "HttpOnly" in sc and "SameSite=Strict" in sc and "Secure" not in sc
    return sc.split(";", 1)[0]


def test_rce_exec_python_disabled_and_eval_js_opt_in(monkeypatch) -> None:
    monkeypatch.delenv("SELFHOST_DEBUG_EVAL", raising=False)
    with pytest.raises(ValueError, match="permanently disabled"):
        run_extended_debug_action(None, None, {"action": "exec_python", "code": "import os; result = 1"})
    with pytest.raises(ValueError, match="eval_js is disabled"):
        run_extended_debug_action(None, None, {"action": "eval_js", "script": "() => document.cookie"})


def test_http_security_debug_loopback_csrf_novnc_and_logout(tmp_path: Path) -> None:
    srv, engine, base = _start_test_server(tmp_path)
    try:
        cookie = _login_cookie(base)

        # 1. Debug API blocked when request arrives via reverse proxy headers
        st, _, _ = _req(
            f"{base}/api/browser/debug/inspect",
            "GET",
            headers={"Cookie": cookie, "X-Forwarded-For": "203.0.113.5"},
        )
        assert st == 403

        st, _, _ = _req(
            f"{base}/api/browser/debug/action",
            "POST",
            {"action": "query", "selector": "body"},
            headers={"Cookie": cookie, "X-Real-IP": "203.0.113.5"},
        )
        assert st == 403

        # Direct local loopback can call inspect, but exec_python is still rejected (400)
        st, _, _ = _req(f"{base}/api/browser/debug/inspect", "GET", headers={"Cookie": cookie})
        assert st == 200
        st, _, _ = _req(
            f"{base}/api/browser/debug/action",
            "POST",
            {"action": "exec_python", "code": "result = 42"},
            headers={"Cookie": cookie},
        )
        assert st == 400

        # 2. Cross-site CSRF Origin / Sec-Fetch-Site blocked
        st, _, _ = _req(
            f"{base}/api/tasks",
            "POST",
            {"name": "csrf"},
            headers={"Cookie": cookie, "Origin": "https://evil.attacker.example"},
        )
        assert st == 403

        st, _, _ = _req(
            f"{base}/api/tasks",
            "POST",
            {"name": "csrf"},
            headers={"Cookie": cookie, "Sec-Fetch-Site": "cross-site"},
        )
        assert st == 403

        # Unauthenticated logout blocked (401)
        st, _, _ = _req(f"{base}/api/logout", "POST")
        assert st == 401

        # 3. noVNC path traversal, WebSocket smuggling & CSWSH blocked
        import base64
        import http.client

        sample_ws_key = base64.b64encode(b"0123456789abcdef").decode("ascii")

        def _ws_raw(req_path: str, headers: dict[str, str]) -> int:
            conn = http.client.HTTPConnection("127.0.0.1", srv.server_port, timeout=5)
            try:
                conn.request("GET", req_path, headers=headers)
                resp = conn.getresponse()
                resp.read()
                return resp.status
            finally:
                conn.close()

        st, _, _ = _req(f"{base}/novnc/%2e%2e/etc/passwd", "GET", headers={"Cookie": cookie})
        assert st == 400

        # WebSocket upgrade to non-websockify path rejected (400)
        assert _ws_raw(
            "/novnc/vnc.html",
            {
                "Cookie": cookie,
                "Upgrade": "websocket",
                "Connection": "Upgrade",
                "Origin": base,
                "Sec-WebSocket-Key": sample_ws_key,
                "Sec-WebSocket-Version": "13",
            },
        ) == 400

        # WebSocket upgrade without Origin (CSWSH) or wrong scheme rejected (403)
        assert _ws_raw(
            "/novnc/websockify",
            {
                "Cookie": cookie,
                "Upgrade": "websocket",
                "Connection": "Upgrade",
                "Sec-WebSocket-Key": sample_ws_key,
                "Sec-WebSocket-Version": "13",
            },
        ) == 403

        assert _ws_raw(
            "/novnc/websockify",
            {
                "Cookie": cookie,
                "Upgrade": "websocket",
                "Connection": "Upgrade",
                "Origin": "http://panel.example.com",
                "Sec-WebSocket-Key": sample_ws_key,
                "Sec-WebSocket-Version": "13",
            },
        ) == 403

        # Invalid Sec-WebSocket-Key or Version rejected (400)
        assert _ws_raw(
            "/novnc/websockify",
            {
                "Cookie": cookie,
                "Upgrade": "websocket",
                "Connection": "Upgrade",
                "Origin": base,
                "Sec-WebSocket-Key": "invalid key with spaces",
                "Sec-WebSocket-Version": "13",
            },
        ) == 400

        assert _ws_raw(
            "/novnc/websockify",
            {
                "Cookie": cookie,
                "Upgrade": "websocket",
                "Connection": "Upgrade",
                "Origin": base,
                "Sec-WebSocket-Key": sample_ws_key,
                "Sec-WebSocket-Version": "99",
            },
        ) == 400

        # 4. SSRF blocked on open_task_link
        for bad_url in (
            "http://127.0.0.1:8317/v1/models",
            "https://127.0.0.1:8098/healthz",
            "http://169.254.169.254/latest/meta-data/",
            "https://evil.example.com/verify?token=abc",
            "javascript:alert(1)",
            "https://user:pass@signup.oraclecloud.com/verify",
            "https://signup.oraclecloud.com/\r\nX-Injected: 1",
        ):
            with pytest.raises(ValidationError):
                engine.open_task_link("nonexistent", bad_url)
    finally:
        srv.close_streams()
        srv.shutdown()
        srv.server_close()


def test_proxy_url_rejects_control_chars_and_privacy_redacts_api_keys() -> None:
    for bad in (
        "socks5://127.0.0.1:10808\r\n--output=/tmp/pwn",
        "socks5://127.0.0.1:10808 --config",
        "http://127.0.0.1:8080\x00",
    ):
        with pytest.raises(ValueError):
            validate_loopback_proxy_url(bad, allow_empty=False)

    # Also verify browser_engine goto SSRF validation (including non-canonical IPs, single-label, *.localhost)
    from selfhost_helper.browser_engine import _validate_debug_goto_url
    from selfhost_helper.config import is_local_or_private_host

    assert is_local_or_private_host("169.254.169.254") is False
    assert is_local_or_private_host("fe80::1") is False

    for bad_goto in (
        "http://127.0.0.1:8317/v1/models",
        "http://127.1:8098/",
        "http://2130706433:8098/",
        "http://0x7f000001:8098/",
        "http://2852039166/latest/meta-data/",
        "http://localhost:8096/api/messages",
        "http://localhost.:8098/",
        "http://sub.localhost:8098/",
        "http://mailhub:8096/api/messages",
        "http://169.254.169.254/latest/meta-data/",
        "http://10.0.0.1/admin",
        "http://192.168.1.1/",
        "http://host.docker.internal:8096/",
        "http://gateway.docker.internal/",
        "file:///etc/passwd",
        "https://example.com/\r\nX: 1",
    ):
        with pytest.raises(ValueError):
            _validate_debug_goto_url(bad_goto)
    assert _validate_debug_goto_url("https://signup.oraclecloud.com/") == "https://signup.oraclecloud.com/"

    # Verify RedactingFilter redacts exception tracebacks too
    import logging
    from selfhost_helper.privacy import RedactingFilter

    flt = RedactingFilter(extra_secrets=("my-super-vault-secret",))
    try:
        raise RuntimeError("failed with my-super-vault-secret and sk-proj-abc1234567890XYZ1234")
    except RuntimeError:
        import sys
        rec = logging.LogRecord("test", logging.ERROR, __file__, 1, "boom", (), sys.exc_info())
    assert flt.filter(rec) is True
    assert rec.exc_info is None
    assert rec.exc_text is not None
    assert "my-super-vault-secret" not in rec.exc_text
    assert "sk-proj-abc1234567890XYZ1234" not in rec.exc_text

    sample = (
        "Authorization: Bearer super_secret_token "
        "x-api-key: ant_secret_value "
        "key=sk-proj-abc1234567890XYZ1234 "
        "gh=ghp_1234567890abcdefghij123456 "
        "mail=alice.test@example.com phone=+1 408 555 0199"
    )
    redacted = redact_text(sample)
    assert "super_secret_token" not in redacted
    assert "ant_secret_value" not in redacted
    assert "sk-proj-abc1234567890XYZ1234" not in redacted
    assert "ghp_1234567890abcdefghij123456" not in redacted
    assert "alice.test@example.com" not in redacted
    assert "408 555 0199" not in redacted
