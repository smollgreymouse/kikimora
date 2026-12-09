#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Focused contract test for the installed journey's AT-SPI autostart driver.

Run only on the Ubuntu acceptance VM, like the rest of the desktop acceptance
tests. The fake nodes exercise AT-SPI discovery/actions; they do not replace the
required installed GNOME/Wayland journey.
"""

import importlib.util
import pathlib
import sys
import types


DRIVER = pathlib.Path(__file__).with_name("installed_desktop_journey.py")


class FakeStateSet:
    def __init__(self, node):
        self.node = node

    def contains(self, state):
        return state == "selected" and self.node.selected


class FakeAction:
    def __init__(self, node):
        self.node = node
        self.nActions = 1

    def getName(self, _index):
        return "press"

    def doAction(self, _index):
        self.node.activate()


class FakeNode:
    def __init__(self, role, name, children=(), activate=None):
        self.role = role
        self._name = name
        self.children = list(children)
        self.selected = False
        self._activate = activate or (lambda: None)

    @property
    def name(self):
        return self._name() if callable(self._name) else self._name

    @property
    def childCount(self):
        return len(self.children)

    def getChildAtIndex(self, index):
        return self.children[index]

    def getRoleName(self):
        return self.role

    def get_path(self):
        return str(id(self))

    def getState(self):
        return FakeStateSet(self)

    def queryAction(self):
        return FakeAction(self)

    def activate(self):
        self._activate()


class Fixture:
    def __init__(self):
        self.enabled = False
        self.settings = FakeNode("page tab", "Настройки")
        self.settings._activate = lambda: setattr(self.settings, "selected", True)
        self.toggle = FakeNode(
            "push button",
            lambda: "Автозапуск: включён" if self.enabled else "Автозапуск: выключен",
            activate=lambda: setattr(self, "enabled", not self.enabled),
        )
        self.window = FakeNode("frame", "Kikimora window", [self.settings, self.toggle])
        self.app = FakeNode("application", "Kikimora", [self.window])


def load_driver():
    sys.modules["pyatspi"] = types.SimpleNamespace(STATE_SELECTED="selected")
    spec = importlib.util.spec_from_file_location("installed_desktop_journey", DRIVER)
    driver = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(driver)
    driver._step_log = None
    return driver


def main():
    driver = load_driver()
    fixture = Fixture()
    driver.wait_application = lambda _name, _timeout: fixture.app
    driver._failures.clear()

    events = []

    def record(step, ok, detail):
        event = {"step": step, "ok": bool(ok), "detail": str(detail)}
        events.append(event)
        if not ok:
            driver._failures.append(event)
        return event

    driver.log_step = record
    driver.run_autostart_journey("on")
    assert fixture.settings.selected
    assert fixture.enabled
    assert events[-1]["step"] == "autostart-state" and events[-1]["ok"]

    driver._failures.clear()
    events.clear()
    driver.run_autostart_journey("off")
    assert not fixture.enabled
    assert events[-1]["step"] == "autostart-state" and events[-1]["ok"]

    driver._failures.clear()
    events.clear()
    original_argv = sys.argv
    try:
        sys.argv = [str(DRIVER), "unused-steps.jsonl", "--autostart=off"]
        assert driver.main() == driver.EXIT_AUTHORIZED
    finally:
        sys.argv = original_argv
    assert events[-1]["step"] == "exit"
    assert events[-1]["detail"] == "autostart_updated"
    print("PASS: accessible autostart on/off actions and mode-specific verdict")


if __name__ == "__main__":
    main()
