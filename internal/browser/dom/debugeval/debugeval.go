// Package debugeval runs JavaScript in a live page for the operator's opt-in debugger only
// (live debugger action eval_js, enabled with SELFHOST_DEBUG_EVAL=true, loopback-only route).
//
// It is a separate package on purpose: automation code must never evaluate JavaScript, and the
// static check in internal/browser/driver_test.go scans every package under internal/browser and
// internal/captcha for it, excluding only this one.
package debugeval

import (
	"errors"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// Eval evaluates script in the page or frame and returns the JSON-safe result.
func Eval(target dom.Target, script string) (any, error) {
	switch t := target.(type) {
	case *dom.PWFrame:
		if t.F != nil {
			return t.F.Evaluate(script)
		}
	case *dom.PWPage:
		if t.P != nil {
			return t.P.Evaluate(script)
		}
	}
	return nil, errors.New("eval_js needs a live Playwright page or frame")
}
