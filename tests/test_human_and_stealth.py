"""Tests for CloakBrowser stealth context alignment, proxy timezone sync, and human-like input."""

from __future__ import annotations

from contextlib import contextmanager
from typing import Any

import pytest

from backend import browser_engine as be
from backend import captcha_solver as cs
from backend import cloakbrowser_kernel as cb
from backend.human_input import (
    HumanInput,
    bezier_path,
    jitter_ms,
    keystroke_delays_ms,
    pick_box_point,
)
from tests.test_browser_driver import PNG_1X1, FakePage


def test_bezier_path_smooth_curved_and_reaches_target() -> None:
    pts = bezier_path((100.0, 120.0), (620.0, 480.0))
    assert len(pts) >= 10
    assert pts[-1] == (620.0, 480.0)
    # Path should not be strictly collinear (human arc)
    x0, y0 = 100.0, 120.0
    x1, y1 = 620.0, 480.0
    max_dev = max(
        abs((y1 - y0) * px - (x1 - x0) * py + x1 * y0 - y1 * x0) / (((y1 - y0) ** 2 + (x1 - x0) ** 2) ** 0.5)
        for px, py in pts[:-1]
    )
    assert max_dev > 1.0

    # Tiny distance returns single target point
    assert bezier_path((50.0, 50.0), (50.5, 50.5)) == [(50.5, 50.5)]


def test_pick_box_point_stays_in_inner_region_and_varies() -> None:
    box = {"x": 100.0, "y": 200.0, "width": 200.0, "height": 50.0}
    samples = [pick_box_point(box) for _ in range(40)]
    for ax, ay, rx, ry in samples:
        assert 44.0 <= rx <= 156.0
        assert 11.0 <= ry <= 39.0
        assert abs(ax - (100.0 + rx)) < 0.05
        assert abs(ay - (200.0 + ry)) < 0.05
    # Must not always hit exact dead center
    assert len({(rx, ry) for _, _, rx, ry in samples}) > 10


def test_keystroke_delays_have_natural_variance_and_card_group_pauses() -> None:
    delays = keystroke_delays_ms("Alex.Rivera@example.com", base_delay_ms=75, mode="text")
    assert len(delays) == len("Alex.Rivera@example.com")
    assert len(set(delays)) > 5

    card_delays = keystroke_delays_ms("4111111111111111", base_delay_ms=90, mode="card")
    assert len(card_delays) == 16
    # Group boundaries (indices 4, 8, 12) should average noticeably higher than intra-group digits
    group_avg = sum(card_delays[i] for i in (4, 8, 12)) / 3.0
    inner_avg = sum(card_delays[i] for i in (1, 2, 3, 5, 6, 7)) / 6.0
    assert group_avg > inner_avg + 80.0


def test_jitter_ms_bounds() -> None:
    vals = [jitter_ms(1000, ratio=0.2) for _ in range(50)]
    assert all(800 <= v <= 1200 for v in vals)
    assert len(set(vals)) > 5
    assert jitter_ms(0) == 0


def test_human_click_locator_moves_mouse_along_path_and_clicks_offset() -> None:
    moves: list[tuple[float, float]] = []
    clicks: list[dict[str, Any]] = []

    class _Mouse:
        def move(self, x: float, y: float) -> None:
            moves.append((x, y))

    class _Page:
        mouse = _Mouse()

    class _Loc:
        def scroll_into_view_if_needed(self, timeout: int = 4000) -> None:
            pass

        def bounding_box(self, timeout: int = 2500) -> dict[str, float]:
            return {"x": 300.0, "y": 400.0, "width": 160.0, "height": 40.0}

        def click(self, **kwargs: Any) -> None:
            clicks.append(kwargs)

    human = HumanInput(wait_scale=0.0)
    human.click_locator(_Page(), _Loc(), timeout=5000)

    assert len(moves) >= 5
    assert len(clicks) == 1
    pos = clicks[0]["position"]
    assert 30.0 <= pos["x"] <= 130.0
    assert 8.0 <= pos["y"] <= 32.0
    # Final mouse move lands on the exact click coordinates
    assert abs(moves[-1][0] - (300.0 + pos["x"])) < 0.2
    assert abs(moves[-1][1] - (400.0 + pos["y"])) < 0.2
    assert "delay" in clicks[0]


def test_human_type_text_skips_fill_on_empty_and_clears_nonempty_with_keyboard() -> None:
    events: list[tuple[str, Any]] = []

    class _Keyboard:
        def __init__(self, loc: _Loc) -> None:
            self._loc = loc

        def press(self, key: str) -> None:
            events.append(("press", key))
            if key == "Backspace":
                self._loc.val = ""

        def down(self, key: str) -> None:
            pass

        def up(self, key: str) -> None:
            pass

        def type(self, ch: str, delay: int = 0) -> None:
            events.append(("type", ch, delay))
            self._loc.val += ch

    class _Loc:
        def __init__(self, initial: str = "") -> None:
            self.val = initial

        def scroll_into_view_if_needed(self, timeout: int = 4000) -> None:
            pass

        def click(self, **kwargs: Any) -> None:
            events.append(("click", kwargs))

        def input_value(self, timeout: int = 1500) -> str:
            return self.val

        def fill(self, v: str) -> None:
            events.append(("fill", v))
            self.val = v

    # Empty field: no fill("") and no Backspace
    loc_empty = _Loc("")
    page_empty = type("P", (), {"keyboard": _Keyboard(loc_empty), "mouse": None})()
    HumanInput(wait_scale=0.0).type_text(page_empty, loc_empty, "hi", base_delay_ms=60)
    assert loc_empty.val == "hi"
    assert not any(e[0] == "fill" for e in events)
    assert not any(e[0] == "press" for e in events)

    # Non-empty field: clears via keyboard select-all + Backspace, no fill("")
    events.clear()
    loc_dirty = _Loc("old")
    page_dirty = type("P", (), {"keyboard": _Keyboard(loc_dirty), "mouse": None})()
    HumanInput(wait_scale=0.0).type_text(page_dirty, loc_dirty, "new", base_delay_ms=60)
    assert loc_dirty.val == "new"
    assert ("press", "Backspace") in events
    assert not any(e[0] == "fill" for e in events)


def test_cloakbrowser_launch_options_webrtc_and_platform_override(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("SELFHOST_FINGERPRINT_PLATFORM", "linux")
    args, ignore, seed = cb.cloakbrowser_launch_options(seed=12345)
    assert seed == 12345
    assert "--fingerprint=12345" in args
    assert "--fingerprint-platform=linux" in args
    assert "--webrtc-ip-handling-policy=disable_non_proxied_udp" in args
    assert "--force-webrtc-ip-handling-policy" in args
    assert "--enable-automation" in ignore


def test_browser_context_omits_hardcoded_ua_uses_no_viewport_when_headed(monkeypatch: pytest.MonkeyPatch) -> None:
    captured_launch: dict[str, Any] = {}
    captured_ctx: dict[str, Any] = {}
    page = FakePage()

    class _FakeContext:
        def new_page(self) -> FakePage:
            return page

    class _FakeBrowser:
        def new_context(self, **kwargs: Any) -> _FakeContext:
            captured_ctx.update(kwargs)
            return _FakeContext()

        def close(self) -> None:
            pass

    class _FakeChromium:
        def launch(self, **kwargs: Any) -> _FakeBrowser:
            captured_launch.update(kwargs)
            return _FakeBrowser()

    class _FakePW:
        chromium = _FakeChromium()

    @contextmanager
    def _sync_pw():
        yield _FakePW()

    session = be.FormSession(
        "stealth-ctx",
        {"country": "United States", "timezone_id": "America/Los_Angeles"},
        headless=False,
        playwright_factory=lambda: _sync_pw,
        wait_scale=0.005,
        keep_alive_seconds=0,
    )
    # Stop immediately after browser context creation via pre-stopped event
    session._stop_event.set()
    session._drive_browser()

    # Must NEVER hardcode user_agent (would contradict CloakBrowser's C++ platform/version)
    assert "user_agent" not in captured_ctx
    assert captured_ctx.get("no_viewport") is True
    assert "viewport" not in captured_ctx
    assert captured_ctx.get("timezone_id") == "America/Los_Angeles"
    assert "--webrtc-ip-handling-policy=disable_non_proxied_udp" in captured_launch["args"]


def test_resolve_timezone_uses_proxy_probe_and_caches(monkeypatch: pytest.MonkeyPatch) -> None:
    be._PROXY_TZ_CACHE.clear()
    calls = {"n": 0}

    def fake_probe(url: str, timeout: int = 4) -> dict[str, Any]:
        calls["n"] += 1
        return {"ok": True, "ip": "1.2.3.4", "timezone": "Asia/Tokyo"}

    monkeypatch.setattr(be, "_probe_exit_ip", fake_probe)
    s1 = be.FormSession("tz1", {"country": "United States"}, proxy_url="http://127.0.0.1:21001")
    s2 = be.FormSession("tz2", {"country": "United States"}, proxy_url="http://127.0.0.1:21001")

    assert s1._resolve_timezone("United States", "America/Denver") == "Asia/Tokyo"
    assert s2._resolve_timezone("United States", "America/Denver") == "Asia/Tokyo"
    assert calls["n"] == 1  # second call hits TTL cache


def test_captcha_screenshots_do_not_inject_animation_disable_css() -> None:
    seen_kwargs: list[dict[str, Any]] = []

    class _Page:
        def screenshot(self, **kwargs: Any) -> bytes:
            seen_kwargs.append(kwargs)
            return PNG_1X1

    class _Loc:
        def screenshot(self, **kwargs: Any) -> bytes:
            seen_kwargs.append(kwargs)
            return PNG_1X1

    cs._viewport_image(_Page())
    cs._capture_locator_png(_Loc())
    assert len(seen_kwargs) == 2
    assert all("animations" not in kw for kw in seen_kwargs)
