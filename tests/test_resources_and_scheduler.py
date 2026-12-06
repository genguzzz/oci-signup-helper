"""Unit tests for config compatibility, encrypted ResourceVault, and Scheduler."""

from __future__ import annotations

from datetime import datetime, timezone
from pathlib import Path

import pytest

from selfhost_helper.cards import CardVault
from selfhost_helper.config import load_config
from selfhost_helper.resources import ResourceError, ResourceNotFoundError, ResourceVault
from selfhost_helper.scheduler import (
    ScheduleError,
    compute_next_run,
    is_due,
    mark_triggered,
    next_cron_time,
    normalize_schedule,
)
from selfhost_helper.store import EncryptedStateStore


def _make_store(tmp_path: Path) -> EncryptedStateStore:
    return EncryptedStateStore(tmp_path / "vault", "test-vault-secret-1234")


def test_config_loads_selfhost_env_vars(tmp_path: Path) -> None:
    cfg = load_config(
        {
            "SELFHOST_LISTEN": "127.0.0.1:8099",
            "SELFHOST_PASSWORD": "vault-password-123",
            "SELFHOST_ADMIN_PASSWORD": "admin-password-456",
            "SELFHOST_DATA_DIR": str(tmp_path),
            "SELFHOST_NOVNC_URL": "http://127.0.0.1:6080/vnc.html",
            "SELFHOST_BROWSER_PROXY_URL": "socks5://127.0.0.1:10808",
            "SELFHOST_PUBLIC_URL": "https://signup.example.test",
        }
    )
    assert cfg.listen_port == 8099
    assert cfg.vault_password == "vault-password-123"
    assert cfg.admin_password == "admin-password-456"
    assert cfg.data_dir == tmp_path
    assert cfg.novnc_url == "http://127.0.0.1:6080/vnc.html"
    assert cfg.browser_proxy_url == "socks5://127.0.0.1:10808"
    assert cfg.public_url == "https://signup.example.test"


def test_address_phone_email_crud_and_persistence(tmp_path: Path) -> None:
    store = _make_store(tmp_path)
    vault = ResourceVault(store)

    addr = vault.add_address(
        {
            "label": "Montana Billing",
            "country": "United States",
            "address_line1": "303 N Broadway",
            "city": "Billings",
            "state_province": "Montana",
            "postal_code": "59101",
            "county": "Yellowstone County",
        }
    )
    assert addr["id"].startswith("addr-")
    assert addr["locale"] == "en-US"
    assert addr["timezone_id"] == "America/Denver"

    phone = vault.add_phone({"label": "US Primary", "number": "+1 (406) 208-0550"})
    assert phone["number"] == "14062080550"
    assert phone["country_code"] == "1"

    email = vault.add_email({"label": "Main Gmail", "address": "Alice.Test@Gmail.com"})
    assert email["address"] == "alice.test@gmail.com"
    assert email["provider"] == "gmail"

    # Re-open from encrypted disk to confirm persistence
    vault2 = ResourceVault(store)
    assert len(vault2.list_addresses()) == 1
    assert len(vault2.list_phones()) == 1
    assert len(vault2.list_emails()) == 1

    # Update & deduplicate helpers
    updated_addr = vault2.update_address(addr["id"], {"city": "Bozeman"})
    assert updated_addr["city"] == "Bozeman"
    same_phone = vault2.find_or_create_phone("14062080550")
    assert same_phone["id"] == phone["id"]
    same_email = vault2.find_or_create_email("ALICE.TEST@gmail.com")
    assert same_email["id"] == email["id"]

    vault2.delete_address(addr["id"])
    vault2.delete_phone(phone["id"])
    vault2.delete_email(email["id"])
    assert vault2.list_addresses() == []
    with pytest.raises(ResourceNotFoundError):
        vault2.delete_email(email["id"])


def test_preset_hydrates_from_resources_and_validates_card(tmp_path: Path) -> None:
    store = _make_store(tmp_path)
    cards = CardVault(store)
    vault = ResourceVault(store)

    card = cards.add_card(
        {
            "cardholder_name": "Alice Walker",
            "number": "4111111111111111",
            "cvv": "123",
            "expiry": "10/2029",
        }
    )
    addr = vault.add_address(
        {
            "country": "United States",
            "address_line1": "100 Market St",
            "city": "San Jose",
            "state_province": "California",
            "postal_code": "95113",
        }
    )
    phone = vault.add_phone({"number": "14085550199"})
    email = vault.add_email({"address": "alice@example.com"})

    preset = vault.add_preset(
        {
            "name": "US West Preset A",
            "address_id": addr["id"],
            "phone_id": phone["id"],
            "email_id": email["id"],
            "card_id": card["id"],
            "proxy_url": "socks5://127.0.0.1:10808",
            "profile": {
                "first_name": "Alice",
                "last_name": "Walker",
                "account_name": "alice-west-01",
                "home_region": "US West (San Jose)",
                "password": "Str0ng!Password#2026",
            },
        },
        card_exists=lambda cid: cards.get_public(cid) is not None,
    )
    assert preset["profile"]["address_line1"] == "100 Market St"
    assert preset["profile"]["email"] == "alice@example.com"
    assert preset["profile"]["phone"] == "14085550199"
    assert preset["card_id"] == card["id"]

    cloned = vault.clone_preset(preset["id"])
    assert cloned["id"] != preset["id"]
    assert "(Copy)" in cloned["name"]

    with pytest.raises(ResourceError):
        vault.add_preset(
            {
                "name": "Bad Card Preset",
                "card_id": "nonexistent",
                "profile": preset["profile"],
            },
            card_exists=lambda cid: cards.get_public(cid) is not None,
        )


def test_scheduler_modes_and_cron_evaluation() -> None:
    now = datetime(2026, 12, 6, 10, 30, 0, tzinfo=timezone.utc)

    # Interval schedule
    s_int = normalize_schedule({"enabled": True, "mode": "interval", "interval_minutes": 45}, now=now)
    assert s_int["next_run_at"] == "2026-12-06T11:15:00Z"
    assert not is_due(s_int, now=now)
    assert is_due(s_int, now=datetime(2026, 12, 6, 11, 15, 0, tzinfo=timezone.utc))

    # Once schedule disables after triggering
    s_once = normalize_schedule({"enabled": True, "mode": "once", "run_at": "2026-12-06T12:00:00Z"}, now=now)
    assert s_once["next_run_at"] == "2026-12-06T12:00:00Z"
    after_once = mark_triggered(s_once, now=datetime(2026, 12, 6, 12, 0, 5, tzinfo=timezone.utc))
    assert after_once["enabled"] is False
    assert after_once["next_run_at"] is None
    assert after_once["run_count"] == 1

    # Daily schedule wraps to next day if time already passed today
    s_daily = normalize_schedule({"enabled": True, "mode": "daily", "daily_time": "08:15"}, now=now)
    assert s_daily["next_run_at"] == "2026-12-07T08:15:00Z"

    # Cron schedule (every day at 14:00, and wrap from Sunday -> Monday for wildcard dow '*')
    nxt = next_cron_time("0 14 * * *", now)
    assert nxt == datetime(2026, 12, 6, 14, 0, 0, tzinfo=timezone.utc)
    # 2026-12-06 is Sunday; wildcard dow '*' must advance to Monday 2026-12-07, NOT next Sunday!
    sun_evening = datetime(2026, 12, 6, 19, 10, 0, tzinfo=timezone.utc)
    assert next_cron_time("0 4,12 * * *", sun_evening) == datetime(2026, 12, 7, 4, 0, 0, tzinfo=timezone.utc)
    assert next_cron_time("0 16,20 * * *", sun_evening) == datetime(2026, 12, 6, 20, 0, 0, tzinfo=timezone.utc)
    assert next_cron_time("0 16,20 * * *", datetime(2026, 12, 6, 20, 0, 0, tzinfo=timezone.utc)) == datetime(
        2026, 12, 7, 16, 0, 0, tzinfo=timezone.utc
    )
    # Explicit Sunday=7 and range 5-7 (Fri, Sat, Sun)
    assert next_cron_time("0 9 * * 7", datetime(2026, 12, 7, 0, 0, 0, tzinfo=timezone.utc)) == datetime(
        2026, 12, 13, 9, 0, 0, tzinfo=timezone.utc
    )
    assert next_cron_time("0 9 * * 5-7", datetime(2026, 12, 10, 12, 0, 0, tzinfo=timezone.utc)) == datetime(
        2026, 12, 11, 9, 0, 0, tzinfo=timezone.utc
    )

    # Cron step & max_runs
    s_cron = normalize_schedule({"enabled": True, "mode": "cron", "cron": "*/15 * * * *", "max_runs": 2}, now=now)
    assert s_cron["next_run_at"] == "2026-12-06T10:45:00Z"
    t1 = mark_triggered(s_cron, now=datetime(2026, 12, 6, 10, 45, 0, tzinfo=timezone.utc))
    assert t1["enabled"] is True
    assert t1["next_run_at"] == "2026-12-06T11:00:00Z"
    t2 = mark_triggered(t1, now=datetime(2026, 12, 6, 11, 0, 0, tzinfo=timezone.utc))
    assert t2["enabled"] is False
    assert t2["next_run_at"] is None

    with pytest.raises(ScheduleError):
        compute_next_run({"enabled": True, "mode": "cron", "cron": "bad cron"}, now=now)
