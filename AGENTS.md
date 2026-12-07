# Agents & Contributors

Read [`CLAUDE.md`](CLAUDE.md) for architecture and page selectors, [`CONTRIBUTING.md`](CONTRIBUTING.md) for coding standards and contribution workflow, and [`SECURITY.md`](SECURITY.md) for security invariants and disclosure policy.

Four rules apply before changing any code or opening a pull request:

1. **No deployment-specific values or secrets anywhere public.** This repository is public. Server hostnames, private domains, internal IPs, mail tokens, API keys, card details, personal emails, and session cookies belong strictly in runtime environment files (e.g., `/etc/selfhost-helper/assist.env`) or GitHub Secrets — never in tracked files, commit messages, PR descriptions, screenshots, or release notes. Enable the repository git hooks (`git config core.hooksPath .githooks`) and never bypass them with `--no-verify`.
2. **Zero `evaluate()` in browser automation.** Modules in `backend/browser_engine.py` and `backend/captcha_solver.py` must interact with pages strictly via native Patchright/Playwright locators and mouse/keyboard events. The CI gate and `tests/test_browser_driver.py` fail automatically if JS evaluation is introduced into automation paths.
3. **Preserve security boundaries.** Never re-introduce arbitrary code execution (`exec_python` is permanently disabled), never weaken loopback isolation on `/api/browser/debug/*`, never bypass SSRF/CSRF/CRLF checks, and never log credentials, PAN/CVV, or verification-link query strings.
4. **Verify compile, test, and security gates locally before pushing.**
   ```bash
   python3 -m compileall -q backend tools tests
   python3 scripts/security_gate.py
   python3 -m pytest -v
   cd web && npm run build && npm test
   ```

## Versions and releases

Tags follow SemVer and share one sequence; only the suffix changes:

| Kind | Tag | GitHub release | Picked up by `latest` |
|---|---|---|---|
| Dev build | `vX.Y.Z-dev.N` (version stamp only, no tag) | none | no |
| Release candidate | `vX.Y.Z-rc.N` | pre-release | no |
| Stable | `vX.Y.Z` | release | yes |

- `X.Y.Z` is the next stable version (patch for fixes, minor for features, major for breaking changes). `N` starts at 1 and increments per build of that version; the stable tag ends the series. Never reuse or move a tag.
- Commit and push each change on its own; a commit is not a release.
- While developing, build the dev binary yourself on the deployed server; never in the release pipeline, and never by pushing a dev tag. The runtime image does not change: only the binary in the data volume does. Push the commit, then run `scripts/deploy_dev.sh <ssh-host> vX.Y.Z-dev.N [ref]`. The script:
  - clones the commit into a fresh build directory on the server;
  - builds the SPA in `node:22-bookworm-slim` and the binary in a `python:3.12-slim-bookworm` builder (same glibc and Python ABI as the release);
  - refuses to continue while browser sessions are running (`FORCE=1` overrides);
  - installs the binary into the data volume's `bin/`, keeping `.prev`, and writes the matching `.version`;
  - recreates with `SELFHOST_VERSION=vX.Y.Z-dev.N`, so the entrypoint uses the cached binary and downloads nothing, then waits for healthy.
  Recreate without the variable to return to `latest`.
- Never publish an rc or stable release unless the user explicitly asks. After a dev build is verified, propose one instead: list the commits and user-visible changes since the last stable tag (`git log <last-tag>..HEAD`), suggest the next version, and wait.
