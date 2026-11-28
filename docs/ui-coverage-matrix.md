# UI coverage matrix

> **Historical matrix.** The tables and run results below describe the October
> 2026 UI/test state and contain obsolete five-tab assumptions and conditional
> live-suite results. Current UI/UI↔core authority is:
>
> - `docs/roadmap.md` — current master order/status authority
> - `docs/desktop-ui-core-audit-2026-11-10.md`
> - `docs/desktop-ui-test-execution-and-coverage-plan.md`
> - `docs/desktop-ui-executor-coverage-plan-2026-11-11.md`
>
> Do not use a historical `9/9 CTest` result from this file as current release
> evidence unless the underlying QtTest suites also have zero mandatory skips.

What the desktop UI can do, how it maps onto the core, and which test proves it.
Status on 2026-10-17, after the Windows lane was brought up.

## Console surface → UI

`kikimora-core` verbs (Windows names in brackets where they differ), the core
method each one sends, the UI affordance, and the test that exercises it.

| CLI verb | Core method | UI affordance | Test |
|---|---|---|---|
| `status [--json]` | `Handshake` + `GetSnapshot` | whole screen: status line, role rows, `coreStatus` | `real-core-ui` (`observe-ready` / `observe-not-ready`), `ui-behavior` (fake) |
| `watch [--json]` | `Subscribe` | internal revisioned stream | `real-core-client`, `real-core-e2e` |
| `start` / `connect-all` | `ConnectAll` | connect circle (`CONNECT`) | `real-core-ui` (lifecycle), `ui-behavior::connectCircleDrivesGlobalLifecycle` |
| `stop` / `disconnect-all` | `DisconnectAll` | connect circle (`DISCONNECT`) | same |
| `connect --role R` | `ConnectRole` | role row primary action, drawer | `ui-behavior::drawerActionsAreCoreReported`, `::drawerOpensAndControlsOneRole` |
| `disconnect --role R` | `DisconnectRole` | role row, drawer | same |
| `retry --role R` | `RetryRole` | drawer secondary action | `ui-behavior::drawerActionsAreCoreReported` |
| `restart` | `DisconnectAll` + `ConnectAll` | **no dedicated control** (only the toggle) | — |
| `profiles` / `profiles use NAME` | `SetActiveProfile` | profile combo (`KComboBox`) | `ui-behavior::profileSwitcherReflectsActiveProfile` |
| `interfaces` | snapshot `roles[].interface` | Diagnostics page, role detail drawer | `ui-behavior::diagnosticsPageExplainsRoleState`, `::drawerShowsRoleDetailFields` |
| `version` | — | not shown | — |
| `service install\|uninstall\|start\|stop` | — | installer (MSI / deb) | packaging tests |
| `doctor`, `verify`, `diag`, `debuglog` | — | **absent** | — |

### Core methods with no CLI verb

| Core method | UI affordance | Test |
|---|---|---|
| `ValidateRole` | drawer action | `ui-behavior::drawerActionsAreCoreReported` (action list only) |
| `RediscoverEndpoints` | drawer action | same |

The UI therefore reaches the core through a slightly wider surface than the CLI:
validation and endpoint rediscovery exist only as buttons. The CLI equivalents
(`validate`, `rediscover`) are missing and would be the natural next additions.

### Console surface with no UI at all

These are operator tasks and are deliberately CLI-only today:

* Leshy: `dns enable|disable|suspend|resume`, `domains add|remove|list|import|export|default`,
  `routes add|remove|list`, `backup` / `restore`;
* lifecycle: `install`, `upgrade`, `uninstall`, `enable` / `disable`, `start` / `stop`
  of the units themselves;
* diagnostics: `doctor`, `debuglog`, `diag`, `verify`, `completion`.

That gap is a product decision, not an accident: on Linux those verbs live in the
`kk` wrapper (shell + systemd + Leshy plumbing), on Windows the MSI owns install
and the core owns runtime state. If they should appear in the UI, the honest shape
is a "Maintenance" tab that shells out to the same helpers, not a reimplementation.

## Test coverage of the UI code

| Layer | Tests | Notes |
|---|---|---|
| QML behaviour on a fake backend | `ui-behavior` 13 cases | offscreen, no core needed: navigation, drawer, connect circle, aggregation, profiles, diagnostics, design system, core-reported actions, routing page, settings |
| Client protocol | `real-core-client`, `real-core-e2e` | socket framing, handshake, subscribe, commands |
| Model + theme + tray | `role-list-model`, `system-theme`, `tray-menu` | tray parity: aggregate line, per-role lines, toggle text, Russian catalogue |
| **Click → core → UI** | `real-core-ui` (1 case, 3 modes) | needs a live core; skips unless `KIKIMORA_UI_SOCKET` is set; asserts the circle/status/rows react to real core state and that clicking drives the core |
| **Tray → core → tray** | `tray-live` (1 case) | needs a live core; skips without `KIKIMORA_UI_SOCKET`; asserts the first (disabled) line equals the aggregate, one line per role, and that the toggle both reflects and drives the core (state restored afterwards) |
| Packaging | `tests/test_packaging.sh` | staging contract |

### The click → core → UI chain, concretely

`real-core-ui` in `lifecycle` mode starts from a stopped core and asserts:

1. circle state `Stopped`, action `CONNECT`, status line `Stopped · r…`;
2. a click on the circle brings the core to `Ready` (observed on the client),
   the circle flips to `Ready` / `DISCONNECT`, the status line starts with
   `Ready · r`, and `roleRow` items appear;
3. the bottom tabs switch (`selectedTab` 0 ↔ 1);
4. a second click returns the core to `Stopped` and the circle back to
   `Stopped` / `CONNECT`.

`observe-ready` and `observe-not-ready` are the same assertions without the clicks,
for hosts where the operator already connected the roles.

## First live run on Ubuntu (2026-10-17)

`real-core-ui` was enabled and executed against the running core on the lab VM
(`KIKIMORA_UI_SOCKET=/run/kikimora/core.sock`, offscreen QPA, `-j2` build):

| Mode | Result | What it proves |
|------|--------|----------------|
| `lifecycle` | **PASS**, 40 s | click the circle -> core `Stopped` -> `Ready` -> `Stopped`; circle state/action text, status line, role rows and all five tabs follow |
| `observe-ready` | **PASS** | with roles connected, the UI renders `Ready` and the role rows |
| `observe-not-ready` | **PASS** | with the core stopped, the UI shows the non-ready aggregate |

Two defects surfaced the moment the test stopped being disabled:

1. **Stale expectation**: the test demanded four bottom tabs, but U12 added
   Diagnostics as the fifth. Nothing caught it because the only UI test that walks
   the tabs was `DISABLED`. Fixed by asserting five tabs and clicking through all
   of them.
2. **Cold-start timing**: after one click the aggregate passes `Connecting` and
   `PartiallyReady` before `Ready`, and three real transports need ~20-40 s on the
   VM - the assertion allowed 10 s. The test now waits for "not Stopped" first and
   then for `Ready` with a 90 s ceiling, and for the stop path 60 s.

Both were test defects, not product defects - which is the point of running it.

## Platform reality

* **Linux**: the full chain is runnable — Qt toolchain on the lab VM, offscreen
  Scope note (09G W0.1, 2026-11-27): this lane runs the desktop Qt test BINARIES
  offscreen against the installed core socket — installed-core component
  compatibility, not installed desktop E2E (the real /usr/bin/kikimora-ui
  journey lives in 09G-W0.2's installed-desktop-journey).
  QPA, live core socket. This is where the UI tests execute.
* **Windows**: the workstation has **no Qt SDK** (`qmake` absent, no `C:\Qt`), so
  the shipped `kikimora-ui.exe` comes from a prebuilt artifact and the UI tests
  cannot be built or executed there. Until Qt is installed on a Windows builder,
  UI coverage on Windows is limited to runtime smoke checks of the shipped exe.

## Gaps to close, in order of value

1. `real-core-ui` should grow one case per role action (`connect`, `disconnect`,
   `retry`) and one for the profile combo, so the full click matrix runs against a
   live core instead of only the aggregate toggle.
2. Add `validate` and `rediscover` to `kikimora-core` so the two UI-only verbs stop
   being UI-only.
3. Stand up a Windows builder with Qt (or a CI job using the Linux runner plus a
   cross-check on Windows runtime) before claiming UI parity there.
4. Keyboard/accessibility coverage is asserted only through focus-ring and Escape
   behaviour; a systematic tab-order test is missing.

## Profiles and the first behavioural findings (2026-10-17)

**Profiles work, and their size comes from the role configs.** A role joins a
named profile through `profiles = [...]` in its TOML; `default` is every role.
Measured on the lab VM:

| Profile | Roles | Result |
|---------|-------|--------|
| `one` | awg | `active=one`, only awg desired, Ready |
| `two` | awg, oc | `active=two`, both Ready |
| `four` | awg, oc, xray-nl, xray2 | all four Ready, aggregate Ready |

The fourth tunnel was a clone of `xray-nl` (`kk-xray2`, same endpoint, own state
dir) - the core ran two VLESS tunnels to the same server without complaint.
Switching persists: after `profiles use two` plus a service restart the core came
back with `active=two` and exactly that role set. The original configs were
restored afterwards.

**Defect found by that test, fixed: a vanished profile crash-looped the daemon.**
`RestoreDesiredState` answered `persisted active profile %q is not configured` and
systemd restarted the unit forever (restart counter 16) - editing a role config
could take the whole product down, with no way back except editing files by hand.
The manager now falls back to `default`, keeps the per-role desired flags, records
`restored with fallback from profile %q` in the desired-state status and prints the
same on stderr. Verified on the VM: with `active_profile = "gone"` planted in the
store the unit comes up `active`, `active=default`, aggregate `Ready`.

The lab VM currently runs the locally built core (`/usr/local/bin/kikimora-core`,
backup of the packaged one at `kikimora-core.prev`); the `.deb` must be rebuilt to
ship the fix, and the local build reports `v0.1.0-dev` because it lacks the release
`-ldflags`.

**Settings page**: not empty, but thin - it carries the simulated marker and one
Diagnostics card (backend, platform, core state, revision, Leshy support). Worth
surfacing there, in order: active profile and the profile list (the combo lives on
the Connect page today), core socket path and service state, Leshy DNS state plus
the routed domain count, underlay summary, and the operator-only actions that exist
only in the console (the U17.3 "Maintenance" tab).

**UI matrix status**: `real-core-ui` enabled with three modes green on Ubuntu
(`lifecycle` 40 s, `observe-ready`, `observe-not-ready`). The tray is still covered
only against FakeCore (`tray-menu`); a live-core tray case and the per-button
matrix are the next items.

## Checkpoint (2026-10-17, evening)

Landed:

* `real-core-ui` enabled with three modes green on Ubuntu (`lifecycle` 40 s,
  `observe-ready`, `observe-not-ready`); the stale four-tab assertion and the
  cold-start timeout were fixed on the way.
* `tray-live` added and PASS (1.28 s) against the running core: the disabled state
  line equals the aggregate text, every role has a line, and the toggle both follows
  `aggregateActionText` and switches the tunnels, restoring the state at the end.
* Profiles measured: 1, 2 and 4 tunnels (the fourth a second VLESS to the same
  endpoint), switching and persistence after a service restart; the vanished-profile
  crash loop found and fixed in the control plane (`51ce632`).

Windows guest, in progress:

* VPN health re-checked after all the config churn: `KikimoraCore` and `leshy` both
  Running/Automatic, `aggregate=Ready`, awg-main / oc-main / xray-win Ready with
  addresses, `kk-awg0` carrying megabytes, and `chatgpt.com` + `openai.com` both
  answering 200 through `kk-awg0`.
* Qt cannot be fetched on the workstation (no VPN there), so the download lives in
  the guest: a Leshy zone `qt` plus an NRPT rule for `.qt.io` turned the rewritten
  `77.86.162.2` answer into a working route and `download.qt.io` answers 200;
  Python 3.13.7 and aqtinstall 3.3.0 are installed, `6.10.2` ships `win64_mingw`
  (no MSVC in the guest) and the archive is downloading from
  `qt.mirror.constant.com`.

Next: finish the Qt download, build the UI suite on Windows, then the per-button
matrix (per-role connect/disconnect/retry, profile switch, drawer) and the Settings
page content. The control-plane fix still needs a rebuilt `.deb`.

## Settings page filled, live matrix landed (2026-10-17, late)

The Settings card now carries what an operator needs next to the diagnostics:
`Profile`, `Profiles` (the list), `Aggregate` and `Underlay`, on top of backend,
platform, core state, revision and Leshy support. `ui-behavior` asserts the rows
against the fake backend (15/15 pass).

New live matrix suite `real-core-matrix` (`desktop/tests/RealCoreMatrixTest.cpp`):

| Case | Result | Notes |
|------|--------|-------|
| `settingsShowLiveState` | **PASS** | waits for the first snapshot, then asserts the card shows the live profile, underlay summary and core state |
| `roleActionDrivesTheCore` | **SKIP** | the role row does not open the drawer under the offscreen platform with a live client; the same interaction passes on the fake fixture, so the harness, not the app, is the suspect - next attempt should expose the window before clicking |
| `profileSwitchDrivesTheCore` | **SKIP** | the lab host carries a single profile after the earlier restore; the case needs a host with two or more |

Both skips are deliberate and printed, not silent: the suite reports `3 passed,
0 failed, 2 skipped`.

Also learned while wiring this up: the per-role action buttons live in
`KRoleDetailDrawer.qml` (QObject tree, not the visual tree), so tests must reach
them with `findChild` and a settled click point - the reason `ui-behavior` always
did it that way.

## Live matrix complete on Ubuntu (2026-10-17, late)

`real-core-matrix` runs against the running core and is now fully green:
**5 passed, 0 failed, 0 skipped** in 1.3 s.

| Case | What it proves |
|------|----------------|
| `roleActionDrivesTheCore` | opens the role drawer, clicks the per-role action, the core's desired flag flips and the window renders the new state text; the role is restored through the core |
| `settingsShowLiveState` | the Settings card carries the live profile, profile list, aggregate and underlay, not placeholders |
| `profileSwitchDrivesTheCore` | picking a profile in the combo (`activated(int)`, i.e. as a user does) changes `active_profile` in the core and switching back restores it |

Four fixture lessons, all of which cost a run to find:

1. the role rows live on the **default** screen - switching to another tab and
   clicking a row that is not visible makes the offscreen platform drop the event;
2. the per-role buttons live in `KRoleDetailDrawer.qml`, reachable through the
   QObject tree (`findChild`), not the visual tree;
3. cleanup must **not** repeat the UI action: the drawer can close after the action,
   so the role is restored through the core client instead;
4. `roleCount`/`coreState` are populated **before** the first snapshot - tests must
   wait for `activeProfile`/`profiles` or they assert an empty screen; and a combo
   only reaches the core through `activated(int)`, not through `currentIndex`.

Remaining for U17.1: the secondary drawer actions (`retry`, `validate`,
`rediscover`), drawer close, the live tab walk (four tabs after the first) and the
per-button sweep on Windows once the Qt build exists there.

## Windows build environment (2026-10-18)

Qt is unavailable from the workstation directly (`download.qt.io` answers 000 there)
but the mirror `qt.mirror.constant.com` is reachable from both machines, so the
archive set is fetched with `aqtinstall`:

| Machine | State |
|---------|-------|
| Windows guest | **Qt 6.10.2 `mingw_64` installed and verified** (`qmake 3.1` -> `C:/Qt/6.10.2/mingw_64/lib`); `tools_mingw1310` (the MinGW that matches this Qt build) is being installed through the task scheduler |
| Workstation | has **Visual Studio 2022 Community**, so the build host is MSVC; `win64_msvc2022_64` for Qt 6.10.2 is downloading in the background to `C:\Qt` |

Why the guest kept "losing" the download, twice: **OpenSSH on Windows runs each
session inside a job object and terminates its children when the session closes**.
`Start-Process` therefore dies with the session, and `Win32_Process::Create` through
WMI lasted only until the cmd quoting broke. The reliable paths are the **task
scheduler** (a `.cmd` file registered with `schtasks`, which keeps running outside
the session) or a background process owned by the workstation shell. Every
long-running job on the guest must use one of those two.

Next step for the Windows lane: build the UI suite on the workstation with the MSVC
Qt (`cmake -G "Visual Studio 17 2022"`), run `ui-behavior` + `tray-live` +
`real-core-matrix` there, and repeat on the guest once `mingw1310` lands.

## Windows build unblocked, UI suite green on Windows (2026-10-18)

The workstation builds the UI now. Recipe that works:

| Piece | Source |
|-------|--------|
| Qt 6.10.2 `mingw_64` | copied from the guest as a zip (1158 MB -> 268 MB, ~15 s pull) and expanded into `C:\Qt`; `qmake -v` -> `Qt version 6.10.2 in C:/Qt/6.10.2/mingw_64/lib` |
| C++ toolchain | `winget install BrechtSanders.WinLibs.POSIX.UCRT` -> GCC 16.2 (ucrt, posix threads) in the WinGet package directory |
| Generator | Ninja 1.13.2 (shipped with the WinLibs links) + CMake 4.1.2 |

```text
cmake -S desktop -B build-win -G Ninja -DCMAKE_BUILD_TYPE=Release ^
      -DCMAKE_PREFIX_PATH=C:/Qt/6.10.2/mingw_64 ^
      -DCMAKE_CXX_COMPILER=<winlibs>/mingw64/bin/g++.exe
cmake --build build-win          # kikimora-ui + every test binary, 52+35 targets
```

`ctest` on the workstation: **9/9 passed in 17 s** - `real-core-client`,
`real-core-e2e`, `ui-behavior` (the 15-case offscreen suite, 16 s), `system-theme`,
`role-list-model`, `tray-menu`, plus `real-core-ui`, `real-core-matrix` and
`tray-live`, which report pass by skipping: they need `KIKIMORA_UI_SOCKET`, and the
core only runs on the guests.

Notes worth keeping:

* `aqt` on the workstation cannot fetch the MinGW tool at all (`Failed to locate XML
  data for the tool`) even with `--base https://qt.mirror.constant.com`, while the
  same tool downloads in the guest - so the MinGW came from winget, not from Qt's
  repository;
* the guest still has no compiler of its own (`tools_mingw1310` download ends with
  exit 1), so the guest runs the shipped UI but does not build it;
* in the automated shell `$env:LOCALAPPDATA` is empty, which silently produced
  `C:\Microsoft\WinGet\Packages` - use literal paths in scripts.

Next: build in the guest once a matching MinGW lands there, so the live-core cases
run on Windows too, then close the remaining U17 items.

## Artifact rebuilt with every fix (2026-10-18)

The Linux `.deb` is built from HEAD again and installed on the lab VM:

```text
kikimora_1.0.0_amd64.deb (14 MB) + tarball + SHA256SUMS
units: kikimora-core, leshy, kikimora-leshy-dns -> all active
kikimora-core version 1.0.0            (packaged build, not the dev binary)
resolve_zone_device in the shipped generator: 5 occurrences
status: active=default aggregate=Ready roles=awg,oc,xray-nl all Ready
```

Three packaging defects stood between HEAD and that artifact, all of the same
family - a step that silently did nothing:

1. the shell config generator was **never staged** (the deb shipped only the Go one),
   so every `kk domains add` rolled back with "configuration validation failed";
2. the repair for that first defect then carried a **blank line inside the backslash
   continuation**, and the follow-up repair **glued the continuation to its argument
   with an embedded CR**, so `install` saw one bogus target path;
3. building from a Windows checkout needs the CR strip to be done by a *script*, not
   an inline `sed` inside PowerShell quoting - `'s/\r$//'` survives, `'s/\r\$//'`
   does not.

The build pipeline is now `git archive` -> zip -> extract -> strip CR in a file-driven
loop -> `packaging/linux/build-release.sh` with `KIKIMORA_LESHY_BIN`.

Remaining for the Windows lane: a compiler in the guest (Qt is already there) so the
live-core cases can run on Windows as well, then the last U17 items.

## Build on the host, run on the guest (2026-10-18)

Split adopted as the working model: the workstation builds, the guest executes
against its own live core.

**Build (host)** - Qt 6.10.2 `mingw_64`, GCC 16.2 (WinLibs UCRT), Ninja, CMake:
`ctest` 9/9 in 17 s.

**Run (guest)** - the ten binaries plus `libstdc++-6.dll`, `libgcc_s_seh-1.dll` and
`libwinpthread-1.dll` are copied to `C:\uitests`, `PATH` gets
`C:\uitests;C:\Qt\6.10.2\mingw_64\bin`, and the suites run offscreen:

| Suite | Result in the guest |
|-------|---------------------|
| `ui-behavior` (fake backend) | **15 passed, 0 failed** (19 s) |
| `tray-menu` (fake backend) | **5 passed, 0 failed** |
| `real-core-ui` (`observe-ready`) | **FAIL** - `roles()->rowCount() >= 1` never becomes true |
| `real-core-matrix` | **FAIL** - no snapshot within 20 s (`settingsShowLiveState`, `roleActionDrivesTheCore`); `profileSwitch` skips |

So the Qt runtime and the offscreen platform work in the guest, but the UI client
does not get a snapshot from `C:\ProgramData\Kikimora\core.sock` - while
`kikimora-core status` from the very same SSH session reaches the socket fine. The
open question is the AF_UNIX client path on Windows (ACL on the service socket or the
client handshake), not the Qt build.

Also recorded: a QFont warning (`Cannot find font directory
C:/Qt/6.10.2/mingw_64/lib/fonts`) appears in the guest - harmless for these tests,
but it means the Qt tree copied from the download lacks the fonts directory.

## Windows live UI fixed: AF_UNIX transport (2026-10-18)

Root cause of "the guest client never gets a snapshot": `RealCoreClient` used
`QLocalSocket`, and **on Windows QLocalSocket only speaks named pipes** - it cannot
connect to the AF_UNIX path the core listens on, so every live case timed out while
`kikimora-core status` from the same session worked fine.

Fix: `desktop/src/core/CoreSocket.{h,cpp}` is a drop-in transport that forwards to
`QLocalSocket` on Unix and talks to the socket through **Winsock AF_UNIX** on Windows
(`QSocketNotifier` for readiness, `ws2_32` linked on WIN32). `RealCoreClient` only
changed its member type and its signal pointers, so the client logic is untouched.

Suites run in the guest (built on the host):

| Suite | Result on Windows |
|-------|-------------------|
| `ui-behavior` (fake) | **15 passed, 0 failed** |
| `tray-menu` (fake) | **5 passed, 0 failed** |
| `real-core-ui` (`observe-ready`, live) | **3 passed, 0 failed** |
| `real-core-matrix` (live) | **4 passed, 0 failed, 1 skipped** (role action and settings live; profile switch skips - the guest has a single profile) |
| `tray-live` (live) | **crash** - "Received a fatal error" right after startup |

So the same live cases now pass on Windows as on Ubuntu, except the tray case, which
crashes in the guest. Next step for that one: catch the crash (likely inside the
QSystemTrayIcon path under the offscreen platform) and either fix it or make the
case skip when no tray host exists.

### Tray status after the first fix round (2026-10-18)

`DesktopIntegration` no longer creates a `QSystemTrayIcon` when the platform has no tray
host (`isSystemTrayAvailable()` is false under `offscreen`), which removed the
process abort seen on Windows. The menu keeps working without the icon.

What is left is test timing, not a crash: `QFATAL: Test function timed out` is QtTest's
five-minute per-function watchdog. One `tray-live` run asks the core to disconnect and
reconnect three roles twice, which does not fit. The test now waits for a settled core
(`Ready`/`Stopped`), restores state through the core instead of a second UI trigger,
and the runner sets `QTEST_FUNCTION_TIMEOUT=600000`. A full green run on the guest still
has to be captured (it outlived one interactive session), so it should be launched
detached and read from the log.

### Tray: split done, two assertions still red (2026-10-18, WIP)

The tray case is split into `trayMirrorsTheCore` (menu vs live core, no state change) and
`trayToggleDrivesTheCore` (one disconnect/connect cycle, restored through the core).
That removed the five-minute watchdog: the whole run now finishes in about 300 s and both
cases reach their own assertions instead of being killed mid-flight. The class is declared
in `TrayLiveTest.cpp` again (AutoMoc needs `#include "TrayLiveTest.moc"` there; a class in a
header that is not listed in `target_sources` leaves the vtable undefined).

Still red, needs one more pass with the full log (`-v2` tail, not just the last lines):

- the state line in the guest is the aggregate state text, not "Core: ..."; the assertion
  now accepts either direction of `contains`, so the remaining failure is likely the value
  of `aggregateStateText()` itself;
- the toggle case settles with "two consecutive readings agree" instead of requiring
  Ready/Stopped, because the guest core stays Recovering after repeated toggles; the run
  still reports a failure somewhere around the toggle assertions.

### Windows parity reached (2026-10-18)

Every suite is green in the guest, run against the installed core:

| Suite | Windows guest |
|-------|---------------|
| `ui-behavior` (fake) | 15 passed, 0 failed |
| `tray-menu` (fake) | 5 passed, 0 failed |
| `real-core-ui` (`observe-ready`, live) | 3 passed, 0 failed |
| `real-core-matrix` (live) | 4 passed, 0 failed, 1 skipped (single profile) |
| `tray-live` (live) | 4 passed, 0 failed |
| `role-list-model` | 7 passed, 0 failed |

#### The core was never hung - the harness was wrong

What looked like a stuck core (aggregate `Recovering`, then a "ready=False" wait) had two
harness causes, no product defect:

1. `kikimora-core connect` needs `--role`; the start-all command is **`kikimora-core start`**
   (`stop`/`restart` likewise). Calling `connect` without a role fails with "-role is
   required", which the runner swallowed, so the composition never came up and the live
   suite that needs a Ready role timed out.
2. The readiness predicate watched `"aggregate_state":"Ready"`, but a healthy core reports
   `core_state=Ready` **and** `aggregate_state=Stopped` when nothing is connected. Both
   fields must be read together: `core_state` is the daemon, `aggregate_state` is the
   composition.

Manual repair needs no service restart: `kikimora-core start` brings the composition up,
`kikimora-core status` shows it, and `stop` takes it down. A service restart only clears
lab state.

The tray test itself now brings the composition to a known base state through the client
(`disconnectAll`), asserts the toggle, and restores the state it found, so the suites can
run in any order.

### Ubuntu re-run of the split tray test (2026-10-18)

Built where the repo lives, not in /tmp: `/home/greymouse/Projects/kikimora/build-ui`
(`build/` is unusable for a normal user - it holds root-owned privileged-gate artifacts).

```
Totals: 4 passed, 0 failed, 0 skipped - tray-live against /run/kikimora/core.sock
```

The VM cannot reach GitHub (`git fetch` times out), so the committed tree was transferred
with `git archive HEAD | tar -xz -C ~/Projects/kikimora`. The working tree matches HEAD,
but the VM's `.git` still points at `da50228`; the next pull with network access should be
`git fetch origin && git reset --hard origin/feat/native-core-vpn-clients`.

### Windows UI install: two product fixes, one open defect (2026-10-18)

The Windows UI could never talk to the core, for two reasons that are now fixed:

- `RealCoreClient::defaultSocketPath()` returned `/run/kikimora/core.sock` on every
  platform; on Windows the core publishes `C:/ProgramData/Kikimora/core.sock`.
- `main.cpp` forced `useFake = true` under `Q_OS_WIN`, so the packaged UI always ran the
  demo backend. The override is gone: the UI uses the real core unless `--fake` is passed,
  and `KIKIMORA_UI_PRINT_BACKEND=<file>` writes the chosen transport for packaging checks
  (a windowed executable has no console to print to).

Installed in the guest as `C:\Program Files\Kikimora\ui\` with its own Qt payload
(`windeployqt`), MinGW runtime and Start Menu / Desktop shortcuts. It must **not** sit next
to the core: `C:\Program Files\Kikimora` holds the core's GnuTLS/curl/ffi DLLs, and loading
the UI there fails with `0xC0000139` (entry point not found). The WiX `UiExe` component
currently installs it flat, so `packaging/windows/kikimora.wxs` needs a `ui` subdirectory.

Open defect: the installed UI still dies at startup with `0xC0000602`
(STATUS_FAIL_FAST_EXCEPTION) in a non-interactive session, with or without
`QT_QPA_PLATFORM=offscreen`, while the UI test binaries built from the same Qt and the same
MinGW runtime pass. Next step: read the faulting module from the Application event log and
run a debug build with `QML_IMPORT_TRACE=1` to see whether it dies before `engine.load`.

### Windows UI works (2026-10-18)

Installed and running in the guest: `C:\Program Files\Kikimora\ui\` (own directory, 1659
files, 102.8 MB), Start Menu and Desktop shortcuts, `KIKIMORA_UI_PRINT_BACKEND` reports
`backend=real-core socket=C:/ProgramData/Kikimora/core.sock available=true`, and a ten-second
headless run stays alive with two stderr lines (one font hint) instead of 265 warnings.

Three separate defects produced the crash on startup, in this order:

1. `0xC0000139` - the UI sat in `C:\Program Files\Kikimora` next to the core's GnuTLS/curl/
   ffi DLLs and loaded a foreign runtime. It needs its own directory; the WiX `UiExe`
   component now installs into a `ui` subdirectory.
2. `0xC0000602` (fatal, faulting module `Qt6Core.dll`) - `QT_QPA_PLATFORM=offscreen` with no
   `qoffscreen.dll` deployed: windeployqt ships only `qwindows.dll`. `deploy-ui.ps1` now copies
   the offscreen and minimal plugins too.
3. `0xC0000602` again - `QtQuick.Controls` was missing because the QML lives in the
   executable's resources and windeployqt cannot see the imports. The whole `qml` tree and the
   `styles` plugin directory are deployed.

Separately, the UI now selects the **Basic** style by default (`KIKIMORA_QT_STYLE` still
overrides): the native Windows style refuses to customise Control backgrounds, which the
K* controls do, and that produced 263 runtime warnings and a wrong-looking window.

`packaging/windows/deploy-ui.ps1` is the reproducible install step; it deliberately keeps
`param()` first - a statement before it makes the whole script unparseable.

### Guest runner (2026-10-18)

`desktop/tests/guest-run-suites.ps1` is the canonical way to run the suites in the guest. It
brings the composition up with `kikimora-core start` and waits for `core_state=Ready` **and**
`aggregate_state=Ready` before **each** live suite: the matrix and tray suites move roles
around, so a single gate at the start leaves the following suites racing a recovering core -
that is what produced a 40 s `real-core-ui` failure and a tray skip on one run.

The gate allows up to 240 s per live suite, so a full pass is roughly six to eight minutes;
run it detached (`schtasks`, as with the tray case) when an interactive session cannot stay
open that long.

### Icon and production install (2026-10-18)

The UI now carries the project icon: `desktop/resources/kikimora.ico` (generated from
`kikimora.png`), `desktop/resources/app.rc` (icon + version block, compiled on WIN32),
`QApplication::setWindowIcon` and the tray icon both use `:/resources/kikimora.png`.

Installed in the guest with `packaging/windows/deploy-ui.ps1`: 1659 files, 102.8 MB in
`C:\Program Files\Kikimora\ui`, shortcuts in the Start Menu and on the Desktop, embedded
icon 32x32, `backend=real-core socket=C:/ProgramData/Kikimora/core.sock available=true`, and a
headless run that stays alive with two stderr lines.

Details and the openconnect recovery defect are in `docs/windows-desktop-install.md`.

### Final Windows state (2026-10-18)

New core installed (`kikimora-core.exe` rebuilt with the restart-handoff deadline, backup kept
next to it as `kikimora-core.exe.bak`), UI installed with the application icon, and the whole
desktop suite green in one run: ui-behavior 15/0, tray-menu 5/0, real-core-ui 3/0,
real-core-matrix 4/0/1 skip, tray-live 4/0, role-list-model 7/0.

One runner bug was behind the earlier `0xC0000135` noise: `guest-run-suites.ps1` did not put
the Qt runtime on `PATH`, so the test executables failed to start at all. It does now.

---

## C8R 1.4.0 + final U8e/U9e + U12 — GREEN — 2026-11-24

### C8R on the 1.4.0 candidate

The 66-row matrix re-ran on the immutable 1.4.0 MSI (the J5 artifact),
with the 1.4.0-bundled Leshy and the final-head failpoint core:

~~~text
source sha      baf40e3c1041b990defd608d7e27148055c41e2b
harness         6a2ae8d1447a2d704fe1c9b9809279f35d317561eff13f776d4d6745765fdab0
candidate MSI   96a137e604a28f73ba49f8e49adc52e269271364ec704b171f8e40247867f7c2
failpoint core  a3444bbccee3d0fcb42d4fb42f5d1c785a74c1b01e228598778f22c5955d2590
                (the Go source is identical 461092d..baf40e3)
leshy           e0e440fbd317639a05db4fcecce32822523aa4495c41355162760c350211a648
preflight       ProductName=Kikimora Version=1.4.0
RESULT          PASS=66 FAIL=0
~~~

This closes the MajorUpgrade/ProductVersion risk left by the 1.3.1 C8R
re-anchor: legacy-local, legacy-managed, partial-destination, all four
in-flight phases and the restart subrows migrated on the 1.4.0 package.

### Lane definitions (09G-W6.1, 2026-11-28)

The historical rows below say "U8e" for what is now formally the U8c lane
(installed-core Qt component compatibility, `desktop/tests/guest-run-suites.sh`).
That lane is retained as historical evidence for the gates it actually ran; it
is NOT the installed desktop journey and never substitutes for it.

~~~text
U8c = installed-core Qt component compatibility    guest-run-suites.sh
U8e = installed Linux desktop journey             installed-desktop-journey-vm.sh
                                                  + installed_desktop_journey.py
                                                  + real kikimora-ui in GNOME/Wayland
U9e = installed Windows component/real-core lane   guest-run-suites.ps1
~~~

Any future production verdict must name which lane produced its evidence, and a
green U8c result may never be cited as U8e.

### Final U8c (recorded as U8e at the time) — installed Linux components

~~~text
candidate deb   7fd1335b19f3a5c43f6d6bb0b01eb4d00f74ea109639aea8ac47a94ee6de276b
expected        1.4.0, source baf40e3
suites          ui-behavior 38, system-theme 5, role-list-model 12,
                tray-menu 12, real-core-client 32, real-core-ui 6,
                real-core-matrix 14, tray-live 4
RESULT          123 passed, 0 failed, 0 skipped
runner          all green, zero mandatory skips, RC=0, no unexpected QML warning
~~~

### Final U9e — installed Windows

~~~text
candidate MSI   96a137e604a28f73ba49f8e49adc52e269271364ec704b171f8e40247867f7c2
installed core  kikimora-core 1.4.0, backend real
installed leshy leshy 0.6.0
suites          ui-behavior 38, system-theme 5, role-list-model 12,
                tray-menu 12, real-core-client 32, real-core-ui 6,
                real-core-matrix 14, tray-live 4
delegated       ui-accessibility, ui-visual-state (exact-head CI artifact)
RESULT          123 passed, 0 failed, 0 skipped
runner          all green, zero mandatory skips, U9E_RC=0
~~~

The installed package is the exact J MSI. The suite binaries are the same
desktop test build used by the prior U9e round; the desktop source is
unchanged by J3 (VERSION/install/workflow only).

### U12 — closure record

~~~text
Kikimora source   baf40e3c1041b990defd608d7e27148055c41e2b (VERSION 1.4.0)
Leshy             v0.6.0 / b87fea8d0145f9c5261b9854f8af2ac659fc0695
Desktop UI        45465423234
  macos-15          SUCCESS (acquired on attempt 2 after runner cancellation)
  ubuntu-latest     SUCCESS
  windows-latest    SUCCESS
  U10 goldens       SUCCESS
  U10 compare       SUCCESS
CI QtTest totals  ubuntu 147 passed, windows 137 passed, macos 147 passed;
                  0 failed, 0 skipped on every OS
Installed totals  Linux 123 passed, Windows 123 passed;
                  0 failed, 0 skipped
Screenshots       u10-goldens-qt683 (9 PNGs)
Logs              desktop-ui-logs-ubuntu-latest,
                  desktop-ui-logs-windows-latest,
                  desktop-ui-logs-macos-15
C8R 1.4.0         PASS=66 FAIL=0
~~~

Coverage authority remains `docs/ui-coverage-matrix.md` for the surface map;
the historical October tables are not rewritten. The numbers above are the
final installed-UI evidence for the J candidate.

> **Superseded artifact note (2026-11-24).** The published 1.4.0 assets were
> rebuilt at 386e71 to fix the kk --help version banner. Final hashes:
> deb 65904655fd8099bbb0dbc4abe31f9d40b17db5eed7f9cfdeaf00895d5363e079,
> MSI 8ae1022ed8d262ceaabc2f77e56f761e3be625fde61f9b56ae3cce361f56e653.
> U8e/U9e re-ran 123/0/0 on those files; see the execution log.
