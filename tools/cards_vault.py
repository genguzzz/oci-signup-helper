#!/usr/bin/env python3
"""Import and check the encrypted card vault.

Prints counts only. Card numbers, security codes, names, and expiry dates
never go to stdout, stderr, or logs.

  python tools/cards_vault.py import aaaa.txt
  python tools/cards_vault.py check
  python tools/cards_vault.py self-test

The database is <data-dir>/cards.db. The key is SELFHOST_PASSWORD, or
<data-dir>/.vault-secret when that file already exists. A missing key file
is created on first import (mode 0600). Both the database and the salt file
state.salt are required to open the vault later.
"""

from __future__ import annotations

import argparse
import json
import os
import secrets
import string
import sys
import tempfile
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from selfhost_helper.cards import CardVault  # noqa: E402
from selfhost_helper.store import EncryptedStateStore  # noqa: E402


def _default_data_dir() -> Path:
    raw = os.environ.get("SELFHOST_DATA_DIR", "").strip()
    if raw:
        return Path(raw).expanduser()
    return ROOT / "data"


def _password(data_dir: Path, *, create: bool) -> str:
    env = os.environ.get("SELFHOST_PASSWORD", "").strip()
    if len(env) >= 8:
        return env
    path = data_dir / ".vault-secret"
    if path.is_file():
        value = path.read_text(encoding="utf-8").strip()
        if len(value) >= 8:
            return value
    if not create:
        raise SystemExit("vault key missing: set SELFHOST_PASSWORD or create the key file first")
    data_dir.mkdir(mode=0o700, exist_ok=True)
    os.chmod(data_dir, 0o700)
    value = secrets.token_hex(32)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, value.encode("ascii"))
        os.fsync(fd)
    finally:
        os.close(fd)
    os.chmod(path, 0o600)
    return value


def _open_vault(data_dir: Path, *, create_key: bool) -> CardVault:
    password = _password(data_dir, create=create_key)
    store = EncryptedStateStore(data_dir, password)
    return CardVault(store)


def _brand_counts(cards: CardVault) -> dict[str, int]:
    counts: Counter[str] = Counter()
    for card in cards.list_cards():
        counts[str(card.get("brand") or "unknown")] += 1
    return dict(counts)


def _check_secrets(cards: CardVault) -> dict[str, int]:
    """Confirm every stored card still decrypts. Returns counts, never values."""
    ok = 0
    bad = 0
    for pub in cards.list_cards():
        secret = cards.get_secret(str(pub["id"]))
        number = "".join(ch for ch in str((secret or {}).get("number") or "") if ch.isdigit())
        cvv = "".join(ch for ch in str((secret or {}).get("cvv") or "") if ch.isdigit())
        month = str((secret or {}).get("exp_month") or "")
        year = str((secret or {}).get("exp_year") or "")
        name = str((secret or {}).get("cardholder_name") or "").strip()
        if secret and 13 <= len(number) <= 19 and 3 <= len(cvv) <= 4 and len(month) == 2 and len(year) == 4 and name:
            ok += 1
        else:
            bad += 1
    return {"readable": ok, "unreadable": bad}


def cmd_import(path: Path, data_dir: Path) -> int:
    if not path.is_file():
        print(json.dumps({"ok": False, "error": "import file does not exist"}))
        return 1
    cards = _open_vault(data_dir, create_key=True)
    try:
        res = cards.import_file(path)
        report = {
            "ok": res["error_count"] == 0,
            "imported_count": res["imported_count"],
            "skipped_count": res["skipped_count"],
            "error_count": res["error_count"],
            "stored_count": len(cards.list_cards()),
            "brands": _brand_counts(cards),
            "plaintext_pan_in_db": cards.plaintext_leaked(),
            **_check_secrets(cards),
        }
    finally:
        cards.close()
    print(json.dumps(report, ensure_ascii=False))
    return 0 if report["ok"] and not report["plaintext_pan_in_db"] and report["unreadable"] == 0 else 1


def cmd_check(data_dir: Path) -> int:
    cards = _open_vault(data_dir, create_key=False)
    try:
        secrets = _check_secrets(cards)
        report = {
            "ok": secrets["unreadable"] == 0 and not cards.plaintext_leaked(),
            "stored_count": len(cards.list_cards()),
            "brands": _brand_counts(cards),
            "plaintext_pan_in_db": cards.plaintext_leaked(),
            **secrets,
        }
    finally:
        cards.close()
    print(json.dumps(report, ensure_ascii=False))
    return 0 if report["ok"] else 1


def _luhn_pan(prefix: str = "411111") -> str:
    body = prefix + "".join(secrets.choice(string.digits) for _ in range(9))
    total = 0
    alt = True
    for ch in reversed(body):
        n = ord(ch) - 48
        if alt:
            n *= 2
            if n > 9:
                n -= 9
        total += n
        alt = not alt
    check = (10 - (total % 10)) % 10
    return body + str(check)


def cmd_self_test() -> int:
    """Round-trip a generated card in a temp directory. Prints no card data."""
    tmp = Path(tempfile.mkdtemp(prefix="cards-vault-"))
    os.chmod(tmp, 0o700)
    pan = _luhn_pan("411111")
    mc = _luhn_pan("555555")
    src = tmp / "sample.txt"
    block = _luhn_pan("422222")
    fd = os.open(src, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, f"Test Visa，{pan}，123，10/2029\n".encode("utf-8"))
        os.write(fd, f"Test Master，{mc}，1234，11/2030\n".encode("utf-8"))
        os.write(fd, f"Block Visa\n{block}\n321\n12/2031\n".encode("utf-8"))
        os.fsync(fd)
    finally:
        os.close(fd)
    os.environ.pop("SELFHOST_PASSWORD", None)
    cards = _open_vault(tmp, create_key=True)
    try:
        res = cards.import_file(src)
        brands = _brand_counts(cards)
        secrets = _check_secrets(cards)
        leaked = cards.plaintext_leaked()
        visa_ok = brands.get("visa") == 2 and brands.get("mastercard") == 1
        report = {
            "ok": res["imported_count"] == 3 and res["error_count"] == 0 and visa_ok and not leaked and secrets["unreadable"] == 0,
            "imported_count": res["imported_count"],
            "error_count": res["error_count"],
            "brands": brands,
            "plaintext_pan_in_db": leaked,
            **secrets,
        }
    finally:
        cards.close()
        src.unlink(missing_ok=True)
    print(json.dumps(report, ensure_ascii=False))
    return 0 if report["ok"] else 1


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Encrypted card vault import and check")
    parser.add_argument("--data-dir", type=Path, default=None)
    sub = parser.add_subparsers(dest="cmd", required=True)
    imp = sub.add_parser("import")
    imp.add_argument("path", type=Path)
    sub.add_parser("check")
    sub.add_parser("self-test")
    args = parser.parse_args(argv)
    data_dir = args.data_dir or _default_data_dir()
    if args.cmd == "import":
        return cmd_import(args.path, data_dir)
    if args.cmd == "check":
        return cmd_check(data_dir)
    return cmd_self_test()


if __name__ == "__main__":
    raise SystemExit(main())
