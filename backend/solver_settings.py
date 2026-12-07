"""Panel-editable settings for the hCaptcha Vision solver.

The environment (``CAPTCHA_*`` / ``OPENAI_*`` / ``ANTHROPIC_*``) supplies the defaults; values
saved in the panel override them and are kept in the encrypted store. The API key is write-only:
the panel only ever learns whether one is set. Saving swaps the running solver's client at once,
so the next challenge uses the new endpoint or model without a restart.
"""

from __future__ import annotations

import logging
import threading
from typing import Any

from .captcha_agent import CaptchaSolver, VisionApiError, VisionClient
from .config import VALID_CAPTCHA_PROVIDERS, Config, _validate_http_url
from .store import EncryptedStateStore

STORE_NAME = "solver_settings"
MAX_MODEL_LENGTH = 200
MAX_KEY_LENGTH = 512
MIN_ROUNDS = 1
MAX_ROUNDS = 10

log = logging.getLogger("backend.captcha")


class SolverSettingsError(ValueError):
    """Bad solver settings (maps to HTTP 400)."""


def _mask_key(key: str) -> str:
    return f"{key[:3]}…{key[-4:]}" if len(key) > 12 else ("已设置" if key else "")


def _clean_token(raw: Any, name: str, limit: int) -> str:
    value = str(raw or "").strip()
    if len(value) > limit or any(c.isspace() or ord(c) < 32 for c in value):
        raise SolverSettingsError(f"{name} is invalid")
    return value


class SolverSettings:
    """Effective solver settings: environment defaults overlaid with what the panel saved."""

    def __init__(self, store: EncryptedStateStore, cfg: Config, solver: CaptchaSolver | None = None) -> None:
        self._store = store
        self._proxy_url = cfg.captcha_api_proxy
        self._lock = threading.RLock()
        self._defaults: dict[str, Any] = {
            "enabled": cfg.captcha_solver_active or not cfg.captcha_api_base,
            "provider": cfg.captcha_api_provider if cfg.captcha_api_provider in ("openai", "anthropic") else "openai",
            "api_base": cfg.captcha_api_base,
            "api_key": cfg.captcha_api_key,
            "model": cfg.captcha_model,
            "max_rounds": cfg.captcha_max_rounds,
        }
        saved = store.load_named(STORE_NAME)
        self._saved: dict[str, Any] = {k: v for k, v in saved.items() if k in self._defaults} if isinstance(saved, dict) else {}
        self.solver = solver
        if solver is not None:
            self._apply()

    # ---------------------------------------------------------------- reads

    def _effective(self) -> dict[str, Any]:
        return {**self._defaults, **self._saved}

    def build_client(self, values: dict[str, Any] | None = None) -> VisionClient:
        eff = values or self._effective()
        return VisionClient(
            eff["api_base"], eff["api_key"], eff["model"], provider=eff["provider"], proxy_url=self._proxy_url
        )

    @property
    def secrets(self) -> tuple[str, ...]:
        with self._lock:
            return (str(self._effective()["api_key"] or ""),)

    @property
    def ready(self) -> bool:
        with self._lock:
            eff = self._effective()
            return bool(eff["enabled"] and eff["api_base"] and eff["api_key"] and eff["model"])

    def public_settings(self) -> dict[str, Any]:
        with self._lock:
            eff = self._effective()
            return {
                "enabled": bool(eff["enabled"]),
                "provider": eff["provider"],
                "api_base": eff["api_base"],
                "model": eff["model"],
                "max_rounds": int(eff["max_rounds"]),
                "has_key": bool(eff["api_key"]),
                "key_hint": _mask_key(str(eff["api_key"] or "")),
                "ready": bool(eff["enabled"] and eff["api_base"] and eff["api_key"] and eff["model"]),
                "source": "panel" if self._saved else "env",
            }

    # ---------------------------------------------------------------- writes

    def _validated(self, data: dict[str, Any], base: dict[str, Any]) -> dict[str, Any]:
        new = dict(base)
        if "enabled" in data:
            new["enabled"] = bool(data["enabled"])
        if "provider" in data:
            provider = str(data.get("provider") or "").strip().lower()
            if provider not in VALID_CAPTCHA_PROVIDERS - {"auto"}:
                raise SolverSettingsError("provider must be openai or anthropic")
            new["provider"] = provider
        if "api_base" in data:
            try:
                new["api_base"] = _validate_http_url(str(data.get("api_base") or "").strip(), "API base URL")
            except ValueError as exc:
                raise SolverSettingsError(str(exc)) from None
        if "model" in data:
            new["model"] = _clean_token(data.get("model"), "model", MAX_MODEL_LENGTH)
        key = _clean_token(data.get("api_key"), "API key", MAX_KEY_LENGTH)
        if key:
            new["api_key"] = key
        elif "api_base" in data and new["api_base"] != base["api_base"]:
            # Never send the stored key to a different host the operator has not given a key for.
            raise SolverSettingsError("API base URL changed: enter the API key for the new endpoint")
        if "max_rounds" in data:
            try:
                rounds = int(data["max_rounds"])
            except (TypeError, ValueError):
                raise SolverSettingsError("max_rounds must be a number") from None
            if not MIN_ROUNDS <= rounds <= MAX_ROUNDS:
                raise SolverSettingsError(f"max_rounds must be between {MIN_ROUNDS} and {MAX_ROUNDS}")
            new["max_rounds"] = rounds
        return new

    def update(self, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            new = self._validated(data, self._effective())
            self._saved = {k: v for k, v in new.items() if v != self._defaults.get(k)}
            self._store.save_named(STORE_NAME, self._saved)
            self._apply()
            log.info(
                "hCaptcha solver settings saved: enabled=%s provider=%s model=%s max_rounds=%s",
                new["enabled"], new["provider"], new["model"], new["max_rounds"],
            )
        return self.public_settings()

    def _apply(self) -> None:
        if self.solver is not None:
            eff = self._effective()
            self.solver.reconfigure(self.build_client(eff), max_rounds=int(eff["max_rounds"]), enabled=bool(eff["enabled"]))

    def list_models(self, data: dict[str, Any]) -> list[str]:
        """List models for the given (unsaved) endpoint, falling back to the saved values."""
        with self._lock:
            eff = self._effective()
            probe = self._validated({k: data[k] for k in ("provider", "api_base", "api_key") if k in data}, eff)
        if not probe["api_base"] or not probe["api_key"]:
            raise SolverSettingsError("enter the API base URL and key first")
        try:
            return self.build_client(probe).list_models()
        except VisionApiError as exc:
            raise SolverSettingsError(str(exc)[:300]) from None
