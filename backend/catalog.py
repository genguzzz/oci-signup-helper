"""Reference catalogs for the form: countries, home regions, cards, proxies."""

from __future__ import annotations

import re
import secrets
import string
from typing import Any

COUNTRIES: list[dict[str, str]] = [
    {"name": "United States", "label": "United States (美国)", "locale": "en-US", "timezone": "America/Denver"},
    {"name": "Canada", "label": "Canada (加拿大)", "locale": "en-CA", "timezone": "America/Toronto"},
    {"name": "United Kingdom", "label": "United Kingdom (英国)", "locale": "en-GB", "timezone": "Europe/London"},
    {"name": "Japan", "label": "Japan (日本)", "locale": "en-US", "timezone": "Asia/Tokyo"},
    {"name": "Singapore", "label": "Singapore (新加坡)", "locale": "en-US", "timezone": "Asia/Singapore"},
    {"name": "Germany", "label": "Germany (德国)", "locale": "en-US", "timezone": "Europe/Berlin"},
    {"name": "Australia", "label": "Australia (澳大利亚)", "locale": "en-AU", "timezone": "Australia/Sydney"},
    {"name": "South Korea", "label": "South Korea (韩国)", "locale": "en-US", "timezone": "Asia/Seoul"},
    {"name": "France", "label": "France (法国)", "locale": "en-US", "timezone": "Europe/Paris"},
    {"name": "Netherlands", "label": "Netherlands (荷兰)", "locale": "en-US", "timezone": "Europe/Amsterdam"},
    {"name": "Switzerland", "label": "Switzerland (瑞士)", "locale": "en-US", "timezone": "Europe/Zurich"},
    {"name": "Sweden", "label": "Sweden (瑞典)", "locale": "en-US", "timezone": "Europe/Stockholm"},
    {"name": "Brazil", "label": "Brazil (巴西)", "locale": "en-US", "timezone": "America/Sao_Paulo"},
    {"name": "India", "label": "India (印度)", "locale": "en-US", "timezone": "Asia/Kolkata"},
    {"name": "Mexico", "label": "Mexico (墨西哥)", "locale": "en-US", "timezone": "America/Mexico_City"},
    {"name": "Hong Kong", "label": "Hong Kong (中国香港)", "locale": "en-US", "timezone": "Asia/Hong_Kong"},
    {"name": "Taiwan", "label": "Taiwan (中国台湾)", "locale": "en-US", "timezone": "Asia/Taipei"},
    {"name": "China", "label": "China (中国)", "locale": "en-US", "timezone": "Asia/Shanghai"},
]

HOME_REGIONS: list[dict[str, str]] = [
    {"name": "US West (San Jose)", "query": "San Jose", "group": "North America"},
    {"name": "US West (Phoenix)", "query": "Phoenix", "group": "North America"},
    {"name": "US East (Ashburn)", "query": "Ashburn", "group": "North America"},
    {"name": "US Midwest (Chicago)", "query": "Chicago", "group": "North America"},
    {"name": "Canada Southeast (Toronto)", "query": "Toronto", "group": "North America"},
    {"name": "Canada Southeast (Montreal)", "query": "Montreal", "group": "North America"},
    {"name": "Japan East (Tokyo)", "query": "Tokyo", "group": "Asia Pacific"},
    {"name": "Japan Central (Osaka)", "query": "Osaka", "group": "Asia Pacific"},
    {"name": "Singapore", "query": "Singapore", "group": "Asia Pacific"},
    {"name": "South Korea Central (Seoul)", "query": "Seoul", "group": "Asia Pacific"},
    {"name": "South Korea North (Chuncheon)", "query": "Chuncheon", "group": "Asia Pacific"},
    {"name": "Australia East (Sydney)", "query": "Sydney", "group": "Asia Pacific"},
    {"name": "Australia Southeast (Melbourne)", "query": "Melbourne", "group": "Asia Pacific"},
    {"name": "UK South (London)", "query": "London", "group": "Europe"},
    {"name": "UK West (Newport)", "query": "Newport", "group": "Europe"},
    {"name": "Germany Central (Frankfurt)", "query": "Frankfurt", "group": "Europe"},
    {"name": "Netherlands Northwest (Amsterdam)", "query": "Amsterdam", "group": "Europe"},
    {"name": "France Central (Paris)", "query": "Paris", "group": "Europe"},
    {"name": "Switzerland North (Zurich)", "query": "Zurich", "group": "Europe"},
    {"name": "Sweden Central (Stockholm)", "query": "Stockholm", "group": "Europe"},
    {"name": "Italy Northwest (Milan)", "query": "Milan", "group": "Europe"},
    {"name": "Spain Central (Madrid)", "query": "Madrid", "group": "Europe"},
    {"name": "Brazil East (Sao Paulo)", "query": "Sao Paulo", "group": "South America"},
    {"name": "India West (Mumbai)", "query": "Mumbai", "group": "Asia Pacific"},
    {"name": "UAE East (Dubai)", "query": "Dubai", "group": "Middle East"},
    {"name": "Israel Central (Jerusalem)", "query": "Jerusalem", "group": "Middle East"},
]

US_STATES: list[str] = [
    "Alabama", "Alaska", "Arizona", "Arkansas", "California", "Colorado", "Connecticut",
    "Delaware", "District of Columbia", "Florida", "Georgia", "Hawaii", "Idaho", "Illinois",
    "Indiana", "Iowa", "Kansas", "Kentucky", "Louisiana", "Maine", "Maryland", "Massachusetts",
    "Michigan", "Minnesota", "Mississippi", "Missouri", "Montana", "Nebraska", "Nevada",
    "New Hampshire", "New Jersey", "New Mexico", "New York", "North Carolina", "North Dakota",
    "Ohio", "Oklahoma", "Oregon", "Pennsylvania", "Rhode Island", "South Carolina",
    "South Dakota", "Tennessee", "Texas", "Utah", "Vermont", "Virginia", "Washington",
    "West Virginia", "Wisconsin", "Wyoming",
]

CARD_BRANDS: dict[str, dict[str, str]] = {
    "visa": {"code": "001", "label": "Visa", "selector": "#card_type_001"},
    "mastercard": {"code": "002", "label": "Mastercard", "selector": "#card_type_002"},
    "amex": {"code": "003", "label": "American Express", "selector": "#card_type_003"},
    "discover": {"code": "004", "label": "Discover", "selector": "#card_type_004"},
}

DEFAULT_PROXY_PRESETS: list[dict[str, str]] = [
    {
        "id": "local-socks",
        "label": "Local SOCKS5 (10808)",
        "url": "socks5://127.0.0.1:10808",
    },
    {
        "id": "local-http",
        "label": "Local HTTP (10809)",
        "url": "http://127.0.0.1:10809",
    },
    {
        "id": "direct",
        "label": "Direct (No Proxy)",
        "url": "",
    },
]


def parse_proxy_presets(raw: str) -> list[dict[str, str]]:
    """Parse optional SELFHOST_PROXY_PRESETS env var (JSON array or 'Label=url;Label2=url2')."""
    text = (raw or "").strip()
    if not text:
        return list(DEFAULT_PROXY_PRESETS)
    import json

    if text.startswith("["):
        try:
            parsed = json.loads(text)
            if isinstance(parsed, list):
                out: list[dict[str, str]] = []
                for idx, item in enumerate(parsed):
                    if isinstance(item, dict) and item.get("label"):
                        out.append({
                            "id": str(item.get("id") or f"env-{idx + 1}"),
                            "label": str(item["label"]).strip(),
                            "url": str(item.get("url") or "").strip(),
                        })
                if out:
                    return out
        except json.JSONDecodeError:
            pass

    out = []
    for idx, chunk in enumerate(text.split(";")):
        part = chunk.strip()
        if not part or "=" not in part:
            continue
        label, url = part.split("=", 1)
        label = label.strip()
        url = url.strip()
        if label:
            out.append({"id": f"env-{idx + 1}", "label": label, "url": url})
    return out or list(DEFAULT_PROXY_PRESETS)


def detect_card_brand(digits: str) -> str:
    """Detect card brand from leading BIN digits."""
    d = re.sub(r"\D", "", digits or "")
    if not d:
        return "visa"
    if d.startswith("4"):
        return "visa"
    if len(d) >= 2 and d[:2] in {"34", "37"}:
        return "amex"
    if len(d) >= 2:
        p2 = int(d[:2])
        if 51 <= p2 <= 55:
            return "mastercard"
    if len(d) >= 4:
        p4 = int(d[:4])
        if 2221 <= p4 <= 2720:
            return "mastercard"
        if p4 == 6011 or 6440 <= p4 <= 6499:
            return "discover"
    if d.startswith("65"):
        return "discover"
    return "visa"


def split_cardholder_name(full_name: str) -> tuple[str, str]:
    """Split a full name into (first_name, last_name) for CyberSource billing fields."""
    cleaned = re.sub(r"\s+", " ", (full_name or "").strip())
    if not cleaned:
        return ("", "")
    parts = cleaned.split(" ")
    if len(parts) == 1:
        return (parts[0], parts[0])
    return (" ".join(parts[:-1]), parts[-1])


def parse_expiry(raw: str) -> tuple[str, str]:
    """Parse expiry string like '10/2029', '10/29', '2029-10', '10-2029' into ('MM', 'YYYY')."""
    s = (raw or "").strip()
    m = re.match(r"^(\d{1,2})\s*[/\-.]\s*(\d{2,4})$", s)
    if m:
        month_i = int(m.group(1))
        year_s = m.group(2)
        year_i = int("20" + year_s) if len(year_s) == 2 else int(year_s)
        if 1 <= month_i <= 12 and 2024 <= year_i <= 2050:
            return (f"{month_i:02d}", str(year_i))
    m2 = re.match(r"^(\d{4})\s*[/\-.]\s*(\d{1,2})$", s)
    if m2:
        year_i = int(m2.group(1))
        month_i = int(m2.group(2))
        if 1 <= month_i <= 12 and 2024 <= year_i <= 2050:
            return (f"{month_i:02d}", str(year_i))
    raise ValueError("expiry must be MM/YYYY (e.g. 10/2029)")


def iter_card_sources(text: str):
    """Yield (line_no, raw_record) from either layout, without interpreting secrets.

    Layouts:
    - one card per line: 姓名，卡号，安全码，MM/YYYY
    - one card per four lines: name, number, security code, MM/YYYY
    """
    pending: list[tuple[int, str]] = []
    for lineno, raw in enumerate((text or "").splitlines(), start=1):
        line = raw.strip().lstrip("\ufeff")
        if not line or line.startswith("#"):
            continue
        parts = [p.strip() for p in re.split(r"[，,;\t|]+", line) if p.strip()]
        if len(parts) >= 4:
            if pending:
                raise ValueError(f"line {pending[0][0]}: incomplete card block")
            yield lineno, line
            continue
        if len(parts) != 1:
            raise ValueError(f"line {lineno}: expected one field or four comma-separated fields")
        pending.append((lineno, parts[0]))
        if len(pending) == 4:
            yield pending[0][0], "，".join(part for _, part in pending)
            pending = []
    if pending:
        raise ValueError(f"line {pending[0][0]}: incomplete card block")


def parse_card_line(line: str) -> dict[str, str]:
    """Parse one card line in '姓名，卡号，安全码，xx/xxxx' (Chinese or ASCII comma/tab) format."""
    raw = (line or "").strip()
    if not raw or raw.startswith("#"):
        return {}
    # Split by Chinese comma, ASCII comma, semicolon, pipe, or tab
    parts = [p.strip() for p in re.split(r"[，,;\t|]+", raw) if p.strip()]
    if len(parts) < 4:
        raise ValueError("expected 4 fields: 姓名, 卡号, 安全码, MM/YYYY")
    name, number_raw, cvv_raw, exp_raw = parts[0], parts[1], parts[2], parts[3]
    digits = re.sub(r"\D", "", number_raw)
    cvv = re.sub(r"\D", "", cvv_raw)
    if not (13 <= len(digits) <= 19):
        raise ValueError("card number must be 13-19 digits")
    if not (3 <= len(cvv) <= 4):
        raise ValueError("security code (CVV) must be 3-4 digits")
    exp_month, exp_year = parse_expiry(exp_raw)
    first, last = split_cardholder_name(name)
    brand = detect_card_brand(digits)
    label = parts[4] if len(parts) >= 5 else f"{CARD_BRANDS[brand]['label']} •••• {digits[-4:]}"
    return {
        "label": label,
        "brand": brand,
        "cardholder_name": name,
        "cardholder_first": first,
        "cardholder_last": last,
        "number": digits,
        "cvv": cvv,
        "exp_month": exp_month,
        "exp_year": exp_year,
    }


def region_search_query(region_name: str) -> str:
    """Resolve a home-region label to the search string for the region combobox."""
    target = (region_name or "").strip()
    if not target:
        return "San Jose"
    for item in HOME_REGIONS:
        if item["name"].lower() == target.lower() or item["query"].lower() == target.lower():
            return item["query"]
    m = re.search(r"\(([^)]+)\)", target)
    if m:
        return m.group(1).strip()
    return target


def country_defaults(country_name: str) -> dict[str, str]:
    target = (country_name or "United States").strip().lower()
    for item in COUNTRIES:
        if item["name"].lower() == target:
            return {"locale": item["locale"], "timezone": item["timezone"]}
    return {"locale": "en-US", "timezone": "America/Denver"}


def generate_auto_password(length: int = 16) -> str:
    """Generate a password that meets the site page rules.

    Rules: 8-40 chars; >=1 upper, >=1 lower, >=1 digit, >=1 special;
    no spaces or ` ~ < > \\.
    """
    length = max(12, min(length, 32))
    safe_specials = "!@#%^-_=+"
    chars = [
        secrets.choice(string.ascii_uppercase),
        secrets.choice(string.ascii_lowercase),
        secrets.choice(string.digits),
        secrets.choice(safe_specials),
    ]
    pool = string.ascii_uppercase + string.ascii_lowercase + string.digits + safe_specials
    chars.extend(secrets.choice(pool) for _ in range(length - len(chars)))
    # Fisher-Yates shuffle with secrets
    for i in range(len(chars) - 1, 0, -1):
        j = secrets.randbelow(i + 1)
        chars[i], chars[j] = chars[j], chars[i]
    return "".join(chars)


def catalog_payload() -> dict[str, Any]:
    return {
        "countries": COUNTRIES,
        "home_regions": HOME_REGIONS,
        "us_states": US_STATES,
        "card_brands": [
            {"id": k, "label": v["label"], "code": v["code"]}
            for k, v in CARD_BRANDS.items()
        ],
    }
