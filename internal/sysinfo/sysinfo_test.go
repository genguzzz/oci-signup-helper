package sysinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type procOpts struct {
	utime, stime, threads int
	start, rssPages       int
	smaps                 [][2]any // ordered (key, KiB)
	environ               map[string]string
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeProc writes one fake /proc/<pid> directory (smaps values are KiB).
func makeProc(t *testing.T, root string, pid, ppid int, comm string, args []string, o procOpts) {
	t.Helper()
	if o.threads == 0 {
		o.threads = 1
	}
	if o.start == 0 {
		o.start = 100
	}
	if o.rssPages == 0 {
		o.rssPages = 10
	}
	base := filepath.Join(root, fmt.Sprint(pid))
	write(t, filepath.Join(base, "stat"), fmt.Sprintf("%d (%s) S %d 0 0 0 0 0 0 0 0 0 %d %d 0 0 20 0 %d 0 %d 0 %d\n",
		pid, comm, ppid, o.utime, o.stime, o.threads, o.start, o.rssPages))
	write(t, filepath.Join(base, "cmdline"), strings.Join(args, "\x00"))
	if o.smaps != nil {
		var b strings.Builder
		for _, kv := range o.smaps {
			fmt.Fprintf(&b, "%s:  %d kB\n", kv[0], kv[1])
		}
		write(t, filepath.Join(base, "smaps_rollup"), b.String())
	}
	if o.environ != nil {
		var parts []string
		for k, v := range o.environ {
			parts = append(parts, k+"="+v)
		}
		write(t, filepath.Join(base, "environ"), strings.Join(parts, "\x00"))
	}
}

func writeHost(t *testing.T, root, initCgroup string) {
	t.Helper()
	if initCgroup == "" {
		initCgroup = "0::/init.scope\n"
	}
	write(t, filepath.Join(root, "stat"), "btime 1700000000\n")
	write(t, filepath.Join(root, "meminfo"), "MemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n")
	write(t, filepath.Join(root, "loadavg"), "0.50 0.40 0.30 1/100 123\n")
	write(t, filepath.Join(root, "self", "cgroup"), "0::/\n")
	write(t, filepath.Join(root, "1", "cgroup"), initCgroup)
}

func writeCgroup(t *testing.T, root, limit string) {
	t.Helper()
	write(t, filepath.Join(root, "memory.current"), "4096\n")
	write(t, filepath.Join(root, "memory.max"), limit+"\n")
	write(t, filepath.Join(root, "memory.peak"), "8192\n")
	write(t, filepath.Join(root, "memory.stat"), "anon 100\nfile 200\nshmem 5\n")
}

func newStatus(t *testing.T, proc, cg string) *SystemStatus {
	s := NewSystemStatus(proc, cg)
	s.dockerenv = filepath.Join(t.TempDir(), "no-dockerenv")
	return s
}

func processes(snap map[string]any) []map[string]any { return snap["processes"].([]map[string]any) }

func findPid(t *testing.T, snap map[string]any, pid int) map[string]any {
	t.Helper()
	for _, r := range processes(snap) {
		if r["pid"] == pid {
			return r
		}
	}
	t.Fatalf("pid %d not listed", pid)
	return nil
}

func TestClassify(t *testing.T) {
	cases := []struct {
		comm, cmdline  string
		isSelf         bool
		selfComm       string
		category, role string
	}{
		{"Xvfb", "Xvfb :201 -screen 0 1280x900x24", false, "", "xvfb", ""},
		{"x11vnc", "x11vnc -display :201 ...", false, "", "vnc", ""},
		{"sing-box", "/usr/local/bin/sing-box run -c x", false, "", "other", "sing-box"},
		{"chrome", "/opt/cloakbrowser/chrome --type=renderer --foo", false, "", "browser", "renderer"},
		{"chrome", "/opt/x/chrome --no-sandbox", false, "", "browser", "main"},
		{"node", "/x/node /x/cli.js run-driver", false, "", "driver", "node"},
		{"python", "python", true, "", "panel", "main"},
		{"python", "python", false, "python", "panel", "launcher"},
		{"tini", "tini -- x", false, "", "other", "init"},
		{"bash", "bash", false, "", "other", "bash"},
	}
	for _, c := range cases {
		cat, role := Classify(c.comm, c.cmdline, c.isSelf, c.selfComm)
		if cat != c.category || role != c.role {
			t.Errorf("Classify(%q, %q) = %s, %s", c.comm, c.cmdline, cat, role)
		}
	}
}

func TestSnapshotTreeMemoryAndSessions(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	writeHost(t, proc, "")
	self := os.Getpid()
	nodePid, chromePid, xvfbPid, unrelatedPid := self+1, self+2, self+3, self+4
	nodePages, xvfbPages := 11, 13
	page := int64(os.Getpagesize())
	makeProc(t, proc, self, 1, "python", []string{"python"}, procOpts{
		smaps: [][2]any{{"Rss", 2048}, {"Pss", 1024}, {"Private_Clean", 100}, {"Private_Dirty", 400}, {"Swap", 0}}})
	makeProc(t, proc, nodePid, self, "node", []string{"/x/node", "/x/cli.js", "run-driver"},
		procOpts{rssPages: nodePages, environ: map[string]string{"DISPLAY": ":200"}})
	makeProc(t, proc, chromePid, nodePid, "chrome", []string{"/opt/chrome/chrome"},
		procOpts{smaps: [][2]any{{"Rss", 4096}, {"Pss", 3000}}, environ: map[string]string{"DISPLAY": ":200.0"}})
	makeProc(t, proc, xvfbPid, self, "Xvfb", []string{"Xvfb", ":200", "-screen", "0", "1280x900x24"}, procOpts{rssPages: xvfbPages})
	makeProc(t, proc, unrelatedPid, 1, "unrelated", []string{"unrelated"}, procOpts{})

	snap := newStatus(t, proc, filepath.Join(tmp, "cg")).Snapshot(
		[]map[string]any{{"task_id": "t1", "status": "running", "display": ":200"}}, 4, nil)

	if snap["supported"] != true {
		t.Fatal("not supported")
	}
	for _, r := range processes(snap) {
		if r["pid"] == unrelatedPid {
			t.Fatal("unrelated process listed")
		}
	}
	totals := snap["totals"].(map[string]any)
	if totals["processes"] != 4 {
		t.Fatalf("totals = %v", totals)
	}
	chrome := findPid(t, snap, chromePid)
	if chrome["display"] != ":200" || chrome["category"] != "browser" || chrome["pss"] != int64(3000*1024) {
		t.Fatalf("chrome = %v", chrome)
	}
	if panel := findPid(t, snap, self); panel["uss"] != int64(500*1024) {
		t.Fatalf("panel = %v", panel)
	}
	var catPss []int64
	for _, c := range snap["categories"].([]map[string]any) {
		catPss = append(catPss, c["pss"].(int64))
	}
	if !sort.SliceIsSorted(catPss, func(i, j int) bool { return catPss[i] > catPss[j] }) {
		t.Fatalf("categories not sorted: %v", catPss)
	}
	matched := map[int]bool{}
	for _, r := range processes(snap) {
		if r["display"] == ":200" {
			matched[r["pid"].(int)] = true
		}
	}
	if !reflect.DeepEqual(matched, map[int]bool{chromePid: true, nodePid: true, xvfbPid: true}) {
		t.Fatalf("matched = %v", matched)
	}
	sessions := snap["sessions"].(map[string]any)
	item := sessions["items"].([]any)[0].(map[string]any)
	if item["processes"] != 3 || item["pss"] != 3000*1024+int64(nodePages)*page+int64(xvfbPages)*page {
		t.Fatalf("item = %v", item)
	}
	if sessions["active"] != 1 || sessions["max"] != 4 || totals["browsers"] != 1 || totals["orphans"] != 0 {
		t.Fatalf("sessions = %v totals = %v", sessions, totals)
	}
	if snap["singbox"] != nil {
		t.Fatalf("singbox = %v", snap["singbox"])
	}
}

func TestContainerModeListsUnrelatedBrowserAsOrphan(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	writeHost(t, proc, "0::/docker/abc\n")
	self := os.Getpid()
	unrelated := self + 1
	makeProc(t, proc, self, 1, "python", []string{"python"}, procOpts{})
	makeProc(t, proc, unrelated, 1, "chrome", []string{"/opt/chrome/chrome"}, procOpts{environ: map[string]string{"DISPLAY": ":205"}})
	snap := newStatus(t, proc, filepath.Join(tmp, "cg")).Snapshot(
		[]map[string]any{{"task_id": "t1", "status": "running", "display": ":200"}}, 4, nil)
	listed := findPid(t, snap, unrelated)
	if listed["category"] != "browser" || listed["display"] != ":205" || snap["totals"].(map[string]any)["orphans"] != 1 {
		t.Fatalf("listed = %v totals = %v", listed, snap["totals"])
	}
}

func TestMemoryWithoutSmapsUsesRssPages(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	writeHost(t, proc, "")
	makeProc(t, proc, os.Getpid(), 1, "python", []string{"python"}, procOpts{rssPages: 42})
	snap := newStatus(t, proc, filepath.Join(tmp, "cg")).Snapshot(nil, 1, nil)
	row := findPid(t, snap, os.Getpid())
	if row["rss"] != 42*int64(os.Getpagesize()) || row["pss"] != row["rss"] {
		t.Fatalf("row = %v", row)
	}
}

func TestCPUPercentNeedsTwoSamples(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	writeHost(t, proc, "")
	pid := os.Getpid()
	baseline := 10
	makeProc(t, proc, pid, 1, "python", []string{"python"}, procOpts{utime: baseline})
	clock := 1_700_000_000.0
	status := newStatus(t, proc, filepath.Join(tmp, "cg"))
	status.now = func() float64 { return clock }

	first := status.Snapshot(nil, 1, nil)
	if len(processes(first)) == 0 {
		t.Fatal("no processes")
	}
	for _, r := range processes(first) {
		if r["cpu_percent"] != nil {
			t.Fatalf("first sample cpu = %v", r["cpu_percent"])
		}
	}
	makeProc(t, proc, pid, 1, "python", []string{"python"}, procOpts{utime: baseline + 2*clkTck})
	clock += 4.0
	second := status.Snapshot(nil, 1, nil)
	if row := findPid(t, second, pid); row["cpu_percent"] != 50.0 {
		t.Fatalf("cpu = %v", row["cpu_percent"])
	}
}

func TestCgroupMemoryAndHost(t *testing.T) {
	tmp := t.TempDir()
	proc, cg := filepath.Join(tmp, "proc"), filepath.Join(tmp, "cg")
	writeHost(t, proc, "")
	makeProc(t, proc, os.Getpid(), 1, "python", []string{"python"}, procOpts{})
	writeCgroup(t, cg, "max")
	status := newStatus(t, proc, cg)

	snap := status.Snapshot(nil, 4, nil)
	container := snap["container"].(map[string]any)
	if container["limit"] != nil || !reflect.DeepEqual(container["stat"], map[string]int64{"anon": 100, "file": 200, "shmem": 5}) {
		t.Fatalf("container = %v", container)
	}
	host := snap["host"].(map[string]any)
	if host["total"] != int64(8000000*1024) || !reflect.DeepEqual(host["load"], []any{0.5, 0.4, 0.3}) {
		t.Fatalf("host = %v", host)
	}
	write(t, filepath.Join(cg, "memory.max"), "2147483648\n")
	if again := status.Snapshot(nil, 4, nil); again["container"].(map[string]any)["limit"] != int64(2147483648) {
		t.Fatalf("limit = %v", again["container"])
	}
	empty := filepath.Join(tmp, "no-cgroup")
	_ = os.Mkdir(empty, 0o755)
	if missing := newStatus(t, proc, empty).Snapshot(nil, 4, nil); missing["container"] != nil {
		t.Fatalf("container = %v", missing["container"])
	}
}

func TestCgroupV1(t *testing.T) {
	tmp := t.TempDir()
	proc, cg := filepath.Join(tmp, "proc"), filepath.Join(tmp, "cg")
	writeHost(t, proc, "")
	makeProc(t, proc, os.Getpid(), 1, "python", []string{"python"}, procOpts{})
	write(t, filepath.Join(cg, "memory", "memory.usage_in_bytes"), "5000\n")
	write(t, filepath.Join(cg, "memory", "memory.limit_in_bytes"), "9223372036854771712\n")
	write(t, filepath.Join(cg, "memory", "memory.stat"), "rss 10\ncache 20\ntotal_inactive_file 1000\n")
	c := newStatus(t, proc, cg).Snapshot(nil, 1, nil)["container"].(map[string]any)
	want := map[string]any{"version": 1, "current": int64(5000), "working_set": int64(4000), "limit": nil, "peak": nil,
		"stat": map[string]int64{"anon": 10, "file": 20, "inactive_file": 1000}}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("container = %v", c)
	}
}

func TestUnsupportedProcRootKeepsSessionRows(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	_ = os.Mkdir(proc, 0o755)
	snap := newStatus(t, proc, filepath.Join(tmp, "cg")).Snapshot(
		[]map[string]any{{"task_id": "t1", "status": "running", "display": ":200"}}, 4, nil)
	items := snap["sessions"].(map[string]any)["items"].([]any)
	if snap["supported"] != false || snap["panel"].(map[string]any)["rss"].(int64) <= 0 || len(items) == 0 ||
		items[0].(map[string]any)["processes"] != 0 {
		t.Fatalf("snap = %v", snap)
	}
}

func TestProcessCmdOmitsProxyCredentials(t *testing.T) {
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	writeHost(t, proc, "")
	self := os.Getpid()
	makeProc(t, proc, self, 1, "python", []string{"python"}, procOpts{})
	makeProc(t, proc, self+1, self, "chrome", []string{"/opt/chrome/chrome", "--proxy-server=socks5://user:pass@127.0.0.1:1"}, procOpts{})
	snap := newStatus(t, proc, filepath.Join(tmp, "cg")).Snapshot(nil, 1, nil)
	findPid(t, snap, self+1)
	for _, r := range processes(snap) {
		cmd := r["cmd"].(string)
		if strings.Contains(cmd, "pass") || strings.Contains(cmd, "proxy-server") {
			t.Fatalf("cmd = %q", cmd)
		}
	}
}

func TestWorkingSetExcludesInactiveFileCache(t *testing.T) {
	tmp := t.TempDir()
	proc, cg := filepath.Join(tmp, "proc"), filepath.Join(tmp, "cg")
	writeHost(t, proc, "")
	makeProc(t, proc, os.Getpid(), 1, "python", []string{"python"}, procOpts{})
	writeCgroup(t, cg, "max")
	write(t, filepath.Join(cg, "memory.stat"), "anon 100\nfile 3000\nactive_file 96\ninactive_file 2904\n")
	status := newStatus(t, proc, cg)
	container := status.Snapshot(nil, 4, nil)["container"].(map[string]any)
	if container["current"] != int64(4096) || container["working_set"] != int64(4096-2904) {
		t.Fatalf("container = %v", container)
	}
	if v, ok := status.FileCacheBytes(); !ok || v != 3000 {
		t.Fatalf("file cache = %v %v", v, ok)
	}
	if _, ok := newStatus(t, proc, filepath.Join(tmp, "none")).FileCacheBytes(); ok {
		t.Fatal("expected no cgroup")
	}
}
