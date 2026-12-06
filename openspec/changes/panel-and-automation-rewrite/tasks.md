# Tasks

- [x] 1. Update `config.py` to clean `SELFHOST_*` env vars.
- [x] 2. Implement `resources.py` (encrypted Addresses, Phones, Emails, and Multi-Group Presets vault with auto non-duplicate upsert).
- [x] 3. Implement `scheduler.py` (schedule validation, next-run calculation for manual/once/interval/daily/cron).
- [x] 4. Refactor `captcha_solver.py` and `mcp_captcha.py` to remove `evaluate`/`eval_on_selector_all`, handle pre-mounted hidden `frame=challenge`, and bound tile screenshot timeouts.
- [x] 5. Refactor `browser_engine.py`, `browser_manager.py`, and `live_debugger.py`:
  - Zero `page.evaluate(...)` in automation modules (`browser_engine.py`, `captcha_solver.py`, `mcp_captcha.py`), verified via AST static test.
  - Multi-frame payment handling (`#ps-cc-button` inside Oracle Pay `shop.oracle.com/app/paymentservice/` iframe), CyberSource card brand labels (`label[for=card_type_00X]`), `#ps-error-close-button` & crashed iframe detection, GDPR cookie auto-dismissal, and full final-submit ABC/rejection extraction + milestone screenshot wait.
  - Interactive 7-stage coordinator with strict stage output & prerequisite contracts, concurrent multi-session execution (`max_concurrent=4`, independent proxies, shared hCaptcha lock), Pause/Resume/Retry/Skip, structured English logs, milestone screenshots, and Blocker diagnostics.
  - Live online debugging API (`/api/browser/debug/inspect`, `/api/browser/debug/action`: `query`, `click`, `fill`, `text`, `screenshot_b64`, `eval_js`, `exec_python`) + `tools/live_debug.py` + `selfhost-helper-debug` skill.
- [x] 6. Upgrade `engine.py` and `server.py` with resources, presets, scheduler loop, run history, interactive stage control endpoints, fast cached noVNC proxy + `TCP_NODELAY` WebSocket tunnel, and screenshot serving.
- [x] 7. Rewrite frontend as a separate Vue 3 + Vue Router 4 + Naive UI + TypeScript + Vite + Vitest SPA under `web/` with 4-item navigation, VNC-hero Live Workspace (`v-show` persistent VNC), stacked Stages + single-line horizontal-scroll Logs, Resource Vault (4 sub-tabs), dual-mode pick-or-type editors, and light/dark themes.
- [x] 8. Write comprehensive `pytest` (17/17) and `vitest` (11/11) suites and verify all tests pass locally.
- [x] 9. Deploy to production preserving existing encrypted data, create Preset & extracted resources from existing live task, and verify all 7 stages end-to-end on the live site.
