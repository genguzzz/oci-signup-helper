// Package captcha ports the hCaptcha half of the Python service: captcha_solver.py (board reading
// and actuation with native locators), mcp_captcha.py (browser command queue and bridge),
// captcha_agent.py (OpenAI / Anthropic Vision API solver loop) and solver_settings.py.
package captcha

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// ErrCommandTimeout is BrowserCommandQueue.call's TimeoutError.
var ErrCommandTimeout = errors.New("Browser thread did not respond in time")

// ErrStaleBind is returned for solver work that belongs to an earlier Bind (a solver that outlived
// its session must not act on the next session's page).
var ErrStaleBind = errors.New("captcha bridge was re-bound; dropping stale solver work")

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
	return c.CallCtx(context.Background(), fn, timeout)
}

// CallCtx is Call that also gives up when ctx is done (the solve was cancelled).
func (c *CommandQueue) CallCtx(ctx context.Context, fn func() (any, error), timeout time.Duration) (any, error) {
	s := &slot{fn: fn, done: make(chan struct{})}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case c.q <- s:
	case <-timer.C:
		return nil, ErrCommandTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-s.done:
		return s.value, s.err
	case <-timer.C:
		return nil, ErrCommandTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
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
//
// Every Bind starts a new generation with its own context. A solve captures the generation it
// started under (Binding); its browser commands run only while that generation is current, and
// Cancel or the next Bind cancels its context (aborting an in-flight Vision request).
type Bridge struct {
	commands *CommandQueue

	mu     sync.Mutex
	page   dom.Page
	gen    uint64
	ctx    context.Context
	cancel context.CancelFunc

	Solved    Event
	Cancelled Event // set when the session stops or pauses mid-solve
}

// NewBridge returns an unbound bridge.
func NewBridge() *Bridge {
	ctx, cancel := context.WithCancel(context.Background())
	return &Bridge{commands: NewCommandQueue(), ctx: ctx, cancel: cancel}
}

// Commands returns the browser command queue.
func (b *Bridge) Commands() *CommandQueue { return b.commands }

// Bind points the bridge at page, starts a new generation and resets the per-solve state. Work
// of the previous generation is cancelled.
func (b *Bridge) Bind(page dom.Page) {
	ctx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	if b.cancel != nil {
		b.cancel()
	}
	b.page = page
	b.gen++
	b.ctx, b.cancel = ctx, cancel
	// Cleared under mu so a solver checking (gen, Cancelled) never sees the new generation with
	// the old flags.
	b.Solved.Clear()
	b.Cancelled.Clear()
	b.mu.Unlock()
}

// Cancel tells the solver goroutine to give up: it stops before its next Vision API call and an
// in-flight request or browser command is aborted.
func (b *Bridge) Cancel() {
	b.mu.Lock()
	b.Cancelled.Set()
	if b.cancel != nil {
		b.cancel()
	}
	b.mu.Unlock()
}

// Binding returns the current generation and its context.
func (b *Bridge) Binding() (uint64, context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gen, b.ctx
}

// Stale reports that gen is no longer the live binding, or that it was cancelled.
func (b *Bridge) Stale(gen uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return gen != b.gen || b.Cancelled.IsSet()
}

// CallBound queues fn for the browser goroutine on behalf of generation gen. fn does not run if
// the bridge was re-bound in the meantime, and the wait ends when ctx is cancelled.
func (b *Bridge) CallBound(ctx context.Context, gen uint64, fn func(page dom.Page) (any, error), timeout time.Duration) (any, error) {
	return b.commands.CallCtx(ctx, func() (any, error) {
		b.mu.Lock()
		page, cur := b.page, b.gen
		b.mu.Unlock()
		if cur != gen {
			return nil, ErrStaleBind
		}
		return fn(page)
	}, timeout)
}

// Page returns the bound page.
func (b *Bridge) Page() dom.Page {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.page
}

// Note logs a solver message when logIt is true (the session's event log covers the other case).
func (b *Bridge) Note(message string, logIt bool) {
	if logIt {
		NamedLogger("backend.captcha_bridge").Info(message)
	}
}
