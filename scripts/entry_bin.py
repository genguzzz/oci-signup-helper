#!/usr/bin/env python3
"""Unified binary entrypoint for PyInstaller-packaged `oci-signup-helper`.

Usage:
  oci-signup-helper [--version] [--import-cards PATH]
  oci-signup-helper debug <live_debug args...>
"""

from __future__ import annotations

import sys


def main() -> int:
    args = sys.argv[1:]
    if args and args[0] == "debug":
        from tools.live_debug import main as debug_main

        sys.argv = [sys.argv[0], *args[1:]]
        return int(debug_main() or 0)

    from selfhost_helper.__main__ import main as panel_main

    return int(panel_main(args) or 0)


if __name__ == "__main__":
    raise SystemExit(main())
