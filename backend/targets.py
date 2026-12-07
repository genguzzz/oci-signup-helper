"""Site endpoints loaded from the environment.

Hostnames and page-text markers stay in this module so prompts, logs, and the
panel do not name the vendor. Override any value in assist.env.
"""

from __future__ import annotations

import os


def _env(name: str, default: str) -> str:
    raw = os.environ.get(name, "").strip()
    return raw or default


def site_page_url() -> str:
    raw = _env("SITE_PAGE_URL", "https://signup.oraclecloud.com/")
    return raw if raw.endswith("/") else raw + "/"


def site_link_host() -> str:
    return _env("SITE_LINK_HOST", "oraclecloud.com").lower()


def site_mail_from() -> str:
    return _env("SITE_MAIL_FROM", "oracle")


def site_done_host() -> str:
    return _env("SITE_DONE_HOST", "cloud.oracle.com").lower()


def site_payment_host() -> str:
    """Host of the payment dialog iframe."""
    return _env("SITE_PAYMENT_HOST", "shop.oracle.com").lower()


def site_agreement_label() -> str:
    return _env("SITE_AGREEMENT_LABEL", "Oracle Cloud Services Agreement")


def site_welcome_marker() -> str:
    return _env("SITE_WELCOME_MARKER", "welcome to oracle cloud").lower()
