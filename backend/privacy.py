"""Privacy guards: Luhn check and automatic secret/PII redaction for logs."""

from __future__ import annotations

import logging
import re
from typing import Any

# Matches 13-19 digits with optional spaces/hyphens (potential payment card number).
CARD_CANDIDATE_RE = re.compile(r"(?<!\d)(?:\d[ -]?){13,19}(?!\d)")
# Matches common secret/token formats in log strings.
TELEGRAM_TOKEN_RE = re.compile(r"\b\d{6,12}:[A-Za-z0-9_-]{20,}\b")
BEARER_RE = re.compile(r"(Bearer\s+)[^\s\"']+", re.IGNORECASE)
API_KEY_HEADER_RE = re.compile(r"(x-api-key\s*[:=]\s*)[^\s\"',;]+", re.IGNORECASE)
SK_TOKEN_RE = re.compile(r"\b(?:sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b")
EMAIL_RE = re.compile(r"\b([A-Za-z0-9._%+-]{1,2})[A-Za-z0-9._%+-]*@([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b")
PHONE_RE = re.compile(r"\+\d[\d\s\-()]{7,}\d")


class ProhibitedDataError(ValueError):
    """Raised when a caller submits disallowed data to a restricted endpoint."""


def luhn_valid(digits: str) -> bool:
    d = re.sub(r"\D", "", digits or "")
    if not (13 <= len(d) <= 19) or not d.isdigit():
        return False
    total = 0
    alt = False
    for ch in reversed(d):
        n = ord(ch) - 48
        if alt:
            n *= 2
            if n > 9:
                n -= 9
        total += n
        alt = not alt
    return total % 10 == 0


_luhn_valid = luhn_valid


def contains_payment_card_number(text: str) -> bool:
    for match in CARD_CANDIDATE_RE.finditer(text or ""):
        digits = re.sub(r"\D", "", match.group(0))
        if luhn_valid(digits):
            return True
    return False


def assert_no_prohibited_payload(data: Any, *, allow_keys: set[str] | None = None) -> None:
    """Validate allowed keys on simple control endpoints."""
    if isinstance(data, dict) and allow_keys is not None:
        for key in data:
            key_s = str(key)
            if key_s not in allow_keys:
                raise ProhibitedDataError(f"unexpected field: {key_s}")


def redact_text(text: str, extra_secrets: tuple[str, ...] = ()) -> str:
    """Remove tokens, payment-card candidates, emails, and phones from log strings."""
    out = text
    for secret in extra_secrets:
        if secret and len(secret) >= 4:
            out = out.replace(secret, "[REDACTED]")
    out = TELEGRAM_TOKEN_RE.sub("[REDACTED_BOT_TOKEN]", out)
    out = BEARER_RE.sub(r"\1[REDACTED]", out)
    out = API_KEY_HEADER_RE.sub(r"\1[REDACTED]", out)
    out = SK_TOKEN_RE.sub("[REDACTED_KEY]", out)
    out = CARD_CANDIDATE_RE.sub(
        lambda m: "[REDACTED_CARD]" if luhn_valid(re.sub(r"\D", "", m.group(0))) else m.group(0),
        out,
    )
    out = EMAIL_RE.sub(r"\1***@\2", out)
    out = PHONE_RE.sub("[REDACTED_PHONE]", out)
    return out


class RedactingFilter(logging.Filter):
    """Logging filter that guarantees secrets and card numbers never land in logs."""

    def __init__(self, extra_secrets: tuple[str, ...] = ()) -> None:
        super().__init__()
        self._secrets = tuple(s for s in extra_secrets if s)

    def filter(self, record: logging.LogRecord) -> bool:
        import traceback

        try:
            rendered = record.getMessage()
        except Exception:
            rendered = str(record.msg)
        record.msg = redact_text(rendered, self._secrets)
        record.args = ()
        if record.exc_info:
            try:
                tb_text = "".join(traceback.format_exception(*record.exc_info))
            except Exception:
                tb_text = str(record.exc_info)
            record.exc_text = redact_text(tb_text, self._secrets).rstrip("\n")
            record.exc_info = None
        elif record.exc_text:
            record.exc_text = redact_text(str(record.exc_text), self._secrets)
        if record.stack_info:
            record.stack_info = redact_text(str(record.stack_info), self._secrets)
        return True
