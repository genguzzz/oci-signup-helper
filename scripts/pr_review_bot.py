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
    "internal/server/",
    "internal/store/",
    "internal/cards/",
    "internal/resources/",
    "internal/config/",
    "internal/privacy/",
    "internal/browser/debug",
    "internal/browser/dom/debugeval/",
    "internal/browser/ssrf.go",
    "Dockerfile",
    "deploy/docker-entrypoint.sh",
    ".github/workflows/",
)

BLOCKING_ADDED_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("Shell command injection risk (`sh -c`)", re.compile(r"exec\.Command(?:Context)?\([^)]*\"(?:/bin/)?(?:ba)?sh\"\s*,\s*\"-c\"")),
    ("TLS verification bypass (`InsecureSkipVerify: true`)", re.compile(r"InsecureSkipVerify\s*:\s*true")),
    ("Vue raw HTML injection (`v-html`)", re.compile(r"\bv-html\b")),
    ("Private key material in diff", re.compile(r"-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----")),
    ("Potential API/PAT token in diff", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:proj-|ant-)?[A-Za-z0-9_-]{24,}|AKIA[0-9A-Z]{16})\b")),
]

BLOCKING_SCAN_IGNORE = {
    "scripts/security_gate.py",
    "scripts/pr_review_bot.py",
}

# Browser automation packages that must not run page JavaScript (mirrors security_gate.py).
ZERO_EVAL_PREFIXES = ("internal/browser/", "internal/captcha/")
ZERO_EVAL_ALLOWLIST = ("internal/browser/dom/debugeval/",)
BANNED_AUTOMATION_CALLS = re.compile(r"\b(Evaluate|EvaluateHandle|AddInitScript|ExposeFunction|AddScriptTag|EvalOnSelector(?:All)?)\(")


def _git(*args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True)


def _classify(files: list[str]) -> list[str]:
    areas: list[str] = []
    checks = [
        ("Auth / HTTP / Config", lambda f: f.startswith(("internal/server/", "internal/config/", "internal/webui/", "cmd/"))),
        ("Vault / Crypto / Privacy", lambda f: f.startswith(("internal/store/", "internal/cards/", "internal/resources/", "internal/privacy/"))),
        ("Browser Automation / Captcha", lambda f: f.startswith(("internal/browser/", "internal/captcha/"))),
        ("Engine / Scheduler / Notify", lambda f: f.startswith(("internal/engine/", "internal/scheduler/", "internal/notify/", "internal/telegram/"))),
        ("Proxy Pool / sing-box", lambda f: f.startswith("internal/proxypool/")),
        ("Go Modules", lambda f: f in ("go.mod", "go.sum")),
        ("Frontend SPA (Vue/TS)", lambda f: f.startswith("web/")),
        ("Docker / Deploy", lambda f: f == "Dockerfile" or f.startswith("deploy/") or f.startswith("docker-compose")),
        ("CI / Security Gates", lambda f: f.startswith(".github/") or f.startswith(".githooks/") or f.startswith("scripts/")),
        ("Tests", lambda f: f.endswith(("_test.go", ".test.ts")) or "/testdata/" in f),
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
        if cur_file in BLOCKING_SCAN_IGNORE or cur_file.endswith("_test.go"):
            continue
        added_text = line[1:]
        if added_text.strip().startswith(("//", "#")):
            continue
        if cur_file.endswith(".go") and cur_file.startswith(ZERO_EVAL_PREFIXES) and not cur_file.startswith(ZERO_EVAL_ALLOWLIST):
            m = BANNED_AUTOMATION_CALLS.search(added_text)
            if m:
                findings.append(f"`{cur_file}` introduces prohibited automation JS call `{m.group(1)}(`")
        for label, pat in BLOCKING_ADDED_PATTERNS:
            if pat.search(added_text):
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

    touched_src = [
        f for f in files
        if (f.endswith(".go") and not f.endswith("_test.go")) or (f.startswith("web/src/") and not f.endswith(".test.ts"))
    ]
    touched_tests = [f for f in files if f.endswith(("_test.go", ".test.ts"))]
    if touched_src and not touched_tests:
        warnings.append("Source files changed without corresponding test updates (`*_test.go` or `*.test.ts`).")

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
        "- [ ] **Compile & Test Gate** (`ci-gate`): `go vet` + `go test` (release build tags), Vue `vue-tsc` + `vite build` + `vitest`",
        "- [ ] **Security Gate** (`security-gate`): `security_gate.py`, `gosec`, `govulncheck`, `gitleaks`, `npm audit`, Trivy",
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
