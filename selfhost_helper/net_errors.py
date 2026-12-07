"""Structured network response error parser for OCI signup & CyberSource payment flows.

Captures HTTP >= 400 responses and HTTP 200 JSON/HTML bodies carrying known OCI or
CyberSource decline/risk error codes (e.g. `481`, `CSDM000`, `ABC`, `203`, `204`, `475`, `476`),
while strictly redacting secrets, tokens, card numbers, emails, phones, and URL query strings.
"""

from __future__ import annotations

import json
import re
from datetime import datetime, timezone
from typing import Any
from urllib.parse import urlparse

from .privacy import redact_text

STATIC_EXT_RE = re.compile(
    r"\.(?:js|mjs|css|map|png|jpe?g|gif|webp|svg|ico|woff2?|ttf|eot|otf|mp4|webm)$",
    re.IGNORECASE,
)

IGNORED_HOSTS = (
    "fonts.googleapis.com",
    "fonts.gstatic.com",
    "imgs.hcaptcha.com",
    "newassets.hcaptcha.com",
    "js.hcaptcha.com",
    "www.google-analytics.com",
    "www.googletagmanager.com",
    "tags.tiqcdn.com",
    "omtrdc.net",
)

# Well-known OCI & CyberSource error code catalog
KNOWN_ERROR_CATALOG: dict[str, dict[str, str]] = {
    "UCO_MAXIMUM_TRIES": {
        "title": "OCI 付款尝试次数已达上限",
        "category": "attempt_limit",
        "hint": "Oracle 已锁定本次注册的付款验证（UCO_MAXIMUM_TRIES）。继续重试只会更糟：停止任务，联系 oraclehelp_ww@oracle.com，或稍后换邮箱、卡和出口重新开始。",
    },
    "481": {
        "title": "CyberSource 481 · Decision Manager 风控拒付",
        "category": "payment_risk",
        "hint": "发卡/支付风控 (481) 拦截，建议更换银行卡（如切 Visa）或更换干净住宅 IP 重试。",
    },
    "CSDM000": {
        "title": "OCI CSDM000 · 支付/注册风控拒绝",
        "category": "risk_block",
        "hint": "触发 CyberSource Decision Manager 拒绝 (CSDM000)，建议切换银行卡或更换代理 IP/邮箱。",
    },
    "ABC": {
        "title": "OCI ABC · 账号注册/交易风控拒审",
        "category": "signup_reject",
        "hint": "经典 OCI ABC 拒审错误（Transaction cannot be completed），建议切换银行卡或代理节点后重试。",
    },
    "475": {
        "title": "CyberSource 475 · 需要 3DS 身份验证",
        "category": "payment_3ds",
        "hint": "发卡行要求 3-D Secure 验证，请在实时 noVNC 画面中手动完成弹窗验证。",
    },
    "476": {
        "title": "CyberSource 476 · 3DS 身份验证失败",
        "category": "payment_3ds",
        "hint": "3DS 验证未通过，请确认短信/App 授权或更换免 3DS 卡片重试。",
    },
    "202": {
        "title": "CyberSource 202 · 卡片已过期",
        "category": "payment_decline",
        "hint": "请检查卡片有效期 (MM/YYYY) 或更换有效银行卡。",
    },
    "203": {
        "title": "CyberSource 203 · 发卡行一般拒付",
        "category": "payment_decline",
        "hint": "发卡行拒付 (203)，请确认支持国际美元预授权或直接切换另一张卡（如 Visa）。",
    },
    "204": {
        "title": "CyberSource 204 · 余额不足",
        "category": "payment_decline",
        "hint": "卡内余额不足以通过预授权，请充值或更换其他银行卡。",
    },
    "205": {
        "title": "CyberSource 205 · 卡片被标记挂失/盗刷",
        "category": "payment_decline",
        "hint": "卡片状态受限，请更换其他银行卡。",
    },
    "208": {
        "title": "CyberSource 208 · 卡片未激活或不支持该交易",
        "category": "payment_decline",
        "hint": "该卡未开通外币/线上无卡预授权，请更换支持国际预授权的实体/Visa 卡。",
    },
    "210": {
        "title": "CyberSource 210 · 超出信用额度",
        "category": "payment_decline",
        "hint": "卡片达到信用额度上限，请更换银行卡。",
    },
    "211": {
        "title": "CyberSource 211 · CVV 安全码错误",
        "category": "payment_decline",
        "hint": "请在资料库中核对卡片安全码 (CVV) 后重试。",
    },
    "231": {
        "title": "CyberSource 231 · 卡号无效",
        "category": "payment_decline",
        "hint": "卡号格式或 BIN 不被接受，请核对卡号或更换卡段。",
    },
    "232": {
        "title": "CyberSource 232 · 不支持的卡组织/卡类型",
        "category": "payment_decline",
        "hint": "商户不支持该卡类型（如部分虚拟卡/预付卡），建议切换 Visa 实体卡。",
    },
    "233": {
        "title": "CyberSource 233 · 处理器拒绝",
        "category": "payment_decline",
        "hint": "支付通道拒绝该笔验证，建议切换银行卡或稍后重试。",
    },
    "234": {
        "title": "CyberSource 234 · 商户配置错误",
        "category": "payment_error",
        "hint": "支付通道返回 234，请重试或检查代理连通性。",
    },
    "236": {
        "title": "CyberSource 236 · 支付通道临时故障",
        "category": "payment_error",
        "hint": "支付网关临时故障 (236)，可等待片刻后重试。",
    },
    "240": {
        "title": "CyberSource 240 · 卡组织选择与卡号不匹配",
        "category": "payment_decline",
        "hint": "请确认卡片品牌（Visa/Mastercard/Amex/Discover）与卡号一致。",
    },
    "520": {
        "title": "CyberSource 520 · 风控拒付 (Smart Authorization)",
        "category": "payment_risk",
        "hint": "触发智能风控拒付 (520)，建议更换银行卡或代理节点。",
    },
    "102": {
        "title": "CyberSource 102 · 字段校验失败",
        "category": "payment_invalid",
        "hint": "账单地址、邮编或卡片字段格式不合要求，请核对账单信息。",
    },
    "104": {
        "title": "CyberSource 104 · 重复提交",
        "category": "payment_duplicate",
        "hint": "短时间内重复提交了相同验证请求，请刷新页面后重试。",
    },
}

CSDM_RE = re.compile(r"\b(CSDM\d{3,})\b", re.IGNORECASE)
REASON_CODE_RE = re.compile(
    r"""(?:reason_?code|decision_?reason_?code|error_?code|errorCode|replyCode)["'\s:=]+["']?([A-Za-z0-9_-]{2,20})["']?""",
    re.IGNORECASE,
)
HIDDEN_REASON_RE = re.compile(
    r"""name=["'](?:reason_code|decision_reason_code|decision)["'][^>]*value=["']([^"']+)["']""",
    re.IGNORECASE,
)
ABC_CODE_RE = re.compile(
    r"""(?:"(?:code|errorCode|error_code|error)"\s*:\s*"ABC"|error(?:Code)?[=:\s]+ABC\b|\bABC\s*[-:]\s*(?:transaction|unable|error))""",
    re.IGNORECASE,
)
OCI_ABC_PHRASE_RE = re.compile(
    r"transaction\s+cannot\s+be\s+completed|unable\s+to\s+complete\s+your\s+request|error\s+processing\s+transaction",
    re.IGNORECASE,
)


def _utc_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _safe_endpoint(raw_url: str) -> str:
    parsed = urlparse((raw_url or "").strip())
    if parsed.scheme and parsed.netloc:
        return f"{parsed.scheme}://{parsed.netloc}{parsed.path}"
    return parsed.path or ""


def should_inspect_response(url: str, status: int, content_type: str = "") -> bool:
    """Return True when a network response is worth inspecting for OCI/payment errors."""
    raw = (url or "").strip()
    if not raw.startswith(("http://", "https://")):
        return False
    parsed = urlparse(raw)
    host = (parsed.hostname or "").lower()
    path = (parsed.path or "").lower()
    if not host or any(host == h or host.endswith("." + h) for h in IGNORED_HOSTS):
        return False
    if STATIC_EXT_RE.search(path):
        return False
    if status >= 400:
        return True
    ct = (content_type or "").lower()
    if any(k in ct for k in ("json", "text/html", "text/plain", "xml", "form-urlencoded")):
        # Inspect HTTP 200 bodies only on relevant signup/payment/cybersource/oracle endpoints
        relevant_host = any(
            k in host
            for k in (
                "oracle",
                "cybersource",
                "cardinalcommerce",
                "payment",
                "checkout",
                "signup",
                "identity",
                "cloud",
            )
        )
        relevant_path = any(
            k in path
            for k in (
                "signup",
                "sign-up",
                "payment",
                "pay",
                "card",
                "verify",
                "tenant",
                "account",
                "create",
                "submit",
                "confirm",
                "decision",
                "silent",
                "receipt",
                "callback",
                "api",
            )
        )
        return relevant_host and relevant_path
    return False


def _extract_from_json(obj: Any) -> tuple[str, str, str]:
    """Return (code, decision, message) extracted from a nested JSON response."""
    code = ""
    decision = ""
    message = ""

    def _walk(node: Any, depth: int = 0) -> None:
        nonlocal code, decision, message
        if depth > 5:
            return
        if isinstance(node, dict):
            for k, v in node.items():
                kl = str(k).lower()
                if isinstance(v, (str, int)) and str(v).strip():
                    sv = str(v).strip()
                    if kl in ("reason_code", "reasoncode", "decision_reason_code", "errorcode", "error_code", "code"):
                        if not code or sv.upper().startswith("CSDM") or sv in KNOWN_ERROR_CATALOG:
                            code = sv
                    elif kl in ("decision", "status", "result") and sv.upper() in ("REJECT", "DECLINE", "DECLINED", "ERROR", "REVIEW", "FAILED"):
                        decision = sv.upper()
                    elif kl in ("message", "errormessage", "error_message", "detail", "description", "reason", "statusmessage", "error"):
                        if not message or len(sv) > len(message):
                            message = sv
                elif isinstance(v, (dict, list)):
                    _walk(v, depth + 1)
        elif isinstance(node, list):
            for item in node[:10]:
                _walk(item, depth + 1)

    _walk(obj)
    return code, decision, message


def _lookup_catalog(code: str, http_status: int) -> dict[str, str]:
    up = code.upper()
    if up in KNOWN_ERROR_CATALOG:
        return KNOWN_ERROR_CATALOG[up]
    if up.startswith("CSDM"):
        return {
            "title": f"OCI {up} · 风控拦截",
            "category": "risk_block",
            "hint": f"触发 OCI/CyberSource 风控代码 {up}，建议切换银行卡或更换干净代理 IP。",
        }
    if http_status == 429:
        return {
            "title": "HTTP 429 · 请求过于频繁",
            "category": "rate_limit",
            "hint": "当前 IP 触发频率限制，建议切换代理节点或稍等片刻后重试。",
        }
    if http_status == 403:
        return {
            "title": "HTTP 403 · 拒绝访问 / WAF 风控",
            "category": "risk_block",
            "hint": "目标接口返回 403，可能为 IP 风控或会话过期，建议检查代理 IP 或重新打开页面。",
        }
    if http_status >= 500:
        return {
            "title": f"HTTP {http_status} · 上游服务端错误",
            "category": "server_error",
            "hint": "目标服务端暂时异常，可稍等后点击重试当前阶段。",
        }
    return {
        "title": f"接口错误 ({code or f'HTTP_{http_status}'})",
        "category": "api_error",
        "hint": "请查看错误详情与实时浏览器画面，必要时更换卡片或代理重试。",
    }


def parse_network_error(
    url: str,
    status: int,
    content_type: str,
    body_text: str,
    *,
    stage: str = "",
) -> dict[str, Any] | None:
    """Parse an HTTP response into a structured, redacted error dict if it represents an error."""
    endpoint = _safe_endpoint(url)
    raw_body = (body_text or "")[:32768]
    code = ""
    decision = ""
    message = ""

    # 1. Try JSON extraction first
    stripped = raw_body.strip()
    if stripped.startswith(("{", "[")):
        try:
            parsed_json = json.loads(stripped)
            code, decision, message = _extract_from_json(parsed_json)
        except Exception:
            pass

    if "UCO_MAXIMUM_TRIES" in raw_body.upper():
        code = "UCO_MAXIMUM_TRIES"

    # 2. Scan raw text/HTML for high-signal OCI / CyberSource codes (CSDM*, 481, ABC, hidden form inputs)
    m_csdm = CSDM_RE.search(raw_body)
    if m_csdm:
        code = m_csdm.group(1).upper()

    if not code or code not in KNOWN_ERROR_CATALOG:
        for m in HIDDEN_REASON_RE.finditer(raw_body):
            val = m.group(1).strip()
            if val.upper() in ("REJECT", "DECLINE", "ERROR", "REVIEW"):
                decision = val.upper()
            elif val.upper() in KNOWN_ERROR_CATALOG or val.upper().startswith("CSDM"):
                code = val.upper()
        if not code:
            m_rc = REASON_CODE_RE.search(raw_body)
            if m_rc:
                cand = m_rc.group(1).strip().upper()
                if cand in KNOWN_ERROR_CATALOG or cand.startswith("CSDM") or cand == "ABC":
                    code = cand

    if not code and (ABC_CODE_RE.search(raw_body) or (OCI_ABC_PHRASE_RE.search(raw_body) and ("abc" in raw_body.lower() or "oracle" in endpoint.lower()))):
        code = "ABC"
        if not message:
            m_phrase = OCI_ABC_PHRASE_RE.search(raw_body)
            if m_phrase:
                message = m_phrase.group(0)

    # Ignore successful HTTP 2xx/3xx responses unless an explicit error code or REJECT/DECLINE decision appeared
    is_known_err = bool(code and (code.upper() in KNOWN_ERROR_CATALOG or code.upper().startswith("CSDM") or code.upper() == "ABC"))
    if status < 400 and not is_known_err and decision not in ("REJECT", "DECLINE", "DECLINED", "ERROR", "FAILED"):
        return None

    # Ignore benign HTTP 200 reason_code=100 (CyberSource ACCEPT)
    if status < 400 and code == "100" and decision not in ("REJECT", "DECLINE", "ERROR"):
        return None

    # Ignore benign OCI /states lookup 400/404 for countries/city-states without a state list
    # (e.g. Singapore SG: GET /20200828/states?countryId=SG -> 400 "CountryId is not supported.")
    endpoint_path = (urlparse(endpoint).path or "").rstrip("/").lower()
    if status in (400, 404) and endpoint_path.endswith("/states"):
        combined = f"{message} {raw_body}".lower()
        if "countryid is not supported" in combined or "country is not supported" in combined:
            return None

    final_code = (code or decision or f"HTTP_{status}").upper()
    meta = _lookup_catalog(final_code, status)

    if not message:
        if stripped and not stripped.startswith("<"):
            message = re.sub(r"\s+", " ", stripped)[:220]
        else:
            # Extract concise visible text around matched code in HTML
            if m_csdm:
                start = max(0, m_csdm.start() - 60)
                message = re.sub(r"<[^>]+>", " ", raw_body[start : m_csdm.end() + 120])
                message = re.sub(r"\s+", " ", message).strip()[:220]
            else:
                message = f"HTTP {status} from {endpoint}"

    safe_message = redact_text(message)[:240]
    return {
        "code": final_code,
        "http_status": int(status),
        "title": meta["title"],
        "category": meta["category"],
        "endpoint": endpoint,
        "message": safe_message,
        "hint": meta["hint"],
        "stage": stage or "",
        "at": _utc_iso(),
    }
