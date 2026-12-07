// Package captcha ports the hCaptcha half of the Python service: captcha_solver.py (board reading
// and actuation with native locators), mcp_captcha.py (browser command queue and bridge),
// captcha_agent.py (OpenAI / Anthropic Vision API solver loop) and solver_settings.py.
package captcha

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// ErrCommandTimeout is BrowserCommandQueue.call's TimeoutError.
var ErrCommandTimeout = errors.New("Browser thread did not respond in time")

type slot struct {
	fn    func() (any, error)
	done  chan struct{}
	value any
	err   error
}

// CommandQueue runs callables on the session goroutine that owns the page and hands results back
// (BrowserCommandQueue). The Python sync API is bound to one thread; playwright-go is not, but
// keeping the hand-off keeps the session's view of the page consistent and the timeouts identical.
type CommandQueue struct {
	q chan *slot
}

// NewCommandQueue returns an empty queue.
func NewCommandQueue() *CommandQueue {
	return &CommandQueue{q: make(chan *slot, 256)}
}

// Call queues fn for the browser goroutine and waits up to timeout for its result.
func (c *CommandQueue) Call(fn func() (any, error), timeout time.Duration) (any, error) {
	s := &slot{fn: fn, done: make(chan struct{})}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case c.q <- s:
	case <-timer.C:
		return nil, ErrCommandTimeout
	}
	select {
	case <-s.done:
		return s.value, s.err
	case <-timer.C:
		return nil, ErrCommandTimeout
	}
}

func runSlot(s *slot) {
	defer close(s.done)
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				s.err = e
			} else {
				s.err = fmt.Errorf("%v", r)
			}
		}
	}()
	s.value, s.err = s.fn()
}

// Serve runs queued callables on the calling (browser) goroutine and returns how many ran. It
// waits at most idle for the first callable, then drains what is already queued.
func (c *CommandQueue) Serve(idle time.Duration) int {
	var s *slot
	if idle <= 0 {
		select {
		case s = <-c.q:
		default:
			return 0
		}
	} else {
		t := time.NewTimer(idle)
		select {
		case s = <-c.q:
			t.Stop()
		case <-t.C:
			return 0
		}
	}
	ran := 0
	for {
		runSlot(s)
		ran++
		select {
		case s = <-c.q:
		default:
			return ran
		}
	}
}

// Event is a resettable threading.Event.
type Event struct {
	mu  sync.Mutex
	set bool
}

func (e *Event) Set()   { e.mu.Lock(); e.set = true; e.mu.Unlock() }
func (e *Event) Clear() { e.mu.Lock(); e.set = false; e.mu.Unlock() }
func (e *Event) IsSet() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.set
}

// Bridge is the state shared between the browser goroutine and the Vision API solver
// (CaptchaBridge).
type Bridge struct {
	commands *CommandQueue

	mu         sync.Mutex
	page       dom.Page
	attempt    int
	lastSubmit map[string]any
	log        []string

	Solved    Event
	Failed    Event
	Cancelled Event // set when the session stops or pauses mid-solve
}

// NewBridge returns an unbound bridge.
func NewBridge() *Bridge { return &Bridge{commands: NewCommandQueue()} }

// Commands returns the browser command queue.
func (b *Bridge) Commands() *CommandQueue { return b.commands }

// Bind points the bridge at page and resets the per-solve state.
func (b *Bridge) Bind(page dom.Page) {
	b.mu.Lock()
	b.page = page
	b.attempt = 0
	b.lastSubmit = map[string]any{}
	b.log = nil
	b.mu.Unlock()
	b.Solved.Clear()
	b.Failed.Clear()
	b.Cancelled.Clear()
}

// Cancel tells the solver goroutine to give up before its next Vision API call.
func (b *Bridge) Cancel() { b.Cancelled.Set() }

// Page returns the bound page.
func (b *Bridge) Page() dom.Page {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.page
}

func (b *Bridge) setAttempt(n int) {
	b.mu.Lock()
	b.attempt = n
	b.mu.Unlock()
}

// Attempt returns the current solver round.
func (b *Bridge) Attempt() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.attempt
}

func (b *Bridge) setLastSubmit(m map[string]any) {
	b.mu.Lock()
	b.lastSubmit = m
	b.mu.Unlock()
}

// LastSubmit returns the last submit result.
func (b *Bridge) LastSubmit() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastSubmit
}

// Note records a solver message (last 40 kept) and logs it when logIt is true.
func (b *Bridge) Note(message string, logIt bool) {
	b.mu.Lock()
	b.log = append(b.log, message)
	if len(b.log) > 40 {
		b.log = b.log[len(b.log)-40:]
	}
	b.mu.Unlock()
	if logIt {
		slog.Default().With("logger", "backend.captcha_bridge").Info(message)
	}
}

// Log returns a copy of the recent solver messages.
func (b *Bridge) Log() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.log...)
}
