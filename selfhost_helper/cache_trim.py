"""Drop page cache for files the panel has finished with.

A PyInstaller one-file binary unpacks ~200 MB to ``/tmp/_MEI*`` on every start, the
entrypoint keeps the previous binaries next to the current one, and a browser session
reads several hundred MB of Chromium. The kernel keeps all of it as page cache charged
to the container, which makes the container look ~350 MB bigger than the processes
in it. The cache is reclaimable, but it crowds the memory figures and the host.

``posix_fadvise(DONTNEED)`` only drops clean, unmapped pages: code that is mapped
(the running binary, loaded ``.so`` files, a live Chromium) stays, dirty pages are
written back first, and nothing on disk changes. A dropped file is simply read from
disk again the next time it is needed.
"""

from __future__ import annotations

import logging
import os
import stat
import sys
import threading
import time
from pathlib import Path
from typing import Callable

log = logging.getLogger("selfhost_helper.cache_trim")

IDLE_TRIM_DELAY_SECONDS = 30.0
MAX_FILES = 50_000


def default_roots(data_dir: Path) -> list[Path]:
    """Data dir (binaries, Chromium, screenshots) plus the PyInstaller unpack dir when frozen."""
    roots = [data_dir]
    meipass = getattr(sys, "_MEIPASS", "")
    if getattr(sys, "frozen", False) and meipass:
        roots.append(Path(meipass))
    return roots


def _iter_files(root: Path) -> list[str]:
    out: list[str] = []
    stack = [str(root)]
    while stack and len(out) < MAX_FILES:
        current = stack.pop()
        try:
            with os.scandir(current) as it:
                for entry in it:
                    if entry.is_dir(follow_symlinks=False):
                        stack.append(entry.path)
                    elif entry.is_file(follow_symlinks=False):
                        out.append(entry.path)
        except OSError:
            continue
    return out


def drop_file_cache(roots: list[Path]) -> dict[str, int]:
    """Advise the kernel to drop cached pages of every regular file under ``roots``."""
    fadvise = getattr(os, "posix_fadvise", None)
    if fadvise is None:
        return {"files": 0, "bytes": 0, "supported": 0}
    files = 0
    size = 0
    for root in roots:
        for path in _iter_files(root):
            try:
                fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0))
            except OSError:
                continue
            try:
                st = os.fstat(fd)
                if not stat.S_ISREG(st.st_mode):
                    continue
                fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
                files += 1
                size += st.st_size
            except OSError:
                continue
            finally:
                os.close(fd)
    return {"files": files, "bytes": size, "supported": 1}


class CacheTrimmer:
    """Runs :func:`drop_file_cache` on demand, at startup, and once sessions go idle."""

    def __init__(
        self,
        roots: list[Path],
        is_idle: Callable[[], bool],
        *,
        delay: float = IDLE_TRIM_DELAY_SECONDS,
        trim: Callable[[list[Path]], dict[str, int]] = drop_file_cache,
    ) -> None:
        self.roots = roots
        self.is_idle = is_idle
        self.delay = delay
        self._trim = trim
        self._lock = threading.Lock()
        self._timer: threading.Timer | None = None
        self.last: dict[str, float] = {}

    def trim_now(self, reason: str = "manual") -> dict[str, float]:
        with self._lock:
            started = time.monotonic()
            res = self._trim(self.roots)
            self.last = {
                "files": res.get("files", 0),
                "bytes": res.get("bytes", 0),
                "seconds": round(time.monotonic() - started, 2),
                "at": time.time(),
            }
        log.info("page cache trim (%s): %s files, %.0f MB scanned", reason, self.last["files"], self.last["bytes"] / 1048576)
        return dict(self.last)

    def schedule_when_idle(self) -> None:
        """Trim ``delay`` seconds from now if no session is active then; repeated calls coalesce."""
        with self._lock:
            if self._timer is not None and self._timer.is_alive():
                return
            timer = threading.Timer(self.delay, self._idle_fire)
            timer.daemon = True
            self._timer = timer
        timer.start()

    def start_background(self) -> None:
        """Trim once right after startup, off the main thread."""
        threading.Thread(target=self._safe_trim, args=("startup",), daemon=True, name="cache-trim").start()

    def _idle_fire(self) -> None:
        with self._lock:
            self._timer = None
        if self.is_idle():
            self._safe_trim("idle")

    def _safe_trim(self, reason: str) -> None:
        try:
            self.trim_now(reason)
        except Exception:  # noqa: BLE001 - housekeeping must never take the panel down
            log.exception("page cache trim failed")

    def cancel(self) -> None:
        with self._lock:
            if self._timer is not None:
                self._timer.cancel()
                self._timer = None
