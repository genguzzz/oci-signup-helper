#!/usr/bin/env python3
"""Unified binary entrypoint for PyInstaller-packaged `oci-signup-helper`.

Usage:
  oci-signup-helper [--version] [--import-cards PATH]
  oci-signup-helper debug <live_debug args...>
"""

from __future__ import annotations

import importlib.machinery
import os
import sys
from pathlib import Path

DEV_SRC_PACKAGES = ("backend", "tools")


class _DevSrcFinder:
    """Load the app's own packages from a dev source overlay; everything else stays in the bundle."""

    def __init__(self, root: Path) -> None:
        self.root = str(root)

    def find_spec(self, name: str, path: object = None, target: object = None) -> object:
        if name in DEV_SRC_PACKAGES:
            return importlib.machinery.PathFinder.find_spec(name, [self.root])
        return None  # submodules follow the package's __path__ into the overlay


def _use_dev_overlay() -> None:
    """Dev deploys (scripts/deploy_dev.sh) drop changed source next to the binary instead of
    rebuilding it. The overlay applies only while <bin>.version still names the binary it was
    made for, so installing any other binary (a release, a full dev build) ignores it."""
    if not getattr(sys, "frozen", False):
        return
    exe = Path(sys.executable).resolve()
    root = exe.parent / "dev-src"
    try:
        base = (root / "BASE").read_text(encoding="utf-8").strip()
        current = Path(f"{exe}.version").read_text(encoding="utf-8").strip()
    except OSError:
        return
    if not base or base != current or not (root / "backend").is_dir():
        return
    sys.meta_path.insert(0, _DevSrcFinder(root))
    if (root / "web" / "dist" / "index.html").is_file():
        os.environ["SELFHOST_WEB_DIST"] = str(root / "web" / "dist")


def main() -> int:
    _use_dev_overlay()
    args = sys.argv[1:]
    if args and args[0] == "debug":
        from tools.live_debug import main as debug_main

        sys.argv = [sys.argv[0], *args[1:]]
        return int(debug_main() or 0)

    from backend.__main__ import main as panel_main

    return int(panel_main(args) or 0)


if __name__ == "__main__":
    raise SystemExit(main())
