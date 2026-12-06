"""Verification-mail locator via mailhub.

Connects to localhost mailhub by default, or to a private/Docker service host
when allow_non_local=True.
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from typing import Any

from .config import LOCAL_HOSTS, is_local_or_private_host
from .targets import site_link_host, site_mail_from


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


class MailLocator:
    """Queries mailhub for the verification message and its link."""

    def __init__(
        self,
        base_url: str,
        token: str,
        timeout: float = 8.0,
        *,
        allow_non_local: bool = False,
    ) -> None:
        parsed = urllib.parse.urlparse(base_url)
        host = (parsed.hostname or "").lower()
        if host not in LOCAL_HOSTS:
            if not (allow_non_local and is_local_or_private_host(host)):
                raise ValueError("MailLocator only allows localhost mailhub URLs")
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout

    def locate_verification_mail(self, mailbox_email: str, *, since_seconds: int = 3600) -> dict[str, Any]:
        """Check whether a recent verification message is present in mailhub."""
        query = urllib.parse.urlencode({
            "to": mailbox_email,
            "from": site_mail_from(),
            "since": str(max(60, min(since_seconds, 86400))),
            "limit": "3",
        })
        url = f"{self.base_url}/api/messages?{query}"
        if not url.startswith(("http://", "https://")):
            raise RuntimeError("mailhub URL must use http:// or https://")
        req = urllib.request.Request(  # noqa: S310  # nosec B310
            url,
            headers={
                "Authorization": f"Bearer {self.token}",
                "Accept": "application/json",
            },
            method="GET",
        )
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with opener.open(req, timeout=self.timeout) as resp:
                payload = json.loads(resp.read(128 * 1024).decode("utf-8"))
        except urllib.error.HTTPError as exc:
            raise RuntimeError(f"mailhub returned HTTP {exc.code}") from None
        except urllib.error.URLError as exc:
            raise RuntimeError(f"mailhub unreachable: {exc.reason}") from None

        raw_items = payload.get("data") if isinstance(payload, dict) else []
        if not isinstance(raw_items, list):
            raw_items = []

        matches: list[dict[str, str]] = []
        for item in raw_items[:3]:
            if not isinstance(item, dict):
                continue
            matches.append({
                "from": str(item.get("from") or ""),
                "from_name": str(item.get("fromName") or ""),
                "subject": str(item.get("subject") or "(no subject)"),
                "received_at": str(item.get("receivedAt") or ""),
            })

        found = len(matches) > 0
        if found:
            latest = matches[0]
            notice = f"Verification email arrived: '{latest['subject']}' ({latest['received_at']})"
        else:
            notice = "No recent verification email found in mailhub yet."

        return {
            "checked_at": _utc_iso(),
            "found": found,
            "mailbox": mailbox_email,
            "matches": matches,
            "notice": notice,
        }

    def wait_for_verification_link(
        self,
        mailbox_email: str,
        *,
        since: str = "",
        timeout: int = 240,
    ) -> str:
        """Long-poll mailhub for the verification email and return its link.

        `since` may be an epoch-ms timestamp string (e.g. captured right before
        clicking #verifyMyEmail) or a lookback window in seconds.
        """
        since_val = str(since).strip() if since else str(max(300, timeout * 4))
        query = urllib.parse.urlencode({
            "to": mailbox_email,
            "from": site_mail_from(),
            "code": "0",
            "since": since_val,
            "timeout": str(max(10, min(timeout, 600))),
        })
        url = f"{self.base_url}/api/wait?{query}"
        if not url.startswith(("http://", "https://")):
            raise RuntimeError("mailhub URL must use http:// or https://")
        req = urllib.request.Request(  # noqa: S310  # nosec B310
            url,
            headers={"Authorization": f"Bearer {self.token}", "Accept": "application/json"},
            method="GET",
        )
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with opener.open(req, timeout=timeout + 30) as resp:
                payload = json.loads(resp.read(256 * 1024).decode("utf-8"))
        except urllib.error.HTTPError as exc:
            if exc.code == 404:
                return ""
            raise RuntimeError(f"mailhub returned HTTP {exc.code}") from None
        except urllib.error.URLError as exc:
            raise RuntimeError(f"mailhub unreachable: {exc.reason}") from None

        links = payload.get("links") or []
        host = site_link_host()
        for link in links:
            if isinstance(link, str) and host in link and ("verify" in link.lower() or "token" in link.lower()):
                return link
        for link in links:
            if isinstance(link, str) and host in link:
                return link
        return ""
