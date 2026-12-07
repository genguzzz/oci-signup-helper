"""Regression tests for placeholder-tile recapture, checkbox wait, blank-board skip, and payment attempt limit."""

from __future__ import annotations

import io
import threading
import time
from pathlib import Path
from typing import Any

from backend import captcha_solver as cs
from backend.browser_engine import (
    PAYMENT_ATTEMPT_LIMIT_HINT,
    PAYMENT_ATTEMPT_LIMIT_REASON,
    FormSession,
)
from backend.captcha_agent import CaptchaSolver
from backend.mcp_captcha import CaptchaBridge
from tests.test_browser_driver import FakeLocator, FakePage, FakeTarget

_FIXTURES = Path(__file__).resolve().parent / "fixtures" / "captcha"


def _png(name: str) -> bytes:
    return (_FIXTURES / name).read_bytes()


class _TileLocator(FakeLocator):
    """Locator whose tile screenshots come from the challenge frame, not a fixed PNG."""

    def nth(self, idx: int) -> _TileLocator:
        return _TileLocator(self._target, self._selector, idx)

    @property
    def first(self) -> _TileLocator:
        return _TileLocator(self._target, self._selector, 0)

    def screenshot(self, timeout: int = 5000, animations: str = "disabled") -> bytes:
        return self._target.png_for(self._selector, self._idx)  # type: ignore[attr-defined]


class _ChallengeFrame(FakeTarget):
    """Nine-tile challenge frame. Tiles 1-3 can start as placeholders and then load."""

    def __init__(self, placeholder: bytes, photo: bytes, *, always_placeholder: bool) -> None:
        super().__init__(url="https://newassets.hcaptcha.com/captcha/v1/frame=challenge")
        self.tiles_pressed = [False] * 9
        self._placeholder = placeholder
        self._photo = photo
        self._always_placeholder = always_placeholder
        self._shots = [0] * 9

    def locator(self, selector: str) -> _TileLocator:
        return _TileLocator(self, selector)

    def png_for(self, selector: str, idx: int) -> bytes:
        if selector not in cs.TILE_SELECTORS:
            return self._photo
        shot = self._shots[idx]
        self._shots[idx] = shot + 1
        # Tiles 1-3 (indices 0-2) are blank on the first capture only.
        if self._always_placeholder or (idx < 3 and shot == 0):
            return self._placeholder
        return self._photo


class _CheckboxFrame(FakeTarget):
    """Checkbox iframe whose #checkbox becomes visible on the third poll."""

    def __init__(self) -> None:
        super().__init__(url=f"https://newassets.hcaptcha.com/captcha/v1/?{cs.CHECKBOX_FRAME_MARK}")
        self.polls = 0

    def match_count(self, selector: str) -> int:
        if selector == "#checkbox":
            self.polls += 1
            return 1 if self.polls >= 3 else 0
        return 0

    def is_visible(self, selector: str, idx: int) -> bool:
        return selector == "#checkbox" and self.polls >= 3


class _RecordingVision:
    provider = "openai"
    model = "fake-vision"

    def __init__(self) -> None:
        self.calls = 0

    def select_tiles(self, challenge: cs.Challenge) -> dict[str, Any]:
        self.calls += 1
        return {"tiles": [1], "reason": "loaded", "raw_text": "{}"}


class _AttachedFrame:
    url = "https://newassets.hcaptcha.com/captcha/v1/frame=challenge"

    def is_detached(self) -> bool:
        return False


def _drive_solver(solver: CaptchaSolver, bridge: CaptchaBridge) -> dict[str, Any]:
    """Run solve() on a worker while this thread serves the browser command queue."""
    outcome: dict[str, Any] = {}
    errors: list[BaseException] = []

    def run() -> None:
        try:
            outcome.update(solver.solve())
        except Exception as exc:
            errors.append(exc)

    worker = threading.Thread(target=run, daemon=True)
    worker.start()
    deadline = time.monotonic() + 5
    while worker.is_alive():
        if time.monotonic() > deadline:
            raise AssertionError("captcha solver did not finish within 5s")
        bridge.commands.serve(idle=0.05)
    worker.join(timeout=1)
    if errors:
        raise errors[0]
    return outcome


def _patch_solver_board(
    monkeypatch: Any,
    challenges: list[cs.Challenge],
) -> tuple[CaptchaBridge, _RecordingVision, dict[str, int]]:
    bridge = CaptchaBridge()
    bridge.bind(object())
    frame = _AttachedFrame()
    vision = _RecordingVision()
    counts = {"submit": 0}
    pending = list(challenges)

    def fake_read(frame: Any, attempt: int = 1, load_timeout: float = 8.0) -> cs.Challenge:
        if len(pending) > 1:
            return pending.pop(0)
        return pending[0]

    def fake_submit(frame: Any) -> dict[str, Any]:
        counts["submit"] += 1
        return {"clicked": True, "accepted": True, "button": "Verify", "retry": False}

    monkeypatch.setattr(cs, "token_length", lambda page: 0)
    monkeypatch.setattr(cs, "find_open_challenge_frame", lambda page: frame)
    monkeypatch.setattr(cs, "find_challenge_frame", lambda page: frame)
    monkeypatch.setattr(cs, "read_challenge", fake_read)
    monkeypatch.setattr(cs, "select_tiles", lambda frame, indices: {"requested": indices, "selected": list(indices)})
    monkeypatch.setattr(cs, "submit", fake_submit)
    monkeypatch.setattr("backend.captcha_agent.time.sleep", lambda _seconds: None)
    return bridge, vision, counts


def test_is_placeholder_tile_classifies_fixtures_and_non_images() -> None:
    assert cs.is_placeholder_tile(_png("tile_placeholder.png")) is True
    assert cs.is_placeholder_tile(_png("tile_croissant.png")) is False
    assert cs.is_placeholder_tile(_png("tile_low_contrast.png")) is False
    assert cs.is_placeholder_tile(b"") is True
    assert cs.is_placeholder_tile(b"not a png") is False


def test_wait_for_checkbox_succeeds_on_third_poll() -> None:
    page = FakePage()
    page.frames = [page, _CheckboxFrame()]
    waits: list[int] = []
    page.wait_for_timeout = lambda ms: waits.append(ms)  # type: ignore[method-assign]

    assert cs.wait_for_checkbox(page, timeout=5) is True
    assert len(waits) >= 2


def test_wait_for_checkbox_times_out_when_frame_never_appears() -> None:
    page = FakePage()
    page.frames = [page]

    assert cs.wait_for_checkbox(page, timeout=0.5) is False


def test_read_challenge_recaptures_until_placeholders_load() -> None:
    placeholder = _png("tile_placeholder.png")
    croissant = _png("tile_croissant.png")
    frame = _ChallengeFrame(placeholder, croissant, always_placeholder=False)

    challenge = cs.read_challenge(frame, load_timeout=5)

    assert challenge.blank_tiles == 0
    assert len(challenge.tiles) == 9
    assert all(tile == croissant for tile in challenge.tiles)


def test_read_challenge_reports_tiles_that_stay_blank() -> None:
    placeholder = _png("tile_placeholder.png")
    croissant = _png("tile_croissant.png")
    frame = _ChallengeFrame(placeholder, croissant, always_placeholder=True)

    challenge = cs.read_challenge(frame, load_timeout=0.5)

    assert challenge.blank_tiles == 9
    assert len(challenge.tiles) == 9


def test_solver_skips_vision_when_board_stays_blank(monkeypatch: Any) -> None:
    blank = cs.Challenge(prompt="loading", tiles=[b"x"] * 9, blank_tiles=9, grid="3x3")
    bridge, vision, counts = _patch_solver_board(monkeypatch, [blank])
    solver = CaptchaSolver(bridge, vision, max_rounds=1)  # type: ignore[arg-type]

    outcome = _drive_solver(solver, bridge)

    assert outcome["solved"] is False
    assert outcome["rounds"] == [{"round": 1, "error": "tiles still loading"}]
    assert vision.calls == 0
    assert counts["submit"] == 0


def test_solver_calls_vision_when_reread_board_has_loaded(monkeypatch: Any) -> None:
    blank = cs.Challenge(prompt="loading", tiles=[b"x"] * 9, blank_tiles=9, grid="3x3")
    loaded = cs.Challenge(prompt="loaded", tiles=[b"x"] * 9, blank_tiles=0, grid="3x3")
    bridge, vision, _counts = _patch_solver_board(monkeypatch, [blank, loaded])
    solver = CaptchaSolver(bridge, vision, max_rounds=1)  # type: ignore[arg-type]

    _drive_solver(solver, bridge)

    assert vision.calls == 1


def _payment_page(body_text: str) -> FakePage:
    page = FakePage()
    frame = FakeTarget(url="https://shop.oracle.com/paymentservice/pay")
    frame.visible = {"#ps-error-close-button", "body"}
    frame.body_text = body_text
    page.frames = [page, frame]
    return page


def test_inspect_payment_frames_distinguishes_attempt_limit_from_decline() -> None:
    session = FormSession("pay-limit", {})
    limited = _payment_page(
        "You have reached the maximum number of attempts. Please contact oraclehelp_ww@oracle.com."
    )
    declined = _payment_page("Your card was declined")

    assert session._inspect_payment_frames(limited) == (None, PAYMENT_ATTEMPT_LIMIT_REASON)
    assert session._inspect_payment_frames(declined) == (None, "Payment card declined or rejected by CyberSource")


def test_payment_hint_switches_on_attempt_limit_reason() -> None:
    assert FormSession._payment_hint(PAYMENT_ATTEMPT_LIMIT_REASON, "x") == PAYMENT_ATTEMPT_LIMIT_HINT
    assert FormSession._payment_hint("other", "x") == "x"


class _BoxLocator:
    """Locator with a fixed bounding box; records element screenshots (which flash headed Chromium)."""

    def __init__(self, box: dict | None, calls: list[str]) -> None:
        self.box = box
        self.calls = calls

    def bounding_box(self, timeout: int = 3000) -> dict | None:
        return self.box

    def scroll_into_view_if_needed(self, timeout: int = 3000) -> None:
        self.calls.append("scroll")

    def screenshot(self, timeout: int = 5000, animations: str = "disabled") -> bytes:
        self.calls.append("element")
        return b"element-png"


class _ShotPage:
    """Page whose viewport is 200x100: left half red, right half blue."""

    def __init__(self) -> None:
        self.shots = 0

    def screenshot(self, **kwargs: Any) -> bytes:
        from PIL import Image

        self.shots += 1
        assert kwargs.get("scale") == "css"
        img = Image.new("RGB", (200, 100), (0, 0, 255))
        img.paste((255, 0, 0), (0, 0, 100, 100))
        out = io.BytesIO()
        img.save(out, format="PNG")
        return out.getvalue()


def test_capture_images_crops_one_viewport_shot_without_element_screenshots() -> None:
    from PIL import Image

    calls: list[str] = []
    frame = type("F", (), {"page": _ShotPage()})()
    red = _BoxLocator({"x": 10, "y": 10, "width": 40, "height": 30}, calls)
    blue = _BoxLocator({"x": 150.4, "y": 50, "width": 40, "height": 40}, calls)

    shots = cs.capture_images(frame, [red, blue])

    assert frame.page.shots == 1
    assert "element" not in calls
    with Image.open(io.BytesIO(shots[0])) as a, Image.open(io.BytesIO(shots[1])) as b:
        assert a.size == (40, 30) and a.convert("RGB").getpixel((5, 5)) == (255, 0, 0)
        assert b.size == (40, 40) and b.convert("RGB").getpixel((5, 5)) == (0, 0, 255)


def test_capture_images_falls_back_per_tile_and_keeps_positions() -> None:
    calls: list[str] = []
    frame = type("F", (), {"page": _ShotPage()})()
    inside = _BoxLocator({"x": 0, "y": 0, "width": 20, "height": 20}, calls)
    below = _BoxLocator({"x": 0, "y": 90, "width": 20, "height": 20}, calls)

    class _Broken(_BoxLocator):
        def screenshot(self, timeout: int = 5000, animations: str = "disabled") -> bytes:
            raise RuntimeError("detached")

    broken = _Broken(None, calls)

    shots = cs.capture_images(frame, [inside, below, broken])

    assert len(shots) == 3
    assert shots[0].startswith(b"\x89PNG")
    assert shots[1] == b"element-png"
    assert shots[2] == b""
    assert calls.count("element") == 1
    assert cs.capture_images(frame, []) == []


def test_solver_hands_back_when_board_closes_without_token(monkeypatch: Any) -> None:
    loaded = cs.Challenge(prompt="loaded", tiles=[b"x"] * 9, blank_tiles=0, grid="3x3")
    bridge, vision, _counts = _patch_solver_board(monkeypatch, [loaded])
    monkeypatch.setattr(cs, "find_open_challenge_frame", lambda page: None)
    solver = CaptchaSolver(bridge, vision, max_rounds=5)  # type: ignore[arg-type]

    outcome = _drive_solver(solver, bridge)

    assert outcome["solved"] is False
    assert outcome["closed"] is True
    assert len(outcome["rounds"]) == 1
    assert vision.calls == 0


def test_solver_stops_before_vision_call_when_cancelled(monkeypatch: Any) -> None:
    loaded = cs.Challenge(prompt="loaded", tiles=[b"x"] * 9, blank_tiles=0, grid="3x3")
    bridge, vision, _counts = _patch_solver_board(monkeypatch, [loaded])
    bridge.cancelled.set()
    solver = CaptchaSolver(bridge, vision, max_rounds=5)  # type: ignore[arg-type]

    outcome = _drive_solver(solver, bridge)

    assert outcome.get("cancelled") is True
    assert vision.calls == 0
