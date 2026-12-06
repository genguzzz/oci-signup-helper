# Agents & Contributors

Read [`CLAUDE.md`](CLAUDE.md) for architecture and page selectors, [`CONTRIBUTING.md`](CONTRIBUTING.md) for coding standards and contribution workflow, and [`SECURITY.md`](SECURITY.md) for security invariants and disclosure policy.

Four rules apply before changing any code or opening a pull request:

1. **No deployment-specific values or secrets anywhere public.** This repository is public. Server hostnames, private domains, internal IPs, mail tokens, API keys, card details, personal emails, and session cookies belong strictly in runtime environment files (e.g., `/etc/selfhost-helper/assist.env`) or GitHub Secrets — never in tracked files, commit messages, PR descriptions, screenshots, or release notes. Enable the repository git hooks (`git config core.hooksPath .githooks`) and never bypass them with `--no-verify`.
2. **Zero `evaluate()` in browser automation.** Modules in `selfhost_helper/browser_engine.py` and `selfhost_helper/captcha_solver.py` must interact with pages strictly via native Patchright/Playwright locators and mouse/keyboard events. The CI gate and `tests/test_browser_driver.py` fail automatically if JS evaluation is introduced into automation paths.
3. **Preserve security boundaries.** Never re-introduce arbitrary code execution (`exec_python` is permanently disabled), never weaken loopback isolation on `/api/browser/debug/*`, never bypass SSRF/CSRF/CRLF checks, and never log credentials, PAN/CVV, or verification-link query strings.
4. **Verify compile, test, and security gates locally before pushing.**
   ```bash
   python3 -m compileall -q selfhost_helper tools tests
   python3 scripts/security_gate.py
   python3 -m pytest -v
   cd web && npm run build && npm test
   ```
