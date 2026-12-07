"""Unit tests for panel-editable hCaptcha Vision solver settings."""

from __future__ import annotations

import json
import threading
from collections.abc import Iterator
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

import pytest

from backend.captcha_agent import CaptchaSolver, VisionApiError, VisionClient, build_models_url
from backend.config import Config, load_config
from backend.mcp_captcha import CaptchaBridge
from backend.solver_settings import SolverSettings, SolverSettingsError
from backend.store import EncryptedStateStore

ENV_KEY = "sk-env-1234567890"
NEW_KEY = "sk-new-abcdefghijkl"
TEST_KEY = "sk-test-1234567890"
OTHER_KEY = "sk-other-1234567890"
ENV_BASE = "http://127.0.0.1:9/v1"
_MODELS = {"data": [{"id": "b"}, {"id": "a"}, {"id": "a"}, {"x": 1}]}


def _make_store(tmp_path: Path) -> EncryptedStateStore:
    return EncryptedStateStore(tmp_path / "vault", "test-vault-secret-1234")


def _config(tmp_path: Path, **extra: str) -> Config:
    env: dict[str, str] = {
        "SELFHOST_PASSWORD": "vault-password-1234",
        "SELFHOST_DATA_DIR": str(tmp_path / "data"),
    }
    env.update(extra)
    return load_config(env)


def _env_config(tmp_path: Path, **extra: str) -> Config:
    fields = {
        "CAPTCHA_API_PROVIDER": "openai",
        "CAPTCHA_API_BASE": ENV_BASE,
        "CAPTCHA_API_KEY": ENV_KEY,
        "CAPTCHA_MODEL": "m1",
        "CAPTCHA_MAX_ROUNDS": "4",
    }
    fields.update(extra)
    return _config(tmp_path, **fields)


def _solver() -> CaptchaSolver:
    return CaptchaSolver(CaptchaBridge(), VisionClient("", "", ""), max_rounds=5)


def _open(
    tmp_path: Path,
    cfg: Config,
    store: EncryptedStateStore | None = None,
) -> tuple[EncryptedStateStore, CaptchaSolver, SolverSettings]:
    held = _make_store(tmp_path) if store is None else store
    solver = _solver()
    return held, solver, SolverSettings(held, cfg, solver)


class _Server(ThreadingHTTPServer):
    requests: list[dict[str, Any]]
    status: int
    payload: dict[str, Any]


class _Handler(BaseHTTPRequestHandler):
    def parse_request(self) -> bool:
        ok = super().parse_request()
        if not ok:
            return False
        server = self.server
        if not isinstance(server, _Server):
            raise AssertionError("expected recording server")
        server.requests.append({
            "path": self.path,
            "headers": {k.lower(): v for k, v in self.headers.items()},
        })
        return True

    def do_GET(self) -> None:
        server = self.server
        if not isinstance(server, _Server):
            raise AssertionError("expected recording server")
        body = json.dumps(server.payload).encode()
        self.send_response(server.status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format: str, *args: Any) -> None:
        return


@contextmanager
def _models_server(
    status: int = 200,
    payload: dict[str, Any] | None = None,
) -> Iterator[_Server]:
    server = _Server(("127.0.0.1", 0), _Handler)
    server.requests = []
    server.status = status
    server.payload = _MODELS if payload is None else payload
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        thread.join(timeout=3)
        server.server_close()


def _base(server: _Server) -> str:
    port = server.server_address[1]
    return f"http://127.0.0.1:{port}/v1"


def test_env_defaults_hide_the_key(tmp_path: Path) -> None:
    _store, solver, settings = _open(tmp_path, _env_config(tmp_path))
    public = settings.public_settings()
    assert public == {
        "enabled": True,
        "provider": "openai",
        "api_base": ENV_BASE,
        "model": "m1",
        "max_rounds": 4,
        "has_key": True,
        "key_hint": "sk-\u20267890",
        "ready": True,
        "source": "env",
    }
    assert ENV_KEY not in json.dumps(public)
    assert solver.ready is True
    assert solver.client.model == "m1"


def test_no_env_config_is_not_ready(tmp_path: Path) -> None:
    _store, solver, settings = _open(tmp_path, _config(tmp_path))
    public = settings.public_settings()
    assert public["ready"] is False
    assert public["enabled"] is True
    assert public["has_key"] is False
    assert solver.ready is False


def test_model_update_persists_encrypted(tmp_path: Path) -> None:
    cfg = _env_config(tmp_path)
    store, solver, settings = _open(tmp_path, cfg)
    settings.update({"model": "m2"})
    assert solver.client.model == "m2"
    assert settings.public_settings()["source"] == "panel"

    fresh = _solver()
    reloaded = SolverSettings(store, cfg, fresh)
    assert reloaded.public_settings()["model"] == "m2"
    assert fresh.client.model == "m2"


def test_api_key_stays_write_only(tmp_path: Path) -> None:
    _store, solver, settings = _open(tmp_path, _env_config(tmp_path))
    settings.update({"api_key": NEW_KEY})
    public = settings.public_settings()
    assert public["has_key"] is True
    assert public["key_hint"] == "sk-\u2026ijkl"
    assert NEW_KEY not in json.dumps(public)
    assert solver.client.api_key == NEW_KEY
    assert NEW_KEY in settings.secrets


def test_api_base_change_requires_a_key(tmp_path: Path) -> None:
    _store, solver, settings = _open(tmp_path, _env_config(tmp_path))
    before = settings.public_settings()
    new_base = "http://127.0.0.1:9/v2"
    with pytest.raises(SolverSettingsError):
        settings.update({"api_base": new_base})
    assert settings.public_settings() == before
    assert solver.client.api_base == ENV_BASE

    settings.update({"api_base": new_base, "api_key": NEW_KEY})
    assert solver.client.api_base == new_base


@pytest.mark.parametrize(
    "patch",
    [
        {"provider": "auto"},
        {"provider": "foo"},
        {"max_rounds": 0},
        {"max_rounds": 11},
        {"max_rounds": "x"},
        {"model": "has space"},
        {"api_base": "ftp://x"},
    ],
)
def test_invalid_settings_leave_state_unchanged(tmp_path: Path, patch: dict[str, Any]) -> None:
    _store, _solver_obj, settings = _open(tmp_path, _env_config(tmp_path))
    before = settings.public_settings()
    with pytest.raises(SolverSettingsError):
        settings.update(patch)
    assert settings.public_settings() == before


def test_disable_and_enable(tmp_path: Path) -> None:
    _store, solver, settings = _open(tmp_path, _env_config(tmp_path))
    settings.update({"enabled": False})
    assert solver.ready is False
    assert settings.public_settings()["ready"] is False

    settings.update({"enabled": True})
    assert solver.ready is True
    assert settings.public_settings()["ready"] is True


def test_reverting_model_to_env_clears_panel_source(tmp_path: Path) -> None:
    _store, _solver_obj, settings = _open(tmp_path, _env_config(tmp_path))
    settings.update({"model": "m2"})
    settings.update({"model": "m1"})
    assert settings.public_settings()["source"] == "env"


def test_list_models_openai(tmp_path: Path) -> None:
    with _models_server() as server:
        cfg = _env_config(tmp_path, CAPTCHA_API_BASE=_base(server), CAPTCHA_API_KEY=TEST_KEY)
        _store, _solver_obj, settings = _open(tmp_path, cfg)
        assert settings.list_models({}) == ["a", "b"]
        assert len(server.requests) == 1
        seen = server.requests[0]
        assert seen["path"] == "/v1/models"
        assert seen["headers"].get("authorization") == f"Bearer {TEST_KEY}"


def test_list_models_anthropic(tmp_path: Path) -> None:
    with _models_server() as server:
        cfg = _env_config(tmp_path, CAPTCHA_API_BASE=_base(server), CAPTCHA_API_KEY=TEST_KEY)
        _store, _solver_obj, settings = _open(tmp_path, cfg)
        assert settings.list_models({"provider": "anthropic"}) == ["a", "b"]
        assert len(server.requests) == 1
        headers = server.requests[0]["headers"]
        assert headers.get("x-api-key") == TEST_KEY
        assert headers.get("anthropic-version") == "2023-06-01"
        assert "authorization" not in headers


def test_list_models_does_not_send_stored_key_to_another_base(tmp_path: Path) -> None:
    with _models_server() as primary, _models_server() as other:
        cfg = _env_config(tmp_path, CAPTCHA_API_BASE=_base(primary), CAPTCHA_API_KEY=TEST_KEY)
        _store, solver, settings = _open(tmp_path, cfg)
        before = settings.public_settings()
        secrets = settings.secrets
        client_base = solver.client.api_base
        client_key = solver.client.api_key

        with pytest.raises(SolverSettingsError):
            settings.list_models({"api_base": _base(other)})
        assert other.requests == []

        assert settings.list_models({"api_base": _base(other), "api_key": OTHER_KEY}) == ["a", "b"]
        assert len(other.requests) == 1
        assert other.requests[0]["headers"].get("authorization") == f"Bearer {OTHER_KEY}"
        assert settings.public_settings() == before
        assert settings.secrets == secrets
        assert solver.client.api_base == client_base
        assert solver.client.api_key == client_key


def test_list_models_reports_http_and_payload_errors(tmp_path: Path) -> None:
    with _models_server(status=401, payload={"error": "unauthorized"}) as server:
        cfg = _env_config(tmp_path, CAPTCHA_API_BASE=_base(server), CAPTCHA_API_KEY=TEST_KEY)
        _store, _solver_obj, settings = _open(tmp_path, cfg)
        with pytest.raises(SolverSettingsError, match="401"):
            settings.list_models({})

        server.status = 200
        server.payload = {}
        with pytest.raises(SolverSettingsError):
            settings.list_models({})


def test_build_models_url() -> None:
    assert build_models_url("http://h/v1", "openai") == "http://h/v1/models"
    assert build_models_url("http://h", "openai") == "http://h/v1/models"
    assert build_models_url("http://h/v1/chat/completions", "openai") == "http://h/v1/models"
    assert build_models_url("https://api.anthropic.com", "anthropic") == "https://api.anthropic.com/v1/models"
    assert build_models_url("http://h/v1/messages", "anthropic") == "http://h/v1/models"
    with pytest.raises(VisionApiError):
        build_models_url("", "openai")
