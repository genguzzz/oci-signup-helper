"""Account page behaviour that matters on a stage retry and for countries with extra fields.

- Alternate Name (shown for e.g. China) is filled with English letters only.
- A retry does not untick an acknowledgement box that is already checked.
- A retry does not retype unchanged values (that restarts the site's async checks).
"""

from __future__ import annotations

from typing import Any

from selfhost_helper.browser_engine import FormSession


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


def test_department_name_defaults_to_personal_and_blurs() -> None:
    page = Page({DEPT})
    _session()._fill_department_name(page)
    assert page.values[DEPT] == "Personal"
    assert page.keyboard.pressed == ["Tab"]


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
