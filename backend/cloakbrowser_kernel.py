"""CloakBrowser (https://github.com/CloakHQ/CloakBrowser) stealth Chromium kernel manager.

Downloads, verifies (SHA256SUMS), and caches the open-source C++-patched CloakBrowser
Chromium binary into ``<data_dir>/browsers/cloakbrowser/<tag>/`` on demand, and builds
the matching stealth launch arguments (`--fingerprint=<seed>`, `--fingerprint-platform=...`,
`ignore_default_args`) for Patchright/Playwright.
"""

from __future__ import annotations

import hashlib
import logging
import os
import platform
import random
import re
import shutil
import stat
import sys
import tarfile
import tempfile
import threading
import urllib.request
from pathlib import Path

log = logging.getLogger("backend.cloakbrowser")

CLOAKBROWSER_REPO = "CloakHQ/CloakBrowser"

# Open-source (license-free) CloakBrowser Linux releases with verified SHA256SUMS
DEFAULT_TAGS: dict[str, str] = {
    "linux-x64": "chromium-v146.0.7680.177.5",
    "linux-arm64": "chromium-v146.0.7680.177.4",
}

IGNORE_DEFAULT_ARGS: list[str] = [
    "--enable-automation",
    "--enable-unsafe-swiftshader",
]

SEED_MIN = 10000
SEED_MAX = 99999
VALID_TAG_RE = re.compile(r"^[A-Za-z0-9._-]{4,80}$")

_download_lock = threading.Lock()


def detect_platform_tag() -> str:
    """Return CloakBrowser asset platform tag (e.g. ``linux-x64``, ``linux-arm64``) or empty."""
    sys_name = platform.system()
    mach = platform.machine().lower()
    if sys_name == "Linux":
        if mach in ("x86_64", "amd64"):
            return "linux-x64"
        if mach in ("aarch64", "arm64"):
            return "linux-arm64"
    return ""


VALID_FP_PLATFORMS = ("windows", "macos", "linux")


def cloakbrowser_launch_options(seed: int | None = None) -> tuple[list[str], list[str], int]:
    """Return (stealth_args, ignore_default_args, seed) for CloakBrowser stealth Chromium."""
    actual_seed = int(seed) if seed is not None else random.randint(SEED_MIN, SEED_MAX)  # noqa: S311
    env_plat = os.environ.get("SELFHOST_FINGERPRINT_PLATFORM", "").strip().lower()
    if env_plat in VALID_FP_PLATFORMS:
        fp_platform = env_plat
    else:
        fp_platform = "macos" if sys.platform == "darwin" else "windows"
    stealth_args = [
        f"--fingerprint={actual_seed}",
        f"--fingerprint-platform={fp_platform}",
        "--webrtc-ip-handling-policy=disable_non_proxied_udp",
        "--force-webrtc-ip-handling-policy",
    ]
    return stealth_args, list(IGNORE_DEFAULT_ARGS), actual_seed


def _parse_sha256sums(text: str, filename: str) -> str:
    for line in (text or "").splitlines():
        line = line.strip()
        if not line or "=" in line:
            continue
        parts = line.split()
        if len(parts) >= 2 and parts[-1].lstrip("*") == filename:
            digest = parts[0].lower()
            if re.fullmatch(r"[0-9a-f]{64}", digest):
                return digest
    return ""


def _safe_extract_tar_gz(archive_path: Path, dest_dir: Path) -> None:
    """Safely extract tar.gz into dest_dir while rejecting path traversal or escaping links."""
    dest_resolved = dest_dir.resolve()
    with tarfile.open(archive_path, "r:gz") as tf:
        for member in tf.getmembers():
            name = member.name
            if not name or name.startswith("/") or ".." in Path(name).parts:
                raise ValueError(f"Unsafe tar member path: {name!r}")
            target = (dest_resolved / name).resolve()
            if not target.is_relative_to(dest_resolved):
                raise ValueError(f"Tar member escapes destination: {name!r}")
            if member.issym() or member.islnk():
                link_target = Path(member.linkname)
                if link_target.is_absolute():
                    raise ValueError(f"Unsafe absolute symlink in tar: {name!r} -> {member.linkname!r}")
                resolved_link = (target.parent / link_target).resolve()
                if not resolved_link.is_relative_to(dest_resolved):
                    raise ValueError(f"Symlink escapes destination: {name!r} -> {member.linkname!r}")
        tf.extractall(dest_resolved, filter="data")  # noqa: S202


def _find_chrome_binary(root: Path) -> Path | None:
    if not root.is_dir():
        return None
    direct = root / "chrome"
    if direct.is_file():
        return direct
    for depth1 in root.iterdir():
        if depth1.is_dir():
            cand = depth1 / "chrome"
            if cand.is_file():
                return cand
    return None


def _http_get_bytes(url: str, timeout: float = 30.0) -> bytes:
    if not url.startswith("https://"):
        raise ValueError(f"Refusing non-HTTPS download URL: {url}")
    req = urllib.request.Request(url, headers={"User-Agent": "oci-signup-helper/cloakbrowser"})  # noqa: S310
    with urllib.request.urlopen(req, timeout=timeout) as resp:  # noqa: S310  # nosec B310
        return resp.read()


def _http_download_file(url: str, dest: Path, timeout: float = 300.0) -> str:
    if not url.startswith("https://"):
        raise ValueError(f"Refusing non-HTTPS download URL: {url}")
    req = urllib.request.Request(url, headers={"User-Agent": "oci-signup-helper/cloakbrowser"})  # noqa: S310
    h = hashlib.sha256()
    with urllib.request.urlopen(req, timeout=timeout) as resp, open(dest, "wb") as out:  # noqa: S310  # nosec B310
        while True:
            chunk = resp.read(256 * 1024)
            if not chunk:
                break
            h.update(chunk)
            out.write(chunk)
    return h.hexdigest()


def ensure_cloakbrowser_binary(
    data_dir: Path | None = None,
    *,
    tag: str = "",
    mirror: str = "",
    allow_download: bool = True,
) -> Path | None:
    """Return path to cached/verified CloakBrowser Chromium executable, downloading once if needed."""
    explicit = os.environ.get("SELFHOST_CLOAKBROWSER_PATH", "").strip()
    if explicit:
        p = Path(explicit)
        if p.is_file() and os.access(p, os.X_OK):
            return p

    plat = detect_platform_tag()
    if not plat:
        log.info("CloakBrowser auto-download unsupported on %s/%s", platform.system(), platform.machine())
        return None

    chosen_tag = (tag or os.environ.get("SELFHOST_CLOAKBROWSER_TAG", "") or DEFAULT_TAGS.get(plat, "")).strip()
    if not chosen_tag or not VALID_TAG_RE.fullmatch(chosen_tag):
        log.warning("Invalid CloakBrowser release tag: %r", chosen_tag)
        return None

    base_dir = (data_dir or Path(os.environ.get("SELFHOST_DATA_DIR", "/data"))) / "browsers" / "cloakbrowser"
    install_dir = base_dir / chosen_tag

    cached = _find_chrome_binary(install_dir)
    if cached is not None and os.access(cached, os.X_OK):
        return cached

    if not allow_download:
        return None

    with _download_lock:
        # Re-check after acquiring lock
        cached = _find_chrome_binary(install_dir)
        if cached is not None and os.access(cached, os.X_OK):
            return cached

        base_dir.mkdir(parents=True, exist_ok=True)
        archive_name = f"cloakbrowser-{plat}.tar.gz"
        direct_base = f"https://github.com/{CLOAKBROWSER_REPO}/releases/download/{chosen_tag}"
        clean_mirror = (mirror or os.environ.get("SELFHOST_MIRROR", "")).strip()
        if clean_mirror and not clean_mirror.startswith("https://"):
            log.warning("Ignoring non-HTTPS SELFHOST_MIRROR for CloakBrowser download")
            clean_mirror = ""
        download_base = f"{clean_mirror}{direct_base}" if clean_mirror else direct_base

        tmp_dir = Path(tempfile.mkdtemp(prefix=".cb-dl-", dir=str(base_dir)))
        try:
            log.info("Downloading CloakBrowser %s (%s)...", chosen_tag, plat)
            # Prefer SHA256SUMS directly from github.com so a mirror cannot forge both binary & hash
            try:
                sums_text = _http_get_bytes(f"{direct_base}/SHA256SUMS", timeout=25.0).decode("utf-8", errors="replace")
            except Exception:
                if not clean_mirror:
                    raise
                sums_text = _http_get_bytes(f"{download_base}/SHA256SUMS", timeout=25.0).decode("utf-8", errors="replace")

            expected_sha = _parse_sha256sums(sums_text, archive_name)
            if not expected_sha:
                raise RuntimeError(f"SHA256SUMS missing entry for {archive_name}")

            archive_path = tmp_dir / archive_name
            actual_sha = _http_download_file(f"{download_base}/{archive_name}", archive_path, timeout=300.0)
            if actual_sha.lower() != expected_sha.lower():
                raise RuntimeError(
                    f"CloakBrowser checksum mismatch for {archive_name}: expected {expected_sha}, got {actual_sha}"
                )

            extract_dir = tmp_dir / "extracted"
            extract_dir.mkdir(parents=True, exist_ok=True)
            _safe_extract_tar_gz(archive_path, extract_dir)
            archive_path.unlink(missing_ok=True)

            chrome_bin = _find_chrome_binary(extract_dir)
            if chrome_bin is None:
                raise RuntimeError(f"CloakBrowser archive {archive_name} did not contain 'chrome' binary")

            # Ensure executable permissions
            chrome_bin.chmod(chrome_bin.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

            if install_dir.exists():
                shutil.rmtree(install_dir, ignore_errors=True)
            extract_dir.rename(install_dir)
            final_bin = _find_chrome_binary(install_dir)
            log.info("CloakBrowser %s verified & cached at %s", chosen_tag, final_bin)
            return final_bin
        except Exception as exc:
            log.warning("Failed to install CloakBrowser %s (%s): %s", chosen_tag, plat, exc)
            return None
        finally:
            shutil.rmtree(tmp_dir, ignore_errors=True)
