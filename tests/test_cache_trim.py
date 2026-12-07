"""Tests for page cache trimming (posix_fadvise DONTNEED)."""

from __future__ import annotations

import os
import threading
import time
from pathlib import Path

import pytest

from selfhost_helper import cache_trim
from selfhost_helper.cache_trim import CacheTrimmer, drop_file_cache


def _tree(root: Path) -> None:
    (root / "bin").mkdir(parents=True)
    (root / "bin" / "app").write_bytes(b"x" * 100)
    (root / "browsers" / "chrome").mkdir(parents=True)
    (root / "browsers" / "chrome" / "lib.so").write_bytes(b"y" * 50)
    (root / "link").symlink_to(root / "bin" / "app")


def test_drop_file_cache_advises_regular_files_only(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    _tree(tmp_path)
    calls: list[tuple[int, int, int, int]] = []
    monkeypatch.setattr(os, "posix_fadvise", lambda fd, off, ln, adv: calls.append((fd, off, ln, adv)), raising=False)
    monkeypatch.setattr(os, "POSIX_FADV_DONTNEED", 4, raising=False)
    res = drop_file_cache([tmp_path, tmp_path / "missing"])
    assert res == {"files": 2, "bytes": 150, "supported": 1}
    assert len(calls) == 2
    assert all(c[1:] == (0, 0, 4) for c in calls)


def test_drop_file_cache_without_fadvise_is_noop(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    _tree(tmp_path)
    monkeypatch.delattr(os, "posix_fadvise", raising=False)
    assert drop_file_cache([tmp_path]) == {"files": 0, "bytes": 0, "supported": 0}


def test_default_roots_adds_pyinstaller_dir_when_frozen(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert cache_trim.default_roots(tmp_path) == [tmp_path]
    monkeypatch.setattr(cache_trim.sys, "frozen", True, raising=False)
    monkeypatch.setattr(cache_trim.sys, "_MEIPASS", "/tmp/_MEI123", raising=False)
    assert cache_trim.default_roots(tmp_path) == [tmp_path, Path("/tmp/_MEI123")]


def test_trim_now_records_last_result(tmp_path: Path) -> None:
    trimmer = CacheTrimmer([tmp_path], is_idle=lambda: True, trim=lambda roots: {"files": 3, "bytes": 2048})
    res = trimmer.trim_now()
    assert res["files"] == 3 and res["bytes"] == 2048
    assert trimmer.last["files"] == 3


def test_idle_trim_coalesces_and_respects_busy(tmp_path: Path) -> None:
    runs: list[int] = []
    done = threading.Event()

    def fake(roots: list[Path]) -> dict[str, int]:
        runs.append(1)
        done.set()
        return {"files": 1, "bytes": 1}

    idle = {"value": True}
    trimmer = CacheTrimmer([tmp_path], is_idle=lambda: idle["value"], delay=0.05, trim=fake)
    trimmer.schedule_when_idle()
    trimmer.schedule_when_idle()
    assert done.wait(2)
    time.sleep(0.1)
    assert runs == [1]
    idle["value"] = False
    trimmer.schedule_when_idle()
    time.sleep(0.2)
    assert runs == [1]


def test_cancel_stops_pending_trim(tmp_path: Path) -> None:
    runs: list[int] = []
    trimmer = CacheTrimmer([tmp_path], is_idle=lambda: True, delay=0.1, trim=lambda r: runs.append(1) or {})
    trimmer.schedule_when_idle()
    trimmer.cancel()
    time.sleep(0.25)
    assert runs == []
