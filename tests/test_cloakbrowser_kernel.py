"""Unit tests for CloakBrowser stealth Chromium kernel manager."""

from __future__ import annotations

import hashlib
import io
import tarfile
from pathlib import Path

import pytest

from selfhost_helper import cloakbrowser_kernel as cb


def test_cloakbrowser_launch_options_and_sha_parsing() -> None:
    args, ignore, seed = cb.cloakbrowser_launch_options(seed=42424)
    assert seed == 42424
    assert "--fingerprint=42424" in args
    assert any(a.startswith("--fingerprint-platform=") for a in args)
    assert "--enable-automation" in ignore
    assert "--enable-unsafe-swiftshader" in ignore

    sample = (
        "version=146.0.7680.177.5\n"
        "4a12bcde95fa1bb1beef2b41ab5e5c27c36be78e3be3d0dac8c64d705216670e  cloakbrowser-linux-x64.tar.gz\n"
    )
    assert (
        cb._parse_sha256sums(sample, "cloakbrowser-linux-x64.tar.gz")
        == "4a12bcde95fa1bb1beef2b41ab5e5c27c36be78e3be3d0dac8c64d705216670e"
    )
    assert cb._parse_sha256sums(sample, "missing.tar.gz") == ""


def test_safe_extract_rejects_path_traversal(tmp_path: Path) -> None:
    bad_tar = tmp_path / "evil.tar.gz"
    with tarfile.open(bad_tar, "w:gz") as tf:
        info = tarfile.TarInfo("../escape.txt")
        data = b"pwn"
        info.size = len(data)
        tf.addfile(info, io.BytesIO(data))

    out_dir = tmp_path / "out"
    out_dir.mkdir()
    with pytest.raises(ValueError, match="Unsafe tar member path"):
        cb._safe_extract_tar_gz(bad_tar, out_dir)


def test_ensure_cloakbrowser_binary_downloads_verifies_and_caches(monkeypatch, tmp_path: Path) -> None:
    monkeypatch.delenv("SELFHOST_CLOAKBROWSER_PATH", raising=False)
    monkeypatch.setattr(cb, "detect_platform_tag", lambda: "linux-x64")

    # Build a valid tar.gz containing a dummy executable chrome binary
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tf:
        payload = b"#!/bin/sh\necho Chromium 146\n"
        info = tarfile.TarInfo("chrome")
        info.size = len(payload)
        info.mode = 0o755
        tf.addfile(info, io.BytesIO(payload))
    tar_bytes = buf.getvalue()
    digest = hashlib.sha256(tar_bytes).hexdigest()

    monkeypatch.setattr(
        cb,
        "_http_get_bytes",
        lambda url, timeout=30.0: f"{digest}  cloakbrowser-linux-x64.tar.gz\n".encode(),
    )

    def fake_download(url: str, dest: Path, timeout: float = 300.0) -> str:
        dest.write_bytes(tar_bytes)
        return digest

    monkeypatch.setattr(cb, "_http_download_file", fake_download)

    p1 = cb.ensure_cloakbrowser_binary(tmp_path, tag="chromium-v146.0.7680.177.5")
    assert p1 is not None
    assert p1.name == "chrome"
    assert p1.is_file()

    # Second call hits local cache without downloading again
    monkeypatch.setattr(cb, "_http_download_file", lambda *a, **kw: (_ for _ in ()).throw(AssertionError("should be cached")))
    p2 = cb.ensure_cloakbrowser_binary(tmp_path, tag="chromium-v146.0.7680.177.5")
    assert p2 == p1
