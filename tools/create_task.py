#!/usr/bin/env python3
"""Create a task from an external profile file and optionally start it.

The profile JSON is read from disk. Nothing from it is printed: the result is
task id, status, whether a card is attached, and the current stage.
"""

from __future__ import annotations

import argparse
import json
import urllib.error
import urllib.request
from pathlib import Path


def _load_profile(path: Path, password_file: Path | None) -> dict:
    profile = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(profile, dict):
        raise SystemExit("profile must be a JSON object")
    if password_file is not None:
        profile["password"] = password_file.read_text(encoding="utf-8").strip()
    return profile


class Client:
    def __init__(self, base: str, password: str) -> None:
        self.base = base.rstrip("/")
        self.cookie = ""
        status, headers, body = self._call("POST", "/api/login", {"password": password})
        if status != 200:
            raise SystemExit("login failed")
        self.cookie = headers.get("Set-Cookie", "").split(";", 1)[0]

    def _call(self, method: str, path: str, payload: dict | None = None):
        url = self.base + path
        if not url.startswith(("http://", "https://")):
            raise ValueError("base URL must start with http:// or https://")
        data = None if payload is None else json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Content-Type", "application/json")
        if self.cookie:
            req.add_header("Cookie", self.cookie)
        try:
            with urllib.request.urlopen(req, timeout=60) as res:  # nosec B310
                raw = res.read().decode("utf-8")
                return res.status, dict(res.headers), json.loads(raw) if raw else {}
        except urllib.error.HTTPError as exc:
            body = exc.read().decode("utf-8", errors="replace")
            try:
                parsed = json.loads(body)
            except json.JSONDecodeError:
                parsed = {"error": "http error"}
            return exc.code, dict(exc.headers), parsed

    def create_and_maybe_start(self, profile: dict, *, card: str, proxy: str, start: bool) -> dict:
        cards = self._call("GET", "/api/cards")[2].get("cards") or []
        card_id = ""
        if card == "first":
            if not cards:
                raise SystemExit("no card in vault")
            card_id = str(cards[0]["id"])
        elif card:
            card_id = card
        payload = {
            "name": profile.pop("name", ""),
            "profile": profile,
            "card_id": card_id,
            "proxy_url": proxy,
            "options": {
                "auto_solve_captcha": True,
                "auto_email_verify": True,
                "auto_submit_payment": True,
                "auto_start_trial": True,
            },
        }
        status, _, created = self._call("POST", "/api/tasks", payload)
        if status not in (200, 201):
            raise SystemExit("create failed: " + str(created.get("error") or status))
        task = created.get("task") or {}
        task_id = str(task.get("id") or "")
        if start:
            status, _, started = self._call("POST", f"/api/tasks/{task_id}/start", {})
            if status != 200:
                raise SystemExit("start failed: " + str(started.get("error") or status))
            task = started.get("task") or task
        return {
            "task_id": task_id,
            "status": task.get("status"),
            "stage": task.get("current_stage"),
            "card_attached": bool(task.get("card_id")),
            "detail": task.get("detail") or "",
        }


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", default="http://127.0.0.1:8098")
    parser.add_argument("--password-file", type=Path)
    parser.add_argument("--env-file", type=Path)
    parser.add_argument("--profile", type=Path, required=True)
    parser.add_argument("--proxy", default="socks5://127.0.0.1:10808")
    parser.add_argument("--card", default="first")
    parser.add_argument("--start", action="store_true")
    args = parser.parse_args()
    if args.password_file:
        panel_password = args.password_file.read_text(encoding="utf-8").strip()
    elif args.env_file:
        panel_password = ""
        for line in args.env_file.read_text(encoding="utf-8").splitlines():
            if line.startswith("SELFHOST_PASSWORD="):
                panel_password = line.split("=", 1)[1].strip()
                break
        if len(panel_password) < 8:
            raise SystemExit("env file has no panel password")
    else:
        raise SystemExit("pass --password-file or --env-file")
    profile = _load_profile(args.profile, None)
    if not profile.get("password"):
        raise SystemExit("profile is missing password")
    client = Client(args.base, panel_password)
    report = client.create_and_maybe_start(profile, card=args.card, proxy=args.proxy, start=args.start)
    print(json.dumps(report, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
