"""Proxy pool: subscriptions and pasted share links, served as local sing-box inbounds.

Every enabled node gets its own loopback ``mixed`` inbound (HTTP + SOCKS5 on one port) routed to
that node's outbound. Tasks then use ``http://127.0.0.1:<port>`` like any other loopback proxy, so
the browser, the probe and the per-task proxy picker need no knowledge of the remote protocol.

Ports are stored on the node and survive restarts, so a task pinned to a node keeps working after
the subscription is refreshed. Nodes are de-duplicated by :func:`sub_parser.node_key` across all
sources: a server imported twice is kept once.

Node credentials live in the encrypted store; the generated sing-box config is written mode 0600
under the runtime directory and removed on shutdown.
"""

from __future__ import annotations

import json
import logging
import os
import secrets
import shutil
import subprocess
import threading
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable
from urllib.parse import urlsplit

from .store import EncryptedStateStore
from .sub_parser import ParseError, clean_name, node_key, parse_subscription, parse_userinfo_header

log = logging.getLogger("backend.proxy_pool")

STORE_NAME = "proxy_pool"
MANUAL_SOURCE = "manual"
DEFAULT_PORT_BASE = 21000
MAX_NODES = 500
MAX_SUBSCRIPTIONS = 30
MAX_SUB_BYTES = 5 * 1024 * 1024
SUB_FETCH_TIMEOUT = 25
SUB_USER_AGENT = "v2rayN/7.10 sing-box"
TEST_WORKERS = 8
RESTART_WINDOW_SECONDS = 300
MAX_RESTARTS_IN_WINDOW = 5


class PoolError(ValueError):
    """Bad input for the proxy pool (maps to HTTP 400)."""


class PoolNotFound(KeyError):
    """Unknown subscription or node (maps to HTTP 404)."""


def _now() -> str:
    return datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def _parse_iso(raw: str) -> float:
    try:
        return datetime.fromisoformat(raw.replace("Z", "+00:00")).timestamp()
    except (ValueError, AttributeError):
        return 0.0


def _validate_sub_url(raw: str) -> str:
    url = (raw or "").strip()
    parts = urlsplit(url)
    if parts.scheme not in {"http", "https"} or not parts.hostname:
        raise PoolError("subscription URL must be an http(s) URL")
    if any(ord(c) < 33 for c in url):
        raise PoolError("subscription URL contains whitespace or control characters")
    return url


def mask_url(url: str) -> str:
    """Subscription URLs embed an account token (in the path or the query): show scheme and host only."""
    parts = urlsplit(url)
    if not parts.hostname:
        return "…"
    return f"{parts.scheme}://{parts.netloc.rsplit('@', 1)[-1]}/…"


# Exit-IP lookups, tried in order: ipinfo.io rate-limits shared IPs, ip.sb is the fallback.
PROBE_ENDPOINTS = (
    ("https://ipinfo.io/json", {"ip": "ip", "city": "city", "region": "region", "country": "country", "org": "org",
                                "timezone": "timezone"}),
    ("https://api.ip.sb/geoip", {"ip": "ip", "city": "city", "region": "region", "country": "country_code",
                                 "org": "organization", "timezone": "timezone"}),
)


def _probe_once(url: str, endpoint: str, timeout: int) -> tuple[dict[str, Any] | None, int, str]:
    cmd = ["curl", "-sS", "--max-time", str(timeout), "-A", "curl/8"]
    if url:
        proxy = url.replace("socks5://", "socks5h://", 1) if url.startswith("socks5://") else url
        cmd += ["--proxy", proxy]
    cmd += ["--", endpoint]
    t0 = time.monotonic()
    try:
        proc = subprocess.run(cmd, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=timeout + 2)
    except Exception as exc:
        return None, 0, f"probe failed: {exc}"[:200]
    latency_ms = int((time.monotonic() - t0) * 1000)
    if proc.returncode != 0:
        return None, latency_ms, (proc.stderr or proc.stdout or f"exit {proc.returncode}").strip()[:200]
    try:
        info = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return None, latency_ms, "unexpected response from the IP lookup service"
    if not isinstance(info, dict) or not info.get("ip"):
        return None, latency_ms, "IP lookup service refused the request (rate limited?)"
    return info, latency_ms, ""


def probe_proxy(url: str, timeout: int = 10) -> dict[str, Any]:
    """Look up the exit IP through ``url`` (empty = direct) with curl; return location and latency.

    A transport failure (proxy down) stops at the first endpoint; a lookup-service refusal tries the next.
    """
    err = ""
    latency_ms = 0
    for endpoint, fields in PROBE_ENDPOINTS:
        info, latency_ms, err = _probe_once(url, endpoint, timeout)
        if info is not None:
            out: dict[str, Any] = {"ok": True, "url": url, "latency_ms": latency_ms}
            for key, src in fields.items():
                out[key] = str(info.get(src) or "")
            return out
        if not err.startswith(("IP lookup", "unexpected response")):
            break
    return {"ok": False, "url": url, "latency_ms": latency_ms, "error": err}


# ---------------------------------------------------------------------------- sing-box process


def resolve_singbox_binary(explicit: str, data_dir: Path) -> str:
    for candidate in (explicit, shutil.which("sing-box") or "", str(data_dir / "bin" / "sing-box")):
        if candidate and os.path.isfile(candidate) and os.access(candidate, os.X_OK):
            return candidate
    return ""


def build_singbox_config(nodes: list[dict[str, Any]], log_path: str = "") -> dict[str, Any]:
    inbounds: list[dict[str, Any]] = []
    outbounds: list[dict[str, Any]] = []
    rules: list[dict[str, Any]] = []
    for node in nodes:
        nid = node["id"]
        inbounds.append({
            "type": "mixed",
            "tag": f"in-{nid}",
            "listen": "127.0.0.1",
            "listen_port": int(node["local_port"]),
        })
        outbounds.append({**node["outbound"], "tag": f"out-{nid}"})
        rules.append({"inbound": [f"in-{nid}"], "action": "route", "outbound": f"out-{nid}"})
    outbounds.append({"type": "direct", "tag": "direct"})
    log_cfg: dict[str, Any] = {"level": "warn", "timestamp": True}
    if log_path:
        log_cfg["output"] = log_path
    return {
        "log": log_cfg,
        "dns": {
            "servers": [{"type": "local", "tag": "local"}],
            "final": "local",
        },
        "inbounds": inbounds,
        "outbounds": outbounds,
        "route": {"rules": rules, "final": "direct", "default_domain_resolver": "local"},
    }


class SingBoxRunner:
    """Owns one sing-box child process; config changes restart it after ``sing-box check`` passes."""

    def __init__(self, binary: str, work_dir: Path) -> None:
        self.binary = binary
        self.work_dir = work_dir
        self.config_path = work_dir / "config.json"
        self.log_path = work_dir / "sing-box.log"
        self._lock = threading.RLock()
        self._proc: subprocess.Popen[bytes] | None = None
        self._want_running = False
        self._last_error = ""
        self._started_at = ""
        self._restarts: list[float] = []
        self._version = ""
        self._stop = threading.Event()
        self._watchdog: threading.Thread | None = None

    @property
    def available(self) -> bool:
        return bool(self.binary)

    def version(self) -> str:
        if self._version or not self.binary:
            return self._version
        try:
            out = subprocess.run([self.binary, "version"], capture_output=True, text=True, timeout=5)
            first = (out.stdout or "").splitlines()[0] if out.stdout else ""
            self._version = first.replace("sing-box version", "").strip()
        except Exception:
            self._version = ""
        return self._version

    def status(self) -> dict[str, Any]:
        with self._lock:
            running = bool(self._proc and self._proc.poll() is None)
            return {
                "available": self.available,
                "version": self.version(),
                "running": running,
                "pid": self._proc.pid if running and self._proc else None,
                "started_at": self._started_at if running else "",
                "error": self._last_error,
            }

    def _write_config(self, config: dict[str, Any], path: Path) -> None:
        self.work_dir.mkdir(parents=True, exist_ok=True)
        os.chmod(self.work_dir, 0o700)
        tmp = path.with_suffix(".tmp")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(config, fh, ensure_ascii=False, indent=1)
        os.replace(tmp, path)

    def check(self, config: dict[str, Any]) -> str:
        """Return '' when sing-box accepts the config, else its error text."""
        candidate = self.work_dir / "candidate.json"
        self._write_config(config, candidate)
        try:
            out = subprocess.run(
                [self.binary, "check", "-c", str(candidate)], capture_output=True, text=True, timeout=20
            )
        except Exception as exc:
            return f"sing-box check failed to run: {exc}"
        finally:
            candidate.unlink(missing_ok=True)
        if out.returncode != 0:
            return (out.stderr or out.stdout or "sing-box check failed").strip()[-600:]
        return ""

    def apply(self, config: dict[str, Any] | None) -> str:
        """Start, restart or stop sing-box for ``config`` (None = no nodes). Returns an error or ''."""
        if not self.available:
            return "sing-box binary not found"
        with self._lock:
            if config is None:
                self._want_running = False
                self._terminate()
                self._last_error = ""
                self.config_path.unlink(missing_ok=True)
                return ""
            err = self.check(config)
            if err:
                self._last_error = err
                log.warning("sing-box rejected the generated config: %s", err.splitlines()[-1] if err else err)
                return err
            self._write_config(config, self.config_path)
            self._restarts.clear()
            self._want_running = True
            self._terminate()
            self._spawn()
            self._ensure_watchdog()
            return self._last_error

    def _spawn(self) -> None:
        self.log_path.parent.mkdir(parents=True, exist_ok=True)
        log_fh = open(self.log_path, "ab")  # noqa: SIM115 - handed to the child for its lifetime
        try:
            self._proc = subprocess.Popen(
                [self.binary, "run", "-c", str(self.config_path), "-D", str(self.work_dir)],
                stdin=subprocess.DEVNULL,
                stdout=log_fh,
                stderr=log_fh,
                start_new_session=True,
            )
        except OSError as exc:
            self._proc = None
            self._last_error = f"cannot start sing-box: {exc}"
            return
        finally:
            log_fh.close()
        self._started_at = _now()
        self._last_error = ""
        # Give it a moment so a bind error surfaces in status rather than later.
        time.sleep(0.4)
        if self._proc.poll() is not None:
            self._last_error = f"sing-box exited with code {self._proc.returncode}; {self.tail_log(3)}"

    def _terminate(self) -> None:
        proc, self._proc = self._proc, None
        if not proc or proc.poll() is not None:
            return
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=3)

    def tail_log(self, lines: int = 20) -> str:
        try:
            data = self.log_path.read_bytes()[-8192:].decode("utf-8", errors="replace")
        except OSError:
            return ""
        return "\n".join(data.strip().splitlines()[-lines:])

    def _ensure_watchdog(self) -> None:
        if self._watchdog and self._watchdog.is_alive():
            return
        self._stop.clear()
        self._watchdog = threading.Thread(target=self._watch, name="sing-box-watchdog", daemon=True)
        self._watchdog.start()

    def _watch(self) -> None:
        while not self._stop.wait(5.0):
            with self._lock:
                if not self._want_running or (self._proc and self._proc.poll() is None):
                    continue
                now = time.monotonic()
                self._restarts = [t for t in self._restarts if now - t < RESTART_WINDOW_SECONDS]
                if len(self._restarts) >= MAX_RESTARTS_IN_WINDOW:
                    self._last_error = "sing-box keeps exiting; automatic restart paused. " + self.tail_log(3)
                    continue
                self._restarts.append(now)
                log.warning("sing-box exited; restarting")
                self._spawn()

    def restart(self) -> str:
        with self._lock:
            if not self.config_path.exists():
                return "no sing-box config yet"
            self._restarts.clear()
            self._want_running = True
            self._terminate()
            self._spawn()
            self._ensure_watchdog()
            return self._last_error

    def shutdown(self) -> None:
        self._stop.set()
        with self._lock:
            self._want_running = False
            self._terminate()
        self.config_path.unlink(missing_ok=True)


# ---------------------------------------------------------------------------- pool


class ProxyPool:
    """Thread-safe store of subscriptions and nodes, kept in sync with a :class:`SingBoxRunner`."""

    def __init__(
        self,
        store: EncryptedStateStore,
        runner: SingBoxRunner | None,
        *,
        port_base: int = DEFAULT_PORT_BASE,
        fetcher: Callable[[str], tuple[str, dict[str, str]]] | None = None,
        prober: Callable[[str], dict[str, Any]] | None = None,
        on_change: Callable[[], None] | None = None,
        on_alert: Callable[[str, str], None] | None = None,
    ) -> None:
        self._store = store
        self.runner = runner
        self.port_base = port_base
        self._fetch = fetcher or self._http_fetch
        self._probe = prober or probe_proxy
        self._on_change = on_change
        self._on_alert = on_alert
        self._lock = threading.RLock()
        self._subs: dict[str, dict[str, Any]] = {}
        self._nodes: dict[str, dict[str, Any]] = {}
        self._testing = False
        self._apply_error = ""
        self._auto_stop = threading.Event()
        self._auto_thread: threading.Thread | None = None
        self._load()

    # ---------------------------------------------------------------- persistence

    def _load(self) -> None:
        raw = self._store.load_named(STORE_NAME)
        if not isinstance(raw, dict):
            return
        for sub in raw.get("subscriptions") or []:
            if isinstance(sub, dict) and sub.get("id") and sub.get("url"):
                self._subs[str(sub["id"])] = sub
        for node in raw.get("nodes") or []:
            if isinstance(node, dict) and node.get("id") and isinstance(node.get("outbound"), dict):
                node.setdefault("enabled", True)
                node.setdefault("test", None)
                self._nodes[str(node["id"])] = node

    def _save(self) -> None:
        self._store.save_named(
            STORE_NAME,
            {"subscriptions": list(self._subs.values()), "nodes": list(self._nodes.values())},
        )

    def _changed(self) -> None:
        if self._on_change:
            try:
                self._on_change()
            except Exception as exc:
                log.warning("proxy pool change hook failed: %s", exc)

    # ---------------------------------------------------------------- views

    @staticmethod
    def node_url(node: dict[str, Any]) -> str:
        return f"http://127.0.0.1:{int(node['local_port'])}"

    def _node_view(self, node: dict[str, Any]) -> dict[str, Any]:
        ob = node["outbound"]
        sub = self._subs.get(str(node.get("source_id") or ""))
        return {
            "id": node["id"],
            "name": node["name"],
            "protocol": ob.get("type", ""),
            "server": ob.get("server", ""),
            "server_port": ob.get("server_port", 0),
            "tls": bool((ob.get("tls") or {}).get("enabled")),
            "transport": (ob.get("transport") or {}).get("type", ""),
            "local_port": node["local_port"],
            "url": self.node_url(node),
            "enabled": bool(node.get("enabled", True)),
            "source_id": node.get("source_id", ""),
            "source_name": sub["name"] if sub else "手动导入",
            "test": node.get("test"),
            "created_at": node.get("created_at", ""),
        }

    def _sub_view(self, sub: dict[str, Any]) -> dict[str, Any]:
        count = sum(1 for n in self._nodes.values() if n.get("source_id") == sub["id"])
        return {
            "id": sub["id"],
            "name": sub["name"],
            "url_masked": mask_url(sub["url"]),
            "auto_update_hours": int(sub.get("auto_update_hours") or 0),
            "enabled": bool(sub.get("enabled", True)),
            "node_count": count,
            "updated_at": sub.get("updated_at", ""),
            "last_error": sub.get("last_error", ""),
            "last_result": sub.get("last_result"),
            "userinfo": sub.get("userinfo") or {},
            "created_at": sub.get("created_at", ""),
        }

    def list_nodes(self) -> list[dict[str, Any]]:
        with self._lock:
            nodes = sorted(self._nodes.values(), key=lambda n: (n.get("source_id") != MANUAL_SOURCE, n["local_port"]))
            return [self._node_view(n) for n in nodes]

    def list_subscriptions(self) -> list[dict[str, Any]]:
        with self._lock:
            return [self._sub_view(s) for s in sorted(self._subs.values(), key=lambda s: s.get("created_at", ""))]

    def status(self) -> dict[str, Any]:
        runner = self.runner.status() if self.runner else {"available": False, "running": False, "version": ""}
        with self._lock:
            enabled = sum(1 for n in self._nodes.values() if n.get("enabled", True))
            return {
                **runner,
                "error": self._apply_error or runner.get("error", ""),
                "node_count": len(self._nodes),
                "enabled_count": enabled,
                "subscription_count": len(self._subs),
                "testing": self._testing,
                "port_base": self.port_base,
            }

    def snapshot(self) -> dict[str, Any]:
        return {"status": self.status(), "subscriptions": self.list_subscriptions(), "nodes": self.list_nodes()}

    def proxy_entries(self) -> list[dict[str, Any]]:
        """Enabled nodes in the shape of the panel's proxy list (``id``/``label``/``url``)."""
        out = []
        for node in self.list_nodes():
            if not node["enabled"]:
                continue
            out.append({
                "id": f"pool-{node['id']}",
                "label": node["name"],
                "url": node["url"],
                "custom": False,
                "source": "pool",
                "group": node["source_name"],
                "protocol": node["protocol"],
                "test": node["test"],
            })
        return out

    def timezone_for_url(self, url: str) -> str:
        """Return cached probe IANA timezone for a pool node URL, or '' if unknown."""
        target = (url or "").strip()
        if not target:
            return ""
        with self._lock:
            for node in self._nodes.values():
                if self.node_url(node) == target:
                    test = node.get("test")
                    if isinstance(test, dict) and test.get("ok") and test.get("timezone"):
                        return str(test["timezone"]).strip()
                    break
        return ""

    # ---------------------------------------------------------------- mutation helpers

    def _alloc_port(self, used: set[int]) -> int:
        port = self.port_base
        while port in used:
            port += 1
        if port > 65535:
            raise PoolError("no free local port left for the proxy pool")
        used.add(port)
        return port

    def _merge(self, source_id: str, parsed_nodes: list[dict[str, Any]], *, replace: bool) -> dict[str, int]:
        """Merge parsed nodes into ``source_id``. With ``replace`` the source's vanished nodes are dropped."""
        with self._lock:
            removed = 0
            if replace:
                # Drop vanished nodes first so their ports are free for the newcomers.
                incoming = {node_key(item["outbound"]) for item in parsed_nodes}
                for nid in [n["id"] for n in self._nodes.values() if n.get("source_id") == source_id]:
                    if self._nodes[nid]["key"] not in incoming:
                        del self._nodes[nid]
                        removed += 1
            by_key = {n["key"]: n for n in self._nodes.values()}
            used_ports = {int(n["local_port"]) for n in self._nodes.values()}
            seen_keys: set[str] = set()
            added = duplicates = updated = overflow = 0
            for item in parsed_nodes:
                key = node_key(item["outbound"])
                if key in seen_keys:
                    duplicates += 1
                    continue
                seen_keys.add(key)
                existing = by_key.get(key)
                if existing:
                    # A subscription refresh keeps its own nodes (and follows renames); anything else is a duplicate.
                    if replace and existing.get("source_id") == source_id:
                        if existing["name"] != item["name"] and existing.get("name_locked") is not True:
                            existing["name"] = item["name"]
                            updated += 1
                    else:
                        duplicates += 1
                    continue
                if len(self._nodes) >= MAX_NODES:
                    overflow += 1
                    continue
                nid = key[:12]
                node = {
                    "id": nid,
                    "key": key,
                    "name": item["name"],
                    "outbound": item["outbound"],
                    "source_id": source_id,
                    "local_port": self._alloc_port(used_ports),
                    "enabled": True,
                    "test": None,
                    "created_at": _now(),
                }
                self._nodes[nid] = node
                by_key[key] = node
                added += 1
            self._save()
        return {"added": added, "duplicates": duplicates, "removed": removed, "renamed": updated, "overflow": overflow}

    def apply(self) -> str:
        """Regenerate the sing-box config from enabled nodes and (re)start the process."""
        if not self.runner:
            return ""
        with self._lock:
            nodes = [n for n in self._nodes.values() if n.get("enabled", True)]
            config = build_singbox_config(nodes, str(self.runner.log_path)) if nodes else None
        err = self.runner.apply(config)
        with self._lock:
            self._apply_error = err
        return err

    def _commit(self) -> str:
        err = self.apply()
        self._changed()
        return err

    # ---------------------------------------------------------------- subscriptions

    @staticmethod
    def _http_fetch(url: str) -> tuple[str, dict[str, str]]:
        req = urllib.request.Request(url, headers={"User-Agent": SUB_USER_AGENT, "Accept": "*/*"})  # noqa: S310
        try:
            with urllib.request.urlopen(req, timeout=SUB_FETCH_TIMEOUT) as resp:  # noqa: S310  # nosec B310
                body = resp.read(MAX_SUB_BYTES + 1)
                headers = {k.lower(): v for k, v in resp.headers.items()}
        except urllib.error.HTTPError as exc:
            raise PoolError(f"subscription server answered HTTP {exc.code}") from None
        except (urllib.error.URLError, OSError, TimeoutError) as exc:
            reason = getattr(exc, "reason", exc)
            raise PoolError(f"cannot fetch subscription: {reason}") from None
        if len(body) > MAX_SUB_BYTES:
            raise PoolError("subscription is larger than 5 MB")
        return body.decode("utf-8", errors="replace"), headers

    def add_subscription(self, data: dict[str, Any]) -> dict[str, Any]:
        url = _validate_sub_url(str(data.get("url") or ""))
        with self._lock:
            if len(self._subs) >= MAX_SUBSCRIPTIONS:
                raise PoolError(f"at most {MAX_SUBSCRIPTIONS} subscriptions")
            if any(s["url"] == url for s in self._subs.values()):
                raise PoolError("this subscription URL is already added")
            sid = f"sub-{secrets.token_hex(4)}"
            sub = {
                "id": sid,
                "name": clean_name(data.get("name"), urlsplit(url).hostname or "订阅"),
                "url": url,
                "auto_update_hours": max(0, min(168, int(data.get("auto_update_hours") or 0))),
                "enabled": True,
                "created_at": _now(),
                "updated_at": "",
                "last_error": "",
            }
            self._subs[sid] = sub
            self._save()
        try:
            result = self.refresh_subscription(sid)
        except PoolError:
            # First fetch failed: forget it so the same URL can be retried after fixing the cause.
            with self._lock:
                self._subs.pop(sid, None)
                self._save()
            self._changed()
            raise
        return {"subscription": self._sub_view(self._subs[sid]) if sid in self._subs else None, "result": result}

    def update_subscription(self, sid: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            sub = self._subs.get(sid)
            if not sub:
                raise PoolNotFound(f"subscription not found: {sid}")
            if "name" in data:
                sub["name"] = clean_name(data.get("name"), sub["name"])
            if data.get("url"):
                url = _validate_sub_url(str(data["url"]))
                if any(s["url"] == url and s["id"] != sid for s in self._subs.values()):
                    raise PoolError("this subscription URL is already added")
                sub["url"] = url
            if "auto_update_hours" in data:
                sub["auto_update_hours"] = max(0, min(168, int(data.get("auto_update_hours") or 0)))
            if "enabled" in data:
                sub["enabled"] = bool(data["enabled"])
            self._save()
            view = self._sub_view(sub)
        self._changed()
        return view

    def delete_subscription(self, sid: str) -> int:
        with self._lock:
            if sid not in self._subs:
                raise PoolNotFound(f"subscription not found: {sid}")
            del self._subs[sid]
            gone = [nid for nid, n in self._nodes.items() if n.get("source_id") == sid]
            for nid in gone:
                del self._nodes[nid]
            self._save()
        self._commit()
        return len(gone)

    def refresh_subscription(self, sid: str) -> dict[str, Any]:
        with self._lock:
            sub = self._subs.get(sid)
            if not sub:
                raise PoolNotFound(f"subscription not found: {sid}")
            url = sub["url"]
        try:
            text, headers = self._fetch(url)
            parsed = parse_subscription(text)
            if not parsed.nodes:
                raise PoolError("subscription contains no usable nodes")
            counts = self._merge(sid, parsed.nodes, replace=True)
        except (PoolError, ParseError) as exc:
            with self._lock:
                if sid in self._subs:
                    self._subs[sid]["last_error"] = str(exc)
                    self._subs[sid]["updated_at"] = _now()
                    self._save()
            self._changed()
            raise PoolError(str(exc)) from None
        result = {**counts, "skipped": len(parsed.skipped), "info_nodes": parsed.info_nodes, "format": parsed.fmt}
        with self._lock:
            if sid in self._subs:
                sub = self._subs[sid]
                sub["last_error"] = ""
                sub["updated_at"] = _now()
                sub["last_result"] = result
                sub["userinfo"] = parse_userinfo_header(headers.get("subscription-userinfo", ""))
                self._save()
        result["apply_error"] = self._commit()
        return result

    def refresh_due(self, now: float | None = None) -> list[str]:
        """Refresh subscriptions whose auto-update interval elapsed; called from the scheduler tick."""
        ts = now if now is not None else time.time()
        with self._lock:
            due = [
                s["id"]
                for s in self._subs.values()
                if s.get("enabled", True)
                and int(s.get("auto_update_hours") or 0) > 0
                and ts - _parse_iso(str(s.get("updated_at") or "")) >= int(s["auto_update_hours"]) * 3600
            ]
        done = []
        for sid in due:
            try:
                self.refresh_subscription(sid)
                done.append(sid)
            except (PoolError, PoolNotFound) as exc:
                log.warning("auto-update of subscription %s failed: %s", sid, exc)
                if self._on_alert:
                    name = self._subs.get(sid, {}).get("name", sid)
                    try:
                        self._on_alert(f"订阅自动更新失败 · {name}", str(exc))
                    except Exception as alert_exc:
                        log.warning("proxy pool alert hook failed: %s", alert_exc)
        return done

    # ---------------------------------------------------------------- manual import & nodes

    def import_text(self, text: str) -> dict[str, Any]:
        try:
            parsed = parse_subscription(text)
        except ParseError as exc:
            raise PoolError(str(exc)) from None
        if not parsed.nodes:
            reasons = sorted(set(parsed.skipped))[:3]
            raise PoolError("no usable nodes" + (f": {'; '.join(reasons)}" if reasons else ""))
        counts = self._merge(MANUAL_SOURCE, parsed.nodes, replace=False)
        result = {
            **counts,
            "skipped": len(parsed.skipped),
            "skip_reasons": sorted(set(parsed.skipped))[:5],
            "info_nodes": parsed.info_nodes,
            "format": parsed.fmt,
        }
        if counts["added"]:
            result["apply_error"] = self._commit()
        return result

    def update_node(self, nid: str, data: dict[str, Any]) -> dict[str, Any]:
        with self._lock:
            node = self._nodes.get(nid)
            if not node:
                raise PoolNotFound(f"node not found: {nid}")
            restart = False
            if "name" in data:
                node["name"] = clean_name(data.get("name"), node["name"])
                node["name_locked"] = True
            if "enabled" in data and bool(data["enabled"]) != node.get("enabled", True):
                node["enabled"] = bool(data["enabled"])
                restart = True
            self._save()
            view = self._node_view(node)
        if restart:
            self._commit()
        else:
            self._changed()
        return view

    def delete_nodes(self, ids: list[str]) -> int:
        with self._lock:
            gone = [nid for nid in ids if nid in self._nodes]
            for nid in gone:
                del self._nodes[nid]
            if gone:
                self._save()
        if gone:
            self._commit()
        return len(gone)

    def delete_failed(self) -> int:
        with self._lock:
            ids = [nid for nid, n in self._nodes.items() if isinstance(n.get("test"), dict) and not n["test"].get("ok")]
        return self.delete_nodes(ids)

    # ---------------------------------------------------------------- testing

    def test_nodes(self, ids: list[str] | None = None, *, background: bool = True) -> dict[str, Any]:
        if not self.runner or not self.runner.status().get("running"):
            raise PoolError("sing-box is not running; nothing to test")
        with self._lock:
            if self._testing:
                raise PoolError("a node test is already running")
            targets = [
                n for n in self._nodes.values() if n.get("enabled", True) and (not ids or n["id"] in ids)
            ]
            if not targets:
                raise PoolError("no enabled nodes to test")
            self._testing = True
        self._changed()

        def run() -> None:
            try:
                with ThreadPoolExecutor(max_workers=TEST_WORKERS) as pool:
                    for node, res in zip(targets, pool.map(lambda n: self._probe(self.node_url(n)), targets)):
                        res = {k: v for k, v in res.items() if k != "url"}
                        res["tested_at"] = _now()
                        with self._lock:
                            if node["id"] in self._nodes:
                                self._nodes[node["id"]]["test"] = res
                with self._lock:
                    self._save()
            finally:
                with self._lock:
                    self._testing = False
                self._changed()

        if background:
            threading.Thread(target=run, name="proxy-pool-test", daemon=True).start()
        else:
            run()
        return {"started": len(targets)}

    def start_auto_update(self, interval_seconds: float = 300.0) -> None:
        """Check subscriptions for due auto-updates on a background thread (network I/O stays off
        the task scheduler)."""
        if self._auto_thread and self._auto_thread.is_alive():
            return

        def loop() -> None:
            while not self._auto_stop.wait(interval_seconds):
                try:
                    self.refresh_due()
                except Exception as exc:
                    log.warning("subscription auto-update failed: %s", exc)

        self._auto_stop.clear()
        self._auto_thread = threading.Thread(target=loop, name="proxy-pool-auto-update", daemon=True)
        self._auto_thread.start()

    def shutdown(self) -> None:
        self._auto_stop.set()
        if self.runner:
            self.runner.shutdown()
