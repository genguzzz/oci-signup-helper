# Security Policy

## Supported Versions

| Version | Supported |
|---|---|
| `1.x` (`main`, latest tag) | Yes |
| `< 1.0` | No |

---

## Reporting a Vulnerability

**Please do not report security vulnerabilities via public GitHub issues or pull requests.**

Instead, please report them privately using one of the following channels:
1. **GitHub Security Advisories (Preferred)**: Open a private vulnerability report via the **Security -> Advisories -> Report a vulnerability** tab on this repository.
2. **Direct Maintainer Contact**: If advisories are unavailable, contact the repository maintainer privately with reproduction steps, affected component/version, and potential impact.

We aim to acknowledge reports within **48 hours** and provide a fix or mitigation plan promptly for confirmed Critical/High issues.

---

## Threat Model & Security Architecture

OCI Signup Helper is a self-hosted web panel that manages encrypted form profiles, payment cards, and live Chromium automation sessions. It is designed to run behind a TLS-terminating reverse proxy (e.g., Nginx/Caddy) bound to loopback (`127.0.0.1`).

### Key Controls

- **Encrypted Vault (`internal/store`, `internal/cards`, `internal/resources`)**: All persisted profiles, resources, and cards are encrypted at rest with AES-256-GCM using a key derived from `SELFHOST_PASSWORD`. Card numbers and CVVs are write-only and never returned by any API endpoint. A sealed `vault.check` file is verified at startup: a wrong `SELFHOST_PASSWORD` or an undecryptable store refuses to start instead of loading an empty vault that the next save would overwrite. The in-memory card index holds no PAN or CVV; they are decrypted from the SQLite card store only when a card is typed or edited.
- **Session & CSRF Protection (`internal/server`)**: HMAC-signed `HttpOnly; SameSite=Strict` cookies bound to the admin password (rotating it logs every session out) and revoked server-side on logout (`Secure` on HTTPS/reverse-proxied requests), bounded IP rate-limiting on `/api/login` (`LoginLimiter`, only trusting `X-Real-IP` from loopback peers), and `Sec-Fetch-Site` + `Origin` enforcement on all `POST`/`PUT`/`DELETE` routes.
- **Debug API Isolation (`internal/server`, `internal/browser` debug)**:
  - There is no code-execution endpoint; `eval_js` is opt-in only (`SELFHOST_DEBUG_EVAL=true`) and isolated in `internal/browser/dom/debugeval`.
  - `eval_js` is disabled by default (`SELFHOST_DEBUG_EVAL=true` opt-in only).
  - `/api/browser/debug/*` endpoints reject non-loopback peers and any reverse-proxied requests (`X-Forwarded-For`, `X-Real-IP`, `Forwarded`) with `403`.
- **SSRF & Proxy Hardening (`internal/engine`, `internal/browser`, `internal/config`, `internal/server`)**:
  - Verification links require `https://`, reject credentials/control chars/private & metadata IPs, and must match the configured target domain.
  - Debug `goto` blocks loopback, RFC1918, link-local, `host.docker.internal`, and cloud metadata hosts.
  - Live view (`session` display mode, the default): every browser session runs on its own Xvfb (`-nolisten tcp -nolisten local`) with x11vnc listening only on a unix socket in a 0700 runtime directory (`-rfbport 0 -noipv6`). Nothing listens on 5900/6080, so other processes and host-network containers cannot view or drive the browser; the only way in is the panel's authenticated, same-origin `/novnc/websockify/<task>` WebSocket. The legacy `shared` mode keeps an unauthenticated x11vnc/websockify on host loopback and should only be used on a single-tenant host.
  - noVNC HTTP proxy and WebSocket tunnel block path traversal (`..`, `\`), whitespace/control characters, and validate `Sec-WebSocket-*` headers to prevent CRLF/request smuggling.
- **Secret Redaction (`internal/privacy`)**: Automatic redaction of bearer tokens, API keys (`sk-`, `ghp_`, `github_pat_`, `x-api-key`), card numbers, emails, phone numbers, and verification-link query strings from logs and events.

---

## Automated Security Gates

Every pull request and push to `main` runs:
- **SAST**: GitHub CodeQL (`go`, `javascript-typescript`), `go vet` and `staticcheck` (SA checks).
- **Secret Scanning**: Gitleaks + GitHub Secret Scanning & Push Protection + local `.githooks/pre-commit`.
- **SCA & Container Scanning**: `govulncheck`, `npm audit`, Trivy filesystem/IaC/image scanning, and Dependabot weekly security updates.
- **Security Regression Suite**: Go tests in `internal/server` and `internal/browser`, plus `scripts/security_gate.py`.
