// Package sysinfo is backend/sysinfo.py (process, memory and session status for the panel's 系统
// page) and backend/cache_trim.py (page cache trimming).
//
// It reads /proc and the cgroup filesystem directly. Memory per process is PSS from smaps_rollup so
// the many Chromium processes that share pages are not counted several times; RSS and USS are
// reported alongside. Browser processes are tied to a session through their DISPLAY (Xvfb and
// x11vnc through their command line), which matches the display each session owns. On hosts
// without /proc (macOS development) only the panel process is shown.
package sysinfo

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ActiveStatuses is browser_engine.ACTIVE_STATUSES (copied to keep this package independent of
// the browser package).
var ActiveStatuses = []string{"starting", "running", "awaiting_human", "paused"}

// CategoryLabels is CATEGORY_LABELS.
var CategoryLabels = map[string]string{
	"panel":   "控制台进程",
	"browser": "浏览器",
	"driver":  "浏览器驱动",
	"xvfb":    "虚拟显示 Xvfb / Xvnc",
	"vnc":     "远程桌面 x11vnc",
	"singbox": "sing-box",
	"other":   "其他",
}

var (
	BrowserNames   = []string{"chrome", "chromium", "headless_shell", "cloakbrowser"}
	DisplayArgRE   = regexp.MustCompile(`(?:^|\s)(?:-display\s+)?:(\d+)(?:\.\d+)?(?:\s|$)`)
	BrowserTypeRE  = regexp.MustCompile(`--type=([\w-]+)`)
	SmapsKeys      = map[string]string{"Rss": "rss", "Pss": "pss", "Private_Clean": "priv_clean", "Private_Dirty": "priv_dirty", "Swap": "swap"}
	MeminfoKeys    = []string{"MemTotal", "MemAvailable", "MemFree", "Buffers", "Cached", "Shmem", "SwapTotal", "SwapFree"}
	CgroupStatKeys = map[string]bool{"anon": true, "file": true, "kernel": true, "shmem": true, "sock": true,
		"file_mapped": true, "slab": true, "active_file": true, "inactive_file": true}
	V1StatKeys = map[string]string{
		"rss":                 "anon",
		"cache":               "file",
		"shmem":               "shmem",
		"mapped_file":         "file_mapped",
		"total_active_file":   "active_file",
		"total_inactive_file": "inactive_file",
	}
)

const (
	MaxProcessRows = 200
	KiB            = 1024
)

// clkTck is os.sysconf("SC_CLK_TCK").
// TODO(port): Go has no sysconf; USER_HZ is 100 on every Linux ABI this runs on.
const clkTck = 100

// ProcInfo is one process read from /proc.
type ProcInfo struct {
	PID        int
	PPID       int
	Comm       string
	Cmdline    string
	State      string
	Threads    int
	CPUTicks   int64
	StartTicks int64
	Mem        map[string]int64
	Display    string
	Category   string
	Role       string
}

func readText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return decodeReplace(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func pyStrip(s string) string { return strings.TrimFunc(s, pyIsSpace) }

func pyIsSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func pySplit(s string) []string { return strings.FieldsFunc(s, pyIsSpace) }

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// parseKibTable parses "Key:   123 kB" lines into bytes.
func parseKibTable(text string, wanted map[string]string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range splitLines(text) {
		name, rest, _ := strings.Cut(line, ":")
		if key, ok := wanted[name]; ok {
			parts := pySplit(rest)
			if len(parts) > 0 && isDigits(parts[0]) {
				if n, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
					out[key] = n * KiB
				}
			}
		}
	}
	return out
}

func identity(keys []string) map[string]string {
	m := make(map[string]string, len(keys))
	for _, k := range keys {
		m[k] = k
	}
	return m
}

func displayFromEnviron(raw []byte) string {
	for _, item := range strings.Split(string(raw), "\x00") {
		if strings.HasPrefix(item, "DISPLAY=") {
			v := asciiReplace(item[len("DISPLAY="):])
			d, _, _ := strings.Cut(v, ".")
			return d
		}
	}
	return ""
}

func asciiReplace(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x80 {
			b.WriteByte(s[i])
		} else {
			b.WriteRune('�')
		}
	}
	return b.String()
}

// Classify returns (category, role) for a process; selfComm marks the launcher process as panel.
func Classify(comm, cmdline string, isSelf bool, selfComm string) (string, string) {
	if isSelf {
		return "panel", "main"
	}
	if selfComm != "" && comm == selfComm {
		return "panel", "launcher"
	}
	lowComm := strings.ToLower(comm)
	if lowComm == "tini" || lowComm == "dumb-init" {
		return "other", "init"
	}
	first, _, _ := strings.Cut(cmdline, " ")
	first = strings.ToLower(first)
	if lowComm == "xvfb" || strings.HasSuffix(first, "/xvfb") || first == "xvfb" {
		return "xvfb", ""
	}
	if lowComm == "xvnc" || strings.HasSuffix(first, "/xvnc") || first == "xvnc" {
		return "xvfb", "xvnc"
	}
	if lowComm == "x11vnc" || strings.HasSuffix(first, "x11vnc") {
		return "vnc", ""
	}
	if lowComm == "sing-box" || strings.HasSuffix(first, "sing-box") {
		return "singbox", ""
	}
	for _, n := range BrowserNames {
		if strings.Contains(lowComm, n) || strings.Contains(first, n) {
			if m := BrowserTypeRE.FindStringSubmatch(cmdline); m != nil {
				return "browser", m[1]
			}
			return "browser", "main"
		}
	}
	if lowComm == "node" || strings.HasSuffix(first, "/node") {
		return "driver", "node"
	}
	return "other", lowComm
}

// SystemStatus collects a status snapshot; keeps the previous CPU sample for CPU %.
type SystemStatus struct {
	ProcRoot   string
	CgroupRoot string

	mu       sync.Mutex
	prevCPU  map[int]int64
	prevAt   float64
	pageSize int64

	// test hooks
	now       func() float64
	dockerenv string
	shmPath   string
}

// NewSystemStatus is SystemStatus(proc_root, cgroup_root); empty arguments use /proc and /sys/fs/cgroup.
func NewSystemStatus(procRoot, cgroupRoot string) *SystemStatus {
	if procRoot == "" {
		procRoot = "/proc"
	}
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	return &SystemStatus{
		ProcRoot:   procRoot,
		CgroupRoot: cgroupRoot,
		prevCPU:    map[int]int64{},
		pageSize:   int64(os.Getpagesize()),
		now:        func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		dockerenv:  "/.dockerenv",
		shmPath:    "/dev/shm",
	}
}

// Supported is the supported property: whether proc_root looks like a /proc filesystem.
func (s *SystemStatus) Supported() bool {
	return exists(filepath.Join(s.ProcRoot, "self", "stat")) || exists(filepath.Join(s.ProcRoot, strconv.Itoa(os.Getpid()), "stat"))
}

func (s *SystemStatus) readProc(pid int) *ProcInfo {
	base := filepath.Join(s.ProcRoot, strconv.Itoa(pid))
	stat := readText(filepath.Join(base, "stat"))
	if stat == "" || !strings.Contains(stat, ")") {
		return nil
	}
	open := strings.Index(stat, "(")
	closeIdx := strings.LastIndex(stat, ")")
	comm := ""
	if open+1 <= closeIdx {
		comm = stat[open+1 : closeIdx]
	}
	var fields []string
	if closeIdx+2 <= len(stat) {
		fields = pySplit(stat[closeIdx+2:])
	}
	if len(fields) < 22 {
		return nil
	}
	ints := make([]int64, 22)
	for _, i := range []int{1, 11, 12, 17, 19, 21} {
		n, err := strconv.ParseInt(fields[i], 10, 64)
		if err != nil {
			return nil
		}
		ints[i] = n
	}
	var cmdRaw []byte
	if b, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil {
		cmdRaw = b
	}
	cmdline := pyStrip(decodeReplace([]byte(strings.ReplaceAll(string(cmdRaw), "\x00", " "))))
	info := &ProcInfo{PID: pid, PPID: int(ints[1]), Comm: comm, Cmdline: cmdline, State: fields[0],
		Threads: int(ints[17]), CPUTicks: ints[11] + ints[12], StartTicks: ints[19], Category: "other"}
	mem := parseKibTable(readText(filepath.Join(base, "smaps_rollup")), SmapsKeys)
	if _, ok := mem["rss"]; !ok {
		mem = map[string]int64{"rss": ints[21] * s.pageSize}
	}
	mem["uss"] = mem["priv_clean"] + mem["priv_dirty"]
	delete(mem, "priv_clean")
	delete(mem, "priv_dirty")
	if _, ok := mem["pss"]; !ok {
		mem["pss"] = mem["rss"]
	}
	info.Mem = mem
	return info
}

func (s *SystemStatus) allPids() []int {
	entries, err := os.ReadDir(s.ProcRoot)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		if isDigits(e.Name()) {
			if n, err := strconv.Atoi(e.Name()); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

func (s *SystemStatus) inContainer() bool {
	return exists(s.dockerenv) || strings.Contains(readText(filepath.Join(s.ProcRoot, "1", "cgroup")), "docker")
}

func (s *SystemStatus) collectProcesses(selfPid int) []*ProcInfo {
	procs := map[int]*ProcInfo{}
	for _, pid := range s.allPids() {
		if p := s.readProc(pid); p != nil {
			procs[p.PID] = p
		}
	}
	children := map[int][]int{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	keep := map[int]bool{}
	stack := []int{selfPid}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if keep[pid] || procs[pid] == nil {
			continue
		}
		keep[pid] = true
		stack = append(stack, children[pid]...)
	}
	if s.inContainer() {
		// 容器内 /proc 只有本容器进程：一并列出，便于发现脱离父进程的残留浏览器
		for pid := range procs {
			keep[pid] = true
		}
	}
	selfComm := ""
	if p := procs[selfPid]; p != nil {
		selfComm = p.Comm
	}
	pids := make([]int, 0, len(keep))
	for pid := range keep {
		pids = append(pids, pid)
	}
	sort.Ints(pids) // Python iterates a set of small ints, which is ascending in practice
	out := make([]*ProcInfo, 0, len(pids))
	for _, pid := range pids {
		p := procs[pid]
		p.Category, p.Role = Classify(p.Comm, p.Cmdline, pid == selfPid, selfComm)
		switch p.Category {
		case "xvfb", "vnc":
			if m := DisplayArgRE.FindStringSubmatch(p.Cmdline); m != nil {
				p.Display = ":" + m[1]
			} else {
				p.Display = ""
			}
		case "browser", "driver":
			if raw, err := os.ReadFile(filepath.Join(s.ProcRoot, strconv.Itoa(pid), "environ")); err == nil {
				p.Display = displayFromEnviron(raw)
			} else {
				p.Display = ""
			}
		}
		out = append(out, p)
	}
	return out
}

func (s *SystemStatus) bootTime() float64 {
	for _, line := range splitLines(readText(filepath.Join(s.ProcRoot, "stat"))) {
		if strings.HasPrefix(line, "btime ") {
			if f := pySplit(line); len(f) > 1 {
				v, _ := strconv.ParseFloat(f[1], 64)
				return v
			}
		}
	}
	return 0
}

func (s *SystemStatus) hostMemory() map[string]any {
	info := parseKibTable(readText(filepath.Join(s.ProcRoot, "meminfo")), identity(MeminfoKeys))
	load := pySplit(readText(filepath.Join(s.ProcRoot, "loadavg")))
	loads := []any{}
	if len(load) >= 3 {
		for _, x := range load[:3] {
			v, _ := strconv.ParseFloat(x, 64)
			loads = append(loads, v)
		}
	}
	return map[string]any{
		"total":      info["MemTotal"],
		"available":  info["MemAvailable"],
		"free":       info["MemFree"],
		"cached":     info["Cached"] + info["Buffers"],
		"shmem":      info["Shmem"],
		"swap_total": info["SwapTotal"],
		"swap_used":  info["SwapTotal"] - info["SwapFree"],
		"load":       loads,
		"cpus":       runtime.NumCPU(),
	}
}

func (s *SystemStatus) cgroupDir() string {
	for _, line := range splitLines(readText(filepath.Join(s.ProcRoot, "self", "cgroup"))) {
		if strings.HasPrefix(line, "0::") {
			cand := filepath.Join(s.CgroupRoot, strings.TrimLeft(line[3:], "/"))
			if exists(filepath.Join(cand, "memory.current")) {
				return cand
			}
		}
	}
	if exists(filepath.Join(s.CgroupRoot, "memory.current")) {
		return s.CgroupRoot
	}
	return ""
}

func intOrNil(s string) any {
	if isDigits(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	}
	return nil
}

func (s *SystemStatus) containerMemory() map[string]any {
	if cg := s.cgroupDir(); cg != "" {
		current := pyStrip(readText(filepath.Join(cg, "memory.current")))
		limit := pyStrip(readText(filepath.Join(cg, "memory.max")))
		peak := pyStrip(readText(filepath.Join(cg, "memory.peak")))
		stat := map[string]int64{}
		for _, line := range splitLines(readText(filepath.Join(cg, "memory.stat"))) {
			key, val, _ := strings.Cut(line, " ")
			if CgroupStatKeys[key] && isDigits(pyStrip(val)) {
				if n, err := strconv.ParseInt(pyStrip(val), 10, 64); err == nil {
					stat[key] = n
				}
			}
		}
		var used int64
		if v, ok := intOrNil(current).(int64); ok {
			used = v
		}
		return map[string]any{
			"version":     2,
			"current":     used,
			"working_set": max(0, used-stat["inactive_file"]),
			"limit":       intOrNil(limit),
			"peak":        intOrNil(peak),
			"stat":        stat,
		}
	}
	v1 := filepath.Join(s.CgroupRoot, "memory")
	usage := pyStrip(readText(filepath.Join(v1, "memory.usage_in_bytes")))
	used, ok := intOrNil(usage).(int64)
	if !ok {
		return nil
	}
	limitRaw := pyStrip(readText(filepath.Join(v1, "memory.limit_in_bytes")))
	var limit any
	if n, ok := intOrNil(limitRaw).(int64); ok && n < 1<<60 {
		limit = n
	}
	stat := map[string]int64{}
	for _, line := range splitLines(readText(filepath.Join(v1, "memory.stat"))) {
		key, val, _ := strings.Cut(line, " ")
		if mapped, ok := V1StatKeys[key]; ok && isDigits(pyStrip(val)) {
			if n, err := strconv.ParseInt(pyStrip(val), 10, 64); err == nil {
				stat[mapped] = n
			}
		}
	}
	return map[string]any{
		"version":     1,
		"current":     used,
		"working_set": max(0, used-stat["inactive_file"]),
		"limit":       limit,
		"peak":        nil,
		"stat":        stat,
	}
}

// FileCacheBytes is file_cache_bytes(): page cache charged to the container's cgroup;
// ok=false outside a cgroup (Python None) or when the stat has no "file" entry.
func (s *SystemStatus) FileCacheBytes() (int64, bool) {
	mem := s.containerMemory()
	if mem == nil {
		return 0, false
	}
	v, ok := mem["stat"].(map[string]int64)["file"]
	return v, ok
}

// pyRound1 is round(x, 1) (correctly rounded, ties to even like Python).
func pyRound1(x float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 1, 64), 64)
	return v
}

func activeStatus(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, a := range ActiveStatuses {
		if a == s {
			return true
		}
	}
	return false
}

func get(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

// Snapshot builds the full status payload for GET /api/system. singbox may be nil (Python None).
func (s *SystemStatus) Snapshot(sessions []map[string]any, maxSessions int, singbox map[string]any) map[string]any {
	now := s.now()
	selfPid := os.Getpid()
	active := 0
	for _, sess := range sessions {
		if activeStatus(sess["status"]) {
			active++
		}
	}
	panel := map[string]any{
		"pid": selfPid,
		// TODO(port): Python reports sys.version here; the Go port reports the Go runtime version.
		"python": runtime.Version(),
		// TODO(port): threading.active_count(); goroutines are the closest Go equivalent.
		"threads": runtime.NumGoroutine(),
	}
	sessionsOut := map[string]any{"active": active, "max": maxSessions, "items": []any{}}
	var singboxVal any
	if singbox != nil {
		singboxVal = singbox
	}
	base := map[string]any{
		"collected_at": now,
		"supported":    false,
		"panel":        panel,
		"sessions":     sessionsOut,
		"singbox":      singboxVal,
	}
	if !s.Supported() {
		panel["rss"] = maxRSSBytes()
		items := make([]any, 0, len(sessions))
		for _, sess := range sessions {
			items = append(items, sessionRow(sess, nil))
		}
		sessionsOut["items"] = items
		return base
	}
	s.mu.Lock()
	procs := s.collectProcesses(selfPid)
	elapsed := 0.0
	if s.prevAt != 0 {
		elapsed = now - s.prevAt
	}
	cpuNow := make(map[int]int64, len(procs))
	for _, p := range procs {
		cpuNow[p.PID] = p.CPUTicks
	}
	prev := s.prevCPU
	s.prevCPU, s.prevAt = cpuNow, now
	s.mu.Unlock()

	boot := s.bootTime()
	rows := make([]map[string]any, 0, len(procs))
	for _, p := range procs {
		var cpuPct any
		if prevTicks, ok := prev[p.PID]; elapsed > 0 && ok {
			cpuPct = pyRound1(float64(max(0, p.CPUTicks-prevTicks)) / clkTck / elapsed * 100)
		}
		started := 0.0
		if boot != 0 {
			started = boot + float64(p.StartTicks)/clkTck
		}
		var uptime any
		if started != 0 {
			uptime = int64(math.RoundToEven(now - started))
		}
		rows = append(rows, map[string]any{
			"pid":         p.PID,
			"ppid":        p.PPID,
			"name":        p.Comm,
			"category":    p.Category,
			"role":        p.Role,
			"display":     p.Display,
			"state":       p.State,
			"threads":     p.Threads,
			"cpu_percent": cpuPct,
			"uptime":      uptime,
			"rss":         p.Mem["rss"],
			"pss":         p.Mem["pss"],
			"uss":         p.Mem["uss"],
			"swap":        p.Mem["swap"],
			"cmd":         shortCmd(p),
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i]["pss"].(int64) > rows[j]["pss"].(int64) })

	var catOrder []string
	categories := map[string]map[string]any{}
	for _, r := range rows {
		key := r["category"].(string)
		c, ok := categories[key]
		if !ok {
			label, has := CategoryLabels[key]
			if !has {
				label = key
			}
			c = map[string]any{"key": key, "label": label, "count": 0, "rss": int64(0), "pss": int64(0), "uss": int64(0), "cpu_percent": 0.0}
			categories[key] = c
			catOrder = append(catOrder, key)
		}
		c["count"] = c["count"].(int) + 1
		for _, k := range []string{"rss", "pss", "uss"} {
			c[k] = c[k].(int64) + r[k].(int64)
		}
		c["cpu_percent"] = pyRound1(c["cpu_percent"].(float64) + cpuOrZero(r["cpu_percent"]))
	}
	catList := make([]map[string]any, 0, len(catOrder))
	for _, k := range catOrder {
		catList = append(catList, categories[k])
	}
	sort.SliceStable(catList, func(i, j int) bool { return catList[i]["pss"].(int64) > catList[j]["pss"].(int64) })

	for _, r := range rows {
		if r["pid"] == selfPid {
			for _, k := range []string{"rss", "pss", "uss", "cpu_percent", "uptime", "threads"} {
				panel[k] = r[k]
			}
			break
		}
	}
	known := map[string]bool{}
	for _, sess := range sessions {
		known[displayOf(sess)] = true
	}
	var totRSS, totPSS, totUSS int64
	browsers, orphans := 0, 0
	for _, r := range rows {
		totRSS += r["rss"].(int64)
		totPSS += r["pss"].(int64)
		totUSS += r["uss"].(int64)
		cat, disp := r["category"].(string), r["display"].(string)
		if cat == "browser" && r["role"] == "main" {
			browsers++
		}
		if (cat == "browser" || cat == "xvfb" || cat == "vnc") && disp != "" && !known[disp] {
			orphans++
		}
	}
	shown := rows
	if len(shown) > MaxProcessRows {
		shown = shown[:MaxProcessRows]
	}
	base["supported"] = true
	base["host"] = s.hostMemory()
	if cm := s.containerMemory(); cm != nil {
		base["container"] = cm
	} else {
		base["container"] = nil
	}
	if shm := shmUsage(s.shmPath); shm != nil {
		base["shm"] = shm
	} else {
		base["shm"] = nil
	}
	base["totals"] = map[string]any{
		"processes": len(rows),
		"rss":       totRSS,
		"pss":       totPSS,
		"uss":       totUSS,
		"browsers":  browsers,
		"orphans":   orphans,
	}
	base["categories"] = catList
	base["processes"] = shown
	items := make([]any, 0, len(sessions))
	for _, sess := range sessions {
		items = append(items, sessionRow(sess, rows))
	}
	sessionsOut["items"] = items
	return base
}

func cpuOrZero(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

// displayOf is str(sess.get("display") or "").
func displayOf(sess map[string]any) string {
	switch d := sess["display"].(type) {
	case string:
		return d
	case nil:
		return ""
	case bool:
		if d {
			return "True"
		}
		return ""
	case float64:
		if d == 0 {
			return ""
		}
		return strconv.FormatFloat(d, 'g', -1, 64)
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	}
	return true
}

func sessionRow(sess map[string]any, rows []map[string]any) map[string]any {
	disp := displayOf(sess)
	n := 0
	var pss, rss int64
	cpu := 0.0
	for _, r := range rows {
		if disp != "" && r["display"] == disp {
			n++
			pss += r["pss"].(int64)
			rss += r["rss"].(int64)
			cpu += cpuOrZero(r["cpu_percent"])
		}
	}
	return map[string]any{
		"task_id":       get(sess, "task_id", ""),
		"status":        get(sess, "status", ""),
		"current_stage": get(sess, "current_stage", ""),
		"detail":        get(sess, "detail", ""),
		"display":       disp,
		"focused":       truthy(sess["focused"]),
		"updated_at":    get(sess, "updated_at", ""),
		"processes":     n,
		"pss":           pss,
		"rss":           rss,
		"cpu_percent":   pyRound1(cpu),
	}
}

// shortCmd is the command line without arguments that might carry secrets: program name plus a role hint.
func shortCmd(p *ProcInfo) string {
	prog := p.Comm
	if p.Cmdline != "" {
		first, _, _ := strings.Cut(p.Cmdline, " ")
		prog = first[strings.LastIndex(first, "/")+1:]
	}
	if p.Category == "browser" {
		if p.Role != "main" {
			return prog + " --type=" + p.Role
		}
		return prog
	}
	if (p.Category == "xvfb" || p.Category == "vnc") && p.Display != "" {
		return prog + " " + p.Display
	}
	return prog
}

// decodeReplace is bytes.decode("utf-8", "replace").
func decodeReplace(b []byte) string {
	return strings.ToValidUTF8(string(b), "�")
}
