"""Account page behaviour that matters on a stage retry and for countries with extra fields.

- Alternate Name (shown for e.g. China) is filled with English letters only.
- A retry does not untick an acknowledgement box that is already checked.
- A retry does not retype unchanged values (that restarts the site's async checks).
"""

from __future__ import annotations

from typing import Any

from backend.browser_engine import FormSession


class Box:
    def __init__(self, page: Page, sel: str) -> None:
        self.page, self.sel = page, sel

    @property
    def first(self) -> Box:
        return self

    def nth(self, idx: int) -> Box:
        return self

    def count(self) -> int:
        return 1 if self.sel in self.page.present else 0

    def locator(self, sel: str) -> Box:
        return Box(self.page, f"{self.sel} >> {sel}")

    def is_visible(self, timeout: int = 0) -> bool:
        return self.count() > 0

    def is_checked(self, timeout: int = 0) -> bool:
        return self.page.checked

    def input_value(self, timeout: int = 0) -> str:
        return self.page.values.get(self.sel, "")

    def get_attribute(self, name: str, timeout: int = 0) -> str | None:
        return None

    def scroll_into_view_if_needed(self, timeout: int = 0) -> None:
        pass

    def click(self, timeout: int = 0) -> None:
        self.page.clicks.append(self.sel)
        if self.sel.startswith("label"):
            self.page.checked = not self.page.checked

    def fill(self, value: str) -> None:
        self.page.values[self.sel] = value

    def type(self, value: str, delay: int = 0) -> None:
        self.page.typed.append((self.sel, value))
        self.page.values[self.sel] = self.page.values.get(self.sel, "") + value


class Keyboard:
    def __init__(self) -> None:
        self.pressed: list[str] = []

    def press(self, key: str) -> None:
        self.pressed.append(key)


class Page:
    def __init__(self, present: set[str]) -> None:
        self.present = present
        self.values: dict[str, str] = {}
        self.clicks: list[str] = []
        self.typed: list[tuple[str, str]] = []
        self.checked = False
        self.keyboard = Keyboard()

    def locator(self, sel: str) -> Box:
        return Box(self, sel)


LABEL = "label:has-text('home region cannot be changed')"
BOX = f"{LABEL} >> input[type='checkbox']"


def _session(**profile: Any) -> FormSession:
    base = {"first_name": "Wenjie", "last_name": "Zeng"}
    base.update(profile)
    return FormSession("t1", base, wait_scale=0.01)


def test_tick_box_leaves_an_already_checked_box_alone() -> None:
    page = Page({LABEL, BOX})
    page.checked = True
    assert _session()._tick_box(page, [LABEL], "ack") is True
    assert page.checked is True
    assert LABEL not in page.clicks


def test_tick_box_checks_an_unchecked_box_once() -> None:
    page = Page({LABEL, BOX})
    assert _session()._tick_box(page, [LABEL], "ack") is True
    assert page.checked is True
    assert page.clicks.count(LABEL) == 1


def test_alternate_name_defaults_to_english_first_last() -> None:
    page = Page({"#alternateName"})
    _session()._fill_alternate_name(page)
    assert page.values["#alternateName"] == "Wenjie Zeng"


def test_alternate_name_strips_non_english_characters() -> None:
    page = Page({"#alternateName"})
    _session(alternate_name="曾 Wen-jie")._fill_alternate_name(page)
    assert page.values["#alternateName"] == "Wen jie"


def test_alternate_name_skipped_when_field_absent_or_filled() -> None:
    page = Page(set())
    _session()._fill_alternate_name(page)
    assert page.typed == []
    page = Page({"#alternateName"})
    page.values["#alternateName"] = "Zeng Wenjie"
    _session()._fill_alternate_name(page)
    assert page.typed == []


def test_unchanged_value_is_not_retyped() -> None:
    page = Page({"#accountNameInput"})
    page.values["#accountNameInput"] = "acme01"
    assert _session()._typ_if_changed(page, "#accountNameInput", "acme01", "Account Name") is True
    assert page.typed == []
    assert _session()._typ_if_changed(page, "#accountNameInput", "acme02", "Account Name") is True
    assert page.values["#accountNameInput"] == "acme02"


DEPT = "input[name='departmentName']"


JOB = "input[name='jobTitle']"


def test_department_name_defaults_and_blurs() -> None:
    page = Page({DEPT})
    _session()._fill_department_name(page)
    assert page.values[DEPT] == "IT Department"
    assert page.keyboard.pressed == ["Tab"]


def test_department_and_job_title_filled_together() -> None:
    page = Page({DEPT, JOB})
    _session(department_name="Engineering", job_title="Developer")._fill_department_name(page)
    assert page.values[DEPT] == "Engineering"
    assert page.values[JOB] == "Developer"
    assert page.keyboard.pressed == ["Tab"]


def test_job_title_defaults_when_blank() -> None:
    page = Page({DEPT, JOB})
    _session()._fill_department_name(page)
    assert page.values[JOB] == "Backend Engineer"


def test_department_name_uses_profile_value_when_set() -> None:
    page = Page({DEPT})
    _session(department_name="Engineering")._fill_department_name(page)
    assert page.values[DEPT] == "Engineering"
    assert page.keyboard.pressed == ["Tab"]


def test_department_name_skipped_when_absent_or_filled() -> None:
    page = Page(set())
    _session()._fill_department_name(page)
    assert page.typed == []
    assert page.keyboard.pressed == []

    page = Page({DEPT})
    page.values[DEPT] = "Research"
    _session()._fill_department_name(page)
    assert page.typed == []
    assert page.keyboard.pressed == []


class DelayedPaymentFrame:
    """Simulates CyberSource iframe whose card-type radios render after N count() polls."""

    def __init__(self, *, delay_polls: int = 2, label_checks_radio: bool = True, present: bool = True) -> None:
        self.delay_polls = delay_polls
        self.label_checks_radio = label_checks_radio
        self.present = present
        self.polls = 0
        self.radio_checked = False
        self.actions: list[tuple[str, str]] = []

    def locator(self, sel: str) -> Any:
        frame = self

        class _Loc:
            @property
            def first(self) -> Any:
                return self

            def count(self) -> int:
                frame.polls += 1
                if not frame.present or frame.polls <= frame.delay_polls:
                    return 0
                return 1 if sel in ("label[for='card_type_002']", "#card_type_002") else 0

            def is_visible(self, timeout: int = 0) -> bool:
                return self.count() > 0

            def scroll_into_view_if_needed(self, timeout: int = 0) -> None:
                pass

            def click(self, timeout: int = 0, force: bool = False) -> None:
                frame.actions.append(("click", sel))
                if sel == "label[for='card_type_002']" and frame.label_checks_radio:
                    frame.radio_checked = True

            def check(self, timeout: int = 0, force: bool = False) -> None:
                frame.actions.append(("check", sel))
                if sel == "#card_type_002":
                    frame.radio_checked = True

            def is_checked(self, timeout: int = 0) -> bool:
                return frame.radio_checked

        return _Loc()


MC_BRAND = {"code": "002", "label": "Mastercard", "selector": "#card_type_002"}


def test_select_card_brand_waits_for_delayed_iframe_render() -> None:
    frame = DelayedPaymentFrame(delay_polls=3, label_checks_radio=True)
    _session()._select_card_brand(frame, MC_BRAND)
    assert frame.radio_checked is True
    assert ("click", "label[for='card_type_002']") in frame.actions


def test_select_card_brand_falls_back_to_radio_check_if_label_leaves_unchecked() -> None:
    frame = DelayedPaymentFrame(delay_polls=0, label_checks_radio=False)
    _session()._select_card_brand(frame, MC_BRAND)
    assert frame.radio_checked is True
    assert ("click", "label[for='card_type_002']") in frame.actions
    assert ("check", "#card_type_002") in frame.actions


def test_select_card_brand_blocks_instead_of_silently_skipping_when_absent() -> None:
    import pytest

    from backend.browser_engine import _StageBlocked

    frame = DelayedPaymentFrame(present=False)
    with pytest.raises(_StageBlocked):
        _session()._select_card_brand(frame, MC_BRAND)
