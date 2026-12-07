"""Unit tests for share-link and subscription parsing."""

from __future__ import annotations

import base64
import json

import pytest

from selfhost_helper.sub_parser import (
    ParseError,
    node_key,
    parse_link,
    parse_subscription,
    parse_userinfo_header,
)

UUID = "11111111-1111-4111-8111-111111111111"


def test_ss_legacy_urlsafe_userinfo() -> None:
    token = base64.urlsafe_b64encode(b"aes-256-gcm:pass123").decode().rstrip("=")
    node = parse_link(f"ss://{token}@1.2.3.4:8388#SS%20JP")
    assert node["name"] == "SS JP"
    assert node["outbound"] == {
        "type": "shadowsocks",
        "server": "1.2.3.4",
        "server_port": 8388,
        "method": "aes-256-gcm",
        "password": "pass123",
    }


def test_ss_sip002_plain_userinfo() -> None:
    link = "ss://2022-blake3-aes-128-gcm:YctPZ6U7xPPcU%2Bgp3u%2BRIQ%3D%3D@5.6.7.8:443#x"
    outbound = parse_link(link)["outbound"]
    assert outbound["method"] == "2022-blake3-aes-128-gcm"
    assert outbound["password"] == "YctPZ6U7xPPcU+gp3u+RIQ=="
    assert outbound["server"] == "5.6.7.8"
    assert outbound["server_port"] == 443


def test_ss_plugin_query() -> None:
    query = "plugin=obfs-local%3Bobfs%3Dhttp%3Bobfs-host%3Dbing.com"
    outbound = parse_link(f"ss://aes-256-gcm:pass123@1.2.3.4:8388?{query}#p")["outbound"]
    assert outbound["plugin"] == "obfs-local"
    assert outbound["plugin_opts"] == "obfs=http;obfs-host=bing.com"


def test_vmess_ws_early_data() -> None:
    payload = {
        "ps": "HK",
        "add": "hk.example.com",
        "port": "443",
        "id": UUID,
        "aid": "0",
        "net": "ws",
        "host": "cdn.example.com",
        "path": "/ray?ed=2048",
        "tls": "tls",
        "sni": "cdn.example.com",
        "fp": "chrome",
    }
    raw = base64.b64encode(json.dumps(payload).encode()).decode()
    outbound = parse_link(f"vmess://{raw}")["outbound"]
    assert outbound["type"] == "vmess"
    assert outbound["uuid"] == UUID
    assert outbound["transport"] == {
        "type": "ws",
        "path": "/ray",
        "max_early_data": 2048,
        "early_data_header_name": "Sec-WebSocket-Protocol",
        "headers": {"Host": "cdn.example.com"},
    }
    assert outbound["tls"]["enabled"] is True
    assert outbound["tls"]["server_name"] == "cdn.example.com"
    assert outbound["tls"]["utls"] == {"enabled": True, "fingerprint": "chrome"}


def test_vless_reality_tcp() -> None:
    link = (
        f"vless://{UUID}@us.example.com:443?security=reality&sni=www.microsoft.com"
        "&pbk=PUBKEY&sid=abcd&type=tcp&flow=xtls-rprx-vision#R"
    )
    outbound = parse_link(link)["outbound"]
    assert outbound["flow"] == "xtls-rprx-vision"
    assert outbound["packet_encoding"] == "xudp"
    assert outbound["tls"]["reality"] == {"enabled": True, "public_key": "PUBKEY", "short_id": "abcd"}
    assert outbound["tls"]["utls"]["fingerprint"] == "chrome"
    assert "transport" not in outbound


def test_vless_grpc() -> None:
    link = f"vless://{UUID}@grpc.example.com:443?security=tls&type=grpc&serviceName=gun"
    assert parse_link(link)["outbound"]["transport"] == {"type": "grpc", "service_name": "gun"}


def test_trojan_defaults_to_tls() -> None:
    outbound = parse_link("trojan://s3cret@tr.example.com:443#T")["outbound"]
    assert outbound["password"] == "s3cret"
    assert outbound["tls"]["enabled"] is True


@pytest.mark.parametrize("scheme", ["hysteria2", "hy2"])
def test_hysteria2_link(scheme: str) -> None:
    link = (
        f"{scheme}://pw@hy.example.com:443?sni=hy.example.com&obfs=salamander"
        "&obfs-password=x&insecure=1&mport=20000-30000#H"
    )
    outbound = parse_link(link)["outbound"]
    assert outbound["type"] == "hysteria2"
    assert outbound["server_ports"] == ["20000:30000"]
    assert outbound["obfs"] == {"type": "salamander", "password": "x"}
    assert outbound["tls"]["insecure"] is True


def test_tuic_link() -> None:
    link = f"tuic://{UUID}:pw@tu.example.com:443?congestion_control=bbr&sni=tu.example.com"
    outbound = parse_link(link)["outbound"]
    assert outbound["uuid"] == UUID
    assert outbound["password"] == "pw"
    assert outbound["congestion_control"] == "bbr"
    assert outbound["tls"]["alpn"] == ["h3"]


def test_socks_plain_and_base64_userinfo() -> None:
    token = base64.b64encode(b"user:pw").decode()
    plain = parse_link("socks5://user:pw@9.9.9.9:1080")["outbound"]
    encoded = parse_link(f"socks://{token}@9.9.9.9:1080")["outbound"]
    expected = {
        "type": "socks",
        "version": "5",
        "username": "user",
        "password": "pw",
        "server": "9.9.9.9",
        "server_port": 1080,
    }
    for outbound in (plain, encoded):
        for key, value in expected.items():
            assert outbound[key] == value


def test_https_proxy_enables_tls() -> None:
    outbound = parse_link("https://u:p@hp.example.com:443")["outbound"]
    assert outbound["type"] == "http"
    assert outbound["tls"] == {"enabled": True, "server_name": "hp.example.com"}


def test_unsupported_entries_are_skipped() -> None:
    text = "\n".join(
        [
            "ssr://example",
            f"vless://{UUID}@xh.example.com:443?type=xhttp#X",
            "mystery://nope",
            "trojan://pw@bad.example.com:99999#bad",
            "trojan://pw@good.example.com:443#ok",
        ]
    )
    result = parse_subscription(text)
    assert result.fmt == "links"
    assert [node["outbound"]["server"] for node in result.nodes] == ["good.example.com"]
    assert len(result.skipped) == 4
    assert all(isinstance(reason, str) and reason for reason in result.skipped)


def test_info_pseudo_nodes_are_counted_and_dropped() -> None:
    text = "\n".join(
        [
            "trojan://pw@a.example.com:443#剩余流量：10GB",
            "trojan://pw@b.example.com:443#Expire: 2027-01-01",
        ]
    )
    result = parse_subscription(text)
    assert result.nodes == []
    assert result.info_nodes == 2


def test_base64_blob_and_plain_lines() -> None:
    lines = "\n".join(
        [
            "ss://aes-256-gcm:pass123@1.2.3.4:8388#a",
            "trojan://pw@tr.example.com:443#b",
        ]
    )
    wrapped = parse_subscription(base64.b64encode(lines.encode()).decode())
    plain = parse_subscription(lines)
    assert wrapped.fmt == "base64"
    assert len(wrapped.nodes) == 2
    assert plain.fmt == "links"
    assert len(plain.nodes) == 2


def test_clash_yaml() -> None:
    text = """
proxies:
  - name: obfs-ss
    type: ss
    server: 1.2.3.4
    port: 8388
    cipher: aes-256-gcm
    password: pass123
    plugin: obfs
    plugin-opts:
      mode: tls
      host: bing.com
  - name: ws-vless
    type: vless
    server: v.example.com
    port: 443
    uuid: 11111111-1111-4111-8111-111111111111
    network: ws
    tls: true
    ws-opts:
      path: /ray
      headers:
        Host: cdn.example.com
  - name: hy2
    type: hysteria2
    server: hy.example.com
    port: 443
    password: pw
    skip-cert-verify: true
  - name: wg
    type: wireguard
    server: wg.example.com
    port: 51820
"""
    result = parse_subscription(text)
    assert result.fmt == "clash"
    assert len(result.nodes) == 3
    assert len(result.skipped) == 1
    by_server = {node["outbound"]["server"]: node["outbound"] for node in result.nodes}
    assert by_server["1.2.3.4"]["plugin_opts"] == "obfs=tls;obfs-host=bing.com"
    assert by_server["v.example.com"]["transport"]["type"] == "ws"
    assert by_server["v.example.com"]["transport"]["headers"]["Host"] == "cdn.example.com"
    assert by_server["hy.example.com"]["tls"]["insecure"] is True


def test_singbox_json_drops_tag_and_detour() -> None:
    document = {
        "outbounds": [
            {
                "type": "vless",
                "tag": "a",
                "server": "x.example.com",
                "server_port": 443,
                "uuid": UUID,
                "detour": "y",
            },
            {"type": "direct", "tag": "direct"},
            {"type": "selector", "tag": "s"},
        ]
    }
    result = parse_subscription(json.dumps(document))
    assert result.fmt == "sing-box"
    assert len(result.nodes) == 1
    node = result.nodes[0]
    assert node["name"] == "a"
    assert "tag" not in node["outbound"]
    assert "detour" not in node["outbound"]
    assert node["outbound"]["uuid"] == UUID


def test_empty_and_garbage_subscriptions_raise() -> None:
    with pytest.raises(ParseError):
        parse_subscription("")
    with pytest.raises(ParseError):
        parse_subscription("hello world")


def test_node_key_ignores_key_order() -> None:
    left = {
        "type": "trojan",
        "server": "h.example.com",
        "server_port": 443,
        "password": "p",
        "tls": {"enabled": True, "server_name": "h.example.com"},
    }
    right = {
        "tls": {"server_name": "h.example.com", "enabled": True},
        "password": "p",
        "server_port": 443,
        "server": "h.example.com",
        "type": "trojan",
    }
    assert node_key(left) == node_key(right)
    changed = {**left, "password": "other"}
    assert node_key(left) != node_key(changed)


def test_parse_userinfo_header() -> None:
    expected = {"upload": 1, "download": 2, "total": 3, "expire": 1700000000}
    assert parse_userinfo_header("upload=1; download=2; total=3; expire=1700000000") == expected
    noisy = "upload=1; nope; download=2; foo=bar; total=3; expire=1700000000; garbage"
    assert parse_userinfo_header(noisy) == expected
