# Go port (branch `go-rewrite`)

> Status: the port is complete and the Python implementation has been removed. This file is kept
> as the module→package map and the behavioural reference (the `backend/*.py` names below refer to
> that former Python code, preserved in git history).

The former Python service in `backend/` was the specification. The Go port behaves the same: same
HTTP routes and JSON, same stored data, same stage flow, selectors, waits, retries and log
messages. When the Python code and this file disagree, the Python code wins.

## Layout

```
cmd/oci-signup-helper/   main: flags (--version, --import-cards, debug ...), wiring   [A]
internal/browserapi/     contract between engine and browser (do not break; additive changes only)
internal/config          backend/config.py, targets.py                               [A]
internal/store           store.py (must read existing *.enc files)                   [A]
internal/catalog         catalog.py                                                  [A]
internal/cards           cards.py                                                    [A]
internal/resources       resources.py                                                [A]
internal/engine          engine.py, run_history.py, stage_state.py, privacy.py        [A]
internal/scheduler       scheduler.py                                                [A]
internal/notify          notify.py                                                   [A]
internal/proxypool       proxy_pool.py, sub_parser.py                                [A]
internal/sysinfo         sysinfo.py, cache_trim.py                                   [A]
internal/server          server.py, novnc_assets.py (SPA served from web/dist, embed) [A]
internal/browser         browser_manager.py, browser_engine.py, human_input.py,      [B]
                         display_pool.py, cloakbrowser_kernel.py, net_errors.py,
                         live_debugger.py, mail_locator.py
  internal/browser/dom    page/frame/locator interfaces + playwright-go adapter (no JS eval)   [B]
  internal/browser/human  human_input.py (separate package: internal/captcha uses it)        [B]
  internal/browser/dom/domtest  FakePage/FakeTarget/FakeLocator test doubles                 [B]
internal/captcha         captcha_solver.py, captcha_agent.py, mcp_captcha.py,         [B]
                         solver_settings.py
```

## Rules

- Port module by module, keeping names, constants, defaults, env variables, error and log texts.
- JSON field names and shapes must match the Python dicts exactly (the SPA is not changed).
- Browser automation: playwright-go (`github.com/playwright-community/playwright-go`, v0.6401.x,
  Playwright 1.64) driven through the **patchright driver** of the same Playwright version, with
  the CloakBrowser binary and launch args from `cloakbrowser_kernel.py`. The driver directory is
  configurable (`SELFHOST_PW_DRIVER_DIR`); the stock Playwright driver is a fallback only.
- Zero JavaScript evaluation in automation paths (no `Evaluate`, `EvaluateHandle`, `AddInitScript`,
  `ExposeFunction`): native locators, mouse and keyboard only, as in Python.
- Never log passwords, card numbers, CVV, verification-link query strings or proxy credentials.
- No deployment-specific values (hosts, domains, IPs, tokens) in tracked files.
- Comments, commit messages and docs in English.
- Tests: port the Python tests of your modules to Go `_test.go` (table-driven where natural),
  starting with the pure logic: store round-trip and Python compatibility, tag/run-history
  helpers, scheduler cron, sub_parser, net_errors, captcha placeholder/tile logic, stage flow
  with fake pages. `go test ./...` and `go vet ./...` must pass.

Browser driver: the patchright driver (`<dir>/node`, `<dir>/package/cli.js`, the patchright wheel's
`driver/`) of the version in `pw-driver-version.txt`, which must share major.minor with playwright-go
in go.mod (a test checks it). The binary looks in `SELFHOST_PW_DRIVER_DIR`, else
`<SELFHOST_DATA_DIR>/pw-driver`; `scripts/deploy_go.sh` uploads it there once per version and
architecture (stamp file `pw-driver/.stamp`). Another patch release of the same minor is accepted
through a generated version overlay (internal/browser/launcher.go). `oci-signup-helper debug ...` is
tools/live_debug.py (internal/browser/debugcli).

## Toolchain

Go: `/opt/go-new/go/bin` (go1.27).

sing-box is embedded as a library (`github.com/sagernet/sing-box` v1.14.8, see
`internal/proxypool/singbox_embed.go`); there is no sing-box child process and no config file on
disk. Its QUIC (Hysteria2, TUIC) and uTLS (REALITY, fingerprints) support needs build tags, so
always build, vet and test with them (`proxypool.BuildTags`; the binary logs a warning when built
without them):

```
go build -trimpath -tags with_quic,with_utls -o bin/oci-signup-helper ./cmd/oci-signup-helper
go vet  -tags with_quic,with_utls ./...
go test -tags with_quic,with_utls ./...
```

`make build|vet|test` runs the same commands (`TAGS` and `VERSION` are overridable).

## Build and deploy

The server needs no toolchain. `scripts/deploy_go.sh <ssh-host>` builds the SPA (only when web/
changed), embeds it (`internal/webui`, tag `embedweb`), cross-compiles a static binary for the
server's architecture (`CGO_ENABLED=0`, tags from `build-tags.txt`), uploads it gzipped, swaps it
in, recreates the container, waits for `/healthz` and rolls back to the previous binary if the new
one does not come up. Before the binary it uploads the browser driver when the server's stamp differs.
`--build-only` stops after the build; the version defaults to the server's
dev version + 1.
