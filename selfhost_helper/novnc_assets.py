"""Fast loading for the bundled noVNC viewer.

noVNC ships as ~50 small ES modules. A browser discovers them one import level at a
time and, with ``no-cache``, revalidates each one, so over a long round trip the viewer
spent 8-11 s just loading JavaScript before it opened the VNC connection.

Three fixes, all transparent to noVNC itself:

* Files are served under a content version (``/novnc/v/<version>/...``) and marked
  immutable, so a returning browser loads the viewer without a single request. The
  version changes whenever any file of the noVNC install changes, so a stale module
  can never be mixed with a new one.
* ``vnc.html`` gets ``<link rel="modulepreload">`` tags for its whole import graph, so a
  first visit fetches every module in parallel instead of level by level.
* Text files are sent gzip-compressed (~560 KB of JavaScript shrinks to about a quarter);
  the files never change while the panel runs, so each is compressed once.
"""

from __future__ import annotations

import gzip
import hashlib
import os
import posixpath
import re
import threading
from functools import lru_cache
from pathlib import Path

ENTRY_MODULE = "app/ui.js"
VERSION_LENGTH = 12
IMMUTABLE_CACHE = "public, max-age=31536000, immutable"
GZIP_TYPES = ("text/", "application/javascript", "application/json", "image/svg+xml")
GZIP_MIN_BYTES = 1024
_gzip_lock = threading.Lock()
_gzip_cache: dict[str, bytes] = {}
_IMPORT_RE = re.compile(r"""(?:\bimport|\bexport)\s*(?:[^'";]*?\bfrom\s*)?['"]([^'"]+\.js)['"]""")


@lru_cache(maxsize=4)
def asset_version(root: Path) -> str:
    """Short hash over every file's path, size and mtime under ``root`` ("" if missing)."""
    digest = hashlib.sha256()
    if not root.is_dir():
        return ""
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        for name in sorted(filenames):
            path = Path(dirpath) / name
            try:
                st = path.stat()
            except OSError:
                continue
            digest.update(f"{path.relative_to(root)}\0{st.st_size}\0{st.st_mtime_ns}\n".encode())
    return digest.hexdigest()[:VERSION_LENGTH]


@lru_cache(maxsize=4)
def module_graph(root: Path, entry: str = ENTRY_MODULE) -> tuple[str, ...]:
    """Every ES module reachable from ``entry`` by static imports, as paths relative to ``root``."""
    seen: list[str] = []
    stack = [entry]
    while stack:
        rel = stack.pop()
        if rel in seen:
            continue
        try:
            source = (root / rel).read_text(encoding="utf-8")
        except OSError:
            continue
        seen.append(rel)
        here = posixpath.dirname(rel)
        for spec in _IMPORT_RE.findall(source):
            if spec.startswith((".", "/")):
                target = posixpath.normpath(posixpath.join(here, spec)).lstrip("/")
                if not target.startswith(".."):
                    stack.append(target)
    return tuple(seen)


def with_module_preload(html: bytes, modules: tuple[str, ...]) -> bytes:
    """Insert ``<link rel="modulepreload">`` tags (relative URLs) before ``</head>``."""
    marker = b"</head>"
    if not modules or marker not in html:
        return html
    links = "".join(f'<link rel="modulepreload" href="{m}">' for m in modules).encode()
    return html.replace(marker, links + marker, 1)


def split_version(rel: str, version: str) -> tuple[str, bool]:
    """Strip a leading ``<version>/`` from ``rel``; True when it is the current version."""
    head, sep, rest = rel.partition("/")
    if sep and len(head) == VERSION_LENGTH and all(c in "0123456789abcdef" for c in head):
        return rest, head == version
    return rel, False


def gzipped(key: str, body: bytes) -> bytes:
    """gzip ``body`` once per ``key`` (path + ETag) and reuse the result."""
    with _gzip_lock:
        cached = _gzip_cache.get(key)
    if cached is None:
        cached = gzip.compress(body, compresslevel=6, mtime=0)
        with _gzip_lock:
            _gzip_cache[key] = cached
    return cached


def should_gzip(content_type: str, size: int, accept_encoding: str) -> bool:
    return (
        size >= GZIP_MIN_BYTES
        and content_type.startswith(GZIP_TYPES)
        and "gzip" in accept_encoding.lower()
    )
