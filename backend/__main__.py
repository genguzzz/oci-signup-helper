"""CLI entrypoint for selfhost-helper."""

from __future__ import annotations

import argparse
import json
import logging
import signal
import sys
import threading
from typing import Callable

from . import __version__
from .browser_manager import NOVNC_TASK_PLACEHOLDER, BrowserManager
from .cards import CardVault, CardVaultError
from .config import load_config
from .engine import TaskEngine
from .mail_locator import MailLocator
from . import novnc_assets
from .notify import EV_PROXY, Message, NotifyHub
from .proxy_pool import ProxyPool, SingBoxRunner, resolve_singbox_binary
from .privacy import RedactingFilter
from .resources import ResourceVault
from .server import AssistantHTTPServer
from .store import EncryptedStateStore, VaultKeyError
from .telegram_bot import TelegramBot, TelegramClient
from .display_pool import DisplayPool
from .vnc_guard import ensure_healthy_x11vnc


class _DynamicSecretsFilter(logging.Filter):
    """Redact secrets that are configured at runtime from the panel (bot token, Bark device keys)."""

    def __init__(self, source: Callable[[], tuple[str, ...]]) -> None:
        super().__init__()
        self._source = source

    def filter(self, record: logging.LogRecord) -> bool:
        secrets = self._source()
        if not secrets:
            return True
        msg = record.getMessage()
        for secret in secrets:
            if secret and len(secret) >= 4:
                msg = msg.replace(secret, "[REDACTED]")
        record.msg, record.args = msg, None
        return True


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Self-hosted helper panel service")
    parser.add_argument("--version", action="store_true", help="Print build version and exit")
    parser.add_argument(
        "--import-cards",
        metavar="PATH",
        help="Import cards from a local file (format: Name, Number, CVV, MM/YYYY) into the encrypted vault and exit",
    )
    args = parser.parse_args(argv)
    if args.version:
        print(__version__)
        return 0

    cfg = load_config()

    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(logging.Formatter("%(asctime)s level=%(levelname)s logger=%(name)s msg=%(message)s"))
    handler.addFilter(
        RedactingFilter((
            cfg.admin_password,
            cfg.vault_password,
            cfg.mailhub_token,
            cfg.telegram_bot_token,
            cfg.captcha_api_key,
        ))
    )
    root = logging.getLogger()
    root.handlers.clear()
    root.addHandler(handler)
    root.setLevel(logging.INFO)

    try:
        store = EncryptedStateStore(cfg.data_dir, cfg.vault_password)
        cards = CardVault(store)
    except (VaultKeyError, CardVaultError) as exc:
        logging.error("refusing to start: %s (data dir left untouched)", exc)
        return 2

    if args.import_cards:
        res = cards.import_file(args.import_cards)
        # Counts only. Card numbers, CVV, names, and expiry never leave the process.
        summary = {
            "imported_count": res["imported_count"],
            "skipped_count": res["skipped_count"],
            "error_count": res["error_count"],
            "stored_count": len(cards.list_cards()),
        }
        print(json.dumps(summary, ensure_ascii=False))
        return 0

    resources = ResourceVault(store, allow_non_local=cfg.allow_non_local)
    locator = (
        MailLocator(cfg.mailhub_url, cfg.mailhub_token, allow_non_local=cfg.allow_non_local)
        if cfg.mailhub_enabled
        else None
    )
    engine = TaskEngine(cfg, store, cards, resources=resources, mail_locator=locator)

    notify_hub = NotifyHub(store, allow_non_local=cfg.allow_non_local, public_url=cfg.public_url)
    engine.set_notify_hub(notify_hub)
    handler.addFilter(_DynamicSecretsFilter(lambda: notify_hub.secrets))

    singbox_bin = resolve_singbox_binary(cfg.singbox_bin, cfg.data_dir)
    if not singbox_bin:
        logging.info("sing-box not found; subscription nodes are stored but not served")
    proxy_pool = ProxyPool(
        store,
        SingBoxRunner(singbox_bin, cfg.runtime_dir / "singbox") if singbox_bin else None,
        port_base=cfg.singbox_port_base,
        on_change=lambda: engine.bus.publish("state", engine.bootstrap_snapshot()),
        on_alert=lambda title, body: notify_hub.emit(Message(EV_PROXY, f"🌐 {title}", body)),
    )
    engine.set_proxy_pool(proxy_pool)
    pool_err = proxy_pool.apply()
    if pool_err:
        logging.warning("proxy pool: %s", pool_err)
    proxy_pool.start_auto_update()

    screenshots_dir = cfg.data_dir / "screenshots"
    screenshots_dir.mkdir(parents=True, exist_ok=True)

    browser: BrowserManager | None = None
    if cfg.browser_enabled:
        from .captcha_agent import CaptchaSolver, VisionClient
        from .mcp_captcha import CaptchaBridge
        from .solver_settings import SolverSettings

        # The solver always exists so the panel can configure it later; it only runs when ready.
        bridge = CaptchaBridge()
        solver = CaptchaSolver(bridge, VisionClient("", "", ""), max_rounds=cfg.captcha_max_rounds)
        solver_settings = SolverSettings(store, cfg, solver)
        engine.set_solver_settings(solver_settings)
        handler.addFilter(_DynamicSecretsFilter(lambda: solver_settings.secrets))
        solver_view = solver_settings.public_settings()
        if solver.ready:
            logging.getLogger("backend.captcha").info(
                "hCaptcha solver enabled via %s Vision API (%s, model=%s, max_rounds=%s, settings from %s)",
                solver.client.provider,
                solver_view["api_base"],
                solver_view["model"],
                solver_view["max_rounds"],
                solver_view["source"],
            )
        else:
            logging.getLogger("backend.captcha").info(
                "hCaptcha solver not configured; the challenge waits for the human until it is set in the panel"
            )

        session_mode = cfg.display_mode == "session" and not cfg.browser_headless
        if session_mode and not DisplayPool.available():
            logging.warning("SELFHOST_DISPLAY_MODE=session but neither Xvnc nor Xvfb+x11vnc is installed; using the shared display")
            session_mode = False
        display_pool = DisplayPool(cfg.runtime_dir) if session_mode else None
        viewer_page = "/novnc/vnc.html"
        if session_mode:
            # Content-versioned path: the panel serves it as immutable (see novnc_assets).
            novnc_version = novnc_assets.asset_version(cfg.novnc_web_root)
            viewer_page = f"/novnc/v/{novnc_version}/vnc.html" if novnc_version else "/novnc/v/vnc.html"
        viewer = f"{viewer_page}?autoconnect=1&resize=scale&reconnect=1&reconnect_delay=1000&quality=6&compression=2"
        browser = BrowserManager(
            proxy_url=cfg.browser_proxy_url,
            novnc_url=(
                f"{viewer}&path=novnc/websockify/{NOVNC_TASK_PLACEHOLDER}"
                if session_mode
                else f"{viewer}&path=novnc/websockify" if cfg.novnc_url else ""
            ),
            display_pool=display_pool,
            operator_idle_seconds=cfg.operator_idle_minutes * 60,
            display=cfg.novnc_display,
            headless=cfg.browser_headless,
            browser_kernel=cfg.browser_kernel,
            data_dir=cfg.data_dir,
            screenshots_dir=screenshots_dir,
            on_state=engine.on_browser_state,
            bridge=bridge,
            solver=solver,
            mail=locator,
        )
        engine.set_browser(browser)

    bot: TelegramBot | None = None
    if cfg.telegram_enabled:
        tg_client = TelegramClient(
            token=cfg.telegram_bot_token,
            api_base=cfg.telegram_api_base,
            proxy_url=cfg.telegram_proxy_url,
        )
        bot = TelegramBot(
            client=tg_client,
            allowed_chat_id=cfg.telegram_allowed_chat_id,
            on_status=engine.telegram_status_text,
            on_resume=engine.telegram_resume_text,
            on_pause=engine.telegram_pause_text,
            on_purge=engine.telegram_purge_text,
            poll_seconds=cfg.telegram_poll_seconds,
        )
        engine.set_notifier(bot.notify)
        bot.start()

    engine.start_reaper()
    engine.cache_trimmer.start_background()
    if cfg.novnc_url and cfg.novnc_display and not (browser and browser.display_pool):
        ensure_healthy_x11vnc(cfg.novnc_display)
    httpd = AssistantHTTPServer(cfg, engine, store.session_secret, browser=browser)

    stop_event = threading.Event()

    def _shutdown(signum: int, _frame: object) -> None:
        logging.info("received signal %s, shutting down", signum)
        stop_event.set()
        engine.stop_reaper()
        engine.cache_trimmer.cancel()
        httpd.close_streams()
        if browser:
            browser.shutdown()
        threading.Thread(target=httpd.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, _shutdown)
    signal.signal(signal.SIGINT, _shutdown)

    logging.info(
        "listening addr=%s:%s mailhub=%s captcha_solver=%s novnc=%s kernel=%s scheduler=True default_proxy=%s",
        cfg.listen_host,
        cfg.listen_port,
        cfg.mailhub_enabled,
        bool(engine.solver_settings and engine.solver_settings.ready),
        "per-session" if browser and browser.display_pool else bool(cfg.novnc_url),
        cfg.browser_kernel,
        cfg.browser_proxy_url or "direct",
    )
    try:
        httpd.serve_forever(poll_interval=0.5)
    finally:
        httpd.close_streams()
        if browser:
            browser.shutdown()
        if bot:
            bot.stop()
        proxy_pool.shutdown()
        notify_hub.shutdown()
        engine.stop_reaper()
        engine.cache_trimmer.cancel()
        httpd.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
