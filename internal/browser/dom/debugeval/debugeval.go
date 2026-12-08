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

// hitTestScript samples a grid of points inside each element matching sel (up to 8) and reports
// the points where another element is on top, i.e. where a click would land on something else
// (what Playwright's hit-target check rejects). Read-only.
const hitTestScript = `(sel) => {
  const name = (e) => !e ? 'null' : e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') +
    (typeof e.className === 'string' && e.className.trim() ? '.' + e.className.trim().split(/\s+/).slice(0, 2).join('.') : '');
  const out = [];
  for (const e of [...document.querySelectorAll(sel)].slice(0, 8)) {
    const r = e.getBoundingClientRect();
    const res = { element: name(e), box: [r.left, r.top, r.width, r.height].map(Math.round), points: 0, covered: 0, by: {} };
    for (let fx = 0.1; fx < 0.95; fx += 0.1) for (let fy = 0.15; fy < 0.9; fy += 0.175) {
      const x = r.left + r.width * fx, y = r.top + r.height * fy;
      if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue;
      res.points++;
      const h = document.elementFromPoint(x, y);
      if (h !== e && !(h && e.contains(h))) { res.covered++; res.by[name(h)] = (res.by[name(h)] || 0) + 1; }
    }
    out.push(res);
  }
  return { viewport: [innerWidth, innerHeight], scroll_y: Math.round(scrollY), elements: out };
}`

// HitTest reports, for the elements matching selector, which sampled interior points are covered
// by another element (floating labels, fixed widgets, overlays).
func HitTest(target dom.Target, selector string) (any, error) {
	switch t := target.(type) {
	case *dom.PWFrame:
		if t.F != nil {
			return t.F.Evaluate(hitTestScript, selector)
		}
	case *dom.PWPage:
		if t.P != nil {
			return t.P.Evaluate(hitTestScript, selector)
		}
	}
	return nil, errors.New("hittest needs a live Playwright page or frame")
}
