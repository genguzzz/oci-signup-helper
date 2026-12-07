#!/usr/bin/env python3
"""Local interactive demo server with rich mock data & simulated 7-stage browser.

Usage:
    python3 tools/local_demo.py [--port 8098] [--password demo123456]

Populates an isolated temporary vault under /tmp/selfhost-helper-demo with:
- 3 masked payment cards (Visa, Mastercard, Amex)
- 3 billing addresses, 3 phone numbers, 4 email accounts
- 3 complete two-form presets (each linked to a card & resources)
- 4 tasks (Completed w/ history, Scheduled Daily, Scheduled Interval, Draft)
- An interactive mock browser that advances through all 7 stages, emits English
  logs, generates realistic milestone PNG screenshots, supports Pause / Resume /
  Retry Stage / Skip Stage / Screenshot, and serves an interactive mock noVNC view.
"""

from __future__ import annotations

import argparse
import io
import logging
import secrets
import shutil
import signal
import struct
import sys
import threading
import time
import zlib
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))

from backend.browser_engine import STAGES
from backend.cards import CardVault
from backend.captcha_agent import CaptchaSolver, VisionClient
from backend.config import load_config
from backend.mcp_captcha import CaptchaBridge
from backend.solver_settings import SolverSettings
from backend.engine import TaskEngine
from backend.run_history import address_label
from backend.resources import ResourceVault
from backend.server import AssistantHTTPServer
from backend.store import EncryptedStateStore


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _make_demo_png(title: str, subtitle: str, accent: tuple[int, int, int] = (24, 160, 88)) -> bytes:
    """Render a clean 960x540 PNG preview image (uses Pillow if available, else pure-Python PNG)."""
    try:
        from PIL import Image, ImageDraw, ImageFont

        img = Image.new("RGB", (960, 540), (18, 22, 31))
        draw = ImageDraw.Draw(img)
        # Browser chrome bar
        draw.rectangle([0, 0, 960, 44], fill=(28, 34, 48))
        for i, col in enumerate(((239, 68, 68), (245, 158, 11), (34, 197, 94))):
            draw.ellipse([18 + i * 22, 15, 30 + i * 22, 27], fill=col)
        draw.rounded_rectangle([96, 10, 860, 34], radius=6, fill=(15, 19, 27))
        # Accent header card
        draw.rounded_rectangle([48, 72, 912, 492], radius=12, fill=(24, 29, 41), outline=(48, 58, 78), width=2)
        draw.rectangle([48, 72, 912, 80], fill=accent)

        font_lg = ImageFont.load_default()
        draw.text((112, 16), "https://signup.example.internal/cloud-account  [Local Mock Driver]", fill=(156, 168, 190), font=font_lg)
        draw.text((84, 118), title, fill=(240, 244, 250), font=font_lg)
        draw.text((84, 152), subtitle, fill=(160, 174, 196), font=font_lg)

        # Simulated form fields
        labels = [
            "Country / Territory: United States",
            "Name & Email: Verified (3 trap fields empty)",
            "Account & Region: US West (San Jose)",
            "Billing Address: 303 N Broadway, Billings, MT 59101",
            "Payment Verification: CyberSource Embedded Frame",
        ]
        y = 210
        for idx, line in enumerate(labels):
            draw.rounded_rectangle([84, y, 876, y + 38], radius=6, fill=(16, 20, 29), outline=(42, 50, 68))
            draw.ellipse([98, y + 13, 110, y + 25], fill=accent if idx < 3 else (75, 85, 105))
            draw.text((124, y + 12), line, fill=(210, 218, 232), font=font_lg)
            y += 50

        buf = io.BytesIO()
        img.save(buf, format="PNG")
        return buf.getvalue()
    except Exception:
        # Pure Python valid PNG fallback (320x180 gradient)
        w, h = 320, 180
        raw = bytearray()
        for y in range(h):
            raw.append(0)
            for x in range(w):
                if y < 14:
                    r, g, b = accent
                elif 24 <= y <= 156 and 20 <= x <= 300:
                    r, g, b = 26, 32, 46
                else:
                    r, g, b = 16, 20, 28
                raw.extend((r, g, b))

        def chunk(tag: bytes, data: bytes) -> bytes:
            return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)

        ihdr = struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)
        return (
            b"\x89PNG\r\n\x1a\n"
            + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(bytes(raw), 6))
            + chunk(b"IEND", b"")
        )


MOCK_NOVNC_HTML = """<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<title>Local Mock noVNC Display (:99)</title>
<style>
  html, body { margin:0; height:100%; background:#0f131b; color:#e5eaf3; font-family: ui-sans-serif, -apple-system, sans-serif; display:flex; align-items:center; justify-content:center; }
  .win { width:92%; max-width:920px; border:1px solid #2b3549; border-radius:12px; background:#171d29; overflow:hidden; box-shadow:0 20px 60px rgba(0,0,0,.45); }
  .bar { display:flex; align-items:center; gap:8px; padding:10px 14px; background:#1f2737; border-bottom:1px solid #2b3549; }
  .dot { width:10px; height:10px; border-radius:50%; }
  .url { flex:1; margin-left:8px; padding:5px 10px; border-radius:6px; background:#111621; color:#93a4c0; font-size:12px; font-family: ui-monospace, monospace; }
  .body { padding:26px 28px; }
  .badge { display:inline-block; padding:4px 10px; border-radius:999px; font-size:12px; font-weight:600; background:rgba(24,160,88,.18); color:#36ad6a; border:1px solid rgba(24,160,88,.35); }
  h2 { margin:12px 0 8px; font-size:20px; }
  p { margin:0 0 14px; color:#9aa8c2; font-size:14px; line-height:1.5; }
  .grid { display:grid; grid-template-columns:1fr 1fr; gap:10px; margin-top:14px; }
  .box { padding:12px 14px; border-radius:8px; background:#111621; border:1px solid #263044; font-size:13px; }
  .box b { display:block; color:#eef2fa; margin-bottom:4px; }
  .pulse { display:inline-block; width:8px; height:8px; border-radius:50%; background:#18a058; margin-right:6px; animation: p 1.4s infinite; }
  @keyframes p { 0%,100% { opacity:1; } 50% { opacity:.25; } }
</style>
</head>
<body>
  <div class="win">
    <div class="bar">
      <span class="dot" style="background:#ef4444"></span>
      <span class="dot" style="background:#f59e0b"></span>
      <span class="dot" style="background:#22c55e"></span>
      <span class="url">DISPLAY=:99 · Patchright Chromium (Local Interactive Mock VNC)</span>
    </div>
    <div class="body">
      <span class="badge"><span class="pulse"></span>noVNC Connected (Simulated)</span>
      <h2 id="stage-title">Live Browser Viewport Ready</h2>
      <p id="stage-desc">Use the stage controls above (Start, Pause, Resume, Retry Stage, Skip Stage, Capture Screenshot) to watch the live mock driver progress through each stage and produce milestone screenshots.</p>
      <div class="grid">
        <div class="box"><b>Driver Mode</b>Native Patchright Locators (0 JS eval calls)</div>
        <div class="box"><b>Viewport</b>1280 x 900 · Interactive Takeover Supported</div>
      </div>
    </div>
  </div>
</body>
</html>"""


def _start_mock_novnc_server() -> tuple[ThreadingHTTPServer, int]:
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args: Any) -> None:
            pass

        def do_GET(self) -> None:
            body = MOCK_NOVNC_HTML.encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    port = srv.server_address[1]
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, port


class SimulatedBrowserManager:
    """Interactive multi-session 7-stage simulator so users can test every UI control locally."""

    ACTIVE_STATUSES = ("starting", "running", "awaiting_human", "paused")

    STAGE_INFO = {
        "stage1_basic": ("Form 1: Identity & Email", "Filled country, first/last name, email; verified 3 hidden traps empty"),
        "stage1_captcha": ("Human Verification (hCaptcha)", "Vision solver challenged 3x3 tile grid; awaiting verification"),
        "stage1_email": ("Email Verification Link", "Polled mailhub and navigated to verification URL (query redacted)"),
        "stage2_account": ("Form 2: Account & Home Region", "Filled password, Individual type, tenancy name, US West (San Jose)"),
        "stage2_address": ("Form 2: Billing Address & Phone", "Filled street, city, state, postal code, county, digits-only phone"),
        "stage3_payment": ("Payment Verification (CyberSource)", "Clicked card brand label, typed card details into payment iframe"),
        "stage3_submit": ("Agreement & Trial Submission", "Checked service agreement label and submitted trial request"),
    }

    def __init__(
        self,
        screenshots_dir: Path,
        novnc_url: str,
        on_state: Any,
        *,
        max_concurrent: int = 4,
    ) -> None:
        self.screenshots_dir = screenshots_dir
        self.novnc_url = novnc_url
        self.on_state = on_state
        self.max_concurrent = max(1, int(max_concurrent))
        self._lock = threading.RLock()
        self._sessions: dict[str, dict[str, Any]] = {}
        self._focused_task_id: str = ""

    def _idle_state(self, proxy_url: str = "socks5://127.0.0.1:10808") -> dict[str, Any]:
        return {
            "task_id": "",
            "run_id": "",
            "status": "idle",
            "detail": "Browser idle",
            "current_stage": "",
            "completed_stages": [],
            "stage_states": {},
            "blocker": None,
            "screenshots": [],
            "log": [],
            "updated_at": _utc_iso(),
            "novnc_url": self.novnc_url,
            "display": ":99",
            "proxy_url": proxy_url,
            "filled_fields": [],
            "captcha_present": False,
            "captcha_solved": False,
            "result_summary": "",
            "error": "",
            "has_screenshot": False,
            "latest_screenshot_url": "",
        }

    def _new_stage_states(self) -> dict[str, dict[str, Any]]:
        return {
            s: {
                "id": s,
                "status": "pending",
                "attempts": 0,
                "started_at": None,
                "finished_at": None,
                "duration_ms": None,
                "detail": "",
                "blocker": None,
                "last_error": "",
                "screenshot_ids": [],
            }
            for s in STAGES
        }

    @property
    def _session(self) -> dict[str, Any] | None:
        return self._resolve_session("")

    @property
    def active_task_ids(self) -> list[str]:
        with self._lock:
            return [
                tid
                for tid, sess in self._sessions.items()
                if sess["state"]["status"] in self.ACTIVE_STATUSES
            ]

    @property
    def active_count(self) -> int:
        return len(self.active_task_ids)

    @property
    def active(self) -> bool:
        return self.active_count > 0

    @property
    def can_start_more(self) -> bool:
        return self.active_count < self.max_concurrent

    @property
    def active_task_id(self) -> str:
        with self._lock:
            if (
                self._focused_task_id
                and self._focused_task_id in self._sessions
                and self._sessions[self._focused_task_id]["state"]["status"] in self.ACTIVE_STATUSES
            ):
                return self._focused_task_id
            for tid, sess in self._sessions.items():
                if sess["state"]["status"] in self.ACTIVE_STATUSES:
                    return tid
            return ""

    def has_session(self, task_id: str) -> bool:
        with self._lock:
            sess = self._sessions.get(task_id)
            if not sess:
                return False
            if sess["state"]["status"] in self.ACTIVE_STATUSES:
                return True
            t = sess.get("thread")
            return bool(t is not None and t.is_alive())

    def _resolve_session(self, task_id: str = "") -> dict[str, Any] | None:
        with self._lock:
            if task_id:
                return self._sessions.get(task_id)
            if self._focused_task_id and self._focused_task_id in self._sessions:
                return self._sessions[self._focused_task_id]
            for sess in self._sessions.values():
                if sess["state"]["status"] in self.ACTIVE_STATUSES:
                    return sess
            if self._sessions:
                return list(self._sessions.values())[-1]
            return None

    def _copy_state(self, state: dict[str, Any]) -> dict[str, Any]:
        return {
            **state,
            "completed_stages": list(state["completed_stages"]),
            "stage_states": {k: dict(v) for k, v in state["stage_states"].items()},
            "screenshots": list(state["screenshots"]),
            "log": list(state["log"][-150:]),
        }

    def _publish(self, sess: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            sess["state"]["updated_at"] = _utc_iso()
            snap = self._copy_state(sess["state"])
        if self.on_state:
            self.on_state(snap)
        return snap

    def _log(self, sess: dict[str, Any], level: str, stage: str, message: str, screenshot_id: str = "") -> None:
        with self._lock:
            sess["state"]["log"].append(
                {
                    "at": _utc_iso(),
                    "level": level,
                    "stage": stage,
                    "message": message,
                    "screenshot_id": screenshot_id,
                }
            )
            sess["state"]["log"] = sess["state"]["log"][-150:]
        self._publish(sess)

    def _save_shot(
        self,
        sess: dict[str, Any],
        stage: str,
        label: str,
        caption: str,
        accent: tuple[int, int, int] = (24, 160, 88),
    ) -> dict[str, Any]:
        with self._lock:
            sess["shot_seq"] += 1
            seq = sess["shot_seq"]
            tid = sess["state"]["task_id"]
            rid = sess["state"]["run_id"]
            proxy = sess["state"].get("proxy_url") or "direct"
        d = self.screenshots_dir / tid / rid
        d.mkdir(parents=True, exist_ok=True)
        fname = f"{seq:02d}_{stage}_{label}.png"
        png = _make_demo_png(f"[{stage}] {caption}", f"Task {tid} · Proxy {proxy} · {_utc_iso()}", accent=accent)
        (d / fname).write_bytes(png)
        (self.screenshots_dir / f"{tid}.png").write_bytes(png)
        meta = {
            "id": f"shot-{seq:02d}",
            "filename": fname,
            "stage": stage,
            "label": label,
            "caption": caption,
            "taken_at": _utc_iso(),
            "url": f"/api/screenshots/{tid}/{rid}/{fname}",
        }
        with self._lock:
            sess["state"]["screenshots"].append(meta)
            sess["state"]["has_screenshot"] = True
            sess["state"]["latest_screenshot_url"] = meta["url"]
            if stage in sess["state"]["stage_states"]:
                sess["state"]["stage_states"][stage]["screenshot_ids"].append(meta["id"])
        self._publish(sess)
        return meta

    def _create_session_entry(self, task_id: str, state: dict[str, Any]) -> dict[str, Any]:
        sess: dict[str, Any] = {
            "task_id": task_id,
            "state": state,
            "stop_ev": threading.Event(),
            "wake_ev": threading.Event(),
            "action": None,
            "thread": None,
            "shot_seq": 0,
        }
        with self._lock:
            self._sessions[task_id] = sess
        return sess

    def seed_blocked_snapshot(
        self,
        task_id: str,
        run_id: str,
        *,
        proxy_url: str = "socks5://127.0.0.1:10808",
        focus: bool = True,
    ) -> dict[str, Any]:
        """Pre-load a realistic blocked session snapshot at stage1_captcha."""
        stage_states = self._new_stage_states()
        stage_states["stage1_basic"].update(
            {
                "status": "completed",
                "attempts": 1,
                "started_at": _utc_iso(),
                "finished_at": _utc_iso(),
                "duration_ms": 3420,
                "detail": "Form 1 fields filled and 3 trap inputs verified empty",
            }
        )
        stage_states["stage1_captcha"].update(
            {
                "status": "awaiting_human",
                "attempts": 2,
                "started_at": _utc_iso(),
                "detail": "hCaptcha vision solver exhausted 2 attempts",
            }
        )
        state = self._idle_state(proxy_url=proxy_url)
        state.update(
            {
                "task_id": task_id,
                "run_id": run_id,
                "status": "awaiting_human",
                "current_stage": "stage1_captcha",
                "completed_stages": ["stage1_basic"],
                "stage_states": stage_states,
                "detail": "Blocked at stage1_captcha: hCaptcha requires operator review or retry",
                "captcha_present": True,
                "filled_fields": ["first_name", "last_name", "email"],
            }
        )
        sess = self._create_session_entry(task_id, state)
        if focus:
            with self._lock:
                self._focused_task_id = task_id
        s1 = self._save_shot(sess, "stage1_basic", "filled", "Stage 1 Identity Filled (3 traps empty)", (24, 160, 88))
        s2 = self._save_shot(sess, "stage1_captcha", "blocked", "hCaptcha Challenge Awaiting Review", (245, 158, 11))
        blocker = {
            "stage": "stage1_captcha",
            "reason": "hCaptcha image challenge was not accepted after 2 automated rounds.",
            "hint": "Complete the challenge in Live VNC then click Resume & Advance, or click Retry Stage.",
            "screenshot_id": s2["id"],
            "screenshot_url": s2["url"],
            "occurred_at": _utc_iso(),
        }
        with self._lock:
            sess["state"]["blocker"] = blocker
            sess["state"]["stage_states"]["stage1_captcha"]["blocker"] = blocker
        self._log(sess, "info", "stage1_basic", f"Launched Chromium driver via proxy {proxy_url or 'direct'}")
        self._log(sess, "info", "stage1_basic", "Selected country United States and typed identity fields via native locators", s1["id"])
        self._log(sess, "success", "stage1_basic", "Verified 3 hidden trap inputs remain empty; Stage 1 basic completed")
        self._log(sess, "info", "stage1_captcha", "Detected hCaptcha checkbox; challenge frame opened with 9 tiles")
        self._log(sess, "warn", "stage1_captcha", "Vision solver round 2/2 rejected by hCaptcha; pausing for operator", s2["id"])
        snap = self._publish(sess)

        t = threading.Thread(
            target=self._run_loop,
            args=(sess, STAGES.index("stage1_captcha"), {}, True),
            daemon=True,
        )
        sess["thread"] = t
        t.start()
        return snap

    def seed_paused_address_snapshot(
        self,
        task_id: str,
        run_id: str,
        *,
        proxy_url: str = "socks5://127.0.0.1:10820",
        focus: bool = False,
    ) -> dict[str, Any]:
        """Pre-load a second concurrent session paused at stage2_address on a different proxy."""
        stage_states = self._new_stage_states()
        for done_stage, dur in (
            ("stage1_basic", 2950),
            ("stage1_captcha", 6100),
            ("stage1_email", 4200),
            ("stage2_account", 3380),
        ):
            stage_states[done_stage].update(
                {
                    "status": "completed",
                    "attempts": 1,
                    "started_at": _utc_iso(),
                    "finished_at": _utc_iso(),
                    "duration_ms": dur,
                    "detail": self.STAGE_INFO[done_stage][1],
                }
            )
        stage_states["stage2_address"].update(
            {
                "status": "paused",
                "attempts": 1,
                "started_at": _utc_iso(),
                "detail": "Paused at stage2_address for operator address review",
            }
        )
        state = self._idle_state(proxy_url=proxy_url)
        state.update(
            {
                "task_id": task_id,
                "run_id": run_id,
                "status": "paused",
                "current_stage": "stage2_address",
                "completed_stages": ["stage1_basic", "stage1_captcha", "stage1_email", "stage2_account"],
                "stage_states": stage_states,
                "detail": "Paused at stage2_address: awaiting operator confirmation before billing Continue",
                "captcha_present": False,
                "captcha_solved": True,
                "filled_fields": ["first_name", "last_name", "email", "account_name", "address_line1", "city"],
            }
        )
        sess = self._create_session_entry(task_id, state)
        if focus:
            with self._lock:
                self._focused_task_id = task_id
        s1 = self._save_shot(sess, "stage2_account", "done", "Stage 2 Account & Region Completed", (24, 160, 88))
        s2 = self._save_shot(sess, "stage2_address", "paused", "Paused at Billing Address & Phone", (59, 130, 246))
        blocker = {
            "stage": "stage2_address",
            "reason": "Paused by operator at billing address checkpoint.",
            "hint": "Confirm street, postal code, and digits-only phone in Live VNC, then click Resume.",
            "screenshot_id": s2["id"],
            "screenshot_url": s2["url"],
            "occurred_at": _utc_iso(),
        }
        with self._lock:
            sess["state"]["blocker"] = blocker
            sess["state"]["stage_states"]["stage2_address"]["blocker"] = blocker
        self._log(sess, "info", "stage1_basic", f"Launched Chromium driver via proxy {proxy_url or 'direct'}")
        self._log(sess, "success", "stage1_captcha", "hCaptcha solved via shared vision solver")
        self._log(sess, "success", "stage2_account", "Filled account name and selected US West (Phoenix)", s1["id"])
        self._log(sess, "warn", "stage2_address", "Paused at billing address form for operator review", s2["id"])
        snap = self._publish(sess)

        t = threading.Thread(
            target=self._run_loop,
            args=(sess, STAGES.index("stage2_address"), {}, True),
            daemon=True,
        )
        sess["thread"] = t
        t.start()
        return snap

    def start(
        self,
        task_id: str,
        profile: dict[str, Any],
        *,
        card: dict[str, Any] | None = None,
        options: dict[str, Any] | None = None,
        proxy_url: str | None = None,
        start_stage: str = "",
        run_id: str = "",
    ) -> dict[str, Any]:
        with self._lock:
            other_active = sum(
                1
                for tid, s in self._sessions.items()
                if tid != task_id and s["state"]["status"] in self.ACTIVE_STATUSES
            )
            if other_active >= self.max_concurrent:
                raise RuntimeError(
                    f"maximum concurrent browser sessions ({self.max_concurrent}) reached"
                )
        if task_id in self._sessions:
            self.stop(task_id=task_id)

        stage_states = self._new_stage_states()
        start_idx = STAGES.index(start_stage) if start_stage in STAGES else 0
        for s in STAGES[:start_idx]:
            stage_states[s]["status"] = "completed"

        state = self._idle_state(proxy_url=proxy_url or "")
        state.update(
            {
                "task_id": task_id,
                "run_id": run_id or f"run-{secrets.token_hex(4)}",
                "status": "running",
                "current_stage": STAGES[start_idx],
                "completed_stages": list(STAGES[:start_idx]),
                "stage_states": stage_states,
                "proxy_url": proxy_url or "",
                "detail": f"Starting simulated driver at {STAGES[start_idx]}",
            }
        )
        sess = self._create_session_entry(task_id, state)
        with self._lock:
            self._focused_task_id = task_id
        snap = self._publish(sess)
        t = threading.Thread(
            target=self._run_loop,
            args=(sess, start_idx, dict(options or {}), False),
            daemon=True,
        )
        sess["thread"] = t
        t.start()
        return snap

    def _run_loop(
        self,
        sess: dict[str, Any],
        start_idx: int,
        options: dict[str, Any],
        wait_first: bool = False,
    ) -> None:
        idx = start_idx
        stop_ev: threading.Event = sess["stop_ev"]
        if wait_first:
            idx = self._wait_operator_command(sess, idx)
        else:
            self._log(
                sess,
                "info",
                STAGES[idx],
                f"Started native driver session (proxy={sess['state']['proxy_url'] or 'direct'})",
            )
        while idx < len(STAGES) and not stop_ev.is_set():
            stage = STAGES[idx]
            title, desc = self.STAGE_INFO[stage]
            t0 = time.monotonic()
            with self._lock:
                st = sess["state"]["stage_states"][stage]
                st["status"] = "running"
                st["attempts"] += 1
                st["started_at"] = _utc_iso()
                st["blocker"] = None
                st["detail"] = f"Running {title}"
                sess["state"]["current_stage"] = stage
                sess["state"]["status"] = "running"
                sess["state"]["blocker"] = None
                sess["state"]["detail"] = f"Running {stage}: {title}"
            self._publish(sess)
            self._log(sess, "info", stage, f"Executing {title} via native Playwright locators")

            # Simulate step work (~1.8s) while checking pause/stop
            paused = False
            for _ in range(18):
                if stop_ev.is_set():
                    return
                if sess["action"] and sess["action"][0] == "pause":
                    sess["action"] = None
                    paused = True
                    break
                time.sleep(0.1)

            if paused:
                shot = self._save_shot(sess, stage, "paused", f"Paused at {title}", (245, 158, 11))
                blocker = {
                    "stage": stage,
                    "reason": "Paused by operator.",
                    "hint": "Inspect the live browser view, then click Resume, Retry Stage, or Skip Stage.",
                    "screenshot_id": shot["id"],
                    "screenshot_url": shot["url"],
                    "occurred_at": _utc_iso(),
                }
                with self._lock:
                    sess["state"]["status"] = "paused"
                    sess["state"]["detail"] = f"Paused at {stage}"
                    sess["state"]["blocker"] = blocker
                    sess["state"]["stage_states"][stage]["status"] = "paused"
                    sess["state"]["stage_states"][stage]["blocker"] = blocker
                self._log(sess, "warn", stage, f"Stage {stage} interrupted and paused by operator", shot["id"])
                idx = self._wait_operator_command(sess, idx)
                continue

            # Simulate a realistic human checkpoint if auto_solve_captcha is disabled
            if stage == "stage1_captcha" and not options.get("auto_solve_captcha", True):
                shot = self._save_shot(sess, stage, "awaiting", "Waiting for manual hCaptcha", (245, 158, 11))
                blocker = {
                    "stage": stage,
                    "reason": "Auto CAPTCHA solver is disabled for this task.",
                    "hint": "Solve hCaptcha in Live VNC then click Resume & Advance (or Skip Stage).",
                    "screenshot_id": shot["id"],
                    "screenshot_url": shot["url"],
                    "occurred_at": _utc_iso(),
                }
                with self._lock:
                    sess["state"]["status"] = "awaiting_human"
                    sess["state"]["detail"] = "Waiting for manual hCaptcha completion"
                    sess["state"]["blocker"] = blocker
                    sess["state"]["stage_states"][stage]["status"] = "awaiting_human"
                    sess["state"]["stage_states"][stage]["blocker"] = blocker
                self._log(sess, "warn", stage, "Paused at hCaptcha checkpoint (auto_solve_captcha=false)", shot["id"])
                idx = self._wait_operator_command(sess, idx)
                continue

            shot = self._save_shot(sess, stage, "done", f"Completed {title}", (24, 160, 88))
            dur = int((time.monotonic() - t0) * 1000)
            with self._lock:
                st = sess["state"]["stage_states"][stage]
                st["status"] = "completed"
                st["finished_at"] = _utc_iso()
                st["duration_ms"] = dur
                st["detail"] = desc
                if stage not in sess["state"]["completed_stages"]:
                    sess["state"]["completed_stages"].append(stage)
            self._log(sess, "success", stage, f"{desc} ({dur}ms)", shot["id"])
            idx += 1

        if not stop_ev.is_set():
            with self._lock:
                sess["state"]["status"] = "completed"
                sess["state"]["detail"] = "All 7 registration stages completed successfully"
                sess["state"]["result_summary"] = "Simulated registration submitted and verified"
                sess["state"]["blocker"] = None
            self._log(sess, "success", "stage3_submit", "Workflow finished cleanly. Browser kept alive for inspection.")

    def _wait_operator_command(self, sess: dict[str, Any], cur_idx: int) -> int:
        stop_ev: threading.Event = sess["stop_ev"]
        wake_ev: threading.Event = sess["wake_ev"]
        while not stop_ev.is_set():
            wake_ev.wait(timeout=0.2)
            wake_ev.clear()
            act = sess["action"]
            if not act:
                continue
            sess["action"] = None
            kind, arg = act
            if kind == "resume":
                if arg:  # advance
                    s = STAGES[cur_idx]
                    with self._lock:
                        sess["state"]["stage_states"][s]["status"] = "completed"
                        if s not in sess["state"]["completed_stages"]:
                            sess["state"]["completed_stages"].append(s)
                    self._log(sess, "info", s, f"Operator resumed and advanced past {s}")
                    return cur_idx + 1
                self._log(sess, "info", STAGES[cur_idx], f"Operator resumed {STAGES[cur_idx]}")
                return cur_idx
            if kind == "retry":
                target = arg if arg in STAGES else STAGES[cur_idx]
                self._log(sess, "info", target, f"Operator triggered Retry Stage for {target}")
                return STAGES.index(target)
            if kind == "skip":
                s = arg if arg in STAGES else STAGES[cur_idx]
                with self._lock:
                    sess["state"]["stage_states"][s]["status"] = "skipped"
                    if s not in sess["state"]["completed_stages"]:
                        sess["state"]["completed_stages"].append(s)
                self._log(sess, "warn", s, f"Operator skipped {s} and advanced to next stage")
                return min(len(STAGES), STAGES.index(s) + 1)
        return len(STAGES)

    def focus(self, task_id: str) -> dict[str, Any]:
        with self._lock:
            sess = self._sessions.get(task_id)
            if sess is None:
                raise KeyError(f"browser session not found: {task_id}")
            self._focused_task_id = task_id
            return self._copy_state(sess["state"])

    def pause(self, task_id: str = "") -> dict[str, Any]:
        sess = self._resolve_session(task_id)
        if sess is None:
            return self.snapshot(task_id)
        sess["action"] = ("pause", None)
        sess["wake_ev"].set()
        return self.snapshot(sess["task_id"])

    def resume(self, advance: bool = False, task_id: str = "") -> dict[str, Any]:
        sess = self._resolve_session(task_id)
        if sess is None:
            return self.snapshot(task_id)
        sess["action"] = ("resume", advance)
        sess["wake_ev"].set()
        return self.snapshot(sess["task_id"])

    def retry_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        sess = self._resolve_session(task_id)
        if sess is None:
            return self.snapshot(task_id)
        sess["action"] = ("retry", stage_id)
        sess["wake_ev"].set()
        return self.snapshot(sess["task_id"])

    def skip_stage(self, stage_id: str = "", task_id: str = "") -> dict[str, Any]:
        sess = self._resolve_session(task_id)
        if sess is None:
            return self.snapshot(task_id)
        sess["action"] = ("skip", stage_id)
        sess["wake_ev"].set()
        return self.snapshot(sess["task_id"])

    def take_milestone_screenshot(
        self,
        label: str = "manual",
        caption: str = "",
        task_id: str = "",
    ) -> dict[str, Any] | None:
        sess = self._resolve_session(task_id)
        if sess is None or not sess["state"].get("task_id"):
            return None
        stage = sess["state"].get("current_stage") or "stage1_basic"
        shot = self._save_shot(sess, stage, label, caption or "Manual Operator Snapshot", (59, 130, 246))
        self._log(sess, "info", stage, f"Captured manual snapshot ({shot['filename']})", shot["id"])
        return shot

    def provide_verification_link(self, url: str, task_id: str = "") -> bool:
        sess = self._resolve_session(task_id)
        if sess is None:
            return False
        self._log(sess, "info", "stage1_email", "Operator supplied manual verification link (query string redacted)")
        self.resume(advance=True, task_id=sess["task_id"])
        return True

    def _stop_one(self, sess: dict[str, Any]) -> dict[str, Any]:
        sess["stop_ev"].set()
        sess["wake_ev"].set()
        t = sess.get("thread")
        if t and t.is_alive() and t is not threading.current_thread():
            t.join(timeout=3.0)
        with self._lock:
            if sess["state"]["task_id"] and sess["state"]["status"] not in ("completed", "failed", "stopped"):
                sess["state"]["status"] = "stopped"
                sess["state"]["detail"] = "Stopped by operator"
        return self._publish(sess)

    def stop(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            with self._lock:
                sess = self._sessions.get(task_id)
            if sess is None:
                return self.snapshot(task_id)
            snap = self._stop_one(sess)
            with self._lock:
                if self._focused_task_id == task_id:
                    for tid, s in self._sessions.items():
                        if tid != task_id and s["state"]["status"] in self.ACTIVE_STATUSES:
                            self._focused_task_id = tid
                            break
            return snap

        with self._lock:
            sessions = list(self._sessions.values())
        for sess in sessions:
            self._stop_one(sess)
        return self.snapshot()

    def screenshot_bytes(self, task_id: str = "") -> bytes | None:
        eff_tid = task_id or self._focused_task_id
        p = self.screenshots_dir / f"{eff_tid}.png" if eff_tid else None
        if p and p.is_file():
            return p.read_bytes()
        return None

    def snapshot(self, task_id: str = "") -> dict[str, Any]:
        if task_id:
            with self._lock:
                sess = self._sessions.get(task_id)
                return self._copy_state(sess["state"]) if sess is not None else self._idle_state()
        sess = self._resolve_session("")
        with self._lock:
            return self._copy_state(sess["state"]) if sess is not None else self._idle_state()

    def sessions_snapshot(self) -> list[dict[str, Any]]:
        with self._lock:
            items = list(self._sessions.items())
            focused_id = self._focused_task_id
            active_snaps: list[dict[str, Any]] = []
            inactive_snaps: list[dict[str, Any]] = []
            for tid, sess in items:
                snap = self._copy_state(sess["state"])
                snap["focused"] = tid == focused_id
                if snap.get("status") in self.ACTIVE_STATUSES:
                    active_snaps.append(snap)
                else:
                    inactive_snaps.append(snap)
        active_snaps.sort(key=lambda s: str(s.get("updated_at") or ""), reverse=True)
        active_snaps.sort(key=lambda s: 0 if s.get("focused") else 1)
        inactive_snaps.sort(key=lambda s: str(s.get("updated_at") or ""), reverse=True)
        return (active_snaps + inactive_snaps)[:10]


def seed_mock_data(engine: TaskEngine, browser: SimulatedBrowserManager) -> None:
    # 1. Cards
    c1 = engine.cards.add_card(
        {
            "label": "US Visa Corporate (Primary)",
            "cardholder_name": "Alex Rivera",
            "brand": "visa",
            "number": "4111111111111111",
            "cvv": "123",
            "expiry": "10/2029",
            "notes": "Billing matches Montana address",
        }
    )
    c2 = engine.cards.add_card(
        {
            "label": "US Mastercard Debit",
            "cardholder_name": "Claire Chen",
            "brand": "mastercard",
            "number": "5555555555554444",
            "cvv": "456",
            "expiry": "06/2028",
            "notes": "San Jose backup card",
        }
    )
    c3 = engine.cards.add_card(
        {
            "label": "Amex Platinum",
            "cardholder_name": "Kenji Sato",
            "brand": "amex",
            "number": "378282246310005",
            "cvv": "7890",
            "expiry": "03/2030",
            "notes": "Tokyo region experiments",
        }
    )

    # 2. Addresses
    a1 = engine.add_address(
        {
            "label": "Billings MT (Primary)",
            "country": "United States",
            "address_line1": "303 N Broadway",
            "city": "Billings",
            "state_province": "Montana",
            "postal_code": "59101",
            "county": "Yellowstone County",
            "notes": "Zero sales tax state",
        }
    )
    a2 = engine.add_address(
        {
            "label": "San Jose CA Office",
            "country": "United States",
            "address_line1": "200 S Market St",
            "address_line2": "Suite 410",
            "city": "San Jose",
            "state_province": "California",
            "postal_code": "95113",
            "county": "Santa Clara",
        }
    )
    a3 = engine.add_address(
        {
            "label": "Tokyo Shibuya",
            "country": "Japan",
            "address_line1": "2-24-12 Shibuya",
            "city": "Tokyo",
            "state_province": "Tokyo",
            "postal_code": "150-6115",
        }
    )

    # 3. Phones
    p1 = engine.add_phone({"label": "MT Primary Mobile", "number": "14062080550", "status": "active", "notes": "US T-Mobile"})
    p2 = engine.add_phone({"label": "CA Backup Line", "number": "14085550199", "status": "active", "notes": "Google Voice"})
    p3 = engine.add_phone({"label": "JP Virtual Line", "number": "819012345678", "status": "used", "notes": "Used on JP test"})

    # 4. Emails
    e1 = engine.add_email({"label": "Primary Gmail (Mailhub)", "address": "alex.demo@gmail.com", "provider": "gmail", "status": "active"})
    e2 = engine.add_email({"label": "NodeSeek Relay #1", "address": "cloud01@nodeseek.org", "provider": "nodeseek", "status": "active"})
    e3 = engine.add_email({"label": "NodeSeek Relay #2", "address": "tokyo02@nodeseek.org", "provider": "nodeseek", "status": "active"})
    e4 = engine.add_email({"label": "Archive Inbox", "address": "legacy@example.com", "provider": "custom", "status": "retired"})

    # 5. Multi-group Presets (complete 2-form + card_id)
    pr1 = engine.create_preset(
        {
            "name": "US West San Jose · Primary Pack",
            "description": "Complete 2-form US West setup with Montana billing & Visa 1111",
            "address_id": a1["id"],
            "phone_id": p1["id"],
            "email_id": e1["id"],
            "card_id": c1["id"],
            "proxy_url": "socks5://127.0.0.1:10808",
            "profile": {
                "first_name": "Alex",
                "last_name": "Rivera",
                "account_name": "alex-sjc-01",
                "home_region": "US West (San Jose)",
                "password": "Demo!Password#2026A",
            },
        }
    )
    pr2 = engine.create_preset(
        {
            "name": "US West Phoenix · Backup Pack",
            "description": "California billing + Mastercard 4444 + NodeSeek mail",
            "address_id": a2["id"],
            "phone_id": p2["id"],
            "email_id": e2["id"],
            "card_id": c2["id"],
            "proxy_url": "socks5://127.0.0.1:10820",
            "profile": {
                "first_name": "Claire",
                "last_name": "Chen",
                "account_name": "claire-phx-02",
                "home_region": "US West (Phoenix)",
                "password": "Demo!Password#2026B",
            },
        }
    )
    pr3 = engine.create_preset(
        {
            "name": "Japan East Tokyo · Amex Pack",
            "description": "Tokyo region + Amex 0005 + Direct proxy",
            "address_id": a3["id"],
            "phone_id": p3["id"],
            "email_id": e3["id"],
            "card_id": c3["id"],
            "proxy_url": "",
            "profile": {
                "first_name": "Kenji",
                "last_name": "Sato",
                "account_name": "kenji-nrt-03",
                "home_region": "Japan East (Tokyo)",
                "password": "Demo!Password#2026C",
            },
        }
    )

    # 6. Tasks in diverse states
    t_blocked = engine.create_task_from_preset(
        pr1["id"],
        {"name": "San Jose #01 (Live Blocked Demo)"},
    )
    t_daily = engine.create_task_from_preset(
        pr2["id"],
        {
            "name": "Phoenix Daily Retry (08:00 UTC)",
            "schedule": {"enabled": True, "mode": "daily", "daily_time": "08:00"},
        },
    )
    t_interval = engine.create_task_from_preset(
        pr3["id"],
        {
            "name": "Tokyo Scheduled Check (Every 60m)",
            "schedule": {"enabled": True, "mode": "interval", "interval_minutes": 60, "max_runs": 5},
        },
    )
    run_at = (datetime.now(timezone.utc) + timedelta(hours=2)).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    engine.create_task_from_preset(
        pr1["id"],
        {
            "name": "San Jose #02 (One-Time Tonight)",
            "schedule": {"enabled": True, "mode": "once", "run_at": run_at},
        },
    )

    # Seed 2 concurrent live sessions so multi-session switching is immediately visible in Live Workspace:
    # 1) Task #1 (t_blocked) blocked at stage1_captcha on proxy 10808 (focused)
    # 2) Task #2 (t_daily) paused at stage2_address on proxy 10820
    run_id_1 = "run-demo-blocked-01"
    run_id_2 = "run-demo-paused-02"
    with engine._lock:
        engine._tasks[t_blocked["id"]]["last_run_id"] = run_id_1
        engine._tasks[t_blocked["id"]]["runs"].insert(
            0,
            {
                "run_id": run_id_1,
                "trigger": "manual",
                "status": "awaiting_human",
                "started_at": _utc_iso(),
                "finished_at": None,
                "current_stage": "stage1_captcha",
                "completed_stages": ["stage1_basic"],
                "stage_states": {},
                "blocker": None,
                "result_summary": "",
                "error": "",
                "logs": [],
                "screenshots": [],
            },
        )
        engine._save_state()
    browser.seed_blocked_snapshot(
        t_blocked["id"],
        run_id_1,
        proxy_url="socks5://127.0.0.1:10808",
        focus=True,
    )

    # Seed a completed historical run on t_daily first, then insert its active paused run on top
    hist_rid = "run-demo-hist-01"
    hist_dir = browser.screenshots_dir / t_daily["id"] / hist_rid
    hist_dir.mkdir(parents=True, exist_ok=True)
    h1_name = "01_stage1_basic_done.png"
    h2_name = "02_stage3_payment_done.png"
    (hist_dir / h1_name).write_bytes(_make_demo_png("[stage1_basic] Identity Verified", "Historical Completed Run"))
    (hist_dir / h2_name).write_bytes(_make_demo_png("[stage3_payment] CyberSource Success", "Card ****4444 verified"))
    with engine._lock:
        engine._tasks[t_daily["id"]]["runs"].insert(
            0,
            {
                "run_id": hist_rid,
                "trigger": "scheduled",
                "status": "completed",
                "started_at": _utc_iso(),
                "finished_at": _utc_iso(),
                "current_stage": "stage3_submit",
                "completed_stages": list(STAGES),
                "stage_states": {s: {"id": s, "status": "completed", "attempts": 1, "duration_ms": 2100} for s in STAGES},
                "blocker": None,
                "result_summary": "All 7 stages completed cleanly",
                "error": "",
                "logs": [
                    {"at": _utc_iso(), "level": "info", "stage": "stage1_basic", "message": "Filled identity fields via native Playwright locators"},
                    {"at": _utc_iso(), "level": "success", "stage": "stage1_captcha", "message": "hCaptcha solved in 1 round via vision solver"},
                    {"at": _utc_iso(), "level": "success", "stage": "stage3_payment", "message": "Selected Mastercard label[for=card_type_002] and verified card ****4444"},
                    {"at": _utc_iso(), "level": "success", "stage": "stage3_submit", "message": "Account provisioning confirmed"},
                ],
                "screenshots": [
                    {
                        "id": "shot-01",
                        "filename": h1_name,
                        "stage": "stage1_basic",
                        "label": "done",
                        "caption": "Stage 1 Identity Verified",
                        "taken_at": _utc_iso(),
                        "url": f"/api/screenshots/{t_daily['id']}/{hist_rid}/{h1_name}",
                    },
                    {
                        "id": "shot-02",
                        "filename": h2_name,
                        "stage": "stage3_payment",
                        "label": "done",
                        "caption": "CyberSource Verification Passed",
                        "taken_at": _utc_iso(),
                        "url": f"/api/screenshots/{t_daily['id']}/{hist_rid}/{h2_name}",
                    },
                ],
            },
        )
        engine._tasks[t_daily["id"]]["last_run_id"] = run_id_2
        engine._tasks[t_daily["id"]]["runs"].insert(
            0,
            {
                "run_id": run_id_2,
                "trigger": "manual",
                "status": "paused",
                "started_at": _utc_iso(),
                "finished_at": None,
                "current_stage": "stage2_address",
                "completed_stages": ["stage1_basic", "stage1_captcha", "stage1_email", "stage2_account"],
                "stage_states": {},
                "blocker": None,
                "result_summary": "",
                "error": "",
                "logs": [],
                "screenshots": [],
            },
        )
        engine._save_state()
    browser.seed_paused_address_snapshot(
        t_daily["id"],
        run_id_2,
        proxy_url="socks5://127.0.0.1:10820",
        focus=False,
    )
    _seed_run_history(engine, [t_blocked, t_daily, t_interval])


def _seed_run_history(engine: TaskEngine, tasks: list[dict[str, Any]]) -> None:
    """Fill the history page with ~120 archived runs over the past 30 days (deterministic)."""
    import random

    rng = random.Random(20261207)
    deleted = [
        {"id": "deleted-a1", "name": "Frankfurt Trial", "country": "Germany", "home_region": "Germany Central (Frankfurt)", "proxy": "", "email": "lena.k@nodeseek.org", "address": "Hauptstrasse 12, Frankfurt, Hessen"},
        {"id": "deleted-b2", "name": "Seoul Retry", "country": "South Korea", "home_region": "South Korea Central (Seoul)", "proxy": "http://127.0.0.1:10809", "email": "minjun.p@nodeseek.org", "address": "21 Sejong-daero, Seoul, Seoul"},
    ]
    owners = [
        {
            "id": t["id"],
            "name": t["name"],
            "country": t["profile"].get("country", ""),
            "home_region": t["profile"].get("home_region", ""),
            "proxy": "socks5://127.0.0.1:10808" if i != 2 else "",
            "email": t["profile"].get("email", ""),
            "address": address_label(t["profile"]),
        }
        for i, t in enumerate(tasks)
    ] + deleted
    failure_stages = ["stage1_captcha", "stage1_captcha", "stage1_email", "stage2_address", "stage3_payment", "stage3_payment"]
    errors = {
        "stage1_captcha": "hCaptcha image challenge was not accepted after 2 automated rounds",
        "stage1_email": "Verification mail did not arrive within 10 minutes",
        "stage2_address": "Continue stayed disabled: postal code rejected",
        "stage3_payment": "Payment frame returned #ps-error-close-button (card declined)",
    }
    now = datetime.now(timezone.utc)
    rows: list[dict[str, Any]] = []
    for i in range(120):
        owner = rng.choice(owners)
        started = now - timedelta(days=rng.uniform(0.2, 30), minutes=rng.uniform(0, 600))
        roll = rng.random()
        if roll < 0.42:
            status, stop_at = "completed", len(STAGES)
        elif roll < 0.8:
            status, stop_at = "failed", STAGES.index(rng.choice(failure_stages))
        else:
            status, stop_at = "stopped", rng.randint(0, len(STAGES) - 1)
        stage_ms = {s: rng.randint(4_000, 95_000) for s in STAGES[:stop_at]}
        if stop_at < len(STAGES):
            stage_ms[STAGES[stop_at]] = rng.randint(8_000, 160_000)
        total_ms = sum(stage_ms.values()) + rng.randint(2_000, 9_000)
        current = STAGES[min(stop_at, len(STAGES) - 1)]
        rows.append({
            "run_id": f"run-demo-arch-{i:03d}",
            "task_id": owner["id"],
            "task_name": owner["name"],
            "task_exists": False,
            "trigger": rng.choice(["manual", "manual", "scheduled", "scheduled", "retry"]),
            "start_stage": "stage1_basic",
            "status": status,
            "current_stage": current,
            "completed_stages": list(STAGES[:stop_at]),
            "blocker_stage": current if status == "failed" else "",
            "error": errors.get(current, "Session ended unexpectedly") if status == "failed" else "",
            "result_summary": "All 7 stages completed cleanly" if status == "completed" else "",
            "started_at": started.isoformat().replace("+00:00", "Z"),
            "finished_at": (started + timedelta(milliseconds=total_ms)).isoformat().replace("+00:00", "Z"),
            "duration_ms": total_ms,
            "stage_ms": stage_ms,
            "log_count": rng.randint(20, 150),
            "screenshot_count": rng.randint(0, 6),
            "preset_id": "",
            "country": owner["country"],
            "home_region": owner["home_region"],
            "email": owner["email"],
            "address": owner["address"],
            "account_type": "Individual",
            "proxy": owner["proxy"],
            "card_brand": rng.choice(["visa", "mastercard", "amex"]),
        })
    rows.sort(key=lambda r: r["started_at"], reverse=True)
    with engine._lock:
        engine._run_archive = rows
        engine._save_state()


def main() -> int:
    import tempfile

    parser = argparse.ArgumentParser(description="Run local selfhost-helper demo with mock data")
    parser.add_argument("--port", type=int, default=8098)
    parser.add_argument("--password", default="demo123456")
    parser.add_argument("--data-dir", default=str(Path(tempfile.gettempdir()) / "selfhost-helper-demo"))
    args = parser.parse_args()

    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s level=%(levelname)s logger=%(name)s msg=%(message)s",
    )

    data_dir = Path(args.data_dir)
    if data_dir.exists():
        shutil.rmtree(data_dir)
    data_dir.mkdir(parents=True, exist_ok=True)

    novnc_srv, novnc_port = _start_mock_novnc_server()

    cfg = load_config(
        {
            "SELFHOST_LISTEN": f"127.0.0.1:{args.port}",
            "SELFHOST_PASSWORD": args.password,
            "SELFHOST_ADMIN_PASSWORD": args.password,
            "SELFHOST_DATA_DIR": str(data_dir),
            "SELFHOST_NOVNC_URL": f"http://127.0.0.1:{novnc_port}/vnc.html",
            "SELFHOST_BROWSER_PROXY_URL": "socks5://127.0.0.1:10808",
        }
    )

    store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
    cards = CardVault(store)
    resources = ResourceVault(store)
    engine = TaskEngine(cfg, store, cards, resources=resources)
    # 验证码求解设置页可用（演示环境没有真实接口，填好 Base URL / Key 后即可拉取模型列表）
    engine.set_solver_settings(
        SolverSettings(store, cfg, CaptchaSolver(CaptchaBridge(), VisionClient("", "", "")))
    )
    browser = SimulatedBrowserManager(
        cfg.data_dir / "screenshots",
        novnc_url="/novnc/vnc.html?autoconnect=1",
        on_state=engine.on_browser_state,
    )
    engine.set_browser(browser)
    seed_mock_data(engine, browser)
    engine.start_reaper()

    httpd = AssistantHTTPServer(cfg, engine, store.session_secret, browser=browser)

    def _shutdown(signum: int, _frame: object) -> None:
        httpd.close_streams()
        browser.stop()
        novnc_srv.shutdown()
        threading.Thread(target=httpd.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, _shutdown)
    signal.signal(signal.SIGINT, _shutdown)

    print(f"\n>>> Local Demo Panel Ready: http://127.0.0.1:{args.port}")
    print(f">>> Login Password: {args.password}\n", flush=True)
    try:
        httpd.serve_forever(poll_interval=0.4)
    finally:
        httpd.close_streams()
        browser.stop()
        engine.stop_reaper()
        novnc_srv.shutdown()
        httpd.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
