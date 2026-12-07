"""Human-like mouse, keyboard, and timing helpers using native Playwright/Patchright APIs.

Strictly zero JS evaluation (no browser-side script evaluation or init scripts): all actions
are dispatched through native ``page.mouse``, ``page.keyboard``, and ``Locator`` APIs.

Every helper degrades gracefully when driven against lightweight unit-test mocks that
do not implement ``bounding_box()`` or low-level ``mouse.move()``/``mouse.down()``.
"""

from __future__ import annotations

import math
import random
import sys
import time
from collections import OrderedDict
from typing import Any, Callable

# Lightweight bounded cursor position cache keyed by id(page) so browser_engine
# and captcha_solver share a continuous cursor trail without mutating Page objects.
_CURSOR_POS: OrderedDict[int, tuple[float, float]] = OrderedDict()
_MAX_TRACKED_PAGES = 64

_SHIFT_CHARS = set('~!@#$%^&*()_+{}|:"<>?')


def jitter_ms(base_ms: int, *, ratio: float = 0.22, floor_ms: int = 10) -> int:
    """Return a naturally jittered millisecond duration around ``base_ms``."""
    if base_ms <= 0:
        return 0
    spread = max(1.0, base_ms * max(0.0, min(0.8, ratio)))
    val = random.triangular(base_ms - spread, base_ms + spread, base_ms)  # noqa: S311
    return max(floor_ms, int(round(val)))


def pick_box_point(box: dict[str, float]) -> tuple[float, float, float, float]:
    """Choose a human-like click point inside a locator's bounding box.

    Uses a clipped Gaussian centered around the box middle (clamped to the inner
    22%..78% region) so clicks avoid both robotic exact-center hits and risky edges.
    Returns ``(abs_x, abs_y, rel_x, rel_y)``.
    """
    w = max(1.0, float(box.get("width", 0.0)))
    h = max(1.0, float(box.get("height", 0.0)))
    rx_frac = max(0.22, min(0.78, random.gauss(0.5, 0.13)))  # noqa: S311
    ry_frac = max(0.22, min(0.78, random.gauss(0.5, 0.13)))  # noqa: S311
    rel_x = round(w * rx_frac, 2)
    rel_y = round(h * ry_frac, 2)
    abs_x = round(float(box.get("x", 0.0)) + rel_x, 2)
    abs_y = round(float(box.get("y", 0.0)) + rel_y, 2)
    return abs_x, abs_y, rel_x, rel_y


def _min_jerk(t: float) -> float:
    """Minimum-jerk ease-in-out timing curve (smooth acceleration & deceleration)."""
    return t * t * t * (10.0 + t * (-15.0 + 6.0 * t))


def bezier_path(
    start: tuple[float, float],
    end: tuple[float, float],
    *,
    steps: int | None = None,
) -> list[tuple[float, float]]:
    """Generate a smooth human-like cubic Bézier cursor trajectory from ``start`` to ``end``."""
    x0, y0 = float(start[0]), float(start[1])
    x3, y3 = float(end[0]), float(end[1])
    dx = x3 - x0
    dy = y3 - y0
    dist = math.hypot(dx, dy)
    if dist < 2.0:
        return [(round(x3, 1), round(y3, 1))]

    if steps is None:
        # Fitts-like step count: ~10 steps for short hops, up to ~28 for cross-screen moves
        steps = max(8, min(28, int(round(7 + math.sqrt(dist) * 0.75))))
    steps = max(2, int(steps))

    # Unit perpendicular vector for slight natural arc
    px, py = -dy / dist, dx / dist
    arc_sign = random.choice((-1.0, 1.0))  # noqa: S311
    arc_mag = min(90.0, dist * random.uniform(0.08, 0.24)) * arc_sign  # noqa: S311

    t1 = random.uniform(0.22, 0.42)  # noqa: S311
    t2 = random.uniform(0.58, 0.80)  # noqa: S311
    c1x = x0 + dx * t1 + px * arc_mag * random.uniform(0.6, 1.15)  # noqa: S311
    c1y = y0 + dy * t1 + py * arc_mag * random.uniform(0.6, 1.15)  # noqa: S311
    c2x = x0 + dx * t2 + px * arc_mag * random.uniform(0.25, 0.85)  # noqa: S311
    c2y = y0 + dy * t2 + py * arc_mag * random.uniform(0.25, 0.85)  # noqa: S311

    # On longer moves occasionally add a subtle overshoot + micro-correction
    overshoot = dist > 180.0 and random.random() < 0.35  # noqa: S311
    target_x, target_y = x3, y3
    if overshoot:
        ov_px = random.uniform(3.0, 9.0)  # noqa: S311
        target_x = x3 + (dx / dist) * ov_px + random.uniform(-2.0, 2.0)  # noqa: S311
        target_y = y3 + (dy / dist) * ov_px + random.uniform(-2.0, 2.0)  # noqa: S311

    pts: list[tuple[float, float]] = []
    for i in range(1, steps + 1):
        u = _min_jerk(i / steps)
        inv = 1.0 - u
        bx = (
            inv * inv * inv * x0
            + 3.0 * inv * inv * u * c1x
            + 3.0 * inv * u * u * c2x
            + u * u * u * target_x
        )
        by = (
            inv * inv * inv * y0
            + 3.0 * inv * inv * u * c1y
            + 3.0 * inv * u * u * c2y
            + u * u * u * target_y
        )
        # Subtle mid-flight hand tremor, tapering to 0 at endpoints
        if i < steps:
            tremor = math.sin(math.pi * (i / steps)) * 1.1
            bx += random.uniform(-tremor, tremor)  # noqa: S311
            by += random.uniform(-tremor, tremor)  # noqa: S311
        pts.append((round(bx, 1), round(by, 1)))

    if overshoot:
        # 2-step micro-correction back onto the intended target
        mid_x = (target_x + x3) / 2.0 + random.uniform(-0.8, 0.8)  # noqa: S311
        mid_y = (target_y + y3) / 2.0 + random.uniform(-0.8, 0.8)  # noqa: S311
        pts.append((round(mid_x, 1), round(mid_y, 1)))
        pts.append((round(x3, 1), round(y3, 1)))
    else:
        pts[-1] = (round(x3, 1), round(y3, 1))
    return pts


def _get_cursor(page: Any) -> tuple[float, float]:
    key = id(page)
    pos = _CURSOR_POS.get(key)
    if pos is not None:
        _CURSOR_POS.move_to_end(key)
        return pos
    # Natural initial cursor position inside typical desktop viewport (never (0, 0))
    init = (round(random.uniform(220.0, 860.0), 1), round(random.uniform(140.0, 520.0), 1))  # noqa: S311
    _set_cursor(page, init)
    return init


def _set_cursor(page: Any, pos: tuple[float, float]) -> None:
    key = id(page)
    _CURSOR_POS[key] = pos
    _CURSOR_POS.move_to_end(key)
    while len(_CURSOR_POS) > _MAX_TRACKED_PAGES:
        _CURSOR_POS.popitem(last=False)


def _supports_mouse_move(page: Any) -> bool:
    mouse = getattr(page, "mouse", None)
    return bool(mouse is not None and callable(getattr(mouse, "move", None)))


def _supports_mouse_buttons(page: Any) -> bool:
    mouse = getattr(page, "mouse", None)
    return bool(
        mouse is not None
        and callable(getattr(mouse, "down", None))
        and callable(getattr(mouse, "up", None))
    )


def keystroke_delays_ms(value: str, *, base_delay_ms: int = 75, mode: str = "text") -> list[int]:
    """Compute realistic per-character inter-keystroke delays (ms) with natural variance."""
    if not value:
        return []
    base = max(25.0, float(base_delay_ms))
    delays: list[int] = []
    for idx, ch in enumerate(value):
        # Log-normal-like spread around base typing speed
        factor = random.lognormvariate(0.0, 0.28)  # noqa: S311
        factor = max(0.55, min(2.1, factor))
        ms = base * factor

        if ch.isupper() or ch in _SHIFT_CHARS:
            ms += random.uniform(18.0, 68.0)  # noqa: S311
        elif ch in (" ", "@", ".", "-", "_"):
            ms += random.uniform(28.0, 95.0)  # noqa: S311

        # Group-reading pauses when typing card numbers or phone numbers
        if mode == "card" and idx > 0 and idx % 4 == 0:
            ms += random.uniform(160.0, 390.0)  # noqa: S311
        elif mode == "phone" and idx > 0 and idx in (3, 6):
            ms += random.uniform(90.0, 210.0)  # noqa: S311
        elif mode == "complex" and (ch.isdigit() or ch in _SHIFT_CHARS):
            ms += random.uniform(22.0, 75.0)  # noqa: S311

        # Occasional small natural hesitation (~5%)
        if idx > 0 and random.random() < 0.05:  # noqa: S311
            ms += random.uniform(70.0, 175.0)  # noqa: S311

        delays.append(max(18, int(round(ms))))
    return delays


class HumanInput:
    """Native Playwright/Patchright human-like mouse, keyboard, and pause driver."""

    def __init__(
        self,
        *,
        wait_scale: float = 1.0,
        sleep_fn: Callable[[float], None] | None = None,
        check_control: Callable[[], None] | None = None,
    ) -> None:
        self.wait_scale = max(0.0, float(wait_scale))
        self._sleep_fn = sleep_fn
        self._check_control = check_control

    def _sleep_ms(self, ms: float) -> None:
        if self._check_control is not None:
            self._check_control()
        scaled_s = (max(0.0, float(ms)) / 1000.0) * self.wait_scale
        if scaled_s < 0.002:
            return
        if self._sleep_fn is not None:
            self._sleep_fn(scaled_s)
        else:
            time.sleep(scaled_s)

    def pause(self, min_ms: int, max_ms: int) -> None:
        """Sleep for a randomized human pause in ``[min_ms, max_ms]``."""
        lo = max(0, int(min_ms))
        hi = max(lo, int(max_ms))
        if hi <= 0:
            return
        self._sleep_ms(random.uniform(lo, hi))  # noqa: S311

    def move_to(self, page: Any, tx: float, ty: float) -> None:
        """Move ``page.mouse`` along a curved human trajectory to ``(tx, ty)``."""
        if not _supports_mouse_move(page):
            return
        start = _get_cursor(page)
        pts = bezier_path(start, (tx, ty))
        n = len(pts)
        for i, (px, py) in enumerate(pts):
            try:
                page.mouse.move(px, py)
            except Exception:
                return
            _set_cursor(page, (px, py))
            # Slower at start/end, faster in middle
            if n > 1 and i < n - 1:
                edge_weight = 1.0 + 0.6 * abs((i / (n - 1)) - 0.5)
                self._sleep_ms(random.uniform(6.0, 16.0) * edge_weight)  # noqa: S311

    def idle_wander(self, page: Any) -> None:
        """Subtle human mouse movement after page load so initial motion looks natural."""
        if not _supports_mouse_move(page):
            return
        cur_x, cur_y = _get_cursor(page)
        tx = max(120.0, min(1120.0, cur_x + random.uniform(-180.0, 180.0)))  # noqa: S311
        ty = max(100.0, min(740.0, cur_y + random.uniform(-120.0, 120.0)))  # noqa: S311
        self.move_to(page, tx, ty)
        self.pause(90, 240)

    def click_point(self, page: Any, x: float, y: float, *, jitter_px: float = 16.0) -> None:
        """Move to near ``(x, y)`` with jitter and click with realistic hold duration."""
        tx = float(x) + random.uniform(-jitter_px, jitter_px)  # noqa: S311
        ty = float(y) + random.uniform(-jitter_px, jitter_px)  # noqa: S311
        mouse = getattr(page, "mouse", None)
        if mouse is None:
            return
        if _supports_mouse_move(page) and _supports_mouse_buttons(page):
            self.move_to(page, tx, ty)
            self.pause(35, 110)
            mouse.down()
            self.pause(45, 115)
            mouse.up()
            _set_cursor(page, (tx, ty))
        elif callable(getattr(mouse, "click", None)):
            mouse.click(tx, ty)

    def click_locator(
        self,
        page: Any,
        loc: Any,
        *,
        timeout: int = 10_000,
        force: bool = False,
        no_wait_after: bool = False,
    ) -> None:
        """Click ``loc`` after moving along a curved path to a non-center interior point."""
        if self._check_control is not None:
            self._check_control()
        try:
            if hasattr(loc, "scroll_into_view_if_needed"):
                loc.scroll_into_view_if_needed(timeout=min(timeout, 4000))
        except Exception:
            pass

        box: dict[str, Any] | None = None
        if hasattr(loc, "bounding_box"):
            try:
                box = loc.bounding_box(timeout=min(timeout, 2500))
            except Exception:
                box = None

        rel_pos: dict[str, float] | None = None
        hold_ms = int(round(random.uniform(45.0, 125.0)))  # noqa: S311
        if (
            box
            and float(box.get("width", 0)) >= 4.0
            and float(box.get("height", 0)) >= 4.0
            and _supports_mouse_move(page)
        ):
            abs_x, abs_y, rel_x, rel_y = pick_box_point(box)
            self.move_to(page, abs_x, abs_y)
            self.pause(35, 115)
            rel_pos = {"x": rel_x, "y": rel_y}

        kwargs: dict[str, Any] = {"timeout": timeout}
        if force:
            kwargs["force"] = True
        if no_wait_after:
            kwargs["no_wait_after"] = True
        if rel_pos is not None:
            kwargs["position"] = rel_pos
            kwargs["delay"] = int(round(hold_ms * min(1.0, self.wait_scale))) if self.wait_scale < 1.0 else hold_ms

        try:
            loc.click(**kwargs)
        except TypeError:
            # Test fakes or older wrappers may not accept position / delay / no_wait_after
            fallback_kw: dict[str, Any] = {"timeout": timeout}
            if force:
                fallback_kw["force"] = True
            loc.click(**fallback_kw)

    def _clear_if_nonempty(self, page: Any, loc: Any) -> None:
        """Clear an input only when it currently contains text, preferring keyboard select-all."""
        existing = ""
        try:
            if hasattr(loc, "input_value"):
                existing = loc.input_value(timeout=1500) or ""
        except Exception:
            existing = ""
        if not existing:
            return

        keyboard = getattr(page, "keyboard", None)
        if keyboard is not None and callable(getattr(keyboard, "press", None)):
            combo = "Meta+a" if sys.platform == "darwin" else "Control+a"
            try:
                keyboard.press(combo)
                self.pause(35, 95)
                keyboard.press("Backspace")
                self.pause(45, 120)
                # Confirm it actually cleared (e.g. test fakes don't wire keyboard.press to values)
                if hasattr(loc, "input_value") and (loc.input_value(timeout=1000) or "") == "":
                    return
            except Exception:
                pass

        if hasattr(loc, "fill"):
            loc.fill("")
            self.pause(30, 80)

    def type_text(
        self,
        page: Any,
        loc: Any | None,
        value: str,
        *,
        base_delay_ms: int = 75,
        mode: str = "text",
        clear_existing: bool = True,
    ) -> None:
        """Type ``value`` with human-like variable inter-keystroke cadence.

        When ``loc`` is provided, clicks it first (via :meth:`click_locator`), clears any
        pre-existing text without calling ``fill("")`` on empty inputs, and types into it.
        When ``loc`` is None, types directly into the currently focused element via ``page.keyboard``.
        """
        if loc is not None:
            self.click_locator(page, loc, timeout=10_000)
            self.pause(60, 170)
            if clear_existing:
                self._clear_if_nonempty(page, loc)

        delays = keystroke_delays_ms(value, base_delay_ms=base_delay_ms, mode=mode)
        keyboard = getattr(page, "keyboard", None)
        use_native_keyboard = bool(
            keyboard is not None
            and callable(getattr(keyboard, "type", None))
            and callable(getattr(keyboard, "down", None))
            and callable(getattr(keyboard, "up", None))
        )

        for idx, (ch, delay_ms) in enumerate(zip(value, delays)):
            if idx > 0:
                self._sleep_ms(delay_ms)
            if use_native_keyboard:
                key_hold = int(round(random.uniform(22.0, 62.0) * min(1.0, self.wait_scale)))  # noqa: S311
                keyboard.type(ch, delay=key_hold)
            elif loc is not None and hasattr(loc, "type"):
                loc.type(ch, delay=0)
            elif keyboard is not None and callable(getattr(keyboard, "type", None)):
                keyboard.type(ch, delay=0)
            else:
                raise RuntimeError("Neither locator.type nor page.keyboard.type is available")


def human_click(
    page: Any,
    loc: Any,
    *,
    timeout: int = 8_000,
    wait_scale: float = 1.0,
) -> None:
    """Convenience one-shot human click for stateless helpers (e.g. captcha_solver)."""
    # Automatically stay fast when driving unit-test mocks without mouse.move
    eff_scale = wait_scale if _supports_mouse_move(page) else 0.0
    HumanInput(wait_scale=eff_scale).click_locator(page, loc, timeout=timeout)
