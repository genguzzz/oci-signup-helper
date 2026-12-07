"""Unit tests for /proc and cgroup status snapshots."""

from __future__ import annotations

import os
from pathlib import Path

import pytest

from selfhost_helper.sysinfo import SystemStatus, classify


def make_proc(
    root: Path,
    pid: int,
    ppid: int,
    comm: str,
    cmdline_args: list[str],
    *,
    utime: int = 0,
    stime: int = 0,
    threads: int = 1,
    start: int = 100,
    rss_pages: int = 10,
    smaps: dict[str, int] | None = None,
    environ: dict[str, str] | None = None,
) -> None:
    """Write one fake ``/proc/<pid>`` directory.

    ``smaps`` values are kibibytes. Include ``Rss`` whenever other rollup fields
    matter: a rollup without ``Rss`` is discarded and RSS falls back to pages.
    """
    base = root / str(pid)
    base.mkdir(parents=True, exist_ok=True)
    stat = (
        f"{pid} ({comm}) S {ppid} 0 0 0 0 0 0 0 0 0 {utime} {stime} "
        f"0 0 20 0 {threads} 0 {start} 0 {rss_pages}\n"
    )
    (base / "stat").write_text(stat)
    (base / "cmdline").write_bytes(b"\0".join(arg.encode() for arg in cmdline_args))
    if smaps is not None:
        text = "".join(f"{key}:  {value} kB\n" for key, value in smaps.items())
        (base / "smaps_rollup").write_text(text)
    if environ is not None:
        raw = b"\0".join(f"{key}={value}".encode() for key, value in environ.items())
        (base / "environ").write_bytes(raw)


def _write_host(root: Path, *, init_cgroup: str = "0::/init.scope\n") -> None:
    root.mkdir(parents=True, exist_ok=True)
    (root / "stat").write_text("btime 1700000000\n")
    (root / "meminfo").write_text("MemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n")
    (root / "loadavg").write_text("0.50 0.40 0.30 1/100 123\n")
    (root / "self").mkdir(exist_ok=True)
    (root / "self" / "cgroup").write_text("0::/\n")
    (root / "1").mkdir(exist_ok=True)
    (root / "1" / "cgroup").write_text(init_cgroup)


def _write_cgroup(root: Path, *, limit: str) -> None:
    root.mkdir(parents=True, exist_ok=True)
    (root / "memory.current").write_text("4096\n")
    (root / "memory.max").write_text(f"{limit}\n")
    (root / "memory.peak").write_text("8192\n")
    (root / "memory.stat").write_text("anon 100\nfile 200\nshmem 5\n")


@pytest.mark.parametrize(
    ("comm", "cmdline", "is_self", "self_comm", "expected"),
    [
        ("Xvfb", "Xvfb :201 -screen 0 1280x900x24", False, "", ("xvfb", "")),
        ("x11vnc", "x11vnc -display :201 ...", False, "", ("vnc", "")),
        ("sing-box", "/usr/local/bin/sing-box run -c x", False, "", ("singbox", "")),
        ("chrome", "/opt/cloakbrowser/chrome --type=renderer --foo", False, "", ("browser", "renderer")),
        ("chrome", "/opt/x/chrome --no-sandbox", False, "", ("browser", "main")),
        ("node", "/x/node /x/cli.js run-driver", False, "", ("driver", "node")),
        ("python", "python", True, "", ("panel", "main")),
        ("python", "python", False, "python", ("panel", "launcher")),
        ("tini", "tini -- x", False, "", ("other", "init")),
        ("bash", "bash", False, "", ("other", "bash")),
    ],
)
def test_classify(comm: str, cmdline: str, is_self: bool, self_comm: str, expected: tuple[str, str]) -> None:
    assert classify(comm, cmdline, is_self=is_self, self_comm=self_comm) == expected


def test_snapshot_tree_memory_and_sessions(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    _write_host(proc)
    self_pid = os.getpid()
    node_pid = self_pid + 1
    chrome_pid = self_pid + 2
    xvfb_pid = self_pid + 3
    unrelated_pid = self_pid + 4
    node_pages = 11
    xvfb_pages = 13
    page = os.sysconf("SC_PAGE_SIZE")
    make_proc(
        proc,
        self_pid,
        1,
        "python",
        ["python"],
        smaps={"Rss": 2048, "Pss": 1024, "Private_Clean": 100, "Private_Dirty": 400, "Swap": 0},
    )
    make_proc(
        proc,
        node_pid,
        self_pid,
        "node",
        ["/x/node", "/x/cli.js", "run-driver"],
        rss_pages=node_pages,
        environ={"DISPLAY": ":200"},
    )
    make_proc(
        proc,
        chrome_pid,
        node_pid,
        "chrome",
        ["/opt/chrome/chrome"],
        smaps={"Rss": 4096, "Pss": 3000},
        environ={"DISPLAY": ":200.0"},
    )
    make_proc(
        proc,
        xvfb_pid,
        self_pid,
        "Xvfb",
        ["Xvfb", ":200", "-screen", "0", "1280x900x24"],
        rss_pages=xvfb_pages,
    )
    make_proc(proc, unrelated_pid, 1, "unrelated", ["unrelated"])

    snap = SystemStatus(proc, tmp_path / "cg").snapshot(
        [{"task_id": "t1", "status": "running", "display": ":200"}],
        4,
        None,
    )

    assert snap["supported"] is True
    assert unrelated_pid not in {row["pid"] for row in snap["processes"]}
    assert snap["totals"]["processes"] == 4
    chrome = next(row for row in snap["processes"] if row["pid"] == chrome_pid)
    assert chrome["display"] == ":200"
    assert chrome["category"] == "browser"
    assert chrome["pss"] == 3000 * 1024
    panel = next(row for row in snap["processes"] if row["pid"] == self_pid)
    assert panel["uss"] == 500 * 1024
    category_pss = [item["pss"] for item in snap["categories"]]
    assert category_pss == sorted(category_pss, reverse=True)
    matched = {row["pid"] for row in snap["processes"] if row["display"] == ":200"}
    assert matched == {chrome_pid, node_pid, xvfb_pid}
    item = next(row for row in snap["sessions"]["items"] if row["task_id"] == "t1")
    assert item["processes"] == 3
    assert item["pss"] == 3000 * 1024 + node_pages * page + xvfb_pages * page
    assert snap["sessions"]["active"] == 1
    assert snap["sessions"]["max"] == 4
    assert snap["totals"]["browsers"] == 1
    assert snap["totals"]["orphans"] == 0


def test_container_mode_lists_unrelated_browser_as_orphan(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    _write_host(proc, init_cgroup="0::/docker/abc\n")
    self_pid = os.getpid()
    unrelated_pid = self_pid + 1
    make_proc(proc, self_pid, 1, "python", ["python"])
    make_proc(
        proc,
        unrelated_pid,
        1,
        "chrome",
        ["/opt/chrome/chrome"],
        environ={"DISPLAY": ":205"},
    )

    snap = SystemStatus(proc, tmp_path / "cg").snapshot(
        [{"task_id": "t1", "status": "running", "display": ":200"}],
        4,
        None,
    )

    listed = next(row for row in snap["processes"] if row["pid"] == unrelated_pid)
    assert listed["category"] == "browser"
    assert listed["display"] == ":205"
    assert snap["totals"]["orphans"] == 1


def test_memory_without_smaps_uses_rss_pages(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    _write_host(proc)
    pages = 42
    make_proc(proc, os.getpid(), 1, "python", ["python"], rss_pages=pages)
    snap = SystemStatus(proc, tmp_path / "cg").snapshot([], 1, None)
    row = next(item for item in snap["processes"] if item["pid"] == os.getpid())
    assert row["rss"] == pages * os.sysconf("SC_PAGE_SIZE")
    assert row["pss"] == row["rss"]


def test_cpu_percent_needs_two_samples(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    proc = tmp_path / "proc"
    _write_host(proc)
    pid = os.getpid()
    clk = os.sysconf("SC_CLK_TCK")
    baseline = 10
    make_proc(proc, pid, 1, "python", ["python"], utime=baseline)
    clock = {"now": 1_700_000_000.0}
    monkeypatch.setattr("selfhost_helper.sysinfo.time.time", lambda: clock["now"])
    status = SystemStatus(proc, tmp_path / "cg")

    first = status.snapshot([], 1, None)
    assert first["processes"]
    assert all(row["cpu_percent"] is None for row in first["processes"])

    make_proc(proc, pid, 1, "python", ["python"], utime=baseline + 2 * clk)
    clock["now"] += 4.0
    second = status.snapshot([], 1, None)
    row = next(item for item in second["processes"] if item["pid"] == pid)
    assert row["cpu_percent"] == 50.0


def test_cgroup_memory_and_host(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    cg = tmp_path / "cg"
    _write_host(proc)
    make_proc(proc, os.getpid(), 1, "python", ["python"])
    _write_cgroup(cg, limit="max")
    status = SystemStatus(proc, cg)

    snap = status.snapshot([], 4, None)
    assert snap["container"]["limit"] is None
    assert snap["container"]["stat"] == {"anon": 100, "file": 200, "shmem": 5}
    assert snap["host"]["total"] == 8000000 * 1024
    assert snap["host"]["load"] == [0.5, 0.4, 0.3]

    numeric_limit = 2147483648
    (cg / "memory.max").write_text(f"{numeric_limit}\n")
    again = status.snapshot([], 4, None)
    assert again["container"]["limit"] == numeric_limit

    empty = tmp_path / "no-cgroup"
    empty.mkdir()
    missing = SystemStatus(proc, empty).snapshot([], 4, None)
    assert missing["container"] is None


def test_unsupported_proc_root_keeps_session_rows(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    proc.mkdir()
    snap = SystemStatus(proc, tmp_path / "cg").snapshot(
        [{"task_id": "t1", "status": "running", "display": ":200"}],
        4,
        None,
    )
    assert snap["supported"] is False
    assert snap["panel"]["rss"] > 0
    assert snap["sessions"]["items"]
    assert snap["sessions"]["items"][0]["processes"] == 0


def test_process_cmd_omits_proxy_credentials(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    _write_host(proc)
    self_pid = os.getpid()
    chrome_pid = self_pid + 1
    make_proc(proc, self_pid, 1, "python", ["python"])
    make_proc(
        proc,
        chrome_pid,
        self_pid,
        "chrome",
        ["/opt/chrome/chrome", "--proxy-server=socks5://user:pass@127.0.0.1:1"],
    )
    snap = SystemStatus(proc, tmp_path / "cg").snapshot([], 1, None)
    assert any(row["pid"] == chrome_pid for row in snap["processes"])
    for row in snap["processes"]:
        assert "pass" not in row["cmd"]
        assert "proxy-server" not in row["cmd"]


def test_working_set_excludes_inactive_file_cache(tmp_path: Path) -> None:
    proc = tmp_path / "proc"
    cg = tmp_path / "cg"
    _write_host(proc)
    make_proc(proc, os.getpid(), 1, "python", ["python"])
    _write_cgroup(cg, limit="max")
    (cg / "memory.stat").write_text("anon 100\nfile 3000\nactive_file 96\ninactive_file 2904\n")
    status = SystemStatus(proc, cg)
    container = status.snapshot([], 4, None)["container"]
    assert container["current"] == 4096
    assert container["working_set"] == 4096 - 2904
    assert status.file_cache_bytes() == 3000
    assert SystemStatus(proc, tmp_path / "none").file_cache_bytes() is None
