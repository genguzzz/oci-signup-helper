"""Process, memory and session status for the panel's 系统 page.

Reads ``/proc`` and the cgroup filesystem directly (stdlib only). Memory per
process is PSS from ``smaps_rollup`` so the many Chromium processes that share
pages are not counted several times; RSS and USS are reported alongside.
Browser processes are tied to a session through their ``DISPLAY`` (Xvfb and
x11vnc through their command line), which matches the display each session owns.
On hosts without ``/proc`` (macOS development) only the panel process is shown.
"""

from __future__ import annotations

import os
import re
import resource
import sys
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .browser_engine import ACTIVE_STATUSES

CATEGORY_LABELS: dict[str, str] = {
    "panel": "控制台进程",
    "browser": "浏览器",
    "driver": "浏览器驱动",
    "xvfb": "虚拟显示 Xvfb / Xvnc",
    "vnc": "远程桌面 x11vnc",
    "singbox": "sing-box",
    "other": "其他",
}
BROWSER_NAMES = ("chrome", "chromium", "headless_shell", "cloakbrowser")
DISPLAY_ARG_RE = re.compile(r"(?:^|\s)(?:-display\s+)?:(\d+)(?:\.\d+)?(?:\s|$)")
BROWSER_TYPE_RE = re.compile(r"--type=([\w-]+)")
SMAPS_KEYS = {"Rss": "rss", "Pss": "pss", "Private_Clean": "priv_clean", "Private_Dirty": "priv_dirty", "Swap": "swap"}
MEMINFO_KEYS = ("MemTotal", "MemAvailable", "MemFree", "Buffers", "Cached", "Shmem", "SwapTotal", "SwapFree")
CGROUP_STAT_KEYS = ("anon", "file", "kernel", "shmem", "sock", "file_mapped", "slab", "active_file", "inactive_file")
V1_STAT_KEYS = {
    "rss": "anon",
    "cache": "file",
    "shmem": "shmem",
    "mapped_file": "file_mapped",
    "total_active_file": "active_file",
    "total_inactive_file": "inactive_file",
}
MAX_PROCESS_ROWS = 200
KIB = 1024


@dataclass
class ProcInfo:
    """One process read from /proc."""

    pid: int
    ppid: int
    comm: str
    cmdline: str
    state: str
    threads: int
    cpu_ticks: int
    start_ticks: int
    mem: dict[str, int] = field(default_factory=dict)
    display: str = ""
    category: str = "other"
    role: str = ""


def _read(path: Path) -> str:
    try:
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def _parse_kib_table(text: str, keys: dict[str, str] | tuple[str, ...]) -> dict[str, int]:
    """Parse ``Key:   123 kB`` lines into bytes."""
    wanted = keys if isinstance(keys, dict) else {k: k for k in keys}
    out: dict[str, int] = {}
    for line in text.splitlines():
        name, _, rest = line.partition(":")
        if name in wanted:
            parts = rest.split()
            if parts and parts[0].isdigit():
                out[wanted[name]] = int(parts[0]) * KIB
    return out


def _display_from_environ(raw: bytes) -> str:
    for item in raw.split(b"\0"):
        if item.startswith(b"DISPLAY="):
            return item[len(b"DISPLAY="):].decode("ascii", "replace").split(".")[0]
    return ""


def classify(comm: str, cmdline: str, *, is_self: bool, self_comm: str = "") -> tuple[str, str]:
    """Return ``(category, role)`` for a process; ``self_comm`` marks the PyInstaller launcher as panel."""
    if is_self:
        return "panel", "main"
    if self_comm and comm == self_comm:
        return "panel", "launcher"
    low_comm = comm.lower()
    if low_comm in ("tini", "dumb-init"):
        return "other", "init"
    first = cmdline.split(" ", 1)[0].lower()
    if low_comm == "xvfb" or first.endswith("/xvfb") or first == "xvfb":
        return "xvfb", ""
    if low_comm == "xvnc" or first.endswith("/xvnc") or first == "xvnc":
        return "xvfb", "xvnc"
    if low_comm == "x11vnc" or first.endswith("x11vnc"):
        return "vnc", ""
    if low_comm == "sing-box" or first.endswith("sing-box"):
        return "singbox", ""
    if any(n in low_comm or n in first for n in BROWSER_NAMES):
        m = BROWSER_TYPE_RE.search(cmdline)
        return "browser", (m.group(1) if m else "main")
    if low_comm == "node" or first.endswith("/node"):
        return "driver", "node"
    return "other", low_comm


class SystemStatus:
    """Collects a status snapshot; keeps the previous CPU sample for CPU %."""

    def __init__(self, proc_root: Path = Path("/proc"), cgroup_root: Path = Path("/sys/fs/cgroup")) -> None:
        self.proc_root = proc_root
        self.cgroup_root = cgroup_root
        self._lock = threading.Lock()
        self._prev_cpu: dict[int, int] = {}
        self._prev_at = 0.0
        self._clk_tck = os.sysconf("SC_CLK_TCK") if hasattr(os, "sysconf") else 100
        self._page_size = os.sysconf("SC_PAGE_SIZE") if hasattr(os, "sysconf") else 4096

    # ------------------------------------------------------------ /proc readers

    @property
    def supported(self) -> bool:
        return (self.proc_root / "self" / "stat").exists() or (self.proc_root / str(os.getpid()) / "stat").exists()

    def _read_proc(self, pid: int) -> ProcInfo | None:
        base = self.proc_root / str(pid)
        stat = _read(base / "stat")
        if not stat or ")" not in stat:
            return None
        comm = stat[stat.find("(") + 1 : stat.rfind(")")]
        fields = stat[stat.rfind(")") + 2 :].split()
        try:
            state, ppid = fields[0], int(fields[1])
            cpu = int(fields[11]) + int(fields[12])
            threads = int(fields[17])
            start = int(fields[19])
            rss_pages = int(fields[21])
        except (IndexError, ValueError):
            return None
        cmd_raw = b""
        try:
            cmd_raw = (base / "cmdline").read_bytes()
        except OSError:
            pass
        cmdline = cmd_raw.replace(b"\0", b" ").decode("utf-8", "replace").strip()
        info = ProcInfo(pid, ppid, comm, cmdline, state, threads, cpu, start)
        mem = _parse_kib_table(_read(base / "smaps_rollup"), SMAPS_KEYS)
        if "rss" not in mem:
            mem = {"rss": rss_pages * self._page_size}
        mem["uss"] = mem.pop("priv_clean", 0) + mem.pop("priv_dirty", 0)
        mem.setdefault("pss", mem["rss"])
        info.mem = mem
        return info

    def _all_pids(self) -> list[int]:
        try:
            return [int(p.name) for p in self.proc_root.iterdir() if p.name.isdigit()]
        except OSError:
            return []

    def _in_container(self) -> bool:
        return Path("/.dockerenv").exists() or "docker" in _read(self.proc_root / "1" / "cgroup")

    def _collect_processes(self, self_pid: int) -> list[ProcInfo]:
        procs = {p.pid: p for p in (self._read_proc(pid) for pid in self._all_pids()) if p}
        children: dict[int, list[int]] = {}
        for p in procs.values():
            children.setdefault(p.ppid, []).append(p.pid)
        keep: set[int] = set()
        stack = [self_pid]
        while stack:
            pid = stack.pop()
            if pid in keep or pid not in procs:
                continue
            keep.add(pid)
            stack.extend(children.get(pid, []))
        if self._in_container():
            # 容器内 /proc 只有本容器进程：一并列出，便于发现脱离父进程的残留浏览器
            keep |= set(procs)
        self_comm = procs[self_pid].comm if self_pid in procs else ""
        out: list[ProcInfo] = []
        for pid in keep:
            p = procs[pid]
            p.category, p.role = classify(p.comm, p.cmdline, is_self=pid == self_pid, self_comm=self_comm)
            if p.category in ("xvfb", "vnc"):
                m = DISPLAY_ARG_RE.search(p.cmdline)
                p.display = f":{m.group(1)}" if m else ""
            elif p.category in ("browser", "driver"):
                try:
                    p.display = _display_from_environ((self.proc_root / str(pid) / "environ").read_bytes())
                except OSError:
                    p.display = ""
            out.append(p)
        return out

    def _boot_time(self) -> float:
        for line in _read(self.proc_root / "stat").splitlines():
            if line.startswith("btime "):
                return float(line.split()[1])
        return 0.0

    def _host_memory(self) -> dict[str, Any]:
        info = _parse_kib_table(_read(self.proc_root / "meminfo"), MEMINFO_KEYS)
        load = _read(self.proc_root / "loadavg").split()
        return {
            "total": info.get("MemTotal", 0),
            "available": info.get("MemAvailable", 0),
            "free": info.get("MemFree", 0),
            "cached": info.get("Cached", 0) + info.get("Buffers", 0),
            "shmem": info.get("Shmem", 0),
            "swap_total": info.get("SwapTotal", 0),
            "swap_used": info.get("SwapTotal", 0) - info.get("SwapFree", 0),
            "load": [float(x) for x in load[:3]] if len(load) >= 3 else [],
            "cpus": os.cpu_count() or 1,
        }

    def _cgroup_dir(self) -> Path | None:
        for line in _read(self.proc_root / "self" / "cgroup").splitlines():
            if line.startswith("0::"):
                cand = self.cgroup_root / line[3:].lstrip("/")
                if (cand / "memory.current").exists():
                    return cand
        if (self.cgroup_root / "memory.current").exists():
            return self.cgroup_root
        return None

    def _container_memory(self) -> dict[str, Any] | None:
        cg = self._cgroup_dir()
        if cg is not None:
            current = _read(cg / "memory.current").strip()
            limit = _read(cg / "memory.max").strip()
            peak = _read(cg / "memory.peak").strip()
            stat: dict[str, int] = {}
            for line in _read(cg / "memory.stat").splitlines():
                key, _, val = line.partition(" ")
                if key in CGROUP_STAT_KEYS and val.strip().isdigit():
                    stat[key] = int(val)
            used = int(current) if current.isdigit() else 0
            return {
                "version": 2,
                "current": used,
                "working_set": max(0, used - stat.get("inactive_file", 0)),
                "limit": int(limit) if limit.isdigit() else None,
                "peak": int(peak) if peak.isdigit() else None,
                "stat": stat,
            }
        v1 = self.cgroup_root / "memory"
        usage = _read(v1 / "memory.usage_in_bytes").strip()
        if not usage.isdigit():
            return None
        limit_raw = _read(v1 / "memory.limit_in_bytes").strip()
        limit = int(limit_raw) if limit_raw.isdigit() and int(limit_raw) < (1 << 60) else None
        stat = {}
        for line in _read(v1 / "memory.stat").splitlines():
            key, _, val = line.partition(" ")
            if key in V1_STAT_KEYS and val.strip().isdigit():
                stat[V1_STAT_KEYS[key]] = int(val)
        used = int(usage)
        working_set = max(0, used - stat.get("inactive_file", 0))
        return {"version": 1, "current": used, "working_set": working_set, "limit": limit, "peak": None, "stat": stat}

    def file_cache_bytes(self) -> int | None:
        """Page cache charged to the container's cgroup, or None outside a cgroup."""
        mem = self._container_memory()
        return mem["stat"].get("file") if mem else None

    @staticmethod
    def _shm_usage() -> dict[str, int] | None:
        try:
            st = os.statvfs("/dev/shm")  # noqa: S108  # nosec B108
        except OSError:
            return None
        total = st.f_blocks * st.f_frsize
        return {"total": total, "used": total - st.f_bavail * st.f_frsize}

    # ------------------------------------------------------------ snapshot

    def snapshot(self, sessions: list[dict[str, Any]], max_sessions: int, singbox: dict[str, Any] | None) -> dict[str, Any]:
        """Build the full status payload for ``GET /api/system``."""
        now = time.time()
        self_pid = os.getpid()
        base: dict[str, Any] = {
            "collected_at": now,
            "supported": False,
            "panel": {
                "pid": self_pid,
                "python": sys.version.split()[0],
                "threads": threading.active_count(),
            },
            "sessions": {
                "active": sum(1 for s in sessions if s.get("status") in ACTIVE_STATUSES),
                "max": max_sessions,
                "items": [],
            },
            "singbox": singbox,
        }
        if not self.supported:
            rss = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
            base["panel"]["rss"] = rss if sys.platform == "darwin" else rss * KIB
            base["sessions"]["items"] = [self._session_row(s, []) for s in sessions]
            return base
        with self._lock:
            procs = self._collect_processes(self_pid)
            elapsed = now - self._prev_at if self._prev_at else 0.0
            cpu_now = {p.pid: p.cpu_ticks for p in procs}
            prev = self._prev_cpu
            self._prev_cpu, self._prev_at = cpu_now, now
        boot = self._boot_time()
        rows: list[dict[str, Any]] = []
        for p in procs:
            cpu_pct = None
            if elapsed > 0 and p.pid in prev:
                cpu_pct = round(max(0, p.cpu_ticks - prev[p.pid]) / self._clk_tck / elapsed * 100, 1)
            started = boot + p.start_ticks / self._clk_tck if boot else 0.0
            rows.append({
                "pid": p.pid,
                "ppid": p.ppid,
                "name": p.comm,
                "category": p.category,
                "role": p.role,
                "display": p.display,
                "state": p.state,
                "threads": p.threads,
                "cpu_percent": cpu_pct,
                "uptime": round(now - started) if started else None,
                "rss": p.mem.get("rss", 0),
                "pss": p.mem.get("pss", 0),
                "uss": p.mem.get("uss", 0),
                "swap": p.mem.get("swap", 0),
                "cmd": _short_cmd(p),
            })
        rows.sort(key=lambda r: r["pss"], reverse=True)
        categories: dict[str, dict[str, Any]] = {}
        for r in rows:
            c = categories.setdefault(r["category"], {
                "key": r["category"], "label": CATEGORY_LABELS.get(r["category"], r["category"]),
                "count": 0, "rss": 0, "pss": 0, "uss": 0, "cpu_percent": 0.0,
            })
            c["count"] += 1
            for k in ("rss", "pss", "uss"):
                c[k] += r[k]
            c["cpu_percent"] = round(c["cpu_percent"] + (r["cpu_percent"] or 0.0), 1)
        panel_row = next((r for r in rows if r["pid"] == self_pid), None)
        if panel_row:
            base["panel"].update({k: panel_row[k] for k in ("rss", "pss", "uss", "cpu_percent", "uptime", "threads")})
        known_displays = {str(s.get("display") or "") for s in sessions}
        base.update({
            "supported": True,
            "host": self._host_memory(),
            "container": self._container_memory(),
            "shm": self._shm_usage(),
            "totals": {
                "processes": len(rows),
                "rss": sum(r["rss"] for r in rows),
                "pss": sum(r["pss"] for r in rows),
                "uss": sum(r["uss"] for r in rows),
                "browsers": sum(1 for r in rows if r["category"] == "browser" and r["role"] == "main"),
                "orphans": sum(
                    1 for r in rows
                    if r["category"] in ("browser", "xvfb", "vnc") and r["display"] and r["display"] not in known_displays
                ),
            },
            "categories": sorted(categories.values(), key=lambda c: c["pss"], reverse=True),
            "processes": rows[:MAX_PROCESS_ROWS],
        })
        base["sessions"]["items"] = [self._session_row(s, rows) for s in sessions]
        return base

    @staticmethod
    def _session_row(sess: dict[str, Any], rows: list[dict[str, Any]]) -> dict[str, Any]:
        disp = str(sess.get("display") or "")
        mine = [r for r in rows if disp and r["display"] == disp]
        return {
            "task_id": sess.get("task_id", ""),
            "status": sess.get("status", ""),
            "current_stage": sess.get("current_stage", ""),
            "detail": sess.get("detail", ""),
            "display": disp,
            "focused": bool(sess.get("focused")),
            "updated_at": sess.get("updated_at", ""),
            "processes": len(mine),
            "pss": sum(r["pss"] for r in mine),
            "rss": sum(r["rss"] for r in mine),
            "cpu_percent": round(sum(r["cpu_percent"] or 0.0 for r in mine), 1),
        }


def _short_cmd(p: ProcInfo) -> str:
    """Command line without arguments that might carry secrets: program name plus a role hint."""
    prog = p.cmdline.split(" ", 1)[0].rsplit("/", 1)[-1] if p.cmdline else p.comm
    if p.category == "browser":
        return f"{prog} --type={p.role}" if p.role != "main" else prog
    if p.category in ("xvfb", "vnc") and p.display:
        return f"{prog} {p.display}"
    return prog
