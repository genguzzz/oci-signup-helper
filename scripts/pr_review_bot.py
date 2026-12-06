#!/usr/bin/env python3
"""Automated MR / PR Review Bot analyzer.

Inspects a pull request diff (base..head), classifies touched subsystems, detects
high-risk security patterns, verifies Conventional Commit PR title & test coverage,
and writes a structured Markdown review comment.
"""

from __future__ import annotations

import argparse
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
MARKER = "<!-- oci-signup-helper-mr-bot -->"

CONVENTIONAL_TITLE_RE = re.compile(
    r"^(feat|fix|security|refactor|perf|test|docs|ci|chore|build|revert)(\([a-z0-9_./-]+\))?(!)?: .+"
)

SECURITY_CRITICAL_PATHS = (
    "selfhost_helper/server.py",
    "selfhost_helper/store.py",
    "selfhost_helper/cards.py",
    "selfhost_helper/resources.py",
    "selfhost_helper/live_debugger.py",
    "selfhost_helper/config.py",
    "selfhost_helper/privacy.py",
    "Dockerfile",
    "deploy/docker-entrypoint.sh",
    ".github/workflows/",
)

BLOCKING_ADDED_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("Arbitrary Python execution (`exec`/`eval`)", re.compile(r"\b(?:exec|eval)\s*\(")),
    ("Shell command injection risk (`shell=True`)", re.compile(r"\bshell\s*=\s*True\b")),
    ("Unsafe deserialization (`pickle.load/loads`)", re.compile(r"\bpickle\.loads?\s*\(")),
    ("TLS verification bypass (`verify=False`)", re.compile(r"\bverify\s*=\s*False\b")),
    ("Vue raw HTML injection (`v-html`)", re.compile(r"\bv-html\b")),
    ("Private key material in diff", re.compile(r"-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----")),
    ("Potential API/PAT token in diff", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:proj-|ant-)?[A-Za-z0-9_-]{24,}|AKIA[0-9A-Z]{16})\b")),
]

BLOCKING_SCAN_IGNORE = {
    "tests/test_security.py",
    "scripts/security_gate.py",
    "scripts/pr_review_bot.py",
    "selfhost_helper/privacy.py",
}


def _git(*args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True)


def _classify(files: list[str]) -> list[str]:
    areas: list[str] = []
    checks = [
        ("Auth / HTTP / Proxy", lambda f: f in ("selfhost_helper/server.py", "selfhost_helper/config.py")),
        ("Vault / Crypto / Privacy", lambda f: f in ("selfhost_helper/store.py", "selfhost_helper/cards.py", "selfhost_helper/resources.py", "selfhost_helper/privacy.py")),
        ("Browser Automation / Captcha", lambda f: f in ("selfhost_helper/browser_engine.py", "selfhost_helper/browser_manager.py", "selfhost_helper/captcha_solver.py", "selfhost_helper/captcha_agent.py", "selfhost_helper/live_debugger.py")),
        ("Engine / Scheduler / Mail", lambda f: f in ("selfhost_helper/engine.py", "selfhost_helper/scheduler.py", "selfhost_helper/mail_locator.py")),
        ("Frontend SPA (Vue/TS)", lambda f: f.startswith("web/")),
        ("Docker / Deploy", lambda f: f == "Dockerfile" or f.startswith("deploy/") or f.startswith("docker-compose")),
        ("CI / Security Gates", lambda f: f.startswith(".github/") or f.startswith(".githooks/") or f.startswith("scripts/")),
        ("Tests", lambda f: f.startswith("tests/") or f.endswith(".test.ts")),
        ("Docs / Governance", lambda f: f.endswith(".md") or f == "LICENSE"),
    ]
    for label, pred in checks:
        if any(pred(f) for f in files):
            areas.append(label)
    return areas or ["General"]


def _parse_numstat(base: str, head: str) -> tuple[list[str], int, int]:
    out = _git("diff", "--numstat", f"{base}...{head}")
    files: list[str] = []
    added = 0
    deleted = 0
    for line in out.splitlines():
        parts = line.split("\t")
        if len(parts) < 3:
            continue
        a_s, d_s, path = parts[0], parts[1], parts[2]
        files.append(path)
        if a_s.isdigit():
            added += int(a_s)
        if d_s.isdigit():
            deleted += int(d_s)
    return files, added, deleted


def _scan_added_lines(base: str, head: str) -> list[str]:
    diff = _git("diff", "--unified=0", f"{base}...{head}")
    findings: list[str] = []
    cur_file = ""
    for line in diff.splitlines():
        if line.startswith("+++ b/"):
            cur_file = line[6:].strip()
            continue
        if not line.startswith("+") or line.startswith("+++"):
            continue
        if cur_file in BLOCKING_SCAN_IGNORE or cur_file.startswith("tests/"):
            continue
        added_text = line[1:]
        if cur_file in ("selfhost_helper/browser_engine.py", "selfhost_helper/captcha_solver.py"):
            for banned in (".evaluate(", ".evaluate_handle(", ".add_init_script(", ".add_script_tag("):
                if banned in added_text and not added_text.strip().startswith("#"):
                    findings.append(f"`{cur_file}` introduces prohibited automation JS call `{banned}`")
        for label, pat in BLOCKING_ADDED_PATTERNS:
            if pat.search(added_text) and not added_text.strip().startswith("#"):
                findings.append(f"`{cur_file}`: {label}")
    # Deduplicate preserving order
    return list(dict.fromkeys(findings))


def main() -> int:
    parser = argparse.ArgumentParser(description="Generate MR/PR Bot security & quality review report.")
    parser.add_argument("--base", required=True, help="Base commit SHA or ref")
    parser.add_argument("--head", required=True, help="Head commit SHA or ref")
    parser.add_argument("--title", default="", help="Pull request title")
    parser.add_argument("--out", default="", help="Write Markdown report to this file")
    args = parser.parse_args()

    files, added, deleted = _parse_numstat(args.base, args.head)
    areas = _classify(files)
    blockers = _scan_added_lines(args.base, args.head)
    warnings: list[str] = []

    if args.title and not CONVENTIONAL_TITLE_RE.match(args.title.strip()):
        warnings.append(
            f"PR title `{args.title.strip()}` does not follow Conventional Commits (`feat|fix|security|ci|chore|docs|refactor|test(scope): summary`)."
        )

    touched_critical = [f for f in files if any(f == p or f.startswith(p) for p in SECURITY_CRITICAL_PATHS)]
    if touched_critical:
        warnings.append(
            "Security-critical files modified (require thorough manual security review): "
            + ", ".join(f"`{f}`" for f in touched_critical[:8])
        )

    touched_src = [f for f in files if f.startswith("selfhost_helper/") or f.startswith("web/src/")]
    touched_tests = [f for f in files if f.startswith("tests/") or f.endswith(".test.ts")]
    if touched_src and not touched_tests:
        warnings.append("Source files changed without corresponding unit/security test updates (`tests/` or `*.test.ts`).")

    if added + deleted > 800:
        warnings.append(f"Large diff (`+{added} / -{deleted}` lines across {len(files)} files). Consider splitting into smaller PRs.")

    # Also run full security_gate.py
    gate_proc = subprocess.run(
        [sys.executable, str(ROOT / "scripts" / "security_gate.py")],
        cwd=ROOT,
        capture_output=True,
        text=True,
    )
    if gate_proc.returncode != 0:
        for line in gate_proc.stderr.splitlines():
            line = line.strip()
            if line.startswith("- "):
                blockers.append(f"Security gate: {line[2:]}")

    status_badge = "PASS" if not blockers else "BLOCKED"
    status_icon = "✅" if not blockers else "🛑"
    risk_level = "HIGH" if blockers or touched_critical else ("MEDIUM" if warnings else "LOW")

    md_lines = [
        MARKER,
        f"## {status_icon} MR Review Bot — `{status_badge}` (Risk: `{risk_level}`)",
        "",
        "| Metric | Value |",
        "|---|---|",
        f"| **Changed Files** | `{len(files)}` (`+{added}` / `-{deleted}`) |",
        f"| **Impacted Areas** | {', '.join(f'`{a}`' for a in areas)} |",
        f"| **Security Invariants Gate** | {'✅ Passed' if gate_proc.returncode == 0 else '❌ Failed'} |",
        f"| **Blocking Findings** | `{len(blockers)}` |",
        f"| **Review Advisories** | `{len(warnings)}` |",
        "",
    ]

    if blockers:
        md_lines.append("### 🛑 Blocking Policy Violations")
        for b in blockers:
            md_lines.append(f"- {b}")
        md_lines.append("")

    if warnings:
        md_lines.append("### ⚠️ Review Advisories")
        for w in warnings:
            md_lines.append(f"- {w}")
        md_lines.append("")

    if not blockers and not warnings:
        md_lines.append("### ✅ Automated Review Summary")
        md_lines.append("- No prohibited security patterns, secret leaks, or policy issues detected in this diff.")
        md_lines.append("")

    md_lines.extend([
        "### 📋 Merge Gate Checklist",
        "- [ ] **Compile & Test Gate** (`ci-gate`): Python `compileall` + `ruff` + `pytest`, Vue `vue-tsc` + `vite build` + `vitest`, Docker build",
        "- [ ] **Security Gate** (`security-gate`): `bandit` SAST, `gitleaks`, `pip-audit`, `npm audit`, Trivy, `security_gate.py`",
        "- [ ] **CodeQL** (`codeql`): zero new security alerts",
    ])

    report = "\n".join(md_lines) + "\n"
    if args.out:
        Path(args.out).write_text(report, encoding="utf-8")
    else:
        print(report)

    return 1 if blockers else 0


if __name__ == "__main__":
    raise SystemExit(main())
