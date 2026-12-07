#!/usr/bin/env python3
"""Repository security & invariant gate (runs locally in pre-commit and in CI).

Checks:
  1. Zero JS evaluation (.evaluate / add_init_script / add_script_tag) in automation modules
  2. Banned dangerous Python primitives (exec, eval, shell=True, pickle, unverified SSL)
  3. Frontend XSS / tabnabbing invariants (no v-html, rel="noopener" on target="_blank")
  4. Leaked secrets / private keys in tracked or staged files
"""

from __future__ import annotations

import argparse
import ast
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

AUTOMATION_ZERO_EVAL_FILES = (
    "backend/browser_engine.py",
    "backend/captcha_solver.py",
    "backend/human_input.py",
)

BANNED_AUTOMATION_CALLS = (
    ".evaluate(",
    ".evaluate_handle(",
    ".add_init_script(",
    ".add_script_tag(",
    "eval_on_selector",
)

SECRET_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("Private Key Header", re.compile(r"-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----")),
    ("GitHub Classic PAT", re.compile(r"\bgh[pousr]_[A-Za-z0-9]{20,}\b")),
    ("GitHub Fine-Grained PAT", re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}\b")),
    ("AWS Access Key ID", re.compile(r"\bAKIA[0-9A-Z]{16}\b")),
    ("OpenAI / Anthropic Secret Key", re.compile(r"\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{24,}\b")),
    ("Slack Token", re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{16,}\b")),
]

# Files where synthetic secret patterns are intentionally tested or detected
SECRET_SCAN_IGNORE = {
    "tests/test_security.py",
    "scripts/security_gate.py",
    "scripts/pr_review_bot.py",
    "backend/privacy.py",
}


def _git_files(staged: bool) -> list[Path]:
    cmd = ["git", "diff", "--cached", "--name-only", "--diff-filter=ACMR"] if staged else ["git", "ls-files"]
    out = subprocess.check_output(cmd, cwd=ROOT, text=True)
    files: list[Path] = []
    for line in out.splitlines():
        rel = line.strip()
        if not rel:
            continue
        p = ROOT / rel
        if p.is_file():
            files.append(p)
    return files


def _check_zero_eval(errors: list[str]) -> None:
    for rel in AUTOMATION_ZERO_EVAL_FILES:
        p = ROOT / rel
        if not p.is_file():
            continue
        text = p.read_text(encoding="utf-8", errors="ignore")
        for lineno, line in enumerate(text.splitlines(), 1):
            stripped = line.strip()
            if stripped.startswith("#"):
                continue
            for banned in BANNED_AUTOMATION_CALLS:
                if banned in line:
                    errors.append(f"[zero-eval] {rel}:{lineno} uses prohibited browser JS call `{banned}`")


def _check_python_ast(files: list[Path], errors: list[str]) -> None:
    for p in files:
        if p.suffix != ".py":
            continue
        rel = p.relative_to(ROOT).as_posix()
        if rel.startswith("tests/") or rel in ("scripts/security_gate.py", "scripts/pr_review_bot.py"):
            continue
        src = p.read_text(encoding="utf-8", errors="ignore")
        try:
            tree = ast.parse(src, filename=rel)
        except SyntaxError as exc:
            errors.append(f"[syntax] {rel}:{exc.lineno} SyntaxError: {exc.msg}")
            continue
        for node in ast.walk(tree):
            if isinstance(node, ast.Call):
                # Ban bare exec() / eval()
                if isinstance(node.func, ast.Name) and node.func.id in ("exec", "eval"):
                    errors.append(f"[unsafe-exec] {rel}:{node.lineno} calls `{node.func.id}()`")
                # Ban subprocess(..., shell=True)
                for kw in node.keywords:
                    if kw.arg == "shell" and isinstance(kw.value, ast.Constant) and kw.value.value is True:
                        errors.append(f"[shell-injection] {rel}:{node.lineno} passes `shell=True`")
                    if kw.arg == "verify" and isinstance(kw.value, ast.Constant) and kw.value.value is False:
                        errors.append(f"[tls-bypass] {rel}:{node.lineno} disables TLS verification (`verify=False`)")
                # Ban pickle.load / pickle.loads / _create_unverified_context
                if isinstance(node.func, ast.Attribute):
                    if node.func.attr in ("loads", "load") and isinstance(node.func.value, ast.Name) and node.func.value.id == "pickle":
                        errors.append(f"[unsafe-deser] {rel}:{node.lineno} uses `pickle.{node.func.attr}()`")
                    if node.func.attr == "_create_unverified_context":
                        errors.append(f"[tls-bypass] {rel}:{node.lineno} uses `_create_unverified_context`")


def _check_frontend(files: list[Path], errors: list[str]) -> None:
    for p in files:
        rel = p.relative_to(ROOT).as_posix()
        if not rel.startswith("web/src/") or p.suffix not in (".vue", ".ts", ".tsx", ".js"):
            continue
        text = p.read_text(encoding="utf-8", errors="ignore")
        for lineno, line in enumerate(text.splitlines(), 1):
            if "v-html" in line:
                errors.append(f"[xss] {rel}:{lineno} uses `v-html` (prohibited)")
            if 'target="_blank"' in line or "target='_blank'" in line:
                # Check same line or neighboring lines for noopener
                window = "\n".join(text.splitlines()[max(0, lineno - 3) : lineno + 3])
                if "noopener" not in window:
                    errors.append(f"[tabnabbing] {rel}:{lineno} uses target=\"_blank\" without rel=\"noopener noreferrer\"")


def _check_secrets(files: list[Path], errors: list[str]) -> None:
    for p in files:
        rel = p.relative_to(ROOT).as_posix()
        if rel in SECRET_SCAN_IGNORE or p.suffix in (".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".lock"):
            continue
        if rel.endswith("package-lock.json"):
            continue
        try:
            text = p.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue
        for lineno, line in enumerate(text.splitlines(), 1):
            for label, pat in SECRET_PATTERNS:
                if pat.search(line):
                    errors.append(f"[secret-leak] {rel}:{lineno} matches {label}")


def main() -> int:
    parser = argparse.ArgumentParser(description="Run repository security invariants gate.")
    parser.add_argument("--staged", action="store_true", help="Inspect only git-staged files (for pre-commit hook)")
    args = parser.parse_args()

    files = _git_files(staged=args.staged)
    errors: list[str] = []

    _check_zero_eval(errors)
    _check_python_ast(files, errors)
    _check_frontend(files, errors)
    _check_secrets(files, errors)

    if errors:
        print("SECURITY GATE FAILED:", file=sys.stderr)
        for err in errors:
            print(f"  - {err}", file=sys.stderr)
        return 1

    print(f"Security gate passed ({len(files)} files checked).")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
