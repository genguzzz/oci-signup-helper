"""Self-healing x11vnc guard for Docker environments with high RLIMIT_NOFILE.

Docker containers often inherit RLIMIT_NOFILE=1073741816 (2^30). Debian Bookworm's
x11vnc (0.9.16 / libvncserver) iterates up to RLIMIT_NOFILE on client connect,
pinning 100% CPU and causing noVNC/websockify connections to stall with a blank screen.

This module probes local x11vnc (127.0.0.1:5900) on startup and, if it detects an
excessive RLIMIT_NOFILE or an unresponsive RFB handshake, restarts x11vnc with
RLIMIT_NOFILE capped to 4096 and `-noxdamage` — without requiring a Docker rebuild.
"""

from __future__ import annotations

import logging
import os
import shutil
import signal
import socket
import subprocess
import sys
import time
from pathlib import Path

log = logging.getLogger("selfhost_helper.vnc_guard")

MAX_SAFE_NOFILE = 65536
TARGET_NOFILE = 4096


def _probe_rfb_banner(host: str = "127.0.0.1", port: int = 5900, timeout: float = 1.5) -> bool:
    """Return True if a VNC server on host:port sends an RFB protocol banner promptly."""
    try:
        with socket.create_connection((host, port), timeout=timeout) as sock:
            sock.settimeout(timeout)
            banner = sock.recv(16)
            return banner.startswith(b"RFB ")
    except OSError:
        return False


def _find_own_x11vnc_pids() -> list[tuple[int, int]]:
    """Return list of (pid, soft_nofile_limit) for x11vnc processes owned by current UID."""
    if sys.platform != "linux":
        return []
    my_uid = os.getuid()
    found: list[tuple[int, int]] = []
    proc_root = Path("/proc")
    if not proc_root.is_dir():
        return []

    for entry in proc_root.iterdir():
        if not entry.name.isdigit():
            continue
        pid = int(entry.name)
        try:
            cmdline = (entry / "cmdline").read_bytes()
            if b"x11vnc" not in cmdline:
                continue
            status_text = (entry / "status").read_text(encoding="utf-8", errors="ignore")
            uid_line = next((ln for ln in status_text.splitlines() if ln.startswith("Uid:")), "")
            if not uid_line or int(uid_line.split()[1]) != my_uid:
                continue
            nofile = 0
            limits_text = (entry / "limits").read_text(encoding="utf-8", errors="ignore")
            for ln in limits_text.splitlines():
                if ln.startswith("Max open files"):
                    parts = ln[len("Max open files"):].split()
                    if parts and parts[0].isdigit():
                        nofile = int(parts[0])
                    break
            found.append((pid, nofile))
        except Exception:
            continue
    return found


def _lower_nofile_limit() -> None:
    try:
        import resource

        soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
        new_hard = min(hard, TARGET_NOFILE) if hard > 0 else TARGET_NOFILE
        new_soft = min(soft, new_hard) if soft > 0 else new_hard
        resource.setrlimit(resource.RLIMIT_NOFILE, (new_soft, new_hard))
    except Exception:
        pass


def ensure_healthy_x11vnc(display: str, port: int = 5900) -> bool:
    """Verify local x11vnc is responsive and not affected by huge RLIMIT_NOFILE.

    Returns True when x11vnc is healthy (or not applicable on non-Linux hosts).
    """
    if sys.platform != "linux":
        return True
    disp = (display or "").strip()
    if not disp or not shutil.which("x11vnc"):
        return True

    # Only act if X display socket exists (avoid interfering on headless hosts without Xvfb)
    disp_num = disp.lstrip(":").split(".")[0]
    x11_sock = Path("/tmp/.X11-unix") / f"X{disp_num}"  # noqa: S108  # nosec B108
    if disp_num.isdigit() and not x11_sock.exists():
        return True

    procs = _find_own_x11vnc_pids()
    high_nofile = any(nofile > MAX_SAFE_NOFILE for _, nofile in procs)
    rfb_ok = _probe_rfb_banner("127.0.0.1", port, timeout=1.5)

    if rfb_ok and not high_nofile:
        log.info("x11vnc healthy on 127.0.0.1:%d (display=%s)", port, disp)
        return True

    reason = (
        f"excessive RLIMIT_NOFILE ({max((n for _, n in procs), default=0)} > {MAX_SAFE_NOFILE})"
        if high_nofile
        else "RFB handshake timeout/unavailable"
    )
    log.warning("Restarting x11vnc on %s:%d due to %s", disp, port, reason)

    for pid, _ in procs:
        try:
            os.kill(pid, signal.SIGTERM)
        except OSError:
            pass

    deadline = time.monotonic() + 2.0
    while time.monotonic() < deadline:
        if not _find_own_x11vnc_pids():
            break
        time.sleep(0.15)

    for pid, _ in _find_own_x11vnc_pids():
        try:
            os.kill(pid, signal.SIGKILL)
        except OSError:
            pass
    time.sleep(0.2)

    cmd = [
        "x11vnc",
        "-display",
        disp,
        "-rfbport",
        str(port),
        "-localhost",
        "-forever",
        "-shared",
        "-nopw",
        "-noxdamage",
        "-quiet",
    ]
    try:
        subprocess.Popen(
            cmd,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            stdin=subprocess.DEVNULL,
            preexec_fn=_lower_nofile_limit,
            start_new_session=True,
        )
    except Exception as exc:
        log.error("Failed to respawn x11vnc: %s", exc)
        return False

    for _ in range(25):
        if _probe_rfb_banner("127.0.0.1", port, timeout=1.0):
            log.info("x11vnc restarted and healthy on 127.0.0.1:%d (RLIMIT_NOFILE=%d)", port, TARGET_NOFILE)
            return True
        time.sleep(0.2)

    log.error("x11vnc did not respond to RFB handshake on 127.0.0.1:%d after restart", port)
    return False
