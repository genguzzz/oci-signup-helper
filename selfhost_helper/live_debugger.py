"""On-demand online live debugger for an active FormSession browser thread.

Kept strictly separate from the automation engine (`browser_engine.py`,
`captcha_solver.py`, `mcp_captcha.py`) so production automation stays 100%
native Playwright Locator/Frame driven (zero JS evaluate), while operators and
debugging skills can inspect frames, capture fast compressed JPEG base64
snapshots, run inline Python Playwright scripts, or evaluate JS on demand.
"""

from __future__ import annotations

import base64
import contextlib
import io
import json
from typing import Any

from . import captcha_solver as cs


def _safe_url(url: str) -> str:
    from urllib.parse import urlparse

    raw = (url or "").strip()
    if not raw:
        return ""
    parsed = urlparse(raw)
    if parsed.scheme and parsed.netloc:
        return f"{parsed.scheme}://{parsed.netloc}{parsed.path}"
    if parsed.scheme:
        return f"{parsed.scheme}:{parsed.path}"
    return raw.split("?", 1)[0].split("#", 1)[0]


def _json_safe(val: Any) -> Any:
    if val is None or isinstance(val, (bool, int, float, str)):
        return val
    if isinstance(val, bytes):
        return f"<bytes len={len(val)}>"
    if isinstance(val, (list, tuple)):
        return [_json_safe(v) for v in val[:200]]
    if isinstance(val, dict):
        return {str(k): _json_safe(v) for k, v in list(val.items())[:200]}
    try:
        json.dumps(val)
        return val
    except Exception:
        return repr(val)[:500]


def _select_frames(
    page: Any,
    *,
    frame_index: int | None = None,
    frame_url_contains: str = "",
) -> list[tuple[int, Any]]:
    try:
        frames = list(page.frames)
    except Exception:
        frames = [page]
    needle = (frame_url_contains or "").strip().lower()
    out: list[tuple[int, Any]] = []
    for idx, fr in enumerate(frames):
        if not cs.is_frame_attached(fr):
            continue
        if frame_index is not None and int(frame_index) != idx:
            continue
        if needle:
            try:
                fu = (fr.url or "").lower()
            except Exception:
                fu = ""
            if needle not in fu:
                continue
        out.append((idx, fr))
    return out


def capture_compressed_b64(
    page: Any,
    *,
    selector: str = "",
    frame_index: int | None = None,
    frame_url_contains: str = "",
    quality: int = 72,
    max_width: int = 1024,
    full_page: bool = False,
) -> dict[str, Any]:
    """Capture a live screenshot and return a compressed base64 JPEG (or PNG fallback)."""
    quality = max(25, min(95, int(quality or 72)))
    max_width = max(320, min(1920, int(max_width or 1024)))

    raw_bytes: bytes
    mime = "image/jpeg"
    if selector:
        target_loc = None
        for _, fr in _select_frames(page, frame_index=frame_index, frame_url_contains=frame_url_contains):
            try:
                loc = fr.locator(selector).first
                if loc.count() > 0:
                    target_loc = loc
                    break
            except Exception:
                continue
        if target_loc is None:
            raise RuntimeError(f"Selector '{selector}' not found for screenshot_b64")
        raw_bytes = target_loc.screenshot(type="jpeg", quality=quality, timeout=10_000)
    else:
        try:
            raw_bytes = page.screenshot(type="jpeg", quality=quality, full_page=full_page, timeout=12_000)
        except TypeError:
            raw_bytes = page.screenshot(type="png", full_page=full_page)
            mime = "image/png"
        except Exception:
            raw_bytes = page.screenshot(type="png", full_page=full_page, timeout=12_000)
            mime = "image/png"

    width = 0
    height = 0
    try:
        from PIL import Image

        with Image.open(io.BytesIO(raw_bytes)) as im:
            im = im.convert("RGB")
            if im.width > max_width:
                ratio = max_width / float(im.width)
                new_h = max(1, int(round(im.height * ratio)))
                im = im.resize((max_width, new_h), Image.Resampling.LANCZOS)
            width, height = im.size
            buf = io.BytesIO()
            im.save(buf, format="JPEG", quality=quality, optimize=True)
            raw_bytes = buf.getvalue()
            mime = "image/jpeg"
    except Exception:
        pass

    return {
        "ok": True,
        "action": "screenshot_b64",
        "mime_type": mime,
        "width": width,
        "height": height,
        "bytes_len": len(raw_bytes),
        "base64": base64.b64encode(raw_bytes).decode("ascii"),
    }


def run_extended_debug_action(session: Any, page: Any, payload: dict[str, Any]) -> dict[str, Any] | None:
    """Handle extended live debug actions (`screenshot_b64`, `eval_js`, `exec_python`).

    Returns None when `action` is not handled here so the caller falls through
    to standard native actions (`query`, `click`, `fill`, `text`, etc.).
    """
    action = str(payload.get("action") or "").strip().lower()
    frame_index = payload.get("frame_index")
    frame_url_contains = str(payload.get("frame_url_contains") or "").strip()

    if action == "screenshot_b64":
        return capture_compressed_b64(
            page,
            selector=str(payload.get("selector") or "").strip(),
            frame_index=frame_index,
            frame_url_contains=frame_url_contains,
            quality=int(payload.get("quality") or 72),
            max_width=int(payload.get("max_width") or 1024),
            full_page=bool(payload.get("full_page", False)),
        )

    if action == "eval_js":
        script = str(payload.get("script") or payload.get("expression") or "").strip()
        if not script:
            raise ValueError("script is required for eval_js")
        cands = _select_frames(page, frame_index=frame_index, frame_url_contains=frame_url_contains)
        if not cands:
            raise RuntimeError("No matching attached frame found for eval_js")
        idx, fr = cands[0]
        arg = payload.get("arg")
        val = fr.evaluate(script, arg) if "arg" in payload else fr.evaluate(script)
        session._emit("info", f"[debug] Executed eval_js in frame #{idx} ({_safe_url(fr.url or '')})")
        return {
            "ok": True,
            "action": "eval_js",
            "frame_index": idx,
            "frame_url": _safe_url(fr.url or ""),
            "result": _json_safe(val),
        }

    if action == "exec_python":
        code = str(payload.get("code") or payload.get("script") or "").strip()
        if not code:
            raise ValueError("code is required for exec_python")
        buf = io.StringIO()
        ns: dict[str, Any] = {
            "page": page,
            "frames": list(page.frames) if hasattr(page, "frames") else [page],
            "browser": getattr(session, "_browser", None),
            "session": session,
            "cs": cs,
            "result": None,
        }
        with contextlib.redirect_stdout(buf):
            exec(compile(code, "<live-debug>", "exec"), ns, ns)  # noqa: S102 - admin-only live debugger
        stdout = buf.getvalue()[:8000]
        session._emit("info", f"[debug] Executed exec_python snippet ({len(code)} chars)")
        return {
            "ok": True,
            "action": "exec_python",
            "stdout": stdout,
            "result": _json_safe(ns.get("result")),
        }

    return None
