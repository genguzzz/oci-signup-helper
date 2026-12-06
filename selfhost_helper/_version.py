"""Runtime version metadata (stamped during binary release builds)."""

from __future__ import annotations

import os

__version__ = os.environ.get("SELFHOST_BUILD_VERSION", "dev")
