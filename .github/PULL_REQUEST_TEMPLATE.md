## Summary

<!-- Describe what this PR changes and why. -->

## Type of Change

- [ ] `feat` — New feature
- [ ] `fix` — Bug fix
- [ ] `security` — Security hardening or vulnerability fix
- [ ] `refactor` / `perf` — Refactoring or performance improvement
- [ ] `ci` / `chore` / `docs` — Tooling, CI gates, dependencies, or documentation

## Verification Checklist

- [ ] Go vet & tests pass with the release build tags (`make vet test`)
- [ ] Security invariants gate passes (`python3 scripts/security_gate.py`)
- [ ] Frontend compiles & passes tests (`cd web && npm run build && npm test`)
- [ ] Added or updated Go (`*_test.go`) / Vitest tests for changed behavior
- [ ] No secrets, private domains, internal IPs, or personal data included in code, logs, or screenshots
- [ ] No `Evaluate` / `AddInitScript` / `ExposeFunction` (page JS) introduced in `internal/browser` or `internal/captcha`

## Security Impact

<!-- Note any impact on authentication, CSRF/SSRF/CRLF boundaries, debug APIs, vault encryption, or Docker privileges. Put "None" if not applicable. -->
