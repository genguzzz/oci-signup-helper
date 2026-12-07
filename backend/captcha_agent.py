"""Direct Vision API hCaptcha solver supporting OpenAI and Anthropic endpoints.

Zero external SDK dependencies (uses Python stdlib urllib.request) and zero MCP
server overhead: reads the current challenge board on the browser thread via
CaptchaBridge, sends the prompt + example images + numbered tile PNGs directly
to a multimodal OpenAI-compatible (`/chat/completions`) or Anthropic (`/v1/messages`)
endpoint, selects the returned 1-based tiles, and submits until hCaptcha accepts.
"""

from __future__ import annotations

import json
import logging
import re
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

from . import captcha_solver as cs
from .config import LOCAL_HOSTS, is_local_or_private_host
from .mcp_captcha import CaptchaBridge

log = logging.getLogger("backend.captcha_solver")

SYSTEM_PROMPT = (
    "You are an expert visual classifier solving an hCaptcha image tile challenge. "
    "You receive the challenge prompt, optional example images of the target object, "
    "and numbered tile images (Tile 1..Tile N in reading order: left to right, top to bottom). "
    "Inspect every tile carefully and be strict: only select tiles that clearly match the prompt. "
    "Never guess randomly because a wrong answer triggers a harder board. "
    'Respond with STRICT JSON only (no markdown code fences, no extra text): '
    '{"tiles": [1, 4, 7], "reason": "short summary"}'
)


class VisionApiError(RuntimeError):
    """Raised when the configured OpenAI/Anthropic Vision API fails."""


def resolve_provider(api_base: str, provider: str = "auto") -> str:
    mode = (provider or "auto").strip().lower()
    if mode in {"openai", "anthropic"}:
        return mode
    lower = (api_base or "").strip().lower()
    if "anthropic.com" in lower or lower.rstrip("/").endswith("/messages"):
        return "anthropic"
    return "openai"


def build_endpoint_url(api_base: str, provider: str) -> str:
    base = (api_base or "").strip().rstrip("/")
    if not base:
        raise VisionApiError("CAPTCHA_API_BASE is empty")
    if provider == "anthropic":
        if base.endswith("/messages"):
            return base
        if base.endswith("/v1"):
            return f"{base}/messages"
        return f"{base}/v1/messages"
    # OpenAI-compatible Chat Completions endpoint
    if base.endswith("/chat/completions"):
        return base
    if base.endswith("/v1"):
        return f"{base}/chat/completions"
    return f"{base}/v1/chat/completions"


def build_models_url(api_base: str, provider: str) -> str:
    """The standard model-list endpoint (OpenAI ``GET /v1/models``, Anthropic ``GET /v1/models``)."""
    base = (api_base or "").strip().rstrip("/")
    if not base:
        raise VisionApiError("API base URL is empty")
    for suffix in ("/chat/completions", "/messages"):
        if base.endswith(suffix):
            base = base[: -len(suffix)]
    return f"{base}/models" if base.endswith("/v1") else f"{base}/v1/models"


def parse_tile_selection(text: str, tile_count: int) -> tuple[list[int], str]:
    """Extract sorted unique 1-based tile indices (1..tile_count) and optional reason."""
    raw = (text or "").strip()
    if not raw:
        return ([], "")

    # Strip ```json ... ``` fences if present
    fenced = re.search(r"```(?:json)?\s*([\s\S]*?)```", raw, flags=re.IGNORECASE)
    candidate = fenced.group(1).strip() if fenced else raw

    def _clean(items: Any) -> list[int]:
        out: set[int] = set()
        if isinstance(items, list):
            for x in items:
                try:
                    n = int(x)
                except (TypeError, ValueError):
                    continue
                if 1 <= n <= tile_count:
                    out.add(n)
        return sorted(out)

    # 1. Try direct JSON object or array
    for blob in (candidate, raw):
        try:
            parsed = json.loads(blob)
            if isinstance(parsed, dict):
                tiles = _clean(parsed.get("tiles") or parsed.get("indices") or parsed.get("selected") or [])
                reason = str(parsed.get("reason") or parsed.get("explanation") or "").strip()[:160]
                return (tiles, reason)
            if isinstance(parsed, list):
                return (_clean(parsed), "")
        except json.JSONDecodeError:
            pass

    # 2. Try first embedded JSON object `{...}`
    m_obj = re.search(r"\{[\s\S]*\}", candidate)
    if m_obj:
        try:
            parsed = json.loads(m_obj.group(0))
            if isinstance(parsed, dict):
                tiles = _clean(parsed.get("tiles") or parsed.get("indices") or parsed.get("selected") or [])
                reason = str(parsed.get("reason") or parsed.get("explanation") or "").strip()[:160]
                return (tiles, reason)
        except json.JSONDecodeError:
            pass

    # 3. Try embedded JSON integer array `[1, 2, ...]`
    m_arr = re.search(r"\[\s*\d+(?:\s*,\s*\d+)*\s*\]", candidate)
    if m_arr:
        try:
            return (_clean(json.loads(m_arr.group(0))), candidate[:120])
        except json.JSONDecodeError:
            pass

    # 4. Last-resort regex for "Tile N" mentions
    nums = [int(m) for m in re.findall(r"\b(\d{1,2})\b", candidate) if 1 <= int(m) <= tile_count]
    return (sorted(set(nums)), candidate[:120])


class VisionClient:
    """Standard OpenAI Chat Completions & Anthropic Messages Vision client."""

    def __init__(
        self,
        api_base: str,
        api_key: str,
        model: str,
        *,
        provider: str = "auto",
        proxy_url: str = "",
        timeout: float = 90.0,
    ) -> None:
        self.api_base = (api_base or "").strip().rstrip("/")
        self.api_key = (api_key or "").strip()
        self.model = (model or "").strip()
        self.provider = resolve_provider(self.api_base, provider)
        # An unconfigured client is allowed (the panel fills it in later); it fails only when used.
        self.endpoint = build_endpoint_url(self.api_base, self.provider) if self.api_base else ""
        self.proxy_url = (proxy_url or "").strip()
        self.timeout = float(timeout)

    def _build_opener(self) -> urllib.request.OpenerDirector:
        host = (urllib.parse.urlparse(self.endpoint).hostname or "").lower()
        # Never proxy local/container endpoints (e.g. local CLIProxyAPI on 127.0.0.1:8317)
        if not self.proxy_url or host in LOCAL_HOSTS or is_local_or_private_host(host):
            return urllib.request.build_opener(urllib.request.ProxyHandler({}))
        return urllib.request.build_opener(
            urllib.request.ProxyHandler({"http": self.proxy_url, "https": self.proxy_url})
        )

    @property
    def configured(self) -> bool:
        return bool(self.api_base and self.api_key and self.model)

    def _headers(self) -> dict[str, str]:
        headers = {"Content-Type": "application/json", "User-Agent": "selfhost-helper/1.0"}
        if self.provider == "anthropic":
            headers.update({"x-api-key": self.api_key, "anthropic-version": "2023-06-01"})
        else:
            headers["Authorization"] = f"Bearer {self.api_key}"
        return headers

    def list_models(self, timeout: float = 20.0) -> list[str]:
        """Model ids from the provider's standard model-list endpoint, sorted."""
        url = build_models_url(self.api_base, self.provider)
        if not url.startswith(("http://", "https://")):
            raise VisionApiError("model list endpoint must use http:// or https://")
        headers = self._headers()
        headers.pop("Content-Type", None)
        req = urllib.request.Request(url, headers=headers, method="GET")  # noqa: S310  # nosec B310
        try:
            with self._build_opener().open(req, timeout=timeout) as resp:
                payload = json.loads(resp.read(2 * 1024 * 1024).decode("utf-8", "replace"))
        except urllib.error.HTTPError as exc:
            detail = exc.read(300).decode("utf-8", "replace")
            raise VisionApiError(f"model list HTTP {exc.code}: {detail}") from None
        except urllib.error.URLError as exc:
            raise VisionApiError(f"model list unreachable: {exc.reason}") from None
        except (OSError, ValueError) as exc:
            raise VisionApiError(f"model list failed: {exc}") from None
        items = payload.get("data") if isinstance(payload, dict) else None
        if not isinstance(items, list):
            raise VisionApiError("model list response has no data array")
        return sorted({str(m["id"]) for m in items if isinstance(m, dict) and m.get("id")})

    def _build_openai_payload(self, challenge: cs.Challenge) -> tuple[dict[str, str], dict[str, Any]]:
        content: list[dict[str, Any]] = [
            {
                "type": "text",
                "text": (
                    f"Challenge prompt: {challenge.prompt}\n"
                    f"Grid: {challenge.grid} ({len(challenge.tiles)} tiles, numbered 1..{len(challenge.tiles)} "
                    "in reading order: left to right, top to bottom)."
                ),
            }
        ]
        for i, raw in enumerate(challenge.examples, start=1):
            content.append({"type": "text", "text": f"Example {i} of the target:"})
            content.append({
                "type": "image_url",
                "image_url": {"url": f"data:image/png;base64,{cs.b64(raw)}", "detail": "high"},
            })
        for i, raw in enumerate(challenge.tiles, start=1):
            content.append({"type": "text", "text": f"Tile {i}:"})
            content.append({
                "type": "image_url",
                "image_url": {"url": f"data:image/png;base64,{cs.b64(raw)}", "detail": "high"},
            })
        content.append({
            "type": "text",
            "text": 'Return ONLY JSON: {"tiles": [<1-based integers>], "reason": "<short note>"}.',
        })
        headers = self._headers()
        body: dict[str, Any] = {
            "model": self.model,
            "temperature": 0,
            "max_tokens": 256,
            "messages": [
                {"role": "system", "content": SYSTEM_PROMPT},
                {"role": "user", "content": content},
            ],
        }
        return headers, body

    def _build_anthropic_payload(self, challenge: cs.Challenge) -> tuple[dict[str, str], dict[str, Any]]:
        content: list[dict[str, Any]] = [
            {
                "type": "text",
                "text": (
                    f"Challenge prompt: {challenge.prompt}\n"
                    f"Grid: {challenge.grid} ({len(challenge.tiles)} tiles, numbered 1..{len(challenge.tiles)} "
                    "in reading order: left to right, top to bottom)."
                ),
            }
        ]
        for i, raw in enumerate(challenge.examples, start=1):
            content.append({"type": "text", "text": f"Example {i} of the target:"})
            content.append({
                "type": "image",
                "source": {"type": "base64", "media_type": "image/png", "data": cs.b64(raw)},
            })
        for i, raw in enumerate(challenge.tiles, start=1):
            content.append({"type": "text", "text": f"Tile {i}:"})
            content.append({
                "type": "image",
                "source": {"type": "base64", "media_type": "image/png", "data": cs.b64(raw)},
            })
        content.append({
            "type": "text",
            "text": 'Return ONLY JSON: {"tiles": [<1-based integers>], "reason": "<short note>"}.',
        })
        headers = self._headers()
        body: dict[str, Any] = {
            "model": self.model,
            "temperature": 0,
            "max_tokens": 256,
            "system": SYSTEM_PROMPT,
            "messages": [{"role": "user", "content": content}],
        }
        return headers, body

    @staticmethod
    def _extract_response_text(provider: str, payload: dict[str, Any]) -> str:
        if provider == "anthropic":
            parts: list[str] = []
            for block in payload.get("content") or []:
                if isinstance(block, dict) and block.get("type") == "text" and block.get("text"):
                    parts.append(str(block["text"]))
            return "\n".join(parts).strip()

        # OpenAI Chat Completions format
        choices = payload.get("choices") or []
        if not choices or not isinstance(choices[0], dict):
            return ""
        msg = choices[0].get("message") or {}
        content = msg.get("content")
        if isinstance(content, str):
            return content.strip()
        if isinstance(content, list):
            parts = []
            for part in content:
                if isinstance(part, dict) and part.get("type") == "text" and part.get("text"):
                    parts.append(str(part["text"]))
            return "\n".join(parts).strip()
        return ""

    def select_tiles(self, challenge: cs.Challenge) -> dict[str, Any]:
        """Query the Vision LLM and return {"tiles", "reason", "raw_text", "provider", "model"}."""
        if self.provider == "anthropic":
            headers, body = self._build_anthropic_payload(challenge)
        else:
            headers, body = self._build_openai_payload(challenge)

        if not self.endpoint.startswith(("http://", "https://")):
            raise VisionApiError("vision API endpoint must use http:// or https://")
        req = urllib.request.Request(  # noqa: S310  # nosec B310
            self.endpoint,
            data=json.dumps(body).encode("utf-8"),
            headers=headers,
            method="POST",
        )
        opener = self._build_opener()
        try:
            with opener.open(req, timeout=self.timeout) as resp:
                raw_resp = resp.read(512 * 1024).decode("utf-8", "replace")
        except urllib.error.HTTPError as exc:
            detail = exc.read(1500).decode("utf-8", "replace")
            raise VisionApiError(f"{self.provider} HTTP {exc.code}: {detail}") from None
        except urllib.error.URLError as exc:
            raise VisionApiError(f"{self.provider} unreachable: {exc.reason}") from None
        except Exception as exc:
            raise VisionApiError(f"{self.provider} request failed: {exc}") from None

        try:
            payload = json.loads(raw_resp)
        except json.JSONDecodeError as exc:
            raise VisionApiError(f"{self.provider} returned invalid JSON: {exc}") from None

        text = self._extract_response_text(self.provider, payload)
        tiles, reason = parse_tile_selection(text, len(challenge.tiles))
        return {
            "tiles": tiles,
            "reason": reason,
            "raw_text": text[:300],
            "provider": self.provider,
            "model": self.model,
        }


class CaptchaSolver:
    """Drives the open hCaptcha tile challenge via direct Vision API calls."""

    def __init__(
        self,
        bridge: CaptchaBridge,
        client: VisionClient,
        *,
        max_rounds: int = 5,
    ) -> None:
        self.bridge = bridge
        self.client = client
        self.max_rounds = max(1, int(max_rounds))
        self.enabled = True

    @property
    def ready(self) -> bool:
        """True when the solver is switched on and has an endpoint, key and model."""
        return self.enabled and self.client.configured

    def reconfigure(self, client: VisionClient, *, max_rounds: int, enabled: bool) -> None:
        """Swap in new settings; a solve already running keeps the client it started with."""
        self.client = client
        self.max_rounds = max(1, int(max_rounds))
        self.enabled = bool(enabled)

    def _read_board(self, attempt: int) -> dict[str, Any]:
        def work() -> dict[str, Any]:
            page = self.bridge.page
            if page is None:
                raise RuntimeError("No active browser page is bound to the captcha bridge")
            if cs.token_length(page) > 20:
                return {"already_solved": True}
            # Only the visibly open board counts: a hidden or stale challenge iframe has no tiles
            # and would make every remaining round read as "no tiles visible".
            frame = cs.find_open_challenge_frame(page)
            if frame is None or not cs.is_frame_attached(frame):
                if cs.token_length(page) > 20:
                    return {"already_solved": True}
                return {"already_solved": False, "missing_frame": True}
            challenge = cs.read_challenge(frame, attempt=attempt)
            return {"already_solved": False, "challenge": challenge}

        return self.bridge.commands.call(work, timeout=60.0)

    def _apply_and_submit(self, indices: list[int]) -> dict[str, Any]:
        def work() -> dict[str, Any]:
            page = self.bridge.page
            if page is None:
                raise RuntimeError("No active browser page is bound to the captcha bridge")
            frame = cs.find_open_challenge_frame(page)
            if frame is None or not cs.is_frame_attached(frame):
                token = cs.token_length(page)
                return {"accepted": token > 20, "token_length": token, "challenge_gone": True}
            sel = cs.select_tiles(frame, indices)
            res = cs.submit(frame)
            res["selected"] = sel.get("selected", [])
            res["token_length"] = cs.token_length(page)
            self.bridge.last_submit = res
            if res.get("accepted"):
                self.bridge.solved.set()
            return res

        return self.bridge.commands.call(work, timeout=60.0)

    def solve(self, *, on_event: Any = None) -> dict[str, Any]:
        def emit(level: str, message: str) -> None:
            # The session's own event log already writes to the process log; only log here
            # when nobody else will.
            self.bridge.note(message, log_it=on_event is None)
            if on_event:
                on_event(level, message)

        client, max_rounds = self.client, self.max_rounds
        rounds: list[dict[str, Any]] = []
        empty_rounds = 0
        for n in range(1, max_rounds + 1):
            if self.bridge.cancelled.is_set():
                return {"solved": False, "cancelled": True, "rounds": rounds}
            self.bridge.attempt = n
            board = self._read_board(n)
            if board.get("already_solved"):
                self.bridge.solved.set()
                emit("info", "hCaptcha already cleared")
                return {"solved": True, "rounds": rounds}
            if board.get("missing_frame"):
                # The board closed without a token (hCaptcha resets it after too many misses).
                # Hand back so the caller clicks the checkbox again instead of spending rounds.
                emit("warn", f"Round {n}/{max_rounds}: challenge closed without a token")
                rounds.append({"round": n, "error": "challenge closed"})
                return {"solved": False, "closed": True, "rounds": rounds}

            challenge: cs.Challenge | None = board.get("challenge")
            if challenge is None or not challenge.tiles:
                # Brief grace wait in case hCaptcha is still swapping tiles between boards
                time.sleep(1.2)
                board = self._read_board(n)
                if board.get("already_solved"):
                    self.bridge.solved.set()
                    return {"solved": True, "rounds": rounds}
                challenge = board.get("challenge")
                if challenge is None or not challenge.tiles:
                    emit("warn", f"Round {n}/{max_rounds}: no challenge tiles visible")
                    rounds.append({"round": n, "error": "no tiles visible"})
                    empty_rounds += 1
                    if empty_rounds >= 2:
                        return {"solved": False, "closed": True, "rounds": rounds}
                    continue
            empty_rounds = 0

            if challenge.blank_tiles * 2 > len(challenge.tiles):
                # Answering a board of loading placeholders submits a wrong (empty) answer and
                # costs a round; let the images finish loading instead.
                emit("warn", f"Round {n}/{max_rounds}: {challenge.blank_tiles} tiles still loading; re-reading")
                time.sleep(1.5)
                board = self._read_board(n)
                if board.get("already_solved"):
                    self.bridge.solved.set()
                    return {"solved": True, "rounds": rounds}
                challenge = board.get("challenge") or challenge
                if challenge.blank_tiles * 2 > len(challenge.tiles):
                    rounds.append({"round": n, "error": "tiles still loading"})
                    continue

            emit(
                "info",
                f"Vision solver ({client.provider}/{client.model}) round {n}/{max_rounds}: "
                f"{challenge.prompt!r} ({len(challenge.tiles)} tiles, {len(challenge.examples)} examples)",
            )
            if self.bridge.cancelled.is_set():
                return {"solved": False, "cancelled": True, "rounds": rounds}
            try:
                decision = client.select_tiles(challenge)
            except VisionApiError as exc:
                emit("error", f"Vision API failed on round {n}: {exc}")
                rounds.append({"round": n, "error": str(exc)[:300]})
                break

            picked = decision["tiles"]
            reason = decision["reason"]
            emit(
                "info",
                f"Vision solver selected tiles {picked}" + (f" — {reason}" if reason else ""),
            )

            submit_res = self._apply_and_submit(picked)
            round_rec = {
                "round": n,
                "prompt": challenge.prompt,
                "tile_count": len(challenge.tiles),
                "picked": picked,
                "selected": submit_res.get("selected", []),
                "reason": reason,
                "accepted": bool(submit_res.get("accepted")),
                "button": submit_res.get("button", ""),
                "retry": bool(submit_res.get("retry")),
            }
            rounds.append(round_rec)

            if submit_res.get("accepted") or self.bridge.solved.is_set():
                self.bridge.solved.set()
                emit("info", "hCaptcha accepted the answer")
                return {"solved": True, "rounds": rounds}

            if submit_res.get("retry"):
                emit("warn", "hCaptcha asked to try again; reading fresh images")
            else:
                emit("info", "hCaptcha served another board; continuing")
            time.sleep(1.0)

        return {"solved": self.bridge.solved.is_set(), "rounds": rounds}
