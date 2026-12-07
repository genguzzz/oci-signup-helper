"""Parse proxy subscriptions into sing-box outbounds.

Accepted input, auto-detected:

- share links, one per line, plain or base64-wrapped: ss, vmess, vless, trojan, hysteria2/hy2,
  tuic, anytls, socks/socks5, http/https;
- Clash / Mihomo YAML with a ``proxies:`` list (needs PyYAML);
- sing-box JSON with an ``outbounds`` list.

Every node becomes ``{"name", "outbound"}`` where ``outbound`` is a sing-box outbound without a tag.
:func:`node_key` hashes the connection-relevant fields so the same server imported twice (from two
subscriptions, or under two names) is recognised as a duplicate.
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import re
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import parse_qs, unquote, urlsplit

SUPPORTED_TYPES = ("shadowsocks", "vmess", "vless", "trojan", "hysteria2", "tuic", "anytls", "socks", "http")
MAX_NAME_LEN = 80
# Subscriptions often carry pseudo nodes that only display quota or expiry; they point nowhere useful.
INFO_NODE_RE = re.compile(
    r"(剩余流量|流量剩余|已用流量|套餐到期|到期时间|过期时间|距离下次重置|官网|官方网站|"
    r"expire|traffic|remaining|reset|website)",
    re.IGNORECASE,
)
_CTRL_RE = re.compile(r"[\x00-\x1f\x7f]")
_HOST_RE = re.compile(r"^[A-Za-z0-9._\-:\[\]%]+$")
SS_METHODS = {
    "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305",
    "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305",
    "aes-128-ctr", "aes-192-ctr", "aes-256-ctr", "aes-128-cfb", "aes-192-cfb", "aes-256-cfb",
    "chacha20-ietf", "xchacha20", "rc4-md5", "none",
}


class ParseError(ValueError):
    """One entry could not be turned into a sing-box outbound."""


@dataclass
class ParseResult:
    nodes: list[dict[str, Any]] = field(default_factory=list)
    skipped: list[str] = field(default_factory=list)
    info_nodes: int = 0
    fmt: str = ""


# ------------------------------------------------------------------ helpers


def _b64decode(raw: str) -> bytes:
    s = re.sub(r"\s+", "", raw).replace("-", "+").replace("_", "/")
    s += "=" * (-len(s) % 4)
    return base64.b64decode(s, validate=True)


def _b64text(raw: str) -> str:
    return _b64decode(raw).decode("utf-8")


def _try_b64text(raw: str) -> str | None:
    try:
        return _b64text(raw)
    except (binascii.Error, ValueError, UnicodeDecodeError):
        return None


def clean_name(raw: Any, fallback: str) -> str:
    name = _CTRL_RE.sub("", str(raw or "")).strip()
    return (name or fallback)[:MAX_NAME_LEN]


def _host(raw: Any) -> str:
    host = str(raw or "").strip().strip("[]")
    if not host or not _HOST_RE.match(host) or len(host) > 253:
        raise ParseError("invalid server address")
    return host


def _port(raw: Any) -> int:
    try:
        port = int(str(raw).strip())
    except (TypeError, ValueError):
        raise ParseError("invalid port") from None
    if not 1 <= port <= 65535:
        raise ParseError("port out of range")
    return port


def _truthy(raw: Any) -> bool:
    return str(raw or "").strip().lower() in {"1", "true", "yes", "on"}


def _first(query: dict[str, list[str]], *keys: str) -> str:
    for key in keys:
        vals = query.get(key)
        if vals and vals[0] != "":
            return vals[0]
    return ""


def _alpn(raw: Any) -> list[str]:
    if isinstance(raw, list):
        return [str(a).strip() for a in raw if str(a).strip()]
    return [a.strip() for a in str(raw or "").split(",") if a.strip()]


def _tls(
    *,
    enabled: bool,
    sni: str = "",
    insecure: bool = False,
    alpn: list[str] | None = None,
    fingerprint: str = "",
    reality_pbk: str = "",
    reality_sid: str = "",
) -> dict[str, Any] | None:
    if not enabled:
        return None
    tls: dict[str, Any] = {"enabled": True}
    if sni:
        tls["server_name"] = sni
    if insecure:
        tls["insecure"] = True
    if alpn:
        tls["alpn"] = alpn
    if reality_pbk:
        tls["reality"] = {"enabled": True, "public_key": reality_pbk, "short_id": reality_sid}
        fingerprint = fingerprint or "chrome"
    if fingerprint:
        tls["utls"] = {"enabled": True, "fingerprint": fingerprint}
    return tls


def _transport(net: str, *, host: str = "", path: str = "", service: str = "", header_type: str = "") -> dict | None:
    net = (net or "tcp").strip().lower()
    if net in {"", "tcp", "raw", "none"}:
        if header_type == "http":
            out: dict[str, Any] = {"type": "http"}
            if host:
                out["host"] = [h.strip() for h in host.split(",") if h.strip()]
            if path:
                out["path"] = path
            return out
        return None
    if net == "ws":
        out = {"type": "ws", "path": path or "/"}
        match = re.search(r"[?&]ed=(\d+)", out["path"])
        if match:
            out["path"] = re.sub(r"[?&]ed=\d+", "", out["path"]) or "/"
            out["max_early_data"] = int(match.group(1))
            out["early_data_header_name"] = "Sec-WebSocket-Protocol"
        if host:
            out["headers"] = {"Host": host}
        return out
    if net == "grpc":
        return {"type": "grpc", "service_name": service or path}
    if net in {"h2", "http"}:
        out = {"type": "http"}
        if host:
            out["host"] = [h.strip() for h in host.split(",") if h.strip()]
        if path:
            out["path"] = path
        return out
    if net == "httpupgrade":
        out = {"type": "httpupgrade", "path": path or "/"}
        if host:
            out["host"] = host
        return out
    raise ParseError(f"transport '{net}' is not supported by sing-box")


def _with(out: dict[str, Any], **extra: Any) -> dict[str, Any]:
    for key, val in extra.items():
        if val not in (None, "", [], {}):
            out[key] = val
    return out


# ------------------------------------------------------------------ share links


def _split_link(link: str) -> tuple[Any, dict[str, list[str]], str]:
    parts = urlsplit(link)
    return parts, parse_qs(parts.query, keep_blank_values=True), unquote(parts.fragment or "")


def _hostport(netloc: str) -> tuple[str, str]:
    hostport = netloc.rsplit("@", 1)[-1]
    if hostport.startswith("["):
        host, _, rest = hostport[1:].partition("]")
        return host, rest.lstrip(":")
    host, _, port = hostport.rpartition(":")
    return host, port


def parse_ss(link: str) -> dict[str, Any]:
    body = link[len("ss://"):]
    body, _, frag = body.partition("#")
    name = unquote(frag)
    body, _, query_raw = body.partition("?")
    body = body.rstrip("/")
    if "@" not in body:
        decoded = _try_b64text(body)
        if not decoded or "@" not in decoded:
            raise ParseError("malformed ss link")
        body = decoded
    userinfo, _, hostport = body.rpartition("@")
    userinfo = unquote(userinfo)
    if ":" not in userinfo:
        decoded = _try_b64text(userinfo)
        if not decoded or ":" not in decoded:
            raise ParseError("malformed ss credentials")
        userinfo = decoded
    method, _, password = userinfo.partition(":")
    method = method.strip().lower()
    if method not in SS_METHODS:
        raise ParseError(f"unsupported ss method '{method}'")
    host, port = _hostport(hostport)
    out: dict[str, Any] = {
        "type": "shadowsocks",
        "server": _host(host),
        "server_port": _port(port),
        "method": method,
        "password": password,
    }
    plugin_raw = _first(parse_qs(query_raw), "plugin")
    if plugin_raw:
        plugin, _, opts = unquote(plugin_raw).partition(";")
        plugin = {"simple-obfs": "obfs-local", "obfs": "obfs-local"}.get(plugin, plugin)
        if plugin not in {"obfs-local", "v2ray-plugin"}:
            raise ParseError(f"ss plugin '{plugin}' is not supported")
        out["plugin"] = plugin
        if opts:
            out["plugin_opts"] = opts
    return {"name": name, "outbound": out}


def parse_vmess(link: str) -> dict[str, Any]:
    raw = link[len("vmess://"):].split("#", 1)[0]
    text = _try_b64text(raw)
    if not text:
        raise ParseError("vmess link is not base64 JSON")
    try:
        cfg = json.loads(text)
    except json.JSONDecodeError:
        raise ParseError("vmess link is not base64 JSON") from None
    if not isinstance(cfg, dict):
        raise ParseError("vmess link is not base64 JSON")
    host_header = str(cfg.get("host") or "")
    out: dict[str, Any] = {
        "type": "vmess",
        "server": _host(cfg.get("add")),
        "server_port": _port(cfg.get("port")),
        "uuid": str(cfg.get("id") or "").strip(),
        "security": str(cfg.get("scy") or "auto"),
        "alter_id": int(str(cfg.get("aid") or "0") or 0),
    }
    if not out["uuid"]:
        raise ParseError("vmess uuid missing")
    tls_on = str(cfg.get("tls") or "").lower() in {"tls", "1", "true"}
    _with(
        out,
        tls=_tls(
            enabled=tls_on,
            sni=str(cfg.get("sni") or host_header.split(",")[0]),
            insecure=_truthy(cfg.get("allowInsecure") or cfg.get("skip-cert-verify")),
            alpn=_alpn(cfg.get("alpn")),
            fingerprint=str(cfg.get("fp") or ""),
        ),
        transport=_transport(
            str(cfg.get("net") or "tcp"),
            host=host_header,
            path=str(cfg.get("path") or ""),
            service=str(cfg.get("path") or ""),
            header_type=str(cfg.get("type") or ""),
        ),
    )
    return {"name": str(cfg.get("ps") or ""), "outbound": out}


def _parse_v_like(link: str, kind: str) -> dict[str, Any]:
    parts, query, name = _split_link(link)
    host, port = _hostport(parts.netloc)
    secret = unquote(parts.username or "")
    if not secret:
        raise ParseError(f"{kind} credentials missing")
    security = _first(query, "security").lower()
    default_tls = kind == "trojan"
    tls_on = security in {"tls", "reality", "xtls"} or (default_tls and security not in {"none"})
    tls = _tls(
        enabled=tls_on,
        sni=_first(query, "sni", "peer", "host") if tls_on else "",
        insecure=_truthy(_first(query, "allowInsecure", "insecure", "allow_insecure")),
        alpn=_alpn(_first(query, "alpn")),
        fingerprint=_first(query, "fp"),
        reality_pbk=_first(query, "pbk") if security == "reality" else "",
        reality_sid=_first(query, "sid") if security == "reality" else "",
    )
    transport = _transport(
        _first(query, "type", "network") or "tcp",
        host=_first(query, "host"),
        path=_first(query, "path"),
        service=_first(query, "serviceName", "service_name"),
        header_type=_first(query, "headerType"),
    )
    out: dict[str, Any] = {"type": kind, "server": _host(host), "server_port": _port(port)}
    if kind == "vless":
        out["uuid"] = secret
        flow = _first(query, "flow")
        if flow:
            out["flow"] = flow
        out["packet_encoding"] = "xudp"
    else:
        out["password"] = secret
    _with(out, tls=tls, transport=transport)
    return {"name": name, "outbound": out}


def parse_hysteria2(link: str) -> dict[str, Any]:
    parts, query, name = _split_link(link)
    password = unquote(parts.username or "")
    if parts.password:
        password = f"{password}:{unquote(parts.password)}"
    hostport = parts.netloc.rsplit("@", 1)[-1]
    host, port_raw = _hostport(hostport)
    out: dict[str, Any] = {"type": "hysteria2", "server": _host(host)}
    mport = _first(query, "mport")
    if "," in port_raw or "-" in port_raw:
        mport = mport or port_raw
        port_raw = re.split(r"[,-]", port_raw)[0]
    out["server_port"] = _port(port_raw)
    if mport:
        ranges = [r.strip().replace("-", ":") for r in mport.split(",") if r.strip()]
        out["server_ports"] = [r if ":" in r else f"{r}:{r}" for r in ranges]
    if password:
        out["password"] = password
    obfs = _first(query, "obfs")
    if obfs and obfs != "none":
        out["obfs"] = {"type": obfs, "password": _first(query, "obfs-password", "obfs_password")}
    out["tls"] = _tls(
        enabled=True,
        sni=_first(query, "sni", "peer"),
        insecure=_truthy(_first(query, "insecure", "allowInsecure")),
        alpn=_alpn(_first(query, "alpn")),
    )
    return {"name": name, "outbound": out}


def parse_tuic(link: str) -> dict[str, Any]:
    parts, query, name = _split_link(link)
    host, port = _hostport(parts.netloc)
    uuid = unquote(parts.username or "")
    if not uuid:
        raise ParseError("tuic uuid missing")
    out: dict[str, Any] = {
        "type": "tuic",
        "server": _host(host),
        "server_port": _port(port),
        "uuid": uuid,
        "password": unquote(parts.password or ""),
    }
    _with(
        out,
        congestion_control=_first(query, "congestion_control", "congestion-control"),
        udp_relay_mode=_first(query, "udp_relay_mode", "udp-relay-mode"),
    )
    out["tls"] = _tls(
        enabled=True,
        sni=_first(query, "sni"),
        insecure=_truthy(_first(query, "allow_insecure", "allowInsecure", "insecure")),
        alpn=_alpn(_first(query, "alpn")) or ["h3"],
    )
    return {"name": name, "outbound": out}


def parse_anytls(link: str) -> dict[str, Any]:
    parts, query, name = _split_link(link)
    host, port = _hostport(parts.netloc)
    password = unquote(parts.username or "")
    if not password:
        raise ParseError("anytls password missing")
    out = {"type": "anytls", "server": _host(host), "server_port": _port(port), "password": password}
    out["tls"] = _tls(
        enabled=True,
        sni=_first(query, "sni", "peer"),
        insecure=_truthy(_first(query, "insecure", "allowInsecure")),
        alpn=_alpn(_first(query, "alpn")),
        fingerprint=_first(query, "fp"),
    )
    return {"name": name, "outbound": out}


def parse_socks_http(link: str) -> dict[str, Any]:
    parts, _query, name = _split_link(link)
    scheme = parts.scheme.lower()
    host, port = _hostport(parts.netloc)
    user = unquote(parts.username or "")
    password = unquote(parts.password or "")
    if user and parts.password is None:
        decoded = _try_b64text(user)  # v2rayN writes socks://base64(user:pass)@host:port
        if decoded and ":" in decoded:
            user, _, password = decoded.partition(":")
    if scheme in {"socks", "socks5", "socks5h"}:
        out: dict[str, Any] = {"type": "socks", "server": _host(host), "server_port": _port(port), "version": "5"}
    else:
        out = {"type": "http", "server": _host(host), "server_port": _port(port)}
        if scheme == "https":
            out["tls"] = {"enabled": True, "server_name": host}
    _with(out, username=user, password=password)
    return {"name": name, "outbound": out}


LINK_PARSERS = {
    "ss": parse_ss,
    "vmess": parse_vmess,
    "vless": lambda link: _parse_v_like(link, "vless"),
    "trojan": lambda link: _parse_v_like(link, "trojan"),
    "hysteria2": parse_hysteria2,
    "hy2": parse_hysteria2,
    "tuic": parse_tuic,
    "anytls": parse_anytls,
    "socks": parse_socks_http,
    "socks5": parse_socks_http,
    "socks5h": parse_socks_http,
    "http": parse_socks_http,
    "https": parse_socks_http,
}
UNSUPPORTED_SCHEMES = {"ssr", "wireguard", "wg", "hysteria", "juicity", "naive+https", "brook", "snell"}


def parse_link(link: str) -> dict[str, Any]:
    scheme = link.split("://", 1)[0].lower() if "://" in link else ""
    if scheme in UNSUPPORTED_SCHEMES:
        raise ParseError(f"{scheme} links are not supported")
    parser = LINK_PARSERS.get(scheme)
    if not parser:
        raise ParseError("unknown link scheme")
    node = parser(link)
    return _finish(node)


# ------------------------------------------------------------------ Clash YAML


def _clash_tls(p: dict[str, Any], *, force: bool = False) -> dict[str, Any] | None:
    reality = p.get("reality-opts") if isinstance(p.get("reality-opts"), dict) else {}
    return _tls(
        enabled=force or bool(p.get("tls")),
        sni=str(p.get("servername") or p.get("sni") or ""),
        insecure=bool(p.get("skip-cert-verify")),
        alpn=_alpn(p.get("alpn")),
        fingerprint=str(p.get("client-fingerprint") or ""),
        reality_pbk=str(reality.get("public-key") or ""),
        reality_sid=str(reality.get("short-id") or ""),
    )


def _clash_transport(p: dict[str, Any]) -> dict[str, Any] | None:
    net = str(p.get("network") or "tcp")
    if net == "ws":
        opts = p.get("ws-opts") or {}
        headers = opts.get("headers") or {}
        path = str(opts.get("path") or "/")
        out = _transport("ws", host=str(headers.get("Host") or headers.get("host") or ""), path=path)
        if out and opts.get("max-early-data"):
            out["max_early_data"] = int(opts["max-early-data"])
            out["early_data_header_name"] = str(opts.get("early-data-header-name") or "Sec-WebSocket-Protocol")
        return out
    if net == "grpc":
        opts = p.get("grpc-opts") or {}
        return _transport("grpc", service=str(opts.get("grpc-service-name") or ""))
    if net in {"h2", "http"}:
        opts = p.get(f"{net}-opts") or {}
        hosts = opts.get("host") or []
        path = opts.get("path") or ""
        if isinstance(path, list):
            path = path[0] if path else ""
        return _transport("h2", host=",".join(hosts) if isinstance(hosts, list) else str(hosts), path=str(path))
    return _transport(net)


def parse_clash_proxy(p: dict[str, Any]) -> dict[str, Any]:
    kind = str(p.get("type") or "").lower()
    name = str(p.get("name") or "")
    base = {"server": _host(p.get("server")), "server_port": _port(p.get("port"))}
    if kind == "ss":
        method = str(p.get("cipher") or "").lower()
        if method not in SS_METHODS:
            raise ParseError(f"unsupported ss method '{method}'")
        out: dict[str, Any] = {"type": "shadowsocks", **base, "method": method, "password": str(p.get("password") or "")}
        plugin = str(p.get("plugin") or "")
        if plugin:
            opts = p.get("plugin-opts") or {}
            if plugin == "obfs":
                out["plugin"] = "obfs-local"
                parts = [f"obfs={opts.get('mode', 'http')}"]
                if opts.get("host"):
                    parts.append(f"obfs-host={opts['host']}")
                out["plugin_opts"] = ";".join(parts)
            elif plugin == "v2ray-plugin":
                out["plugin"] = "v2ray-plugin"
                parts = [f"mode={opts.get('mode', 'websocket')}"]
                if opts.get("tls"):
                    parts.append("tls")
                if opts.get("host"):
                    parts.append(f"host={opts['host']}")
                if opts.get("path"):
                    parts.append(f"path={opts['path']}")
                out["plugin_opts"] = ";".join(parts)
            else:
                raise ParseError(f"ss plugin '{plugin}' is not supported")
    elif kind == "vmess":
        out = {
            "type": "vmess",
            **base,
            "uuid": str(p.get("uuid") or ""),
            "security": str(p.get("cipher") or "auto"),
            "alter_id": int(p.get("alterId") or 0),
        }
        _with(out, tls=_clash_tls(p), transport=_clash_transport(p))
    elif kind == "vless":
        out = {"type": "vless", **base, "uuid": str(p.get("uuid") or ""), "packet_encoding": "xudp"}
        _with(out, flow=str(p.get("flow") or ""), tls=_clash_tls(p), transport=_clash_transport(p))
    elif kind == "trojan":
        out = {"type": "trojan", **base, "password": str(p.get("password") or "")}
        _with(out, tls=_clash_tls({**p, "servername": p.get("sni") or p.get("servername")}, force=True),
              transport=_clash_transport(p))
    elif kind in {"hysteria2", "hy2"}:
        out = {"type": "hysteria2", **base}
        _with(out, password=str(p.get("password") or p.get("auth") or ""))
        if p.get("ports"):
            out["server_ports"] = [r.strip().replace("-", ":") for r in str(p["ports"]).split(",") if r.strip()]
        if p.get("obfs"):
            out["obfs"] = {"type": str(p["obfs"]), "password": str(p.get("obfs-password") or "")}
        out["tls"] = _clash_tls(p, force=True)
    elif kind == "tuic":
        out = {"type": "tuic", **base, "uuid": str(p.get("uuid") or ""), "password": str(p.get("password") or "")}
        _with(out, congestion_control=str(p.get("congestion-controller") or ""),
              udp_relay_mode=str(p.get("udp-relay-mode") or ""))
        out["tls"] = _clash_tls({**p, "alpn": p.get("alpn") or ["h3"]}, force=True)
    elif kind == "anytls":
        out = {"type": "anytls", **base, "password": str(p.get("password") or "")}
        out["tls"] = _clash_tls(p, force=True)
    elif kind in {"socks5", "socks"}:
        out = {"type": "socks", **base, "version": "5"}
        _with(out, username=str(p.get("username") or ""), password=str(p.get("password") or ""),
              tls=_clash_tls(p))
    elif kind == "http":
        out = {"type": "http", **base}
        _with(out, username=str(p.get("username") or ""), password=str(p.get("password") or ""),
              tls=_clash_tls(p))
    else:
        raise ParseError(f"clash type '{kind}' is not supported")
    return _finish({"name": name, "outbound": out})


# ------------------------------------------------------------------ sing-box JSON


def parse_singbox_outbound(ob: dict[str, Any]) -> dict[str, Any]:
    kind = str(ob.get("type") or "")
    if kind not in SUPPORTED_TYPES:
        raise ParseError(f"outbound type '{kind}' is skipped")
    out = {k: v for k, v in ob.items() if k not in {"tag", "detour", "domain_resolver", "bind_interface"}}
    out["server"] = _host(out.get("server"))
    out["server_port"] = _port(out.get("server_port"))
    return _finish({"name": str(ob.get("tag") or ""), "outbound": out})


# ------------------------------------------------------------------ entry points


def _finish(node: dict[str, Any]) -> dict[str, Any]:
    ob = node["outbound"]
    ob = {k: v for k, v in ob.items() if v is not None}
    node["outbound"] = ob
    node["name"] = clean_name(node.get("name"), f"{ob['type']} {ob['server']}:{ob['server_port']}")
    return node


def node_key(outbound: dict[str, Any]) -> str:
    """Stable identity for de-duplication: everything that changes where and how we connect."""
    canonical = json.dumps(outbound, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


def _collect(result: ParseResult, make: Any, items: list[Any]) -> None:
    for item in items:
        try:
            node = make(item)
        except ParseError as exc:
            result.skipped.append(str(exc))
            continue
        except (TypeError, ValueError, AttributeError, KeyError):
            result.skipped.append("malformed entry")
            continue
        if INFO_NODE_RE.search(node["name"]):
            result.info_nodes += 1
            continue
        result.nodes.append(node)


def _parse_links(text: str) -> list[str]:
    return [ln.strip() for ln in text.splitlines() if "://" in ln.strip()]


def parse_subscription(text: str) -> ParseResult:
    """Parse any supported subscription format; never raises on bad entries, only on empty input."""
    result = ParseResult()
    body = (text or "").strip().lstrip("﻿")
    if not body:
        raise ParseError("subscription is empty")

    if body.startswith("{"):
        try:
            data = json.loads(body)
        except json.JSONDecodeError:
            data = None
        if isinstance(data, dict) and isinstance(data.get("outbounds"), list):
            result.fmt = "sing-box"
            obs = [o for o in data["outbounds"] if isinstance(o, dict) and o.get("type") in SUPPORTED_TYPES]
            _collect(result, parse_singbox_outbound, obs)
            return result

    if re.search(r"^proxies\s*:", body, re.MULTILINE):
        try:
            import yaml  # noqa: PLC0415 - optional dependency, only needed for Clash input
        except ImportError:
            raise ParseError("Clash YAML needs PyYAML, which is not installed") from None
        try:
            data = yaml.safe_load(body)
        except yaml.YAMLError:
            raise ParseError("invalid Clash YAML") from None
        proxies = data.get("proxies") if isinstance(data, dict) else None
        if isinstance(proxies, list):
            result.fmt = "clash"
            _collect(result, parse_clash_proxy, [p for p in proxies if isinstance(p, dict)])
            return result

    links = _parse_links(body)
    if not links:
        decoded = _try_b64text(body)
        if decoded:
            links = _parse_links(decoded)
            result.fmt = "base64"
    else:
        result.fmt = "links"
    if not links:
        raise ParseError("no share links, Clash proxies or sing-box outbounds found")
    _collect(result, parse_link, links)
    return result


def parse_userinfo_header(raw: str) -> dict[str, int]:
    """``subscription-userinfo: upload=1; download=2; total=3; expire=4`` → dict of ints."""
    out: dict[str, int] = {}
    for part in (raw or "").split(";"):
        key, _, val = part.strip().partition("=")
        if key in {"upload", "download", "total", "expire"}:
            try:
                out[key] = int(float(val))
            except ValueError:
                continue
    return out
