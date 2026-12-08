package browser

// Port of backend/display_pool.py: per-session virtual displays (TigerVNC Xvnc, or Xvfb + x11vnc)
// with guaranteed teardown. Each browser session gets its own X display and VNC endpoint. Nothing
// listens on TCP or on the abstract socket namespace: Xvfb runs with -nolisten tcp -nolisten local,
// and the VNC server's only endpoint is a unix socket in a 0700 runtime directory. Releasing a
// display also ends the browser on it: Chromium exits when its X server goes away.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"golang.org/x/sys/unix"
)

const (
	DisplayBase        = 200
	DisplaySpan        = 64
	SocketWaitSeconds  = 8.0
	TermGraceSeconds   = 3.0
	X11VNCNoFile       = 4096
	XvncFrameRate      = 30
	X11SocketDir       = "/tmp/.X11-unix" // fixed by the X server
	X11LockDir         = "/tmp"
	ScreenWidth        = 1440
	ScreenHeight       = 1000
	defaultScreenSpecF = "%dx%dx24"
)

// X11VNCFlags: XKB keysyms (passwords with @ | ~), no idle nap, short coalescing waits, and no
// window-manager / X-level scroll probing on a bare X server.
var X11VNCFlags = []string{
	"-forever", "-shared", "-nopw", "-quiet", "-noxdamage",
	"-xkb", "-nonap", "-defer", "10", "-wait", "10",
	"-nowf", "-noscr", "-noxrecord",
}

var displayLog = captcha.NamedLogger("backend.display_pool")

// DisplayError is a virtual display that could not be started.
type DisplayError struct{ Msg string }

func (e *DisplayError) Error() string { return e.Msg }

// Display is what a session needs from its display (tests use fakes).
type Display interface {
	Name() string
	VNCSocket() string
	NoteInput()
	LastInputAt() time.Time
}

// DisplayPool is what sessions and the manager need from a pool (tests use fakes).
type DisplayPool interface {
	Acquire(owner string) (Display, error)
	// Release stops owner's display; with expected != nil only if it is still that display.
	Release(owner string, expected Display) bool
	// EnsureVNC returns owner's display, restarting a dead x11vnc, or nil.
	EnsureVNC(owner string) Display
	CloseAll()
}

// proc is a started child process with a wait result.
type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

// noFileFailureLog surfaces the capping shell's failure line; the server's own stderr is dropped.
type noFileFailureLog struct{ name string }

func (w noFileFailureLog) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "cannot lower RLIMIT_NOFILE") {
		displayLog.Warn(fmt.Sprintf("%s: could not cap RLIMIT_NOFILE at %d before exec", w.name, X11VNCNoFile))
	}
	return len(b), nil
}

func startProc(name string, args []string, lowerNoFile bool) (*proc, error) {
	cmd := exec.Command(name, args...)
	if lowerNoFile {
		// x11vnc sizes per-fd tables from RLIMIT_NOFILE at startup, so the cap must be in place
		// before it execs (Go has no pre-exec hook): a shell lowers the limit, then execs it.
		lim := uint64(X11VNCNoFile)
		var cur unix.Rlimit
		if unix.Getrlimit(unix.RLIMIT_NOFILE, &cur) == nil && cur.Max > 0 && cur.Max < lim {
			lim = cur.Max
		}
		script := fmt.Sprintf(`ulimit -n %d || echo "cannot lower RLIMIT_NOFILE" >&2; exec "$0" "$@"`, lim)
		cmd = exec.Command("sh", append([]string{"-c", script, name}, args...)...)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if lowerNoFile {
		cmd.Stderr = noFileFailureLog{name}
	}
	// Setsid: terminate() signals the whole group. Pdeathsig: if this process dies without a
	// teardown, the X/VNC servers go with it instead of holding display numbers as orphans.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *proc) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *proc) wait(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

func terminate(p *proc) {
	if p == nil || !p.alive() {
		return
	}
	pid := p.cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	if p.wait(time.Duration(TermGraceSeconds * float64(time.Second))) {
		return
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		_ = p.cmd.Process.Kill()
	}
	if !p.wait(time.Duration(TermGraceSeconds * float64(time.Second))) {
		displayLog.Error(fmt.Sprintf("process %d did not exit after SIGKILL", pid))
	}
}

func waitForSocket(path string, p *proc, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !p.alive() {
			return false
		}
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// unixSocketPaths returns all unix socket paths visible in this network namespace.
func unixSocketPaths() map[string]bool {
	raw, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return map[string]bool{}
	}
	lines := strings.Split(string(raw), "\n")
	out := map[string]bool{}
	for _, ln := range lines[1:] {
		f := strings.Fields(ln)
		if len(f) >= 8 {
			out[f[len(f)-1]] = true
		}
	}
	return out
}

// VirtualDisplay is one X display with its VNC endpoint.
type VirtualDisplay struct {
	Owner     string
	Number    int
	Socket    string
	xvfb      *proc
	x11vnc    *proc
	CreatedAt time.Time
	mu        sync.Mutex
	inputMu   sync.Mutex
	lastInput time.Time
}

func (d *VirtualDisplay) Name() string      { return ":" + strconv.Itoa(d.Number) }
func (d *VirtualDisplay) VNCSocket() string { return d.Socket }
func (d *VirtualDisplay) NoteInput() {
	d.inputMu.Lock()
	d.lastInput = time.Now()
	d.inputMu.Unlock()
}
func (d *VirtualDisplay) LastInputAt() time.Time {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	return d.lastInput
}

// XDisplayPool allocates one virtual display with its own VNC endpoint per browser session.
type XDisplayPool struct {
	RuntimeDir string
	Screen     string
	Backend    string // "xvnc" or "x11vnc"

	mu       sync.Mutex
	displays map[string]*VirtualDisplay
	reserved map[int]bool
}

var lookPath = exec.LookPath

func have(name string) bool { _, err := lookPath(name); return err == nil }

// NewXDisplayPool returns a pool; backend "" prefers Xvnc when installed.
func NewXDisplayPool(runtimeDir, screen, backend string) *XDisplayPool {
	if screen == "" {
		screen = fmt.Sprintf(defaultScreenSpecF, ScreenWidth, ScreenHeight)
	}
	if backend == "" {
		backend = "x11vnc"
		if have("Xvnc") {
			backend = "xvnc"
		}
	}
	return &XDisplayPool{RuntimeDir: runtimeDir, Screen: screen, Backend: backend,
		displays: map[string]*VirtualDisplay{}, reserved: map[int]bool{}}
}

// DisplayPoolAvailable reports Xvnc, or Xvfb plus x11vnc.
func DisplayPoolAvailable() bool {
	return have("Xvnc") || (have("Xvfb") && have("x11vnc"))
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func (p *XDisplayPool) pickNumber() (int, error) {
	taken := unixSocketPaths()
	for n := DisplayBase; n < DisplayBase+DisplaySpan; n++ {
		if p.reserved[n] {
			continue
		}
		path := fmt.Sprintf("%s/X%d", X11SocketDir, n)
		if taken[path] || taken["@"+path] || exists(path) || exists(fmt.Sprintf("%s/.X%d-lock", X11LockDir, n)) {
			continue
		}
		return n, nil
	}
	return 0, &DisplayError{"no free X display number"}
}

// Acquire starts a display for owner; an existing one for the same owner is released first.
func (p *XDisplayPool) Acquire(owner string) (Display, error) {
	p.Release(owner, nil)
	if err := p.prepareRuntimeDir(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	number, err := p.pickNumber()
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	p.reserved[number] = true
	p.mu.Unlock()
	disp, err := p.start(owner, number)
	if err != nil {
		p.mu.Lock()
		delete(p.reserved, number)
		p.mu.Unlock()
		return nil, err
	}
	p.mu.Lock()
	stale := p.displays[owner]
	p.displays[owner] = disp
	p.mu.Unlock()
	if stale != nil { // an overlapping acquire for the same owner won the earlier slot
		p.teardown(stale)
	}
	displayLog.Info(fmt.Sprintf("display :%d started for %s (%s)", number, short(owner), p.Backend))
	return disp, nil
}

func short(s string) string {
	if len(s) > 6 {
		return s[:6]
	}
	return s
}

// prepareRuntimeDir creates the socket directory 0700 and refuses one owned by someone else or
// that is a symlink.
func (p *XDisplayPool) prepareRuntimeDir() error {
	if err := os.MkdirAll(p.RuntimeDir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(p.RuntimeDir)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || !ok || int(sys.Uid) != os.Getuid() {
		return &DisplayError{fmt.Sprintf("runtime dir %s is not a directory owned by this user", p.RuntimeDir)}
	}
	return os.Chmod(p.RuntimeDir, 0o700)
}

func (p *XDisplayPool) start(owner string, number int) (*VirtualDisplay, error) {
	if p.Backend == "xvnc" {
		return p.startXvnc(owner, number)
	}
	xSocket := fmt.Sprintf("%s/X%d", X11SocketDir, number)
	xvfb, err := startProc("Xvfb", []string{fmt.Sprintf(":%d", number), "-screen", "0", p.Screen,
		"-nolisten", "tcp", "-nolisten", "local", "-ac"}, false)
	if err != nil {
		return nil, err
	}
	if !waitForSocket(xSocket, xvfb, SocketWaitSeconds*time.Second) {
		terminate(xvfb)
		return nil, &DisplayError{fmt.Sprintf("Xvfb :%d did not come up", number)}
	}
	disp := &VirtualDisplay{Owner: owner, Number: number, Socket: filepath.Join(p.RuntimeDir, fmt.Sprintf("vnc-%d.sock", number)),
		xvfb: xvfb, CreatedAt: time.Now()}
	if err := p.startX11vnc(disp); err != nil {
		terminate(xvfb)
		return nil, err
	}
	return disp, nil
}

// XvncCommand returns the Xvnc argv for display number serving VNC on vncSocket only.
func (p *XDisplayPool) XvncCommand(number int, vncSocket string) []string {
	wh, depth := p.Screen, "24"
	if i := strings.LastIndex(p.Screen, "x"); i >= 0 {
		wh, depth = p.Screen[:i], p.Screen[i+1:]
		if depth == "" {
			depth = "24"
		}
	}
	return []string{
		"Xvnc", fmt.Sprintf(":%d", number),
		"-geometry", wh, "-depth", depth,
		"-rfbunixpath", vncSocket, "-rfbunixmode", "0600", "-rfbport", "-1",
		"-SecurityTypes", "None", "-AlwaysShared",
		"-nolisten", "tcp", "-nolisten", "local", "-ac",
		"-FrameRate", strconv.Itoa(XvncFrameRate), "-CompareFB", "2", "-AcceptSetDesktopSize=0",
	}
}

func (p *XDisplayPool) startXvnc(owner string, number int) (*VirtualDisplay, error) {
	xSocket := fmt.Sprintf("%s/X%d", X11SocketDir, number)
	vncSocket := filepath.Join(p.RuntimeDir, fmt.Sprintf("vnc-%d.sock", number))
	_ = os.Remove(vncSocket)
	argv := p.XvncCommand(number, vncSocket)
	pr, err := startProc(argv[0], argv[1:], false)
	if err != nil {
		return nil, err
	}
	wait := SocketWaitSeconds * time.Second
	if !waitForSocket(xSocket, pr, wait) || !waitForSocket(vncSocket, pr, wait) {
		terminate(pr)
		return nil, &DisplayError{fmt.Sprintf("Xvnc :%d did not come up", number)}
	}
	return &VirtualDisplay{Owner: owner, Number: number, Socket: vncSocket, xvfb: pr, CreatedAt: time.Now()}, nil
}

func (p *XDisplayPool) startX11vnc(d *VirtualDisplay) error {
	_ = os.Remove(d.Socket)
	args := append([]string{"-display", d.Name(), "-rfbport", "0", "-noipv6", "-rfbportv6", "-1",
		"-unixsock", d.Socket}, X11VNCFlags...)
	pr, err := startProc("x11vnc", args, true)
	if err != nil {
		return err
	}
	if !waitForSocket(d.Socket, pr, SocketWaitSeconds*time.Second) {
		terminate(pr)
		return &DisplayError{fmt.Sprintf("x11vnc for %s did not come up", d.Name())}
	}
	d.x11vnc = pr
	return nil
}

// Release stops owner's display. With expected, only if it is still that exact display.
func (p *XDisplayPool) Release(owner string, expected Display) bool {
	p.mu.Lock()
	disp := p.displays[owner]
	if disp == nil || (expected != nil && Display(disp) != expected) {
		p.mu.Unlock()
		return false
	}
	delete(p.displays, owner)
	p.mu.Unlock()
	p.teardown(disp)
	return true
}

func (p *XDisplayPool) teardown(d *VirtualDisplay) {
	d.mu.Lock() // EnsureVNC swaps x11vnc under d.mu
	vnc := d.x11vnc
	d.mu.Unlock()
	terminate(vnc)
	terminate(d.xvfb)
	_ = os.Remove(d.Socket)
	for _, leftover := range []string{fmt.Sprintf("%s/X%d", X11SocketDir, d.Number), fmt.Sprintf("%s/.X%d-lock", X11LockDir, d.Number)} {
		_ = os.Remove(leftover)
	}
	p.mu.Lock()
	delete(p.reserved, d.Number)
	p.mu.Unlock()
	displayLog.Info(fmt.Sprintf("display %s released (owner %s)", d.Name(), short(d.Owner)))
}

// CloseAll releases every display.
func (p *XDisplayPool) CloseAll() {
	p.mu.Lock()
	owners := make([]string, 0, len(p.displays))
	for o := range p.displays {
		owners = append(owners, o)
	}
	p.mu.Unlock()
	for _, o := range owners {
		p.Release(o, nil)
	}
}

// Get returns owner's display or nil.
func (p *XDisplayPool) Get(owner string) *VirtualDisplay {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.displays[owner]
}

// Owners returns the owners with a live display.
func (p *XDisplayPool) Owners() map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]bool{}
	for o := range p.displays {
		out[o] = true
	}
	return out
}

// EnsureVNC returns owner's display, restarting its x11vnc first if it has died.
func (p *XDisplayPool) EnsureVNC(owner string) Display {
	d := p.Get(owner)
	if d == nil || (d.xvfb != nil && !d.xvfb.alive()) {
		return nil
	}
	if p.Backend == "xvnc" {
		// Xvnc serves VNC itself: an alive X server means a live endpoint.
		if exists(d.Socket) {
			return d
		}
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.x11vnc == nil || !d.x11vnc.alive() || !exists(d.Socket) {
		terminate(d.x11vnc)
		if err := p.startX11vnc(d); err != nil {
			displayLog.Warn(fmt.Sprintf("x11vnc for %s restart failed: %v", d.Name(), err))
			return nil
		}
		displayLog.Warn(fmt.Sprintf("x11vnc for %s restarted", d.Name()))
	}
	return d
}

// ProbeVNC is true when the unix socket answers with an RFB banner.
func ProbeVNC(path string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("unix", path, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 4)
	n, err := conn.Read(buf)
	return err == nil && n == 4 && string(buf) == "RFB "
}
