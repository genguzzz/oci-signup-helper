# Design: Panel & Automation Rewrite

## Architecture Overview
- **Storage Layer (`store.py`, `cards.py`, `resources.py`)**:
  - `cards.db` (AES-256-GCM SQLite, `cards-sqlite-v1`) remains untouched in schema for 100% compatibility with existing production vaults.
  - `tasks.enc` (`OSA2` AES-256-GCM) stores tasks (with backwards-compatible defaults for `schedule`, `preset_id`, `stage_states`, `blocker`, `runs`) and `custom_proxies`.
  - `resources.enc` (`OSA2` AES-256-GCM) stores `addresses`, `phones`, `emails`, and `presets`.
  - `screenshots/{task_id}/{run_id}/{seq:02d}_{stage}_{label}.png` stores milestone PNGs referenced by run manifests.
- **Automation Engine (`browser_engine.py`, `browser_manager.py`, `captcha_solver.py`)**:
  - All page interactions use native Playwright/Patchright `Locator`, `Frame`, and `Keyboard`/`Mouse` APIs — zero `evaluate` / `eval_on_selector_all`.
  - `FormSession` runs a stage coordinator loop over `STAGES` (`stage1_basic` -> `stage3_submit`).
  - Control commands (`pause`, `resume`, `retry_stage`, `skip_stage`, `stop`, `open_link`, `screenshot`) signal the browser thread cleanly via `threading.Event` and `BrowserCommandQueue`.
  - When a stage fails or hits a human checkpoint (e.g., CAPTCHA exhaustion, disabled Continue, mail timeout, card decline, payment iframe load error), the session records a structured `Blocker`, saves a blocker screenshot, enters `awaiting_human`, and waits for user intervention or stage retry/skip/stop.
  - Every log line is emitted in concise English with `{at, level, stage, message, screenshot_id}`.
- **Scheduler (`scheduler.py` / `engine.py`)**:
  - Pure-Python schedule calculator supporting `manual`, `once`, `interval`, `daily`, and 5-field `cron` expressions (UTC).
  - Background thread polls every 5s; if a task is due and the browser is idle, starts it immediately; if busy, marks the task `queued` and starts the next queued task as soon as the active session finishes.
- **HTTP API (`server.py`)**:
  - Preserves existing `/api/login`, `/api/logout`, `/api/bootstrap`, `/api/tasks*`, `/api/cards*`, `/api/proxies*`, `/api/stream`, `/novnc/*`.
  - Adds:
    - Task controls: `POST /api/tasks/{id}/{pause,resume,retry-stage,skip-stage,screenshot,schedule,to-preset}`, `GET /api/tasks/{id}/runs`.
    - Resources: CRUD `/api/addresses`, `/api/phones`, `/api/emails`, `POST /api/emails/{id}/check`.
    - Presets: CRUD `/api/presets`, `POST /api/presets/{id}/create-task`.
    - Screenshots: `GET /api/screenshots/{task_id}/{run_id}/{filename}`.
- **Web UI (`static/index.html`, `static/style.css`, `static/app.js`)**:
  - Sidebar navigation with 7 views: Live Workspace, Tasks & Schedule, Presets, Cards, Addresses, Contacts (Phones & Emails), Proxies.
  - Live Workspace pairs the embedded noVNC viewer with an interactive 7-stage stepper (per-stage Retry / Skip / Run buttons), Blocker Card, Milestone Screenshot Filmstrip + Lightbox, and live English Log Console.
