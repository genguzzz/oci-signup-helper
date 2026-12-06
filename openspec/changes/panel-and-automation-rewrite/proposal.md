# Proposal: Panel UI Rewrite, Resource Vaults, Scheduler & Driver-First Automation Refactor

## Why
The current self-hosted helper panel (`selfhost_helper`) has a minimal single-column UI, lacks reusable resource vaults (addresses, phones, emails) and multi-group two-form presets, has no task scheduling, uses `page.evaluate(...)` DOM injection in several automation steps, overwrites a single screenshot instead of recording key milestones, and exits/closes the browser on errors instead of exposing per-stage retry/interrupt controls and clear English blocker diagnostics for background runs.

## What Changes
1. **Driver-First Automation Refactor (`browser_engine.py`, `captcha_solver.py`, `mcp_captcha.py`)**:
   - Eliminate all `page.evaluate(...)` / `eval_on_selector_all(...)` calls in form filling, error inspection, trap verification, checkbox toggling, and hCaptcha status checks; use native Patchright/Playwright Locator and Frame APIs.
   - Fix CyberSource card brand selection (`label[for=card_type_00X]`), payment error/crashed iframe detection (`#ps-error-close-button`), and hCaptcha `get_challenge` tile screenshot timeout handling.
   - Add an interactive stage state machine supporting **Pause/Interrupt**, **Resume**, **Retry Stage** (specific or current), **Skip/Advance Stage**, and **On-Demand Screenshot** while keeping the live noVNC browser open.
   - Emit structured **English** runtime logs with per-stage milestone screenshots and explicit **Blocker** diagnostics (`stage`, `reason`, `hint`, `screenshot_id`, `occurred_at`).
2. **Resource Vaults & Multi-Group Presets (`resources.py`, `engine.py`, `server.py`)**:
   - Encrypted CRUD stores for **Addresses**, **Phones**, **Emails**, and **Multi-Group Presets** (full Stage 1 + Stage 2 form fields + `card_id` + `proxy_url` + run options).
   - One-click conversion between existing Tasks and Presets (`POST /api/tasks/{id}/to-preset`, `POST /api/presets/{id}/create-task`).
3. **Task Scheduler & Run History (`engine.py`)**:
   - Built-in background scheduler supporting `manual`, `once`, `interval`, `daily`, and 5-field `cron` schedules with single-browser queuing.
   - Persisted per-task run history retaining stage statuses, blocker diagnostics, English logs, and key-step screenshot manifests.
4. **Full Web Panel UI Rewrite (`static/index.html`, `static/style.css`, `static/app.js`)**:
   - Multi-view operations console: Live Workspace (noVNC + interactive 7-stage pipeline + blocker banner + screenshot filmstrip + English log viewer), Task & Schedule Manager, Presets, Card Vault, Address Book, Phone & Email Manager, and Proxy/System panel.
5. **Compatibility, Tests & Deployment**:
   - Config supports both `SELFHOST_*` and legacy `OCI_ASSIST_*` env vars so production `/var/lib/ociassist` data migrates seamlessly.
   - Comprehensive `pytest` test suite covering automation driver (zero `evaluate`), stage retry/interrupt, scheduler, presets, resources, cards, API, and privacy redaction.
   - Deploy to production, create a preset from the existing live task, and run end-to-end verification.
