"""VNC backend choice (TigerVNC Xvnc, else Xvfb + x11vnc) and the commands each one starts."""

from __future__ import annotations

from pathlib import Path

import pytest

from selfhost_helper import display_pool
from selfhost_helper.display_pool import DisplayPool, VirtualDisplay


def _which(installed: set[str]):
    return lambda name: f"/usr/bin/{name}" if name in installed else None


def test_pool_prefers_xvnc_when_installed(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    monkeypatch.setattr(display_pool.shutil, "which", _which({"Xvnc", "Xvfb", "x11vnc"}))
    assert DisplayPool(tmp_path).backend == "xvnc"
    monkeypatch.setattr(display_pool.shutil, "which", _which({"Xvfb", "x11vnc"}))
    assert DisplayPool(tmp_path).backend == "x11vnc"


def test_available_with_either_backend(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(display_pool.shutil, "which", _which({"Xvnc"}))
    assert DisplayPool.available() is True
    monkeypatch.setattr(display_pool.shutil, "which", _which({"Xvfb", "x11vnc"}))
    assert DisplayPool.available() is True
    monkeypatch.setattr(display_pool.shutil, "which", _which({"Xvfb"}))
    assert DisplayPool.available() is False


def test_xvnc_command_serves_vnc_only_on_a_private_unix_socket(tmp_path: Path) -> None:
    pool = DisplayPool(tmp_path, screen="1366x768x24", backend="xvnc")
    cmd = pool.xvnc_command(12, tmp_path / "vnc-12.sock")
    assert cmd[:2] == ["Xvnc", ":12"]
    joined = " ".join(cmd)
    assert "-geometry 1366x768 -depth 24" in joined
    assert f"-rfbunixpath {tmp_path / 'vnc-12.sock'} -rfbunixmode 0600" in joined
    assert "-rfbport -1" in joined  # no TCP listener
    assert "-nolisten tcp -nolisten local" in joined
    assert "-SecurityTypes None" in joined
    assert "-AlwaysShared" in cmd
    assert "-AcceptSetDesktopSize=0" in cmd


def test_x11vnc_flags_keep_polling_tight_and_skip_wm_probes() -> None:
    flags = display_pool.X11VNC_FLAGS
    for flag in ("-forever", "-shared", "-nopw", "-xkb", "-nonap", "-nowf", "-noscr", "-noxrecord"):
        assert flag in flags
    assert flags[flags.index("-defer") + 1] == "10"
    assert flags[flags.index("-wait") + 1] == "10"


class _Proc:
    def __init__(self, alive: bool = True) -> None:
        self.alive = alive

    def poll(self) -> int | None:
        return None if self.alive else 1


def test_ensure_vnc_on_xvnc_needs_only_the_socket(tmp_path: Path) -> None:
    pool = DisplayPool(tmp_path, backend="xvnc")
    sock = tmp_path / "vnc-30.sock"
    disp = VirtualDisplay(owner="t1", number=30, vnc_socket=sock, xvfb=_Proc())  # type: ignore[arg-type]
    pool._displays["t1"] = disp
    assert pool.ensure_vnc("t1") is None
    sock.touch()
    assert pool.ensure_vnc("t1") is disp
    assert disp.x11vnc is None
