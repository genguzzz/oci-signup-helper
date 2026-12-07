package server

import (
	"errors"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/cards"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/notify"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
	"github.com/genguzzz/oci-signup-helper/internal/proxypool"
	"github.com/genguzzz/oci-signup-helper/internal/resources"
	"github.com/genguzzz/oci-signup-helper/internal/scheduler"
)

// ErrorMatcher reports whether err belongs to an error class.
type ErrorMatcher func(err error) bool

// ErrorOf matches errors (anywhere in the chain) of concrete type T, e.g. ErrorOf[*cards.CardVaultError]().
func ErrorOf[T error]() ErrorMatcher {
	return func(err error) bool {
		var target T
		return errors.As(err, &target)
	}
}

var (
	errMu sync.RWMutex
	// BAD_REQUEST_ERRORS. Packages not imported here are added with RegisterBadRequestError.
	badRequestErrors = []ErrorMatcher{
		ErrorOf[*privacy.ProhibitedDataError](),
		ErrorOf[*proxypool.PoolError](),
		ErrorOf[*notify.NotifyError](),
		ErrorOf[browserapi.SolverSettingsError](),
		ErrorOf[*engine.ValidationError](),
		ErrorOf[*cards.CardVaultError](),
		ErrorOf[*resources.ResourceError](),
		ErrorOf[*scheduler.ScheduleError](),
	}
	// NOT_FOUND_ERRORS.
	notFoundErrors = []ErrorMatcher{
		ErrorOf[*engine.NotFoundError](),
		ErrorOf[*cards.CardNotFoundError](),
		ErrorOf[*resources.ResourceNotFoundError](),
		ErrorOf[*proxypool.PoolNotFound](),
	}
)

// RegisterBadRequestError adds a class to BAD_REQUEST_ERRORS (HTTP 400, message = str(exc)).
func RegisterBadRequestError(m ErrorMatcher) {
	errMu.Lock()
	defer errMu.Unlock()
	badRequestErrors = append(badRequestErrors, m)
}

// RegisterNotFoundError adds a class to NOT_FOUND_ERRORS (HTTP 404, message = exc.args[0]).
// Go errors must return the bare message from Error() (Python str(KeyError) adds quotes).
func RegisterNotFoundError(m ErrorMatcher) {
	errMu.Lock()
	defer errMu.Unlock()
	notFoundErrors = append(notFoundErrors, m)
}

func matchesAny(err error, list []ErrorMatcher) bool {
	for _, m := range list {
		if m(err) {
			return true
		}
	}
	return false
}

// classifyError is _send_api_error's mapping: (status, message, unexpected).
func classifyError(err error) (int, string, bool) {
	errMu.RLock()
	bad := matchesAny(err, badRequestErrors)
	nf := !bad && matchesAny(err, notFoundErrors)
	errMu.RUnlock()
	switch {
	case bad:
		return 400, err.Error(), false
	case nf:
		msg := err.Error()
		if msg == "" {
			msg = "not found"
		}
		return 404, msg, false
	}
	var conflict *engine.ConflictError
	if errors.As(err, &conflict) {
		return 409, err.Error(), false
	}
	var rt engine.IsRuntimeError
	if errors.As(err, &rt) {
		return 502, err.Error(), false
	}
	return 500, "internal server error", true
}

// validationError is engine.ValidationError (raised by the server itself).
func validationError(msg string) error { return &engine.ValidationError{Msg: msg} }
