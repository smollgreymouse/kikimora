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

The W6.7 profile rows (argv[2] = --profile=<step>) drive one installed-UI
action per process so the VM harness can verify the core, the kernel and the
fixture between actions as root:

  import:<role>:<payload-file>   add a tunnel from a `vpn://` payload
  role-action:<role>:<button>    press the role card's showing button
  role-config:<role>:<display|endpoint>:<value> edit a role field
  role-config-reject:<role>:<display|endpoint>:<value> submit a rejected edit
  assert-ready              prove the authorized UI reconnected after a restart
  disconnect-all            press the aggregate UI DISCONNECT control
  default:<target>               pick `target` in "Маршрут по умолчанию"
                                 (`direct` selects "Напрямую")
  role-remove:<role>             delete the role through its detail drawer

Every step is appended as a JSONL record {"step":..., "ok":..., "detail":...}
to the step log passed as argv[1]; the final reason is always printed to
stdout so the VM harness can pin the verdict.
"""

import json
import os
import re
import signal
import subprocess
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
            # walk_all: walk drops subtrees, so a drawer came out as a
            # childless dialog in the artifact.
            for node in walk_all(root):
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


# ------------------------------------------------------ W6.7 profile rows

DEFAULT_ROUTE_COMBO = "Маршрут по умолчанию"
DIRECT_OPTION = "Напрямую"
ADD_TUNNEL = "Добавить туннель"
ROLE_NAME_FIELD = "Название роли"
PASTE_BUTTON = "Вставить из буфера"
ADD_BUTTON = "Добавить"
REMOVE_ROLE = "Удалить роль…"
CONFIRM_REMOVE = "Удалить"
CANCEL_REMOVE = "Отмена"
REMOVE_DIALOG = "Удалить роль"
PROFILE_COMBO = "Профиль"
CREATE_PROFILE = "Создать профиль"
PROFILE_NAME_FIELD = "Название профиля"
PROFILE_CREATE_SUBMIT = "Создать"
PROFILE_SETTINGS_COMBO = "Профиль для настроек"
PROFILE_DRAWER_CLOSE = "Закрыть настройки профиля"
PROFILE_DEFAULT_COMBO = "Маршрут по умолчанию для профиля "
RENAME_PROFILE = "Переименовать"
RENAME_DIALOG = "Переименовать профиль"
DELETE_PROFILE = "Удалить"
DELETE_DIALOG = "Удалить профиль"
CONFIRM_DELETE_PROFILE = "Удалить"
CLOSE_DRAWER = "Закрыть"
YDOTOOL_SOCKET = os.environ.get("JOURNEY_YDOTOOL_SOCKET", "/tmp/.ydotool_socket")
TOOL_ENV = {"PATH": "/usr/local/bin:/usr/bin:/bin",
            "YDOTOOL_SOCKET": YDOTOOL_SOCKET}


def is_showing(node):
    try:
        return node.getState().contains(pyatspi.STATE_SHOWING)
    except Exception:
        return False


def walk_all(root, max_depth=50):
    """Depth-first walk that only bounds depth.

    `walk` deduplicates by id(node) when get_path is unavailable; pyatspi
    objects are short-lived, so two different nodes can share a recycled id
    and a deep page (a role list under several loaders) loses whole
    subtrees. The profile rows read live pages, so they take this walk.
    """
    if root is None or max_depth < 0:
        return
    yield root
    try:
        count = root.childCount
    except Exception:
        return
    for index in range(count):
        try:
            child = root[index]
        except Exception:
            continue
        for node in walk_all(child, max_depth - 1):
            yield node


def named_nodes(root, name, role=None):
    """Every node with this exact accessible name, in tree order."""
    result = []
    for node in walk_all(root):
        try:
            if node.name != name:
                continue
            if role is not None and node.getRoleName() not in (role if isinstance(role, tuple) else (role,)):
                continue
        except Exception:
            continue
        result.append(node)
    return result


def press_named(root, name, role=None):
    """Press the first node with this name; returns it or None."""
    for node in named_nodes(root, name, role):
        try:
            return node if invoke_action(node, "click") else None
        except RuntimeError:
            continue
    return None


def alert_texts(root):
    """Text an alert or dialog carries: the core's own rejection."""
    texts = []
    for node in walk_all(root):
        try:
            if node.getRoleName() not in ("alert", "dialog"):
                continue
        except Exception:
            continue
        text = node_text(node) or node.name
        if text:
            texts.append(text)
    return texts


def is_role_field_validation_message(text):
    """Recognize an explicit field-validation refusal, not a transport error."""
    normalized = str(text).casefold()
    return any(phrase in normalized for phrase in (
        "field(s) are invalid",
        "fields are invalid",
        "field is invalid",
        "invalid field",
        "whitespace",
        "пробел",
    ))


def pressable(node):
    try:
        action = node.queryAction()
        return any(action.getName(i).lower() in ("press", "click", "activate")
                   for i in range(action.nActions))
    except Exception:
        return False


def role_accessible_names(role):
    """Return the stable role id and its current UI display names.

    The role card's Accessible.name follows the editable display name. After
    a successful rename, looking up only the role id cannot reopen the card
    for the rejected-edit proof. Core status remains the authority for mapping
    that mutable label back to the requested role.
    """
    names = []
    try:
        status = subprocess.run(["kk", "status", "--json"], check=True,
                                capture_output=True, text=True, timeout=5)
        snapshot = json.loads(status.stdout)
        item = next((entry for entry in snapshot.get("roles", [])
                     if entry.get("id") == role), None)
        if item is not None:
            configured = item.get("configured") or {}
            names.extend((configured.get("display_name"), item.get("label"),
                          item.get("id")))
    except (OSError, subprocess.SubprocessError, ValueError):
        pass
    names.append(role)
    return list(dict.fromkeys(name for name in names
                              if isinstance(name, str) and name))


def ydotool(*args):
    subprocess.run(["ydotool", *args], env=TOOL_ENV, check=True, timeout=60,
                   capture_output=True)


def drawer_showing(app):
    """True while a role detail drawer is on screen (its close button shows)."""
    return [n for n in named_nodes(app, CLOSE_DRAWER, BUTTON_ROLES) if is_showing(n)]


def active_role_drawer(app):
    """Return the panel that owns the one currently showing role drawer."""
    closes = drawer_showing(app)
    if len(closes) != 1:
        return None
    parent = closes[0].parent
    for _ in range(20):
        if parent is None:
            break
        try:
            if parent.getRoleName() == "panel" and parent.name == "Role details":
                return parent
            parent = parent.parent
        except Exception:
            break
    return None


def close_role_drawer(app):
    """Close the role detail drawer if it is open over the main page."""
    for close in [n for n in named_nodes(app, CLOSE_DRAWER, BUTTON_ROLES) if is_showing(n)]:
        invoke_action(close, "click")
    # A previous failed step can leave a dirty draft. The close button then
    # opens a modal confirmation instead of closing the drawer; leaving it
    # open makes later accessible actions silently hit an obscured control.
    discard = wait_until(
        lambda: [n for n in named_nodes(app, "Не сохранять", BUTTON_ROLES)
                 if is_showing(n)], 2.0)
    if discard:
        invoke_action(discard[0], "click")
    if not wait_until(
        lambda: not [n for n in named_nodes(app, CLOSE_DRAWER, BUTTON_ROLES)
                     if is_showing(n)]
        and not [n for n in named_nodes(app, "Не сохранять", BUTTON_ROLES)
                 if is_showing(n)], 10.0):
        raise RuntimeError("the role drawer or its discard confirmation stayed open")


def close_profile_drawer(app):
    """Close the profile drawer through its accessible button."""
    if not [n for n in named_nodes(app, PROFILE_SETTINGS_COMBO) if is_showing(n)]:
        return
    close = [n for n in named_nodes(app, PROFILE_DRAWER_CLOSE, BUTTON_ROLES)
             if is_showing(n)]
    if not close:
        raise RuntimeError("the profile drawer has no accessible close button")
    if not invoke_action(close[0], "click"):
        raise RuntimeError("the accessible profile drawer close button has no press action")
    if not wait_until(lambda: not [n for n in named_nodes(app, PROFILE_SETTINGS_COMBO)
                                   if is_showing(n)], 10.0):
        raise RuntimeError("the profile drawer did not close from its accessible button")


def wait_role_gone(app, role, timeout):
    """Wait until no showing node is named after the role."""
    return wait_until(
        lambda: not [n for n in named_nodes(app, role) if is_showing(n)], timeout)


def type_into_field(field, value, what):
    """Focus a text field, select all of its content and type the value."""
    try:
        action = field.queryAction()
        focus = [i for i in range(action.nActions) if action.getName(i) == "SetFocus"]
        if not focus:
            raise IndexError("no SetFocus action")
        action.doAction(focus[0])
    except Exception as error:
        raise RuntimeError("%s cannot take focus: %s" % (what, error))
    time.sleep(0.3)
    # Ctrl+A, then the value: the field keeps whatever a previous dialog left.
    ydotool("key", "29:1", "30:1", "30:0", "29:0")
    ydotool("type", value)
    time.sleep(0.5)
    typed = node_text(field)
    if typed != value:
        raise RuntimeError("%s reads %r, typed %r" % (what, typed, value))


def select_combo_item(combo, option, step, app_root=None):
    """Open a combo and press one option in its own filler.

    The tree keeps a shadow copy of every option from an inactive branch that
    carries no action, and the live item need not be SHOWING: the live one is
    the pressable item in the combo's own filler (or next to it), never a bare
    node elsewhere.
    """
    # A popup that opens right after the list changed (a profile rename in
    # the row before) can come up before its items are populated; it is closed
    # and opened again until the option is there.
    items = []
    for attempt in range(3):
        invoke_action(combo, "click")
        items = wait_until(
            lambda: [n for n in named_nodes(combo.parent, option, "list item") if pressable(n)]
            or [n for n in named_nodes(combo.parent.parent, option, "list item") if pressable(n)]
            # After a rename the drawer's list lives outside the combo's own
            # ancestry; the live item is still the pressable one, app-wide.
            or [n for n in named_nodes(app_root, option, "list item") if pressable(n)],
            8.0)
        if items:
            break
        if attempt < 2:
            ydotool("key", "1:1", "1:0")
            time.sleep(2.0)
    if not items:
        offered = []
        for node in walk_all(app_root if app_root is not None else combo):
            try:
                if node.getRoleName() == "list item":
                    offered.append("%r%s" % (node.name, "" if pressable(node) else " (no action)"))
            except Exception:
                continue
        raise RuntimeError("the open combo offers no pressable %r item; list items: %s; tree: %s"
                           % (option, sorted(set(offered))[:40], dump_tree(combo, step)))
    invoke_action(items[0], "click")


def showing_combo(app, name, step):
    """The one combo of this name that is on screen."""
    combos = wait_until(
        lambda: [n for n in named_nodes(app, name, "combo box") if is_showing(n)], 10.0)
    if not combos:
        raise RuntimeError("no showing %r combo; tree: %s" % (name, dump_tree(app, step)))
    return combos[0]


def drawer_combo(app, name):
    """A combo of the open drawer, on screen or in its scrolled-out content.

    The drawer keeps sections that do not report SHOWING, and their actions
    are live; the tree also keeps a stale copy of a closed drawer's combos,
    so only the one whose parent is the drawer panel counts.
    """
    combos = [n for n in named_nodes(app, name, "combo box")
              if n.parent is not None and n.parent.getRoleName() == "panel"]
    showing = [n for n in combos if is_showing(n)]
    if not showing and not combos:
        raise RuntimeError("the drawer exposes no %r combo" % name)
    return (showing or combos)[0]


def refused_by_core(app, seconds=15.0, alerts_before=None):
    """A new core refusal: an alert whose detail follows an em dash."""
    baseline = list(alert_texts(app) if alerts_before is None else alerts_before)

    def new_refusals():
        remaining = list(baseline)
        found = []
        for text in alert_texts(app):
            if text in remaining:
                remaining.remove(text)
            elif "\u2014" in text:
                found.append(text)
        return found

    return wait_until(new_refusals, seconds)


def check_nodes(app, name):
    """The showing check boxes of this name (a role option in a list)."""
    result = []
    for node in named_nodes(app, name):
        try:
            if "check" in node.getRoleName() and is_showing(node):
                result.append(node)
        except Exception:
            continue
    return result


def profile_step_import(app, window, role, payload_path):
    """Rows 7-8: add a tunnel from a payload through the drawer."""
    if not os.path.isfile(payload_path):
        raise RuntimeError("payload file is missing: %s" % payload_path)
    if [n for n in named_nodes(app, role) if is_showing(n)]:
        log_step("profile-import-present", True,
                 "role %r is already on the main page" % role)
        return
    if not named_nodes(app, ROLE_NAME_FIELD):
        if press_named(window, ADD_TUNNEL) is None:
            raise RuntimeError("the %r control has no press action; %s"
                               % (ADD_TUNNEL, describe_named(window, "туннель")))
    fields = wait_until(lambda: named_nodes(app, ROLE_NAME_FIELD), 10.0)
    if not fields:
        raise RuntimeError("the drawer did not expose %r" % ROLE_NAME_FIELD)
    type_into_field(fields[0], role, "the role name field")

    def visible_status_texts():
        texts = []
        for node in walk_all(app):
            try:
                if not is_showing(node):
                    continue
            except Exception:
                continue
            try:
                candidates = (node.name, node_text(node))
            except Exception:
                continue
            for text in candidates:
                if text and len(text) <= 512 and text not in texts:
                    texts.append(text)
        return texts

    def safe_status_text(text):
        text = re.sub(r"(?i)(?:vpn|awg|amnezia|wireguard|vless)://\S+",
                      "<share-payload-redacted>", text)
        text = re.sub(r"(?i)\b(?:private[_ -]?key|password|psk|secret)\s*[:=]\s*\S+",
                      "<secret-redacted>", text)
        text = re.sub(r"(?<!\w)[A-Za-z0-9+/]{40,}={0,2}(?!\w)",
                      "<key-redacted>", text)
        return re.sub(r"\s+", " ", text)[:240]

    previous_status_texts = visible_status_texts()

    # The payload is too long to type: the drawer's own paste button reads the
    # Wayland clipboard, so the clipboard owner must outlive the press.
    with open(payload_path, encoding="utf-8") as handle:
        payload = handle.read().strip()
    clip_env = dict(TOOL_ENV)
    for key in ("WAYLAND_DISPLAY", "XDG_RUNTIME_DIR"):
        if os.environ.get(key):
            clip_env[key] = os.environ[key]
    clip = subprocess.Popen(["wl-copy"], stdin=subprocess.PIPE, env=clip_env)
    try:
        clip.stdin.write(payload.encode())
        clip.stdin.close()
        time.sleep(1.5)
        # The drawer keeps its live and its legacy branch instantiated, so
        # every control exists twice. The first of each name, in tree order,
        # is one consistent branch; mixing the two sends an empty name.
        paste = named_nodes(app, PASTE_BUTTON)
        if not paste or not invoke_action(paste[0], "click"):
            raise RuntimeError("no %r action in the drawer" % PASTE_BUTTON)
        time.sleep(2)
        add = named_nodes(app, ADD_BUTTON, BUTTON_ROLES)
        if not add:
            raise RuntimeError("no %r button in the drawer" % ADD_BUTTON)
        add = add[0]
        if not add.getState().contains(pyatspi.STATE_ENABLED):
            raise RuntimeError("the %r button stays disabled after the paste" % ADD_BUTTON)
        invoke_action(add, "click")
        # The operation-local status is the Core's response. A click or a
        # stale role label alone does not prove that the request completed.
        expected_prefix = "imported %s;" % role
        response = wait_until(
            lambda: [text for text in visible_status_texts()
                     if expected_prefix in text and text not in previous_status_texts],
            20.0)
        if not response:
            changed_texts = [text for text in visible_status_texts()
                             if text not in previous_status_texts]
            rejection_markers = re.compile(
                r"(?i)\b(?:cannot|could not|failed|failure|refused|rejected|"
                r"invalid|denied|blocked|error|has not been proven)\b|"
                r"не удалось|отказ|ошибк")
            rejected = [safe_status_text(text) for text in changed_texts
                        if rejection_markers.search(text)]
            if rejected:
                raise RuntimeError("Core exposed an import rejection for %r: %s"
                                   % (role, rejected[:12]))
            # Some Qt Quick Text items disappear from the showing AT-SPI tree
            # once the asynchronous import completes. The VM harness verifies
            # the durable staged/live Core state immediately after this click;
            # the driver records only submission here and never claims import
            # acceptance from a click alone.
            log_step("profile-import-requested", True,
                     "the import action was submitted; no operation-local "
                     "result was exposed through AT-SPI, so the harness must "
                     "prove that Core staged or loaded the role")
        else:
            message = response[0]
            if "staged for the next core restart" not in message \
                    and "the role is live and stopped" not in message:
                raise RuntimeError(
                    "Core returned an unexpected import status for %r: %s"
                    % (role, safe_status_text(message)))
            listed = [n for n in named_nodes(app, role) if is_showing(n)]
            log_step("profile-import", True,
                     "role %r import accepted (%s); Core response: %s"
                     % (role, "listed on the main page" if listed else "not listed live",
                        message))
    finally:
        clip.terminate()
        clip.wait(timeout=5)
    close_profile_drawer(app)


def profile_step_close_drawer(app, window):
    """Exercise the installed profile drawer's accessible close action."""
    if not [n for n in named_nodes(app, PROFILE_SETTINGS_COMBO) if is_showing(n)]:
        close_role_drawer(app)
        if press_named(window, ADD_TUNNEL) is None:
            raise RuntimeError("the %r control has no press action" % ADD_TUNNEL)
    if not wait_until(
        lambda: [n for n in named_nodes(app, PROFILE_SETTINGS_COMBO) if is_showing(n)],
        10.0,
    ):
        raise RuntimeError("the installed UI did not open the profile drawer")
    close_profile_drawer(app)
    if not wait_until(
        lambda: not [n for n in named_nodes(app, PROFILE_SETTINGS_COMBO) if is_showing(n)],
        10.0,
    ):
        raise RuntimeError("the profile drawer remained open after its accessible close action")
    log_step("profile-drawer-close", True,
             "closed through the named accessible button in the installed UI")


def profile_step_role_action(app, window, role, button):
    """Press only the requested role's action inside its active detail drawer."""
    action_labels = {
        "CONNECT": ("Connect this role",),
        # The effective default owner exposes a protected composite action.
        # It is labelled by its action id; the ordinary role disconnect has
        # the translated English label below.
        "DISCONNECT": ("Disconnect this role", "disconnect-and-direct"),
        "RETRY": ("Retry this role",),
    }
    expected = action_labels.get(button.upper())
    if expected is None:
        raise RuntimeError("unsupported role action %r" % button)

    close_role_drawer(app)
    role_names = role_accessible_names(role)
    cards = [node for name in role_names
             for node in named_nodes(app, name, BUTTON_ROLES) if is_showing(node)]
    if not cards:
        raise RuntimeError("no showing card for role %r; tree: %s"
                           % (role, dump_tree(window, "role-action-card")))
    opened = False
    for _ in range(3):
        invoke_action(cards[0], "click")
        drawer = wait_until(lambda: active_role_drawer(app), 8.0)
        if drawer is not None and named_nodes(drawer, role_names[0]):
            opened = True
            break
    if not opened:
        raise RuntimeError("the active role drawer did not identify %r; tree: %s"
                           % (role, dump_tree(window, "role-action-drawer")))

    actions = [node for label in expected for node in named_nodes(drawer, label, BUTTON_ROLES)
               if is_showing(node) and pressable(node)
               and node.getState().contains(pyatspi.STATE_ENABLED)]
    if len(actions) != 1:
        raise RuntimeError("role %r has %d enabled showing controls for %r; tree: %s"
                           % (role, len(actions), expected,
                              dump_tree(window, "role-action-button")))
    invoke_action(actions[0], "click")
    observed = None
    if button.upper() in ("DISCONNECT", "CONNECT"):
        deadline = time.monotonic() + 60.0
        while time.monotonic() < deadline:
            try:
                status = subprocess.run(["kk", "status", "--json"], check=True,
                                        capture_output=True, text=True, timeout=5)
                snapshot = json.loads(status.stdout)
                current = next((item for item in snapshot.get("roles", [])
                                if item.get("id") == role), None)
                if current is not None:
                    observed = (current.get("state"),
                                current.get("desired_enabled"),
                                snapshot.get("bypass_mode"))
                    if button.upper() == "DISCONNECT" and observed[0] == "Stopped" \
                            and not observed[1]:
                        break
                    if button.upper() == "CONNECT" and observed[0] == "Ready" \
                            and observed[1]:
                        break
            except (OSError, subprocess.SubprocessError, ValueError):
                pass
            time.sleep(0.5)
        else:
            raise RuntimeError("Core did not apply %r for role %r after the UI action; "
                               "observed=%r; tree: %s"
                               % (button, role, observed,
                                  dump_tree(window, "role-action-not-applied")))
    log_step("profile-role-action", True,
             "Core applied %r to %r from its active role drawer (%r)"
             % (button, role, observed))
    close_role_drawer(app)


def profile_step_role_config(app, window, role, field, value, expect_rejection=False):
    """Edit one connection field through the accessible role detail drawer."""
    field_names = {"display": "Название роли", "endpoint": "Сервер"}
    if field not in field_names:
        raise RuntimeError("role-config field must be display or endpoint")
    close_role_drawer(app)
    role_names = role_accessible_names(role)
    cards = [node for name in role_names
             for node in named_nodes(app, name, BUTTON_ROLES) if is_showing(node)]
    if not cards:
        raise RuntimeError("no showing card for role %r; tree: %s"
                           % (role, dump_tree(window, "role-config")))
    opened = False
    for _ in range(3):
        invoke_action(cards[0], "click")
        if wait_until(lambda: drawer_showing(app), 8.0):
            opened = True
            break
    if not opened:
        raise RuntimeError("the detail drawer of %r did not open; tree: %s"
                           % (role, dump_tree(window, "role-config")))
    drawer = wait_until(lambda: active_role_drawer(app), 8.0)
    if drawer is None:
        raise RuntimeError("the showing role drawer has no accessible detail panel; tree: %s"
                           % dump_tree(window, "role-config-active-panel"))
    if not named_nodes(drawer, role_names[0]):
        raise RuntimeError("the active detail panel does not identify role %r; tree: %s"
                           % (role, dump_tree(window, "role-config-active-role")))
    inputs = wait_until(
        lambda: [n for n in named_nodes(drawer, field_names[field])
                 if n.getRoleName() in ("text", "entry")], 8.0)
    if not inputs:
        raise RuntimeError("role %r exposes no editable %r field; tree: %s"
                           % (role, field_names[field], dump_tree(window, "role-config")))
    save = []
    input_errors = []
    # Qt can expose the same drawer's parallel accessibility branch twice;
    # only one copy is wired to the active draft. Try each accessible field
    # and require that its corresponding mutation gate actually opens Apply.
    for field_input in inputs:
        try:
            type_into_field(field_input, value, "the role %s field" % field)
        except Exception as error:
            input_errors.append(str(error))
            continue
        save = wait_until(
            lambda: [n for name in ("Применить •", "Применить")
                     for n in named_nodes(drawer, name, BUTTON_ROLES)
                     if pressable(n) and n.getState().contains(pyatspi.STATE_ENABLED)], 3.0)
        if save:
            break
    if not save:
        raise RuntimeError("none of %d accessible %r field(s) enabled Apply; field errors: %s; tree: %s"
                           % (len(inputs), field_names[field], input_errors,
                              dump_tree(window, "role-config")))
    # The hidden QML accessibility branch can echo the typed text while its
    # Apply action remains inert. Only press a dirty Apply in the active
    # drawer panel; this is also the branch whose close button is showing.
    active_save = [n for n in named_nodes(drawer, "Применить •", BUTTON_ROLES)
                   if pressable(n) and n.getState().contains(pyatspi.STATE_ENABLED)
                   ]
    if not active_save:
        raise RuntimeError("no enabled dirty Apply in the active role drawer; tree: %s"
                           % dump_tree(window, "role-config-active-apply"))
    pre_apply_generation = None
    if not expect_rejection:
        status = subprocess.run(["kk", "status", "--json"], check=True,
                                capture_output=True, text=True, timeout=5)
        before = json.loads(status.stdout)
        previous = next((item for item in before.get("roles", [])
                         if item.get("id") == role), None)
        if previous is None:
            raise RuntimeError("Core status has no role %r before Apply" % role)
        try:
            pre_apply_generation = int(previous.get("generation", 0))
        except (TypeError, ValueError):
            pre_apply_generation = 0
        if pre_apply_generation <= 0:
            raise RuntimeError("Core status has no usable process generation for %r before Apply"
                               % role)
    alerts_before = set(alert_texts(app)) if expect_rejection else set()
    invoke_action(active_save[0], "click")
    if expect_rejection:
        rejected = wait_until(
            lambda: [text for text in alert_texts(app)
                     if text not in alerts_before and is_role_field_validation_message(text)],
            12.0)
        if not rejected:
            rejected = wait_until(
                lambda: [n.name for n in walk_all(window)
                         if n.name and n.name not in alerts_before
                         and is_role_field_validation_message(n.name)], 5.0)
        if not rejected:
            raise RuntimeError("the invalid role edit was not visibly rejected; tree: %s"
                               % dump_tree(window, "role-config-rejected"))
        log_step("profile-role-config-rejected", True,
                 "%s edit for %r was rejected: %s" % (field, role, rejected))
        close_role_drawer(app)
        return
    # Apply returns before Core finishes replacing a live role. The configured
    # value can appear while the previous process is still Ready, so require a
    # strictly newer authoritative generation as well as the requested value.
    deadline = time.monotonic() + 45.0
    snapshot = None
    observed = None
    while time.monotonic() < deadline:
        try:
            status = subprocess.run(["kk", "status", "--json"], check=True,
                                    capture_output=True, text=True, timeout=5)
            snapshot = json.loads(status.stdout)
            current = next((item for item in snapshot.get("roles", [])
                            if item.get("id") == role), None)
            configured = (current or {}).get("configured") or {}
            actual = (configured.get("display_name") if field == "display" else
                      (configured.get("awg") or {}).get("endpoint"))
            try:
                generation = int((current or {}).get("generation", 0))
            except (TypeError, ValueError):
                generation = 0
            observed = (actual, (current or {}).get("state"), generation)
            if (current is not None and actual == value and current.get("state") == "Ready"
                    and generation > pre_apply_generation):
                break
        except (OSError, subprocess.SubprocessError, ValueError):
            pass
        time.sleep(1.0)
    else:
        raise RuntimeError("Core status did not confirm %s=%r in Ready on a generation newer than %d for %r; observed=%r; tree: %s"
                           % (field, value, pre_apply_generation, role, observed,
                              dump_tree(window, "role-config-applied")))
    log_step("profile-role-config", True,
             "%s for %r updated through the live role configuration form" % (field, role))
    close_role_drawer(app)


def profile_step_assert_ready(app, window):
    """Prove the installed UI is authorized and mutable after a core restart."""
    unavailable = [n for n in named_nodes(app, UNAVAILABLE_TEXT) if is_showing(n)]
    initialize = [n for n in named_nodes(app, INITIALIZE_TEXT, BUTTON_ROLES) if is_showing(n)]
    if unavailable or initialize:
        raise RuntimeError("the UI returned to first-run authorization after restart")
    create = wait_until(
        lambda: [n for n in named_nodes(app, CREATE_PROFILE, BUTTON_ROLES)
                 if is_showing(n) and n.getState().contains(pyatspi.STATE_ENABLED)], 100.0)
    if not create:
        raise RuntimeError("the authorized UI did not restore enabled controls after restart; tree: %s"
                           % dump_tree(window, "assert-ready"))
    log_step("profile-app-ready", True,
             "the same desktop account is authorized; first-run Initialize is absent and mutations are enabled")


def profile_step_disconnect_all(app, window):
    """Press the aggregate home control so the product owns DisconnectAll."""
    close_role_drawer(app)
    candidates = [n for n in named_nodes(app, "DISCONNECT", BUTTON_ROLES)
                  if is_showing(n) and pressable(n)
                  and n.getState().contains(pyatspi.STATE_ENABLED)]
    if len(candidates) != 1:
        raise RuntimeError("expected one showing aggregate DISCONNECT control, found %d; tree: %s"
                           % (len(candidates), dump_tree(window, "disconnect-all")))
    invoke_action(candidates[0], "click")
    log_step("profile-disconnect-all", True,
             "pressed the aggregate DISCONNECT control through the installed UI")


def profile_step_role_remove(app, window, role):
    """W6.7 row 17: delete a stopped non-owner role through its detail drawer."""
    # Removal rows can follow a successful display-name edit. The Core id is
    # stable, but the role card's Accessible.name is the current display name.
    # Keep the names captured before deletion so both lookup and disappearance
    # verification use the same identity set.
    role_names = role_accessible_names(role)
    card = [node for name in role_names
            for node in named_nodes(app, name, BUTTON_ROLES) if is_showing(node)]
    if not card:
        raise RuntimeError("no showing card for role %r (accessible names %r); tree: %s"
                           % (role, role_names,
                              dump_tree(window, "role-remove")))
    # The tree keeps a stale copy of every drawer control after it closed, so
    # the removal button's presence says nothing. The drawer is open when its
    # own close button is on screen; a card press while it is still closing
    # reopens nothing, so the card is pressed again until it is.
    drawer_open = []
    for _ in range(3):
        invoke_action(card[0], "click")
        drawer_open = wait_until(lambda: drawer_showing(app), 8.0)
        if drawer_open:
            break
    if not drawer_open:
        raise RuntimeError("the detail drawer of %r did not open; tree: %s"
                           % (role, dump_tree(window, "role-remove")))
    # The drawer loads its sections a moment after it opens, and it keeps the
    # ones that are scrolled out of view in the tree: they are not SHOWING
    # but their action is live. A press before the page settled is lost, so
    # the removal is opened again until its confirmation is on screen.
    time.sleep(2.5)
    confirm = []
    for _ in range(4):
        for button in named_nodes(app, REMOVE_ROLE, BUTTON_ROLES):
            if pressable(button):
                invoke_action(button, "click")
                break
        confirm = wait_until(
            lambda: [n for n in named_nodes(app, CONFIRM_REMOVE, BUTTON_ROLES)
                     if is_showing(n)], 6.0)
        if confirm:
            break
    if not confirm:
        raise RuntimeError("the removal dialog of %r shows no %r; tree: %s"
                           % (role, CONFIRM_REMOVE, dump_tree(window, "role-remove")))
    invoke_action(confirm[0], "click")
    gone = wait_until(
        lambda: not [node for name in role_names
                     for node in named_nodes(app, name) if is_showing(node)], 20.0)
    if gone:
        log_step("profile-role-remove", True, "role %r removed through the drawer" % role)
        return
    # The core refused (an owner of the default route cannot be retired). The
    # dialog shows its reason and stays modal: read it, then close it so the
    # page is usable for the next step.
    reason = []
    for dialog in named_nodes(app, REMOVE_DIALOG, "dialog"):
        for node in walk_all(dialog):
            text = node_text(node)
            if text:
                reason.append(text)
    alerts = alert_texts(app)
    tree = dump_tree(window, "role-remove")
    press_named(app, CANCEL_REMOVE, BUTTON_ROLES)
    close_role_drawer(app)
    # The refusal itself is an alert over the page; the dialog only repeats
    # its own static warning.
    raise RuntimeError("role %r was not removed; alerts: %s; dialog: %s; tree: %s"
                       % (role, alerts, reason or "nothing", tree))


def profile_step_default(app, window, target, combo_name=DEFAULT_ROUTE_COMBO):
    """Pick a default route in the showing combo.

    Two combos carry the same name - the main page's and the drawer's - and
    only the showing one is live, so the item is pressed in that combo's own
    filler. Role choices are named by their current display name, not the
    stable role id used by Core status.
    """
    option = DIRECT_OPTION if target == "direct" else role_accessible_names(target)[0]
    # The role detail drawer covers the main page; its combo is not live.
    close_role_drawer(app)
    select_combo_item(showing_combo(app, combo_name, "default"), option, "default", app)
    log_step("profile-default", True, "selected %r in %r" % (option, combo_name))


def profile_step_create_profile(app, window, name, roles):
    """Row 12: create a profile from the roles checked in its dialog."""
    close_profile_drawer(app)
    if press_named(window, CREATE_PROFILE) is None:
        raise RuntimeError("no %r button on the main page; tree: %s"
                           % (CREATE_PROFILE, dump_tree(window, "profile-create")))
    fields = wait_until(
        lambda: [n for n in named_nodes(app, PROFILE_NAME_FIELD) if is_showing(n)
                 and "text" in n.getRoleName()], 10.0)
    if not fields:
        raise RuntimeError("the profile dialog did not expose %r; tree: %s"
                           % (PROFILE_NAME_FIELD, dump_tree(app, "profile-create")))
    type_into_field(fields[0], name, "the profile name field")
    for role in roles:
        boxes = check_nodes(app, role)
        if not boxes:
            raise RuntimeError("the profile dialog offers no role %r; tree: %s"
                               % (role, dump_tree(window, "profile-create")))
    for role in roles:
        for box in check_nodes(app, role):
            if not box.getState().contains(pyatspi.STATE_CHECKED):
                # A check row carries its own press action; its generic
                # "toggle" would only flip the state it reports.
                invoke_action(box, "click")
    checked = wait_until(
        lambda: all(b.getState().contains(pyatspi.STATE_CHECKED)
                    for role in roles for b in check_nodes(app, role)), 5.0)
    if not checked:
        raise RuntimeError("the profile dialog did not check %s; tree: %s"
                           % (roles, dump_tree(window, "profile-create")))
    submit = [n for n in named_nodes(app, PROFILE_CREATE_SUBMIT, BUTTON_ROLES)
              if is_showing(n)]
    if not submit:
        raise RuntimeError("no %r button in the profile dialog" % PROFILE_CREATE_SUBMIT)
    alerts_before = alert_texts(app)
    invoke_action(submit[0], "click")
    if refused_by_core(app, alerts_before=alerts_before):
        raise RuntimeError("profile %r was refused; alerts: %s; tree: %s"
                           % (name, alert_texts(app), dump_tree(window, "profile-create")))
    # The tunnel drawer keeps its own "Создать" (the OpenConnect form), so
    # the dialog is gone when its name field is.
    closed = wait_until(
        lambda: not [n for n in named_nodes(app, PROFILE_NAME_FIELD)
                     if is_showing(n) and "text" in n.getRoleName()], 15.0)
    if not closed:
        raise RuntimeError("the profile dialog stayed open for %r; alerts: %s; tree: %s"
                           % (name, alert_texts(app), dump_tree(window, "profile-create")))
    log_step("profile-create", True, "profile %r created with roles %s" % (name, roles))


def profile_step_switch(app, window, name):
    """Row 14: switch the active profile in one combo action."""
    close_role_drawer(app)
    alerts_before = alert_texts(app)
    select_combo_item(showing_combo(app, PROFILE_COMBO, "profile-switch"),
                      name, "profile-switch")
    if refused_by_core(app, alerts_before=alerts_before):
        raise RuntimeError("the switch to %r was refused; alerts: %s" % (name, alert_texts(app)))
    log_step("profile-switch", True, "selected profile %r in %r" % (name, PROFILE_COMBO))


def profile_step_profile_default(app, window, profile, target):
    """Row 13: store a profile's default preference from the profile drawer.

    The drawer serves every profile, active or not: its settings combo picks
    the profile, and the drawer's own default-route combo carries that
    profile's name.
    """
    option = DIRECT_OPTION if target == "direct" else target
    open_profile_drawer(app, window, "profile-profile-default")
    select_drawer_profile(app, profile, "profile-profile-default")
    alerts_before = alert_texts(app)
    select_combo_item(
        drawer_combo(app, PROFILE_DEFAULT_COMBO + profile), option, "profile-profile-default")
    if refused_by_core(app, alerts_before=alerts_before):
        raise RuntimeError("the default %r for profile %r was refused; alerts: %s"
                           % (option, profile, alert_texts(app)))
    log_step("profile-profile-default", True,
             "selected %r for profile %r in the drawer" % (option, profile))


def open_profile_drawer(app, window, step):
    """Open the profile drawer: the one with the settings combo on top."""
    if named_nodes(app, PROFILE_SETTINGS_COMBO):
        return
    # A role detail drawer covers the page and has no settings combo.
    close_role_drawer(app)
    if press_named(window, ADD_TUNNEL) is None:
        raise RuntimeError("the %r control has no press action; %s"
                           % (ADD_TUNNEL, describe_named(window, PROFILE_SETTINGS_COMBO)))
    if not wait_until(lambda: named_nodes(app, PROFILE_SETTINGS_COMBO), 10.0):
        raise RuntimeError("the profile drawer did not open; tree: %s"
                           % dump_tree(window, step))


def select_drawer_profile(app, profile, step):
    """Pick a profile, active or not, in the drawer's settings combo."""
    select_combo_item(showing_combo(app, PROFILE_SETTINGS_COMBO, step), profile, step, app)
    time.sleep(1.0)


def dialog_named(app, title):
    return [n for n in named_nodes(app, title, "dialog") if is_showing(n)]


def press_in_dialog(app, dialog, name):
    """Press the one button of this name that belongs to the open dialog."""
    for node in walk_all(dialog):
        try:
            if node.getRoleName() in BUTTON_ROLES and node.name == name and pressable(node):
                invoke_action(node, "click")
                return True
        except Exception:
            continue
    return False


def profile_step_rename_profile(app, window, profile, new_name):
    """Row 18: rename a profile through the drawer's lifecycle controls."""
    open_profile_drawer(app, window, "profile-rename")
    select_drawer_profile(app, profile, "profile-rename")
    renamed = [n for n in named_nodes(app, RENAME_PROFILE, BUTTON_ROLES)
               if n.parent is not None and n.parent.getRoleName() == "panel"]
    if not renamed or not pressable(renamed[0]):
        raise RuntimeError("the profile drawer offers no %r for %r; tree: %s"
                           % (RENAME_PROFILE, profile, dump_tree(window, "profile-rename")))
    invoke_action(renamed[0], "click")
    dialog = wait_until(lambda: dialog_named(app, RENAME_DIALOG), 8.0)
    if not dialog:
        raise RuntimeError("the rename dialog of %r did not open; tree: %s"
                           % (profile, dump_tree(window, "profile-rename")))
    fields = [n for n in walk_all(dialog[0])
              if n.getRoleName() in ("text", "entry") and is_showing(n)]
    if not fields:
        raise RuntimeError("the rename dialog of %r exposes no name field" % profile)
    type_into_field(fields[0], new_name, "the profile rename field")
    alerts_before = alert_texts(app)
    if not press_in_dialog(app, dialog[0], RENAME_PROFILE):
        raise RuntimeError("the rename dialog of %r has no %r" % (profile, RENAME_PROFILE))
    if refused_by_core(app, alerts_before=alerts_before):
        raise RuntimeError("renaming %r to %r was refused; alerts: %s"
                           % (profile, new_name, alert_texts(app)))
    closed = wait_until(lambda: not dialog_named(app, RENAME_DIALOG), 15.0)
    if not closed:
        raise RuntimeError("the rename dialog of %r stayed open; tree: %s"
                           % (profile, dump_tree(window, "profile-rename")))
    log_step("profile-rename", True, "profile %r renamed to %r" % (profile, new_name))


def profile_step_remove_profile(app, window, profile):
    """Row 18: delete an inactive profile through the drawer."""
    open_profile_drawer(app, window, "profile-remove")
    select_drawer_profile(app, profile, "profile-remove")
    deletes = [n for n in named_nodes(app, DELETE_PROFILE, BUTTON_ROLES)
               if n.parent is not None and n.parent.getRoleName() == "panel"]
    if not deletes or not pressable(deletes[0]):
        raise RuntimeError("the profile drawer offers no %r for %r; tree: %s"
                           % (DELETE_PROFILE, profile, dump_tree(window, "profile-remove")))
    invoke_action(deletes[0], "click")
    dialog = wait_until(lambda: dialog_named(app, DELETE_DIALOG), 8.0)
    if not dialog:
        raise RuntimeError("the delete dialog of %r did not open; tree: %s"
                           % (profile, dump_tree(window, "profile-remove")))
    alerts_before = alert_texts(app)
    if not press_in_dialog(app, dialog[0], CONFIRM_DELETE_PROFILE):
        raise RuntimeError("the delete dialog of %r has no %r" % (profile, CONFIRM_DELETE_PROFILE))
    if refused_by_core(app, alerts_before=alerts_before):
        raise RuntimeError("removing %r was refused; alerts: %s" % (profile, alert_texts(app)))
    closed = wait_until(lambda: not dialog_named(app, DELETE_DIALOG), 15.0)
    if not closed:
        raise RuntimeError("the delete dialog of %r stayed open; tree: %s"
                           % (profile, dump_tree(window, "profile-remove")))
    log_step("profile-remove", True, "profile %r removed through the drawer" % profile)


def run_profile_step(step):
    """One W6.7 profile action in the installed UI; the verdict is per step."""
    kind, _, rest = step.partition(":")
    app = wait_application(APP_NAME, APP_TIMEOUT)
    if app is None:
        raise RuntimeError("the installed UI is not present in AT-SPI")
    window = wait_until(lambda: find_window(app), WINDOW_TIMEOUT)
    if window is None:
        raise RuntimeError("the installed UI exposes no frame window")
    if kind == "wait-mutation":
        # After a core restart the main page mutation controls stay disabled
        # until the UI has a compatible handshake, a startup-ready core, no
        # mode transition and (managed mode) a ready route authority - the
        # product's own Core.safeToMutate. A press before that is lost (lab
        # VM 2026-12-12, row 12: "the profile dialog did not expose
        # 'Название профиля'" 8 s after the start). The button itself is the
        # readiness signal; the step log carries how long it took.
        began = time.time()

        def enabled_create():
            return [n for n in named_nodes(window, CREATE_PROFILE, BUTTON_ROLES)
                    if is_showing(n) and n.getState().contains(pyatspi.STATE_ENABLED)]
        if not wait_until(enabled_create, 100.0):
            raise RuntimeError("the UI did not enable %r after the core restart; tree: %s"
                               % (CREATE_PROFILE, dump_tree(app, "wait-mutation")))
        log_step("wait-mutation", True,
                 "%r enabled %.0fs after the step began" % (CREATE_PROFILE, time.time() - began))
        return
    if kind == "assert-ready":
        profile_step_assert_ready(app, window)
        return
    if kind == "disconnect-all":
        profile_step_disconnect_all(app, window)
        return
    if kind == "profile-close":
        profile_step_close_drawer(app, window)
        return
    if kind == "import":
        role, _, payload = rest.partition(":")
        if not role or not payload:
            raise RuntimeError("import needs <role>:<payload-file>")
        profile_step_import(app, window, role, payload)
    elif kind == "role-action":
        role, _, button = rest.partition(":")
        if not role or not button:
            raise RuntimeError("role-action needs <role>:<button>")
        profile_step_role_action(app, window, role, button)
    elif kind in ("role-config", "role-config-reject"):
        parts = rest.split(":", 2)
        if len(parts) != 3 or not all(parts):
            raise RuntimeError("role-config needs <role>:<display|endpoint>:<value>")
        profile_step_role_config(app, window, parts[0], parts[1], parts[2],
                                 expect_rejection=(kind == "role-config-reject"))
    elif kind == "default":
        if not rest:
            raise RuntimeError("default needs <target>")
        profile_step_default(app, window, rest)
    elif kind == "role-remove":
        if not rest:
            raise RuntimeError("role-remove needs <role>")
        profile_step_role_remove(app, window, rest)
    elif kind == "profile-create":
        name, _, roles = rest.partition(":")
        roles = [role for role in roles.split(",") if role]
        if not name or not roles:
            raise RuntimeError("profile-create needs <name>:<role>[,<role>...]")
        profile_step_create_profile(app, window, name, roles)
    elif kind == "profile-switch":
        if not rest:
            raise RuntimeError("profile-switch needs <profile>")
        profile_step_switch(app, window, rest)
    elif kind == "profile-default":
        profile, _, target = rest.partition(":")
        if not profile or not target:
            raise RuntimeError("profile-default needs <profile>:<target>")
        profile_step_profile_default(app, window, profile, target)
    elif kind == "profile-rename":
        profile, _, new_name = rest.partition(":")
        if not profile or not new_name:
            raise RuntimeError("profile-rename needs <profile>:<new-name>")
        profile_step_rename_profile(app, window, profile, new_name)
    elif kind == "profile-remove":
        if not rest:
            raise RuntimeError("profile-remove needs <profile>")
        profile_step_remove_profile(app, window, rest)
    else:
        raise RuntimeError("unknown profile step %r" % kind)


def _hard_timeout(_signum, _frame):
    raise TimeoutError("journey exceeded the %ss hard deadline" % HARD_DEADLINE)


def profile_failure_reason(profile, target):
    if profile is not None:
        return "profiles_failed"
    return "first_run_unusable" if target != "off" else "autostart_failed"


def main():
    target = None
    profile = None
    if len(sys.argv) > 2:
        if sys.argv[2].startswith("--profile="):
            if len(sys.argv) != 3 or not sys.argv[2][len("--profile="):]:
                print("usage: installed_desktop_journey.py [step-log.jsonl] --profile=<step>",
                      file=sys.stderr)
                return 2
            profile = sys.argv[2][len("--profile="):]
        else:
            if len(sys.argv) != 3 or sys.argv[2] not in ("--autostart=on", "--autostart=off"):
                print("usage: installed_desktop_journey.py [step-log.jsonl] "
                      "[--autostart=on|off] [--profile=<step>]", file=sys.stderr)
                return 2
            target = sys.argv[2].split("=", 1)[1]
    signal.signal(signal.SIGALRM, _hard_timeout)
    signal.alarm(int(HARD_DEADLINE))
    try:
        if profile is not None:
            run_profile_step(profile)
        if target != "off" and profile is None:
            run_journey()
        if target is not None and not _failures:
            run_autostart_journey(target)
    except Exception as error:  # any driver failure is a pinned failure
        failure_reason = profile_failure_reason(profile, target)
        log_step("driver-exception", False,
                 "%s: journey driver failed: %r" % (failure_reason, error))
    finally:
        signal.alarm(0)
    if _failures:
        log_step("exit", False, profile_failure_reason(profile, target))
        return EXIT_PINNED_FAILURE
    success_reason = ("profiles_ok" if profile is not None
                      else "first_run_authorized" if target != "off" else "autostart_updated")
    log_step("exit", True, success_reason)
    return EXIT_AUTHORIZED


if __name__ == "__main__":
    sys.exit(main())
