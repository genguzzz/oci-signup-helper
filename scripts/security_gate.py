#!/usr/bin/env python3
"""Repository security & invariant gate (runs locally in pre-commit and in CI).

Checks:
  1. Zero JS evaluation (Evaluate / EvaluateHandle / AddInitScript / ExposeFunction / AddScriptTag)
     in the Go browser-automation packages; only the opt-in debug eval package is allowlisted
  2. Banned dangerous Go primitives (TLS verification disabled, shell -c command execution)
  3. Frontend XSS / tabnabbing invariants (no v-html, rel="noopener" on target="_blank")
  4. Leaked secrets / private keys in tracked or staged files

Standard library only, so the pre-commit hook needs nothing but python3.
"""

from __future__ import annotations

import argparse
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Directories (scanned recursively, *.go incl. tests; nested entries are listed so their
# existence is asserted too) that drive the live browser and must never
# run page JavaScript. Every listed path must exist: a rename must update this list, not silently
# drop the check.
AUTOMATION_ZERO_EVAL_DIRS = (
    "internal/browser",
    "internal/browser/human",
    "internal/browser/dom",
    "internal/captcha",
)

# Opt-in debug eval (the live debugger's eval_js); never imported by automation paths.
ZERO_EVAL_ALLOWLIST = ("internal/browser/dom/debugeval/",)

BANNED_AUTOMATION_CALLS = re.compile(r"\b(Evaluate|EvaluateHandle|AddInitScript|ExposeFunction|AddScriptTag|EvalOnSelector(?:All)?)\(")

# Dangerous Go primitives in non-test sources.
BANNED_GO_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("tls-bypass", re.compile(r"InsecureSkipVerify\s*:\s*true")),
    ("shell-injection", re.compile(r"exec\.Command(?:Context)?\([^)]*\"(?:/bin/)?(?:ba)?sh\"\s*,\s*\"-c\"")),
]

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
    "scripts/security_gate.py",
    "scripts/pr_review_bot.py",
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
    seen: set[Path] = set()
    for rel_dir in AUTOMATION_ZERO_EVAL_DIRS:
        d = ROOT / rel_dir
        if not d.is_dir():
            errors.append(f"[zero-eval] listed automation path {rel_dir}/ does not exist (update AUTOMATION_ZERO_EVAL_DIRS)")
            continue
        for p in sorted(d.rglob("*.go")):
            rel = p.relative_to(ROOT).as_posix()
            if p in seen or rel.startswith(ZERO_EVAL_ALLOWLIST):
                continue
            seen.add(p)
            for lineno, line in enumerate(p.read_text(encoding="utf-8", errors="ignore").splitlines(), 1):
                if line.strip().startswith("//"):
                    continue
                m = BANNED_AUTOMATION_CALLS.search(line)
                if m:
                    errors.append(f"[zero-eval] {rel}:{lineno} uses prohibited browser JS call `{m.group(1)}(`")


def _check_go(files: list[Path], errors: list[str]) -> None:
    for p in files:
        rel = p.relative_to(ROOT).as_posix()
        if p.suffix != ".go" or rel.endswith("_test.go"):
            continue
        for lineno, line in enumerate(p.read_text(encoding="utf-8", errors="ignore").splitlines(), 1):
            if line.strip().startswith("//"):
                continue
            for label, pat in BANNED_GO_PATTERNS:
                if pat.search(line):
                    errors.append(f"[{label}] {rel}:{lineno} matches a banned Go primitive")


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
    _check_go(files, errors)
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
