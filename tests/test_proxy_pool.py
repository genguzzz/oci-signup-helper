"""Unit tests for the proxy pool. The runner, fetcher, and prober are fakes."""

from __future__ import annotations

import json
from datetime import datetime
from pathlib import Path
from typing import Any

import pytest

from selfhost_helper.proxy_pool import PoolError, PoolNotFound, ProxyPool, build_singbox_config, mask_url
from selfhost_helper.store import EncryptedStateStore

PORT_BASE = 26000


def _make_store(tmp_path: Path) -> EncryptedStateStore:
    return EncryptedStateStore(tmp_path / "vault", "test-vault-secret-1234")


def _ss(host: str, name: str, password: str | None = None) -> str:
    secret = host.split(".", 1)[0] if password is None else password
    return f"ss://aes-256-gcm:{secret}@{host}:8388#{name}"


class FakeFetcher:
    def __init__(self) -> None:
        self.by_url: dict[str, tuple[str, dict[str, str]]] = {}
        self.calls: list[str] = []
        self.error: BaseException | None = None

    def __call__(self, url: str) -> tuple[str, dict[str, str]]:
        self.calls.append(url)
        if self.error is not None:
            raise self.error
        return self.by_url[url]


class FakeRunner:
    def __init__(self, log_path: Path) -> None:
        self.available = True
        self.log_path = log_path
        self.applied: list[dict[str, Any] | None] = []
        self.running = True

    def status(self) -> dict[str, Any]:
        return {"available": True, "running": self.running, "version": "1.14.8", "error": ""}

    def apply(self, config: dict[str, Any] | None) -> str:
        self.applied.append(config)
        return ""

    def shutdown(self) -> None:
        return None


def _epoch(raw: str) -> float:
    return datetime.fromisoformat(raw.replace("Z", "+00:00")).timestamp()


def test_import_text_assigns_sequential_ports(tmp_path: Path) -> None:
    links = [_ss("a.example.com", "one"), _ss("b.example.com", "two"), _ss("c.example.com", "three")]
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE)
    assert pool.import_text("\n".join(links))["added"] == 3
    nodes = sorted(pool.list_nodes(), key=lambda node: node["local_port"])
    assert [node["server"] for node in nodes] == ["a.example.com", "b.example.com", "c.example.com"]
    assert [node["local_port"] for node in nodes] == [PORT_BASE, PORT_BASE + 1, PORT_BASE + 2]
    for node in nodes:
        assert node["url"] == f"http://127.0.0.1:{node['local_port']}"


def test_importing_the_same_text_counts_as_duplicates(tmp_path: Path) -> None:
    links = [_ss("a.example.com", "one"), _ss("b.example.com", "two"), _ss("c.example.com", "three")]
    text = "\n".join(links)
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE)
    pool.import_text(text)
    again = pool.import_text(text)
    assert again["added"] == 0
    assert again["duplicates"] == 3


def test_same_server_different_name_counts_as_duplicate(tmp_path: Path) -> None:
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE)
    pool.import_text(_ss("a.example.com", "one"))
    renamed = pool.import_text(_ss("a.example.com", "other"))
    assert renamed["added"] == 0
    assert renamed["duplicates"] == 1


def test_duplicate_inside_one_paste_counts_once(tmp_path: Path) -> None:
    link = _ss("d.example.com", "dup")
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE)
    result = pool.import_text(f"{link}\n{link}")
    assert result["added"] == 1
    assert result["duplicates"] == 1
    assert len(pool.list_nodes()) == 1


def test_add_subscription_dedups_and_rejects_bad_urls(tmp_path: Path) -> None:
    url = "https://sub.example.com/abc"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "from-sub") + "\n" + _ss("b.example.com", "new"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.import_text(_ss("a.example.com", "manual"))
    outcome = pool.add_subscription({"name": "S", "url": url})
    assert outcome["result"]["added"] == 1
    assert outcome["result"]["duplicates"] == 1
    with pytest.raises(PoolError):
        pool.add_subscription({"name": "S", "url": url})
    with pytest.raises(PoolError):
        pool.add_subscription({"name": "S", "url": "ftp://x"})


def test_refresh_replaces_nodes_and_reuses_lowest_free_port(tmp_path: Path) -> None:
    url = "https://sub.example.com/changing"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "A") + "\n" + _ss("b.example.com", "B"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "S", "url": url})
    before = {node["server"]: node for node in pool.list_nodes()}
    assert before["a.example.com"]["local_port"] == PORT_BASE
    assert before["b.example.com"]["local_port"] == PORT_BASE + 1
    kept_id = before["b.example.com"]["id"]
    kept_port = before["b.example.com"]["local_port"]
    fetcher.by_url[url] = (_ss("b.example.com", "B") + "\n" + _ss("c.example.com", "C"), {})
    pool.refresh_subscription(before["b.example.com"]["source_id"])
    after = {node["server"]: node for node in pool.list_nodes()}
    assert "a.example.com" not in after
    assert after["b.example.com"]["id"] == kept_id
    assert after["b.example.com"]["local_port"] == kept_port
    lowest_free = next(port for port in range(PORT_BASE, 65536) if port != kept_port)
    assert after["c.example.com"]["local_port"] == lowest_free


def test_refresh_failure_keeps_nodes_and_records_error(tmp_path: Path) -> None:
    url = "https://sub.example.com/flaky"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "A"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "S", "url": url})
    before = [(node["id"], node["local_port"], node["server"]) for node in pool.list_nodes()]
    fetcher.error = PoolError("boom")
    with pytest.raises(PoolError):
        pool.refresh_subscription(pool.list_subscriptions()[0]["id"])
    view = pool.list_subscriptions()[0]
    assert "boom" in view["last_error"]
    after = [(node["id"], node["local_port"], node["server"]) for node in pool.list_nodes()]
    assert after == before


def test_subscription_view_exposes_userinfo(tmp_path: Path) -> None:
    url = "https://sub.example.com/info"
    header = "upload=1; download=2; total=3; expire=1700000000"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "A"), {"subscription-userinfo": header})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "S", "url": url})
    assert pool.list_subscriptions()[0]["userinfo"] == {
        "upload": 1,
        "download": 2,
        "total": 3,
        "expire": 1700000000,
    }


def test_subscription_view_masks_url(tmp_path: Path) -> None:
    url = "https://sub.example.com/api/v1/client/subscribe?token=SECRET123"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "A"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "S", "url": url})
    view = pool.list_subscriptions()[0]
    assert "SECRET123" not in view["url_masked"]
    assert "url" not in view


def test_delete_subscription_removes_its_nodes(tmp_path: Path) -> None:
    url = "https://sub.example.com/gone"
    fetcher = FakeFetcher()
    fetcher.by_url[url] = (_ss("a.example.com", "A") + "\n" + _ss("b.example.com", "B"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "S", "url": url})
    sid = pool.list_subscriptions()[0]["id"]
    assert pool.delete_subscription(sid) == 2
    assert pool.list_nodes() == []
    assert pool.list_subscriptions() == []
    with pytest.raises(PoolNotFound):
        pool.delete_subscription(sid)


def test_disabling_nodes_updates_runner_config(tmp_path: Path) -> None:
    runner = FakeRunner(tmp_path / "sing-box.log")
    pool = ProxyPool(_make_store(tmp_path), runner, port_base=PORT_BASE)
    pool.import_text(_ss("a.example.com", "A") + "\n" + _ss("b.example.com", "B"))
    nodes = sorted(pool.list_nodes(), key=lambda node: node["local_port"])
    before = len(runner.applied[-1]["inbounds"])  # type: ignore[index]
    pool.update_node(nodes[0]["id"], {"enabled": False})
    assert runner.applied[-1] is not None
    assert len(runner.applied[-1]["inbounds"]) == before - 1
    assert f"pool-{nodes[0]['id']}" not in {entry["id"] for entry in pool.proxy_entries()}
    assert len(pool.proxy_entries()) == 1
    pool.update_node(nodes[1]["id"], {"enabled": False})
    assert runner.applied[-1] is None
    assert pool.proxy_entries() == []


def test_proxy_entries_are_loopback_pool_ids(tmp_path: Path) -> None:
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE)
    pool.import_text(_ss("a.example.com", "A"))
    entries = pool.proxy_entries()
    assert len(entries) == 1
    assert entries[0]["id"].startswith("pool-")
    assert entries[0]["source"] == "pool"
    assert entries[0]["url"].startswith("http://127.0.0.1:")


def test_nodes_persist_across_pools(tmp_path: Path) -> None:
    store = _make_store(tmp_path)
    pool = ProxyPool(store, None, port_base=PORT_BASE)
    pool.import_text(_ss("a.example.com", "A") + "\n" + _ss("b.example.com", "B"))
    first = [(node["id"], node["local_port"]) for node in pool.list_nodes()]
    reopened = ProxyPool(store, None, port_base=PORT_BASE)
    second = [(node["id"], node["local_port"]) for node in reopened.list_nodes()]
    assert second == first
    assert len(second) == 2


def test_test_nodes_records_probe_without_url(tmp_path: Path) -> None:
    def prober(url: str) -> dict[str, Any]:
        return {"ok": True, "url": url, "latency_ms": 42, "ip": "1.1.1.1"}

    runner = FakeRunner(tmp_path / "sing-box.log")
    pool = ProxyPool(_make_store(tmp_path), runner, port_base=PORT_BASE, prober=prober)
    pool.import_text(_ss("a.example.com", "A") + "\n" + _ss("b.example.com", "B"))
    pool.test_nodes(background=False)
    for node in pool.list_nodes():
        assert node["test"]["ok"] is True
        assert node["test"]["latency_ms"] == 42
        assert "tested_at" in node["test"]
        assert "url" not in node["test"]


def test_test_nodes_requires_running_runner(tmp_path: Path) -> None:
    runner = FakeRunner(tmp_path / "sing-box.log")
    runner.running = False

    def prober(url: str) -> dict[str, Any]:
        return {"ok": True, "url": url, "latency_ms": 42, "ip": "1.1.1.1"}

    pool = ProxyPool(_make_store(tmp_path), runner, port_base=PORT_BASE, prober=prober)
    pool.import_text(_ss("a.example.com", "A"))
    with pytest.raises(PoolError):
        pool.test_nodes(background=False)


def test_test_nodes_refuses_without_singbox(tmp_path: Path) -> None:
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, prober=lambda url: {"ok": True, "url": url})
    pool.import_text(_ss("a.example.com", "A"))
    with pytest.raises(PoolError):
        pool.test_nodes(background=False)
    assert pool.list_nodes()[0]["test"] is None


def test_delete_failed_removes_only_failed_tests(tmp_path: Path) -> None:
    def prober(url: str) -> dict[str, Any]:
        if url.endswith(f":{PORT_BASE}"):
            return {"ok": False, "url": url, "latency_ms": 5, "error": "down"}
        return {"ok": True, "url": url, "latency_ms": 42, "ip": "1.1.1.1"}

    runner = FakeRunner(tmp_path / "sing-box.log")
    pool = ProxyPool(_make_store(tmp_path), runner, port_base=PORT_BASE, prober=prober)
    pool.import_text("\n".join([_ss("a.example.com", "A"), _ss("b.example.com", "B"), _ss("c.example.com", "C")]))
    nodes = sorted(pool.list_nodes(), key=lambda node: node["local_port"])
    pool.test_nodes(ids=[nodes[0]["id"], nodes[1]["id"]], background=False)
    assert pool.delete_failed() == 1
    remaining = {node["id"] for node in pool.list_nodes()}
    assert nodes[0]["id"] not in remaining
    assert nodes[1]["id"] in remaining
    assert nodes[2]["id"] in remaining


def test_refresh_due_respects_auto_update_hours(tmp_path: Path) -> None:
    due_url = "https://sub.example.com/due"
    idle_url = "https://sub.example.com/idle"
    fetcher = FakeFetcher()
    fetcher.by_url[due_url] = (_ss("due.example.com", "due"), {})
    fetcher.by_url[idle_url] = (_ss("idle.example.com", "idle"), {})
    pool = ProxyPool(_make_store(tmp_path), None, port_base=PORT_BASE, fetcher=fetcher)
    pool.add_subscription({"name": "due", "url": due_url, "auto_update_hours": 1})
    pool.add_subscription({"name": "idle", "url": idle_url, "auto_update_hours": 0})
    views = {view["name"]: view for view in pool.list_subscriptions()}
    assert views["due"]["auto_update_hours"] == 1
    assert views["idle"]["auto_update_hours"] == 0
    fetcher.calls.clear()
    refreshed = pool.refresh_due(now=_epoch(views["due"]["updated_at"]) + 2 * 3600)
    assert refreshed == [views["due"]["id"]]
    assert fetcher.calls == [due_url]


def test_build_singbox_config_for_two_nodes() -> None:
    nodes = [
        {"id": "n1", "local_port": 27001, "outbound": {"type": "socks", "server": "1.1.1.1", "server_port": 1080}},
        {"id": "n2", "local_port": 27002, "outbound": {"type": "http", "server": "2.2.2.2", "server_port": 8080}},
    ]
    cfg = build_singbox_config(nodes)
    assert len(cfg["inbounds"]) == 2
    assert len(cfg["route"]["rules"]) == 2
    for node in nodes:
        inbound = next(item for item in cfg["inbounds"] if item["listen_port"] == node["local_port"])
        assert inbound["type"] == "mixed"
        assert inbound["listen"] == "127.0.0.1"
        assert any(item.get("tag") == f"out-{node['id']}" for item in cfg["outbounds"])
        assert any(
            f"in-{node['id']}" in json.dumps(rule) and f"out-{node['id']}" in json.dumps(rule)
            for rule in cfg["route"]["rules"]
        )
    assert any(item.get("type") == "direct" for item in cfg["outbounds"])
    assert cfg["route"]["default_domain_resolver"] == "local"


def test_mask_url_keeps_host_and_hides_token() -> None:
    masked = mask_url("https://sub.example.com/api/v1/client/subscribe?token=SECRET")
    assert "sub.example.com" in masked
    assert "SECRET" not in masked
