# Agents & Contributors

Read [`CLAUDE.md`](CLAUDE.md) for architecture and page selectors, [`CONTRIBUTING.md`](CONTRIBUTING.md) for coding standards and contribution workflow, and [`SECURITY.md`](SECURITY.md) for security invariants and disclosure policy.

Four rules apply before changing any code or opening a pull request:

1. **No deployment-specific values or secrets anywhere public.** This repository is public. Server hostnames, private domains, internal IPs, mail tokens, API keys, card details, personal emails, and session cookies belong strictly in runtime environment files (e.g., `/etc/selfhost-helper/assist.env`) or GitHub Secrets — never in tracked files, commit messages, PR descriptions, screenshots, or release notes. Enable the repository git hooks (`git config core.hooksPath .githooks`) and never bypass them with `--no-verify`.
2. **Zero `evaluate()` in browser automation.** Packages `internal/browser`, `internal/browser/human`, `internal/browser/dom` and `internal/captcha` must drive pages strictly via native playwright-go locators and mouse/keyboard events — no `Evaluate`, `EvaluateHandle`, `AddInitScript`, `ExposeFunction`. A static test (`internal/browser/driver_test.go`) fails if a JS-evaluation call is introduced into automation paths. (The opt-in debug `eval_js` lives in `internal/browser/dom/debugeval`, outside the scanned automation code.)
3. **Preserve security boundaries.** Never add arbitrary code execution, never weaken loopback isolation on `/api/browser/debug/*`, never bypass SSRF/CSRF/CRLF checks, and never log credentials, PAN/CVV, or verification-link query strings.
4. **Verify build, test, and security gates locally before pushing.**
   ```bash
   go vet -tags "$(tr -d '\n' < build-tags.txt)" ./...
   go test -tags "$(tr -d '\n' < build-tags.txt)" ./...   # or: make test
   python3 scripts/security_gate.py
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
- While developing, deploy with `scripts/deploy_go.sh <ssh-host> [vX.Y.Z-dev.N]`. It cross-compiles the binary locally (CGO off, with the SPA embedded), uploads it to the server, swaps it into the data volume's `bin/` (keeping `.prev`), recreates the container and waits for `/healthz`, rolling back if the new binary does not come up. The server needs no toolchain. It refuses while browser sessions are running (`--force` overrides). The release pipeline (`release.yml`) builds and publishes the same binary on a tag.
- Never publish an rc or stable release unless the user explicitly asks. After a dev build is verified, propose one instead: list the commits and user-visible changes since the last stable tag (`git log <last-tag>..HEAD`), suggest the next version, and wait.
