"""Regression tests for vault key checks, card secret handling, task start races, and session cookies."""

from __future__ import annotations

import socket
import sqlite3
import threading
from pathlib import Path
from typing import Any

import pytest

from backend import targets
from backend.cards import CardVault, CardVaultError
from backend.config import load_config
from backend.engine import ConflictError, TaskEngine, ValidationError
from backend.resources import ResourceVault
from backend.server import SESSION_COOKIE, AssistantHTTPServer
from backend.store import EncryptedStateStore, VaultKeyError

from test_api_integration import FakeBrowserManager, HttpClient, _sample_task_payload

GOOD = "correct-vault-pass"
BAD = "wrong-vault-passwd"
CARD = {"cardholder_name": "Jane Doe", "number": "4111111111111111", "cvv": "321", "expiry": "11/2029"}


# ------------------------------------------------------------ vault key check


def test_wrong_password_refuses_to_open_and_leaves_data_intact(tmp_path: Path) -> None:
    store = EncryptedStateStore(tmp_path, GOOD)
    store.save({"tasks": [{"id": "t1"}]})
    before = (tmp_path / "tasks.enc").read_bytes()
    with pytest.raises(VaultKeyError):
        EncryptedStateStore(tmp_path, BAD)
    assert (tmp_path / "tasks.enc").read_bytes() == before
    assert EncryptedStateStore(tmp_path, GOOD).load() == {"tasks": [{"id": "t1"}]}


def test_existing_vault_without_check_file_is_verified_before_check_is_written(tmp_path: Path) -> None:
    EncryptedStateStore(tmp_path, GOOD).save({"tasks": []})
    (tmp_path / "vault.check").unlink()
    with pytest.raises(VaultKeyError):
        EncryptedStateStore(tmp_path, BAD)
    assert not (tmp_path / "vault.check").exists()
    EncryptedStateStore(tmp_path, GOOD)
    assert (tmp_path / "vault.check").exists()


def test_cards_only_vault_is_verified_against_card_payloads(tmp_path: Path) -> None:
    CardVault(EncryptedStateStore(tmp_path, GOOD)).add_card(CARD)
    (tmp_path / "vault.check").unlink()
    with pytest.raises(VaultKeyError):
        EncryptedStateStore(tmp_path, BAD)


def test_corrupt_store_file_raises_instead_of_loading_empty(tmp_path: Path) -> None:
    store = EncryptedStateStore(tmp_path, GOOD)
    store.save({"tasks": [{"id": "t1"}]})
    raw = bytearray((tmp_path / "tasks.enc").read_bytes())
    raw[-1] ^= 0xFF
    (tmp_path / "tasks.enc").write_bytes(bytes(raw))
    with pytest.raises(VaultKeyError):
        store.load()


def test_undecryptable_card_row_fails_vault_load(tmp_path: Path) -> None:
    card_id = CardVault(EncryptedStateStore(tmp_path, GOOD)).add_card(CARD)["id"]
    conn = sqlite3.connect(tmp_path / "cards.db")
    conn.execute("UPDATE cards SET payload = ? WHERE id = ?", (b"C1" + b"\x00" * 40, card_id))
    conn.commit()
    conn.close()
    with pytest.raises(CardVaultError):
        CardVault(EncryptedStateStore(tmp_path, GOOD))


# ------------------------------------------------------------ card secrets


def test_card_index_keeps_no_pan_or_cvv_and_decrypts_on_demand(tmp_path: Path) -> None:
    vault = CardVault(EncryptedStateStore(tmp_path, GOOD))
    card_id = vault.add_card(CARD)["id"]
    for entry in (vault._cards[card_id], CardVault(EncryptedStateStore(tmp_path, GOOD))._cards[card_id]):
        assert "number" not in entry and "cvv" not in entry
    secret = vault.get_secret(card_id)
    assert secret is not None
    assert (secret["number"], secret["cvv"]) == ("4111111111111111", "321")
    pub = vault.get_public(card_id)
    assert pub is not None and pub["last4"] == "1111" and pub["luhn_valid"] is True


def test_card_edit_without_number_keeps_stored_secret(tmp_path: Path) -> None:
    vault = CardVault(EncryptedStateStore(tmp_path, GOOD))
    card_id = vault.add_card(CARD)["id"]
    vault.update_card(card_id, {"notes": "renamed"})
    secret = vault.get_secret(card_id)
    assert secret is not None
    assert (secret["number"], secret["cvv"], secret["notes"]) == ("4111111111111111", "321", "renamed")


def test_card_import_still_skips_duplicates(tmp_path: Path) -> None:
    vault = CardVault(EncryptedStateStore(tmp_path, GOOD))
    vault.add_card(CARD)
    res = vault.import_text("Jane Doe,4111111111111111,321,11/2029\nJohn Roe,5555555555554444,123,01/2030")
    assert (res["imported_count"], res["skipped_count"]) == (1, 1)


def test_mark_used_does_not_touch_payload(tmp_path: Path) -> None:
    vault = CardVault(EncryptedStateStore(tmp_path, GOOD))
    card_id = vault.add_card(CARD)["id"]
    blob = vault._conn.execute("SELECT payload FROM cards WHERE id = ?", (card_id,)).fetchone()[0]
    vault.mark_used(card_id)
    row = vault._conn.execute("SELECT payload, used_count FROM cards WHERE id = ?", (card_id,)).fetchone()
    assert (row[0], row[1]) == (blob, 1)


# ------------------------------------------------------------ engine start races


def _engine(tmp_path: Path) -> tuple[TaskEngine, Any]:
    cfg = load_config({"SELFHOST_PASSWORD": GOOD, "SELFHOST_DATA_DIR": str(tmp_path / "data")})
    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    engine = TaskEngine(cfg, store, CardVault(store), resources=ResourceVault(store))
    return engine, cfg


def _new_task(engine: TaskEngine, n: int = 1) -> str:
    payload = _sample_task_payload(f"W{n}", f"w{n}@example.com", f"1408555010{n}", f"{n} Main St", "")
    return str(engine.create_task(payload)["id"])


class _SlowBrowser(FakeBrowserManager):
    """Blocks inside start() so a second start can race the first."""

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        super().__init__(*args, **kwargs)
        self.entered = threading.Event()
        self.release = threading.Event()

    def start(self, task_id: str, profile: dict[str, Any], **kwargs: Any) -> dict[str, Any]:
        self.entered.set()
        self.release.wait(5)
        return super().start(task_id, profile, **kwargs)


def test_same_task_cannot_start_twice_while_first_start_is_in_flight(tmp_path: Path) -> None:
    engine, cfg = _engine(tmp_path)
    browser = _SlowBrowser(cfg.data_dir / "shots", on_state=engine.on_browser_state)
    engine.set_browser(browser)
    tid = _new_task(engine)
    first = threading.Thread(target=engine.start_task, args=(tid,))
    first.start()
    assert browser.entered.wait(5)
    with pytest.raises(ConflictError):
        engine.start_task(tid)
    browser.release.set()
    first.join(5)
    assert [c for c in browser.calls if c[0] == "start"] == [browser.calls[0]]


def test_in_flight_starts_count_against_capacity(tmp_path: Path) -> None:
    engine, cfg = _engine(tmp_path)
    browser = _SlowBrowser(cfg.data_dir / "shots", on_state=engine.on_browser_state, max_concurrent=1)
    engine.set_browser(browser)
    t1, t2 = _new_task(engine, 1), _new_task(engine, 2)
    first = threading.Thread(target=engine.start_task, args=(t1,))
    first.start()
    assert browser.entered.wait(5)
    assert engine._browser_has_capacity() is False
    with pytest.raises(ConflictError):
        engine.start_task(t2)
    browser.release.set()
    first.join(5)


def test_failed_browser_start_rolls_task_back_and_does_not_count_card_use(tmp_path: Path) -> None:
    engine, cfg = _engine(tmp_path)

    class _BrokenBrowser(FakeBrowserManager):
        def start(self, *args: Any, **kwargs: Any) -> dict[str, Any]:
            raise RuntimeError("maximum concurrent browser sessions (4) reached")

    engine.set_browser(_BrokenBrowser(cfg.data_dir / "shots"))
    card_id = engine.cards.add_card(CARD)["id"]
    tid = _new_task(engine)
    engine.update_task(tid, {"card_id": card_id})
    with pytest.raises(ConflictError):
        engine.start_task(tid)
    task = engine.get_task(tid)
    assert task["status"] == "error"
    assert task["runs"][0]["status"] == "error"
    assert engine._starting == set()
    assert engine.cards.get_public(card_id)["used_count"] == 0


def test_open_link_rejects_private_ip_even_without_host_allowlist(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    engine, _ = _engine(tmp_path)
    monkeypatch.setattr(targets, "site_link_host", lambda: "")
    tid = _new_task(engine)
    for url in ("https://10.0.0.1/verify", "https://169.254.169.254/latest", "https://[fd00::1]/x"):
        with pytest.raises(ValidationError, match="private or internal"):
            engine.open_task_link(tid, url)


# ------------------------------------------------------------ session cookies


@pytest.fixture()
def panel(tmp_path: Path):
    def build(admin: str) -> tuple[AssistantHTTPServer, threading.Thread]:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        cfg = load_config({
            "SELFHOST_LISTEN": f"127.0.0.1:{port}",
            "SELFHOST_PASSWORD": GOOD,
            "SELFHOST_ADMIN_PASSWORD": admin,
            "SELFHOST_DATA_DIR": str(tmp_path / "data"),
        })
        store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
        engine = TaskEngine(cfg, store, CardVault(store), resources=ResourceVault(store))
        srv = AssistantHTTPServer(cfg, engine, store.session_secret, browser=None)
        t = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        t.start()
        servers.append(srv)
        return srv, t

    servers: list[AssistantHTTPServer] = []
    yield build
    for srv in servers:
        srv.shutdown()
        srv.server_close()


def _base(srv: AssistantHTTPServer) -> str:
    return f"http://127.0.0.1:{srv.server_address[1]}"


def test_logout_revokes_the_cookie_server_side(panel) -> None:
    srv, _ = panel("admin-password-5678")
    client = HttpClient(_base(srv))
    assert client.json("POST", "/api/login", {"password": "admin-password-5678"})[0] == 200
    stolen = client.cookie
    assert client.json("POST", "/api/logout")[0] == 200
    replay = HttpClient(_base(srv))
    replay.cookie = stolen
    assert replay.json("GET", "/api/me")[0] == 401


def test_changing_admin_password_invalidates_existing_sessions(panel) -> None:
    srv, _ = panel("admin-password-5678")
    client = HttpClient(_base(srv))
    client.json("POST", "/api/login", {"password": "admin-password-5678"})
    cookie = client.cookie
    assert cookie and cookie.startswith(SESSION_COOKIE + "=")
    srv2, _ = panel("rotated-password-9999")
    replay = HttpClient(_base(srv2))
    replay.cookie = cookie
    assert replay.json("GET", "/api/me")[0] == 401


def test_non_ascii_password_is_a_counted_401_not_a_dropped_connection(panel) -> None:
    srv, _ = panel("管理员-password-5678")
    client = HttpClient(_base(srv))
    assert client.json("POST", "/api/login", {"password": "错误的密码xx"})[0] == 401
    assert client.json("POST", "/api/login", {"password": "管理员-password-5678"})[0] == 200


# ------------------------------------------------------------ stale stage states


def test_settle_stage_states_closes_only_running_stages() -> None:
    from backend.stage_state import settle_stage_states

    states = {
        "a": {"status": "completed", "finished_at": "t0"},
        "b": {"status": "running", "finished_at": None, "detail": ""},
        "c": {"status": "pending"},
    }
    assert settle_stage_states(states, "stopped", "t1") is True
    assert states["a"] == {"status": "completed", "finished_at": "t0"}
    assert states["b"]["status"] == "stopped" and states["b"]["finished_at"] == "t1"
    assert states["c"] == {"status": "pending"}
    assert settle_stage_states(states, "stopped", "t2") is False

    crashed = {"b": {"status": "running", "detail": "boom"}}
    settle_stage_states(crashed, "error", "t3")
    assert crashed["b"]["status"] == "failed" and crashed["b"]["detail"] == "boom"


def test_restart_clears_stage_left_running_by_a_stopped_task(tmp_path: Path) -> None:
    """A task saved as stopped (or running at shutdown) must not reload with a 运行中 stage."""
    engine, cfg = _engine(tmp_path)
    stale = _new_task(engine, 1)
    active = _new_task(engine, 2)
    raw = engine.store.load()
    for item in raw["tasks"]:
        item["status"] = "stopped" if item["id"] == stale else "running"
        item["stage_states"] = {"stage1_basic": {"status": "running"}, "stage1_captcha": {"status": "pending"}}
        item["runs"] = [{"run_id": "r1", "status": item["status"], "stage_states": {"stage1_basic": {"status": "running"}}}]
    engine.store.save(raw)

    reloaded = TaskEngine(cfg, engine.store, CardVault(engine.store), resources=ResourceVault(engine.store))

    for tid in (stale, active):
        task = reloaded._tasks[tid]
        assert task["status"] == "stopped"
        assert task["stage_states"]["stage1_basic"]["status"] == "stopped"
        assert task["stage_states"]["stage1_captcha"]["status"] == "pending"
        assert task["runs"][0]["stage_states"]["stage1_basic"]["status"] == "stopped"
