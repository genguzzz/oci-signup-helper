"""Thread-safe bridge between the Playwright browser thread and the captcha solver.

Playwright's sync API is bound to the thread that created the page, so background
workers (such as the Vision API captcha solver and the live debugger) funnel
page operations through BrowserCommandQueue to execute safely on the browser thread.
"""

from __future__ import annotations

import logging
import queue
import threading
from typing import Any, Callable

log = logging.getLogger("selfhost_helper.captcha_bridge")


class _Slot:
    __slots__ = ("fn", "event", "value", "error")

    def __init__(self, fn: Callable[[], Any]) -> None:
        self.fn = fn
        self.event = threading.Event()
        self.value: Any = None
        self.error: BaseException | None = None


class BrowserCommandQueue:
    """Runs callables on the browser thread and hands results back to callers."""

    def __init__(self) -> None:
        self._q: "queue.Queue[_Slot]" = queue.Queue()

    def call(self, fn: Callable[[], Any], timeout: float = 60.0) -> Any:
        slot = _Slot(fn)
        self._q.put(slot)
        if not slot.event.wait(timeout):
            raise TimeoutError("Browser thread did not respond in time")
        if slot.error is not None:
            raise slot.error
        return slot.value

    def serve(self, idle: float = 0.2) -> int:
        """Execute queued callables on the browser thread, then return count executed.

        Waits at most `idle` seconds for the first callable, then drains any
        additional immediately-queued callables without extra waiting.
        """
        ran = 0
        try:
            slot = self._q.get(timeout=max(0.0, idle))
        except queue.Empty:
            return 0
        while True:
            try:
                slot.value = slot.fn()
            except BaseException as exc:  # noqa: BLE001 - handed to the caller
                slot.error = exc
            finally:
                slot.event.set()
            ran += 1
            try:
                slot = self._q.get_nowait()
            except queue.Empty:
                return ran


class CaptchaBridge:
    """State shared between the browser thread and the Vision API captcha solver."""

    def __init__(self) -> None:
        self.commands = BrowserCommandQueue()
        self.lock = threading.RLock()
        self.page: Any = None
        self.attempt = 0
        self.last_submit: dict[str, Any] = {}
        self.solved = threading.Event()
        self.failed = threading.Event()
        self.log: list[str] = []

    def bind(self, page: Any) -> None:
        with self.lock:
            self.page = page
            self.attempt = 0
            self.last_submit = {}
            self.solved.clear()
            self.failed.clear()
            self.log = []

    def note(self, message: str, *, log_it: bool = True) -> None:
        with self.lock:
            self.log.append(message)
            self.log = self.log[-40:]
        if log_it:
            log.info("%s", message)
