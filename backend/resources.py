"""Encrypted vaults for Addresses, Phones, Emails, and Two-Form Presets.

All records are stored in `resources.enc` via EncryptedStateStore (AES-256-GCM,
mode 0600). Presets bundle every required field across both registration forms
(identity + account/region + billing address/phone) together with a payment
card ID, proxy URL, and automation flags.
"""

from __future__ import annotations

import re
import secrets
import threading
from datetime import datetime, timezone
from typing import Any

from .catalog import country_defaults, generate_auto_password
from .config import validate_loopback_proxy_url
from .store import EncryptedStateStore

EMAIL_RE = re.compile(r"^[^@\s]+@[^@\s]+\.[^@\s]+$")
VALID_CONTACT_STATUSES = {"active", "used", "retired"}
VALID_EMAIL_PROVIDERS = {"mailhub", "gmail", "nodeseek", "custom"}

PRESET_PROFILE_FIELDS = (
    # Form 1 - Identity
    "country",
    "account_type",
    "first_name",
    "last_name",
    "alternate_name",
    "email",
    # Form 2 - Account & Region
    "password",
    "department_name",
    "job_title",
    "account_name",
    "home_region",
    # Form 2 - Billing Address & Phone
    "address_line1",
    "address_line2",
    "city",
    "state_province",
    "postal_code",
    "county",
    "phone",
    # Browser locale overrides
    "locale",
    "timezone_id",
)

PRESET_REQUIRED_PROFILE_FIELDS = (
    "country",
    "first_name",
    "last_name",
    "email",
    "password",
    "account_name",
    "home_region",
    "address_line1",
    "city",
    "postal_code",
    "phone",
)


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def clean_phone_digits(raw: str) -> str:
    """Normalize phone to digits only (country code included, no leading '+')."""
    return re.sub(r"\D", "", (raw or "").strip())


class ResourceError(ValueError):
    """HTTP 400 validation error for resource vault operations."""


class ResourceNotFoundError(KeyError):
    """HTTP 404 not found error for resource vault operations."""


class ResourceVault:
    """Thread-safe encrypted store for addresses, phones, emails, and presets."""

    STORE_NAME = "resources"

    def __init__(self, store: EncryptedStateStore, *, allow_non_local: bool = False) -> None:
        self._store = store
        self._allow_non_local = bool(allow_non_local)
        self._lock = threading.RLock()
        self._addresses: dict[str, dict[str, Any]] = {}
        self._phones: dict[str, dict[str, Any]] = {}
        self._emails: dict[str, dict[str, Any]] = {}
        self._presets: dict[str, dict[str, Any]] = {}
        self._load()

    def _load(self) -> None:
        raw = self._store.load_named(self.STORE_NAME)
        if not isinstance(raw, dict):
            return
        for item in raw.get("addresses") or []:
            if isinstance(item, dict) and item.get("id"):
                self._addresses[str(item["id"])] = item
        for item in raw.get("phones") or []:
            if isinstance(item, dict) and item.get("id"):
                self._phones[str(item["id"])] = item
        for item in raw.get("emails") or []:
            if isinstance(item, dict) and item.get("id"):
                self._emails[str(item["id"])] = item
        for item in raw.get("presets") or []:
            if isinstance(item, dict) and item.get("id"):
                self._presets[str(item["id"])] = item

    def _save_unlocked(self) -> None:
        self._store.save_named(
            self.STORE_NAME,
            {
                "addresses": sorted(self._addresses.values(), key=lambda x: x.get("created_at", "")),
                "phones": sorted(self._phones.values(), key=lambda x: x.get("created_at", "")),
                "emails": sorted(self._emails.values(), key=lambda x: x.get("created_at", "")),
                "presets": sorted(self._presets.values(), key=lambda x: x.get("created_at", "")),
            },
        )

    def purge_all(self) -> None:
        with self._lock:
            self._addresses.clear()
            self._phones.clear()
            self._emails.clear()
            self._presets.clear()
            self._store.purge_named(self.STORE_NAME)

    # -------------------------------------------------------------- Addresses

    def _normalize_address(
        self,
        data: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        if not isinstance(data, dict):
            raise ResourceError("address payload must be a JSON object")

        def pick(key: str, default: str = "") -> str:
            if key in data and data[key] is not None:
                return str(data[key]).strip()
            if existing is not None:
                return str(existing.get(key) or default).strip()
            return default

        country = pick("country", "United States") or "United States"
        address_line1 = pick("address_line1")
        address_line2 = pick("address_line2")
        city = pick("city")
        state_province = pick("state_province")
        postal_code = pick("postal_code")
        county = pick("county")
        cdef = country_defaults(country)
        locale = pick("locale") or cdef["locale"]
        timezone_id = pick("timezone_id") or cdef["timezone"]
        notes = pick("notes")

        if not address_line1:
            raise ResourceError("address_line1 is required")
        if not city:
            raise ResourceError("city is required")
        if not postal_code:
            raise ResourceError("postal_code is required")

        label = pick("label")
        if not label:
            parts = [address_line1, city, state_province]
            label = ", ".join(p for p in parts if p)

        return {
            "label": label[:100],
            "country": country[:80],
            "address_line1": address_line1[:160],
            "address_line2": address_line2[:160],
            "city": city[:80],
            "state_province": state_province[:80],
            "postal_code": postal_code[:32],
            "county": county[:80],
            "locale": locale[:32],
            "timezone_id": timezone_id[:64],
            "notes": notes[:240],
        }

    def list_addresses(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._addresses.values(), key=lambda x: x.get("created_at", ""), reverse=True)
            return [dict(a) for a in ordered]

    def get_address(self, address_id: str) -> dict[str, Any] | None:
        with self._lock:
            a = self._addresses.get(address_id)
            return dict(a) if a else None

    def add_address(self, data: dict[str, Any]) -> dict[str, Any]:
        fields = self._normalize_address(data)
        now = _utc_iso()
        entry = {"id": f"addr-{secrets.token_hex(4)}", **fields, "created_at": now, "updated_at": now}
        with self._lock:
            self._addresses[entry["id"]] = entry
            self._save_unlocked()
            return dict(entry)

    def update_address(self, address_id: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            existing = self._addresses.get(address_id)
            if not existing:
                raise ResourceNotFoundError(f"address not found: {address_id}")
            fields = self._normalize_address(data, existing=existing)
            updated = {**existing, **fields, "updated_at": _utc_iso()}
            self._addresses[address_id] = updated
            self._save_unlocked()
            return dict(updated)

    def delete_address(self, address_id: str) -> None:
        with self._lock:
            if address_id not in self._addresses:
                raise ResourceNotFoundError(f"address not found: {address_id}")
            del self._addresses[address_id]
            self._save_unlocked()

    def find_or_create_address(self, data: dict[str, Any]) -> dict[str, Any]:
        fields = self._normalize_address(data)
        with self._lock:
            for existing in self._addresses.values():
                if (
                    existing.get("address_line1", "").lower() == fields["address_line1"].lower()
                    and existing.get("city", "").lower() == fields["city"].lower()
                    and existing.get("postal_code", "").lower() == fields["postal_code"].lower()
                    and existing.get("country", "").lower() == fields["country"].lower()
                ):
                    return dict(existing)
        return self.add_address(fields)

    # ---------------------------------------------------------------- Phones

    def _normalize_phone(
        self,
        data: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        if not isinstance(data, dict):
            raise ResourceError("phone payload must be a JSON object")

        def pick(key: str, default: str = "") -> str:
            if key in data and data[key] is not None:
                return str(data[key]).strip()
            if existing is not None:
                return str(existing.get(key) or default).strip()
            return default

        raw_num = pick("number")
        digits = clean_phone_digits(raw_num)
        if not (7 <= len(digits) <= 16):
            raise ResourceError("phone number must contain 7-16 digits including country code")

        cc = re.sub(r"\D", "", pick("country_code"))
        if not cc:
            cc = "1" if digits.startswith("1") and len(digits) == 11 else digits[:2]

        status = pick("status", "active").lower() or "active"
        if status not in VALID_CONTACT_STATUSES:
            raise ResourceError(f"invalid phone status: {status}")

        label = pick("label") or f"+{digits}"
        notes = pick("notes")

        return {
            "label": label[:80],
            "country_code": cc[:4],
            "number": digits,
            "status": status,
            "notes": notes[:240],
        }

    def list_phones(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._phones.values(), key=lambda x: x.get("created_at", ""), reverse=True)
            return [dict(p) for p in ordered]

    def get_phone(self, phone_id: str) -> dict[str, Any] | None:
        with self._lock:
            p = self._phones.get(phone_id)
            return dict(p) if p else None

    def add_phone(self, data: dict[str, Any]) -> dict[str, Any]:
        fields = self._normalize_phone(data)
        now = _utc_iso()
        entry = {
            "id": f"phn-{secrets.token_hex(4)}",
            **fields,
            "used_count": 0,
            "created_at": now,
            "updated_at": now,
        }
        with self._lock:
            self._phones[entry["id"]] = entry
            self._save_unlocked()
            return dict(entry)

    def update_phone(self, phone_id: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            existing = self._phones.get(phone_id)
            if not existing:
                raise ResourceNotFoundError(f"phone not found: {phone_id}")
            fields = self._normalize_phone(data, existing=existing)
            updated = {**existing, **fields, "updated_at": _utc_iso()}
            self._phones[phone_id] = updated
            self._save_unlocked()
            return dict(updated)

    def delete_phone(self, phone_id: str) -> None:
        with self._lock:
            if phone_id not in self._phones:
                raise ResourceNotFoundError(f"phone not found: {phone_id}")
            del self._phones[phone_id]
            self._save_unlocked()

    def find_or_create_phone(self, number: str, *, label: str = "") -> dict[str, Any]:
        digits = clean_phone_digits(number)
        with self._lock:
            for existing in self._phones.values():
                if existing.get("number") == digits:
                    return dict(existing)
        return self.add_phone({"number": digits, "label": label or f"+{digits}"})

    # ---------------------------------------------------------------- Emails

    def _normalize_email(
        self,
        data: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        if not isinstance(data, dict):
            raise ResourceError("email payload must be a JSON object")

        def pick(key: str, default: str = "") -> str:
            if key in data and data[key] is not None:
                return str(data[key]).strip()
            if existing is not None:
                return str(existing.get(key) or default).strip()
            return default

        address = pick("address").lower()
        if not address or not EMAIL_RE.match(address):
            raise ResourceError("valid email address is required")

        provider = pick("provider").lower()
        if not provider:
            if address.endswith("@gmail.com"):
                provider = "gmail"
            elif address.endswith("@nodeseek.org"):
                provider = "nodeseek"
            else:
                provider = "mailhub"
        if provider not in VALID_EMAIL_PROVIDERS:
            raise ResourceError(f"invalid email provider: {provider}")

        status = pick("status", "active").lower() or "active"
        if status not in VALID_CONTACT_STATUSES:
            raise ResourceError(f"invalid email status: {status}")

        label = pick("label") or address
        notes = pick("notes")

        return {
            "label": label[:100],
            "address": address[:160],
            "provider": provider,
            "status": status,
            "notes": notes[:240],
        }

    def list_emails(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._emails.values(), key=lambda x: x.get("created_at", ""), reverse=True)
            return [dict(e) for e in ordered]

    def get_email(self, email_id: str) -> dict[str, Any] | None:
        with self._lock:
            e = self._emails.get(email_id)
            return dict(e) if e else None

    def add_email(self, data: dict[str, Any]) -> dict[str, Any]:
        fields = self._normalize_email(data)
        now = _utc_iso()
        entry = {
            "id": f"eml-{secrets.token_hex(4)}",
            **fields,
            "used_count": 0,
            "last_checked_at": None,
            "last_check_notice": "",
            "created_at": now,
            "updated_at": now,
        }
        with self._lock:
            self._emails[entry["id"]] = entry
            self._save_unlocked()
            return dict(entry)

    def update_email(self, email_id: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            existing = self._emails.get(email_id)
            if not existing:
                raise ResourceNotFoundError(f"email not found: {email_id}")
            fields = self._normalize_email(data, existing=existing)
            updated = {**existing, **fields, "updated_at": _utc_iso()}
            self._emails[email_id] = updated
            self._save_unlocked()
            return dict(updated)

    def record_email_check(self, email_id: str, notice: str) -> dict[str, Any]:
        with self._lock:
            existing = self._emails.get(email_id)
            if not existing:
                raise ResourceNotFoundError(f"email not found: {email_id}")
            existing["last_checked_at"] = _utc_iso()
            existing["last_check_notice"] = notice[:240]
            existing["updated_at"] = _utc_iso()
            self._save_unlocked()
            return dict(existing)

    def delete_email(self, email_id: str) -> None:
        with self._lock:
            if email_id not in self._emails:
                raise ResourceNotFoundError(f"email not found: {email_id}")
            del self._emails[email_id]
            self._save_unlocked()

    def find_or_create_email(self, address: str, *, label: str = "") -> dict[str, Any]:
        cleaned = (address or "").strip().lower()
        with self._lock:
            for existing in self._emails.values():
                if existing.get("address", "").lower() == cleaned:
                    return dict(existing)
        return self.add_email({"address": cleaned, "label": label or cleaned})

    # --------------------------------------------------------------- Presets

    def _normalize_preset(
        self,
        data: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
        card_exists: Any = None,
        default_proxy: str = "",
    ) -> dict[str, Any]:
        if not isinstance(data, dict):
            raise ResourceError("preset payload must be a JSON object")

        src_profile = data.get("profile") if isinstance(data.get("profile"), dict) else data
        prev_profile = (existing.get("profile") or {}) if existing else {}

        # Optional linked resource IDs: hydrate missing fields from saved address/email/phone
        address_id = str(
            data.get("address_id") if "address_id" in data else (existing.get("address_id") if existing else "")
            or ""
        ).strip()
        email_id = str(
            data.get("email_id") if "email_id" in data else (existing.get("email_id") if existing else "")
            or ""
        ).strip()
        phone_id = str(
            data.get("phone_id") if "phone_id" in data else (existing.get("phone_id") if existing else "")
            or ""
        ).strip()

        linked_addr = self.get_address(address_id) if address_id else None
        linked_email = self.get_email(email_id) if email_id else None
        linked_phone = self.get_phone(phone_id) if phone_id else None

        profile: dict[str, str] = {}
        for key in PRESET_PROFILE_FIELDS:
            if key in src_profile and src_profile[key] is not None and str(src_profile[key]).strip() != "":
                val = str(src_profile[key]).strip()
            elif key == "email" and linked_email:
                val = str(linked_email.get("address") or "").strip()
            elif key == "phone" and linked_phone:
                val = str(linked_phone.get("number") or "").strip()
            elif linked_addr and key in linked_addr and linked_addr.get(key):
                val = str(linked_addr[key]).strip()
            else:
                val = str(prev_profile.get(key) or "").strip()
            profile[key] = val

        if not profile["country"]:
            profile["country"] = "United States"
        if not profile["account_type"]:
            profile["account_type"] = "Individual"
        if not profile["home_region"]:
            profile["home_region"] = "US West (San Jose)"
        if not profile["password"]:
            profile["password"] = generate_auto_password()
        profile["phone"] = clean_phone_digits(profile["phone"])
        profile["email"] = profile["email"].lower()

        cdef = country_defaults(profile["country"])
        if not profile["locale"]:
            profile["locale"] = cdef["locale"]
        if not profile["timezone_id"]:
            profile["timezone_id"] = cdef["timezone"]

        missing = [k for k in PRESET_REQUIRED_PROFILE_FIELDS if not profile.get(k)]
        if missing:
            raise ResourceError(f"preset missing required fields: {', '.join(missing)}")
        if not EMAIL_RE.match(profile["email"]):
            raise ResourceError("preset email address is invalid")
        if not (8 <= len(profile["password"]) <= 40):
            raise ResourceError("preset password must be 8-40 characters")

        card_id = str(
            data.get("card_id") if "card_id" in data else (existing.get("card_id") if existing else "")
            or ""
        ).strip()
        if card_id and card_exists and not card_exists(card_id):
            raise ResourceError(f"payment card does not exist: {card_id}")

        if "proxy_url" in data:
            proxy_url = validate_loopback_proxy_url(
                str(data.get("proxy_url") or ""),
                allow_empty=True,
                allow_non_local=self._allow_non_local,
            )
        elif existing is not None:
            proxy_url = str(existing.get("proxy_url") or "")
        else:
            proxy_url = default_proxy

        prev_opts = (existing.get("options") or {}) if existing else {}
        src_opts = data.get("options") if isinstance(data.get("options"), dict) else data
        options = {
            "auto_solve_captcha": bool(src_opts.get("auto_solve_captcha", prev_opts.get("auto_solve_captcha", True))),
            "auto_email_verify": bool(src_opts.get("auto_email_verify", prev_opts.get("auto_email_verify", True))),
            "auto_submit_payment": bool(src_opts.get("auto_submit_payment", prev_opts.get("auto_submit_payment", True))),
            "auto_start_trial": bool(src_opts.get("auto_start_trial", prev_opts.get("auto_start_trial", True))),
        }

        name = str(
            data.get("name") if "name" in data else (existing.get("name") if existing else "")
            or ""
        ).strip()
        if not name:
            name = f"{profile['account_name']} · {profile['home_region']}"

        description = str(
            data.get("description") if "description" in data else (existing.get("description") if existing else "")
            or ""
        ).strip()

        return {
            "name": name[:100],
            "description": description[:240],
            "profile": profile,
            "card_id": card_id,
            "address_id": address_id if linked_addr else "",
            "email_id": email_id if linked_email else "",
            "phone_id": phone_id if linked_phone else "",
            "proxy_url": proxy_url,
            "options": options,
        }

    def list_presets(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._presets.values(), key=lambda x: x.get("created_at", ""), reverse=True)
            return [self._clone_preset(p) for p in ordered]

    def get_preset(self, preset_id: str) -> dict[str, Any] | None:
        with self._lock:
            p = self._presets.get(preset_id)
            return self._clone_preset(p) if p else None

    @staticmethod
    def _clone_preset(p: dict[str, Any]) -> dict[str, Any]:
        out = dict(p)
        out["profile"] = dict(p.get("profile") or {})
        out["options"] = dict(p.get("options") or {})
        return out

    def add_preset(
        self,
        data: dict[str, Any],
        *,
        card_exists: Any = None,
        default_proxy: str = "",
    ) -> dict[str, Any]:
        fields = self._normalize_preset(data, card_exists=card_exists, default_proxy=default_proxy)
        now = _utc_iso()
        entry = {"id": f"prs-{secrets.token_hex(4)}", **fields, "created_at": now, "updated_at": now}
        with self._lock:
            self._presets[entry["id"]] = entry
            self._save_unlocked()
            return self._clone_preset(entry)

    def update_preset(
        self,
        preset_id: str,
        data: dict[str, Any],
        *,
        card_exists: Any = None,
        default_proxy: str = "",
    ) -> dict[str, Any]:
        with self._lock:
            existing = self._presets.get(preset_id)
            if not existing:
                raise ResourceNotFoundError(f"preset not found: {preset_id}")
            fields = self._normalize_preset(
                data,
                existing=existing,
                card_exists=card_exists,
                default_proxy=default_proxy,
            )
            updated = {**existing, **fields, "updated_at": _utc_iso()}
            self._presets[preset_id] = updated
            self._save_unlocked()
            return self._clone_preset(updated)

    def clone_preset(self, preset_id: str) -> dict[str, Any]:
        with self._lock:
            src = self._presets.get(preset_id)
            if not src:
                raise ResourceNotFoundError(f"preset not found: {preset_id}")
            payload = {
                "name": f"{src['name']} (Copy)",
                "description": src.get("description", ""),
                "profile": dict(src.get("profile") or {}),
                "card_id": src.get("card_id", ""),
                "address_id": src.get("address_id", ""),
                "email_id": src.get("email_id", ""),
                "phone_id": src.get("phone_id", ""),
                "proxy_url": src.get("proxy_url", ""),
                "options": dict(src.get("options") or {}),
            }
        return self.add_preset(payload)

    def delete_preset(self, preset_id: str) -> None:
        with self._lock:
            if preset_id not in self._presets:
                raise ResourceNotFoundError(f"preset not found: {preset_id}")
            del self._presets[preset_id]
            self._save_unlocked()
