"""Unit tests for the direct OpenAI & Anthropic Vision API captcha solver."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest

from selfhost_helper import captcha_solver as cs
from selfhost_helper.captcha_agent import (
    CaptchaSolver,
    VisionApiError,
    VisionClient,
    build_endpoint_url,
    parse_tile_selection,
    resolve_provider,
)
from selfhost_helper.config import load_config
from selfhost_helper.mcp_captcha import CaptchaBridge


def test_provider_resolution_and_endpoint_urls() -> None:
    assert resolve_provider("http://127.0.0.1:8317/v1", "auto") == "openai"
    assert resolve_provider("https://api.anthropic.com", "auto") == "anthropic"
    assert resolve_provider("http://127.0.0.1:8317/v1", "anthropic") == "anthropic"

    assert build_endpoint_url("http://127.0.0.1:8317/v1", "openai") == "http://127.0.0.1:8317/v1/chat/completions"
    assert build_endpoint_url("http://127.0.0.1:8317", "openai") == "http://127.0.0.1:8317/v1/chat/completions"
    assert build_endpoint_url("https://api.openai.com/v1/chat/completions", "openai") == "https://api.openai.com/v1/chat/completions"
    assert build_endpoint_url("https://api.anthropic.com", "anthropic") == "https://api.anthropic.com/v1/messages"
    assert build_endpoint_url("https://api.anthropic.com/v1", "anthropic") == "https://api.anthropic.com/v1/messages"


def test_parse_tile_selection_formats() -> None:
    assert parse_tile_selection('{"tiles": [1, 4, 9], "reason": "buses"}', 9) == ([1, 4, 9], "buses")
    assert parse_tile_selection('```json\n{"tiles": [2, 2, 5, 99, 0], "reason": "ok"}\n```', 9) == ([2, 5], "ok")
    assert parse_tile_selection("Here are the matching tiles: [3, 6, 8]", 9)[0] == [3, 6, 8]
    assert parse_tile_selection("The tiles are 1, 7", 9)[0] == [1, 7]
    assert parse_tile_selection("", 9) == ([], "")


def test_config_loads_vision_api_and_docker_non_local(tmp_path) -> None:
    cfg = load_config({
        "SELFHOST_LISTEN": "0.0.0.0:8098",
        "SELFHOST_ALLOW_NON_LOCAL": "true",
        "SELFHOST_PASSWORD": "vault-password-123",
        "SELFHOST_DATA_DIR": str(tmp_path),
        "MAILHUB_URL": "http://mailhub:8096",
        "MAILHUB_TOKEN": "tok-123",
        "SELFHOST_NOVNC_URL": "http://127.0.0.1:6080/vnc.html",
        "SELFHOST_BROWSER_PROXY_URL": "socks5://host.docker.internal:10808",
        "CAPTCHA_API_PROVIDER": "openai",
        "CAPTCHA_API_BASE": "http://127.0.0.1:8317/v1",
        "CAPTCHA_API_KEY": "sk-test-secret",
        "CAPTCHA_MODEL": "cursor/claude-sonnet-5@300k",
        "CAPTCHA_MAX_ROUNDS": "4",
        "SELFHOST_PROXY_PRESETS": "Node A=socks5://127.0.0.1:10808;Direct=",
    })
    assert cfg.listen_host == "0.0.0.0"
    assert cfg.allow_non_local is True
    assert cfg.mailhub_url == "http://mailhub:8096"
    assert cfg.captcha_solver_active is True
    assert cfg.captcha_api_provider == "openai"
    assert cfg.captcha_model == "cursor/claude-sonnet-5@300k"
    assert cfg.captcha_max_rounds == 4


def _start_mock_vision_server(handler_cls: type[BaseHTTPRequestHandler]):
    srv = ThreadingHTTPServer(("127.0.0.1", 0), handler_cls)
    port = srv.server_address[1]
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    return srv, port


def test_vision_client_openai_and_anthropic_wire_protocols() -> None:
    seen: list[dict[str, Any]] = []

    class MockHandler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args: Any) -> None:
            return

        def do_POST(self) -> None:
            length = int(self.headers.get("Content-Length") or 0)
            body = json.loads(self.rfile.read(length).decode("utf-8"))
            seen.append({
                "path": self.path,
                "headers": {k.lower(): v for k, v in self.headers.items()},
                "body": body,
            })
            if self.path == "/v1/chat/completions":
                resp = {
                    "choices": [{"message": {"content": '{"tiles": [1, 3], "reason": "contains bicycle"}'}}]
                }
            elif self.path == "/v1/messages":
                resp = {
                    "content": [{"type": "text", "text": '{"tiles": [2, 4], "reason": "contains bus"}'}]
                }
            else:
                self.send_response(404)
                self.end_headers()
                return
            raw = json.dumps(resp).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

    srv, port = _start_mock_vision_server(MockHandler)
    try:
        ch = cs.Challenge(
            prompt="Please click each image containing a bicycle",
            tiles=[b"\x89PNGt1", b"\x89PNGt2", b"\x89PNGt3", b"\x89PNGt4"],
            examples=[b"\x89PNGex1"],
            grid="2x2",
        )

        # OpenAI format
        oa = VisionClient(f"http://127.0.0.1:{port}/v1", "sk-oa-key", "cursor/claude-sonnet-5@300k", provider="openai")
        res_oa = oa.select_tiles(ch)
        assert res_oa["tiles"] == [1, 3]
        assert res_oa["reason"] == "contains bicycle"
        assert seen[0]["path"] == "/v1/chat/completions"
        assert seen[0]["headers"].get("authorization") == "Bearer sk-oa-key"
        user_blocks = seen[0]["body"]["messages"][1]["content"]
        img_blocks = [b for b in user_blocks if b.get("type") == "image_url"]
        assert len(img_blocks) == 5  # 1 example + 4 tiles

        # Anthropic format
        an = VisionClient(f"http://127.0.0.1:{port}", "sk-ant-key", "claude-sonnet-4-5", provider="anthropic")
        res_an = an.select_tiles(ch)
        assert res_an["tiles"] == [2, 4]
        assert res_an["reason"] == "contains bus"
        assert seen[1]["path"] == "/v1/messages"
        assert seen[1]["headers"].get("x-api-key") == "sk-ant-key"
        ant_imgs = [b for b in seen[1]["body"]["messages"][0]["content"] if b.get("type") == "image"]
        assert len(ant_imgs) == 5
    finally:
        srv.shutdown()
        srv.server_close()


def test_captcha_solver_multi_round_loop(monkeypatch) -> None:
    bridge = CaptchaBridge()
    bridge.bind(object())

    state = {"round": 0, "selected_calls": []}

    class FakeFrame:
        url = "https://newassets.hcaptcha.com/captcha/v1/frame=challenge"

        def is_detached(self) -> bool:
            return False

    fake_frame = FakeFrame()
    monkeypatch.setattr(cs, "token_length", lambda page: 0)
    monkeypatch.setattr(cs, "find_open_challenge_frame", lambda page: fake_frame)
    monkeypatch.setattr(cs, "find_challenge_frame", lambda page: fake_frame)
    monkeypatch.setattr(
        cs,
        "read_challenge",
        lambda frame, attempt=1: cs.Challenge(
            prompt=f"Select lamps (round {attempt})",
            tiles=[b"p1", b"p2", b"p3", b"p4"],
            grid="2x2",
            attempt=attempt,
        ),
    )

    def fake_select(frame, indices):
        state["selected_calls"].append(indices)
        return {"requested": indices, "selected": indices}

    def fake_submit(frame):
        state["round"] += 1
        if state["round"] == 1:
            return {"clicked": True, "accepted": False, "button": "Next", "retry": False}
        return {"clicked": True, "accepted": True, "button": "Verify", "token_length": 120}

    monkeypatch.setattr(cs, "select_tiles", fake_select)
    monkeypatch.setattr(cs, "submit", fake_submit)

    class FakeVision:
        provider = "openai"
        model = "fake-vision-model"

        def select_tiles(self, challenge):
            return {"tiles": [1, 4], "reason": "two lamps", "raw_text": "{}"}

    solver = CaptchaSolver(bridge, FakeVision(), max_rounds=3)  # type: ignore[arg-type]
    outcome: dict[str, Any] = {}

    def run():
        outcome.update(solver.solve())

    t = threading.Thread(target=run, daemon=True)
    t.start()
    while t.is_alive():
        bridge.commands.serve(idle=0.05)
    t.join(timeout=5)

    assert outcome["solved"] is True
    assert len(outcome["rounds"]) == 2
    assert state["selected_calls"] == [[1, 4], [1, 4]]
    assert bridge.solved.is_set()
