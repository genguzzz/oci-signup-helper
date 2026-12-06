## Summary

<!-- Describe what this PR changes and why. -->

## Type of Change

- [ ] `feat` — New feature
- [ ] `fix` — Bug fix
- [ ] `security` — Security hardening or vulnerability fix
- [ ] `refactor` / `perf` — Refactoring or performance improvement
- [ ] `ci` / `chore` / `docs` — Tooling, CI gates, dependencies, or documentation

## Verification Checklist

- [ ] Python compile, lint & tests pass (`python3 -m compileall -q selfhost_helper tools tests scripts && ruff check && python3 -m pytest -v`)
- [ ] Security invariants gate passes (`python3 scripts/security_gate.py`)
- [ ] Frontend compiles & passes tests (`cd web && npm run build && npm test`)
- [ ] Added or updated unit / security regression tests for changed behavior
- [ ] No secrets, private domains, internal IPs, or personal data included in code, logs, or screenshots
- [ ] Zero `.evaluate()` / JS injection introduced in `browser_engine.py` or `captcha_solver.py`

## Security Impact

<!-- Note any impact on authentication, CSRF/SSRF/CRLF boundaries, debug APIs, vault encryption, or Docker privileges. Put "None" if not applicable. -->
