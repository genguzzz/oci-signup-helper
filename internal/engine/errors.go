// Package engine is backend/engine.py (TaskEngine), run_history.py and stage_state.py.
package engine

// ConflictError is HTTP 409.
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

// ValidationError is HTTP 400.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// NotFoundError is HTTP 404 (the server sends the bare message, like exc.args[0]).
type NotFoundError struct{ Msg string }

func (e *NotFoundError) Error() string { return e.Msg }

// RuntimeError mirrors Python RuntimeError, which the server maps to HTTP 502.
type RuntimeError struct{ Msg string }

func (e *RuntimeError) Error() string { return e.Msg }

// IsRuntimeError lets other packages mark their errors as RuntimeError-like (HTTP 502).
type IsRuntimeError interface{ RuntimeError() }

func (e *RuntimeError) RuntimeError() {}
