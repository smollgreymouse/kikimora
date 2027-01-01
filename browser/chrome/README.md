# Kikimora Chrome extension

Manifest V3 extension for managing the Kikimora **role routing lists**
(`frankfurt`, …) directly from Google Chrome. The old `primary`/`secondary`
zones are gone: every list belongs to a role, and the extension reads and
writes them through the Kikimora core control socket — the same authority the
desktop UI uses.

The popup can:

- prefill the domain from the active HTTP/HTTPS tab;
- add it to the selected role (radio list built from the roles known to the core);
- show every role's configured domain list with its state and count;
- filter visible domains;
- remove a domain from its role.

The extension uses the repository-level `kikimora.png` as its toolbar icon,
extension-management icon, and popup header artwork. The Chrome-only installer
copies that image into the installed unpacked-extension directory together with
the manifest and popup files.

## Architecture

```text
Chrome popup
    |
    | chrome.runtime.sendNativeMessage()
    v
com.kikimora.domain_manager
    |
    | Unix socket /run/kikimora/core.sock (API v3, 4-byte BE length + JSON)
    v
Kikimora core: GetRoutingLists / SetRoutingList
```

There is no localhost HTTP server and no listening network port. Chrome starts
the native host only for a request from the extension. The native host manifest
allows exactly this extension ID:

```text
amllchapajpfdibbngeghpjbbofemaif
```

The extension ID is stable because `manifest.json` contains a fixed public key.
The native host validates the caller origin, role name, entry syntax
(domain, wildcard, IP or CIDR) and action.

Reads and writes go through the core socket as the desktop session user; no
`pkexec` prompt is needed. The core performs the transactional list update
(`SetRoutingList`), regenerates and validates the Leshy configuration, reloads
Leshy, and rolls back on failure. `SetRoutingList` is rejected while a role
lifecycle transition is in progress, so the extension only edits existing role
lists — create roles in the Kikimora UI. `bypass.txt` is a global decision and
is intentionally not editable from the extension.

The socket path can be overridden with the `KIKIMORA_CORE_SOCKET` environment
variable (used by tests).

## Install

The Chrome integration is an optional component. A normal Kikimora installation:

```bash
sudo ./install.sh
```

does **not** install browser files, the native messaging host, or Chrome
registrations.

Kikimora must already be installed at `/usr/local/sbin/kikimora` and running
(the core control socket is `/run/kikimora/core.sock`). The desktop must provide
`python3`. The extracted package must include the repository-level
`kikimora.png`. From the root of the extracted Kikimora package run the
dedicated installer command:

```bash
./browser/chrome/test.sh
sudo ./install.sh chrome-extension
```

This command installs only the browser integration; it does not reinstall,
upgrade, or reconfigure Kikimora itself.

The lower-level script `sudo browser/chrome/install.sh` performs the same
Chrome-only installation, but the top-level command is the supported entrypoint.

Then in Google Chrome:

1. Open `chrome://extensions`.
2. Enable **Developer mode**.
3. Click **Load unpacked**.
4. Select `/usr/local/share/kikimora/chrome-domain-extension`.
5. Pin **Kikimora Domain Router** to the toolbar.

The same system-wide native host registration is installed for Google Chrome,
Google Chrome for Testing, and Chromium.

## Use

Open the extension to see every role's list immediately. Use the filter field
to find a domain in long lists. The role's state from the core snapshot
(`Ready`, …) is shown next to its name.

To add the current site, choose a role and press **Add domain**. The domain
field remains editable before submission. Adding a domain that already exists
in the selected role is reported as such without a rewrite.

To remove an entry, press **Delete** next to it and confirm the action. The
change is applied through the core socket; if the role list is currently
protected by a lifecycle transition, the core error is shown in the popup.

## Uninstall

```bash
sudo browser/chrome/uninstall.sh
```

Then remove the unpacked extension from `chrome://extensions`.
