"""Payment card vault (Visa, Mastercard, Amex, Discover).

At rest the vault is a SQLite database (`cards.db`, mode 0600). The PAN, CVV,
cardholder name, label, and notes live only inside an AES-256-GCM payload.
Index columns (brand, last4, expiry, usage counters) stay queryable so the
panel can list and select a card without ever receiving the full number.

The in-memory index holds only display fields (brand, last four, expiry,
cardholder name, label, notes). The PAN and CVV are decrypted from the database
on demand, when the browser types the card or an edit keeps the stored values.
Public API responses never include the PAN or CVV.

Schema (cards-sqlite-v1)
------------------------
vault_meta(k, v)
    format = cards-sqlite-v1
    cipher = aes-256-gcm
    kdf    = scrypt  (same master secret and salt as the rest of the assistant)

cards(
    id            TEXT PRIMARY KEY,   -- 12 hex chars
    brand         TEXT NOT NULL,      -- visa | mastercard | amex | discover
    last4         TEXT NOT NULL,      -- display only
    exp_month     TEXT NOT NULL,      -- MM
    exp_year      TEXT NOT NULL,      -- YYYY
    payload       BLOB NOT NULL,      -- C1 || nonce(12) || AES-GCM(json)
    used_count    INTEGER NOT NULL,
    last_used_at  TEXT,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
)

Payload JSON (plaintext only in memory):
    label, cardholder_name, cardholder_first, cardholder_last,
    number, cvv, notes

Source layouts (both land in the same record):
    姓名，卡号，安全码，MM/YYYY
    or four lines: 姓名 / 卡号 / 安全码 / MM/YYYY
"""

from __future__ import annotations

import hashlib
import hmac
import json
import os
import re
import secrets
import sqlite3
import threading
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .catalog import (
    CARD_BRANDS,
    detect_card_brand,
    iter_card_sources,
    parse_card_line,
    parse_expiry,
    split_cardholder_name,
)
from .privacy import luhn_valid
from .store import EncryptedStateStore

FORMAT_VERSION = "cards-sqlite-v1"
_SECRET_KEYS = (
    "label",
    "cardholder_name",
    "cardholder_first",
    "cardholder_last",
    "number",
    "cvv",
    "notes",
)


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _chmod_db(path: Path) -> None:
    for candidate in (path, Path(str(path) + "-wal"), Path(str(path) + "-shm")):
        if candidate.exists():
            try:
                os.chmod(candidate, 0o600)
            except OSError:
                pass


class CardVaultError(ValueError):
    """Validation error on card vault operations."""


class CardNotFoundError(KeyError):
    """Requested card ID does not exist."""


class CardVault:
    """Thread-safe payment card store backed by encrypted SQLite."""

    STORE_NAME = "cards"

    def __init__(self, store: EncryptedStateStore) -> None:
        self._store = store
        self._lock = threading.RLock()
        self._cards: dict[str, dict[str, Any]] = {}
        self._fingerprint_key = secrets.token_bytes(32)
        self._db_path = store.data_dir / "cards.db"
        self._conn = sqlite3.connect(self._db_path, check_same_thread=False)
        self._conn.row_factory = sqlite3.Row
        self._init_db()
        self._load()

    def close(self) -> None:
        with self._lock:
            self._conn.close()

    def _init_db(self) -> None:
        self._conn.executescript(
            """
            CREATE TABLE IF NOT EXISTS vault_meta (
                k TEXT PRIMARY KEY,
                v TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS cards (
                id TEXT PRIMARY KEY,
                brand TEXT NOT NULL,
                last4 TEXT NOT NULL,
                exp_month TEXT NOT NULL,
                exp_year TEXT NOT NULL,
                payload BLOB NOT NULL,
                used_count INTEGER NOT NULL DEFAULT 0,
                last_used_at TEXT,
                created_at TEXT NOT NULL,
                updated_at TEXT NOT NULL
            );
            """
        )
        self._conn.execute(
            "INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('format', ?)",
            (FORMAT_VERSION,),
        )
        self._conn.execute(
            "INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('cipher', 'aes-256-gcm')",
        )
        self._conn.execute(
            "INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('kdf', 'scrypt')",
        )
        self._conn.commit()
        _chmod_db(self._db_path)

    def _aad(self, card_id: str) -> bytes:
        return b"card:" + card_id.encode("ascii")

    def _seal_payload(self, card: dict[str, Any]) -> bytes:
        body = {key: card.get(key) or "" for key in _SECRET_KEYS}
        raw = json.dumps(body, separators=(",", ":"), ensure_ascii=False).encode("utf-8")
        return self._store.seal(self._aad(str(card["id"])), raw)

    def _open_payload(self, card_id: str, blob: bytes) -> dict[str, Any]:
        raw = self._store.open_sealed(self._aad(card_id), blob)
        data = json.loads(raw.decode("utf-8"))
        if not isinstance(data, dict):
            raise ValueError("card payload is not an object")
        return data

    def _persist_unlocked(self, card: dict[str, Any]) -> None:
        payload = self._seal_payload(card)
        self._conn.execute(
            """
            INSERT INTO cards (
                id, brand, last4, exp_month, exp_year, payload,
                used_count, last_used_at, created_at, updated_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(id) DO UPDATE SET
                brand=excluded.brand,
                last4=excluded.last4,
                exp_month=excluded.exp_month,
                exp_year=excluded.exp_year,
                payload=excluded.payload,
                used_count=excluded.used_count,
                last_used_at=excluded.last_used_at,
                created_at=excluded.created_at,
                updated_at=excluded.updated_at
            """,
            (
                card["id"],
                card["brand"],
                str(card["number"])[-4:],
                card["exp_month"],
                card["exp_year"],
                payload,
                int(card.get("used_count") or 0),
                card.get("last_used_at"),
                card["created_at"],
                card["updated_at"],
            ),
        )
        self._conn.commit()
        _chmod_db(self._db_path)

    def _load(self) -> None:
        rows = self._conn.execute("SELECT * FROM cards").fetchall()
        if not rows:
            self._migrate_legacy()
            return
        for row in rows:
            card_id = str(row["id"])
            try:
                secret = self._open_payload(card_id, bytes(row["payload"]))
            except ValueError as exc:
                raise CardVaultError(f"card {card_id} cannot be decrypted; the vault is corrupt") from exc
            full = {
                "id": card_id,
                "label": secret.get("label") or "",
                "brand": str(row["brand"] or "visa"),
                "cardholder_name": secret.get("cardholder_name") or "",
                "cardholder_first": secret.get("cardholder_first") or "",
                "cardholder_last": secret.get("cardholder_last") or "",
                "number": re.sub(r"\D", "", str(secret.get("number") or "")),
                "exp_month": str(row["exp_month"] or ""),
                "exp_year": str(row["exp_year"] or ""),
                "notes": secret.get("notes") or "",
                "used_count": int(row["used_count"] or 0),
                "last_used_at": row["last_used_at"],
                "created_at": str(row["created_at"] or ""),
                "updated_at": str(row["updated_at"] or ""),
            }
            self._cards[card_id] = self._index_entry(full)

    def _migrate_legacy(self) -> None:
        """One-time move from the old whole-file `cards.enc` blob into SQLite."""
        raw = self._store.load_named(self.STORE_NAME)
        if not isinstance(raw, dict) or not isinstance(raw.get("cards"), list):
            return
        for item in raw["cards"]:
            if isinstance(item, dict) and item.get("id") and item.get("number"):
                self._persist_unlocked(item)
                self._cards[str(item["id"])] = self._index_entry(item)
        self._store.purge_named(self.STORE_NAME)

    def _fingerprint(self, number: str, exp_month: str, exp_year: str) -> str:
        """Process-local keyed hash used only to detect duplicate imports."""
        raw = f"{number}|{exp_month}|{exp_year}".encode("ascii", errors="ignore")
        return hmac.new(self._fingerprint_key, raw, hashlib.sha256).hexdigest()

    def _index_entry(self, card: dict[str, Any]) -> dict[str, Any]:
        """Drop the PAN and CVV, keep what listing, selection, and dedupe need."""
        digits = str(card.get("number") or "")
        entry = {k: v for k, v in card.items() if k not in ("number", "cvv")}
        entry["last4"] = digits[-4:] if len(digits) >= 4 else "????"
        entry["luhn_valid"] = bool(luhn_valid(digits))
        entry["fingerprint"] = self._fingerprint(digits, str(card.get("exp_month") or ""), str(card.get("exp_year") or ""))
        return entry

    def _read_secret_unlocked(self, card_id: str) -> dict[str, str]:
        row = self._conn.execute("SELECT payload FROM cards WHERE id = ?", (card_id,)).fetchone()
        if row is None:
            raise CardNotFoundError(f"card not found: {card_id}")
        secret = self._open_payload(card_id, bytes(row["payload"]))
        return {
            "number": re.sub(r"\D", "", str(secret.get("number") or "")),
            "cvv": re.sub(r"\D", "", str(secret.get("cvv") or "")),
        }

    @staticmethod
    def public_view(card: dict[str, Any]) -> dict[str, Any]:
        """Safe representation. Never includes the PAN or CVV."""
        last4 = str(card.get("last4") or "????")
        brand = str(card.get("brand") or "visa")
        brand_info = CARD_BRANDS.get(brand, CARD_BRANDS["visa"])
        return {
            "id": card["id"],
            "label": card.get("label") or f"{brand_info['label']} •••• {last4}",
            "brand": brand,
            "brand_label": brand_info["label"],
            "cardholder_name": card.get("cardholder_name") or "",
            "cardholder_first": card.get("cardholder_first") or "",
            "cardholder_last": card.get("cardholder_last") or "",
            "last4": last4,
            "masked": f"•••• •••• •••• {last4}",
            "exp_month": card.get("exp_month") or "",
            "exp_year": card.get("exp_year") or "",
            "luhn_valid": bool(card.get("luhn_valid")),
            "notes": card.get("notes") or "",
            "used_count": int(card.get("used_count") or 0),
            "last_used_at": card.get("last_used_at"),
            "created_at": card.get("created_at") or "",
            "updated_at": card.get("updated_at") or "",
        }

    def list_cards(self) -> list[dict[str, Any]]:
        with self._lock:
            ordered = sorted(self._cards.values(), key=lambda c: c.get("created_at", ""), reverse=True)
            return [self.public_view(c) for c in ordered]

    def get_public(self, card_id: str) -> dict[str, Any] | None:
        with self._lock:
            card = self._cards.get(card_id)
            return self.public_view(card) if card else None

    def get_secret(self, card_id: str) -> dict[str, Any] | None:
        """In-process only: full card, decrypted on demand for typing into the payment iframe."""
        with self._lock:
            card = self._cards.get(card_id)
            if not card:
                return None
            full = {k: v for k, v in card.items() if k not in ("last4", "luhn_valid", "fingerprint")}
            full.update(self._read_secret_unlocked(card_id))
            return full

    def mark_used(self, card_id: str) -> None:
        with self._lock:
            card = self._cards.get(card_id)
            if not card:
                return
            card["used_count"] = int(card.get("used_count") or 0) + 1
            card["last_used_at"] = _utc_iso()
            self._conn.execute(
                "UPDATE cards SET used_count = ?, last_used_at = ? WHERE id = ?",
                (card["used_count"], card["last_used_at"], card_id),
            )
            self._conn.commit()

    def _normalize_fields(
        self,
        data: dict[str, Any],
        *,
        existing: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        if not isinstance(data, dict):
            raise CardVaultError("card payload must be a JSON object")

        raw_num = str(data.get("number") or "").strip()
        if raw_num:
            digits = re.sub(r"\D", "", raw_num)
            if not (13 <= len(digits) <= 19):
                raise CardVaultError("card number must be 13-19 digits")
        elif existing:
            digits = str(existing["number"])
        else:
            raise CardVaultError("card number is required")

        raw_cvv = str(data.get("cvv") or "").strip()
        if raw_cvv:
            cvv = re.sub(r"\D", "", raw_cvv)
            if not (3 <= len(cvv) <= 4):
                raise CardVaultError("security code (CVV) must be 3-4 digits")
        elif existing:
            cvv = str(existing["cvv"])
        else:
            raise CardVaultError("security code (CVV) is required")

        if str(data.get("expiry") or "").strip():
            exp_month, exp_year = parse_expiry(str(data["expiry"]))
        else:
            m_raw = str(data.get("exp_month") or (existing.get("exp_month") if existing else "")).strip()
            y_raw = str(data.get("exp_year") or (existing.get("exp_year") if existing else "")).strip()
            if not m_raw or not y_raw:
                raise CardVaultError("expiry month and year are required")
            exp_month, exp_year = parse_expiry(f"{m_raw}/{y_raw}")

        brand_raw = str(data.get("brand") or "").strip().lower()
        if not brand_raw or brand_raw == "auto":
            brand = detect_card_brand(digits)
        else:
            aliases = {
                "vis": "visa",
                "visa": "visa",
                "mc": "mastercard",
                "master": "mastercard",
                "mastercard": "mastercard",
                "amex": "amex",
                "american express": "amex",
                "discover": "discover",
            }
            brand = aliases.get(brand_raw, "")
            if brand not in CARD_BRANDS:
                raise CardVaultError(f"unsupported card brand: {brand_raw}")

        first = str(data.get("cardholder_first") or "").strip()
        last = str(data.get("cardholder_last") or "").strip()
        full = str(data.get("cardholder_name") or "").strip()
        if not first and not last:
            if full:
                first, last = split_cardholder_name(full)
            elif existing:
                first = str(existing.get("cardholder_first") or "")
                last = str(existing.get("cardholder_last") or "")
                full = str(existing.get("cardholder_name") or "")
            else:
                raise CardVaultError("cardholder name is required")
        if not full:
            full = " ".join(p for p in (first, last) if p)

        brand_label = CARD_BRANDS[brand]["label"]
        label = str(data.get("label") or "").strip()
        if not label:
            if existing and existing.get("label"):
                label = str(existing["label"])
            else:
                label = f"{brand_label} •••• {digits[-4:]}"

        notes = str(data.get("notes") if "notes" in data else (existing.get("notes") if existing else "") or "").strip()

        return {
            "label": label[:80],
            "brand": brand,
            "cardholder_name": full[:100],
            "cardholder_first": first[:60],
            "cardholder_last": last[:60],
            "number": digits,
            "cvv": cvv,
            "exp_month": exp_month,
            "exp_year": exp_year,
            "notes": notes[:240],
        }

    def add_card(self, data: dict[str, Any]) -> dict[str, Any]:
        fields = self._normalize_fields(data)
        now = _utc_iso()
        card = {
            "id": secrets.token_hex(6),
            **fields,
            "used_count": 0,
            "last_used_at": None,
            "created_at": now,
            "updated_at": now,
        }
        with self._lock:
            self._persist_unlocked(card)
            self._cards[card["id"]] = self._index_entry(card)
            return self.public_view(self._cards[card["id"]])

    def update_card(self, card_id: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            index = self._cards.get(card_id)
            if not index:
                raise CardNotFoundError(f"card not found: {card_id}")
            existing = {**index, **self._read_secret_unlocked(card_id)}
            fields = self._normalize_fields(data, existing=existing)
            updated = {
                **existing,
                **fields,
                "updated_at": _utc_iso(),
            }
            for key in ("last4", "luhn_valid", "fingerprint"):
                updated.pop(key, None)
            self._persist_unlocked(updated)
            self._cards[card_id] = self._index_entry(updated)
            return self.public_view(self._cards[card_id])

    def delete_card(self, card_id: str) -> bool:
        with self._lock:
            if card_id not in self._cards:
                raise CardNotFoundError(f"card not found: {card_id}")
            del self._cards[card_id]
            self._conn.execute("DELETE FROM cards WHERE id = ?", (card_id,))
            self._conn.commit()
            _chmod_db(self._db_path)
            return True

    def import_text(self, text: str) -> dict[str, Any]:
        """Import lines of '姓名，卡号，安全码，MM/YYYY'. Results never echo secrets."""
        imported: list[dict[str, Any]] = []
        skipped = 0
        errors: list[str] = []

        try:
            sources = list(iter_card_sources(text))
        except ValueError as exc:
            return {
                "imported_count": 0,
                "skipped_count": 0,
                "error_count": 1,
                "imported": [],
                "errors": [str(exc)],
            }

        with self._lock:
            existing_fps = {str(c.get("fingerprint") or "") for c in self._cards.values()}
            for lineno, raw_record in sources:
                try:
                    parsed = parse_card_line(raw_record)
                    if not parsed:
                        continue
                    fp = self._fingerprint(parsed["number"], parsed["exp_month"], parsed["exp_year"])
                    if fp in existing_fps:
                        skipped += 1
                        continue
                    existing_fps.add(fp)
                    imported.append(self.add_card(parsed))
                except Exception as exc:
                    errors.append(f"line {lineno}: {exc}")

        return {
            "imported_count": len(imported),
            "skipped_count": skipped,
            "error_count": len(errors),
            "imported": imported,
            "errors": errors[:20],
        }

    def import_file(self, path: str | Path) -> dict[str, Any]:
        p = Path(path)
        if not p.is_file():
            raise CardVaultError("import file does not exist")
        content = p.read_text(encoding="utf-8", errors="ignore")
        return self.import_text(content)

    def purge_all(self) -> None:
        with self._lock:
            self._cards.clear()
            self._conn.execute("DELETE FROM cards")
            self._conn.commit()
            try:
                self._conn.execute("VACUUM")
            except sqlite3.OperationalError:
                pass
            self._store.purge_named(self.STORE_NAME)
            _chmod_db(self._db_path)

    def plaintext_leaked(self) -> bool:
        """True when a Luhn-valid card number is sitting in the database file."""
        from .privacy import contains_payment_card_number

        blobs = [self._db_path.read_bytes()]
        for suffix in ("-wal", "-shm"):
            extra = Path(str(self._db_path) + suffix)
            if extra.exists():
                blobs.append(extra.read_bytes())
        for blob in blobs:
            if contains_payment_card_number(blob.decode("latin1", errors="ignore")):
                return True
        return False
