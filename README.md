# oci-signup-helper

[![CI Compile & Test Gate](https://github.com/genguzzz/oci-signup-helper/actions/workflows/ci-gate.yml/badge.svg)](https://github.com/genguzzz/oci-signup-helper/actions/workflows/ci-gate.yml)
[![Security Gate](https://github.com/genguzzz/oci-signup-helper/actions/workflows/security-gate.yml/badge.svg)](https://github.com/genguzzz/oci-signup-helper/actions/workflows/security-gate.yml)
[![CodeQL SAST](https://github.com/genguzzz/oci-signup-helper/actions/workflows/codeql.yml/badge.svg)](https://github.com/genguzzz/oci-signup-helper/actions/workflows/codeql.yml)
[![Docker Publish](https://github.com/genguzzz/oci-signup-helper/actions/workflows/docker.yml/badge.svg)](https://github.com/genguzzz/oci-signup-helper/actions/workflows/docker.yml)

A self-hosted, human-in-the-loop OCI signup & browser form automation panel with a Vue 3 + Naive UI workspace, encrypted card & resource vaults, concurrent Patchright Chromium sessions, embedded noVNC live takeover, and direct OpenAI / Anthropic Vision API hCaptcha solving.

---

## Features

- **Vue 3 + Naive UI SPA** — Six-section navigation (`控制台` Live Workspace, `任务` Tasks, `预设` Presets, `资料库` Cards / Addresses / Contacts, `系统` sessions, processes and memory breakdown refreshed every 5 s, `设置` Proxy pool / Notifications), dark/light theme, dual-mode pick-or-type form editors.
- **sing-box Proxy Pool** — Add subscription URLs or paste share links (ss, vmess, vless incl. Reality, trojan, hysteria2, tuic, anytls, socks, http), base64 subscriptions, Clash YAML or sing-box JSON. Nodes are de-duplicated across sources, quota/expiry pseudo-nodes are dropped, and each enabled node gets a stable loopback HTTP/SOCKS5 inbound (`http://127.0.0.1:21000+`) that tasks pick like any local proxy. Subscriptions auto-update on a schedule; batch latency / exit-IP testing; hand-entered `socks5://127.0.0.1:…` proxies keep working.
- **Telegram & Bark Notifications** — Configured in the panel (token and device keys are write-only), per-event switches for task started / needs a human / completed / failed / stopped and subscription failures, optional delivery through a pool node, and automatic redaction of e-mails, phones and card numbers. Bark marks "needs a human", "completed" and "failed" as time-sensitive.
- **Interactive 6-Stage Automation Engine** — `stage1_basic` (form + hCaptcha + Verify; a retry reloads the page) → `stage1_email` → `stage2_account` → `stage2_address` → `stage3_payment` → `stage3_submit`, with Pause, Resume, Retry Stage, Skip Stage, prerequisite validation, structured per-stage outputs, and milestone screenshots.
- **Native Playwright / Patchright Locators Only** — Zero JS-evaluation calls in all production automation packages (`internal/browser`, `internal/captcha`), enforced by a static test. Driven with playwright-go through the patchright driver and the CloakBrowser Chromium kernel.
- **Direct OpenAI & Anthropic Vision hCaptcha Solver** — Sends challenge prompts, example images, and tile PNGs directly to any standard OpenAI Chat Completions (`/v1/chat/completions`) or Anthropic Messages (`/v1/messages`) endpoint (including local gateways like CLIProxyAPI, OpenAI, Anthropic, or OpenRouter). No external agent runtime or MCP port required.
- **Multi-Session Concurrency + Embedded noVNC** — Run up to 4 concurrent browser sessions with independent per-task proxies, instant session pill switching, and zero-reconnect WebSocket noVNC live viewing for human takeover at any step.
- **Encrypted Vaults & Built-in Scheduler** — AES-256-GCM encryption for cards (write-only PAN/CVV), tasks, addresses, phones, emails, and multi-group presets, plus a built-in scheduler (`manual`, `once`, `interval`, `daily`, and 5-field `cron`). sing-box is embedded as a library (no child process).
- **Online Live Debugger CLI (`oci-signup-helper debug`)** — Inspect live frames, buttons, inputs, alerts, stage outputs, and interact with active browser sessions directly from the terminal.

---

## Quick Start (Docker Compose with mailhub-oss)

The recommended full-stack setup runs `selfhost-helper` alongside [mailhub-oss](https://github.com/genguzzz/mailhub-oss) (`ghcr.io/genguzzz/mailhub-oss:v1.0.0`) for automated email verification link retrieval.

### 1. Prepare environment file

```bash
git clone https://github.com/genguzzz/oci-signup-helper.git
cd oci-signup-helper
cp .env.example .env
chmod 600 .env
```

Edit `.env` and fill in:
- `SELFHOST_PASSWORD` (vault encryption key, >= 8 chars) & `SELFHOST_ADMIN_PASSWORD` (panel login password)
- `MAILHUB_TOKEN` (shared bearer token between `selfhost-helper` and `mailhub`) + your `NODESEEK_API_KEY` or `IMAP_*` credentials
- `CAPTCHA_API_PROVIDER` (`openai` or `anthropic`), `CAPTCHA_API_BASE`, `CAPTCHA_API_KEY`, and `CAPTCHA_MODEL`

### 2. Start the stack

```bash
docker compose up -d
```

The panel listens on `http://127.0.0.1:8098` (publish it behind nginx/Caddy with HTTPS using `deploy/nginx-panel.conf` as a reference). TigerVNC (Xvnc) + noVNC + Patchright Chromium are bundled inside the image; each browser session gets its own private display that the panel streams over its authenticated `/novnc/` endpoint.

---

## Host-Network Deployment (Existing Host mailhub & Proxies)

If your server already runs `mailhub`, local SOCKS5/HTTP proxies (e.g. Xray / sing-box), or a local OpenAI proxy (e.g. `CLIProxyAPI` on `127.0.0.1:8317`), deploy only `selfhost-helper` in Docker **host network mode** without starting a separate `mailhub` container:

```bash
cp deploy/assist.env.example /etc/selfhost-helper/assist.env
chmod 600 /etc/selfhost-helper/assist.env
# Edit /etc/selfhost-helper/assist.env

mkdir -p /opt/selfhost-helper/data && chmod 700 /opt/selfhost-helper/data
docker compose -f docker-compose.host.yml up -d
```

In `network_mode: host`, `selfhost-helper` directly reaches `127.0.0.1:8096` (`mailhub`), `127.0.0.1:8317` (local OpenAI proxy), and `127.0.0.1:10808` (local SOCKS5 proxy), while running its own isolated Patchright Chromium + Xvnc + noVNC stack inside the container.

---

## Configuration

| Variable | Default | Description |
|---|---|---|
| `SELFHOST_LISTEN` | `127.0.0.1:8098` | Bind address (`0.0.0.0:8098` in bridge Docker) |
| `SELFHOST_ALLOW_NON_LOCAL` | `false` | Set `true` in bridge Docker to allow `0.0.0.0` bind and container service hostnames |
| `SELFHOST_PASSWORD` | *(required)* | Vault master encryption passphrase (>= 8 chars) |
| `SELFHOST_ADMIN_PASSWORD` | `SELFHOST_PASSWORD` | Separate panel login password |
| `SELFHOST_SSO_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET`, `_OWNER` | - | Optional sign-in through an OpenID Connect provider (e.g. Pocket ID) next to the password; `OWNER` is the `sub` of the only identity let in. Callback: `<public URL>/api/auth/sso/callback` |
| `SELFHOST_DATA_DIR` | `/var/lib/selfhost` | Persistent encrypted vault & screenshots directory (`/data` in Docker) |
| `MAILHUB_URL` | *(empty)* | Mailhub endpoint (e.g. `http://mailhub:8096` or `http://127.0.0.1:8096`) |
| `MAILHUB_TOKEN` | *(empty)* | Mailhub bearer token |
| `CAPTCHA_API_PROVIDER` | `auto` | `openai`, `anthropic`, or `auto` |
| `CAPTCHA_API_BASE` | *(empty)* | OpenAI-compatible base URL (e.g. `https://api.openai.com/v1` or `http://127.0.0.1:8317/v1`) or Anthropic base (`https://api.anthropic.com`) |
| `CAPTCHA_API_KEY` | *(empty)* | API key for the Vision LLM endpoint (never logged) |
| `CAPTCHA_MODEL` | *(empty)* | Vision-capable model ID (e.g. `gpt-4o-mini`, `claude-sonnet-4-5`, `cursor/claude-sonnet-5@300k`) |
| `CAPTCHA_API_PROXY` | *(empty)* | Optional proxy for external Vision APIs (automatically bypassed for local/container hosts) |

The `CAPTCHA_*` values are only defaults: **Settings → 验证码求解** edits the endpoint, key and model at runtime (the key is write-only and stored encrypted), lists the endpoint's models through the standard `GET /v1/models`, and the model picker at the bottom left of the sidebar switches the solve model in one click.
| `CAPTCHA_MAX_ROUNDS` | `5` | Max hCaptcha challenge boards/retries per solve cycle |
| `SELFHOST_BROWSER_PROXY_URL` | `socks5://127.0.0.1:10808` | Default per-task browser proxy (empty for direct) |
| `SELFHOST_PROXY_PRESETS` | *(generic defaults)* | Optional custom presets: `Label=url;Label2=url2` or JSON array |
| `SELFHOST_SINGBOX_PORT_BASE` | `21000` | First loopback port for proxy-pool inbounds; each node keeps its port across restarts |
| `SELFHOST_DISPLAY_MODE` | `session` when Xvnc (or Xvfb + x11vnc) and noVNC are installed | `session`: each browser session gets a private Xvnc display (Xvfb + x11vnc when Xvnc is missing) on unix sockets, bridged by the panel at `/novnc/websockify/<task>` (no VNC ports, no shared display). `shared`: legacy single display below |
| `SELFHOST_OPERATOR_IDLE_MINUTES` | `30` | Release a session waiting for the operator after this long without control actions or keyboard/mouse input in the live view (`0` disables) |
| `SELFHOST_NOVNC_WEB_ROOT` | `/usr/share/novnc` | noVNC static files served by the panel in `session` mode |
| `SELFHOST_NOVNC_EMBEDDED` | `true` *(Docker)* | `shared` mode only: run Xvfb + x11vnc + websockify inside the container |
| `SELFHOST_NOVNC_URL` | `http://127.0.0.1:6080/vnc.html` | `shared` mode only: noVNC backend proxied over `/novnc/` |

> Images built from v1.2.3 default to `session` mode and no longer start the shared :99 display. If you pin `SELFHOST_VERSION` to an older release on a newer image, also set `SELFHOST_DISPLAY_MODE=shared`.
| `SITE_PAGE_URL` / `SITE_*` | *(env)* | Target site URL and page markers (`internal/config`) |

### Windows fonts

The browser presents itself as Windows, and font probes on the site (ThreatMetrix on the payment step, hCaptcha) check which fonts exist. The Docker image ships the redistributable part of a Windows font set: Microsoft's core fonts for the web (Verdana, Georgia, Trebuchet MS, Comic Sans MS, Impact, Arial Black, Webdings; Arial, Times New Roman, Courier New), Carlito and Caladea (seen as Calibri and Cambria), and Wine's Tahoma, Marlett, Wingdings and Symbol.

Fonts that only ship with Windows (Segoe UI, Consolas, Microsoft YaHei, SimSun, ...) cannot be redistributed in a public image. Copy licensed `.ttf`/`.ttc` files from your own Windows installation into `<SELFHOST_DATA_DIR>/fonts` (`/data/fonts` in Docker) and restart the container; the entrypoint registers them.

---

## Live Debugging CLI

Inspect running browser sessions without restarting or losing state:

```bash
oci-signup-helper debug sessions
oci-signup-helper debug inspect
oci-signup-helper debug logs --limit 30
oci-signup-helper debug query "button:has-text('Continue')"
oci-signup-helper debug screenshot --out /tmp/live.png
```

Inside Docker:

```bash
docker exec oci-signup-helper oci-signup-helper debug sessions
```

---

## Security & Governance

- See [`SECURITY.md`](SECURITY.md) for the full threat model, vulnerability reporting process, and CI security gates (CodeQL, the secret gate, `npm audit`, Trivy, and Go tests).
- See [`CONTRIBUTING.md`](CONTRIBUTING.md) and [`AGENTS.md`](AGENTS.md) for coding standards, git hooks, and Conventional Commits.

---

## Local Development & Gates

```bash
# Enable repository git hooks (secret scan, syntax check, Conventional Commits)
git config core.hooksPath .githooks

# Go vet, tests (release build tags) & secret gate
go vet -tags "$(tr -d '\n' < build-tags.txt)" ./...
go test -tags "$(tr -d '\n' < build-tags.txt)" ./...
python3 scripts/security_gate.py

# Frontend TypeScript compile, production build & Vitest suite
cd web
npm ci
npm run build
npm test
```

## License

[MIT](LICENSE)
