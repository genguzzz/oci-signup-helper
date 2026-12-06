"""Unit tests for selfhost_helper.vnc_guard."""

from __future__ import annotations

from selfhost_helper import vnc_guard


def test_ensure_healthy_x11vnc_noop_when_healthy(monkeypatch) -> None:
    monkeypatch.setattr(vnc_guard.sys, "platform", "linux")
    monkeypatch.setattr(vnc_guard.shutil, "which", lambda name: "/usr/bin/x11vnc")
    monkeypatch.setattr(vnc_guard.Path, "exists", lambda self: True)
    monkeypatch.setattr(vnc_guard, "_find_own_x11vnc_pids", lambda: [(43, 4096)])
    monkeypatch.setattr(vnc_guard, "_probe_rfb_banner", lambda host, port, timeout=1.5: True)

    killed: list[int] = []
    monkeypatch.setattr(vnc_guard.os, "kill", lambda pid, sig: killed.append(pid))

    assert vnc_guard.ensure_healthy_x11vnc(":99") is True
    assert killed == []


def test_ensure_healthy_x11vnc_restarts_when_nofile_too_high(monkeypatch, tmp_path) -> None:
    monkeypatch.setattr(vnc_guard.sys, "platform", "linux")
    monkeypatch.setattr(vnc_guard.shutil, "which", lambda name: "/usr/bin/x11vnc")
    monkeypatch.setattr(vnc_guard.Path, "exists", lambda self: True)

    calls = {"find": 0, "probe": 0, "popen": None}

    def fake_find() -> list[tuple[int, int]]:
        calls["find"] += 1
        return [(43, 1073741816)] if calls["find"] == 1 else []

    def fake_probe(host: str, port: int, timeout: float = 1.5) -> bool:
        calls["probe"] += 1
        return calls["probe"] >= 2

    class DummyProc:
        pass

    def fake_popen(cmd, **kwargs):
        calls["popen"] = (cmd, kwargs)
        return DummyProc()

    killed: list[tuple[int, int]] = []
    monkeypatch.setattr(vnc_guard, "_find_own_x11vnc_pids", fake_find)
    monkeypatch.setattr(vnc_guard, "_probe_rfb_banner", fake_probe)
    monkeypatch.setattr(vnc_guard.os, "kill", lambda pid, sig: killed.append((pid, sig)))
    monkeypatch.setattr(vnc_guard.subprocess, "Popen", fake_popen)
    monkeypatch.setattr(vnc_guard.time, "sleep", lambda _: None)

    assert vnc_guard.ensure_healthy_x11vnc(":99") is True
    assert killed and killed[0][0] == 43
    assert calls["popen"] is not None
    cmd, kwargs = calls["popen"]
    assert "x11vnc" in cmd[0]
    assert "-noxdamage" in cmd
    assert kwargs["preexec_fn"] is vnc_guard._lower_nofile_limit
