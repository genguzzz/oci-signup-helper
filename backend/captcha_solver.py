"""hCaptcha challenge extraction and actuation using native Playwright/Patchright APIs.

Everything in this module runs ON the browser thread: Playwright's sync API is
bound to the thread that created the page, so other threads must go through
BrowserCommandQueue (see mcp_captcha.py).

Verified page structure:
- Checkbox frame URL contains `frame=checkbox`; challenge frame contains `frame=challenge`.
- Tiles are `.task` or `[aria-label^='Challenge Image']` elements with `aria-pressed`
  flipping `false` -> `true` when selected.
- `.button-submit` reads "Skip" with nothing selected, "Next" once tiles are selected,
  and "Verify" after the first submit.
- The solved token lands in `textarea[name='h-captcha-response']`.
"""

from __future__ import annotations

import base64
import io
import logging
import random
import time
from dataclasses import dataclass, field
from typing import Any

from .human_input import HumanInput, human_click

log = logging.getLogger("backend.captcha")

CHECKBOX_FRAME_MARK = "frame=checkbox"
CHALLENGE_FRAME_MARK = "frame=challenge"
TOKEN_SELECTOR = "textarea[name='h-captcha-response']"  # noqa: S105  # nosec B105
TILE_SELECTORS = (".task", "[aria-label^='Challenge Image']")
PROMPT_SELECTORS = (".prompt-text", ".challenge-prompt", "body")
EXAMPLE_SELECTOR = ".example-wrapper img, .examples img"
PLACEHOLDER_MAX_STDDEV = 12.0
PLACEHOLDER_MAX_SATURATION = 8.0
TILE_LOAD_SECONDS = 8.0


@dataclass
class Challenge:
    """One hCaptcha challenge as the model needs to see it."""

    prompt: str
    tiles: list[bytes] = field(default_factory=list)
    examples: list[bytes] = field(default_factory=list)
    attempt: int = 1
    grid: str = "3x3"
    blank_tiles: int = 0

    def to_dict(self) -> dict[str, Any]:
        return {
            "prompt": self.prompt,
            "tile_count": len(self.tiles),
            "example_count": len(self.examples),
            "attempt": self.attempt,
            "grid": self.grid,
        }


def is_frame_attached(frame: Any) -> bool:
    """Return True if frame exists and has not been detached."""
    if frame is None:
        return False
    is_detached = getattr(frame, "is_detached", None)
    if callable(is_detached):
        try:
            return not bool(is_detached())
        except Exception:
            return False
    return True


def is_challenge_visible(frame: Any) -> bool:
    """Return True only when an hCaptcha challenge frame is visibly open on screen.

    hCaptcha pre-mounts a hidden `frame=challenge` iframe as soon as the widget
    loads, BEFORE the checkbox is clicked. Checking visibility & bounding box on
    `frame_element()` prevents treating the hidden pre-mounted iframe as an open
    challenge (which would skip clicking the checkbox).
    """
    if not is_frame_attached(frame):
        return False
    frame_el_fn = getattr(frame, "frame_element", None)
    if callable(frame_el_fn):
        try:
            el = frame_el_fn()
            if hasattr(el, "is_visible") and not el.is_visible():
                return False
            if hasattr(el, "bounding_box"):
                box = el.bounding_box()
                if not box:
                    return False
                if box.get("width", 0) < 80 or box.get("height", 0) < 80:
                    return False
                # The pre-mounted frame is parked far off-screen (about -10000 px). An open board can
                # sit partly above or left of a short window, so only reject the far-away parking spot.
                if box.get("x", 0) < -5000 or box.get("y", 0) < -5000:
                    return False
        except Exception:
            return False
    return True


def find_challenge_frame(page: Any) -> Any | None:
    if page is None:
        return None
    try:
        frames = list(page.frames)
    except Exception:
        return None
    for frame in frames:
        try:
            if is_frame_attached(frame) and CHALLENGE_FRAME_MARK in (frame.url or ""):
                return frame
        except Exception:
            continue
    return None


def find_open_challenge_frame(page: Any) -> Any | None:
    """Return the hCaptcha challenge frame that is visibly open on screen, or None.

    After a solved or reset board the page can hold more than one ``frame=challenge`` iframe.
    Prefer the visible one that shows tiles, so the solver reads the board the person sees.
    """
    if page is None:
        return None
    try:
        frames = list(page.frames)
    except Exception:
        return None
    first_open = None
    for frame in frames:
        try:
            if not (
                is_frame_attached(frame)
                and CHALLENGE_FRAME_MARK in (frame.url or "")
                and is_challenge_visible(frame)
            ):
                continue
            if tile_count(frame) > 0:
                return frame
            if first_open is None:
                first_open = frame
        except Exception:
            continue
    return first_open


def tile_count(frame: Any) -> int:
    """Return the current count of rendered challenge tiles in `frame` without waiting."""
    if not is_frame_attached(frame):
        return 0
    for selector in TILE_SELECTORS:
        try:
            cnt = frame.locator(selector).count()
            if cnt > 0:
                return cnt
        except Exception:
            continue
    return 0


def has_canvas_challenge(frame: Any) -> bool:
    """Return True if `frame` displays a non-tile interactive canvas challenge."""
    if not is_frame_attached(frame):
        return False
    try:
        loc = frame.locator("canvas").first
        if loc.count() > 0:
            if hasattr(loc, "is_visible"):
                return bool(loc.is_visible())
            return True
    except Exception:
        return False
    return False


def click_refresh(frame: Any) -> bool:
    """Click the hCaptcha challenge refresh button to request a fresh tile board."""
    if not is_frame_attached(frame):
        return False
    page = getattr(frame, "page", None)
    for selector in (".refresh.button", "[aria-label*='Refresh']", "[aria-label*='refresh']"):
        try:
            loc = frame.locator(selector).first
            if loc.count() > 0:
                human_click(page, loc, timeout=5_000)
                return True
        except Exception as exc:
            log.debug("challenge refresh via %s failed: %s", selector, exc)
    return False


def find_checkbox_frame(page: Any) -> Any | None:
    if page is None:
        return None
    try:
        frames = list(page.frames)
    except Exception:
        return None
    for frame in frames:
        try:
            if is_frame_attached(frame) and CHECKBOX_FRAME_MARK in (frame.url or ""):
                return frame
        except Exception:
            continue
    return None


def wait_for_checkbox(page: Any, timeout: float = 20.0) -> bool:
    """Wait until the checkbox iframe exists and its #checkbox/#anchor element is visible.

    The hCaptcha container can be on the page seconds before its checkbox frame has
    rendered (slow proxies), and clicking then fails without a retry.
    """
    deadline = time.monotonic() + max(0.2, timeout)
    last_box: tuple[int, int, int, int] | None = None
    while True:
        frame = find_checkbox_frame(page)
        if frame is not None:
            for selector in ("#checkbox", "#anchor"):
                try:
                    loc = frame.locator(selector).first
                    if loc.count() > 0 and loc.is_visible():
                        # The element reports visible before the widget is painted, and a click
                        # then is ignored. Wait until the iframe has its real size and stops moving.
                        box = _checkbox_frame_box(frame)
                        if box is None:
                            return True  # no layout info (test doubles): visibility is all we have
                        if box[2] >= 200 and box[3] >= 50 and box == last_box:
                            return True
                        last_box = box
                        break
                except Exception:
                    continue
        if time.monotonic() >= deadline:
            return False
        try:
            page.wait_for_timeout(400)
        except Exception:
            time.sleep(0.4)


def _checkbox_frame_box(frame: Any) -> tuple[int, int, int, int] | None:
    frame_el_fn = getattr(frame, "frame_element", None)
    if not callable(frame_el_fn):
        return None
    try:
        box = frame_el_fn().bounding_box()
    except Exception:
        return None
    if not box:
        return (0, 0, 0, 0)
    return (round(box["x"]), round(box["y"]), round(box["width"]), round(box["height"]))


def is_placeholder_tile(png: bytes) -> bool:
    """True for a tile that is still the grey loading placeholder rather than a picture.

    Measured on the live widget: placeholders are flat grey (luma stddev ~7, saturation 0);
    real challenge pictures have stddev above 25 and saturation above 30.
    """
    if not png:
        return True
    try:
        from PIL import Image, ImageStat

        with Image.open(io.BytesIO(png)) as img:
            rgb = img.convert("RGB").resize((48, 48))
            luma_sd = ImageStat.Stat(rgb.convert("L")).stddev[0]
            saturation = ImageStat.Stat(rgb.convert("HSV").split()[1]).mean[0]
    except Exception:
        return False
    return luma_sd < PLACEHOLDER_MAX_STDDEV and saturation < PLACEHOLDER_MAX_SATURATION


def click_checkbox(page: Any) -> bool:
    frame = find_checkbox_frame(page)
    if frame is None:
        return False
    frame_el_fn = getattr(frame, "frame_element", None)
    if callable(frame_el_fn):
        try:
            el = frame_el_fn()
            if hasattr(el, "scroll_into_view_if_needed"):
                el.scroll_into_view_if_needed(timeout=4_000)
        except Exception:
            pass
    for selector in ("#checkbox", "#anchor"):
        try:
            loc = frame.locator(selector).first
            if loc.count() > 0:
                human_click(page, loc, timeout=8_000)
                return True
        except Exception as exc:
            log.debug("checkbox click via %s failed: %s", selector, exc)
    return False


def token_length(page: Any) -> int:
    """Read the hCaptcha response token length using native Locator API."""
    if page is None:
        return 0
    try:
        loc = page.locator(TOKEN_SELECTOR).first
        if loc.count() > 0:
            val = loc.input_value(timeout=1500) or ""
            return len(val)
    except Exception:
        return 0
    return 0


def wait_for_tiles(frame: Any, timeout: float = 8.0) -> tuple[str, int]:
    """Wait until challenge tiles appear in an attached frame; return (selector, count)."""
    if not is_frame_attached(frame):
        return (TILE_SELECTORS[0], 0)
    deadline = time.monotonic() + max(0.2, timeout)
    while True:
        if not is_frame_attached(frame):
            return (TILE_SELECTORS[0], 0)
        for selector in TILE_SELECTORS:
            try:
                cnt = frame.locator(selector).count()
                if cnt > 0:
                    return (selector, cnt)
            except Exception:
                continue
        if time.monotonic() >= deadline:
            return (TILE_SELECTORS[0], 0)
        try:
            frame.wait_for_timeout(300)
        except Exception:
            time.sleep(0.3)


def tile_selector(frame: Any, timeout: float = 6.0) -> str:
    """Wait briefly for challenge tiles to appear, then return the matching selector."""
    selector, _ = wait_for_tiles(frame, timeout=timeout)
    return selector


def _capture_locator_png(locator: Any, timeout: int = 5000) -> bytes:
    """Capture a bounded PNG screenshot of a single locator without injecting CSS."""
    return locator.screenshot(timeout=timeout)


def _viewport_image(page: Any) -> Any | None:
    """One CSS-pixel screenshot of the visible viewport as a PIL image, or None."""
    if page is None or not hasattr(page, "screenshot"):
        return None
    try:
        from PIL import Image

        raw = page.screenshot(type="png", scale="css", timeout=8000)
        img = Image.open(io.BytesIO(raw))
        img.load()
        return img
    except Exception as exc:
        log.debug("viewport screenshot failed: %s", exc)
        return None


def _crop_png(image: Any, locator: Any) -> bytes | None:
    """PNG of ``locator``'s box cut out of a viewport ``image``; None when it is not fully visible."""
    try:
        box = locator.bounding_box(timeout=3000)
    except Exception:
        return None
    if not box or box["width"] < 4 or box["height"] < 4:
        return None
    left, top = round(box["x"]), round(box["y"])
    right, bottom = round(box["x"] + box["width"]), round(box["y"] + box["height"])
    if left < 0 or top < 0 or right > image.width or bottom > image.height:
        return None
    out = io.BytesIO()
    image.crop((left, top, right, bottom)).save(out, format="PNG")
    return out.getvalue()


def capture_images(frame: Any, locators: list[Any]) -> list[bytes]:
    """PNG of each locator, cut from a single viewport screenshot of the page.

    Screenshotting an element inside the cross-site challenge iframe makes headed Chromium
    briefly zoom its window to that element, so the live view flashed one tile full-screen
    for every tile of every round. A plain viewport screenshot leaves the window alone.
    A box outside the viewport falls back to an element screenshot; a failed capture is
    returned as ``b""`` so positions keep matching tile numbers.
    """
    if not locators:
        return []
    page = getattr(frame, "page", None)
    image = _viewport_image(page)
    crops = [_crop_png(image, loc) if image is not None else None for loc in locators]
    if image is not None and any(c is None for c in crops):
        # Scroll only when part of the board is outside the window, then re-read just those tiles.
        missing = [i for i, c in enumerate(crops) if c is None]
        try:
            locators[missing[0]].scroll_into_view_if_needed(timeout=3000)
        except Exception:
            pass
        image = _viewport_image(page)
        if image is not None:
            for i in missing:
                crops[i] = _crop_png(image, locators[i])
    shots: list[bytes] = []
    for i, loc in enumerate(locators):
        png = crops[i]
        if png is None:
            try:
                png = _capture_locator_png(loc, timeout=5000)
            except Exception as exc:
                log.debug("image %s screenshot failed: %s", i + 1, exc)
                png = b""
        shots.append(png)
    return shots


def read_challenge(frame: Any, *, attempt: int = 1, load_timeout: float = TILE_LOAD_SECONDS) -> Challenge:
    """Screenshot every tile plus any example images, and read the prompt text.

    Tiles are re-captured until none is a loading placeholder or ``load_timeout`` passes;
    ``blank_tiles`` reports how many were still placeholders.
    """
    if not is_frame_attached(frame):
        return Challenge(prompt="", tiles=[], examples=[], attempt=attempt, grid="0 tiles")

    prompt = ""
    for selector in PROMPT_SELECTORS:
        try:
            loc = frame.locator(selector).first
            if loc.count() > 0:
                prompt = (loc.inner_text(timeout=4000) or "").strip()
                if prompt:
                    break
        except Exception:
            continue

    selector, count = wait_for_tiles(frame, timeout=6.0)
    tile_locator = frame.locator(selector)
    tile_locs = [tile_locator.nth(i) for i in range(count)]
    for loc in tile_locs[:1] + tile_locs[-1:]:
        try:
            loc.wait_for(state="visible", timeout=4000)
        except Exception:
            pass
    tiles = capture_images(frame, tile_locs) if is_frame_attached(frame) else []
    load_deadline = time.monotonic() + max(0.0, load_timeout)
    blank = [i for i, png in enumerate(tiles) if is_placeholder_tile(png)]
    while blank and time.monotonic() < load_deadline and is_frame_attached(frame):
        try:
            frame.wait_for_timeout(600)
        except Exception:
            time.sleep(0.6)
        fresh = capture_images(frame, [tile_locs[i] for i in blank])
        for i, png in zip(blank, fresh):
            tiles[i] = png
        blank = [i for i in blank if is_placeholder_tile(tiles[i])]

    examples: list[bytes] = []
    if is_frame_attached(frame):
        try:
            ex_loc = frame.locator(EXAMPLE_SELECTOR)
            ex_count = min(ex_loc.count(), 4)
        except Exception:
            ex_count = 0
        if ex_count:
            examples = [png for png in capture_images(frame, [ex_loc.nth(i) for i in range(ex_count)]) if png]

    grid = "3x3" if len(tiles) == 9 else ("2x2" if len(tiles) == 4 else f"{len(tiles)} tiles")
    first_line = prompt.split("\n")[0].strip() if prompt else ""
    return Challenge(
        prompt=first_line, tiles=tiles, examples=examples, attempt=attempt, grid=grid, blank_tiles=len(blank)
    )


def selected_tiles(frame: Any) -> list[int]:
    """Return 1-based indices of currently selected tiles using native Locator attributes."""
    if not is_frame_attached(frame):
        return []
    selector = tile_selector(frame, timeout=3.0)
    try:
        loc = frame.locator(selector)
        count = loc.count()
    except Exception:
        return []
    selected: list[int] = []
    for i in range(count):
        try:
            if loc.nth(i).get_attribute("aria-pressed", timeout=1500) == "true":
                selected.append(i + 1)
        except Exception:
            continue
    return selected


def _human_for_frame(frame: Any) -> tuple[Any, HumanInput]:
    """Return ``(page, HumanInput)`` staying fast on test mocks that lack ``mouse.move``."""
    page = getattr(frame, "page", None)
    mouse = getattr(page, "mouse", None)
    real_mouse = bool(mouse is not None and callable(getattr(mouse, "move", None)))
    return page, HumanInput(wait_scale=1.0 if real_mouse else 0.0)


def _human_tile_order(indices: set[int]) -> list[int]:
    """Return a natural human scanning order (mostly reading order with mild local variation)."""
    ordered = sorted(indices)
    if len(ordered) <= 1:
        return ordered
    # Occasionally scan bottom-to-top or swap adjacent pairs instead of always strict 1..9 ascending
    if random.random() < 0.25:  # noqa: S311
        ordered.reverse()
    for i in range(len(ordered) - 1):
        if random.random() < 0.30:  # noqa: S311
            ordered[i], ordered[i + 1] = ordered[i + 1], ordered[i]
    return ordered


def clear_selection(frame: Any) -> None:
    if not is_frame_attached(frame):
        return
    selector = tile_selector(frame, timeout=3.0)
    page, human = _human_for_frame(frame)
    for idx in _human_tile_order(set(selected_tiles(frame))):
        try:
            human.click_locator(page, frame.locator(selector).nth(idx - 1), timeout=4000)
            human.pause(180, 420)
        except Exception as exc:
            log.debug("clearing tile %s failed: %s", idx, exc)


def select_tiles(frame: Any, indices: list[int]) -> dict[str, Any]:
    """Select exactly `indices` (1-based, reading order). Idempotent."""
    if not is_frame_attached(frame):
        return {"requested": [], "selected": []}
    selector = tile_selector(frame, timeout=4.0)
    try:
        count = frame.locator(selector).count()
    except Exception:
        count = 0
    wanted = {int(i) for i in indices if 1 <= int(i) <= count}
    current = set(selected_tiles(frame))
    page, human = _human_for_frame(frame)
    for idx in _human_tile_order(current - wanted):
        try:
            human.click_locator(page, frame.locator(selector).nth(idx - 1), timeout=4000)
            human.pause(200, 520)
        except Exception as exc:
            log.debug("deselect tile %s failed: %s", idx, exc)
    for idx in _human_tile_order(wanted - current):
        try:
            human.click_locator(page, frame.locator(selector).nth(idx - 1), timeout=4000)
            human.pause(220, 650)
        except Exception as exc:
            log.debug("select tile %s failed: %s", idx, exc)
    return {"requested": sorted(wanted), "selected": selected_tiles(frame)}


def submit(frame: Any) -> dict[str, Any]:
    """Press the challenge's submit button and report whether hCaptcha accepted it."""
    if not is_frame_attached(frame):
        return {"clicked": False, "error": "challenge frame detached before submit"}

    label_before = ""
    try:
        label_before = (frame.locator(".button-submit").first.inner_text(timeout=4000) or "").strip()
    except Exception:
        pass
    page, human = _human_for_frame(frame)
    human.pause(280, 720)
    try:
        human.click_locator(page, frame.locator(".button-submit").first, timeout=8_000)
    except Exception as exc:
        return {"clicked": False, "error": str(exc)[:200]}

    page = frame.page
    deadline = time.monotonic() + 4.5
    while time.monotonic() < deadline:
        if find_challenge_frame(page) is None:
            return {"clicked": True, "accepted": True, "button": label_before, "challenge_gone": True}
        token = token_length(page)
        if token > 20:
            return {"clicked": True, "accepted": True, "button": label_before, "token_length": token}
        try:
            page.wait_for_timeout(300)
        except Exception:
            time.sleep(0.3)

    frame_after = find_challenge_frame(page)
    if frame_after is None:
        return {"clicked": True, "accepted": True, "button": label_before, "challenge_gone": True}

    token = token_length(page)
    if token > 20:
        return {"clicked": True, "accepted": True, "button": label_before, "token_length": token}

    text = ""
    try:
        text = (frame_after.locator("body").first.inner_text(timeout=4000) or "")[:400]
    except Exception:
        pass

    retry = "please try again" in text.lower()
    button = ""
    try:
        button = (frame_after.locator(".button-submit").first.inner_text(timeout=4000) or "").strip()
    except Exception:
        pass
    return {
        "clicked": True,
        "accepted": False,
        "button": button,
        "retry": retry,
        "challenge_text": text.replace("\n", " ")[:300],
    }


def b64(data: bytes) -> str:
    return base64.b64encode(data).decode("ascii")
