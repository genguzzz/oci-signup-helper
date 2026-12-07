package sysinfo

// Drop page cache for files the panel has finished with (backend/cache_trim.py).
//
// The entrypoint keeps the previous binaries next to the current one, and a browser session
// reads several hundred MB of Chromium. The kernel keeps all of it as page cache charged to the
// container, which makes the container look bigger than the processes in it. The cache is
// reclaimable, but it crowds the memory figures and the host.
//
// posix_fadvise(DONTNEED) only drops clean, unmapped pages: code that is mapped (the running
// binary, loaded .so files, a live Chromium) stays, dirty pages are written back first, and
// nothing on disk changes. A dropped file is simply read from disk again the next time it is needed.

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func trimLogger() *slog.Logger { return slog.Default().With("logger", "backend.cache_trim") }

const (
	IdleTrimDelay = 30 * time.Second
	MaxFiles      = 50_000
)

// DefaultRoots is default_roots(data_dir): the data dir (binaries, Chromium, screenshots).
// Python also adds the PyInstaller unpack dir when frozen; a Go binary unpacks nothing.
func DefaultRoots(dataDir string) []string { return []string{dataDir} }

func iterFiles(root string) []string {
	var out []string
	stack := []string{root}
	for len(stack) > 0 && len(out) < MaxFiles {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := os.ReadDir(current)
		if err != nil {
			continue
		}
		for _, e := range entries {
			p := filepath.Join(current, e.Name())
			switch t := e.Type(); {
			case t.IsDir():
				stack = append(stack, p)
			case t.IsRegular():
				out = append(out, p)
			}
		}
	}
	return out
}

// fadviseDontNeed is os.posix_fadvise(fd, 0, 0, POSIX_FADV_DONTNEED); nil when unsupported.
// A package variable so tests can observe calls.
var fadviseDontNeed = platformFadvise

// DropFileCache advises the kernel to drop cached pages of every regular file under roots.
// Returns {"files", "bytes", "supported"}.
func DropFileCache(roots []string) map[string]int64 {
	if fadviseDontNeed == nil {
		return map[string]int64{"files": 0, "bytes": 0, "supported": 0}
	}
	var files, size int64
	for _, root := range roots {
		for _, path := range iterFiles(root) {
			f, err := openNoFollow(path)
			if err != nil {
				continue
			}
			st, err := f.Stat()
			if err == nil && st.Mode().IsRegular() {
				if fadviseDontNeed(int(f.Fd())) == nil {
					files++
					size += st.Size()
				}
			}
			f.Close()
		}
	}
	return map[string]int64{"files": files, "bytes": size, "supported": 1}
}

// CacheTrimmer runs DropFileCache on demand, at startup, and once sessions go idle.
type CacheTrimmer struct {
	Roots  []string
	IsIdle func() bool
	// Delay is the idle delay (default IdleTrimDelay); Trim the trim function (default DropFileCache).
	// Set them before the first use.
	Delay time.Duration
	Trim  func([]string) map[string]int64

	mu    sync.Mutex
	timer *time.Timer
	last  map[string]any
}

// NewCacheTrimmer is CacheTrimmer(roots, is_idle).
func NewCacheTrimmer(roots []string, isIdle func() bool) *CacheTrimmer {
	return &CacheTrimmer{Roots: roots, IsIdle: isIdle, Delay: IdleTrimDelay, Trim: DropFileCache, last: map[string]any{}}
}

// Last is a copy of the `last` attribute ({} before the first trim, else files/bytes/seconds/at).
func (c *CacheTrimmer) Last() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]any, len(c.last))
	for k, v := range c.last {
		out[k] = v
	}
	return out
}

func roundTo(x float64, digits int) float64 {
	v, err := parseFloat(fmt.Sprintf("%.*f", digits, x))
	if err != nil {
		return math.Round(x)
	}
	return v
}

// TrimNow is trim_now(reason).
func (c *CacheTrimmer) TrimNow(reason string) map[string]any {
	c.mu.Lock()
	started := time.Now()
	res := c.Trim(c.Roots)
	c.last = map[string]any{
		"files":   res["files"],
		"bytes":   res["bytes"],
		"seconds": roundTo(time.Since(started).Seconds(), 2),
		"at":      float64(time.Now().UnixNano()) / 1e9,
	}
	files, bytes := res["files"], res["bytes"]
	out := make(map[string]any, len(c.last))
	for k, v := range c.last {
		out[k] = v
	}
	c.mu.Unlock()
	trimLogger().Info(fmt.Sprintf("page cache trim (%s): %d files, %.0f MB scanned", reason, files, float64(bytes)/1048576))
	return out
}

// ScheduleWhenIdle trims Delay from now if no session is active then; repeated calls coalesce.
func (c *CacheTrimmer) ScheduleWhenIdle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		return
	}
	c.timer = time.AfterFunc(c.Delay, c.idleFire)
}

// StartBackground trims once right after startup, off the main goroutine.
func (c *CacheTrimmer) StartBackground() { go c.safeTrim("startup") }

func (c *CacheTrimmer) idleFire() {
	c.mu.Lock()
	c.timer = nil
	c.mu.Unlock()
	if c.IsIdle() {
		c.safeTrim("idle")
	}
}

func (c *CacheTrimmer) safeTrim(reason string) {
	defer func() {
		if r := recover(); r != nil { // housekeeping must never take the panel down
			trimLogger().Error(fmt.Sprintf("page cache trim failed: %v", r))
		}
	}()
	c.TrimNow(reason)
}

// Cancel stops a pending idle trim.
func (c *CacheTrimmer) Cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}
