"""Content-versioned, immutable noVNC files and module preload for vnc.html."""

from __future__ import annotations

from pathlib import Path

from selfhost_helper import novnc_assets


def _tree(root: Path) -> None:
    (root / "app").mkdir(parents=True)
    (root / "core" / "util").mkdir(parents=True)
    (root / "vnc.html").write_text("<html><head><title>x</title></head><body></body></html>")
    (root / "app" / "ui.js").write_text(
        "import * as Log from '../core/util/logging.js';\nimport RFB from \"../core/rfb.js\";\n"
    )
    (root / "core" / "rfb.js").write_text("import { a } from './util/logging.js';\nexport { b } from './util/int.js';\n")
    (root / "core" / "util" / "logging.js").write_text("export const a = 1;\n")
    (root / "core" / "util" / "int.js").write_text("export const b = 2;\n")
    (root / "core" / "unused.js").write_text("export const c = 3;\n")


def test_module_graph_follows_static_imports_only(tmp_path: Path) -> None:
    _tree(tmp_path)
    graph = novnc_assets.module_graph(tmp_path)
    assert set(graph) == {"app/ui.js", "core/rfb.js", "core/util/logging.js", "core/util/int.js"}


def test_preload_links_go_before_head_end(tmp_path: Path) -> None:
    html = b"<html><head><title>x</title></head><body></body></html>"
    out = novnc_assets.with_module_preload(html, ("app/ui.js", "core/rfb.js"))
    assert out == (
        b'<html><head><title>x</title><link rel="modulepreload" href="app/ui.js">'
        b'<link rel="modulepreload" href="core/rfb.js"></head><body></body></html>'
    )
    assert novnc_assets.with_module_preload(b"<p>no head</p>", ("a.js",)) == b"<p>no head</p>"


def test_version_changes_when_a_file_changes(tmp_path: Path) -> None:
    _tree(tmp_path)
    first = novnc_assets.asset_version(tmp_path)
    assert len(first) == novnc_assets.VERSION_LENGTH
    novnc_assets.asset_version.cache_clear()
    (tmp_path / "core" / "rfb.js").write_text("changed and longer\n")
    assert novnc_assets.asset_version(tmp_path) != first
    novnc_assets.asset_version.cache_clear()
    assert novnc_assets.asset_version(tmp_path / "missing") == ""


def test_split_version_marks_only_the_current_version_immutable() -> None:
    assert novnc_assets.split_version("abcdef012345/app/ui.js", "abcdef012345") == ("app/ui.js", True)
    assert novnc_assets.split_version("0123456789ab/app/ui.js", "abcdef012345") == ("app/ui.js", False)
    assert novnc_assets.split_version("app/ui.js", "abcdef012345") == ("app/ui.js", False)
    assert novnc_assets.split_version("vnc.html", "abcdef012345") == ("vnc.html", False)


def test_gzip_only_text_over_threshold_when_accepted() -> None:
    assert novnc_assets.should_gzip("text/javascript", 4096, "gzip, deflate, br") is True
    assert novnc_assets.should_gzip("text/javascript", 100, "gzip") is False
    assert novnc_assets.should_gzip("image/png", 4096, "gzip") is False
    assert novnc_assets.should_gzip("text/css", 4096, "") is False


def test_gzipped_round_trips_and_is_reused() -> None:
    import gzip

    body = b"export const a = 1;\n" * 200
    first = novnc_assets.gzipped("t/a.js\0etag", body)
    assert gzip.decompress(first) == body
    assert novnc_assets.gzipped("t/a.js\0etag", b"ignored") is first
