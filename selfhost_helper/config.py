"""Environment-based configuration with strict localhost, Docker, and proxy guardrails.

Site hostnames are loaded separately by targets.py from the same environment.
"""

from __future__ import annotations

import ipaddress
import os
import shutil
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import urlparse

LOCAL_HOSTS = {"127.0.0.1", "localhost", "::1"}
DOCKER_INTERNAL_HOSTS = {"host.docker.internal", "gateway.docker.internal"}
ALLOWED_TELEGRAM_HOSTS = {"api.telegram.org"}
VALID_CAPTCHA_PROVIDERS = {"auto", "openai", "anthropic"}


def is_local_or_private_host(hostname: str) -> bool:
    """Return True if hostname is loopback, a Docker service name, or RFC1918/private IP."""
    host = (hostname or "").strip().lower().strip("[]")
    if not host:
        return False
    if host in LOCAL_HOSTS or host in DOCKER_INTERNAL_HOSTS:
        return True
    # Single-label Docker Compose service hostnames (e.g. "mailhub", "novnc", "xray")
    if "." not in host and ":" not in host and host.replace("-", "").replace("_", "").isalnum():
        return True
    try:
        ip = ipaddress.ip_address(host)
        if ip.is_link_local:
            return False
        return bool(ip.is_loopback or ip.is_private)
    except ValueError:
        return False


@dataclass(frozen=True)
class Config:
    listen_host: str
    listen_port: int
    vault_password: str
    admin_password: str
    data_dir: Path
    data_ttl_minutes: int
    public_url: str
    draft_profile_file: Path | None
    purge_draft_file: bool
    mailhub_url: str
    mailhub_token: str
    telegram_bot_token: str
    telegram_allowed_chat_id: str
    telegram_proxy_url: str
    telegram_api_base: str
    telegram_poll_seconds: int
    browser_proxy_url: str
    novnc_url: str
    novnc_display: str
    browser_enabled: bool
    browser_headless: bool
    browser_kernel: str
    captcha_api_provider: str
    captcha_api_base: str
    captcha_api_key: str
    captcha_model: str
    captcha_api_proxy: str
    captcha_max_rounds: int
    captcha_solve_enabled: bool
    allow_non_local: bool = False
    # "session": one private Xvfb + x11vnc per browser session, bridged by the panel (no VNC ports).
    # "shared": legacy single display (SELFHOST_NOVNC_DISPLAY) behind an external websockify.
    display_mode: str = "shared"
    novnc_web_root: Path = Path("/usr/share/novnc")
    runtime_dir: Path = Path("run")  # load_config puts it under data_dir
    operator_idle_minutes: int = 30
    proxy_presets_raw: str = ""
    # Proxy pool: sing-box binary (empty = PATH or <data_dir>/bin) and the first local inbound port.
    singbox_bin: str = ""
    singbox_port_base: int = 21000

    @property
    def captcha_solver_configured(self) -> bool:
        return bool(self.captcha_api_base and self.captcha_api_key and self.captcha_model)

    @property
    def captcha_solver_active(self) -> bool:
        return bool(self.captcha_solve_enabled and self.captcha_solver_configured)

    @property
    def mailhub_enabled(self) -> bool:
        return bool(self.mailhub_url and self.mailhub_token)

    @property
    def telegram_enabled(self) -> bool:
        return bool(self.telegram_bot_token and self.telegram_allowed_chat_id)

    @property
    def browser_proxy_allowed(self) -> bool:
        if not self.browser_proxy_url:
            return False
        host = (urlparse(self.browser_proxy_url).hostname or "").lower()
        if host in LOCAL_HOSTS:
            return True
        return self.allow_non_local and is_local_or_private_host(host)


def _parse_bool(raw: str, default: bool = False) -> bool:
    if not raw:
        return default
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def _assert_no_ctrl_or_ws(val: str, name: str) -> None:
    if any(ord(ch) <= 0x20 or ord(ch) == 0x7F for ch in val):
        raise ValueError(f"{name} must not contain whitespace or control characters")


def _validate_service_url(raw: str, name: str, *, allow_non_local: bool = False) -> str:
    if not raw:
        return ""
    _assert_no_ctrl_or_ws(raw, name)
    parsed = urlparse(raw)
    if parsed.scheme not in {"http", "https"}:
        raise ValueError(f"{name} must use http or https")
    host = (parsed.hostname or "").lower()
    if host not in LOCAL_HOSTS:
        if not (allow_non_local and is_local_or_private_host(host)):
            raise ValueError(f"{name} must point to a local host on this server")
    return raw.rstrip("/")


def _validate_http_url(raw: str, name: str) -> str:
    if not raw:
        return ""
    _assert_no_ctrl_or_ws(raw, name)
    parsed = urlparse(raw)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname:
        raise ValueError(f"{name} must be a valid http or https URL")
    return raw.rstrip("/")


def _validate_telegram_api_base(raw: str) -> str:
    base = (raw or "https://api.telegram.org").strip().rstrip("/")
    parsed = urlparse(base)
    host = (parsed.hostname or "").lower()
    if parsed.scheme not in {"http", "https"}:
        raise ValueError("TELEGRAM_API_BASE must use http or https")
    if host not in ALLOWED_TELEGRAM_HOSTS and host not in LOCAL_HOSTS:
        raise ValueError("TELEGRAM_API_BASE must be https://api.telegram.org (or localhost in tests)")
    return base


def validate_loopback_proxy_url(
    raw: str,
    *,
    allow_empty: bool = True,
    allow_non_local: bool = False,
) -> str:
    val = (raw or "").strip()
    if not val:
        if allow_empty:
            return ""
        raise ValueError("proxy URL is required")
    _assert_no_ctrl_or_ws(val, "proxy URL")
    parsed = urlparse(val)
    if parsed.scheme not in {"socks5", "socks5h", "http", "https"}:
        raise ValueError("proxy URL must use socks5, socks5h, http, or https")
    if not parsed.hostname or not parsed.port:
        raise ValueError("proxy URL must include host and port")
    host = (parsed.hostname or "").lower()
    if host not in LOCAL_HOSTS:
        if not (allow_non_local and is_local_or_private_host(host)):
            raise ValueError("proxy URL must point to a loopback address on this server (127.0.0.1 / localhost)")
    return val


def _validate_proxy_url(raw: str, name: str = "TELEGRAM_PROXY_URL") -> str:
    val = raw.strip()
    if not val:
        return ""
    _assert_no_ctrl_or_ws(val, name)
    parsed = urlparse(val)
    if parsed.scheme not in {"socks5", "socks5h", "http", "https"}:
        raise ValueError(f"{name} must use socks5, socks5h, http, or https")
    if not parsed.hostname or not parsed.port:
        raise ValueError(f"{name} must include host and port")
    return val


def _resolve_captcha_config(env: dict[str, str]) -> tuple[str, str, str, str]:
    """Resolve provider, api_base, api_key, model from CAPTCHA_* or standard OpenAI/Anthropic envs."""
    provider = (env.get("CAPTCHA_API_PROVIDER", "") or "auto").strip().lower()
    if provider not in VALID_CAPTCHA_PROVIDERS:
        raise ValueError("CAPTCHA_API_PROVIDER must be one of: auto, openai, anthropic")

    api_base = (env.get("CAPTCHA_API_BASE", "") or "").strip()
    api_key = (env.get("CAPTCHA_API_KEY", "") or "").strip()
    model = (env.get("CAPTCHA_MODEL", "") or "").strip()

    if not api_base:
        if provider == "anthropic":
            api_base = (env.get("ANTHROPIC_BASE_URL", "") or "https://api.anthropic.com").strip()
        elif provider == "openai":
            api_base = (env.get("OPENAI_BASE_URL", "") or "").strip()
        else:
            api_base = (
                env.get("OPENAI_BASE_URL", "").strip()
                or env.get("ANTHROPIC_BASE_URL", "").strip()
            )

    if not api_key:
        if provider == "anthropic":
            api_key = env.get("ANTHROPIC_API_KEY", "").strip()
        elif provider == "openai":
            api_key = env.get("OPENAI_API_KEY", "").strip()
        else:
            api_key = (
                env.get("OPENAI_API_KEY", "").strip()
                or env.get("ANTHROPIC_API_KEY", "").strip()
            )

    if not model:
        model = (
            env.get("OPENAI_MODEL", "").strip()
            or env.get("ANTHROPIC_MODEL", "").strip()
        )

    # Default official bases when only key + model are provided
    if not api_base and api_key:
        if provider == "anthropic" or (
            provider == "auto" and not env.get("OPENAI_API_KEY", "").strip() and env.get("ANTHROPIC_API_KEY", "").strip()
        ):
            api_base = "https://api.anthropic.com"
        else:
            api_base = "https://api.openai.com/v1"

    api_base = _validate_http_url(api_base, "CAPTCHA_API_BASE") if api_base else ""

    if provider == "auto" and api_base:
        lower_base = api_base.lower()
        if "anthropic.com" in lower_base or lower_base.endswith("/messages"):
            provider = "anthropic"
        else:
            provider = "openai"

    return provider, api_base, api_key, model


def load_config(environ: dict[str, str] | None = None) -> Config:
    env = os.environ if environ is None else environ
    allow_non_local = _parse_bool(env.get("SELFHOST_ALLOW_NON_LOCAL", ""), default=False)

    listen = env.get("SELFHOST_LISTEN", "127.0.0.1:8098").strip()
    if ":" not in listen:
        raise ValueError("SELFHOST_LISTEN must be host:port (e.g. 127.0.0.1:8098)")
    host, port_s = listen.rsplit(":", 1)
    host = host.strip("[]")
    if host not in LOCAL_HOSTS:
        if not (allow_non_local and host in {"0.0.0.0", "::"}):  # noqa: S104  # nosec B104
            raise ValueError("SELFHOST_LISTEN must bind to localhost only (127.0.0.1, localhost, or ::1)")
    port = int(port_s)
    if not (1 <= port <= 65535):
        raise ValueError("SELFHOST_LISTEN port out of range")

    vault_password = env.get("SELFHOST_PASSWORD", "").strip()
    if len(vault_password) < 8:
        raise ValueError("SELFHOST_PASSWORD is required and must be at least 8 characters")
    # Login secret is separate from the vault key so it can be rotated
    # without re-encrypting cards and tasks.
    admin_password = env.get("SELFHOST_ADMIN_PASSWORD", "").strip() or vault_password
    if len(admin_password) < 8:
        raise ValueError("SELFHOST_ADMIN_PASSWORD must be at least 8 characters")

    data_dir = Path(env.get("SELFHOST_DATA_DIR", "/var/lib/selfhost")).expanduser()
    ttl = int(env.get("SELFHOST_DATA_TTL_MINUTES", "120"))
    if not (5 <= ttl <= 43200):
        raise ValueError("SELFHOST_DATA_TTL_MINUTES must be between 5 and 43200")

    draft_raw = env.get("SELFHOST_DRAFT_PROFILE_FILE", "").strip()
    draft_path = Path(draft_raw).expanduser() if draft_raw else None

    mailhub_url = _validate_service_url(
        env.get("MAILHUB_URL", "").strip(),
        "MAILHUB_URL",
        allow_non_local=allow_non_local,
    )
    mailhub_token = env.get("MAILHUB_TOKEN", "").strip()

    tg_token = env.get("TELEGRAM_BOT_TOKEN", "").strip()
    tg_chat = env.get("TELEGRAM_ALLOWED_CHAT_ID", "").strip()
    if tg_token and not tg_chat:
        raise ValueError("TELEGRAM_ALLOWED_CHAT_ID is required whenever TELEGRAM_BOT_TOKEN is set")
    if tg_chat and not (tg_chat.lstrip("-").isdigit()):
        raise ValueError("TELEGRAM_ALLOWED_CHAT_ID must be a numeric Telegram chat ID")

    tg_proxy = _validate_proxy_url(env.get("TELEGRAM_PROXY_URL", ""), "TELEGRAM_PROXY_URL")
    tg_base = _validate_telegram_api_base(env.get("TELEGRAM_API_BASE", ""))
    tg_poll = int(env.get("TELEGRAM_POLL_SECONDS", "25"))
    if not (1 <= tg_poll <= 50):
        raise ValueError("TELEGRAM_POLL_SECONDS must be between 1 and 50")

    browser_proxy = validate_loopback_proxy_url(
        env.get("SELFHOST_BROWSER_PROXY_URL", "socks5://127.0.0.1:10808"),
        allow_empty=True,
        allow_non_local=allow_non_local,
    )

    novnc = env.get("SELFHOST_NOVNC_URL", "").strip().rstrip("/")
    if novnc:
        novnc = _validate_service_url(novnc, "SELFHOST_NOVNC_URL", allow_non_local=allow_non_local)
        parsed_novnc = urlparse(novnc)
        novnc_host = parsed_novnc.hostname or "127.0.0.1"
        novnc_port = parsed_novnc.port or 6080
        novnc = f"{parsed_novnc.scheme}://{novnc_host}:{novnc_port}{parsed_novnc.path or ''}"
    novnc_display = env.get("SELFHOST_NOVNC_DISPLAY", ":99").strip()
    browser_enabled = _parse_bool(env.get("SELFHOST_BROWSER_ENABLED", ""), default=True)
    novnc_web_root = Path(env.get("SELFHOST_NOVNC_WEB_ROOT", "/usr/share/novnc").strip() or "/usr/share/novnc")
    has_vnc_display = bool(shutil.which("Xvnc") or (shutil.which("Xvfb") and shutil.which("x11vnc")))
    session_capable = has_vnc_display and (novnc_web_root / "vnc.html").is_file()
    display_mode = env.get("SELFHOST_DISPLAY_MODE", "").strip().lower() or ("session" if session_capable else "shared")
    if display_mode not in ("session", "shared"):
        raise ValueError("SELFHOST_DISPLAY_MODE must be 'session' or 'shared'")
    operator_idle_minutes = int(env.get("SELFHOST_OPERATOR_IDLE_MINUTES", "30"))
    if not (0 <= operator_idle_minutes <= 1440):
        raise ValueError("SELFHOST_OPERATOR_IDLE_MINUTES must be between 0 and 1440")
    browser_headless = _parse_bool(
        env.get("SELFHOST_BROWSER_HEADLESS", ""), default=not (novnc or display_mode == "session")
    )
    browser_kernel = env.get("SELFHOST_BROWSER_KERNEL", "cloakbrowser").strip().lower() or "cloakbrowser"
    if browser_kernel not in ("cloakbrowser", "chromium"):
        browser_kernel = "cloakbrowser"

    singbox_port_base = int(env.get("SELFHOST_SINGBOX_PORT_BASE", "21000") or 21000)
    if not (1024 <= singbox_port_base <= 65000):
        raise ValueError("SELFHOST_SINGBOX_PORT_BASE must be between 1024 and 65000")

    captcha_provider, captcha_base, captcha_key, captcha_model = _resolve_captcha_config(env)
    captcha_proxy = _validate_proxy_url(env.get("CAPTCHA_API_PROXY", ""), "CAPTCHA_API_PROXY")
    captcha_max_rounds = int(env.get("CAPTCHA_MAX_ROUNDS", "5"))
    if not (1 <= captcha_max_rounds <= 10):
        raise ValueError("CAPTCHA_MAX_ROUNDS must be between 1 and 10")
    solve_flag = _parse_bool(
        env.get("SELFHOST_CAPTCHA_SOLVE", ""),
        default=bool(captcha_base and captcha_key and captcha_model),
    )

    return Config(
        listen_host=host,
        listen_port=port,
        vault_password=vault_password,
        admin_password=admin_password,
        data_dir=data_dir,
        data_ttl_minutes=ttl,
        public_url=env.get("SELFHOST_PUBLIC_URL", "").strip().rstrip("/"),
        draft_profile_file=draft_path,
        purge_draft_file=_parse_bool(env.get("SELFHOST_PURGE_DRAFT_FILE", ""), default=False),
        mailhub_url=mailhub_url,
        mailhub_token=mailhub_token,
        telegram_bot_token=tg_token,
        telegram_allowed_chat_id=tg_chat,
        telegram_proxy_url=tg_proxy,
        telegram_api_base=tg_base,
        telegram_poll_seconds=tg_poll,
        browser_proxy_url=browser_proxy,
        novnc_url=novnc,
        novnc_display=novnc_display,
        display_mode=display_mode,
        novnc_web_root=novnc_web_root,
        runtime_dir=Path(env.get("SELFHOST_RUNTIME_DIR", "").strip() or data_dir / "run"),
        operator_idle_minutes=operator_idle_minutes,
        browser_enabled=browser_enabled,
        browser_headless=browser_headless,
        browser_kernel=browser_kernel,
        captcha_api_provider=captcha_provider,
        captcha_api_base=captcha_base,
        captcha_api_key=captcha_key,
        captcha_model=captcha_model,
        captcha_api_proxy=captcha_proxy,
        captcha_max_rounds=captcha_max_rounds,
        captcha_solve_enabled=bool(solve_flag),
        allow_non_local=allow_non_local,
        proxy_presets_raw=env.get("SELFHOST_PROXY_PRESETS", "").strip(),
        singbox_bin=env.get("SELFHOST_SINGBOX_BIN", "").strip(),
        singbox_port_base=singbox_port_base,
    )
