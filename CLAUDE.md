# Self-hosted helper

@AGENTS.md

A self-hosted form helper for one website. It is meant for someone who cannot comfortably retype a long form: the panel stores the answers, then a real browser fills the site page by page. The person can watch the browser and take over at any step.

The site name, page URL, mail filter, and success-page markers are not written here. They load from the environment (`internal/config`).

## Layout

The application is Go (see `GO_PORT.md` for the Python→Go port map and build/deploy). One static
binary with the SPA embedded; sing-box is linked in as a library.

```
cmd/oci-signup-helper/  main: flags (--version, --import-cards, debug ...) and wiring
internal/config         listen address, vault key, panel login, mail, proxy, Vision API; site URL + page markers
internal/server         panel HTTP API, login cookie, SSE log stream, noVNC WebSocket proxy, static SPA
internal/engine         tasks, presets, run history, scheduler dispatch, proxy testing
internal/scheduler      manual / once / interval / daily / 5-field cron scheduler
internal/resources      encrypted addresses, phones, emails, multi-group presets
internal/cards          encrypted card store (SQLite); the API returns brand and last four only
internal/catalog        countries, home regions, states, card brands, proxy presets
internal/store          AES-256-GCM encrypted task & vault state
internal/jsonval        JSON value helpers: truthiness, text, int, strip, the stored ISO timestamp format
internal/proxypool      subscriptions + nodes, embedded sing-box (one loopback inbound per node), probes; sub_parser
internal/notify         panel Telegram / Bark notifications, per-event switches
internal/telegram       Telegram bot API (create bots, send)
internal/sysinfo        /proc + cgroup reader for the 系统 page
internal/browser        BrowserManager + 6-stage driver (Stage 1 = form+hCaptcha+Verify, retries by reloading),
                        human input, display pool, CloakBrowser kernel, net errors, live debugger, mail locator
internal/browser/human  native mouse/keyboard human-input layer (bezier moves, typing cadence)
internal/browser/dom    page/frame/locator interfaces + playwright-go adapter (debugeval: opt-in debug eval_js only)
internal/captcha        hCaptcha board reader, Vision API solver loop, bridge, solver settings
internal/webui          embeds web/dist into the binary (build tag embedweb)
web/                    Vue 3 + Naive UI + TypeScript SPA
deploy/                 runtime image entrypoint, systemd units, reverse proxy, env template
scripts/deploy_go.sh    cross-compile locally + ship one binary to the server (bero needs no toolchain)
```

The live debugger is the `debug` subcommand: `oci-signup-helper debug sessions|inspect|logs|query|...`
(in the container: `docker exec oci-signup-helper oci-signup-helper debug ...`).

The panel listens on loopback. A reverse proxy publishes it. The browser runs on a virtual display; the panel embeds that display so a person can click when the script stops.

A task is saved first and is not submitted until Start. One browser session runs at a time.

## What the run does

1. Country, first name, last name, email. Three off-screen trap inputs must stay empty.
2. Image challenge, then the verify-email button.
3. Mailbox returns the verification link. Open it. Do not log the query string. The link expires in 30 minutes.
4. Password, account type, account name, home region, and the "cannot be changed" acknowledgement.
5. Billing address and phone, then Continue.
6. Payment dialog: card brand, number, expiry, security code.
7. Agreement checkbox, then the final submit button.

Identity, the image challenge, mail, the account page, and the address page have been driven on the live site. The payment dialog has opened. The agreement and the final submit are still ahead.

## Panel fields

Stage 1 — identity

| Field | Meaning |
|---|---|
| `country` | Country or territory. Choices come from `catalog.COUNTRIES`. |
| `account_type` | `Individual` or `Corporate`. |
| `first_name` | Given name. |
| `last_name` | Family name. |
| `alternate_name` | Optional. The account page asks for it for some countries (China); required there, English letters and spaces only. Blank means `first_name last_name`. |
| `email` | Address that receives the verification mail. |

Stage 2 — account

| Field | Meaning |
|---|---|
| `account_name` | Permanent account name. It must be unique. Do not use the person's full name. |
| `home_region` | Home region. It cannot be changed after submit. Choices come from `catalog.HOME_REGIONS`. |
| `password` | 8–40 characters. At least one uppercase letter, one lowercase letter, one digit, and one special character. No spaces, and not `` ` ``, `~`, `<`, `>`, or `\`. Must not contain the first name, last name, or email. |

Stage 2 — address. It should match the card billing address.

| Field | Meaning |
|---|---|
| `address_line1` | Street. |
| `address_line2` | Optional second line. |
| `city` | City. |
| `state_province` | State or province. US names come from `catalog.US_STATES`. |
| `postal_code` | Postal code. |
| `county` | County or district, when the page asks. |
| `phone` | Digits only, country code included. The widget already shows the `+` prefix, so the typed value has no `+` and no spaces. |

Payment and run options

| Field | Meaning |
|---|---|
| `card_id` | Saved card, or none. |
| `proxy_url` | Loopback proxy for this task, or empty for a direct connection. |
| `auto_solve_captcha` | Let the solver click the image challenge. |
| `auto_email_verify` | Read the verification link from the mailbox. |
| `auto_submit_payment` | Type the card into the payment frame. |
| `auto_start_trial` | Click the final submit button. |

Card vault. The number and security code are write-only.

| Field | Meaning |
|---|---|
| `cardholder_name` | Name on the card. Split into given name and family name for the billing boxes. |
| `brand` | `auto`, or visa / mastercard / amex / discover. |
| `number` | Required when adding a card. Leave blank on edit to keep the stored number. |
| `cvv` | Security code. Same rule as the number. |
| `expiry` | `MM/YYYY`. |
| `notes` | Optional label. |

## Page controls

Screen 1, the site page (`SITE_PAGE_URL`)

| Control | Selector | Notes |
|---|---|---|
| Country | `.css-1jztdf2` | Open it, then pick `.css-tnxfa6-option` whose text is the country. |
| First name | `#firstName` | |
| Last name | `#lastName` | |
| Email | `#email` | |
| Verify email | `#verifyMyEmail` | Stays disabled until the image challenge is accepted. |
| Trap inputs | `input[id*='_signup_']` | Off-screen. Leave them empty. |

Image challenge

| Control | Selector | Notes |
|---|---|---|
| Tile | `.task`, `[aria-label^='Challenge Image']` | Tiles appear late. Wait for them. An empty board is a retry, not a hard failure. |

Account page, after the verification link

| Control | Selector | Notes |
|---|---|---|
| Password | `input[name='password']` | |
| Confirm password | `input[name='matchPassword']` | Same value. |
| Individual | `#individual-customer-radio` | Personal account. |
| Corporate | `#corporate-customer-radio` | |
| Alternate name | `#alternateName` | Shown only for some billing countries (China, Japan). Required when shown; English letters and spaces only, otherwise Continue stays disabled. |
| Department name | `input[name='departmentName']` | Shown only for some billing countries (Japan). Required when shown (not marked Optional); defaults to `Personal` when blank, otherwise Continue stays disabled. |
| Account name | `#accountNameInput` | |
| Home region | `#react-select-3-input` | Click `[class*='control']:has(#react-select-3-input)`, type the region search word, then click `[class*='-option']`. |
| Region acknowledgement | `label:has-text('home region cannot be changed')` | Required. |

Address page

| Control | Selector | Notes |
|---|---|---|
| Street | `#address1` | |
| Street line 2 | `#address2` | Optional. |
| City | `#city` | |
| State | `#react-select-4-input` | Same combobox pattern as the home region. |
| Postal code | `#postalcode` | |
| County | `#county` | |
| Phone | `#phoneNumber` | Digits with country code, no plus sign. |
| Continue | `button:has-text('Continue')` | Account page and address page both use this label. |

Payment frame. Open **Add payment verification method**, then `#ps-cc-button` (credit card). The card form is inside that frame, not the top document.

| Control | Selector | Notes |
|---|---|---|
| Given name | `#bill_to_forename` | Often prefilled. |
| Family name | `#bill_to_surname` | Often prefilled. |
| Visa | `#card_type_001` | Click `label[for=card_type_001]`. The input itself is hidden and does not check. |
| Mastercard | `#card_type_002` | Click `label[for=card_type_002]`. |
| American Express | `#card_type_003` | Click the matching label. |
| Discover | `#card_type_004` | Click the matching label. |
| Card number | `#card_number` | |
| Expiry month | `#card_expiry_month` | Values `01`–`12`. |
| Expiry year | `#card_expiry_year` | Four digits. |
| Security code | `#card_cvn` | |
| Submit | `input[type='submit'][name='commit']` | May need a second click on the confirmation step. |
| Success close | `#ps-success-close-button` | This is success. The word "verification" already appears on the page and is not success. |
| Error close | `#ps-error-close-button` | Decline or invalid card. |

If the payment frame never leaves an error document, the task proxy cannot reach the payment host. Switch the task proxy and open the dialog again. Do not treat a crashed frame as a filled form.

Final submit

| Control | Selector | Notes |
|---|---|---|
| Agreement | label from `SITE_AGREEMENT_LABEL`, or `label:has-text('agree to the terms')` | The real checkbox is 0×0. Click the visible label. |
| Submit | `#startMyTrialBtn` | Disabled until the agreement is checked and payment has succeeded. |

## Secrets

Passwords, card numbers, security codes, and the verification-link query string stay in memory or in the encrypted store, as do subscription URLs, proxy node credentials, the notification bot token and Bark device keys. The panel shows subscription URLs as scheme and host only; the generated sing-box config is mode 0600 under the runtime directory and removed on shutdown. Logs record scheme, host, and path only. The panel never returns a card number or security code.
