# Contributing to OCI Signup Helper

Thank you for contributing! This document defines the coding standards, security rules, local verification workflow, and pull request requirements enforced by our automated CI gates and MR review bot.

---

## 1. Quick Start & Local Hooks

### Prerequisites
- **Python**: `3.11+` (CI runs `3.12`)
- **Node.js**: `20+` / `22 LTS` (for the Vue 3 + TypeScript frontend in `web/`)
- **Docker**: optional, for testing multi-stage container builds

### Install Dependencies & Enable Git Hooks

```bash
# 1. Enable repository pre-commit & commit-msg hooks (mandatory)
git config core.hooksPath .githooks

# 2. Install Python runtime, test, and security tooling
pip install -r requirements-dev.txt

# 3. Install frontend dependencies
cd web && npm ci
```

> **Never pass `--no-verify`** when committing. The hooks block leaked secrets, private hostnames/emails, syntax errors, prohibited browser automation calls, and non-conforming commit messages before they leave your machine.

---

## 2. Coding Standards

### 2.1 Python (`selfhost_helper/`, `tools/`, `tests/`)
- **Standard library first**: Keep runtime dependencies minimal (`requirements.txt` currently has only `cryptography`, `patchright`, and `pillow`). Do not add heavy frameworks without clear justification.
- **Type annotations & modern syntax**: Use `from __future__ import annotations`, explicit type hints on public functions/methods, and Python 3.11+ union syntax (`str | None`, `dict[str, Any]`).
- **Linting & formatting**: Code must pass `ruff check` using the rules configured in `pyproject.toml` (syntax errors, undefined names, unused imports, and `flake8-bandit` security rules).
- **Native browser automation only**:
  - `selfhost_helper/browser_engine.py` and `selfhost_helper/captcha_solver.py` **must not** call `.evaluate(`, `.evaluate_handle(`, `.add_init_script(`, or `page.add_script_tag(`.
  - Always use native Patchright/Playwright locators, bounding boxes, and mouse/keyboard actions.
- **Subprocess safety**: Never use `subprocess.*(..., shell=True)`. Always pass an argument list, include `--` before untrusted/URL positional arguments (e.g. `curl`), set `stdin=subprocess.DEVNULL`, and enforce explicit timeouts.
- **Error handling**: Return sanitized error messages on HTTP 500 responses. Never expose stack traces, secrets, or filesystem paths to API clients.

### 2.2 Frontend (`web/src/`)
- **Stack**: Vue 3 (`<script setup lang="ts">`), TypeScript (`strict`), Naive UI, Vite, Vitest.
- **Type safety**: `npm run build` runs `vue-tsc --noEmit && vite build` and must pass with zero TypeScript errors.
- **Security**:
  - Never use `v-html` with untrusted content.
  - Every `target="_blank"` link or button must include `rel="noopener noreferrer"`.
  - Never persist sensitive vault secrets or card PAN/CVV in `localStorage` or `sessionStorage`.
- **Testing**: Add or update Vitest specs (`*.test.ts`) when changing formatting, state logic, or API helpers.

### 2.3 Docker & Deployment (`Dockerfile`, `deploy/`, `docker-compose*.yml`)
- Never bake credentials, `.env` files, or site-specific secrets into images.
- Keep `Dockerfile` reproducible and minimal; changes to `Dockerfile` or `deploy/` are automatically validated by the Docker build gate and Trivy scanner on every PR.

---

## 3. Security-by-Design Rules

All contributions touching HTTP endpoints, browser sessions, vault storage, or proxies must preserve these invariants:

1. **No remote code execution**: Arbitrary code execution endpoints (such as `exec_python`) are permanently prohibited. `eval_js` in `live_debugger.py` must remain disabled by default (`SELFHOST_DEBUG_EVAL=true` explicit opt-in only).
2. **Debug API loopback isolation**: `/api/browser/debug/*` must reject non-loopback peers and any reverse-proxied requests (`X-Forwarded-For`, `X-Real-IP`, `Forwarded`) with `403`.
3. **SSRF prevention**: Outbound browser navigation (`open_task_link`, debug `goto`) and proxy/service URLs must reject control characters, embedded credentials, loopback/private/link-local/metadata IPs (`127.0.0.0/8`, `10.0.0.0/8`, `169.254.0.0/16`, `192.168.0.0/16`, `::1`, `localhost`, `host.docker.internal`), and enforce host allowlists where applicable.
4. **CSRF & session security**: State-changing routes (`POST`, `PUT`, `DELETE`) must pass same-origin (`Sec-Fetch-Site` / `Origin`) validation. Session cookies must remain `HttpOnly; SameSite=Strict` (and `Secure` behind HTTPS/reverse proxy).
5. **Proxy & WebSocket hygiene**: Reject `..`, backslashes, whitespace, and control characters in proxy paths/queries; strictly validate `Sec-WebSocket-*` headers before raw socket forwarding.
6. **Secret & PII redaction**: Passwords, API keys (`sk-`, `ghp_`, `x-api-key`, `Bearer`), card PAN/CVV, and verification-link query strings must never be logged or returned in API responses.
7. **No private data in Git**: Never commit personal emails, internal hostnames, private domains, IPs, or real cards.

---

## 4. Commit & Branch Guidelines

### Branch Naming
Use short, descriptive kebab-case branch names:
- `feat/<short-topic>` — new feature
- `fix/<short-topic>` — bug fix
- `security/<short-topic>` — security hardening or vulnerability fix
- `chore/<short-topic>` — CI, tooling, docs, or dependency updates

### Conventional Commits
All commit messages and PR titles must follow [Conventional Commits](https://www.conventionalcommits.org/):

```text
<type>(<optional-scope>): <imperative summary in lowercase>
```

Allowed types: `feat`, `fix`, `security`, `refactor`, `perf`, `test`, `docs`, `ci`, `chore`, `build`, `revert`.

Examples:
- `security(server): enforce strict origin validation on state-changing routes`
- `fix(captcha): handle delayed hCaptcha tile mount without false failures`
- `ci(gate): add Trivy filesystem scan and automated PR review bot`

---

## 5. Local Verification Checklist

Run the full verification suite before pushing or marking a PR ready for review:

```bash
# 1. Python compilation & lint check
python3 -m compileall -q selfhost_helper tools tests
ruff check selfhost_helper tools tests

# 2. Security invariants & unit/integration/security tests
python3 scripts/security_gate.py
python3 -m pytest -v

# 3. Frontend TypeScript compile, production build, and unit tests
cd web && npm run build && npm test
```

---

## 6. Pull Request Workflow & Automated Gates

Every Pull Request targeting `main` is automatically checked by our CI gates and MR Review Bot:

| Gate Workflow | Checks Enforced | Blocking |
|---|---|---|
| **Compile & Test Gate** (`ci-gate.yml`) | Python `compileall`, `ruff`, `pytest` (including `tests/test_security.py`), Vue `vue-tsc` + `vite build` + `vitest`, Docker image build check | Yes |
| **Security Gate** (`security-gate.yml`) | `bandit` SAST, `gitleaks` secret scan, `pip-audit` & `npm audit` SCA, Trivy filesystem & IaC scan, `scripts/security_gate.py` invariants | Yes |
| **CodeQL Analysis** (`codeql.yml`) | Static semantic security analysis for Python and TypeScript/JavaScript | Yes (Security tab + PR alerts) |
| **MR Review Bot** (`pr-review-bot.yml`) | Diff risk classification, high-risk security pattern detection, PR title & test coverage check, sticky automated review summary comment | Yes (on policy violations) |

### Review Expectations
- Keep PRs focused and small where possible.
- Include unit or regression tests for every bug fix and security fix.
- Update `README.md`, `CLAUDE.md`, or `SECURITY.md` whenever behavior, environment variables, or security boundaries change.
- Resolve all MR Review Bot warnings and CI gate failures before requesting final merge.
