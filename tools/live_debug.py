#!/usr/bin/env python3
"""Live browser session inspector & online debugger for selfhost-helper.

Connects to the local panel API (default http://127.0.0.1:8098), reads the admin
secret from the env file in memory without ever printing secrets, and lets an
operator or AI agent attach to any running browser session to:
  - List active sessions and stage outputs
  - Inspect all frames, visible buttons, inputs, and alert/error banners
  - Query selectors across all frames, click/fill/select/press/goto/screenshot
  - Control stages (start, pause, resume, retry, skip, stop, focus, switch proxy)
"""

from __future__ import annotations

import argparse
import http.cookiejar
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any


def _load_env_file(path: Path) -> dict[str, str]:
    out: dict[str, str] = {}
    if not path.is_file():
        return out
    for line in path.read_text(encoding="utf-8", errors="ignore").splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        out[k.strip()] = v.strip().strip("\"'")
    return out


class PanelClient:
    def __init__(self, base_url: str, env_file: Path) -> None:
        self.base_url = base_url.rstrip("/")
        env = _load_env_file(env_file)
        self._password = (
            os.environ.get("SELFHOST_ADMIN_PASSWORD")
            or os.environ.get("SELFHOST_PASSWORD")
            or env.get("SELFHOST_ADMIN_PASSWORD")
            or env.get("SELFHOST_PASSWORD")
            or ""
        )
        cj = http.cookiejar.CookieJar()
        self._opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cj))
        self._login()

    def _login(self) -> None:
        if not self._password:
            raise RuntimeError("Admin password not found in environment or env file")
        self.request("POST", "/api/login", {"password": self._password})

    def request(self, method: str, path: str, body: dict[str, Any] | None = None, *, raw: bool = False) -> Any:
        url = f"{self.base_url}{path}"
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {"Content-Type": "application/json"} if body is not None else {}
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self._opener.open(req, timeout=45) as resp:
                payload = resp.read()
                if raw:
                    return payload
                return json.loads(payload.decode("utf-8"))
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="ignore")
            raise SystemExit(f"HTTP {exc.code} {method} {path}: {detail}") from None


def _pp(obj: Any) -> None:
    print(json.dumps(obj, ensure_ascii=False, indent=2))


def main() -> None:
    parser = argparse.ArgumentParser(description="Online live debugger for selfhost-helper browser sessions")
    parser.add_argument("--url", default="http://127.0.0.1:8098", help="Panel base URL")
    parser.add_argument("--env-file", default="/etc/selfhost-helper/assist.env", help="Env file for admin login")
    parser.add_argument("--task", default="", help="Target task_id (defaults to focused session)")

    sub = parser.add_subparsers(dest="cmd", required=True)

    sub.add_parser("sessions", help="List tasks and live browser sessions")

    p_inspect = sub.add_parser("inspect", help="Inspect live frames, buttons, inputs, alerts, and stage outputs")
    p_inspect.add_argument("--task", dest="sub_task", default="")

    p_logs = sub.add_parser("logs", help="Show recent structured English logs and blocker info")
    p_logs.add_argument("--limit", type=int, default=30)

    p_query = sub.add_parser("query", help="Query a CSS/Playwright selector across all frames")
    p_query.add_argument("selector")
    p_query.add_argument("--frame-index", type=int, default=None)
    p_query.add_argument("--frame-url", default="")

    p_click = sub.add_parser("click", help="Click a selector across frames (or in a specific frame)")
    p_click.add_argument("selector")
    p_click.add_argument("--frame-index", type=int, default=None)
    p_click.add_argument("--frame-url", default="")
    p_click.add_argument("--force", action="store_true")
    p_click.add_argument("--shot", action="store_true")

    p_fill = sub.add_parser("fill", help="Fill an input selector")
    p_fill.add_argument("selector")
    p_fill.add_argument("value")
    p_fill.add_argument("--frame-index", type=int, default=None)
    p_fill.add_argument("--frame-url", default="")

    p_text = sub.add_parser("text", help="Read visible inner_text from selector (default body)")
    p_text.add_argument("selector", nargs="?", default="body")
    p_text.add_argument("--frame-index", type=int, default=None)
    p_text.add_argument("--frame-url", default="")

    p_shot = sub.add_parser("screenshot", help="Capture live screenshot and optionally save to file")
    p_shot.add_argument("--out", default="", help="Write PNG bytes to this local path")
    p_shot.add_argument("--label", default="debug")

    p_snap = sub.add_parser("snap", help="Fast compressed JPEG base64 snapshot (ideal for quick visual inspection)")
    p_snap.add_argument("--selector", default="")
    p_snap.add_argument("--frame-index", type=int, default=None)
    p_snap.add_argument("--frame-url", default="")
    p_snap.add_argument("--quality", type=int, default=72)
    p_snap.add_argument("--max-width", type=int, default=1024)
    p_snap.add_argument("--full-page", action="store_true")
    p_snap.add_argument("--out", default="", help="Decode base64 JPEG to this file instead of printing base64")
    p_snap.add_argument("--raw-b64", action="store_true", help="Print raw base64 string only (for piping to local decode)")

    p_eval = sub.add_parser("eval", help="Evaluate a JavaScript expression in a live frame (debug only)")
    p_eval.add_argument("script")
    p_eval.add_argument("--frame-index", type=int, default=None)
    p_eval.add_argument("--frame-url", default="")

    p_exec = sub.add_parser("exec", help="Execute a Python Playwright snippet on the live browser thread (page/frames/session/result)")
    p_exec.add_argument("code")

    p_start = sub.add_parser("start", help="Start a task (optionally from a specific stage)")
    p_start.add_argument("task_id")
    p_start.add_argument("--stage", default="", help="start_stage e.g. stage1_email, stage2_account, stage3_payment")

    p_retry = sub.add_parser("retry", help="Retry a stage in a live session")
    p_retry.add_argument("task_id")
    p_retry.add_argument("--stage", default="")

    p_skip = sub.add_parser("skip", help="Skip a stage in a live session")
    p_skip.add_argument("task_id")
    p_skip.add_argument("--stage", default="")

    p_resume = sub.add_parser("resume", help="Resume a paused/blocked session")
    p_resume.add_argument("task_id")
    p_resume.add_argument("--advance", action="store_true")

    p_pause = sub.add_parser("pause", help="Pause a running session")
    p_pause.add_argument("task_id")

    p_stop = sub.add_parser("stop", help="Stop one task session or all sessions")
    p_stop.add_argument("task_id", nargs="?", default="")

    p_focus = sub.add_parser("focus", help="Focus a running session in VNC")
    p_focus.add_argument("task_id")

    p_proxy = sub.add_parser("set-proxy", help="Update task proxy_url")
    p_proxy.add_argument("task_id")
    p_proxy.add_argument("proxy_url")

    args = parser.parse_args()
    client = PanelClient(args.url, Path(args.env_file))
    tid = getattr(args, "sub_task", "") or args.task

    if args.cmd == "sessions":
        data = client.request("GET", "/api/bootstrap")
        summary = {
            "tasks": [
                {
                    "id": t.get("id"),
                    "name": t.get("name"),
                    "status": t.get("status"),
                    "current_stage": t.get("current_stage"),
                    "proxy_url": t.get("proxy_url"),
                    "card_id": t.get("card_id"),
                }
                for t in data.get("tasks", [])
            ],
            "sessions": [
                {
                    "task_id": s.get("task_id"),
                    "run_id": s.get("run_id"),
                    "status": s.get("status"),
                    "current_stage": s.get("current_stage"),
                    "completed_stages": s.get("completed_stages"),
                    "proxy_url": s.get("proxy_url"),
                    "blocker": s.get("blocker"),
                }
                for s in data.get("sessions", [])
            ],
        }
        _pp(summary)
        return

    if args.cmd == "inspect":
        qs = f"?task_id={urllib.parse.quote(tid)}" if tid else ""
        _pp(client.request("GET", f"/api/browser/debug/inspect{qs}"))
        return

    if args.cmd == "logs":
        data = client.request("GET", "/api/browser")
        b = data.get("browser") or {}
        if tid:
            for s in data.get("sessions", []):
                if s.get("task_id") == tid:
                    b = s
                    break
        print(
            f"TASK={b.get('task_id')} RUN={b.get('run_id')} STATUS={b.get('status')} "
            f"STAGE={b.get('current_stage')} PROXY={b.get('proxy_url')}"
        )
        if b.get("blocker"):
            print("BLOCKER:", json.dumps(b["blocker"], ensure_ascii=False))
        for st_id, st in (b.get("stage_states") or {}).items():
            if st.get("output"):
                print(f"  OUTPUT {st_id}: {json.dumps(st['output'], ensure_ascii=False)}")
        for entry in (b.get("log") or [])[-args.limit :]:
            if isinstance(entry, dict):
                at = str(entry.get("at", ""))[-13:-1]
                print(f"  [{at}] {str(entry.get('level', '')).upper():7s} ({entry.get('stage', '')}) {entry.get('message', '')}")
        return

    if args.cmd in ("query", "click", "fill", "text"):
        payload: dict[str, Any] = {
            "task_id": tid,
            "action": args.cmd,
            "selector": args.selector,
            "frame_index": args.frame_index,
            "frame_url_contains": args.frame_url,
        }
        if args.cmd == "click":
            payload["force"] = args.force
            payload["screenshot"] = args.shot
        elif args.cmd == "fill":
            payload["value"] = args.value
        _pp(client.request("POST", "/api/browser/debug/action", payload))
        return

    if args.cmd == "screenshot":
        if args.out:
            qs = f"?task_id={urllib.parse.quote(tid)}" if tid else ""
            png = client.request("GET", f"/api/browser/screenshot{qs}", raw=True)
            Path(args.out).write_bytes(png)
            print(f"Saved {len(png)} bytes -> {args.out}")
        else:
            _pp(client.request("POST", "/api/browser/debug/action", {"task_id": tid, "action": "screenshot", "label": args.label}))
        return

    if args.cmd == "snap":
        res = client.request(
            "POST",
            "/api/browser/debug/action",
            {
                "task_id": tid,
                "action": "screenshot_b64",
                "selector": args.selector,
                "frame_index": args.frame_index,
                "frame_url_contains": args.frame_url,
                "quality": args.quality,
                "max_width": args.max_width,
                "full_page": args.full_page,
            },
        )
        if args.raw_b64:
            sys.stdout.write(res.get("base64", ""))
            return
        if args.out:
            import base64

            raw = base64.b64decode(res.get("base64", ""))
            Path(args.out).write_bytes(raw)
            _pp({k: v for k, v in res.items() if k != "base64"} | {"saved_to": args.out})
            return
        _pp(res)
        return

    if args.cmd == "eval":
        _pp(
            client.request(
                "POST",
                "/api/browser/debug/action",
                {
                    "task_id": tid,
                    "action": "eval_js",
                    "script": args.script,
                    "frame_index": args.frame_index,
                    "frame_url_contains": args.frame_url,
                },
            )
        )
        return

    if args.cmd == "exec":
        _pp(
            client.request(
                "POST",
                "/api/browser/debug/action",
                {
                    "task_id": tid,
                    "action": "exec_python",
                    "code": args.code,
                },
            )
        )
        return

    if args.cmd == "start":
        body = {"start_stage": args.stage} if args.stage else {}
        res = client.request("POST", f"/api/tasks/{args.task_id}/start", body)
        b = (res.get("state") or {}).get("browser", {})
        _pp({"task_id": b.get("task_id"), "run_id": b.get("run_id"), "status": b.get("status"), "current_stage": b.get("current_stage")})
        return

    if args.cmd == "retry":
        body = {"stage": args.stage} if args.stage else {}
        res = client.request("POST", f"/api/tasks/{args.task_id}/retry-stage", body)
        _pp({"ok": True, "stage": args.stage or "current", "status": (res.get("browser") or {}).get("status")})
        return

    if args.cmd == "skip":
        body = {"stage": args.stage} if args.stage else {}
        res = client.request("POST", f"/api/tasks/{args.task_id}/skip-stage", body)
        _pp({"ok": True, "stage": args.stage or "current", "status": (res.get("browser") or {}).get("status")})
        return

    if args.cmd == "resume":
        res = client.request("POST", f"/api/tasks/{args.task_id}/resume", {"advance": args.advance})
        _pp({"ok": True, "status": (res.get("browser") or {}).get("status")})
        return

    if args.cmd == "pause":
        res = client.request("POST", f"/api/tasks/{args.task_id}/pause", {})
        _pp({"ok": True, "status": (res.get("browser") or {}).get("status")})
        return

    if args.cmd == "stop":
        res = client.request("POST", "/api/browser/stop", {"task_id": args.task_id} if args.task_id else {})
        _pp({"ok": True, "sessions": len(res.get("sessions", []))})
        return

    if args.cmd == "focus":
        res = client.request("POST", "/api/browser/focus", {"task_id": args.task_id})
        _pp({"ok": True, "focused": (res.get("browser") or {}).get("task_id")})
        return

    if args.cmd == "set-proxy":
        res = client.request("PUT", f"/api/tasks/{args.task_id}", {"proxy_url": args.proxy_url})
        _pp({"ok": True, "task_id": args.task_id, "proxy_url": res["task"]["proxy_url"]})
        return


if __name__ == "__main__":
    main()
