package browser

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"sync"
)

// The Python driver steers its stage flow with exceptions raised deep inside helpers (the human
// input sleep checks for stop / pause / stage jumps). The port keeps that shape: these control
// signals travel as panics inside this package and are recovered at the stage boundary, so a
// helper never has to thread them through return values. Driver failures are ordinary errors;
// where Python lets an exception escape a stage, the port panics with the error (must) and the
// stage runner treats it like Python's `except Exception`.

// errSessionStopped is _SessionStopped.
type sessionStopped struct{}

func (sessionStopped) Error() string { return "session stopped" }

// stageInterrupted is _StageInterrupted (operator pause).
type stageInterrupted struct{ reason string }

func (e *stageInterrupted) Error() string { return e.reason }

// stage1Retry is _Stage1Retry: a fresh page load can fix it.
type stage1Retry struct{ msg string }

func (e *stage1Retry) Error() string { return e.msg }

// stageBlocked is _StageBlocked: the stage needs a person.
type stageBlocked struct{ reason, hint string }

func (e *stageBlocked) Error() string { return e.reason }

// stageRedirect is _StageRedirect: operator retry / skip mid-stage.
type stageRedirect struct{ action, target string }

func (e *stageRedirect) Error() string { return e.action + ":" + e.target }

func blocked(reason, hint string) *stageBlocked { return &stageBlocked{reason: reason, hint: hint} }

// isControl reports the signals Python re-raises through `except (_SessionStopped,
// _StageInterrupted, _StageRedirect): raise` blocks.
func isControl(v any) bool {
	switch v.(type) {
	case sessionStopped, *stageInterrupted, *stageRedirect: // sessionStopped is only raised by value
		return true
	}
	return false
}

// must panics with err (an exception escaping the current helper).
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// panicErr converts a recovered value into an error.
func panicErr(r any) error {
	if e, ok := r.(error); ok {
		return e
	}
	return fmt.Errorf("%v", r)
}

// try runs fn like a Python `try: ... except Exception as exc:` block whose control signals are
// re-raised: control signals keep propagating; anything else is returned as an error.
func try(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if isControl(r) {
				panic(r)
			}
			err = panicErr(r)
		}
	}()
	fn()
	return nil
}

// tryKeepBlocked is like try but also lets stage blocks through (the Stage 1 loop re-raises
// _StageBlocked).
func tryKeepBlocked(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(*stageBlocked); ok || isControl(r) {
				panic(r)
			}
			err = panicErr(r)
		}
	}()
	fn()
	return nil
}

// goid returns the current goroutine id (for "is this the session's own thread" checks).
func goid() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	b := bytes.TrimPrefix(buf[:n], []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		id, err := strconv.ParseUint(string(b[:i]), 10, 64)
		if err == nil {
			return id
		}
	}
	return 0
}

// flag is threading.Event without waiting.
type flag struct {
	mu  sync.Mutex
	set bool
}

func (f *flag) Set()   { f.mu.Lock(); f.set = true; f.mu.Unlock() }
func (f *flag) Clear() { f.mu.Lock(); f.set = false; f.mu.Unlock() }
func (f *flag) IsSet() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.set
}

var errNotRunning = errors.New("Browser session is not running")
