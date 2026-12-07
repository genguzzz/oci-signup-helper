"""Per-session display ownership, idle release, forced stop, slot accounting and the VNC bridge."""

from __future__ import annotations

import io
import os
import socket
import struct
import threading
import time
from contextlib import contextmanager
from pathlib import Path
from types import SimpleNamespace
from typing import Any

import pytest

from selfhost_helper import vnc_bridge
from selfhost_helper.browser_manager import BrowserManager

from test_browser_driver import SAMPLE_CARD, SAMPLE_PROFILE, FakeMail, FakePage

OPTIONS = {"auto_solve_captcha": True, "auto_email_verify": True, "auto_submit_payment": True, "auto_start_trial": False}


class FakeDisplay:
    def __init__(self, owner: str, number: int) -> None:
        self.owner = owner
        self.name = f":{number}"
        self.vnc_socket = Path(f"/nonexistent/vnc-{number}.sock")
        self.last_input_at = 0.0

    def note_input(self) -> None:
        self.last_input_at = time.monotonic()


class FakePool:
    def __init__(self) -> None:
        self.live: dict[str, FakeDisplay] = {}
        self.released: list[FakeDisplay] = []
        self.gone = threading.Event()
        self._n = 200

    def acquire(self, owner: str) -> FakeDisplay:
        self._n += 1
        disp = FakeDisplay(owner, self._n)
        self.live[owner] = disp
        return disp

    def release(self, owner: str, expected: Any = None) -> bool:
        disp = self.live.get(owner)
        if disp is None or (expected is not None and disp is not expected):
            return False
        del self.live[owner]
        self.released.append(disp)
        self.gone.set()
        return True

    def ensure_vnc(self, owner: str) -> FakeDisplay | None:
        return self.live.get(owner)

    def close_all(self) -> None:
        for owner in list(self.live):
            self.release(owner)


def _factory(page: FakePage, launches: list[dict[str, Any]], *, hang_until: threading.Event | None = None):
    class FakeContext:
        def new_page(self) -> FakePage:
            return page

    class FakeBrowser:
        def new_context(self, **kwargs: Any) -> FakeContext:
            return FakeContext()

        def close(self) -> None:
            pass

    class FakeChromium:
        def launch(self, **kwargs: Any) -> FakeBrowser:
            launches.append(kwargs)
            if hang_until is not None:
                # Stands in for a browser call stuck until its X server disappears.
                hang_until.wait(10)
                raise RuntimeError("Target closed: X connection lost")
            return FakeBrowser()

    class FakePW:
        chromium = FakeChromium()

    @contextmanager
    def _sync_pw():
        yield FakePW()

    return lambda: _sync_pw


def _wait(pred, timeout: float = 10.0) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if pred():
            return True
        time.sleep(0.02)
    return False


def _manager(tmp_path: Path, pool: FakePool, factory, **kwargs: Any) -> BrowserManager:
    return BrowserManager(
        novnc_url="/novnc/vnc.html?autoconnect=1&path=novnc/websockify/{task}",
        screenshots_dir=tmp_path / "shots",
        mail=FakeMail(),
        playwright_factory=factory,
        wait_scale=0.005,
        display_pool=pool,  # type: ignore[arg-type]
        **kwargs,
    )


# ------------------------------------------------------------ display ownership


def test_session_runs_on_its_own_display_and_releases_it_on_stop(tmp_path: Path) -> None:
    pool, launches = FakePool(), []
    mgr = _manager(tmp_path, pool, _factory(FakePage(payment_mode="declined"), launches))
    mgr.start("taskA", SAMPLE_PROFILE, card=SAMPLE_CARD, options=OPTIONS, run_id="r1")
    assert _wait(lambda: mgr.snapshot("taskA")["status"] == "awaiting_human")
    disp = pool.live["taskA"]
    assert launches[0]["env"]["DISPLAY"] == disp.name
    snap = mgr.snapshot("taskA")
    assert snap["display"] == disp.name
    assert snap["novnc_url"].endswith("path=novnc/websockify/taskA")
    assert mgr.vnc_display("taskA") is disp
    mgr.stop("taskA")
    assert pool.released == [disp] and "taskA" not in pool.live
    assert mgr.vnc_display("taskA") is None


def test_forgotten_blocker_is_released_after_operator_idle_timeout(tmp_path: Path) -> None:
    pool = FakePool()
    mgr = _manager(tmp_path, pool, _factory(FakePage(payment_mode="declined"), []), operator_idle_seconds=1)
    mgr.start("taskA", SAMPLE_PROFILE, card=SAMPLE_CARD, options=OPTIONS, run_id="r1")
    assert _wait(lambda: mgr.snapshot("taskA")["status"] == "awaiting_human")
    assert _wait(lambda: mgr.snapshot("taskA")["status"] == "stopped", timeout=5)
    assert "without operator activity" in mgr.snapshot("taskA")["detail"]
    assert _wait(lambda: not mgr.has_session("taskA"), timeout=3)
    assert pool.live == {}


def test_vnc_input_keeps_a_waiting_session_alive(tmp_path: Path) -> None:
    pool = FakePool()
    mgr = _manager(tmp_path, pool, _factory(FakePage(payment_mode="declined"), []), operator_idle_seconds=1)
    mgr.start("taskA", SAMPLE_PROFILE, card=SAMPLE_CARD, options=OPTIONS, run_id="r1")
    assert _wait(lambda: mgr.snapshot("taskA")["status"] == "awaiting_human")
    for _ in range(8):  # 2 s of input, twice the idle limit
        pool.live["taskA"].note_input()
        time.sleep(0.25)
    assert mgr.snapshot("taskA")["status"] == "awaiting_human"
    mgr.stop("taskA")


def test_stop_of_a_stuck_session_tears_down_its_display_to_unblock_it(tmp_path: Path) -> None:
    pool, launches = FakePool(), []
    mgr = _manager(tmp_path, pool, _factory(FakePage(), launches, hang_until=pool.gone))
    mgr.start("taskA", SAMPLE_PROFILE, card=SAMPLE_CARD, options=OPTIONS, run_id="r1")
    assert _wait(lambda: len(launches) == 1)
    started = time.monotonic()
    snap = mgr.stop("taskA")
    assert time.monotonic() - started < 5
    assert snap["status"] == "stopped"
    assert not mgr.has_session("taskA")
    assert pool.live == {} and len(pool.released) == 1


# ------------------------------------------------------------ slot accounting


class StubSession:
    def __init__(self, tid: str, status: str, *, alive: bool, stop_requested: bool = False, updated: str = "") -> None:
        self.task_id = tid
        self.state = SimpleNamespace(status=status, updated_at=updated)
        self.is_alive = alive
        self.stop_requested = stop_requested
        self.stopped = False

    def stop(self) -> None:
        self.stopped = True
        self.is_alive = False


def test_kept_alive_browsers_are_closed_oldest_first_to_make_room() -> None:
    mgr = BrowserManager(max_concurrent=2)
    old = StubSession("old", "completed", alive=True, updated="2026-01-01T00:00:00Z")
    new = StubSession("new", "completed", alive=True, updated="2026-01-02T00:00:00Z")
    busy = StubSession("busy", "running", alive=True)
    mgr._sessions.update({"old": old, "new": new, "busy": busy})
    mgr._reserve_slot("next")
    assert (old.stopped, new.stopped, busy.stopped) == (True, True, False)


def test_stopped_session_whose_thread_is_still_exiting_keeps_its_slot() -> None:
    mgr = BrowserManager(max_concurrent=1)
    mgr._sessions["stuck"] = StubSession("stuck", "stopped", alive=True, stop_requested=True)
    with pytest.raises(RuntimeError, match="maximum concurrent"):
        mgr._reserve_slot("next")
    mgr._sessions["stuck"].is_alive = False
    mgr._reserve_slot("next")


# ------------------------------------------------------------ WebSocket bridge


def _client_frame(opcode: int, payload: bytes) -> bytes:
    mask = os.urandom(4)
    masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
    return struct.pack("!BB", 0x80 | opcode, 0x80 | len(payload)) + mask + masked


def _read_server_frame(sock: socket.socket) -> tuple[int, bytes]:
    head = sock.recv(2)
    length = head[1] & 0x7F
    if length == 126:
        length = struct.unpack("!H", sock.recv(2))[0]
    data = b""
    while len(data) < length:
        data += sock.recv(length - len(data))
    return head[0] & 0x0F, data


def test_bridge_relays_both_ways_tracks_input_and_answers_ping() -> None:
    browser_side, panel_side = socket.socketpair()
    vnc_panel, vnc_server = socket.socketpair()
    inputs: list[float] = []
    reader = panel_side.makefile("rb")
    t = threading.Thread(
        target=vnc_bridge.relay,
        args=(panel_side, reader, vnc_panel),
        kwargs={"on_input": lambda: inputs.append(1.0), "stopping": threading.Event()},
        daemon=True,
    )
    t.start()
    vnc_server.sendall(b"RFB 003.008\n")
    assert _read_server_frame(browser_side) == (vnc_bridge.OP_BINARY, b"RFB 003.008\n")
    browser_side.sendall(_client_frame(vnc_bridge.OP_BINARY, b"\x03\x01\x00\x00\x00\x00\x05\x00\x03\x84"))
    assert vnc_server.recv(64) == b"\x03\x01\x00\x00\x00\x00\x05\x00\x03\x84"
    assert inputs == []  # FramebufferUpdateRequest is not operator input
    browser_side.sendall(_client_frame(vnc_bridge.OP_BINARY, b"\x05\x01\x00\x10\x00\x20"))
    assert vnc_server.recv(64) == b"\x05\x01\x00\x10\x00\x20"
    assert inputs == [1.0]
    browser_side.sendall(_client_frame(vnc_bridge.OP_PING, b"hi"))
    assert _read_server_frame(browser_side) == (vnc_bridge.OP_PONG, b"hi")
    vnc_server.close()  # display released: the viewer gets a close frame
    assert _read_server_frame(browser_side)[0] == vnc_bridge.OP_CLOSE
    t.join(5)
    assert not t.is_alive()


def test_bridge_rejects_unmasked_or_oversized_client_frames() -> None:
    with pytest.raises(vnc_bridge._Closed):
        vnc_bridge.read_frame(io.BytesIO(struct.pack("!BB", 0x82, 2) + b"ab"))
    with pytest.raises(vnc_bridge._Closed):
        vnc_bridge.read_frame(io.BytesIO(struct.pack("!BBQ", 0x82, 0xFF, vnc_bridge.MAX_CLIENT_FRAME + 1)))


def test_accept_key_matches_rfc6455_example() -> None:
    assert vnc_bridge.accept_key("dGhlIHNhbXBsZSBub25jZQ==") == "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="


# ------------------------------------------------------------ noVNC static files


def test_novnc_static_files_revalidate_with_weak_etags_and_stay_inside_web_root(tmp_path: Path) -> None:
    from selfhost_helper.config import load_config
    from selfhost_helper.engine import TaskEngine
    from selfhost_helper.cards import CardVault
    from selfhost_helper.resources import ResourceVault
    from selfhost_helper.server import AssistantHTTPServer
    from selfhost_helper.store import EncryptedStateStore
    from test_api_integration import HttpClient

    web = tmp_path / "novnc"
    (web / "app").mkdir(parents=True)
    (web / "vnc.html").write_text("<html><head></head>vnc</html>")
    (web / "app" / "ui.js").write_text("export {}")
    (tmp_path / "secret.txt").write_text("nope")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    cfg = load_config({
        "SELFHOST_LISTEN": f"127.0.0.1:{port}",
        "SELFHOST_PASSWORD": "vault-pass-1234",
        "SELFHOST_ADMIN_PASSWORD": "admin-pass-5678",
        "SELFHOST_DATA_DIR": str(tmp_path / "data"),
        "SELFHOST_NOVNC_WEB_ROOT": str(web),
        "SELFHOST_DISPLAY_MODE": "session",
        "SELFHOST_BROWSER_HEADLESS": "false",
    })
    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    engine = TaskEngine(cfg, store, CardVault(store), resources=ResourceVault(store))
    browser = BrowserManager(display_pool=FakePool())  # type: ignore[arg-type]
    srv = AssistantHTTPServer(cfg, engine, store.session_secret, browser=browser)
    threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True).start()
    try:
        client = HttpClient(f"http://127.0.0.1:{port}")
        assert client.request("GET", "/novnc/vnc.html")[0] == 401
        client.json("POST", "/api/login", {"password": "admin-pass-5678"})
        status, headers, body = client.request("GET", "/novnc/app/ui.js")
        assert (status, body) == (200, b"export {}")
        assert headers["content-type"] == "text/javascript"
        etag = headers["etag"]
        import http.client

        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
        conn.request("GET", "/novnc/app/ui.js", headers={"Cookie": client.cookie, "If-None-Match": f"W/{etag}"})
        assert conn.getresponse().status == 304
        conn.close()
        assert client.request("GET", "/novnc/%2e%2e/secret.txt")[0] == 404
        assert client.request("GET", "/novnc/v/app/ui.js")[2] == b"export {}"
        assert client.request("GET", "/novnc/v/%2e%2e/%2e%2e/secret.txt")[0] == 404
        # Unversioned files revalidate; the current content version is cached for good.
        assert client.request("GET", "/novnc/v/app/ui.js")[1]["cache-control"] == "no-cache"
        from selfhost_helper import novnc_assets

        version = novnc_assets.asset_version(web)
        status, headers, body = client.request("GET", f"/novnc/v/{version}/app/ui.js")
        assert (status, body, headers["cache-control"]) == (200, b"export {}", novnc_assets.IMMUTABLE_CACHE)
        assert client.request("GET", "/novnc/v/000000000000/app/ui.js")[1]["cache-control"] == "no-cache"
        status, _, body = client.request("GET", f"/novnc/v/{version}/vnc.html")
        assert body == b'<html><head><link rel="modulepreload" href="app/ui.js"></head>vnc</html>'
        assert client.request("GET", f"/novnc/v/{version}/%2e%2e/%2e%2e/secret.txt")[0] == 404
    finally:
        srv.shutdown()
        srv.server_close()


def test_bridge_pings_an_idle_viewer_so_dead_ones_time_out(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(vnc_bridge, "POLL_SECONDS", 0.05)
    monkeypatch.setattr(vnc_bridge, "PING_SECONDS", 0.1)
    monkeypatch.setattr(vnc_bridge, "CLIENT_IDLE_SECONDS", 0.5)
    browser_side, panel_side = socket.socketpair()
    vnc_panel, vnc_server = socket.socketpair()
    t = threading.Thread(
        target=vnc_bridge.relay,
        args=(panel_side, panel_side.makefile("rb"), vnc_panel),
        kwargs={"on_input": lambda: None, "stopping": threading.Event()},
        daemon=True,
    )
    t.start()
    assert _read_server_frame(browser_side)[0] == vnc_bridge.OP_PING
    # The viewer never answers: the bridge gives up after CLIENT_IDLE_SECONDS.
    t.join(3)
    assert not t.is_alive()
    assert vnc_server.recv(16) == b""
