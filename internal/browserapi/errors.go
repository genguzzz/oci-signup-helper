package browserapi

import "errors"

// ErrNoSlot classifies Manager.Start failures that only mean "no browser slot right now": the
// concurrent-session limit is reached, or the task already has a session (Python raised these as
// RuntimeError from BrowserManager.start). Callers test it with errors.Is; the engine maps it to
// a conflict and re-queues scheduled starts, while any other Start error is a real failure.
var ErrNoSlot = errors.New("no browser slot available")

type slotError struct{ msg string }

func (e *slotError) Error() string        { return e.msg }
func (e *slotError) Is(target error) bool { return target == ErrNoSlot }

// NewSlotError returns an error with message msg that matches ErrNoSlot.
func NewSlotError(msg string) error { return &slotError{msg: msg} }
