"""Integration tests for TaskEngine, Scheduler queue, ResourceVault, and AssistantHTTPServer."""

from __future__ import annotations

import json
import socket
import threading
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any

import pytest

from selfhost_helper.cards import CardVault
from selfhost_helper.config import load_config
from selfhost_helper.engine import TaskEngine
from selfhost_helper.resources import ResourceVault
from selfhost_helper.server import AssistantHTTPServer
from selfhost_helper.store import EncryptedStateStore


class FakeBrowserManager:
    """In-memory multi-session browser manager double for testing engine + HTTP endpoints."""

    ACTIVE_STATUSES = ("starting", "running", "awaiting_human", "paused")

    def __init__(self, screenshots_dir: Path, on_state: Any = None, max_concurrent: int = 4) -> None:
        self.screenshots_dir = screenshots_dir
        self.on_state = on_state
        self.max_concurrent = max_concurrent
        self.calls: list[tuple[str, Any]] = []
        self._sessions: dict[str, dict[str, Any]] = {}
        self._focused_task_id: str = ""

    def _idle_state(self) -> dict[str, Any]:
        return {
            "task_id": "",
            "run_id": "",
            "status": "idle",
            "detail": "Browser idle",
            "current_stage": "",
            "completed_stages": [],
            "stage_states": {},
            "blocker": None,
            "screenshots": [],
            "log": [],
            "updated_at": "2026-12-06T10:00:00Z",
            "novnc_url": "/novnc/vnc.html?autoconnect=1",
            "display": ":99",
            "proxy_url": "",
            "filled_fields": [],
            "captcha_present": False,
            "captcha_solved": False,
            "result_summary": "",
            "error": "",
            "has_screenshot": False,
            "latest_screenshot_url": "",
        }

    @property
    def active_task_ids(self) -> list[str]:
        return [tid for tid, st in self._sessions.items() if st["status"] in self.ACTIVE_STATUSES]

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
        if self._focused_task_id and self._focused_task_id in self._sessions:
            if self._sessions[self._focused_task_id]["status"] in self.ACTIVE_STATUSES:
                return self._focused_task_id
        for tid, st in self._sessions.items():
            if st["status"] in self.ACTIVE_STATUSES:
                return tid
        return ""

    def has_session(self, task_id: str) -> bool:
        st = self._sessions.get(task_id)
        return bool(st and st["status"] not in ("idle", "closed", "stopped"))

    def _resolve(self, task_id: str = "") -> dict[str, Any] | None:
        if task_id:
            return self._sessions.get(task_id)
        if self._focused_task_id and self._focused_task_id in self._sessions:
            return self._sessions[self._focused_task_id]
        for st in self._sessions.values():
            if st["status"] in self.ACTIVE_STATUSES:
                return st
        if self._sessions:
            return list(self._sessions.values())[-1]
        return None

    def _emit_state(self, state: dict[str, Any]) -> dict[str, Any]:
        snap = dict(state)
        if self.on_state:
            self.on_state(snap)
        return snap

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
        other_active = sum(
            1 for tid, st in self._sessions.items() if tid != task_id and st["status"] in self.ACTIVE_STATUSES
        )
        if other_active >= self.max_concurrent:
            raise RuntimeError(f"maximum concurrent browser sessions ({self.max_concurrent}) reached")
        self.calls.append(
            (
                "start",
                {
                    "task_id": task_id,
                    "start_stage": start_stage,
                    "run_id": run_id,
                    "has_card": bool(card),
                    "proxy_url": proxy_url or "",
                },
            )
        )
        stage = start_stage or "stage1_basic"
        st = self._idle_state()
        st.update(
            {
                "task_id": task_id,
                "run_id": run_id or f"run-test-{len(self._sessions) + 1}",
                "status": "running",
                "detail": f"Running {stage}",
                "current_stage": stage,
                "completed_stages": [],
                "stage_states": {
                    stage: {
                        "id": stage,
                        "status": "running",
                        "attempts": 1,
                        "started_at": "2026-12-06T10:00:00Z",
                        "finished_at": None,
                        "duration_ms": None,
                        "detail": "Filling form fields",
                        "blocker": None,
                        "last_error": "",
                        "screenshot_ids": [],
                    }
                },
                "blocker": None,
                "proxy_url": proxy_url or "",
                "log": [
                    {
                        "at": "2026-12-06T10:00:00Z",
                        "level": "info",
                        "stage": stage,
                        "message": f"Started stage {stage}",
                        "screenshot_id": "",
                    }
                ],
                "screenshots": [],
            }
        )
        self._sessions[task_id] = st
        self._focused_task_id = task_id
        return self._emit_state(st)

    def focus(self, task_id: str) -> dict[str, Any]:
        if task_id not in self._sessions:
            raise KeyError(f"browser session not found: {task_id}")
        self.calls.append(("focus", {"task_id": task_id}))
        self._focused_task_id = task_id
        return dict(self._sessions[task_id])

    def pause(self, task_id: str = "") -> dict[str, Any]:
        st = self._resolve(task_id)
        if st is None:
            return self.snapshot(task_id)
        self.calls.append(("pause", {"task_id": st["task_id"]}))
        stage = st["current_stage"] or "stage1_basic"
        st["status"] = "paused"
        st["detail"] = "Paused by operator"
        st["blocker"] = {
            "stage": stage,
            "reason": "Paused by operator",
            "hint": "Inspect in noVNC then click Resume or Retry Stage.",
            "screenshot_id": "",
            "screenshot_url": "",
            "occurred_at": "2026-12-06T10:00:05Z",
        }
        return self._emit_state(st)

    def resume(self, advance: bool = False, task_id: str = "") -> dict[str, Any]:
        st = self._resolve(task_id)
        if st is None:
            return self.snapshot(task_id)
        self.calls.append(("resume", {"advance": advance, "task_id": st["task_id"]}))
        st["status"] = "running"
        st["blocker"] = None
        st["detail"] = "Resumed"
        return self._emit_state(st)

    def retry_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        st = self._resolve(task_id)
        if st is None:
            return self.snapshot(task_id)
        self.calls.append(("retry_stage", {"stage_id": stage_id, "task_id": st["task_id"]}))
        target = stage_id or st["current_stage"] or "stage1_basic"
        st["current_stage"] = target
        st["status"] = "running"
        st["blocker"] = None
        st["detail"] = f"Retrying {target}"
        return self._emit_state(st)

    def skip_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        st = self._resolve(task_id)
        if st is None:
            return self.snapshot(task_id)
        self.calls.append(("skip_stage", {"stage_id": stage_id, "task_id": st["task_id"]}))
        target = stage_id or st["current_stage"] or "stage1_basic"
        if target not in st["completed_stages"]:
            st["completed_stages"].append(target)
        st["status"] = "running"
        st["blocker"] = None
        return self._emit_state(st)

    def take_milestone_screenshot(
        self,
        label: str = "manual",
        caption: str = "",
        task_id: str = "",
    ) -> dict[str, Any] | None:
        st = self._resolve(task_id)
        if st is None:
            return None
        self.calls.append(("screenshot", {"label": label, "caption": caption, "task_id": st["task_id"]}))
        tid = st["task_id"] or "task"
        rid = st["run_id"] or "run"
        stage = st["current_stage"] or "stage1_basic"
        d = self.screenshots_dir / tid / rid
        d.mkdir(parents=True, exist_ok=True)
        fname = f"01_{stage}_{label}.png"
        png_bytes = (
            b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"
            b"\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc```\x00\x00"
            b"\x00\x04\x00\x01\xf6\x178U\x00\x00\x00\x00IEND\xaeB`\x82"
        )
        (d / fname).write_bytes(png_bytes)
        meta = {
            "id": "shot-01",
            "filename": fname,
            "stage": stage,
            "label": label,
            "caption": caption or label,
            "taken_at": "2026-12-06T10:00:06Z",
            "url": f"/api/screenshots/{tid}/{rid}/{fname}",
        }
        st["screenshots"].append(meta)
        st["has_screenshot"] = True
        st["latest_screenshot_url"] = meta["url"]
        self._emit_state(st)
        return meta

    def provide_verification_link(self, url: str, task_id: str = "") -> bool:
        st = self._resolve(task_id)
        self.calls.append(("open_link", {"has_url": bool(url), "task_id": st["task_id"] if st else ""}))
        return st is not None

    def stop(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            st = self._sessions.get(task_id)
            if st is None:
                return self.snapshot(task_id)
            self.calls.append(("stop", {"task_id": task_id}))
            st["status"] = "stopped"
            st["detail"] = "Stopped by operator"
            snap = self._emit_state(st)
            if self._focused_task_id == task_id:
                for tid, other in self._sessions.items():
                    if tid != task_id and other["status"] in self.ACTIVE_STATUSES:
                        self._focused_task_id = tid
                        break
            return snap
        self.calls.append(("stop", {"all": True}))
        for st in list(self._sessions.values()):
            st["status"] = "stopped"
            st["detail"] = "Stopped by operator"
            self._emit_state(st)
        return self.snapshot()

    def screenshot_bytes(self, task_id: str = "") -> bytes | None:
        return None

    def snapshot(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            st = self._sessions.get(task_id)
            return dict(st) if st is not None else self._idle_state()
        st = self._resolve("")
        return dict(st) if st is not None else self._idle_state()

    def sessions_snapshot(self) -> list[dict[str, Any]]:
        active_snaps: list[dict[str, Any]] = []
        inactive_snaps: list[dict[str, Any]] = []
        for tid, st in self._sessions.items():
            snap = dict(st)
            snap["focused"] = tid == self._focused_task_id
            if snap["status"] in self.ACTIVE_STATUSES:
                active_snaps.append(snap)
            else:
                inactive_snaps.append(snap)
        active_snaps.sort(key=lambda s: 0 if s.get("focused") else 1)
        return (active_snaps + inactive_snaps)[:10]


class HttpClient:
    def __init__(self, base: str) -> None:
        self.base = base.rstrip("/")
        self.cookie = ""

    def request(self, method: str, path: str, body: dict[str, Any] | None = None) -> tuple[int, dict[str, str], bytes]:
        data = None if body is None else json.dumps(body).encode("utf-8")
        req = urllib.request.Request(self.base + path, data=data, method=method)
        if body is not None:
            req.add_header("Content-Type", "application/json")
        if self.cookie:
            req.add_header("Cookie", self.cookie)
        try:
            with urllib.request.urlopen(req, timeout=10) as resp:
                hdrs = {k.lower(): v for k, v in resp.headers.items()}
                if "set-cookie" in hdrs:
                    self.cookie = hdrs["set-cookie"].split(";", 1)[0]
                return resp.status, hdrs, resp.read()
        except urllib.error.HTTPError as exc:
            hdrs = {k.lower(): v for k, v in exc.headers.items()}
            return exc.code, hdrs, exc.read()

    def json(self, method: str, path: str, body: dict[str, Any] | None = None) -> tuple[int, dict[str, Any]]:
        status, _, raw = self.request(method, path, body)
        return status, json.loads(raw.decode("utf-8")) if raw else {}


@pytest.fixture()
def live_server(tmp_path: Path):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        free_port = s.getsockname()[1]
    cfg = load_config(
        {
            "SELFHOST_LISTEN": f"127.0.0.1:{free_port}",
            "SELFHOST_PASSWORD": "vault-password-1234",
            "SELFHOST_ADMIN_PASSWORD": "admin-password-5678",
            "SELFHOST_DATA_DIR": str(tmp_path / "data"),
            "SELFHOST_BROWSER_PROXY_URL": "socks5://127.0.0.1:10808",
        }
    )
    # AssistantHTTPServer binds to (host, port); port=0 picks an ephemeral free port
    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    cards = CardVault(store)
    resources = ResourceVault(store)
    engine = TaskEngine(cfg, store, cards, resources=resources)
    browser = FakeBrowserManager(cfg.data_dir / "screenshots", on_state=engine.on_browser_state)
    engine.set_browser(browser)

    httpd = AssistantHTTPServer(cfg, engine, store.session_secret, browser=browser)
    port = httpd.server_address[1]
    t = threading.Thread(target=httpd.serve_forever, kwargs={"poll_interval": 0.1}, daemon=True)
    t.start()
    try:
        yield {
            "base": f"http://127.0.0.1:{port}",
            "engine": engine,
            "browser": browser,
            "cfg": cfg,
            "store": store,
        }
    finally:
        httpd.close_streams()
        httpd.shutdown()
        httpd.server_close()


def test_full_api_workflow_presets_resources_controls_and_screenshots(live_server) -> None:
    client = HttpClient(live_server["base"])
    browser: FakeBrowserManager = live_server["browser"]

    # Auth required before login
    st, _ = client.json("GET", "/api/bootstrap")
    assert st == 401

    st, res = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200 and res["ok"] is True

    # 1. Create Card (verify PAN/CVV never returned)
    st, c_res = client.json(
        "POST",
        "/api/cards",
        {
            "cardholder_name": "Jane Doe",
            "brand": "auto",
            "number": "4111111111111111",
            "cvv": "321",
            "expiry": "11/2029",
            "notes": "Primary test visa",
        },
    )
    assert st == 201
    card_id = c_res["card"]["id"]
    assert "number" not in c_res["card"]
    assert "cvv" not in c_res["card"]
    assert c_res["card"]["last4"] == "1111"

    # 2. Create Address, Phone, Email
    st, a_res = client.json(
        "POST",
        "/api/addresses",
        {
            "label": "San Jose Office",
            "country": "United States",
            "address_line1": "200 S Market St",
            "city": "San Jose",
            "state_province": "California",
            "postal_code": "95113",
            "county": "Santa Clara",
        },
    )
    assert st == 201
    addr_id = a_res["address"]["id"]

    st, p_res = client.json("POST", "/api/phones", {"label": "US Mobile", "number": "+1 408 555 0101"})
    assert st == 201
    phone_id = p_res["phone"]["id"]

    st, e_res = client.json("POST", "/api/emails", {"label": "Signup Mail", "address": "jane@example.com"})
    assert st == 201
    email_id = e_res["email"]["id"]

    # 3. Create Multi-group Preset referencing all resources + card_id
    st, pr_res = client.json(
        "POST",
        "/api/presets",
        {
            "name": "US West Full Preset",
            "description": "Two-form complete profile",
            "address_id": addr_id,
            "phone_id": phone_id,
            "email_id": email_id,
            "card_id": card_id,
            "proxy_url": "socks5://127.0.0.1:10808",
            "profile": {
                "first_name": "Jane",
                "last_name": "Doe",
                "account_name": "jane-west-01",
                "home_region": "US West (San Jose)",
                "password": "Str0ng!Password#2026",
            },
        },
    )
    assert st == 201
    preset = pr_res["preset"]
    assert preset["card_summary"]["last4"] == "1111"
    assert preset["profile"]["address_line1"] == "200 S Market St"
    assert preset["profile"]["email"] == "jane@example.com"
    assert preset["profile"]["phone"] == "14085550101"

    # 4. Create Task from Preset
    st, t_res = client.json(
        "POST",
        f"/api/presets/{preset['id']}/create-task",
        {"name": "Scheduled West Run"},
    )
    assert st == 201
    task_id = t_res["task"]["id"]

    # 5. Start -> Pause -> Screenshot -> Retry Stage -> Skip Stage -> Resume -> Stop
    st, _ = client.json("POST", f"/api/tasks/{task_id}/start", {})
    assert st == 200
    st, _ = client.json("POST", f"/api/tasks/{task_id}/pause", {})
    assert st == 200
    st, shot_res = client.json("POST", f"/api/tasks/{task_id}/screenshot", {"label": "check", "caption": "Manual check"})
    assert st == 200
    shot_url = shot_res["screenshot"]["url"]
    assert shot_url.startswith(f"/api/screenshots/{task_id}/")

    # Fetch milestone screenshot PNG
    img_st, img_hdrs, img_bytes = client.request("GET", shot_url)
    assert img_st == 200
    assert img_hdrs.get("content-type", "").startswith("image/png")
    assert img_bytes.startswith(b"\x89PNG")

    # Path traversal must be rejected
    bad_st, _, _ = client.request("GET", "/api/screenshots/../../etc/passwd")
    assert bad_st in (400, 404)

    st, _ = client.json("POST", f"/api/tasks/{task_id}/retry-stage", {"stage": "stage1_captcha"})
    assert st == 200
    st, _ = client.json("POST", f"/api/tasks/{task_id}/skip-stage", {"stage": "stage1_captcha"})
    assert st == 200
    st, _ = client.json("POST", f"/api/tasks/{task_id}/resume", {"advance": False})
    assert st == 200
    st, _ = client.json("POST", f"/api/tasks/{task_id}/stop", {})
    assert st == 200

    # 6. Check run history retains logs & screenshots
    st, runs_res = client.json("GET", f"/api/tasks/{task_id}/runs")
    assert st == 200
    assert len(runs_res["runs"]) >= 1
    assert len(runs_res["runs"][0]["screenshots"]) >= 1

    # 7. Convert task back to a new preset (extract_resources=True)
    st, tp_res = client.json("POST", f"/api/tasks/{task_id}/to-preset", {"name": "Exported From Task"})
    assert st == 201
    assert tp_res["preset"]["name"] == "Exported From Task"

    # 8. Schedule task & trigger scheduler tick
    due_time = (datetime.now(timezone.utc) - timedelta(minutes=1)).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    st, sc_res = client.json(
        "POST",
        f"/api/tasks/{task_id}/schedule",
        {"enabled": True, "mode": "once", "run_at": due_time},
    )
    assert st == 200
    assert sc_res["task"]["schedule"]["enabled"] is True

    engine: TaskEngine = live_server["engine"]
    started_ids = engine.run_scheduler_tick()
    assert task_id in started_ids
    assert any(name == "start" for name, _ in browser.calls)


def _sample_task_payload(name: str, email: str, phone: str, street: str, proxy_url: str) -> dict[str, Any]:
    return {
        "name": name,
        "proxy_url": proxy_url,
        "profile": {
            "country": "United States",
            "account_type": "Individual",
            "first_name": "Alex",
            "last_name": "Rivera",
            "email": email,
            "password": "Str0ng!Password#2026",
            "account_name": f"acct-{name.lower().replace(' ', '-')}",
            "home_region": "US West (San Jose)",
            "address_line1": street,
            "city": "San Jose",
            "state_province": "California",
            "postal_code": "95113",
            "phone": phone,
        },
    }


def test_concurrent_multi_session_api_focus_stop_and_scheduler(live_server) -> None:
    client = HttpClient(live_server["base"])
    browser: FakeBrowserManager = live_server["browser"]
    engine: TaskEngine = live_server["engine"]
    browser.max_concurrent = 2

    st, _ = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200

    # Create 3 tasks with distinct loopback proxies
    _, r1 = client.json(
        "POST",
        "/api/tasks",
        _sample_task_payload("Worker1", "w1@example.com", "14085550101", "101 Main St", "socks5://127.0.0.1:10808"),
    )
    _, r2 = client.json(
        "POST",
        "/api/tasks",
        _sample_task_payload("Worker2", "w2@example.com", "14085550102", "102 Main St", "socks5://127.0.0.1:10820"),
    )
    _, r3 = client.json(
        "POST",
        "/api/tasks",
        _sample_task_payload("Worker3", "w3@example.com", "14085550103", "103 Main St", "socks5://127.0.0.1:10830"),
    )
    t1, t2, t3 = r1["task"]["id"], r2["task"]["id"], r3["task"]["id"]

    # Start Task 1 & Task 2 concurrently
    st, _ = client.json("POST", f"/api/tasks/{t1}/start", {})
    assert st == 200
    st, _ = client.json("POST", f"/api/tasks/{t2}/start", {})
    assert st == 200

    # Starting Task 1 again or starting Task 3 past capacity must return 409
    st, _ = client.json("POST", f"/api/tasks/{t1}/start", {})
    assert st == 409
    st, _ = client.json("POST", f"/api/tasks/{t3}/start", {})
    assert st == 409

    # GET /api/browser and /api/bootstrap expose focused session + all sessions
    st, br_res = client.json("GET", "/api/browser")
    assert st == 200
    assert br_res["browser"]["task_id"] == t2
    assert len(br_res["sessions"]) == 2
    by_id = {s["task_id"]: s for s in br_res["sessions"]}
    assert by_id[t1]["proxy_url"] == "socks5://127.0.0.1:10808"
    assert by_id[t2]["proxy_url"] == "socks5://127.0.0.1:10820"

    st, boot = client.json("GET", "/api/bootstrap")
    assert st == 200
    assert boot["features"]["max_concurrent_sessions"] == 2
    assert len(boot["sessions"]) == 2

    # Switch focus to Task 1 via POST /api/browser/focus
    st, foc = client.json("POST", "/api/browser/focus", {"task_id": t1})
    assert st == 200
    assert foc["browser"]["task_id"] == t1
    assert foc["sessions"][0]["task_id"] == t1
    assert foc["sessions"][0]["focused"] is True

    # Pause ONLY Task 1; Task 2 must stay running
    st, _ = client.json("POST", f"/api/tasks/{t1}/pause", {})
    assert st == 200
    assert browser.snapshot(t1)["status"] == "paused"
    assert browser.snapshot(t2)["status"] == "running"

    # Stop ONLY Task 1 via POST /api/browser/stop with task_id
    st, stop1 = client.json("POST", "/api/browser/stop", {"task_id": t1})
    assert st == 200
    assert browser.snapshot(t1)["status"] == "stopped"
    assert browser.snapshot(t2)["status"] == "running"
    assert stop1["browser"]["task_id"] == t2

    # Scheduler dispatches Task 3 into the freed concurrent slot while Task 2 is still running
    due_time = (datetime.now(timezone.utc) - timedelta(minutes=1)).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    st, _ = client.json("POST", f"/api/tasks/{t3}/schedule", {"enabled": True, "mode": "once", "run_at": due_time})
    assert st == 200
    started = engine.run_scheduler_tick()
    assert t3 in started
    assert set(browser.active_task_ids) == {t2, t3}

    # POST /api/browser/stop without task_id stops ALL sessions
    st, _ = client.json("POST", "/api/browser/stop", {})
    assert st == 200
    assert browser.active_count == 0


def test_auto_save_resources_non_duplicate_on_preset_and_task(live_server) -> None:
    client = HttpClient(live_server["base"])
    st, _ = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200

    # Vault starts empty
    _, e0 = client.json("GET", "/api/emails")
    _, p0 = client.json("GET", "/api/phones")
    _, a0 = client.json("GET", "/api/addresses")
    assert len(e0["emails"]) == 0
    assert len(p0["phones"]) == 0
    assert len(a0["addresses"]) == 0

    # 1. Create Preset with directly typed email/phone/address -> auto-saved into ResourceVault
    st, pr1 = client.json(
        "POST",
        "/api/presets",
        {
            "name": "Typed Direct Preset",
            "profile": {
                "country": "United States",
                "first_name": "Mia",
                "last_name": "Lin",
                "email": "mia.typed@example.com",
                "password": "Str0ng!Password#2026",
                "account_name": "mia-west-01",
                "home_region": "US West (San Jose)",
                "address_line1": "500 Howard St",
                "city": "San Francisco",
                "state_province": "California",
                "postal_code": "94105",
                "phone": "+1 (415) 555-0199",
            },
        },
    )
    assert st == 201
    assert pr1["preset"]["email_id"].startswith("eml-")
    assert pr1["preset"]["phone_id"].startswith("phn-")
    assert pr1["preset"]["address_id"].startswith("addr-")

    _, e1 = client.json("GET", "/api/emails")
    _, p1 = client.json("GET", "/api/phones")
    _, a1 = client.json("GET", "/api/addresses")
    assert len(e1["emails"]) == 1 and e1["emails"][0]["address"] == "mia.typed@example.com"
    assert len(p1["phones"]) == 1 and p1["phones"][0]["number"] == "14155550199"
    assert len(a1["addresses"]) == 1 and a1["addresses"][0]["address_line1"] == "500 Howard St"

    # 2. Create Task with the SAME email/phone/address (different casing/formatting) -> NO duplicates
    st, t1 = client.json(
        "POST",
        "/api/tasks",
        {
            "name": "Duplicate Check Task",
            "profile": {
                "country": "United States",
                "first_name": "Mia",
                "last_name": "Lin",
                "email": "MIA.TYPED@EXAMPLE.COM",
                "password": "Str0ng!Password#2026",
                "account_name": "mia-west-02",
                "home_region": "US West (San Jose)",
                "address_line1": "500 howard st",
                "city": "san francisco",
                "state_province": "California",
                "postal_code": "94105",
                "phone": "14155550199",
            },
        },
    )
    assert st == 201
    _, e2 = client.json("GET", "/api/emails")
    _, p2 = client.json("GET", "/api/phones")
    _, a2 = client.json("GET", "/api/addresses")
    assert len(e2["emails"]) == 1
    assert len(p2["phones"]) == 1
    assert len(a2["addresses"]) == 1

    # 3. Create Task with NEW typed email/phone/address -> auto-saved
    st, t2 = client.json(
        "POST",
        "/api/tasks",
        _sample_task_payload("NewResourceTask", "brand.new@nodeseek.org", "12065550144", "400 Broad St", ""),
    )
    assert st == 201
    _, e3 = client.json("GET", "/api/emails")
    _, p3 = client.json("GET", "/api/phones")
    _, a3 = client.json("GET", "/api/addresses")
    assert len(e3["emails"]) == 2
    assert len(p3["phones"]) == 2
    assert len(a3["addresses"]) == 2

    # 4. Update Task with a 3rd email -> auto-saved
    st, _ = client.json(
        "PUT",
        f"/api/tasks/{t2['task']['id']}",
        {"profile": {"email": "updated.mail@gmail.com"}},
    )
    assert st == 200
    _, e4 = client.json("GET", "/api/emails")
    assert len(e4["emails"]) == 3

    # 5. Update Preset with a 4th email -> auto-saved
    st, pr_upd = client.json(
        "PUT",
        f"/api/presets/{pr1['preset']['id']}",
        {"profile": {"email": "preset.updated@example.com"}},
    )
    assert st == 200
    _, e5 = client.json("GET", "/api/emails")
    assert len(e5["emails"]) == 4
    assert pr_upd["preset"]["email_id"] != pr1["preset"]["email_id"]

    # 6. Explicit auto_save_resources=False skips vault auto-upsert
    no_save_payload = _sample_task_payload("NoSaveTask", "nosave@example.com", "13125550188", "999 Wacker Dr", "")
    no_save_payload["auto_save_resources"] = False
    st, _ = client.json("POST", "/api/tasks", no_save_payload)
    assert st == 201
    _, e6 = client.json("GET", "/api/emails")
    assert len(e6["emails"]) == 4


def test_system_status_requires_auth_and_reports_sessions(live_server) -> None:
    client = HttpClient(live_server["base"])
    browser: FakeBrowserManager = live_server["browser"]
    browser.max_concurrent = 3
    st, _ = client.json("GET", "/api/system")
    assert st == 401
    st, _ = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200
    st, res = client.json("GET", "/api/system")
    assert st == 200
    system = res["system"]
    assert system["sessions"]["max"] == 3
    assert system["sessions"]["active"] == 0
    assert system["panel"]["pid"] > 0
    assert isinstance(system["supported"], bool)
    if system["supported"]:
        assert any(p["category"] == "panel" for p in system["processes"])
        assert system["totals"]["pss"] > 0


def test_trim_cache_endpoint_reports_result(live_server) -> None:
    client = HttpClient(live_server["base"])
    st, _ = client.json("POST", "/api/system/trim-cache", {})
    assert st == 401
    st, _ = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200
    st, res = client.json("POST", "/api/system/trim-cache", {})
    assert st == 200
    assert {"files", "bytes", "seconds", "freed"} <= set(res["result"])
    st, res = client.json("GET", "/api/system")
    assert res["system"]["cache_trim"]["files"] >= 0
