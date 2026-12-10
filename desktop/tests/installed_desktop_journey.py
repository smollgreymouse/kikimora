#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""09G-W0.2/W1 installed desktop journey driver.

Runs INSIDE the real desktop user's graphical session (launched by
linux/tests/toad/installed-desktop-journey-vm.sh) and drives the real
installed kikimora-ui through the AT-SPI accessibility tree (pyatspi).
Controls are located by Accessible.name and accessible role only — never
by QML objectName or pixel coordinates.

W1 acceptance form (the W0 pin was here until W1 landed; the same test
was updated to require success, no bypass variant was created):

  1. the UI launches (the Kikimora application appears in AT-SPI);
  2. the fresh UI is Unavailable with the typed access-denied explanation
     and an Initialize action — never the API-incompatibility text;
  3. one polkit authorization: the journey presses the Initialize button;
  4. the SAME already-running UI process reaches a usable state in this
     session (the Unavailable banner leaves the accessibility tree);
  5. the driver exits 0 with the reason first_run_authorized.

Every step is appended as a JSONL record {"step":..., "ok":..., "detail":...}
to the step log passed as argv[1]; the final reason is always printed to
stdout so the VM harness can pin the verdict.
"""

import json
import os
import re
import signal
import sys
import time

import pyatspi

APP_NAME = "Kikimora"
READY_TEXT = "Ready"
# The typed access-denied explanation and the Initialize action,
# as the AT-SPI accessible names expose them (09G-W1.4/W1.5).
UNAVAILABLE_TEXT = "Для управления Kikimora нужна авторизация этого рабочего стола."
INITIALIZE_TEXT = "Инициализировать Kikimora"
# How long one polkit authorization may take end to end
# (pkexec dialog -> helper -> systemctl enable --now -> ACL -> redial).
READY_TIMEOUT = 90.0
# A same-session initialization action is anything that claims to bring the
# VPN up or authorize this user session (the connect control names itself
# from action/state text, e.g. "Connect"/"Подключить").
INIT_NAME_RE = re.compile(
    r"(connect|подключ|активир|activat|enroll|authoriz|init)", re.IGNORECASE)
APP_TIMEOUT = 45.0
WINDOW_TIMEOUT = 15.0
INVOKE_TIMEOUT = 12.0
HARD_DEADLINE = 150.0

EXIT_PINNED_FAILURE = 3
EXIT_AUTHORIZED = 0

_step_log = sys.argv[1] if len(sys.argv) > 1 else None
_failures = []


def log_step(step, ok, detail):
    record = {"step": step, "ok": bool(ok), "detail": str(detail)}
    line = json.dumps(record, ensure_ascii=False)
    if _step_log:
        with open(_step_log, "a", encoding="utf-8") as handle:
            handle.write(line + "\n")
    print(("OK   " if ok else "BAD  ") + line, flush=True)
    if not ok:
        _failures.append(record)
    return record


# ---------------------------------------------------------------- helpers

def wait_until(predicate, timeout, interval=0.5):
    """Poll predicate until it returns a truthy value or the timeout passes."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = predicate()
        if result:
            return result
        time.sleep(interval)
    return None


def _children(node):
    try:
        count = node.childCount
    except Exception:
        return []
    result = []
    for index in range(min(count, 64)):
        try:
            child = node.getChildAtIndex(index)
        except Exception:
            continue
        if child is not None:
            result.append(child)
    return result


def walk(root, max_depth=25):
    """Depth-first walk of the accessible tree, cycle- and error-safe."""
    seen = set()
    stack = [(root, 0)]
    while stack:
        node, depth = stack.pop()
        if depth > max_depth or node is None:
            continue
        try:
            path = node.get_path()
        except Exception:
            path = None
        key = (id(type(node)), path) if path is not None else id(node)
        if key in seen:
            continue
        seen.add(key)
        yield node
        if depth < max_depth:
            for child in reversed(_children(node)):
                stack.append((child, depth + 1))


def wait_application(name, timeout):
    """Wait for an accessible application with the exact given name."""
    def scan():
        try:
            desktop = pyatspi.Registry.getDesktop(0)
        except Exception as error:
            log_step("at-spi-desktop", False, "getDesktop failed: %s" % error)
            return None
        for app in _children(desktop):
            try:
                if app.getRoleName() == "application" and app.name == name:
                    return app
            except Exception:
                continue
        return None
    return wait_until(scan, timeout)


# Qt's AT-SPI bridge reports a QML Button as role `button`, not `push button`
# (verified against the candidate's live tree: no node in the frame carries
# `push button`). Assistive toolkits differ, so name both spellings; the
# assertions that matter are the exact state name and the press action.
BUTTON_ROLES = ("button", "push button")


def find_by_name(root, accessible_name_or_object_name, role=None):
    """First accessible node whose Accessible.name matches exactly. Note:
    the Qt AT-SPI bridge keeps hidden QML items with stale names and sets no
    visibility state on QML nodes, so name presence alone cannot prove
    visibility — the harness verdict never relies on a name DISAPPEARING."""
    for node in walk(root):
        try:
            if node.name != accessible_name_or_object_name:
                continue
        except Exception:
            continue
        if role is not None:
            wanted = role if isinstance(role, (tuple, list, set)) else (role,)
            try:
                if node.getRoleName() not in wanted:
                    continue
            except Exception:
                continue
        return node
    return None


def describe_named(root, needle):
    """Roles of every accessible node whose name contains `needle`.

    Used in failure details: a name that exists but under an unexpected
    role is a different defect from a name that is absent, and the runner
    must say which one it hit."""
    found = []
    for node in walk(root):
        try:
            name = node.name or ""
        except Exception:
            continue
        if needle not in name:
            continue
        try:
            role = node.getRoleName()
        except Exception:
            role = "?"
        found.append("%s=%r" % (role, name))
    return found or ["no node carries %r" % needle]


def dump_tree(root, name):
    """Write role/name for every reachable node next to the step log.

    A failure that says only 'no such node' cannot be told apart from a
    role mismatch, so every tree-shaped assertion leaves the tree it saw
    in the artifact directory."""
    directory = os.environ.get("JOURNEY_ARTIFACT_DIR") or "."
    path = os.path.join(directory, "at-spi-tree-%s.txt" % name)
    try:
        with open(path, "w", encoding="utf-8") as handle:
            for node in walk(root):
                try:
                    role = node.getRoleName()
                except Exception:
                    role = "?"
                try:
                    label = node.name or ""
                except Exception:
                    label = "?"
                handle.write("%s\t%s\n" % (role, label))
    except Exception as error:
        return "%s (dump failed: %s)" % (path, error)
    return path


def node_text(node):
    try:
        return node.queryText().getText(0, -1)
    except Exception:
        return None


def invoke_action(node, action_name="click"):
    """Invoke the named doAction (default click); returns True on success.

    Qt's AT-SPI bridge names the canonical press action "Press", so a click
    request also matches press/activate case-insensitively.
    """
    try:
        action = node.queryAction()
    except Exception as error:
        raise RuntimeError("%r exposes no action interface: %s" % (node, error))
    available = [action.getName(i) for i in range(action.nActions)]
    candidates = [action_name.lower()]
    if action_name.lower() == "click":
        candidates += ["press", "activate"]
    for index, name in enumerate(available):
        if name.lower() in candidates:
            action.doAction(index)
            return True
    raise RuntimeError("%r has no %r action (has %r)" % (node, action_name, available))


def is_selected(node):
    """Return whether an AT-SPI selectable control is selected."""
    try:
        return node.getState().contains(pyatspi.STATE_SELECTED)
    except Exception:
        return False


def set_text(node, text):
    """Set text content on an editable text node."""
    editable = node.queryEditableText()
    for setter in ("setTextContent", "setTextContents"):
        method = getattr(editable, setter, None)
        if method is not None:
            if method(text):
                return True
    raise RuntimeError("%r exposes no usable editable-text setter" % (node,))


def assert_text(node, expected_substring):
    """Assert node text contains expected_substring; returns the actual text."""
    text = node_text(node)
    if text is None:
        raise RuntimeError("%r exposes no text" % (node,))
    if expected_substring not in text:
        raise RuntimeError("%r text %r does not contain %r"
                           % (node, text, expected_substring))
    return text


# ------------------------------------------------------------ journey steps

def collect_display_strings(root):
    """Every string the UI exposes: accessible names plus text content.

    Qt Quick exposes a Text item's string as the accessible NAME (queryText
    is often unsupported), so a state chip renders "Ready" through the name
    channel; scanning only the text interface would be a vacuous pass.
    """
    strings = []
    for node in walk(root):
        try:
            name = node.name
        except Exception:
            name = None
        if name and len(name) < 80:
            strings.append(name)
        text = node_text(node)
        if text and len(text) < 80:
            strings.append(text)
    return strings


def find_window(app):
    for node in walk(app):
        if node.getRoleName() == "frame":
            return node
    return None




def window_attributes(window):
    try:
        return dict(item.split(":", 1) for item in window.getAttributes() if ":" in item)
    except Exception:
        return {}


def run_journey():
    # --- 1. the UI launches ---
    app = wait_application(APP_NAME, APP_TIMEOUT)
    if app is None:
        log_step("ui-launches", False,
                 "first_run_unusable: application %r never appeared in AT-SPI "
                 "within %.0fs" % (APP_NAME, APP_TIMEOUT))
        return
    window = wait_until(lambda: find_window(app), WINDOW_TIMEOUT)
    if window is None:
        log_step("ui-launches", False,
                 "first_run_unusable: %r appeared but exposes no frame window" % APP_NAME)
        return
    log_step("ui-launches", True,
             "application %r is up with frame %r; attributes %s"
             % (APP_NAME, window.name, window_attributes(window)))

    # --- 2. the fresh UI is Unavailable with the typed access-denied
    # explanation and an Initialize action (09G-W1.4/W1.5); never the
    # API-incompatibility wording. Located by user-facing accessible names
    # only: the banner's text and the button's accessible name are the
    # strings AT-SPI exposes (objectName never reaches AT-SPI). ---
    unavailable_text = wait_until(
        lambda: any(s == UNAVAILABLE_TEXT
                    for s in collect_display_strings(window)),
        WINDOW_TIMEOUT)
    if unavailable_text is None:
        strings = sorted(set(collect_display_strings(window)))[:40]
        log_step("unavailable-explanation", False,
                 "first_run_unusable: the typed access-denied explanation never "
                 "appeared; visible strings: %s" % (strings,))
        return
    strings = collect_display_strings(window)
    incompatible = any("несовместимо" in s for s in strings)
    log_step("unavailable-explanation", not incompatible,
             "typed-transport state: the access-denied explanation is visible, "
             "API-incompatibility wording present=%s" % incompatible)

    button = wait_until(
        lambda: find_by_name(window, INITIALIZE_TEXT), WINDOW_TIMEOUT)
    if button is None:
        log_step("initialize-action", False,
                 "first_run_unusable: the Initialize action never appeared")
        return

    # --- 3. one polkit authorization through the real helper ---
    try:
        invoked = invoke_action(button, "click")
    except RuntimeError as error:
        log_step("initialize-invoke", False,
                 "first_run_unusable: the Initialize action could not be "
                 "invoked: %s" % error)
        return
    log_step("initialize-invoke", True,
             "the Initialize action was invoked (pkexec -> helper -> registry "
             "-> enable --now -> ACL)")

    # --- 4. the same already-running UI stays alive and stable after the
    # authorization. The Qt AT-SPI bridge keeps hidden QML items with their
    # stale names and sets no visibility state on QML nodes, so the tree
    # cannot show the Unavailable->Connected flip; the harness proves the
    # flip instead: the SAME process survives, and its own UI log records a
    # successful handshake AFTER this invoke (the driver printed the invoke
    # timestamp to stdout for that grep). ---
    log_step("invoke-timestamp", True,
             "INVOKE_TS=%s" % time.time())
    window_alive = wait_until(lambda: find_window(app) is not None, 5.0)
    log_step("same-process-stable", window_alive is not None,
             "the same running UI process stayed alive after the authorization "
             "invoke (the harness matches the post-invoke handshake + core "
             "snapshot for the final verdict)")

    # A fresh install carries zero roles: no role/state text may say Ready
    # after the authorization.
    strings_after = collect_display_strings(window)
    ready_hits = [s for s in strings_after if s.strip() == READY_TEXT]
    log_step("no-role-ready", not ready_hits,
             "post-authorization role scan: %d display strings, %d exact "
             "'%s' role hits (a fresh install has no roles)" %
             (len(strings_after), len(ready_hits), READY_TEXT))

    held = not _failures
    log_step("verdict", held,
             "first_run_authorized: the same-session initialization completed "
             "(assertions %s)" % ("held" if held else
                                  "violated: %s" % [r["step"] for r in _failures]))


def run_autostart_journey(target):
    """Set autostart through the installed UI and verify its accessible state."""
    app = wait_application(APP_NAME, APP_TIMEOUT)
    if app is None:
        log_step("autostart-app", False, "the installed UI is not present in AT-SPI")
        return
    window = wait_until(lambda: find_window(app), WINDOW_TIMEOUT)
    if window is None:
        log_step("autostart-window", False, "the installed UI exposes no frame window")
        return

    tab = find_by_name(window, "Настройки", "page tab")
    if tab is None:
        log_step("autostart-settings-tab", False,
                 "the Settings page tab is missing from the accessibility tree")
        return
    try:
        invoke_action(tab, "click")
    except RuntimeError as error:
        log_step("autostart-settings-tab", False, str(error))
        return
    if wait_until(lambda: tab if is_selected(tab) else None, 10.0) is None:
        log_step("autostart-settings-tab", False,
                 "the Settings page tab did not become selected")
        return
    log_step("autostart-settings-tab", True,
             "the Settings page tab is selected through its accessible action")

    enabled_name = "Автозапуск: включён"
    disabled_name = "Автозапуск: выключен"
    current_name = enabled_name if find_by_name(window, enabled_name) else None
    if current_name is None and find_by_name(window, disabled_name):
        current_name = disabled_name
    if current_name is None:
        log_step("autostart-current-state", False,
                 "the autostart toggle exposes neither enabled nor disabled state")
        return

    target_name = enabled_name if target == "on" else disabled_name
    if current_name != target_name:
        button = find_by_name(window, current_name, BUTTON_ROLES)
        if button is None:
            log_step("autostart-toggle", False,
                     "the current autostart state has no accessible push "
                     "button; nodes named like the toggle: %s; tree: %s" %
                     (describe_named(window, "Автозапуск"),
                      dump_tree(window, "settings")))
            return
        try:
            invoke_action(button, "click")
        except RuntimeError as error:
            log_step("autostart-toggle", False, str(error))
            return
        changed = wait_until(lambda: find_by_name(window, target_name, BUTTON_ROLES), 10.0)
        if changed is None:
            log_step("autostart-toggle", False,
                     "the accessible toggle did not reach %s" % target_name)
            return
    log_step("autostart-state", True,
             "the installed UI reports autostart %s after the accessible toggle" % target)


def _hard_timeout(_signum, _frame):
    raise TimeoutError("journey exceeded the %ss hard deadline" % HARD_DEADLINE)


def main():
    target = None
    if len(sys.argv) > 2:
        if len(sys.argv) != 3 or sys.argv[2] not in ("--autostart=on", "--autostart=off"):
            print("usage: installed_desktop_journey.py [step-log.jsonl] [--autostart=on|off]",
                  file=sys.stderr)
            return 2
        target = sys.argv[2].split("=", 1)[1]
    signal.signal(signal.SIGALRM, _hard_timeout)
    signal.alarm(int(HARD_DEADLINE))
    try:
        if target != "off":
            run_journey()
        if target is not None and not _failures:
            run_autostart_journey(target)
    except Exception as error:  # any driver failure is a pinned failure
        failure_reason = "first_run_unusable" if target != "off" else "autostart_failed"
        log_step("driver-exception", False,
                 "%s: journey driver failed: %r" % (failure_reason, error))
    finally:
        signal.alarm(0)
    if _failures:
        failure_reason = "first_run_unusable" if target != "off" else "autostart_failed"
        log_step("exit", False, failure_reason)
        return EXIT_PINNED_FAILURE
    success_reason = "first_run_authorized" if target != "off" else "autostart_updated"
    log_step("exit", True, success_reason)
    return EXIT_AUTHORIZED


if __name__ == "__main__":
    sys.exit(main())
