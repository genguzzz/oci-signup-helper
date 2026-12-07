"""Aggregated run history: metadata snapshots, archive on trim/delete, merge, and the /api/runs routes."""

from __future__ import annotations

from pathlib import Path
from typing import Any

from backend import engine as engine_mod
from backend.cards import CardVault
from backend.config import load_config
from backend.engine import TaskEngine
from backend.resources import ResourceVault
from backend.run_history import archive_summary, merge_history, proxy_label, summarize_run
from backend.store import EncryptedStateStore

from test_api_integration import FakeBrowserManager, HttpClient, _sample_task_payload, live_server  # noqa: F401

PASS = "history-vault-pass"


def _engine(tmp_path: Path) -> tuple[TaskEngine, FakeBrowserManager]:
    cfg = load_config({"SELFHOST_PASSWORD": PASS, "SELFHOST_DATA_DIR": str(tmp_path / "data")})
    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    eng = TaskEngine(cfg, store, CardVault(store), resources=ResourceVault(store))
    browser = FakeBrowserManager(cfg.data_dir / "shots", on_state=eng.on_browser_state)
    eng.set_browser(browser)
    return eng, browser


def _task(eng: TaskEngine, n: int = 1, proxy: str = "") -> str:
    payload = _sample_task_payload(f"H{n}", f"h{n}@example.com", f"1408555020{n}", f"{n} Oak St", proxy)
    return str(eng.create_task(payload)["id"])


def _run_once(eng: TaskEngine, task_id: str) -> None:
    eng.start_task(task_id)
    eng.stop_task(task_id)


# ------------------------------------------------------------ pure helpers


def test_proxy_label_drops_userinfo_path_and_query() -> None:
    assert proxy_label("socks5://user:secret@127.0.0.1:10808/x?y=1") == "socks5://127.0.0.1:10808"
    assert proxy_label("http://[::1]:8080") == "http://[::1]:8080"
    assert proxy_label("") == ""
    assert proxy_label("not a url") == ""


def test_summarize_run_computes_duration_and_drops_heavy_fields() -> None:
    task = {"id": "t1", "name": "Task One", "profile": {"country": "Japan", "home_region": "Japan East (Tokyo)"}}
    run = {
        "run_id": "r1",
        "status": "failed",
        "started_at": "2026-12-01T10:00:00Z",
        "finished_at": "2026-12-01T10:01:30Z",
        "logs": [{"message": "a"}, {"message": "b"}],
        "screenshots": [{"id": "s"}],
        "stage_states": {"stage1_basic": {"duration_ms": 1200}, "stage1_captcha": {"duration_ms": None}},
        "blocker": {"stage": "stage1_captcha", "reason": "x"},
        "error": "e" * 400,
    }
    s = summarize_run(run, task)
    assert s["duration_ms"] == 90_000
    assert s["task_id"] == "t1" and s["task_name"] == "Task One" and s["task_exists"] is True
    assert s["country"] == "Japan" and s["home_region"] == "Japan East (Tokyo)"
    assert (s["email"], s["address"]) == ("", "")
    assert s["stage_ms"] == {"stage1_basic": 1200}
    assert s["blocker_stage"] == "stage1_basic"  # legacy stage1_captcha folds into stage1_basic
    assert (s["log_count"], s["screenshot_count"]) == (2, 1)
    assert len(s["error"]) == 240
    assert "logs" not in s and "screenshots" not in s


def test_archive_summary_closes_active_runs() -> None:
    s = archive_summary({"run_id": "r1", "status": "running", "started_at": "2026-12-01T10:00:00Z"}, {"id": "t"}, "2026-12-01T10:05:00Z")
    assert (s["status"], s["finished_at"], s["task_exists"]) == ("stopped", "2026-12-01T10:05:00Z", False)


def test_merge_history_prefers_live_rows_and_sorts_newest_first() -> None:
    live = [{"task_id": "t", "run_id": "r2", "started_at": "2026-12-02T00:00:00Z", "task_exists": True}]
    archived = [
        {"task_id": "t", "run_id": "r2", "started_at": "2026-12-02T00:00:00Z", "status": "stale"},
        {"task_id": "t", "run_id": "r3", "started_at": "2026-12-03T00:00:00Z"},
        {"task_id": "t", "run_id": "r1", "started_at": "2026-12-01T00:00:00Z"},
    ]
    rows = merge_history(live, archived)
    assert [r["run_id"] for r in rows] == ["r3", "r2", "r1"]
    assert rows[1]["task_exists"] is True and "status" not in rows[1]


# ------------------------------------------------------------ engine


def test_run_records_snapshot_task_metadata(tmp_path: Path) -> None:
    eng, _ = _engine(tmp_path)
    tid = _task(eng, proxy="socks5://127.0.0.1:10808")
    eng.start_task(tid)
    meta = eng.get_task_runs(tid)[0]["meta"]
    assert meta["task_name"] == "H1"
    assert meta["country"] == "United States"
    assert meta["home_region"] == "US West (San Jose)"
    assert meta["proxy"] == "socks5://127.0.0.1:10808"
    assert meta["email"] == "h1@example.com"
    assert meta["address"] == "1 Oak St, San Jose, California"


def test_runs_trimmed_from_a_task_stay_in_history(tmp_path: Path, monkeypatch: Any) -> None:
    monkeypatch.setattr(engine_mod, "MAX_RUNS_PER_TASK", 2)
    eng, _ = _engine(tmp_path)
    tid = _task(eng)
    for _ in range(4):
        _run_once(eng, tid)
    assert len(eng.get_task_runs(tid)) == 2
    rows = eng.list_run_history()
    assert len(rows) == 4
    assert [r["task_exists"] for r in rows] == [True, True, False, False]
    assert all(r["task_name"] == "H1" for r in rows)


def test_deleted_task_runs_stay_in_history_and_survive_reload(tmp_path: Path) -> None:
    eng, _ = _engine(tmp_path)
    keep, gone = _task(eng, 1), _task(eng, 2)
    _run_once(eng, keep)
    _run_once(eng, gone)
    eng.delete_task(gone)
    rows = eng.list_run_history()
    assert {(r["task_name"], r["task_exists"]) for r in rows} == {("H1", True), ("H2", False)}

    reloaded = TaskEngine(eng.cfg, eng.store, CardVault(eng.store), resources=ResourceVault(eng.store))
    assert {(r["task_name"], r["task_exists"]) for r in reloaded.list_run_history()} == {("H1", True), ("H2", False)}


def test_purge_all_clears_history(tmp_path: Path) -> None:
    eng, _ = _engine(tmp_path)
    tid = _task(eng)
    _run_once(eng, tid)
    eng.delete_task(tid)
    assert eng.list_run_history()
    eng.purge_all()
    assert eng.list_run_history() == []


# ------------------------------------------------------------ HTTP


def test_runs_routes(live_server) -> None:
    client = HttpClient(live_server["base"])
    eng: TaskEngine = live_server["engine"]
    st, _ = client.json("GET", "/api/runs")
    assert st == 401
    st, _ = client.json("POST", "/api/login", {"password": "admin-password-5678"})
    assert st == 200
    tid = _task(eng)
    _run_once(eng, tid)

    st, res = client.json("GET", "/api/runs")
    assert st == 200 and len(res["runs"]) == 1
    row = res["runs"][0]
    assert row["task_id"] == tid and row["status"] == "stopped" and "logs" not in row

    st, detail = client.json("GET", f"/api/tasks/{tid}/runs/{row['run_id']}")
    assert st == 200
    assert detail["run_id"] == row["run_id"] and detail["task_name"] == "H1" and isinstance(detail["logs"], list)

    st, _ = client.json("GET", f"/api/tasks/{tid}/runs/run-missing")
    assert st == 404


def test_normalize_tags_trims_dedupes_and_caps() -> None:
    from backend.run_history import MAX_TAGS, normalize_tags

    assert normalize_tags(["  日区 ", "日区", "Trial  A", "", None]) == ["日区", "Trial A"]
    assert normalize_tags("akn，gvm, akn") == ["akn", "gvm"]
    assert normalize_tags(None) == []
    assert len(normalize_tags([f"t{i}" for i in range(20)])) == MAX_TAGS


def test_run_meta_snapshots_task_tags() -> None:
    from backend.run_history import run_meta

    meta = run_meta({"name": "x", "tags": ["akn", "日区"], "profile": {"email": "A@B.co"}})
    assert meta["tags"] == ["akn", "日区"]
    assert meta["email"] == "a@b.co"


def test_task_tags_and_facets_match_run_history(tmp_path: Path) -> None:
    eng, _ = _engine(tmp_path)
    payload = _sample_task_payload("T1", "t1@example.com", "14085550201", "1 Oak St", "socks5://127.0.0.1:10808")
    payload["tags"] = ["akn", " 日区 ", "akn"]
    task = eng.create_task(payload)
    assert task["tags"] == ["akn", "日区"]

    # An edit that does not mention tags keeps them; one that does replaces them.
    assert eng.update_task(task["id"], {"name": "T1b"})["tags"] == ["akn", "日区"]
    view = eng.update_task(task["id"], {"tags": ["gvm"]})
    assert view["tags"] == ["gvm"]
    assert eng.clone_task(task["id"])["tags"] == ["gvm"]

    eng.start_task(task["id"])
    run = eng.list_run_history()[0]
    assert run["tags"] == ["gvm"]
    # The task list filters on the same values the history page shows for its runs.
    for key, value in view["facets"].items():
        assert run[key] == value, key
