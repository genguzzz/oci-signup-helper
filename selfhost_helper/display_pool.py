"""Per-session virtual displays (TigerVNC Xvnc, or Xvfb + x11vnc) with guaranteed teardown.

Each browser session gets its own X display and its own VNC endpoint, owned by
that session and released with it. Nothing listens on TCP or on the Linux
abstract socket namespace, so the stack cannot collide with other containers
or host processes when the container runs with ``network_mode: host``:

- Xvfb runs with ``-nolisten tcp -nolisten local``: only the filesystem socket
  ``/tmp/.X11-unix/X<n>`` inside the container exists.
- x11vnc runs with ``-rfbport 0 -noipv6 -rfbportv6 -1 -unixsock <path>``: its
  only endpoint is a 0700-directory unix socket the panel bridges to.

Display numbers start high and skip any number whose socket is already visible
in ``/proc/net/unix`` (which shows the host's sockets under host networking).

When the image ships TigerVNC's ``Xvnc`` it is preferred: one process is both the X
server and the VNC server, it learns about changes from its own drawing code instead
of polling, and it supports the Fence / ContinuousUpdates extensions, so noVNC gets
frames pushed instead of paying one round trip per frame (libvncserver, and so
x11vnc, has neither). ``SELFHOST_VNC_BACKEND=x11vnc`` forces the old pair.

Releasing a display also ends the browser on it: Chromium exits when its X
server goes away, which is how a stuck session is force-stopped.
"""

from __future__ import annotations

import logging
import os
import shutil
import signal
import socket
import stat
import subprocess
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path

log = logging.getLogger("selfhost_helper.display_pool")

DISPLAY_BASE = 200
DISPLAY_SPAN = 64
SOCKET_WAIT_SECONDS = 8.0
TERM_GRACE_SECONDS = 3.0
X11VNC_NOFILE = 4096
VNC_BACKEND_ENV = "SELFHOST_VNC_BACKEND"
XVNC_FRAME_RATE = 30
X11VNC_FLAGS = (
    "-forever", "-shared", "-nopw", "-quiet", "-noxdamage",
    # 键盘符号按 XKB 映射（密码里的 @ | ~ 等）；空闲后不降低轮询频率；更短的合并等待
    "-xkb", "-nonap", "-defer", "10", "-wait", "10",
    # 裸 X 服务器上没有窗口管理器和 X 层滚动，这些检测只是白耗 CPU
    "-nowf", "-noscr", "-noxrecord",
)
# Fixed by the X server, not chosen by us.
X11_SOCKET_DIR = "/tmp/.X11-unix"  # noqa: S108  # nosec B108
X11_LOCK_DIR = "/tmp"  # noqa: S108  # nosec B108


class DisplayError(RuntimeError):
    """A virtual display could not be started."""


@dataclass
class VirtualDisplay:
    owner: str
    number: int
    vnc_socket: Path
    xvfb: subprocess.Popen[bytes]
    x11vnc: subprocess.Popen[bytes] | None = None
    backend: str = "x11vnc"
    created_at: float = field(default_factory=time.monotonic)
    lock: threading.Lock = field(default_factory=threading.Lock, repr=False)
    last_input_at: float = 0.0

    @property
    def name(self) -> str:
        return f":{self.number}"

    def note_input(self) -> None:
        self.last_input_at = time.monotonic()


def _lower_nofile() -> None:
    try:
        import resource

        soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
        cap = min(hard, X11VNC_NOFILE) if hard > 0 else X11VNC_NOFILE
        resource.setrlimit(resource.RLIMIT_NOFILE, (min(soft, cap) if soft > 0 else cap, cap))
    except Exception:
        pass


def _unix_socket_paths() -> set[str]:
    """All unix socket paths visible in this network namespace (abstract ones keep their '@')."""
    try:
        lines = Path("/proc/net/unix").read_text(encoding="utf-8", errors="ignore").splitlines()[1:]
    except OSError:
        return set()
    return {ln.split()[-1] for ln in lines if len(ln.split()) >= 8}


def _terminate(proc: subprocess.Popen[bytes] | None) -> None:
    if proc is None or proc.poll() is not None:
        return
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except OSError:
        proc.terminate()
    try:
        proc.wait(timeout=TERM_GRACE_SECONDS)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except OSError:
            proc.kill()
        try:
            proc.wait(timeout=TERM_GRACE_SECONDS)
        except subprocess.TimeoutExpired:
            log.error("process %s did not exit after SIGKILL", proc.pid)


def _wait_for_socket(path: Path, proc: subprocess.Popen[bytes], timeout: float) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            return False
        if path.exists():
            return True
        time.sleep(0.05)
    return False


def pick_backend(preference: str | None = None) -> str:
    """``xvnc`` when TigerVNC is installed (unless forced off), else ``x11vnc``."""
    pref = (preference if preference is not None else os.environ.get(VNC_BACKEND_ENV, "")).strip().lower()
    has_xvnc = bool(shutil.which("Xvnc"))
    has_pair = bool(shutil.which("Xvfb") and shutil.which("x11vnc"))
    if pref == "x11vnc" and has_pair:
        return "x11vnc"
    if has_xvnc:
        return "xvnc"
    return "x11vnc"


class DisplayPool:
    """Allocates one virtual display with its own VNC endpoint per browser session."""

    def __init__(
        self,
        runtime_dir: Path,
        *,
        screen: str = "1280x900x24",
        temp_dir: Path | None = None,
        backend: str | None = None,
    ) -> None:
        self.runtime_dir = runtime_dir
        self.screen = screen
        self.temp_dir = temp_dir
        self.backend = backend or pick_backend()
        self._lock = threading.Lock()
        self._displays: dict[str, VirtualDisplay] = {}
        self._reserved: set[int] = set()

    @staticmethod
    def available() -> bool:
        return bool(shutil.which("Xvnc") or (shutil.which("Xvfb") and shutil.which("x11vnc")))

    # ------------------------------------------------------------ allocate

    def _pick_number(self) -> int:
        taken = _unix_socket_paths()
        for n in range(DISPLAY_BASE, DISPLAY_BASE + DISPLAY_SPAN):
            if n in self._reserved:
                continue
            path = f"{X11_SOCKET_DIR}/X{n}"
            if path in taken or f"@{path}" in taken or Path(path).exists() or Path(f"{X11_LOCK_DIR}/.X{n}-lock").exists():
                continue
            return n
        raise DisplayError("no free X display number")

    def acquire(self, owner: str) -> VirtualDisplay:
        """Start a display for owner; an existing one for the same owner is released first."""
        self.release(owner)
        self._prepare_runtime_dir()
        with self._lock:
            number = self._pick_number()
            self._reserved.add(number)
        try:
            disp = self._start(owner, number)
        except Exception:
            with self._lock:
                self._reserved.discard(number)
            raise
        with self._lock:
            stale = self._displays.get(owner)
            self._displays[owner] = disp
        if stale is not None:  # an overlapping acquire for the same owner won the earlier slot
            self._teardown(stale)
        log.info("display :%d started for %s (%s)", number, owner[:6], self.backend)
        return disp

    def _prepare_runtime_dir(self) -> None:
        """Create the socket directory 0700 and refuse one that someone else owns or that is a symlink."""
        os.makedirs(self.runtime_dir, mode=0o700, exist_ok=True)
        st = os.lstat(self.runtime_dir)
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid():
            raise DisplayError(f"runtime dir {self.runtime_dir} is not a directory owned by this user")
        os.chmod(self.runtime_dir, 0o700)

    def _start(self, owner: str, number: int) -> VirtualDisplay:
        if self.backend == "xvnc":
            return self._start_xvnc(owner, number)
        x_socket = Path(f"{X11_SOCKET_DIR}/X{number}")
        xvfb = subprocess.Popen(  # noqa: S603
            ["Xvfb", f":{number}", "-screen", "0", self.screen, "-nolisten", "tcp", "-nolisten", "local", "-ac"],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        if not _wait_for_socket(x_socket, xvfb, SOCKET_WAIT_SECONDS):
            _terminate(xvfb)
            raise DisplayError(f"Xvfb :{number} did not come up")
        vnc_socket = self.runtime_dir / f"vnc-{number}.sock"
        disp = VirtualDisplay(owner=owner, number=number, vnc_socket=vnc_socket, xvfb=xvfb)
        try:
            self._start_x11vnc(disp)
        except Exception:
            _terminate(xvfb)
            raise
        return disp

    def xvnc_command(self, number: int, vnc_socket: Path) -> list[str]:
        width_height, _, depth = self.screen.rpartition("x")
        return [
            "Xvnc", f":{number}",
            "-geometry", width_height, "-depth", depth or "24",
            "-rfbunixpath", str(vnc_socket), "-rfbunixmode", "0600", "-rfbport", "-1",
            "-SecurityTypes", "None", "-AlwaysShared",
            "-nolisten", "tcp", "-nolisten", "local", "-ac",
            "-FrameRate", str(XVNC_FRAME_RATE), "-CompareFB", "2", "-AcceptSetDesktopSize=0",
        ]

    def _start_xvnc(self, owner: str, number: int) -> VirtualDisplay:
        x_socket = Path(f"{X11_SOCKET_DIR}/X{number}")
        vnc_socket = self.runtime_dir / f"vnc-{number}.sock"
        vnc_socket.unlink(missing_ok=True)
        proc = subprocess.Popen(  # noqa: S603
            self.xvnc_command(number, vnc_socket),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        if not _wait_for_socket(x_socket, proc, SOCKET_WAIT_SECONDS) or not _wait_for_socket(
            vnc_socket, proc, SOCKET_WAIT_SECONDS
        ):
            _terminate(proc)
            raise DisplayError(f"Xvnc :{number} did not come up")
        return VirtualDisplay(owner=owner, number=number, vnc_socket=vnc_socket, xvfb=proc, backend="xvnc")

    def _start_x11vnc(self, disp: VirtualDisplay) -> None:
        disp.vnc_socket.unlink(missing_ok=True)
        proc = subprocess.Popen(  # noqa: S603
            [
                "x11vnc", "-display", disp.name,
                "-rfbport", "0", "-noipv6", "-rfbportv6", "-1",
                "-unixsock", str(disp.vnc_socket),
                *X11VNC_FLAGS,
            ],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
            preexec_fn=_lower_nofile,  # noqa: PLW1509
        )
        if not _wait_for_socket(disp.vnc_socket, proc, SOCKET_WAIT_SECONDS):
            _terminate(proc)
            raise DisplayError(f"x11vnc for {disp.name} did not come up")
        disp.x11vnc = proc

    # ------------------------------------------------------------ release

    def release(self, owner: str, expected: VirtualDisplay | None = None) -> bool:
        """Stop owner's display. With expected, only if it is still that exact display."""
        with self._lock:
            disp = self._displays.get(owner)
            if disp is None or (expected is not None and disp is not expected):
                return False
            del self._displays[owner]
        self._teardown(disp)
        return True

    def _teardown(self, disp: VirtualDisplay) -> None:
        _terminate(disp.x11vnc)
        _terminate(disp.xvfb)
        disp.vnc_socket.unlink(missing_ok=True)
        for leftover in (Path(f"{X11_SOCKET_DIR}/X{disp.number}"), Path(f"{X11_LOCK_DIR}/.X{disp.number}-lock")):
            try:
                leftover.unlink(missing_ok=True)
            except OSError:
                pass
        with self._lock:
            self._reserved.discard(disp.number)
        log.info("display %s released (owner %s)", disp.name, disp.owner[:6])

    def close_all(self) -> None:
        with self._lock:
            owners = list(self._displays)
        for owner in owners:
            self.release(owner)

    # ------------------------------------------------------------ lookup

    def get(self, owner: str) -> VirtualDisplay | None:
        with self._lock:
            return self._displays.get(owner)

    def owners(self) -> set[str]:
        with self._lock:
            return set(self._displays)

    def ensure_vnc(self, owner: str) -> VirtualDisplay | None:
        """Return owner's display, restarting its x11vnc first if it has died."""
        disp = self.get(owner)
        if disp is None or disp.xvfb.poll() is not None:
            return None
        if disp.backend == "xvnc":
            # Xvnc serves VNC itself: alive X server means a live endpoint.
            return disp if disp.vnc_socket.exists() else None
        with disp.lock:
            if disp.x11vnc is None or disp.x11vnc.poll() is not None or not disp.vnc_socket.exists():
                _terminate(disp.x11vnc)
                self._start_x11vnc(disp)
                log.warning("x11vnc for %s restarted", disp.name)
        return disp


def probe_vnc(path: Path, timeout: float = 1.5) -> bool:
    """True when the unix socket answers with an RFB banner."""
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as sock:
            sock.settimeout(timeout)
            sock.connect(str(path))
            return sock.recv(4) == b"RFB "
    except OSError:
        return False
