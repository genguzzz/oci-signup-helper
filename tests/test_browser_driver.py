"""Driver-first automation tests for FormSession, BrowserManager, and captcha_solver.

Verifies:
- Zero `evaluate` / `eval_on_selector_all` usage (both statically in source and at runtime).
- Full 7-stage automated flow using native Locator & Frame APIs only.
- CyberSource card brand radio clicks `label[for='card_type_00X']` (not hidden input).
- Payment iframe crash (`chrome-error://`) and decline (`#ps-error-close-button`) produce
  structured English blockers with milestone screenshots and keep the browser alive.
- Interactive pause/interrupt, resume, retry_stage, skip_stage, and manual verification link.
- Sensitive values (password, PAN, CVV, verification link query string) never appear in logs.
"""

from __future__ import annotations

import ast
import time
from contextlib import contextmanager
from pathlib import Path
from typing import Any

import pytest

from backend import captcha_solver as cs
from backend.browser_engine import (
    SEL_COUNTRY_CONTROL,
    SEL_COUNTRY_VALUE,
    SEL_REACT_SELECT_OPTION,
    STAGES,
    FormSession,
)
from backend.browser_manager import BrowserManager

PNG_1X1 = (
    b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"
    b"\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc```\x00\x00"
    b"\x00\x04\x00\x01\xf6\x178U\x00\x00\x00\x00IEND\xaeB`\x82"
)


class FakeLocator:
    def __init__(self, target: FakeTarget, selector: str, idx: int = 0) -> None:
        self._target = target
        self._selector = selector
        self._idx = idx

    @property
    def first(self) -> FakeLocator:
        return FakeLocator(self._target, self._selector, 0)

    @property
    def last(self) -> FakeLocator:
        c = max(1, self.count())
        return FakeLocator(self._target, self._selector, c - 1)

    def nth(self, idx: int) -> FakeLocator:
        return FakeLocator(self._target, self._selector, idx)

    def filter(self, **kwargs: Any) -> FakeLocator:
        return self

    def count(self) -> int:
        return self._target.match_count(self._selector)

    def all(self) -> list[FakeLocator]:
        return [FakeLocator(self._target, self._selector, i) for i in range(self.count())]

    def is_visible(self, timeout: int = 1000) -> bool:
        return self._target.is_visible(self._selector, self._idx)

    def is_enabled(self, timeout: int = 1000) -> bool:
        return self._target.is_enabled(self._selector, self._idx)

    def is_disabled(self, timeout: int = 1000) -> bool:
        return not self.is_enabled(timeout=timeout)

    def is_checked(self, timeout: int = 1000) -> bool:
        return self._target.is_checked(self._selector, self._idx)

    def wait_for(self, state: str = "visible", timeout: int = 5000) -> None:
        if self.count() == 0:
            raise TimeoutError(f"locator {self._selector!r} not found")

    def scroll_into_view_if_needed(self, timeout: int = 4000) -> None:
        self._target.actions.append(("scroll", self._selector))

    def click(self, timeout: int = 5000, force: bool = False) -> None:
        self._target.click_selector(self._selector, self._idx)

    def check(self, timeout: int = 5000, force: bool = False) -> None:
        self._target.check_selector(self._selector, self._idx)

    def fill(self, value: str, timeout: int = 5000) -> None:
        self._target.set_value(self._selector, value)

    def type(self, value: str, delay: int = 0, timeout: int = 5000) -> None:
        self._target.type_value(self._selector, value)

    def press_sequentially(self, value: str, delay: int = 0, timeout: int = 5000) -> None:
        self._target.type_value(self._selector, value)

    def select_option(self, value: str, timeout: int = 5000) -> None:
        self._target.set_value(self._selector, str(value))

    def input_value(self, timeout: int = 1500) -> str:
        return self._target.get_value(self._selector, self._idx)

    def get_attribute(self, name: str, timeout: int = 1500) -> str | None:
        return self._target.get_attribute(self._selector, self._idx, name)

    def inner_text(self, timeout: int = 1500) -> str:
        return self._target.get_inner_text(self._selector, self._idx)

    def screenshot(self, timeout: int = 5000, animations: str = "disabled") -> bytes:
        return PNG_1X1


class FakeTarget:
    def __init__(self, url: str = "") -> None:
        self.url = url
        self.actions: list[tuple[str, Any]] = []
        self.values: dict[str, str] = {}
        self.checked: dict[str, bool] = {}
        self.visible: set[str] = set()
        self.disabled: set[str] = set()
        self.errors: list[str] = []
        self.body_text: str = ""
        self.traps: list[tuple[str, str]] = [
            ("fn_signup_trap", ""),
            ("ln_signup_trap", ""),
            ("em_signup_trap", ""),
        ]
        self.tiles_pressed: list[bool] = [False] * 9
        self.challenge_prompt: str = "Please click each image containing a lamp"
        self.submit_label: str = "Verify"
        self._detached: bool = False

    def evaluate(self, *args: Any, **kwargs: Any) -> Any:
        raise AssertionError("JS evaluate() must NEVER be called by the refactored driver!")

    def eval_on_selector_all(self, *args: Any, **kwargs: Any) -> Any:
        raise AssertionError("JS eval_on_selector_all() must NEVER be called by the refactored driver!")

    def is_detached(self) -> bool:
        return self._detached

    def locator(self, selector: str) -> FakeLocator:
        return FakeLocator(self, selector)

    def wait_for_timeout(self, ms: int) -> None:
        pass

    def inner_text(self, selector: str, timeout: int = 2000) -> str:
        if selector == "body":
            return self.body_text
        if selector in (".prompt-text", ".challenge-prompt"):
            return self.challenge_prompt
        return ""

    def match_count(self, selector: str) -> int:
        if "_signup_" in selector:
            return len(self.traps)
        if "error" in selector and "invalid" in selector and "alert" in selector:
            return len(self.errors)
        if selector in (".task", "[aria-label^='Challenge Image']"):
            return len(self.tiles_pressed) if "frame=challenge" in self.url else 0
        if selector in self.visible:
            return 1
        if selector == SEL_COUNTRY_VALUE:
            return 1 if self.values.get(SEL_COUNTRY_VALUE) else 0
        # Match wildcard selectors for dropdown options & controls
        for v in self.visible:
            if selector == v:
                return 1
            if "has-text(" in selector:
                prefix, rest = selector.split(":has-text(", 1)
                wanted_text = rest.split(")", 1)[0].strip().strip("'\"")
                if prefix in v or v.startswith(prefix):
                    if ":has-text(" in v:
                        v_text = v.split(":has-text(", 1)[1].split(")", 1)[0].strip().strip("'\"")
                        if wanted_text.lower() not in v_text.lower():
                            continue
                    return 1
            if selector.startswith("[class*='-option']") and v == "[class*='-option']":
                return 1
        return 0

    def is_visible(self, selector: str, idx: int) -> bool:
        if "error" in selector and "invalid" in selector and "alert" in selector:
            return idx < len(self.errors)
        return self.match_count(selector) > 0

    def is_enabled(self, selector: str, idx: int) -> bool:
        return selector not in self.disabled

    def is_checked(self, selector: str, idx: int) -> bool:
        return self.checked.get(selector, False)

    def click_selector(self, selector: str, idx: int) -> None:
        self.actions.append(("click", selector, idx))
        if selector in (".task", "[aria-label^='Challenge Image']") and idx < len(self.tiles_pressed):
            self.tiles_pressed[idx] = not self.tiles_pressed[idx]
        if "label:has-text(" in selector or "label[for=" in selector:
            self.checked[selector] = True
            if "label[for='" in selector:
                target_id = selector.split("label[for='", 1)[1].split("'", 1)[0]
                if target_id:
                    self.checked[f"#{target_id}"] = True

    def check_selector(self, selector: str, idx: int) -> None:
        self.actions.append(("check", selector, idx))
        self.checked[selector] = True

    def set_value(self, selector: str, value: str) -> None:
        self.actions.append(("fill", selector, value))
        self.values[selector] = value

    def type_value(self, selector: str, value: str) -> None:
        self.actions.append(("type", selector, value))
        self.values[selector] = self.values.get(selector, "") + value

    def get_value(self, selector: str, idx: int) -> str:
        if "_signup_" in selector and idx < len(self.traps):
            return self.traps[idx][1]
        return self.values.get(selector, "")

    def get_attribute(self, selector: str, idx: int, name: str) -> str | None:
        if "_signup_" in selector and name == "id" and idx < len(self.traps):
            return self.traps[idx][0]
        if selector in (".task", "[aria-label^='Challenge Image']") and name == "aria-pressed":
            return "true" if self.tiles_pressed[idx] else "false"
        return None

    def get_inner_text(self, selector: str, idx: int) -> str:
        if "error" in selector and "invalid" in selector and "alert" in selector:
            return self.errors[idx] if idx < len(self.errors) else ""
        if selector == ".button-submit":
            return self.submit_label
        if selector in (".prompt-text", ".challenge-prompt"):
            return self.challenge_prompt
        if selector == "body":
            return self.body_text
        if selector == SEL_COUNTRY_VALUE:
            return self.values.get(SEL_COUNTRY_VALUE, "")
        return ""


class FakeKeyboard:
    def __init__(self, page: FakePage) -> None:
        self._page = page

    def type(self, text: str, delay: int = 0) -> None:
        self._page.actions.append(("keyboard.type", text))


class FakeMouse:
    def __init__(self, page: FakePage) -> None:
        self._page = page

    def click(self, x: float, y: float) -> None:
        self._page.actions.append(("mouse.click", (x, y)))


class FakePage(FakeTarget):
    def __init__(self, *, payment_mode: str = "success") -> None:
        super().__init__(url="about:blank")
        self.main_frame = self
        self.frames: list[Any] = [self]
        self.keyboard = FakeKeyboard(self)
        self.mouse = FakeMouse(self)
        self.payment_mode = payment_mode  # "success" | "crashed_iframe" | "declined"
        self.payment_frame: FakeTarget | None = None

    def goto(self, url: str, wait_until: str = "domcontentloaded", timeout: int = 90000) -> None:
        self.url = url
        self.actions.append(("goto", url))
        if "verify" in url or "token=" in url:
            # Stage 2 Account page
            self.visible = {
                "input[name='password']",
                "input[name='matchPassword']",
                "#individual-customer-radio",
                "#corporate-customer-radio",
                "#accountNameInput",
                "[class*='control']:has(#react-select-3-input)",
                "[class*='-option']",
                "label:has-text('home region cannot be changed')",
                "button:has-text('Continue')",
            }
            self.disabled = set()
        else:
            # Stage 1 Identity page
            self.visible = {
                SEL_COUNTRY_CONTROL,
                SEL_REACT_SELECT_OPTION,
                "[class*='-option']",
                "#firstName",
                "#lastName",
                "#email",
                "#verifyMyEmail",
                "textarea[name='h-captcha-response']",
            }
            # Simulate captcha already cleared by setting token
            self.values["textarea[name='h-captcha-response']"] = "tok_" + ("x" * 60)
            self.disabled = set()

    def click(self, selector: str, force: bool = False, timeout: int = 10000) -> None:
        self.click_selector(selector, 0)

    def click_selector(self, selector: str, idx: int) -> None:
        super().click_selector(selector, idx)
        if selector == SEL_REACT_SELECT_OPTION and SEL_COUNTRY_CONTROL in self.visible:
            self.values[SEL_COUNTRY_VALUE] = "United States"
        if selector == "button:has-text('Continue')" and "input[name='password']" in self.visible:
            # Transition to Address page
            self.visible = {
                "#address1",
                "#address2",
                "#city",
                "#postalcode",
                "#county",
                "#phoneNumber",
                "[class*='control']:has(#react-select-4-input)",
                "[class*='-option']",
                "button:has-text('Continue')",
            }
        elif selector == "button:has-text('Continue')" and "#address1" in self.visible:
            # Transition to Payment step
            self.visible = {
                "button:has-text('Add payment verification method')",
                "#startMyTrialBtn",
            }
        elif "Add payment verification method" in selector:
            self.visible.add("#ps-cc-button")
        elif selector == "#ps-cc-button":
            if self.payment_mode == "crashed_iframe":
                pf = FakeTarget(url="chrome-error://chromewebdata/")
                pf.body_text = "This site can't be reached ERR_PROXY_CONNECTION_FAILED"
                self.payment_frame = pf
                self.frames = [self, pf]
            else:
                pf = FakeTarget(url="https://secureacceptance.cybersource.com/embedded/pay")
                pf.visible = {
                    "#bill_to_forename",
                    "#bill_to_surname",
                    "label[for='card_type_001']",
                    "label[for='card_type_002']",
                    "#card_type_001",
                    "#card_type_002",
                    "#card_number",
                    "#card_expiry_month",
                    "#card_expiry_year",
                    "#card_cvn",
                    "input[type='submit'][name='commit']",
                }
                orig_click = pf.click_selector

                def _pf_click(sel: str, i: int) -> None:
                    orig_click(sel, i)
                    if "commit" in sel:
                        if self.payment_mode == "declined":
                            self.visible.add("#ps-error-close-button")
                            pf.errors.append("Transaction declined by issuing bank")
                        else:
                            self.visible.add("#ps-success-close-button")

                pf.click_selector = _pf_click  # type: ignore[method-assign]
                self.payment_frame = pf
                self.frames = [self, pf]
        elif selector == "#ps-success-close-button":
            self.visible.discard("#ps-success-close-button")
            self.frames = [self]
            self.visible.add("label:has-text('agree to the terms')")
            self.visible.add("#startMyTrialBtn")
            self.disabled.add("#startMyTrialBtn")
        elif "agree to the terms" in selector or "Agreement" in selector:
            self.disabled.discard("#startMyTrialBtn")
        elif selector == "#startMyTrialBtn":
            self.url = "https://cloud.oracle.com/getting-started"
            self.body_text = "Welcome to Oracle Cloud. Setting up your account."

    def screenshot(self, type: str = "png", full_page: bool = False) -> bytes:
        return PNG_1X1

    def bring_to_front(self) -> None:
        self.actions.append(("bring_to_front", None))


class FakeMail:
    def wait_for_verification_link(self, email: str, *, since: str = "", timeout: int = 240) -> str:
        return "https://signup.oraclecloud.com/verify?token=SUPER_SECRET_QUERY_TOKEN_999"


def _make_pw_factory(page: FakePage):
    class FakeContext:
        def new_page(self) -> FakePage:
            return page

    class FakeBrowser:
        def new_context(self, **kwargs: Any) -> FakeContext:
            return FakeContext()

        def close(self) -> None:
            pass

    class FakeChromium:
        def launch(self, **kwargs: Any) -> FakeBrowser:
            return FakeBrowser()

    class FakePW:
        chromium = FakeChromium()

    @contextmanager
    def _sync_pw():
        yield FakePW()

    return lambda: _sync_pw


SAMPLE_PROFILE = {
    "country": "United States",
    "account_type": "Individual",
    "first_name": "Alex",
    "last_name": "Rivera",
    "email": "alex@example.com",
    "password": "UltraSecret!Password99",
    "account_name": "alex-cloud-01",
    "home_region": "US West (San Jose)",
    "address_line1": "303 N Broadway",
    "city": "Billings",
    "state_province": "Montana",
    "postal_code": "59101",
    "county": "Yellowstone County",
    "phone": "14062080550",
}

SAMPLE_CARD = {
    "id": "card12345678",
    "brand": "mastercard",
    "cardholder_name": "Alex Rivera",
    "cardholder_first": "Alex",
    "cardholder_last": "Rivera",
    "number": "5555555555554444",
    "cvv": "987",
    "exp_month": "10",
    "exp_year": "2029",
}


def test_static_zero_evaluate_in_automation_modules() -> None:
    """Assert via AST that none of the 4 browser automation modules call .evaluate or .eval_on_selector*."""
    root = Path(__file__).resolve().parent.parent / "backend"
    forbidden = {"evaluate", "eval_on_selector", "eval_on_selector_all", "evaluate_handle"}
    for fname in ("browser_engine.py", "browser_manager.py", "captcha_solver.py", "human_input.py", "mcp_captcha.py"):
        tree = ast.parse((root / fname).read_text(encoding="utf-8"), filename=fname)
        for node in ast.walk(tree):
            if isinstance(node, ast.Attribute) and node.attr in forbidden:
                pytest.fail(f"{fname}:{node.lineno} uses forbidden JS eval method '.{node.attr}'")


def test_captcha_solver_native_locators_zero_eval() -> None:
    page = FakePage()
    page.visible.add("textarea[name='h-captcha-response']")
    page.values["textarea[name='h-captcha-response']"] = "abc" * 10
    assert cs.token_length(page) == 30

    ch_frame = FakeTarget(url="https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
    ch_frame.visible.add(".prompt-text")
    page.frames.append(ch_frame)
    res = cs.select_tiles(ch_frame, [1, 5, 9])
    assert res["selected"] == [1, 5, 9]
    assert cs.selected_tiles(ch_frame) == [1, 5, 9]

    ch = cs.read_challenge(ch_frame, attempt=1)
    assert len(ch.tiles) == 9
    assert "lamp" in ch.prompt.lower()

    # Pre-mounted hidden challenge iframe must NOT be treated as an open challenge
    class _HiddenEl:
        def is_visible(self) -> bool:
            return False

        def bounding_box(self) -> dict:
            return {"x": 0, "y": 0, "width": 0, "height": 0}

    hidden_frame = FakeTarget(url="https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
    hidden_frame.frame_element = lambda: _HiddenEl()  # type: ignore[attr-defined]
    hidden_page = FakePage()
    hidden_page.frames = [hidden_frame]
    assert cs.find_challenge_frame(hidden_page) is hidden_frame
    assert cs.find_open_challenge_frame(hidden_page) is None


def test_full_7_stage_driver_flow_redaction_and_screenshots(tmp_path: Path) -> None:
    page = FakePage(payment_mode="success")
    session = FormSession(
        "task001",
        SAMPLE_PROFILE,
        card=SAMPLE_CARD,
        options={
            "auto_solve_captcha": True,
            "auto_email_verify": True,
            "auto_submit_payment": True,
            "auto_start_trial": True,
        },
        screenshots_dir=tmp_path / "shots",
        run_id="run-001",
        mail=FakeMail(),
        keep_alive_seconds=30,
        playwright_factory=_make_pw_factory(page),
        wait_scale=0.005,
    )
    session.start()

    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        snap = session.snapshot()
        if snap["status"] == "completed":
            break
        time.sleep(0.05)

    snap = session.snapshot()
    session.stop()

    assert snap["status"] == "completed"
    assert snap["completed_stages"] == list(STAGES)
    assert snap["blocker"] is None
    assert len(snap["screenshots"]) >= 7

    # Verify card brand selected via label[for='card_type_002'], NOT hidden #card_type_002
    assert page.payment_frame is not None
    pf_clicks = [a[1] for a in page.payment_frame.actions if a[0] == "click"]
    assert "label[for='card_type_002']" in pf_clicks

    # Verify secrets never leaked into English logs or screenshot metadata
    all_log_text = "\n".join(entry["message"] for entry in snap["log"])
    assert "UltraSecret!Password99" not in all_log_text
    assert "5555555555554444" not in all_log_text
    assert "987" not in all_log_text
    assert "SUPER_SECRET_QUERY_TOKEN_999" not in all_log_text
    assert len(snap["log"]) >= 10


@pytest.mark.parametrize("mode,expected_word", [("crashed_iframe", "proxy"), ("declined", "declined")])
def test_payment_blockers_keep_browser_alive_and_allow_skip(tmp_path: Path, mode: str, expected_word: str) -> None:
    page = FakePage(payment_mode=mode)
    mgr = BrowserManager(
        screenshots_dir=tmp_path / "shots",
        mail=FakeMail(),
        playwright_factory=_make_pw_factory(page),
        wait_scale=0.005,
    )
    mgr.start(
        "task002",
        SAMPLE_PROFILE,
        card=SAMPLE_CARD,
        options={"auto_solve_captcha": True, "auto_email_verify": True, "auto_submit_payment": True, "auto_start_trial": False},
        run_id="run-002",
    )

    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        snap = mgr.snapshot()
        if snap["status"] == "awaiting_human" and snap["blocker"] and snap["blocker"]["stage"] == "stage3_payment":
            break
        time.sleep(0.05)

    snap = mgr.snapshot()
    assert snap["status"] == "awaiting_human"
    assert snap["blocker"] is not None
    assert snap["blocker"]["stage"] == "stage3_payment"
    assert expected_word in (snap["blocker"]["reason"] + " " + snap["blocker"]["hint"]).lower()
    assert snap["blocker"]["screenshot_url"].startswith("/api/screenshots/task002/run-002/")

    # Operator can skip blocked stage and advance without crashing browser
    mgr.skip_stage("stage3_payment")
    time.sleep(0.25)
    snap2 = mgr.snapshot()
    assert "stage3_payment" in snap2["completed_stages"] or snap2["stage_states"]["stage3_payment"]["status"] == "skipped"
    mgr.stop()


def test_pause_resume_and_retry_stage_interactive_controls(tmp_path: Path) -> None:
    page = FakePage(payment_mode="success")
    mgr = BrowserManager(
        screenshots_dir=tmp_path / "shots",
        mail=FakeMail(),
        playwright_factory=_make_pw_factory(page),
        wait_scale=0.02,
    )
    mgr.start(
        "task003",
        SAMPLE_PROFILE,
        card=SAMPLE_CARD,
        options={"auto_solve_captcha": True, "auto_email_verify": True, "auto_submit_payment": True, "auto_start_trial": False},
        run_id="run-003",
    )
    time.sleep(0.05)
    mgr.pause()

    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline:
        snap = mgr.snapshot()
        if snap["status"] == "paused":
            break
        time.sleep(0.03)
    snap = mgr.snapshot()
    assert snap["status"] == "paused"
    assert snap["blocker"] is not None
    assert "paused" in snap["blocker"]["reason"].lower()

    # Retry stage1_basic and let it progress to awaiting_human at stage3_submit (auto_start_trial=False)
    mgr.retry_stage("stage1_basic")
    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        snap = mgr.snapshot()
        if snap["status"] == "awaiting_human" and snap["current_stage"] == "stage3_submit":
            break
        time.sleep(0.05)
    snap = mgr.snapshot()
    assert snap["current_stage"] == "stage3_submit"
    assert snap["stage_states"]["stage1_basic"]["attempts"] >= 2
    mgr.stop()


def test_multi_session_concurrent_proxies_focus_and_capacity(tmp_path: Path) -> None:
    pages_by_proxy: dict[str, FakePage] = {}
    launch_proxies: list[str] = []

    def _multi_pw_factory():
        class FakeContext:
            def __init__(self, page: FakePage) -> None:
                self._page = page

            def new_page(self) -> FakePage:
                return self._page

        class FakeBrowser:
            def __init__(self, page: FakePage) -> None:
                self._page = page

            def new_context(self, **kwargs: Any) -> FakeContext:
                return FakeContext(self._page)

            def close(self) -> None:
                pass

        class FakeChromium:
            def launch(self, **kwargs: Any) -> FakeBrowser:
                proxy_cfg = kwargs.get("proxy") or {}
                server = str(proxy_cfg.get("server") or "")
                launch_proxies.append(server)
                page = FakePage(payment_mode="success")
                pages_by_proxy[server] = page
                return FakeBrowser(page)

        class FakePW:
            chromium = FakeChromium()

        @contextmanager
        def _sync_pw():
            yield FakePW()

        return _sync_pw

    mgr = BrowserManager(
        screenshots_dir=tmp_path / "shots",
        mail=FakeMail(),
        playwright_factory=_multi_pw_factory,
        wait_scale=0.005,
        max_concurrent=2,
    )

    opts = {
        "auto_solve_captcha": True,
        "auto_email_verify": True,
        "auto_submit_payment": True,
        "auto_start_trial": False,  # pauses at stage3_submit so both sessions stay active concurrently
    }

    mgr.start("taskA", SAMPLE_PROFILE, card=SAMPLE_CARD, options=opts, proxy_url="socks5://127.0.0.1:10808", run_id="run-A")
    mgr.start("taskB", SAMPLE_PROFILE, card=SAMPLE_CARD, options=opts, proxy_url="socks5://127.0.0.1:10820", run_id="run-B")

    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        sA = mgr.snapshot("taskA")
        sB = mgr.snapshot("taskB")
        if sA["status"] == "awaiting_human" and sB["status"] == "awaiting_human":
            break
        time.sleep(0.05)

    assert mgr.active is True
    assert mgr.active_count == 2
    assert set(mgr.active_task_ids) == {"taskA", "taskB"}
    assert mgr.can_start_more is False
    assert mgr.has_session("taskA") is True
    assert mgr.has_session("taskB") is True
    assert set(launch_proxies) == {"socks5://127.0.0.1:10808", "socks5://127.0.0.1:10820"}

    # 3rd concurrent session rejected at capacity
    with pytest.raises(RuntimeError, match="maximum concurrent browser sessions"):
        mgr.start("taskC", SAMPLE_PROFILE, card=SAMPLE_CARD, options=opts, proxy_url="socks5://127.0.0.1:10830", run_id="run-C")

    # Focus switching invokes native bring_to_front() and updates default snapshot
    focused = mgr.focus("taskA")
    assert focused["task_id"] == "taskA"
    assert mgr.active_task_id == "taskA"
    assert mgr.snapshot()["task_id"] == "taskA"
    assert mgr._session is not None and mgr._session.task_id == "taskA"
    assert ("bring_to_front", None) in pages_by_proxy["socks5://127.0.0.1:10808"].actions

    sessions = mgr.sessions_snapshot()
    assert len(sessions) == 2
    assert sessions[0]["task_id"] == "taskA"
    assert sessions[0]["focused"] is True

    # Stop only taskA; taskB remains active
    mgr.stop(task_id="taskA")
    assert mgr.snapshot("taskA")["status"] == "stopped"
    assert mgr.snapshot("taskB")["status"] == "awaiting_human"
    assert mgr.active_task_ids == ["taskB"]
    assert mgr.can_start_more is True

    # Stop all remaining sessions
    mgr.stop()
    assert mgr.active_count == 0
    assert mgr.active is False


def test_concurrent_captcha_solver_lock_serializes_access(tmp_path: Path) -> None:
    import threading
    from backend.mcp_captcha import BrowserCommandQueue

    active_solves = 0
    max_overlap = 0
    overlap_lock = threading.Lock()
    bound_pages: list[Any] = []

    class FakeBridge:
        def __init__(self) -> None:
            self.commands = BrowserCommandQueue()

        def bind(self, page: Any) -> None:
            bound_pages.append(page)

    class FakeSolver:
        def solve(self, on_event: Any = None) -> dict[str, Any]:
            nonlocal active_solves, max_overlap
            with overlap_lock:
                active_solves += 1
                max_overlap = max(max_overlap, active_solves)
            time.sleep(0.15)
            with overlap_lock:
                active_solves -= 1
            return {"solved": True}

    def _make_captcha_page() -> FakePage:
        p = FakePage()
        ch = FakeTarget(url="https://newassets.hcaptcha.com/captcha/v1/hcaptcha.html#frame=challenge")
        ch.visible.add(".prompt-text")
        p.frames = [p, ch]
        p.visible.add("#verifyMyEmail")
        p.disabled.add("#verifyMyEmail")
        return p

    bridge = FakeBridge()
    solver = FakeSolver()
    p1 = _make_captcha_page()
    p2 = _make_captcha_page()

    s1 = FormSession("cap1", SAMPLE_PROFILE, bridge=bridge, solver=solver, wait_scale=0.01)
    s2 = FormSession("cap2", SAMPLE_PROFILE, bridge=bridge, solver=solver, wait_scale=0.01)
    results: list[bool] = []

    def _worker(sess: FormSession, page: FakePage) -> None:
        results.append(sess._solve_with_agent(page))

    t1 = threading.Thread(target=_worker, args=(s1, p1))
    t2 = threading.Thread(target=_worker, args=(s2, p2))
    t1.start()
    t2.start()
    t1.join(timeout=5.0)
    t2.join(timeout=5.0)

    assert results == [True, True]
    assert max_overlap == 1
    assert len(bound_pages) == 2


def test_stage_prerequisite_blocks_stage2_without_verification_link(tmp_path: Path) -> None:
    page = FakePage(payment_mode="success")
    session = FormSession(
        "prereq-1",
        SAMPLE_PROFILE,
        card=SAMPLE_CARD,
        start_stage="stage2_account",
        screenshots_dir=tmp_path / "shots",
        run_id="run-prereq",
        keep_alive_seconds=30,
        playwright_factory=_make_pw_factory(page),
        wait_scale=0.005,
    )
    session.start()
    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline:
        snap = session.snapshot()
        if snap["status"] == "awaiting_human" and snap["blocker"]:
            break
        time.sleep(0.03)
    snap = session.snapshot()
    assert snap["status"] == "awaiting_human"
    assert snap["blocker"]["stage"] == "stage2_account"
    assert "stage1_email" in snap["blocker"]["reason"]
    assert "verification link" in snap["blocker"]["reason"].lower()

    # Live debug inspect, query, and screenshot_b64 work while awaiting_human; exec_python is disabled
    live = session.inspect_live()
    assert live["page_open"] is True
    assert isinstance(live["frames"], list)
    q = session.debug_action({"action": "query", "selector": "body"})
    assert q["ok"] is True
    with pytest.raises(ValueError, match="permanently disabled"):
        session.debug_action({"action": "exec_python", "code": "print('hi'); result = len(frames)"})
    snap_res = session.debug_action({"action": "screenshot_b64", "quality": 60, "max_width": 640})
    assert snap_res["ok"] is True
    assert len(snap_res["base64"]) > 10
    session.stop()


def test_payment_cc_button_inside_iframe_and_site_error_detection(tmp_path: Path) -> None:
    page = FakePage(payment_mode="success")
    # Put #ps-cc-button inside a modal iframe (NOT on top page)
    modal_frame = FakeTarget(url="https://payment.oraclecloud.com/modal")
    modal_frame.visible.add("#ps-cc-button")

    orig_click = page.click_selector

    def _click_override(selector: str, index: int = 0) -> None:
        if "Add payment verification method" in selector:
            page.frames.append(modal_frame)
            return
        orig_click(selector, index)

    def _modal_click(selector: str, index: int = 0) -> None:
        if selector == "#ps-cc-button":
            page.click_selector("#ps-cc-button", index)

    page.click_selector = _click_override  # type: ignore[method-assign]
    modal_frame.click_selector = _modal_click  # type: ignore[method-assign]

    session = FormSession(
        "iframe-cc",
        SAMPLE_PROFILE,
        card=SAMPLE_CARD,
        options={"auto_solve_captcha": True, "auto_email_verify": True, "auto_submit_payment": True, "auto_start_trial": True},
        screenshots_dir=tmp_path / "shots",
        run_id="run-iframe-cc",
        mail=FakeMail(),
        keep_alive_seconds=10,
        playwright_factory=_make_pw_factory(page),
        wait_scale=0.005,
    )
    session.start()
    deadline = time.monotonic() + 10.0
    while time.monotonic() < deadline:
        snap = session.snapshot()
        if snap["status"] == "completed":
            break
        time.sleep(0.05)
    snap = session.snapshot()
    assert snap["status"] == "completed", snap
    assert snap["stage_states"]["stage1_email"]["output"]["has_verification_link"] is True
    assert snap["stage_states"]["stage3_payment"]["output"]["payment_verified"] is True
    session.stop()


def test_country_selection_failure_blocks_stage_instead_of_continuing() -> None:
    from backend.browser_engine import _StageBlocked

    page = FakePage()
    real_goto = page.goto

    def goto_without_option(url: str, **kwargs: Any) -> None:
        real_goto(url, **kwargs)
        page.visible.discard(SEL_REACT_SELECT_OPTION)  # the menu never shows the wanted option

    page.goto = goto_without_option  # type: ignore[method-assign]
    page.goto("https://example.test/signup")
    session = FormSession("country", SAMPLE_PROFILE, wait_scale=0.01)

    assert session._select_country(page, "United States", attempts=2) is False
    with pytest.raises(_StageBlocked):
        session._stage1_basic(page)


def test_country_selection_confirms_the_shown_value() -> None:
    page = FakePage()
    page.goto("https://example.test/signup")
    session = FormSession("country-ok", SAMPLE_PROFILE, wait_scale=0.01)

    assert session._select_country(page, "United States") is True
    assert session._stage1_form_issues(page) == ["first_name", "last_name", "email"]


def test_typ_falls_back_to_fill_when_typed_text_went_elsewhere() -> None:
    page = FakePage()
    page.goto("https://example.test/signup")
    session = FormSession("typ", SAMPLE_PROFILE, wait_scale=0.01)
    session._page = page
    # FakeKeyboard swallows keystrokes, like typing into an input that never got focus.
    page.keyboard.down = lambda key: None  # type: ignore[attr-defined]
    page.keyboard.up = lambda key: None  # type: ignore[attr-defined]

    assert session._typ(page, "#firstName", "John", "First Name") is True
    assert page.values.get("#firstName") == "John"


def test_stage1_blur_never_clicks_fixed_coordinates() -> None:
    page = FakePage()
    page.goto("https://example.test/signup")
    session = FormSession("blur", SAMPLE_PROFILE, wait_scale=0.01)
    session._blur_stage1_form(page)
    assert not [a for a in page.actions if a[0] == "mouse.click"]


def test_stage1_failure_reloads_the_page_and_starts_over() -> None:
    from backend.browser_engine import _Stage1Retry

    page = FakePage()
    session = FormSession("reload", SAMPLE_PROFILE, wait_scale=0.01)
    calls = {"captcha": 0}

    def flaky_captcha(_page: Any) -> None:
        calls["captcha"] += 1
        if calls["captcha"] == 1:
            raise _Stage1Retry("hCaptcha not passed")

    session._pass_captcha = flaky_captcha  # type: ignore[method-assign]
    session._stage1_basic(page)

    gotos = [a for a in page.actions if a[0] == "goto"]
    assert len(gotos) == 2  # second try opened a fresh page
    assert calls["captcha"] == 2
    assert session._get_stage_output("stage1_basic").get("verify_email_clicked") is True


def test_legacy_stage1_captcha_maps_to_stage1_basic() -> None:
    session = FormSession("legacy", SAMPLE_PROFILE, start_stage="stage1_captcha", wait_scale=0.01)
    assert session.start_stage == "stage1_basic"
