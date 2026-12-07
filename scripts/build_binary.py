#!/usr/bin/env python3
"""Build standalone Linux binary archive (`oci-signup-helper_<ver>_linux_<arch>.tar.gz`) + SHA-256 checksum."""

from __future__ import annotations

import argparse
import hashlib
import os
import platform
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def _detect_arch() -> str:
    machine = platform.machine().lower()
    if machine in ("x86_64", "amd64"):
        return "amd64"
    if machine in ("aarch64", "arm64"):
        return "arm64"
    raise RuntimeError(f"Unsupported architecture: {machine}")


def _sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def main() -> int:
    parser = argparse.ArgumentParser(description="Package oci-signup-helper into a standalone release binary.")
    parser.add_argument("--version", required=True, help="Release version tag (e.g. v1.1.0)")
    parser.add_argument("--arch", default="", help="Target arch label (amd64 or arm64; auto-detected if empty)")
    parser.add_argument("--out-dir", default="dist-release", help="Output directory for tarball and checksum")
    parser.add_argument(
        "--dev",
        action="store_true",
        help="Dev build for scripts/deploy_dev.sh: stop after dist/oci-signup-helper passes its version check",
    )
    args = parser.parse_args()

    version = args.version.strip()
    arch = args.arch.strip() or _detect_arch()
    out_dir = (ROOT / args.out_dir).resolve()
    out_dir.mkdir(parents=True, exist_ok=True)

    web_dist = ROOT / "web" / "dist"
    if not (web_dist / "index.html").is_file():
        raise SystemExit("ERROR: web/dist/index.html missing. Run `cd web && npm ci && npm run build` first.")

    # Stamp version into backend/_version.py during build
    ver_file = ROOT / "backend" / "_version.py"
    orig_ver = ver_file.read_text(encoding="utf-8")
    ver_file.write_text(
        f'"""Runtime version metadata (stamped during binary release builds)."""\n\n'
        f"__version__ = {version!r}\n",
        encoding="utf-8",
    )

    sep = ";" if os.name == "nt" else ":"
    pyinstaller_cmd = [
        sys.executable,
        "-m",
        "PyInstaller",
        "--noconfirm",
        "--clean",
        "--onefile",
        "--name",
        "oci-signup-helper",
        "--paths",
        str(ROOT),
        "--add-data",
        f"{web_dist}{sep}web/dist",
        "--collect-all",
        "patchright",
        "--collect-all",
        "cryptography",
        "--collect-all",
        "PIL",
        "--hidden-import",
        "backend.captcha_agent",
        "--hidden-import",
        "backend.mcp_captcha",
        "--hidden-import",
        "backend.live_debugger",
        "--hidden-import",
        "backend.net_errors",
        "--hidden-import",
        "tools.live_debug",
        str(ROOT / "scripts" / "entry_bin.py"),
    ]

    try:
        subprocess.run(pyinstaller_cmd, cwd=ROOT, check=True)
    finally:
        ver_file.write_text(orig_ver, encoding="utf-8")

    bin_path = ROOT / "dist" / "oci-signup-helper"
    if not bin_path.is_file():
        raise SystemExit(f"ERROR: expected compiled binary at {bin_path}")

    # Smoke-test compiled binary --version
    ver_out = subprocess.check_output([str(bin_path), "--version"], text=True).strip()
    if ver_out != version:
        raise SystemExit(f"ERROR: binary --version returned {ver_out!r}, expected {version!r}")
    if args.dev:
        print(f"dev binary {bin_path} ({version})")
        return 0

    pkg_name = f"oci-signup-helper_{version}_linux_{arch}"
    stage_dir = out_dir / pkg_name
    if stage_dir.exists():
        shutil.rmtree(stage_dir)
    stage_dir.mkdir(parents=True, exist_ok=True)
    dest_bin = stage_dir / "oci-signup-helper"
    shutil.copy2(bin_path, dest_bin)
    dest_bin.chmod(0o755)

    tar_path = out_dir / f"{pkg_name}.tar.gz"
    with tarfile.open(tar_path, "w:gz") as tf:
        tf.add(dest_bin, arcname=f"{pkg_name}/oci-signup-helper")
    shutil.rmtree(stage_dir)

    digest = _sha256_file(tar_path)
    sum_path = out_dir / f"checksums_{arch}.txt"
    sum_path.write_text(f"{digest}  {tar_path.name}\n", encoding="utf-8")
    print(f"Built {tar_path.name} ({tar_path.stat().st_size // 1024} KiB) sha256={digest}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
