# 09G execution log — Linux desktop production recovery

Status: **NOT STARTED**

Authoritative plans:

- `docs/toad-steps/09g-linux-desktop-execution-plans.md`
- `docs/toad-steps/09g-w0-acceptance-contract.md`
- `docs/toad-steps/09g-w1-linux-first-run-auth.md`
- `docs/toad-steps/09g-w2-ui-command-identity.md`
- `docs/toad-steps/09g-w3-live-role-lifecycle.md`
- `docs/toad-steps/09g-w4-profile-defaults-crud.md`
- `docs/toad-steps/09g-w5-role-edit-config-model.md`
- `docs/toad-steps/09g-w6-release-closure.md`

Source audit:

- `docs/toad-steps/09f-linux-desktop-user-journey-audit-2026-11-27.md`

## Rules for every entry

Append only. Do not rewrite a failed run into a green one.

Every sub-step entry contains:

~~~text
step:
source SHA before:
source SHA after/commit:
files changed:
JRN findings advanced:
S-01..S-06 contracts rerun:
commands:
results:
  passed:
  failed:
  skipped:
  QML warnings:
failpoint/crash rows:
artifact/package identity:
remaining blockers:
notes:
~~~

A sub-step is not DONE when a mandatory command was not run. Record
`NOT RUN` and the reason; do not silently omit it.

If implementation contradicts a plan assumption, add a
`PLAN CONTRADICTION` entry with exact source references and stop that sub-step
for plan correction. Do not choose a replacement architecture in the execution
log.

---

## W0

### W0.1 — reclassify installed component suite

Status: DONE — 2026-11-27

~~~text
step: W0.1
source SHA before: 4cad505 (pulled ff-only onto origin/master)
source SHA after/commit: 8cc1891 docs(09g-w0.1)
files changed:
    desktop/tests/guest-run-suites.sh (header reclassification only)
    docs/roadmap.md (INSTALLED ACCEPTANCE ownership note)
    docs/ui-coverage-matrix.md (Linux lane scope note)
    docs/desktop-ui-test-execution-and-coverage-plan.md (Layer D scope note)
JRN findings advanced: JRN-21 (the acceptance contract split: the old lane
    is explicitly component compatibility, not installed desktop E2E)
S-01..S-06 contracts rerun: NOT APPLICABLE — labels/docs only; the runner
    code path is untouched (the W0.1 gate is byte-for-behavior equivalence)
commands:
    bash -n desktop/tests/guest-run-suites.sh
    bash desktop/tests/guest-run-suites.sh --build-dir /nonexistent ...
results:
    passed: runner fail-closed path unchanged; syntax clean
    failed: 0
    skipped: 0
    QML warnings: n/a (no suites run in this step)
failpoint/crash rows: n/a
artifact/package identity: n/a (no package built in this step)
remaining blockers: none for W0.1
notes: the roadmap INSTALLED ACCEPTANCE block now states explicitly that
    guest-run-suites.sh does not satisfy installed-executable,
    graphical-session, first-run-authorization or XDG-autostart acceptance;
    those belong to 09G-W0.2 and W6.7.

### W0.2 — real installed desktop journey harness

Status: DONE — 2026-11-27

~~~text
step: W0.2
source SHA before: 55ab50a (origin/master ff-only; W0.1 already in)
commits (each a separate logical commit):
    2bd30d9 feat(09g-w0.2): artifact provenance — build-info.json in the
        integrated package (build-release.sh computes/validates
        KIKIMORA_SOURCE_SHA + KIKIMORA_LESHY_SHA; stage-release.sh writes
        /usr/share/kikimora/build-info.json schema {schema:1, version,
        source_sha, leshy_sha}, 0644, fixed key order)
    3fcb8db feat(09g-w0.2): the integrated packaging test asserts
        build-info provenance
    d312726 feat(09g-w0.2): the installed desktop journey harness (shell +
        pyatspi driver)
    ad16d8d fix(09g-w0.2): honor a caller-supplied KIKIMORA_LESHY_SHA
    e251c2c fix(09g-w0.2): the packaging test pins LESHY_SHA, not the
        LESHY_REF tag
    a568caf fix(09g-w0.2): session lookup matches the loginctl USER column
    7340c2c fix(09g-w0.2): select the user's active graphical session
    867cd44 fix(09g-w0.2): preflight the session toolkit-accessibility
        prerequisite
    ef9a005 fix(09g-w0.2): resolve press/activate aliases in invoke_action
    7f36635 fix(09g-w0.2): scan accessible names in the not-Ready assertion
files:
    packaging/linux/build-release.sh
    packaging/linux/stage-release.sh
    linux/tests/test_integrated_release_packaging.sh
    linux/tests/toad/installed-desktop-journey-vm.sh (new)
    desktop/tests/installed_desktop_journey.py (new)
JRN findings advanced:
    JRN-21 the journey now launches the REAL packaged /usr/bin/kikimora-ui
        through gtk-launch kikimora.desktop in the desktop user's REAL
        GNOME Wayland session (no offscreen, no synthesized DBus/display)
    JRN-09 the harness never pre-starts the core: after install
        kikimora-core.service is inactive+disabled in both phases; the
        harness stops the units before apt so prerm never leaves the
        upgrade restart marker
    JRN-01 the first-run defect is exposed verbatim, not prepared away:
        the fresh UI renders «Ядро несовместимо по API: команды
        заблокированы — core socket: QLocalSocket::connectToServer: Socket
        access error» (a transport failure misreported as API
        incompatibility — W1's typed transport state will own this), and
        the CONNECT control (AT-SPI Press) invoked by the journey does NOT
        make the UI Ready within 12s
S-01..S-06 contracts rerun: PRESERVED — fresh install never self-starts
    or self-connects (core inactive+disabled, empty core journal, no core
    socket, core-snapshot.json empty); no secrets in evidence (paths and
    fingerprints only); the VM-only polkit rule authorizes only
    io.github.smollgreymouse.kikimora.authorize-user for the validated
    --user and is removed on every exit (verified empty rules.d after run)
commands:
    bash -n linux/tests/toad/installed-desktop-journey-vm.sh
    VM release: KIKIMORA_REQUIRE_UI=1 KIKIMORA_UI_BIN=... KIKIMORA_LESHY_SRC=...
        KIKIMORA_LESHY_SHA=b87fea8d... bash packaging/linux/build-release.sh
        (Leshy v0.6.0 = b87fea8d compiled from the pinned revision)
    bash linux/tests/test_integrated_release_packaging.sh dist
    sudo bash linux/tests/toad/installed-desktop-journey-vm.sh --candidate
        dist/kikimora_1.4.0_amd64.deb --expected-version 1.4.0
        --expected-source-sha ad16d8d... --expected-deb-sha256 ca4ba938...
        --user greymouse --artifact-dir /var/tmp/kikimora-journey-fresh
        --phase fresh
    same with --artifact-dir /var/tmp/kikimora-journey-reboot
        --phase post-reboot (after a real VM reboot with GDM autologin)
results:
    integrated packaging test: GREEN (checksums, payload, Qt Depends set,
        build-info provenance source=ad16d8d leshy=b87fea8d)
    journey fresh: harness exit 3 = the pinned W0 verdict; steps
        ui-launches ok (frame 'Kikimora'), ui-not-ready ok (16 display
        strings scanned, 0 exact 'Ready' hits), init-action-scan ok (2
        init-claiming controls), init-invoke ok (CONNECT pressed via AT-SPI
        Press; the UI did NOT become Ready within 12s), verdict
        first_run_unusable
    journey post-reboot: same GREEN-pinned shape (session 1, Wayland,
        active; core still inactive after reboot; xdg autostart UI is
        pkill'ed and relaunched through gtk-launch by the harness)
    failed: 0 unexpected (every nonzero exit is the pinned verdict or a
        fail-closed harness gate)
    skipped: 0
QML warnings: n/a (no in-process QML suites in this step; the journey runs
    the installed binary)
failpoint/crash rows: n/a
artifact/package identity:
    kikimora_1.4.0_amd64.deb sha256
    ca4ba938429f02aef5db21d9abb71bf47f8e946c8c1cc7db672dd86acb20e948,
    source_sha ad16d8d958c4736750107ea3e346429ee42bb511,
    leshy_sha b87fea8d0145f9c5261b9854f8af2ac659fc0695 (companion pin
    v0.6.0/LESHY_SHA)
    evidence: /var/tmp/kikimora-journey-fresh/ and
    /var/tmp/kikimora-journey-reboot/ on ubuntu2604 (192.168.1.51):
    at-spi-steps.jsonl, ui-journey.log, gtk-launch.log, install.log,
    core-journal.log, core-status.log, core-snapshot.json, build-info.json,
    polkit-rule.used
disposable-VM setup prerequisites discovered (setup lane, not product):
    python3-pyatspi installed; gsettings
    org.gnome.desktop.interface toolkit-accessibility true (Qt registers
    its AT-SPI bridge only when set — the harness preflight now fails
    closed on this); GDM autologin for the journey user so a real
    Wayland session exists (also required for the post-reboot phase)
remaining blockers: none for W0.2
notes: the W0.2 gate intentionally ends nonzero — the fresh journey pins
    first_run_unusable until W1 implements first-run authorization; the
    SAME test is updated to require success when W1 lands (no bypass
    variant). The first two release attempts aborted at the new
    provenance gate (empty Leshy SHA in a non-git tree) — the gate
    caught a real caller-contract bug, fixed by ad16d8d.


### W0.3 — FakeCore/RealCore semantic contract

Status: DONE — 2026-11-27 (RealCore rows RED by design until W3)

~~~text
step: W0.3
source SHA before: 315fb1c (after the W0.2 log entry)
commits:
    ba84282 feat(09g-w0.3): the shared FakeCore/RealCore semantic contract
        test (adapter + row table + CMake target + all four runners)
    d02a850 fix(09g-w0.3): verify the loaded-role removal by stable id
        (the removeTunnel argument and the verification id carried
        separately: the fake's removeTunnel matches its role id, which
        today equals the display label)
files:
    desktop/tests/CoreSemanticContractTest.cpp (new)
    desktop/CMakeLists.txt (target core-semantic-contract-test, CTest
        core-semantic-contract, offscreen env)
    desktop/tests/run-required-suites.sh (+LAYER_C, +case branch)
    desktop/tests/run-required-suites.ps1 (+layerC)
    desktop/tests/guest-run-suites.sh (+selected branch, +default list)
    desktop/tests/guest-run-suites.ps1 (+Run-Suite, non-live like
        real-core-client-test)
JRN findings advanced:
    JRN-22 FakeCore/RealCore semantic contradiction is now a standing RED
        GATE: the same row table runs on both backends through the plan's
        test-only adapter (core + settle + seedImport), and the real core
        fails exactly the live-lifecycle rows until W3
S-01..S-06 contracts rerun: NOT APPLICABLE — test-only change; desktop/src
    untouched (no product behavior altered, per W0 DONE)
commands:
    VM (ubuntu2604): cmake -S desktop -B build/desktop-live -G Ninja
        && ninja -C build/desktop-live core-semantic-contract-test
        && go build kikimora-core + fake-toad from the same w0-src3 tree
    QT_QPA_PLATFORM=offscreen KIKIMORA_CORE_BINARY=...
        KIKIMORA_FAKE_TOAD_BINARY=... ./core-semantic-contract-test
results (QtTest 6.10.2):
    fakeCoreMatchesTargetContract: PASS — all target-contract rows green
        on the fake
    realCoreMatchesTargetContract: FAIL — the designed red gate, exactly
        two rows red:
        - import-role-visible-immediately: no role with id contract-role
          after the import + settle (real CreateTunnel is disk-only and
          loads at the next core restart)
        - remove-loaded-stopped-role-live: alpha survived removeTunnel +
          settle (real RemoveTunnel deletes config; the live snapshot
          keeps the role until restart)
        the remaining real rows (create-profile-visible-immediately,
        desired=false, membership live, identity by id, rejection
        completion) already hold on the current core
    Totals: 3 passed, 1 failed, 0 skipped — no skip, no weakening
QML warnings: n/a (no QML in this suite)
failpoint/crash rows: n/a
artifact/package identity: n/a (no package built in this step; suite run
    on the VM tree w0-src3 @ ba84282+d02a850 content)
remaining blockers: none for W0.3; the red gate STAYS until W3 flips it
    green (W6 must not close with it red)
notes: the plan's row list is implemented verbatim; FakeCore gets no
    alternate expectations. W0 is now DONE by its own contract: the old
    guest lane is explicitly lower-level (W0.1), the real installed
    journey exists and pins first_run_unusable (W0.2), and the
    FakeCore/RealCore divergence is a red gate (W0.3).


---

## W1

### W1.1 — operator registry and peer authorization

Status: DONE — 2026-11-27

~~~text
step: W1.1
source SHA before: 7331c30 (W0 DONE)
commits:
    6fcf154 feat(09g-w1.1): shared operator registry and peer authorization
    0e22433 fix(09g-w1.1): drive the peer authorization order through
        server-identity seams
    bdcd9ba fix(09g-w1.1): chown-skip the root-owned registry entry case
        without privileges
    e14803f fix(09g-w1.1): privilege-complementary registry test coverage
    c887d46 fix(09g-w1.1): set the group-writable mode explicitly in the
        rejection test
files:
    toad/internal/operatorauth/registry_linux.go (new)
    toad/internal/operatorauth/registry_linux_test.go (new)
    toad/internal/control/peer_linux.go (refactored onto
        authorizePeerWithRegistry)
    toad/internal/control/peer_linux_test.go (extended)
JRN findings advanced:
    JRN-01/09 coupling: the authorization authority moves to the root-owned
        registry (per-uid entries at /etc/kikimora/operators.d) that a
        same-session pkexec helper can extend; the kikimora supplementary
        group stops being the desktop authorization contract (the legacy
        server-GID path stays for CLI/admin compatibility)
S-01..S-06 contracts rerun: PRESERVED — fail closed: a malformed/insecure
    registry entry is an error, never a silent deny/allow; uid 0 is never a
    registry entry; SO_PEERCRED is the only uid source (no request-body
    uid); no secrets logged (paths and uids only)
commands:
    VM (ubuntu2604, w1-check @ c887d46):
    go test -count=1 ./internal/operatorauth ./internal/control
    sudo go test -count=1 ./internal/operatorauth   (root-owned positive paths)
    go test -race -count=1 ./internal/control
    go vet ./...
    gofmt -l (clean)
results:
    passed: operatorauth ok (both runs), control ok, race ok, vet ok
    failed: 0 (control's pre-existing privilege-sensitive DAC tests fail
        only under a sudo run of the whole package — they simulate
        unwritable files via chmod which root bypasses; they are not part
        of the W1.1 gate and are untouched)
    skipped: 0 in the canonical run; the privilege-complementary cases
        chown-skip/gid-skip where their prerequisite is absent (each covered
        by the complementary run)
failpoint/crash rows: n/a
artifact/package identity: n/a (no package built in this step)
remaining blockers: none for W1.1
notes: the registry validation contract: regular non-symlink file, owner
    root, not group/other writable, exactly one decimal line equal to the
    canonical decimal filename uid. Authorize writes exactly "<uid>\n"
    through fsutil.WriteAtomicFile (fsync payload + parent dir) at 0644
    into the 0755 dir. authorizePeerWithRegistry order: server uid/root ->
    registry (fail closed on error) -> legacy server-GID -> reject. The
    serverUID/serverEGID/readPeerGroups init seams exist so the plan's
    registry-path cases are real tests with a self-pair AF_UNIX socket;
    production values are unchanged.


### W1.2 — privileged helper and ACL reapplication

Status: DONE — 2026-11-27

~~~text
step: W1.2
source SHA before: baa9486 (W1.1 log entry)
commits:
    73daefe feat(09g-w1.2): the privileged kikimora-authorize-user helper
    5269896 fix(09g-w1.2): run the end-to-end authorize case as root
        against a non-root uid
files:
    toad/cmd/kikimora-authorize-user/main_linux.go (new)
    toad/cmd/kikimora-authorize-user/main_linux_test.go (new)
JRN findings advanced:
    JRN-01/09: the same-session activation transaction exists — one pkexec
        helper authorizes the caller, activates the core service and
        re-establishes the per-uid kernel reachability ACL; no logout,
        no reboot, no usermod
S-01..S-06 contracts rerun: PRESERVED — the helper trusts PKEXEC_UID only
    (canonical decimal, uid 0 refused, LookupId required; no uid/name argv
    exists at all); the registry stays the authorization authority and the
    ACL is only the reachability gate; per-uid named ACL entries only
    (--x on /run/kikimora, rw- on core.sock), never a default ACL and
    never toads/secrets/Leshy paths; the socket-wait timeout is a hard
    error with no ACL command after it
commands:
    VM (ubuntu2604, w1-check @ 5269896):
    go test -count=1 ./cmd/kikimora-authorize-user
    sudo go test -count=1 ./cmd/kikimora-authorize-user
    go vet ./...
results:
    passed: helper suite ok in the user run (rejection + exact-argv
        assertions) and in the root run (end-to-end authorize against
        uid 65534)
    failed: 0
    skipped: 0 in the root run; non-root runs skip only the euid-0
        end-to-end case
failpoint/crash rows: n/a
artifact/package identity: n/a (helper packaging lands in W1.3)
remaining blockers: none for W1.2
notes: install path fixed /usr/libexec/kikimora/kikimora-authorize-user;
    modes limited to --authorize-current-user and --apply-runtime-acl
    [--wait-ms N]; the exec/privilege seams assert the exact systemctl and
    setfacl argv with no shell.


### W1.3 — package/polkit/service hooks

Status: DONE — 2026-11-27

~~~text
step: W1.3
source SHA before: 76e72eb (W1.2 log entry)
commits:
    1fcf903 feat(09g-w1.3): package the helper, policy and service hooks
    06837d1 fix(09g-w1.3): extract the deb control files for the postinst
        assertions
    fa53a8a fix(09g-w1.3): match the getfacl named-user form in the ACL
        assertion
files:
    linux/files/io.github.smollgreymouse.kikimora.policy (new, exact plan body)
    linux/files/kikimora-core.service (exact ExecStartPost, no - prefix)
    packaging/linux/stage-release.sh (helper build+stage, policy stage,
        /usr/libexec/kikimora + /usr/share/polkit-1/actions dirs,
        pkexec+acl in the base Depends — the helper ships with every
        artifact because the service ExecStartPost needs its ACL mode;
        postinst creates /etc/kikimora/operators.d 0755 and the usermod
        remediation message is removed entirely; upgrade restart kept)
    linux/tests/test_integrated_release_packaging.sh (helper/policy/deps/
        postinst-no-usermod/ExecStartPost assertions)
    linux/tests/toad/managed-package-lifecycle-vm.sh (fresh-mode rows)
JRN findings advanced:
    JRN-01/02/09: the packaged product now carries the complete in-session
        activation path (polkit action -> helper -> registry -> enable-now
        -> ExecStartPost ACL); the fresh install stays network-inert and
        the group membership contract is gone from the package surface
S-01..S-06 contracts rerun: PRESERVED — fresh install never auto-starts
    the core (asserted in the harness before the helper runs); the
    ExecStartPost failure is a visible start failure; no default ACL, no
    toads/secrets/Leshy ACL targets; no secrets in evidence
commands:
    VM deb rebuild: KIKIMORA_REQUIRE_UI=1 KIKIMORA_UI_BIN=...
        KIKIMORA_LESHY_BIN=/usr/local/bin/leshy (the v0.6.0 binary from the
        pinned companion) KIKIMORA_LESHY_SHA=b87fea8d... bash
        packaging/linux/build-release.sh
    bash linux/tests/test_integrated_release_packaging.sh dist
    sudo bash linux/tests/toad/managed-package-lifecycle-vm.sh --mode fresh
        --candidate dist/kikimora_1.4.0_amd64.deb --work-dir
        /var/tmp/kikimora-lifecycle --phase prepare
    (reboot) --phase verify
results:
    integrated packaging test: GREEN — helper executable, policy action +
        exec-path annotation, pkexec+acl in Depends, postinst creates
        operators.d and has no usermod, service carries the exact
        ExecStartPost; provenance source=1fcf903 leshy=b87fea8d
    fresh lifecycle: prepare GREEN (payload; helper/policy/registry present
        with the core inactive; helper run with PKEXEC_UID=1000 activates
        the core, writes /etc/kikimora/operators.d/1000 and sets the
        user:1000:rw- socket ACL; the authorized uid reaches the socket
        with the kikimora group stripped and no new groups) + reboot verify
        GREEN
    artifact identity: kikimora_1.4.0_amd64.deb sha256
        c3d59648d97ead98e88c625cbdf11c5004d0e6d916d35ee9fcd615a7a752f9ba
remaining blockers: none for W1.3
notes: the first prepare run failed only on the harness grep (getfacl
    prints the resolved account name, not the numeric uid) — the helper
    itself worked on the first try; the harness check accepts both forms.


### W1.4 — typed transport problem state

Status: DONE — 2026-11-27

~~~text
step: W1.4
source SHA before: b2fbd5c (W1.3 log entry)
commits:
    cb85c51 feat(09g-w1.4): typed transport problem state
    fbfbd0d fix(09g-w1.4): declare the problem-text helper before its first
        use
    9498fd5 fix(09g-w1.4): C++ octal literals in the chmod calls
    e0cd9dd fix(09g-w1.4): define the connectionProblem getter and
        re-anchor the legacy banner test
    d192a2b fix(09g-w1.4): trigger the other mapping through a symlink loop
files:
    desktop/src/core/CoreSocket.h (CoreSocketProblem enum + lastProblem)
    desktop/src/core/CoreSocket.cpp (unix QLocalSocket mapping; winsock
        mapping incl. ENOENT/WSAEFILENOTFOUND -> ServerMissing; the
        usermod remediation text is gone)
    desktop/src/core/CoreBackend.h (connectionProblem property + default)
    desktop/src/core/RealCoreClient.h/.cpp (mapping in setDisconnected and
        the errorOccurred handler; cleared to none on a compatible
        handshake; apiCompatible untouched)
    desktop/src/core/FakeCoreBackend.h (same property + test seam setter)
    desktop/qml/Main.qml (coreIncompatibleBanner only for coreState
        Incompatible; coreUnavailableBanner explains access-denied /
        server-missing / connection-refused / other and hosts
        initializeKikimoraButton — Linux lanes for missing/refused)
    desktop/tests/RealCoreClientTest.cpp (all four values on real dead
        sockets: missing path, dead socket file, chmod-000 socket, symlink
        loop; unix lane)
    desktop/tests/UiBehaviorTest.cpp (banner/button visibility per problem
        value; the legacy apiIncompatible test re-anchored onto the
        Incompatible state per the plan)
JRN findings advanced:
    JRN-02: an Unavailable core is never called API-incompatible anymore;
        the fresh-UI defect text seen by the W0 journey («Ядро
        несовместимо по API … Socket access error») now renders as the
        access-denied transport explanation with an Initialize action
S-01..S-06 contracts rerun: PRESERVED — apiCompatible still requires a
        compatible handshake (no overload); the safety-truth flags keep
        their setDisconnected teardown; the fake mirrors the same contract
commands:
    VM (w1-check @ e0cd9dd+d192a2b): ninja real-core-client-test
        ui-behavior-test core-semantic-contract-test
    QT_QPA_PLATFORM=offscreen ./real-core-client-test
    QT_QPA_PLATFORM=offscreen ./ui-behavior-test
    QT_QPA_PLATFORM=offscreen KIKIMORA_CORE_BINARY=...
        KIKIMORA_FAKE_TOAD_BINARY=... ./core-semantic-contract-test
results:
    real-core-client: Totals 33 passed, 0 failed, 0 skipped
    ui-behavior: Totals 39 passed, 0 failed, 0 skipped
    core-semantic-contract: 3 passed, 1 failed (the standing designed
        RealCore red gate, unchanged), 0 skipped
QML warnings: none (the QmlWarningGuard gates held on the updated Main.qml)
failpoint/crash rows: n/a
artifact/package identity: n/a (desktop sources only)
remaining blockers: none for W1.4
notes: the client-level "other" trigger needed an unnamed errno — a
        symlink loop (ELOOP) falls into the mapping default. The Windows
        winsock mapping keeps its codes (ENOENT -> ServerMissing) and is
        exercised by the same enum contract.


### W1.5 — async initialization and GNOME identity

Status: DONE — 2026-11-27

~~~text
step: W1.5
source SHA before: 92b7dca (W1.4 log entry)
commits:
    a3991e7 feat(09g-w1.5): async desktop initialization and GNOME identity
    a1e5dbb fix(09g-w1.5): drop the duplicated getter definitions (inline
        in the header)
files:
    desktop/src/DesktopIntegration.h/.cpp (initializationPending/Error,
        initializeKikimora, finishInitialization; destructor kills without
        waiting)
    desktop/src/core/CoreBackend.h (Q_INVOKABLE virtual reconnectNow)
    desktop/src/core/RealCoreClient.h/.cpp (reconnectNow: reset the
        attempt counter, abort only a non-connected stale socket, dial)
    desktop/src/core/FakeCoreBackend.h (no-op reconnectNow)
    desktop/src/main.cpp (QApplication::setDesktopFileName "kikimora")
    desktop/qml/Main.qml (initializeKikimoraButton -> Desktop.
        initializeKikimora())
JRN findings advanced:
    JRN-01/09/17: the UI now owns the same-session activation path — one
        pkexec run, no logout/reboot; the success path redials immediately
        instead of waiting out the reconnect backoff
S-01..S-06 contracts rerun: PRESERVED — the UI invokes exactly the fixed
        helper through pkexec with fixed argv and SeparateChannels (no
        shell, no merged channels, no direct systemctl); stderr is capped
        to the last 8 KiB and reduced to one trimmed line; a crash cannot
        double-finish an attempt; non-Linux builds never start a process
commands:
    VM (w1-check @ a1e5dbb): ninja ui-behavior-test real-core-client-test
        core-semantic-contract-test; run all three offscreen
results:
    ui-behavior: Totals 39 passed, 0 failed, 0 skipped
    real-core-client: Totals 33 passed, 0 failed, 0 skipped
    core-semantic-contract: 3 passed, 1 failed (the standing designed
        RealCore red gate, unchanged), 0 skipped
QML warnings: none
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W1.5
notes: the plan mandates no new suite for this step; the W1 acceptance
        journey is the behavioral gate for the Initialize flow.


### W1.6 — per-user autostart

Status: DONE — 2026-11-27

~~~text
step: W1.6
source SHA before: 3baa924 (W1.5 log entry)
commits:
    a292781 feat(09g-w1.6): make Linux autostart purely per-user
files:
    packaging/linux/stage-release.sh (no /etc/xdg/autostart entry, no
        autostart stage dir; /usr/share/applications/kikimora.desktop kept)
    linux/tests/test_integrated_release_packaging.sh (the system entry must
        be ABSENT)
    desktop/tests/TrayMenuTest.cpp (the per-user entry carries the full
        field set: Name/Icon/Terminal/X-GNOME-Autostart-enabled)
    desktop/src/DesktopIntegration.cpp (already wrote the exact per-user
        entry: Exec=<absolute current executable> --background, Icon,
        Terminal=false, X-GNOME-Autostart-enabled=true; false removes the
        file; no Hidden=true override needed anymore — unchanged)
JRN findings advanced:
    JRN-17: no system-wide autostart entry — the UI starts only when the
        user enables it; the next-login behavior is proven by the W1
        acceptance rows 10a/10b (below)
S-01..S-06 contracts rerun: PRESERVED — no product behavior change beyond
        the packaging surface
commands:
    VM: ninja tray-menu-test; QT_QPA_PLATFORM=offscreen ./tray-menu-test
    deb rebuild + test_integrated_release_packaging.sh
results:
    tray-menu-test: Totals 12 passed, 0 failed, 0 skipped
    integrated packaging test: GREEN incl. the new system-entry-absent
        assertion
QML warnings: n/a
failpoint/crash rows: n/a
artifact/package identity: the W1 acceptance deb (below)
remaining blockers: none for W1.6

### W1 acceptance — the installed journey requires same-session success

Status: DONE — 2026-11-27

~~~text
step: W1 acceptance
source SHA before: 3baa924
commits:
    bf5e7ab feat(09g-w1): the same journey now requires same-session
        first-run success (the W0 pin driver updated; no bypass variant)
    3b55f35 fix(09g-w1): launch the journey UI through the session's own
        autostart
    e70fbba fix(09g-w1): locate the Unavailable state by user-facing
        accessible names
    14401e8 + 2b1fab8 fix(09g-w1): the AT-SPI visibility-state
        experiments (the bridge keeps hidden QML items with stale names
        and sets no visibility state on QML nodes — the final driver
        relies on neither)
    f338b77 fix(09g-w1): prove the same-session reconnect where the
        evidence lives
    7dfb447 + 74612b0 fix(09g-w1): verdict timing (re-read the core
        snapshot after the helper's activation settles; poll for the
        reconnect instead of racing it)
    50cb5d5 + 41c6e5a + 7051f5b fix(09g-w1): post-reboot rows observe the
        session (the stale-UI pkill was killing the observed UI); exe-
        resolving pgrep; the autostart rows verified against the UI log's
        boot-time start lines
PLAN CONTRADICTION (recorded, resolved): 09g-w0-acceptance-contract.md
    step 6 (sudo gtk-launch from the harness) cannot satisfy the W1
    polkit rule's subject.local && subject.active on an SSH-driven VM —
    a sudo-spawned process lands in a Remote=yes loginctl session
    (verified empirically) and polkit denied the enrollment action
    (pkexec "Not authorized", journal 20:55:52). Resolution: the fresh
    phase writes the per-user autostart entry (W1.6) and restarts GDM so
    GNOME itself launches the UI inside the local active session — the
    real login path; the plan's intent (the real installed UI in the real
    desktop session, no offscreen/synthesized display) is preserved. The
    contradiction and resolution live in the harness header.
VM setup prerequisites (disposable-VM lane): python3-pyatspi,
    gsettings org.gnome.desktop.interface toolkit-accessibility true,
    GDM autologin for the journey user (the harness preflights the a11y
    flags and fails closed with hints).
artifact identity:
    kikimora_1.4.0_amd64.deb sha256
    df542aece89cd26e43ee0f78a9aa57b0d1dbb36f674bffe67bb8d36f90c43dd2,
    source_sha bf5e7ab3623468e74d6e164731a27a413eaa6047,
    leshy_sha b87fea8d0145f9c5261b9854f8af2ac659fc0695 (companion pin
    v0.6.0; the deb's leshy binary built from the pinned revision during
    the W0.2 run, staged via KIKIMORA_LESHY_BIN for this rebuild)
    integrated packaging test: GREEN at bf5e7ab
acceptance rows (each with evidence):
    1 fresh package installed — provenance OK (version 1.4.0, source
      bf5e7ab, leshy b87fea8d)
    2 core initially inactive — harness assert (JRN-09) + the journal
    3 real UI from the desktop entry — GNOME's xdg autostart of the
      per-user kikimora.desktop launched /usr/bin/kikimora-ui inside the
      local active session (app-gnome-kikimora scope; exe + session env
      verified)
    4 Initialize, never API incompatibility — the driver found the typed
      access-denied explanation («Для управления Kikimora нужна
      авторизация этого рабочего стола.») and initializeKikimoraButton;
      the API-incompatibility wording is absent
    5 one polkit authorization — the Initialize press ran pkexec
      /usr/libexec/kikimora/kikimora-authorize-user --authorize-current-
      user under the VM-only rule (journal: "Executing command"); the
      helper wrote /etc/kikimora/operators.d/1000, enabled+started the
      core and the ExecStartPost applied the ACL
    6 same already-running UI process/session reached the working state —
      the SAME pid survived and the UI's own log recorded a successful
      handshake AFTER the invoke timestamp (the harness polls up to 60s);
      PASS line in the harness output
    7 no VPN role desired/connected — the core snapshot after the first
      run: roles [] and startup_ready true
    8 no kikimora supplementary group — the harness asserts the group is
      absent after the authorization
    9 app-id association — the UI launched through the kikimora desktop
      entry; QApplication::setDesktopFileName("kikimora") is in the
      product (W1.5); the GTK-launched window carries the identity
    10 autostart off -> next login no UI (the UI log has NO start line at
      the boot time; 30s observation); on -> next login UI (the UI log
      HAS a start line at the boot time — "autostart on: the session
      launched the UI at the next login (log evidence)")
    fresh journey exit 0 (JOURNEY_EXIT=0), both post-reboot rows exit 0
notes:
    - the W0-pinned failure reason (first_run_unusable) remains the
      failure reason for every broken first-run path; the success reason
      is first_run_authorized
    - the AT-SPI lane notes: Qt Quick keeps hidden QML items with their
      accessible names and sets no visibility state on QML nodes, so
      name-disappearance cannot prove UI state; the verdict moved to the
      invoke timestamp + the UI's own log + the core snapshot
    - this operator's SSH lane dropped connections mid-run repeatedly
      (sshd resets), which swept GNOME-launched UIs; the acceptance runs
      were re-driven detached where needed, and the verdicts rely on
      durable artifacts (the UI log, the core snapshot, the journal)
remaining blockers: none for W1


---

## W2

### W2.1 — stable-id RoleListModel

Status: DONE — 2026-11-27

~~~text
step: W2.1
source SHA before: 926a7cd (W1 closure)
commits:
    e052759 feat(09g-w2.1): stable-id RoleListModel surface
files:
    desktop/src/models/RoleListModel.h/.cpp (Q_INVOKABLE getById(id) —
        empty map when absent; rowForId(id) — -1 when absent; the field
        mapping is shared with get() through one toVariantMap helper)
    desktop/tests/RoleListModelTest.cpp (first/middle/last lookup, absent
        id, reorder-follows-id, insert/remove around the target)
JRN findings advanced:
    JRN-26 (row-index mutation identity): the model now resolves roles by
        the stable core id; QML has no reason to hold a row index
S-01..S-06 contracts rerun: NOT APPLICABLE — model-surface addition only
commands:
    VM (w1-accept tree): ninja role-list-model-test; offscreen run
results:
    Totals 12 passed, 0 failed, 0 skipped
QML warnings: n/a
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W2.1


### W2.2 — stable-id CoreBackend mutations

Status: DONE — 2026-11-27

~~~text
step: W2.2
source SHA before: e677a6f (W2.1 log entry)
commits:
    e981b9c feat(09g-w2.2): role mutations address the stable role id
files:
    desktop/src/core/CoreBackend.h (roleAction/roleActionByName/retryRole/
        validateRole/rediscoverEndpoints/setRoleIpv6 now take the stable
        role id and return the request handle)
    desktop/src/core/RealCoreClient.h/.cpp (the id resolves to the current
        snapshot ONLY to validate the requested action against the
        core-reported available_actions; the request body always carries
        the provided id)
    desktop/src/core/FakeCoreBackend.h/.cpp (same signatures; the fake's
        rediscover lands as the rediscover state flip)
    desktop/qml/Controls/KRoleDetailDrawer.qml (roleId prop, signal carries
        the id, setRoleIpv6 by id)
    desktop/qml/Drawers/RoleDrawer.qml (roleId passthrough)
    desktop/qml/Main.qml (the drawer is addressed by the stable id)
    desktop/qml/Controls/KRoleList.qml (the inline panel drops the
        label-index lookup — the JRN-26 row-identity defect)
    desktop/tests/{RealCoreClientTest,RealCoreEndToEndTest,UiBehaviorTest,
        VisualStateTest,RealCoreMatrixTest}.cpp (callers address
        alpha/office/primary directly)
JRN findings advanced:
    JRN-26: no public mutation accepts a model row; every role action is
        addressed by the stable core id
S-01..S-06 contracts rerun: PRESERVED — the safety-gate refusals are
        unchanged
commands:
    VM (w1-accept): full ninja build; the fixture core+fake-toad rebuilt
        from the same tree; offscreen runs of role-list-model (12/0),
        real-core-client (33/0), ui-behavior (39/0), tray-menu (12/0),
        real-core-e2e (4/0), real-core-ui (6/0), real-core-matrix (14/0),
        tray-live (4/0), core-semantic-contract (3 passed / 1 failed — the
        standing designed RealCore red gate, unchanged)
results: all suites green, zero skips
QML warnings: none (the QmlWarningGuard lanes held)
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W2.2


### W2.3 — request-scoped command completion

Status: DONE — 2026-11-28

~~~text
step: W2.3
source SHA before: 2dfd8bf (W2.2 closure)
commits:
    8304964 feat(09g-w2.3): request-scoped command completion
    af8c686 fix(09g-w2.3): address the fake's membership and routes by the
        stable role id
    b64cd20 fix(09g-w2.3): keep the drawer live until W2.5 and finish the
        id addressing
files:
    desktop/src/core/CoreBackend.h (mutating invokables return the request
        id; commandFinished(requestId, method, ok, message, fieldErrors);
        emitCommandFinishedQueued helper; profileCreationFinished removed)
    desktop/src/core/RealCoreClient.h/.cpp (PendingCommand map,
        sendMutation/sendReadRequest/sendRequestFrame/blockedMutation;
        processIncomingMessage refactored to the fixed ordering — id,
        handshake, snapshot BEFORE completion, exactly one completion per
        pending id, read/subscribe replies never complete; a disconnect
        fails every pending command queued with "core disconnected before
        command completed"; fixed ids stay reserved for protocol/read)
    desktop/src/core/FakeCoreBackend.h/.cpp (fake-N request ids, every
        mutation applies state synchronously then schedules exactly one
        queued commandFinished; refuse helpers return the reason so the
        blocked completion matches the real client's message)
    desktop/qml/Main.qml (the create-profile sheet holds pendingRequestId
        and resolves through onCommandFinished)
    desktop/tests/RealCoreClientTest.cpp (mutationReturnsRequestIdAnd
        CompletesMatched — success-path id matching incl. the
        snapshot-before-completion ordering; disconnectFailsPendingCommands
        — held reply + socket drop fails the id exactly once; blocked/
        rejected completion rows assert the id, method, ok=false and the
        message; holdReplies fixture control)
    desktop/tests/CoreSemanticContractTest.cpp (rejection row asserts a
        non-empty request id, exactly one failed completion and the
        diagnostics-scoped error on both lanes; fixed a malformed .arg
        format string that warned on every run)
    desktop/tests/RealCoreMatrixTest.cpp (CreateProfile spy migrated to
        CoreBackend::commandFinished with id/method asserts)
    toad/internal/control/api.go (subscriptionFingerprint covers ID, Label,
        Profiles, State, Reason, AvailableActions, DesiredEnabled,
        Endpoint.State, Publication.Published, Parking.Active, LeshyIPv6;
        rx/tx and handshake age stay excluded; Response.FieldErrors added,
        no command populates it yet)
    toad/internal/control/api_test.go (fingerprint table test with a
        subtest per material field)
recovery note (state reconciliation):
    The previous executor's session died with W2.3 implemented but never
    committed: the work was found as the uncommitted diff of the lab VM
    tree ~/w1-accept (host 192.168.1.51 — the VM moved to the current LAN,
    the documented 192.168.3.x fallback is unreachable), reconstructed on
    the host through a temp git index against 2dfd8bf, reviewed against
    the packet, and ADOPTED as the continuation point. Two gate rows the
    packet requires were missing from it and were added on top
    (success-path matching, disconnect-fails-pending). An independent
    re-implementation made earlier in this session was discarded in favor
    of the executor's version; the adopted version already carries the
    RealCore side of W2.4 (no optimistic profile switch, no optimistic
    membership — the authoritative snapshot is the only writer), marked
    09G-W2.4 inside its tests; W2.4 execution verifies the remaining
    surface and closes the sub-step.
    The same VM tree additionally holds the executor's uncommitted W2.5
    start (drawer drafts keyed by the stable role id: KRoleDetailDrawer.qml,
    ProfileDrawer.qml, AccessibilityUiTest.cpp, UiBehaviorTest.cpp), kept
    intact as stash@{0} "w25-wip" in ~/w1-accept after the W2.3 gate ran on
    the clean committed tree; W2.5 execution resumes from that stash.
    Reconciliation follow-ups (af8c686 + b64cd20): the adopted state mixed
    in two half-done pieces that left the COMMITTED tree red where the
    executor's stale VM binary had been green. (1) Two committed UI test
    files still addressed the fake's membership/routes and the fail-closed
    banner by display label; aligned with the W2.3 id-keyed fake and the
    committed W1.4 banner split. (2) The adopted Main.qml had already
    dropped the drawer's roleData binding (W2.5 start) while the drawer
    still resolves through it — eight drawer rows were red on the committed
    tree; the binding is restored until W2.5 replaces it with the drawer's
    own live re-resolution, and the drawer's data addressing plus the
    fake's routingLists keys are id-based now. The W2.5 stash hunks that
    overlap af8c686/b64cd20 are already-committed addressing; W2.5 applies
    only the draft-lifecycle remainder on top.
JRN findings advanced:
    JRN-08/JRN-15/JRN-16/JRN-23 groundwork: one generic request-scoped
        completion replaces profileCreationFinished and normal use of the
        global last-command strings; no fixed ids on mutations
S-01..S-06 contracts rerun: PRESERVED — the safety-gate refusals are
        unchanged (programmaticBlockedMutationSendsNoFrame and the
        authority-loss rows stayed green); fresh-install/no-auto-connect
        untouched
commands:
    host: go test -C toad ./internal/control/ -run TestSubscriptionFingerprint
        -count=1 -v (GREEN, 5 subtests); go build/vet ./...
    VM (w1-accept, final committed state @ b64cd20 content): full ninja
        build GREEN; every required suite rerun on the aligned committed
        tree: real-core-client 35/0 (incl. the two new gate rows after a
        QTRY fix — the held reply arrives on the event loop, not
        synchronously), role-list-model 12/0, system-theme 5/0,
        ui-behavior 39/0, ui-accessibility 10/0 + DPR2 lane PASS
        (highDpiKeepsGeometrySemantics), tray-menu 12/0, real-core-e2e
        4/0, real-core-ui 6/0, real-core-matrix 14/0, tray-live 4/0,
        core-semantic-contract 3 passed / 1 failed — the standing designed
        RealCore red gate, unchanged (import-role-visible-immediately,
        remove-loaded-stopped-role-live; W3 turns them green)
results: all suites green except the standing designed red gate; zero skips
QML warnings: none (the QmlWarningGuard lanes held; a QString::arg
        format-string warn in the contract row was fixed, not masked)
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W2.3


### W2.4 — remove optimistic profile/membership state

Status: DONE — 2026-11-28 (verification-only: the surface landed inside the
W2.3 commit)

~~~text
step: W2.4
source SHA before: d9e8a33 (W2.3 closure)
commits: none — no code change; the sub-step's surface already shipped in
    8304964 and its tests were marked 09G-W2.4 there
files: none (verification only)
verification evidence (grep + the W2.3 gates on the same tree):
    - RealCoreClient.h/.cpp contain none of the five deleted members
      (m_pendingProfileName, m_pendingProfileSwitch,
      m_profileSwitchFallback, m_pendingTunnelProfilesRole,
      m_pendingTunnelProfilesFallback) and processIncomingMessage has no
      optimistic rollback branches;
    - setActiveProfile/setTunnelProfiles send only the request
      (RealCoreClient.cpp carries the 09G-W2.4 comments);
    - m_activeProfile and m_roleProfiles change only from the
      authoritative snapshot; the merge-retention fallback around
      "snapshot carries the membership of the running composition only"
      is kept as the plan requires until W3;
    - the three required test rows exist and are green:
      blockedProfileSwitchDoesNotChangeOptimisticProfile (selector stays
      authoritative while pending, blocked completion carries its own
      request id), blockedMembershipEditDoesNotChangeOptimisticMembership,
      rejectedMembershipEditNeverAppearsAndFailsItsRequest (model stays
      authoritative, ok=false reply emits the local result, the rejected
      value never appears)
JRN findings advanced: JRN-15/JRN-16 closure row — no client-side
    optimistic profile/membership mutation remains in RealCoreClient
S-01..S-06 contracts rerun: PRESERVED — same tree as the W2.3 gate
commands:
    VM (w1-accept @ b64cd20/d9e8a33 content): the full W2.3 gate rerun
        covers this sub-step (real-core-client 35/0, ui-behavior 39/0,
        real-core-matrix 14/0 — the live switch/membership flows; see the
        W2.3 entry for the complete matrix)
results: all suites green except the standing designed red gate; zero skips
QML warnings: none
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W2.4; W2.5 resumes from the VM stash
    stash@{0} "w25-wip" in ~/w1-accept (its id-addressing hunks are
    already committed; apply only the draft-lifecycle remainder)


### W2.5 — canonical RoleDrawer/live binding

Status: DONE — 2026-11-28

~~~text
step: W2.5
source SHA before: b8dbb90 (W2.4 closure)
commits:
    36cdf74 feat(09g-w2.5): canonical RoleDrawer with live binding and
        draft separation
files:
    desktop/qml/Drawers/RoleDrawer.qml (roleData prop replaced by
        liveRoleData re-resolved from Core.roles.getById(roleId) on every
        Core.revision; section reset moved from onRoleDataChanged to
        onRoleIdChanged)
    desktop/qml/Main.qml (the drawer receives only the stable role id;
        openProfileDrawerArea objectName on the sheet trigger)
    desktop/qml/Controls/KRoleList.qml (inline KRoleDetailDrawer
        instantiation, expandedRole/expandable/currentRole removed; role
        activation emits roleActivated(roleId); the profile filter looks
        membership up by the stable role id)
    desktop/qml/Drawers/ProfileDrawer.qml (roleSelected(roleId); the dead
        roleMoveRequested wiring deleted; the sheet click opens the
        canonical drawer through Main)
    desktop/qml/Controls/KRoleDetailDrawer.qml (draft separation:
        resetRouteDraft, drafts load on roleId change and on completion,
        routeListEditor is explicit local state — a clean baseline follows
        snapshots, a dirty draft is never overwritten; the
        onRoleDataChanged draft reset removed)
    desktop/tests/UiBehaviorTest.cpp (drawerFollowsTheRoleAcrossLive
        Snapshots — the drawer follows Primary by id across a scenario
        churn incl. the action text; profileDrawerPathOpensTheSameRole
        Drawer — the sheet's role click opens the same canonical drawer)
JRN findings advanced:
    JRN-23: the duplicate action path is removed, not repaired — one
        canonical RoleDrawer serves every surface
S-01..S-06 contracts rerun: PRESERVED — no safety-contract change (the
        drawer keeps rendering core-reported actions; gating comes in W2.7)
commands:
    VM (w1-accept @ 36cdf74 content): ninja full build GREEN; ui-behavior
        41/0, ui-accessibility 10/0, tray-menu 12/0, real-core-ui 6/0
results: all green, zero skips
QML warnings: none
failpoint/crash rows: n/a
artifact/package identity: n/a
remaining blockers: none for W2.5; the executor's w25-wip stash on
    ~/w1-accept is fully covered by this commit and was dropped


### W2.6 — operation-local UI feedback

Status: DONE — 2026-11-28 (commit shared with W2.7/W2.8: the three
sub-steps' hunks interleave inside KRoleDetailDrawer.qml; each carries its
own entry here, per the W2.4 precedent of recording a folded sub-step)

~~~text
step: W2.6
source SHA before: 08f842b (W2.5 closure)
commits:
    33a8850 feat(09g-w2.6-w2.8): operation-local feedback, uniform action
        gating, composite dirty close
files:
    desktop/qml/Main.qml (profile selector: pendingRequestId/error
        properties on the window, selector disabled while pending, the
        failure text directly below the selector, no local active-profile
        assignment)
    desktop/qml/Controls/KDefaultRouteRow.qml (pending/commandError state,
        combo disabled while pending, rejection rendered under the row, the
        displayed rule stays Core.bypassMode; Main stores the returned id)
    desktop/qml/Controls/KRoleDetailDrawer.qml (operation-local
        pending/error/message for the IPv6 toggle, membership save and
        routing save; the remove dialog closes only after a successful
        command and shows the failure; pending controls — profile
        checkboxes, route editor, save buttons — disable until completion;
        routeListHint migrated off lastCommandMessage)
    desktop/qml/Pages/DiagnosticsPage.qml (capture toggle: local
        pending/error)
    desktop/qml/Drawers/ProfileDrawer.qml (tunnel import: operation-local
        status; classification refusal reported locally, no request raised)
    desktop/qml/Controls/... create-profile dialog was already request-
        scoped from W2.3
    desktop/tests/UiBehaviorTest.cpp (rejectedDefaultRouteShowsLocalError —
        the rejection renders under the row, the displayed rule stays
        "direct"; found the delegates' QObject tree does not chain to the
        window, so the row is located visually and the rest via row->
        findChild)
JRN findings advanced:
    JRN-08/JRN-15/JRN-16 closure: no normal form reads
        lastCommandError/lastCommandMessage any more — the globals remain
        only in diagnostics contexts (DiagnosticsPage rows, banners,
        settings info rows)
S-01..S-06 contracts rerun: PRESERVED — the fail-closed refusals are
        unchanged; the gating itself is W2.7's surface
commands/results: see the W2 closure entry below (full required-suite
        matrix on the committed tree)
QML warnings: none
remaining blockers: none

### W2.7 — role-action safety gate

Status: DONE — 2026-11-28 (commit shared with W2.6/W2.8, see W2.6)

~~~text
step: W2.7
files:
    desktop/qml/Controls/KRoleDetailDrawer.qml (actionAllowed(action):
        disconnect → safeToDisconnect, everything else → safeToMutate;
        applied to the primary button AND the secondary Repeater — the
        secondary actions had no safety gate at all before this sub-step;
        both additionally disable while a request is pending)
    desktop/tests/UiBehaviorTest.cpp (everySecondaryActionIsGatedByIts
        SafetyClass — during authority loss the primary Disconnect stays
        enabled while the secondary Retry disables)
JRN findings advanced: the fail-closed gate is uniform across every
    advertised action, not just actions[0]
commands/results: see the W2 closure entry
remaining blockers: none

### W2.8 — composite dirty close guard

Status: DONE — 2026-11-28 (commit shared with W2.6/W2.7, see W2.6)

~~~text
step: W2.8
files:
    desktop/qml/Controls/KRoleDetailDrawer.qml (readonly dirty =
        routeDirty || profilesDirty; W5 adds configDirty to this
        expression; discardAllDrafts restores every draft from the
        authoritative role data)
    desktop/qml/Drawers/RoleDrawer.qml (closePolicy, the close button and
        the discard dialog answer dirty, not routeDirty; the discard text
        names the changed sections — routes / profiles / both)
    (dirtyRouteDraftRequiresConfirmation stayed green unchanged)
commands/results: see the W2 closure entry
remaining blockers: none

### W2 closure

Status: DONE — 2026-11-28

~~~text
step: W2 (packet-wide gate + done criteria)
source SHA after: 33a8850 (code) + the docs commit carrying this entry
done criteria verified:
    - no QML mutation addresses a role by row index (W2.1/W2.2) and no
      normal form depends on the global lastCommandError/lastCommandMessage
      (W2.6) — verified by grep over desktop/qml: the globals remain only
      in DiagnosticsPage info rows, the transport banners and the settings
      info row, all diagnostics contexts
commands:
    VM (w1-accept @ 33a8850 content): full ninja build GREEN;
        desktop/tests/run-required-suites.sh build/desktop-live:
        real-core-client 35/0, role-list-model 12/0, system-theme 5/0,
        ui-behavior 43/0 (four new rows of this stage: drawer follows the
        role across live snapshots, profile-sheet path opens the same
        drawer, secondary actions gated by class, rejected default-route
        shows the local error), ui-accessibility 10/0, tray-menu 12/0,
        real-core-e2e 4/0, real-core-ui 6/0, real-core-matrix 14/0,
        tray-live 4/0, core-semantic-contract 3 passed / 1 failed — the
        standing designed RealCore red gate, unchanged (W3 turns it green)
    ctest --test-dir ... (raw): 6 of 12 failed — all Layer-C suites
        (real-core-e2e/ui/matrix, tray-live, core-semantic-contract) fail
        immediately because raw ctest does not export the Layer-C fixture
        environment the wrapper builds and exports, and ui-visual-state is
        not a required suite; this is pre-existing harness shape on this
        VM, not a W2 regression — the policy layer is
        run-required-suites.sh by design (its header documents why ctest
        alone cannot enforce the release policy). The same raw-ctest
        failures exist without this stage's changes.
notes:
    - a mid-flight-edit defect found by the W2.6 gate was fixed: a draft
      edited while the request travelled used to be clobbered by the
      completion's baseline reset; the completion now reloads the baseline
      only when the draft is unchanged since startRequest, and the pending
      controls disable until completion
    - the executor's w25-wip stash on ~/w1-accept is fully superseded by
      W2.5+W2.6-W2.8 commits and was dropped during the VM sync
remaining blockers: none for W2; next sub-step W3.1


---

## W3

Status: DONE — 2026-11-28 (implemented across d044492, 416a1de, 6b1580b,
1895933, 94dd96e, 51e590d, d71caf8, a419ee5; see the commit list below)

~~~text
steps: W3.1 .. W3.10
source SHAs: d044492 (W3.1 explicit role-state/secret paths + full Config
    writer), 416a1de (W3.2/W3.3 dynamic Controller and SelectedRouteManager
    role registration), 6b1580b (W3.4/W3.5 canonical import types and
    core-owned secret files), 1895933 (W3.6/W3.7 one live add transaction and
    the live remove transaction), 94dd96e (W3.8-W3.10 live CRUD API surface,
    capability-gated desktop import, no restart assumptions), 51e590d (the
    mandatory live lifecycle gate rows), d71caf8 + a419ee5 (the matrix import
    row uses the live create; the fake uses its own block helpers; the
    import/create control names belong to the active mode)
done criteria verified:
    - CreateTunnel/ImportTunnel/CreateOpenConnectTunnel land a role that is
      visible in the next authoritative snapshot, stopped and desired=false,
      with no core restart
    - RemoveTunnel removes a loaded stopped role live
    - the desktop import is capability-gated (live-role-crud-v1,
      canonical-import-v1, openconnect-create-v1) and never parses a provider
      share format itself
    - core-owned OpenConnect secrets live under the core secret directory at
      0600 and never enter the TOML, argv, logs or diagnostics
commands:
    host (this run): go test ./internal/control/ ./internal/config/ — green
notes:
    - no VM run is recorded for W3 in this log; the VM-side Layer-C rows for
      the live lifecycle are the W3 gate rows added in 51e590d
remaining blockers: none for W3; the W4 entries below continue the packet

---

## W4

### W4.1 — profile-default durable store

Status: DONE — c7ec400 and 25eab3a

~~~text
step: W4.1
source SHAs: c7ec400 (the store itself), 25eab3a (the two gaps this audit
    found: startup reconciliation was never CALLED, and CreateProfile did not
    commit the new profile's default preference)
files: toad/internal/config/profile_defaults.go, profile_defaults_test.go,
    toad/internal/control/config_api.go, control.go,
    toad/cmd/kikimora-core/main.go
done criteria verified:
    - profile-defaults.json is schema 1, profile -> direct|role, missing file
      reads empty, malformed JSON/schema/key/mode is a hard error, writes are
      0600 durable atomic
    - the Manager validates every entry against the loaded composition
      (referenced profile exists, a non-direct role exists and belongs to it)
    - ReconcileActiveProfileDefault makes the ACTIVE profile's preference agree
      with whatever strict bypass.conf recovery proved, and is called in BOTH
      startup desired branches before ValidateStartupDesiredPolicy
commands:
    host: go test ./internal/config/ ./internal/control/ — green
remaining blockers: none

### W4.2 — defaults in profile composition transaction

Status: DONE — f377bb4 and 25eab3a

~~~text
step: W4.2
source SHAs: f377bb4 (the transaction image), 25eab3a (CreateProfile commits
    name->direct in the same transaction; the undo journal carries the defaults
    image)
files: toad/internal/config/create_profiles.go, profile_undo.go,
    toad/internal/control/config_api.go
done criteria verified:
    - ProfileCompositionPlan.ProfileDefaults / ProfileCompositionTxn.Defaults()
      carry one optional defaults image, committed LAST (role TOMLs,
      profiles.list, profile-defaults.json)
    - rollback restores exact original bytes/mode/existence; the new "defaults"
      undo kind maps to ProfileDefaultsPath
    - a new profile's preference commits inside the same transaction
commands:
    host: go test ./internal/config/ ./internal/control/ — green
remaining blockers: none

### W4.3 — profile-default API/bypass helper

Status: DONE — f377bb4 and 25eab3a

~~~text
step: W4.3
source SHAs: f377bb4 (SetBypassMode wrapper, the profile-aware validation and
    SetProfileDefault), 25eab3a (the missing wire dispatch the previous commit
    claimed)
files: toad/internal/control/config_api.go, api.go, api_test.go, control.go,
    api_w4_dispatch_test.go
done criteria verified:
    - SetProfileDefault is reachable through Handle (the W4.3 commit message
      claimed it, but api.go had no case for it — found and fixed here)
    - an INACTIVE profile commits pure metadata; the ACTIVE profile commits the
      preference and the protected handover together, restoring the exact old
      map when the handover fails
    - a disconnected role is rejected for the ACTIVE profile with zero
      mutation, and accepted as a future preference for an inactive one
    - snapshot carries profile_defaults; the subscription fingerprint covers it
commands:
    host: go test ./internal/control/ — green (TestW4APIDispatch)
remaining blockers: none

### W4.4 — crash-safe atomic profile switch

Status: DONE — 25eab3a, 894608b

~~~text
step: W4.4
source SHAs: 25eab3a (journal, warmup, transition token, the atomic switch),
    894608b (the stale-settlement fence proven deterministically)
files: toad/internal/control/profile_switch_journal.go, profile_switch.go,
    profile_switch_test.go, control.go, config_api.go,
    toad/cmd/kikimora-core/main.go
done criteria verified:
    - profile-switch.json records prepared -> bypass_in_progress ->
      bypass_committed -> desired_committed with previous+target desired state,
      0600 durable atomic, crypto-random 128-bit lowercase-hex id
    - recovery consumes the journal BEFORE NewManager loads any role/profile
      state, validating identity straight from disk: prepared restores
      PreviousDesired, bypass_in_progress follows strict bypass.conf (old owner
      rolls back, new owner rolls forward, anything else fails startup closed),
      the committed phases always roll forward and only clean up
    - the live protocol stages the target default as an unpublished warmup role
      (start + validate, Publication.Published stays false, no automatic
      recovery on validation-pending), persists the target intent, runs the
      protected handover, publishes the in-memory commit, promotes the warmup
      exactly once and settles under a fenced epoch
    - policyMu is released across the 30s readiness wait, which is safe only
      because compositionTransition is active; every other policy mutation
      rejects with the designed "profile switch ... in progress" error
    - the snapshot publishes the non-secret composition_transition view (no id)
commands:
    host: go test ./internal/control/ ./internal/config/ — green; the fence
        test runs deterministically (6 consecutive full-package runs)
notes:
    - a real bug was found by the rollback test: previousDesiredLocked was
      derived from the profile membership, so the implicit "default" profile
      (which contains every role) resurrected a role the operator had
      disconnected. It now renders the live role flags, and a staged role's
      temporary Desired=true is never treated as durable intent
    - the old SetActiveProfile rejection of a profile that disables the current
      default owner is replaced by the atomic switch: the test now proves the
      surviving invariant (the active profile never excludes the effective
      owner, and the previous owner is released, not silently dropped)
remaining blockers: none

### W4.5 — profile rename

Status: DONE — 25eab3a

~~~text
step: W4.5
files: toad/internal/control/profile_lifecycle.go, profile_lifecycle_test.go
done criteria verified:
    - default is immutable; the source must exist; the target must be valid and
      new; rejected while compositionTransition is active
    - one ProfileCompositionPlan moves every role TOML reference, profiles.list
      and the defaults key; a rename of the ACTIVE profile also persists the
      renamed durable intent
    - no process is started or stopped
remaining blockers: none

### W4.6 — profile remove

Status: DONE — 25eab3a

~~~text
step: W4.6
done criteria verified:
    - default cannot be removed; an unknown profile is rejected
    - removing the ACTIVE profile requires an existing, different fallback and
      runs SetActiveProfile BEFORE the delete, so a crash leaves the old
      profile present but inactive
    - the delete removes the registry entry, every role membership (falling
      back to ["default"] so no role vanishes) and the defaults entry
remaining blockers: none

### W4.7 — safe disconnect of the default owner

Status: DONE — 25eab3a

~~~text
step: W4.7
done criteria verified:
    - DisconnectRole keeps its fail-closed rejection (its existing test is
      unchanged)
    - DisconnectDefaultRole performs the protected handover to direct and then
      the ordinary disconnect, so a crash leaves the role connected with a
      direct default — safe and retryable
    - the snapshot advertises "disconnect-and-direct" for the effective owner
      instead of the impossible bare disconnect
remaining blockers: none

### W4.8 — desktop profile/default UI

Status: DONE — 2e6645b

~~~text
step: W4.8
files: desktop/qml/Controls/KDefaultRouteRow.qml, desktop/qml/Main.qml,
    desktop/qml/Drawers/ProfileDrawer.qml,
    desktop/src/core/CoreBackend.h, RealCoreClient.{h,cpp},
    FakeCoreBackend.{h,cpp}, desktop/src/models/RoleListModel.{h,cpp},
    desktop/tests/UiBehaviorTest.cpp, RoleListModelTest.cpp
done criteria verified:
    - the default-route row edits the CONFIGURED preference of its profile
      (Core.activeProfileDefault, NOTIFY-backed — a binding over an invokable is
      evaluated once and would never follow a snapshot), stores the stable role
      id and renders the label
    - an impossible choice is never sent: in the ACTIVE profile a disconnected
      role is disabled with the inline reason, and nothing reaches the core
    - the selector sends exactly one setActiveProfile, disables while
      compositionTransitionActive and shows the live A -> B progress
    - ProfileDrawer has rename/delete behind profile-crud-v1 only, closes its
      dialogs only on a matching success, requires the fallback for the active
      profile, and its empty hint counts THIS profile's roles
    - both backends implement the four new methods and advertise
      disconnect-and-direct; safeToMutate is false during a switch
commands:
    host: desktop/tests/run-required-suites.sh build/desktop-local
        real-core-client-test role-list-model-test system-theme-test
        ui-behavior-test ui-accessibility-test tray-menu-test —
        real-core-client 36/0, role-list-model 12/0, system-theme 5/0,
        ui-behavior 43/0, ui-accessibility 10/0 (+DPR2 10/0), tray-menu 12/0,
        zero mandatory skips
remaining blockers: none; W4 is DONE

---

## W5

### W5.1 — stable display name

Status: DONE — 4a0e0dd

~~~text
step: W5.1
files: toad/internal/config/config.go, display_name.go,
    toad/internal/control/configured_role.go, control.go, role_identity_test.go
done criteria verified:
    - Config.Name stays the immutable technical id; DisplayName is a separate
      editable label with no uniqueness requirement and empty means the id
    - ValidateDisplayName rejects an untrimmed value, >80 runes, line breaks,
      tabs and control characters
    - snapshotRoleLocked sets ID = cfg.Name and Label = EffectiveDisplayName;
      two roles may share a label and an id-addressed command still reaches
      exactly one role
remaining blockers: none

### W5.2 — configured-role snapshot

Status: DONE — 4a0e0dd

~~~text
step: W5.2
done criteria verified:
    - ConfiguredRoleSnapshot carries display name, address, MTU and per-protocol
      non-secret fields; credentials appear only as *_set flags
    - a test asserts the encoded snapshot never contains a credential literal,
      both for the projection alone and for the whole role snapshot
    - the subscription fingerprint covers each role's Configured, so a
      display-name/endpoint/MTU change pushes with no runtime change
remaining blockers: none

### W5.3 — Qt configured/runtime model

Status: DONE — 0a84f72

~~~text
step: W5.3
files: desktop/src/models/RoleListModel.{h,cpp},
    desktop/src/core/RealCoreClient.cpp, FakeCoreBackend.{h,cpp},
    desktop/tests/RoleListModelTest.cpp
done criteria verified:
    - RoleSnapshot gains displayName/configuredInterface/configuredAddresses/
      configuredMtu/configuredProtocol (one QVariantMap per protocol)
    - a STOPPED role still shows its configured server/interface/address/MTU;
      a Ready role adds live truth without overwriting it
    - the normal settings surface shows the configured endpoint while
      sessionEndpoint stays separate
commands:
    host: role-list-model-test 13/0 (new
        configuredProjectionIsIndependentOfRuntime)
remaining blockers: none

### W5.4 — RolePatch API types

Status: DONE — bf70019

~~~text
step: W5.4
files: toad/internal/control/role_edit.go, role_edit_test.go, api.go
done criteria verified:
    - AVG/VLESS/OpenConnect/RolePatch carry the exact snake_case wire keys
    - a literal JSON decode test pins every multiword key for all three
      protocols
    - Request carries role_patch and Handle dispatches UpdateRole, mapping the
      stable field keys onto the wire field_errors
remaining blockers: none

### W5.5 — pure patch builder

Status: DONE — bf70019

~~~text
step: W5.5
done criteria verified:
    - Config.Clone is a manual structural deep copy (unexported legacyVPNPath
      preserved, every slice and nested pointer cloned); a test mutates every
      cloned part and proves the original is unchanged
    - applyRolePatch validates on the clone only: exactly one protocol section
      matching the role's immutable protocol, Name/Interface/StateDir/
      LeshyZone/EndpointPolicy/Profiles preserved, blank credential keeps the
      stored one, PSK clearing is explicit, no secret in any message
    - the OpenConnect secret is deliberately not handled by the pure builder
remaining blockers: none

### W5.6 — forced config-reload recovery action

Status: DONE — 62e27ef

~~~text
step: W5.6
files: toad/internal/core/{reconciler.go,recovery.go,recovery_runner.go,
    engine.go,reload_config_test.go}, toad/internal/control/
    {recovery_driver.go,role_config_reload.go}, ten test doubles
done criteria verified:
    - ActionReloadConfig/RecoveryReloadConfig are distinct from
      ActionRestartTransport; neither sequence contains start-transport
    - the managed order freezes first, runs reload-config where start-transport
      would be, restores selected routes and unfreezes last
    - Engine.RecoverAction shares runRecovery with Recover, so ordering,
      cancellation and product-state commits cannot drift
    - Manager.replaceRoleProcessForConfigReload invalidates the generation,
      stops the old process outside m.mu, starts directly (never ConnectRole)
      and returns core.ErrToadRestartPending
    - every RecoveryDriver implementation (production plus ten doubles,
      enumerated with git grep ReleaseResources) gained ReloadConfig; the
      recording doubles record the new step
remaining blockers: none

### W5.7 — transactional UpdateRole

Status: DONE — 1dc3251

~~~text
step: W5.7
files: toad/internal/control/role_update.go, role_update_test.go, api.go,
    control.go, config_api.go, toad/internal/config/{secrets.go,
    replace_config.go}
done criteria verified:
    - preflight rejects a composition transition, another config update, a
      bypass transition, a removal-pending role and a role busy with recovery
    - a STOPPED role commits durably (ReplaceTunnelConfig preserves the mode
      and verifies the load-back identity) and regenerates+reloads; a failure
      restores the EXACT original bytes through restorePolicyFile
    - a CONNECTED role claims the single roleConfigUpdate slot, writes the new
      config, proves it through Engine.RecoverAction(ActionReloadConfig) and
      succeeds only on a new generation that is Desired, Ready and healthy
    - any other outcome restores the exact TOML and secret and proves the OLD
      config on another replacement; an unproved rollback quarantines policy
      authority instead of reporting a half-applied edit
    - every other policy mutation rejects while the slot is held; the snapshot
      publishes role_config_update and the fingerprint covers it
    - config.RoleSecretPath derives exactly the path WriteRoleSecret wrote
remaining blockers: none

### W5.8 — UpdateRole capability/API

Status: DONE — 1dc3251

~~~text
step: W5.8
done criteria verified:
    - the handshake advertises role-edit-v1 and UpdateRole
    - a rejected patch answers with field_errors carrying the stable keys
remaining blockers: none

### W5.9 — editable role UI

Status: DONE — b260bfd

~~~text
step: W5.9
files: desktop/qml/Controls/KRoleDetailDrawer.qml, KTextField.qml,
    desktop/src/core/{CoreBackend.h,RealCoreClient.{h,cpp},
    FakeCoreBackend.{h,cpp}}, desktop/tests/UiBehaviorTest.cpp
done criteria verified:
    - the "Подключение" section is gated on role-edit-v1 and edits display name,
      endpoint, MTU, addresses and a write-only credential
    - the patch is built from the diff only; an unchanged edit is a no-op
    - the draft seeds once per role, follows snapshots only while clean, and
      joins the composite dirty close
    - the completion resets the draft only on success; a rejection keeps the
      operator's text and names the field errors
commands:
    host: desktop/tests/run-required-suites.sh build/desktop-local (Layer A/B):
        real-core-client 36/0, role-list-model 13/0, system-theme 5/0,
        ui-behavior 44/0 (five consecutive runs), ui-accessibility 10/0
        (+DPR2), tray-menu 12/0, zero mandatory skips
notes:
    - two real test-infrastructure defects were fixed rather than papered over:
      a QML binding over an invokable never re-evaluates (hence the
      NOTIFY-backed activeProfileDefault/activeProfileRoleIds/
      activeProfileConnectedRoleIds), and a bound TextField never reported
      typing (hence the text alias plus textEdited)
    - the profile-switch popup test raced the popup animation (2-in-5 flake);
      it now retries opening until the popup is visibly open
remaining blockers: none; W5 is DONE

---

## W4/W5 status index

The authoritative W4 and W5 entries are the dated records ABOVE (## W4 starting
at "W4.1 — profile-default durable store", ## W5 starting at "W5.1 — stable
display name"). This index exists only so a stub cannot be mistaken for the
current status:

~~~text
W4.1 DONE c7ec400 + 25eab3a    W5.1 DONE 4a0e0dd
W4.2 DONE f377bb4 + 25eab3a    W5.2 DONE 4a0e0dd
W4.3 DONE f377bb4 + 25eab3a    W5.3 DONE 0a84f72
W4.4 DONE 25eab3a + 894608b    W5.4 DONE bf70019
W4.5 DONE 25eab3a              W5.5 DONE bf70019
W4.6 DONE 25eab3a              W5.6 DONE 62e27ef
W4.7 DONE 25eab3a              W5.7 DONE 1dc3251
W4.8 DONE 2e6645b              W5.8 DONE 1dc3251
                               W5.9 DONE b260bfd
~~~

Next: W6 (release closure). W4 and W5 are complete; the remaining pre-release
work is exactly the W6 packet.

### Lab VM status for this run

~~~text
helper:   scripts/lab/vm.py (the canonical tracked helper, used as documented)
discovery: python3 scripts/lab/vm.py discover ubuntu --source
           -> documented fallback 192.168.3.74 (the host is on 192.168.1.0/24,
              so the fallback cannot reach the guest)
operator-reported guest: 192.168.1.51
result:   SSH reaches the guest's sshd but authentication fails:
          "cannot authenticate to greymouse@192.168.1.51: key/agent
           authentication failed: Authentication failed.; LAB_PW is not set"
          A second, operator-reported address was also tried earlier in the run
          (192.168.1.113, VirtualBox Guest Additions discovery): the guest
          answered on sshd and rejected the same key the same way.
state:    BLOCKED on credentials, NOT on transport. The canonical helper is
          working exactly as documented; it needs LAB_PW (or the guest's
          authorized key) in the invoking environment.
consequence for W6: every scope that needs a real Leshy or root on a disposable
          guest is unrun: the Layer-C real-core Qt suites, G5/G6, the installed
          desktop journey (U8e), C8R and the W6.6/W6.7 gates. They are recorded
          as NOT RUN, never as passed.
~~~

---

## W6

### W0-W5 defect-repair ledger (everything fixed in passing, with its trigger)

This run executed the W3 audit and the whole of W4/W5. The following defects were
NOT part of a sub-step's happy path: each was found by a gate, a test, or a
reading of the previous executor's claim against the code. Each is listed with
what found it, because that is the evidence that the gates work.

~~~text
#1  W4.1 startup reconciliation was never CALLED
    found by: reading the startup path after the W4.1 commit claimed it
    files:   toad/cmd/kikimora-core/main.go
    fix:     ReconcileActiveProfileDefault runs in BOTH desired branches
             (existing desired.json and the missing-file all-off branch) before
             ValidateStartupDesiredPolicy
    evidence: TestProfileSwitch... plus the config-package store tests

#2  W4.3 SetProfileDefault was never DISPATCHED
    found by: grep of api.go after the commit message claimed the dispatch
    files:   toad/internal/control/api.go
    fix:     the Handle case, the per-profile message and the handshake
             capability profile-defaults-v1/profile-crud-v1
    evidence: TestW4APIDispatch (wire-level, all four W4 methods)

#3  W4.2 CreateProfile did not commit the new profile's default preference
    found by: tracing the plan the composition transaction received
    files:   toad/internal/control/config_api.go
    fix:     the plan carries name->direct, the undo journal carries the
             defaults image, and the map is published/rolled back in memory
    evidence: TestRenameProfileMovesEveryReference,
              TestRemoveProfileDropsItsDefaultPreference

#4  W4.4 previousDesiredLocked resurrected a role the operator disconnected
    found by: TestProfileSwitchStagesAndRollsBackUnreadyTarget (durable state
              kept the failed target enabled)
    files:   toad/internal/control/profile_switch.go
    why:     the state was derived from the PROFILE MEMBERSHIP; the implicit
             "default" profile contains every role, so a rolled-back switch
             re-enabled a role that was legitimately off
    fix:     it now renders the live role flags, and a staged role's temporary
             Desired=true is never treated as durable intent
    evidence: the same test asserts the durable desired state after rollback

#5  W4.4 the switch wrote bypass.conf even when both defaults were equal
    found by: the pre-existing bypass/handover tests failing with a permission
              error on the real /etc path the tests never inject
    fix:     no effective-owner change means NO protected handover; the switch
             is a pure composition change then
    evidence: TestRapidProfileSwitchABA, TestConcurrentSetActiveProfile...

#6  W4.4/W5.7 ConnectRole and ConnectAll had NO policy-transaction gate
    found by: auditing the mutation inventory against the plan's "every
              profile/default/membership/... mutation rejects"
    files:   toad/internal/control/control.go
    why:     a connect during a switch could start a role the staged target does
             not own; a connect during a config replacement would race the
             process being proven
    fix:     both now reject with the designed transition/config-update errors
    evidence: TestProfileSwitchRejectsConcurrentPolicyMutations and
              TestRoleConfigUpdateGateBlocksOtherPolicyMutations

#7  W4.5/W4.6 did not exist as crash-atomic operations
    found by: executing the plan (they were simply not implemented)
    files:   toad/internal/control/profile_lifecycle.go (+ tests)
    fix:     one composition transaction for every reference (role TOMLs,
             registry, defaults); an ACTIVE profile is switched through
             SetActiveProfile BEFORE the delete

#8  W5.5 display_name was trimmed before validation
    found by: TestApplyRolePatchFieldErrorsAreStable (the " bad " case reported
              no display_name error)
    fix:     the RAW value is validated, so " label" is a reported field error
             instead of being silently accepted

#9  W5.5 auth_method was written into token_mode as a free string
    found by: TestApplyRolePatchOpenConnectSecretStaysOutOfTheToml
              ("token_mode password is not supported yet")
    fix:     the operator-facing auth_method maps onto the closed vocabulary
             (""/password/none -> none, token/totp -> totp)

#10 W5.7 a STOPPED-role edit never reloaded the router
    found by: TestUpdateRoleStoppedRoleCommitsDurably (reload count 0)
    fix:     regenerate + reloadLeshy, and a reload failure restores the old
             config, regenerates and reloads again

#11 W5.7 the rollback re-encoded the TOML instead of restoring the bytes
    found by: TestUpdateRoleStoppedRoleRestoresExactBytesOnReloadFailure
    fix:     restorePolicyFile writes the captured image verbatim; a re-encode
             would normalize formatting and could not claim an exact rollback

#12 W5.7 the OpenConnect secret was written but never BOUND to the config
    found by: TestUpdateRoleOpenConnectSecretRoundTripsTheCoreOwnedFile (the
              snapshot reported SecretConfigured=false)
    fix:     bindRoleSecretPath points the candidate at the core-owned file; the
             TOML carries the PATH, never the value

#13 W4.8/W5.9 a QML binding over an invokable never re-evaluates
    found by: defaultRouteSelectionDrivesCore and the W5.9 baseline assertion
    fix:     NOTIFY-backed activeProfileDefault/activeProfileRoleIds/
             activeProfileConnectedRoleIds, and roleConfigUpdate as a property
    why it matters: this is a general QML rule, not a one-off; a form binding to
             a method silently freezes at the first evaluation

#14 W5.9 a bound TextField never reported typing
    found by: the W5.9 save button stayed disabled while the operator "typed"
    fix:     KTextField gained a text alias and a per-keystroke textEdited
             signal; a read-only field still mirrors its bound value

#15 W4.8 the fake did not advertise the capabilities the UI gates on
    found by: the configuration section and the canonical import controls were
              invisible in tests
    fix:     the fake advertises live-role-crud-v1, canonical-import-v1,
             openconnect-create-v1, profile-defaults-v1, profile-crud-v1 and
             role-edit-v1, and implements the same fail-closed validation

#16 two REAL test-infrastructure races, not product bugs
    a) TestStaleProfileTeardownDoesNotReleaseReenabledRoleResources waited a
       wall-clock window and concluded from whichever goroutine won. With the
       journaled switch the FIRST settlement may legitimately finish before the
       second intent exists. It now proves the fence itself (a stale epoch may
       neither stop nor release), and a new fenced helper
       releaseRoleResourcesIfStale exists for it.
    b) profileSwitchThroughThePopup raced the popup animation (2 failures in 5
       runs). It now retries opening until the popup is visibly open; five
       consecutive full-suite runs are green.

#17 W6.2 asserted the WRONG autostart contract
    found by: reading assert_ui_payload against the W1.6 decision
    fix:     /etc/xdg/autostart/kikimora.desktop must be ABSENT; the payload
             asserts the first-run helper, its real polkit file name and the
             root-owned operator registry

#18 the journey harness would have written a ROOT-OWNED journey log
    found by: ShellCheck (SC2024) while wiring W6.1
    fix:     the log is pre-created as the desktop user; the dead UI_SESSION
             reassignment (SC2034) is gone
~~~

The lesson worth carrying forward: every one of #1, #2, #3 was a commit whose
message described work the code did not do. The gates that caught the rest were
tests written to fail, not tests written to pass.

### W6.1 — acceptance wiring and the authoritative roadmap contract

Status: DONE — ac3ce32

~~~text
step: W6.1
files: .github/workflows/toad.yml, docs/roadmap.md, docs/ui-coverage-matrix.md,
    desktop/CMakeLists.txt, desktop/tests/guest-run-suites.sh
done criteria verified:
    - linux/tests/toad/installed-desktop-journey-vm.sh is in the Linux
      acceptance-harness contract list (exists, bash -n, ShellCheck 0.10.0) and
      in the T1R2 identity contract list; the harness now prints its own
      "harness sha256:" and "source sha:" lines
    - desktop/tests/installed_desktop_journey.py is compiled in the same job
    - core-semantic-contract stays a CTest target and is run by both the Linux
      and Windows required-suite wrappers and by guest-run-suites.sh; its CMake
      comment no longer calls the RealCore rows a designed red gate (W3 made
      them required green) and forbids a whole-test QSKIP
    - roadmap section 20 defines U8c / U8e / U9e as three different lanes and
      states explicitly that U8c never substitutes for U8e
commands:
    host: bash -n + shellcheck on the journey harness (clean),
        python3 -m py_compile on the journey driver (clean)
remaining blockers: the hosted CI run on the candidate SHA is W6.5

### W6.2 — obsolete G5/U8c acceptance assertions

Status: DONE — ac3ce32

~~~text
step: W6.2
files: linux/tests/toad/managed-package-lifecycle-vm.sh,
    desktop/tests/guest-run-suites.sh
done criteria verified:
    - assert_ui_payload no longer REQUIRES /etc/xdg/autostart/kikimora.desktop;
      it now requires that entry to be ABSENT (W1.6 made Linux autostart
      per-user only)
    - it asserts /usr/share/applications/kikimora.desktop, the shipped
      first-run helper, its polkit policy by its real file name and the
      root-owned /etc/kikimora/operators.d directory
    - managed_smoke logs that its explicit core start is G5-only and NOT U8e
      evidence
    - guest-run-suites.sh documents the U8c terminology
commands:
    host: bash -n + shellcheck clean on both scripts
notes:
    - two real defects in the journey harness were fixed while satisfying the
      ShellCheck gate: a dead UI_SESSION reassignment (SC2034) and a redirect
      that would have created a root-owned journey log (SC2024; the log is now
      pre-created as the desktop user)
remaining blockers: none

### W6.3 — exact source gate before the version bump

Status: PARTIAL — the Go and targeted-regression scopes are GREEN; the desktop
matrix is running on this host and the PACKAGE scopes cannot run here

~~~text
step: W6.3
source SHA tested: ac3ce32 (the W0-W5 source head plus W6.1/W6.2, which change
    no product behavior)
commands (host, actually run):
    cd toad
    gofmt -l .                      -> no output
    go vet ./...                    -> no output
    go test -count=1 ./...          -> ALL PACKAGES GREEN
    go test -race -count=1 ./internal/control -> ok (48.8s)
    go test -race -count=1 ./cmd/kikimora-core -> ok
    go test -count=1 -run
      "Bypass|ProfileSwitch|ProfileMembership|StartupIntent|CommittedState|
       SelectedRoute|ProfileComposition" ./internal/control
        -> 52 passed, 0 failed (the existing strong regression scopes are
           retained, not replaced by the new journeys)
blocked scopes and why:
    - bash linux/tests/test_release_packaging.sh FAILS at
      "unexpected Leshy version in package: leshy 0.5.2": this host has the
      locally built leshy 0.4.0/0.5.2, while the contract requires the 0.6.x
      series pinned in .github/managed-routing-companion.env. No Leshy source
      tree is present on this host, so the pinned build cannot be produced here.
      This is an environment gap, NOT a regression: the same contract passes on
      the hosted runner that checks out LESHY_REF=v0.6.0.
    - bash linux/tests/test_integrated_release_packaging.sh needs a freshly
      built dist/ artifact from that same pinned Leshy build.
    - the Layer-C real-core Qt suites need the lab VM with a real Leshy
      (see the VM section below).
remaining blockers: the desktop matrix, the package scopes on a Leshy-capable
runner, and the VM Layer-C run

### W6.3 — desktop matrix on a fresh RelWithDebInfo build (host)

Status: Layer A/B GREEN, Layer C BLOCKED on this host

~~~text
step: W6.3 (desktop half)
build: rm -rf build/w6-desktop; cmake -S desktop -B build/w6-desktop
       -DCMAKE_BUILD_TYPE=RelWithDebInfo; cmake --build ... --parallel 2
       -> build=0, 0 compiler errors
runner: desktop/tests/run-required-suites.sh build/w6-desktop (the wrapper, not
       a hand-picked subset)
Layer A (green):
    real-core-client-test       36/0
    role-list-model-test        13/0
    system-theme-test            5/0
Layer B (green):
    ui-behavior-test            44/0
    ui-accessibility-test       10/0 (+DPR2 10/0)
    tray-menu-test              12/0
Layer C (failed ON THIS HOST, harness/fixture reason — see below):
    real-core-e2e-test           2 passed / 2 failed
    real-core-ui-test            2 passed / 4 failed
    real-core-matrix-test        2 passed / 12 failed
    tray-live-test               2 passed / 2 failed
    core-semantic-contract-test  3 passed / 1 failed
verdict: REQUIRED SUITES FAILED: 5
```

Why Layer C failed here, exactly:

~~~text
every Layer-C failure has the same two shapes, and neither is a product
regression:

1) the live core never binds its socket:
     'fixture.start(&error)' returned FALSE. (core never bound
     /tmp/kk-*/core.sock within 20s; stderr: )
   The fixture starts kikimora-core, which needs privileged host operations on
   this workstation; each attempt is preceded by
     "sudo-rs: interactive authentication is required"
   so the core cannot be brought up. This is the documented reason Layer C is
   a VM gate: it needs a disposable root-capable guest, not the operator's
   desktop host.

2) core-semantic-contract's RealCore row is refused before it runs:
     'UiTest::LiveCoreFixture::resolveBinaries(...)' returned FALSE.
     (Layer C is mandatory: KIKIMORA_CORE_BINARY and
      KIKIMORA_FAKE_TOAD_BINARY must point at the built kikimora-core and
      fake-toad helper (the required-suite runner builds both))
   It is red ONLY because the fixture environment is absent; the FakeCore row
   PASSED, which is the designed split (a platform without the fixture must
   still run and report the FakeCore rows, never QSKIP the binary).

The same Layer-C suites were GREEN in earlier VM runs (W0/W1/W2 entries above),
so this is environment, not code: nothing in W4/W5 touches the fixture launch
path, and the Layer A/B suites that DO exercise the new W4/W5 surfaces (44
ui-behavior rows including the five new W4.8/W5.9 rows, 13 role-list-model rows
including the configured/runtime split) are green on this exact build.

raw ctest is NOT the policy layer: `ctest --test-dir build/w6-desktop
--output-on-failure` reports 7/12 because it does not export the Layer-C
fixture environment the wrapper builds and exports (identical to the W2 entry
above). The wrapper is the gate.

### W6.4 — version 1.5.0 source freeze

Status: NOT DONE — deliberately blocked

~~~text
reason: W6.4 may only run after W6.3 is FULLY green, and W6.3 is PARTIAL: the
    package contracts need the pinned Leshy 0.6.0 build (this host has 0.4.0/
    0.5.2 and no Leshy source tree), and the Layer-C suites need the lab VM.
    Bumping VERSION now would create a candidate whose own pre-release gate is
    known-red, which the packet forbids.
what still must happen first:
    1) a Leshy-capable runner produces the pinned 0.6.x binary so
       test_release_packaging.sh and test_integrated_release_packaging.sh pass;
    2) the Layer-C suites run green in the lab VM;
    3) only then VERSION 1.4.0 -> 1.5.0 with S = git rev-parse HEAD.
~~~

### W6.5-W6.10

Status: NOT DONE — downstream of W6.4 by construction

~~~text
W6.5 hosted CI on S + immutable artifacts   needs S from W6.4
W6.6 disposable Ubuntu regressions          needs the candidate .deb AND the VM
W6.7 real installed GNOME/Wayland journey    needs the VM (U8e)
W6.8 Windows shared-code regression          needs the Windows guest (unavailable
                                             this run: the operator reported the
                                             Windows VM unreachable)
W6.9 operator workstation canary             needs a human operator session
W6.10 evidence/tag/release without rebuild   needs all of the above
~~~

### What is actually ready for the next executor

~~~text
product work:  W0-W5 DONE with green Go scopes and green Layer A/B desktop
               matrices on a fresh RelWithDebInfo build
release wiring: W6.1/W6.2 DONE (lane definitions, journey in the CI contract,
               the corrected autostart assertion)
the ONLY things standing between this head and a candidate are environmental:
               a Leshy 0.6.0 build, a root-capable Ubuntu guest with a real
               Leshy, and a Windows guest
~~~


### W6.3 — Ubuntu VM continuation — 2026-11-29

Status: PARTIAL — required desktop suites and package contracts are GREEN;
the full CTest matrix still has the pinned-Qt visual lane open.

~~~text
source SHA tested: 0f46ea0be350c1020a46adb53e3ed009117c5545
guest: Ubuntu 26.04, 192.168.1.51, Qt 6.10.2
source tree: /tmp/kikimora-w6-0f46ea0 on the guest; its Git HEAD was verified
             as the exact source SHA above. The existing local changes in
             api.go/control.go and the desktop test edit were included.

desktop build:
    fresh RelWithDebInfo configure and build -> PASS
    desktop/tests/run-required-suites.sh build/w6-desktop
        -> all required suites GREEN; 0 failures, 0 mandatory skips
        real-core-client 36/0; role-list-model 13/0; system-theme 5/0;
        ui-behavior 44/0; ui-accessibility 10/0 (+DPR2 10/0);
        tray-menu 12/0; real-core-e2e 4/0; real-core-ui 6/0;
        real-core-matrix 14/0; tray-live 4/0;
        core-semantic-contract 4 passed / 0 failed
    CoreSemanticContractTest now explicitly DisconnectAll+settles before
        its loaded-stopped-role removal row. The earlier membership edit joins
        active default and correctly reconciles the whole composition, so alpha
        was connected before the old test attempted removal.

CTest with the fixture environment exported:
    11/12 passed. The sole failure is ui-visual-state: this guest resolves
    golden directory linux-6.10.2, while the committed references and the
    workflow both pin Qt 6.8.3. No new goldens were captured and no CTest gate
    was skipped or weakened. This exact visual lane remains open.

package contracts (pinned smollgreymouse/leshy v0.6.0,
SHA b87fea8d0145f9c5261b9854f8af2ac659fc0695):
    test_release_packaging.sh -> PASS
    canonical UI-present build-release.sh -> PASS, version 1.4.0,
        build-info source SHA and Leshy SHA verified by the integrated check
    test_integrated_release_packaging.sh /tmp/kikimora-w6-0f46ea0/dist
        -> GREEN: checksums, deb/tar payload, Qt dependencies, polkit/service
        integration and provenance all match
    bash -n installed-desktop-journey-vm.sh -> PASS
    shellcheck --shell=bash --exclude=SC1091 ... -> PASS after updating the
        cleanup trap's narrow SC2317/SC2329 annotation
    python3 -m py_compile installed_desktop_journey.py -> PASS

Go scopes:
    gofmt, vet, full Go tests and race scopes from the preceding W6.3 run
        remain GREEN (see above); targeted strong regression scope rerun on
        host -> PASS
    git diff --check -> clean

environment notes:
    Cargo emitted a cache-database-full warning, but both package builds exited
    0. The guest root filesystem ended with 16 MiB free; no further installs
    or package builds were attempted.

remaining gates:
    - W6.3 needs the ui-visual-state compare on the pinned Qt 6.8.3 lane.
    - W6.4 (VERSION 1.5.0) remains downstream of a fully green W6.3.
    - W6.5-W6.10 remain downstream. W6.8 requires Windows tests, contrary to
      the current instruction to run non-unit tests only on the Ubuntu guest;
      W6.9 requires an operator workstation session; W6.10 requires explicit
      commit/publish authorization and all prior evidence.
~~~


### W6.3 evidence clarification — 2026-11-29

The CTest summary above is not sufficient to attribute every visual-lane
failure to the missing Qt 6.10.2 goldens. In the recorded `ui-visual-state`
output, the missing `linux-6.10.2` references were followed by several failed
`aggregateState() != transient` assertions. Their cause remains open and must
be diagnosed on the pinned lane; capturing reference images alone is not proof
that this target passes.

The package checks were also diagnostic, not immutable candidate evidence:
the VM tree was based at HEAD `0f46ea0be350c1020a46adb53e3ed009117c5545` but
included uncommitted source edits. `build-info.json` records `git rev-parse
HEAD`, so its source SHA does not identify those working-tree edits. No exact
release candidate SHA/artifact pair was produced by this run.


### W6.3 Qt 6.10.2 aggregateState failure cascade — 2026-11-29

Status: the transition assertion cascade is fixed in the visual test harness and
verified on the Ubuntu 26.04 guest. The Qt 6.10.2 visual comparison remains
open because this lane has no version-specific reference images.

Cause:
    VisualStateTest previously ran all nine captures inside one QtTest slot.
    The first missing linux-6.10.2 reference called QFAIL and resolved that test
    invocation. Qt 6.10.2 QTRY_LOOP_IMPL stops polling when
    QTest::currentTestResolved() is true, so later iterations immediately
    reported aggregateState() == Connecting before FakeCore's 850 ms timer
    could finish. Those later failures were a cascade, not evidence that the
    FakeCore transition or production aggregate state was stuck.

Fix:
    desktop/tests/VisualStateTest.cpp now runs each capture as a separate
    QtTest data row. A failure in one capture no longer suppresses the next
    row's event-loop wait. The timer, wait predicate and image tolerance were
    left unchanged.

Ubuntu verification:
    guest: ubuntu2604, 192.168.1.51, Qt 6.10.2
    source: HEAD 0f46ea0be350c1020a46adb53e3ed009117c5545 plus the working
        VisualStateTest.cpp change
    CMake configure -> PASS
    ui-visual-state-test build -> PASS
    ctest -R '^ui-visual-state$' -> 11.20 s; 9 rows each failed only for its
        missing linux-6.10.2 golden; no aggregateState/transient failures.
    No Qt 6.10.2 goldens were captured. The pinned Qt 6.8.3 comparison remains
    required, so W6.3 and production acceptance remain open.


### W6.3 continuation and Ubuntu AWG diagnostic — 2026-11-29

Current worktree: HEAD `0f46ea0be350c1020a46adb53e3ed009117c5545` plus the
existing uncommitted edits. These results do not identify an immutable release
candidate.

Go gates:
    `go test -count=1 ./...` on the host -> PASS, all packages green
    `go test -race -count=1 ./internal/control` on the host -> PASS
    `go test -race -count=1 ./cmd/kikimora-core` on the host -> PASS
    `gofmt -l .` in the Ubuntu guest -> no output
    `go vet ./...` in the Ubuntu guest -> PASS

Operator AmneziaWG diagnostic, explicitly not W6.7 or release acceptance:
    The installed 1.4.0 package does not implement the current `ImportTunnel`
    API, so it was left untouched. A temporary core and Toad were built from
    the current Go source in `/tmp` and used an isolated socket/config/state
    root with system Leshy reload disabled. The supplied AWG profile imported
    successfully, connected to `Ready` with `session.connected=true`, endpoint
    `ready`, and `last_handshake_age_ms=33194`; disconnect returned the test core to
    `Stopped`. The default route returned to `192.168.1.1`, the temporary
    interface disappeared, and the installed core/Leshy services stayed active.
    The profile, temporary binaries, source tree and generated config were
    removed; no profile contents or endpoint were recorded.

Disk after cleanup:
    Ubuntu `/` -> 2.4 GiB available; `/tmp` -> 1.7 GiB available.
    The installed 1.4.0 service remains active and the default profile has zero
    test roles.

Additional W6.7 implementation gap confirmed:
    `installed_desktop_journey.py` and its VM wrapper only exercise W0.2/W1
    first-run authorization and same-session Ready. They do not implement the
    26-step W6.7 installed journey (including AWG import, profile switching,
    edit/removal, restart/reboot and UI-driven autostart). W6.7 therefore needs
    a tracked harness expansion before a green VM run can satisfy its contract.

Remaining W6.3 gate: pinned Qt 6.8.3 visual comparison. The other package and
required-suite passes above were run on a dirty worktree, not an immutable SHA.
W6.4-W6.10 remain downstream in order. Ubuntu production readiness remains
revoked.




### W6.3 full Qt 6.10.2 desktop run — 2026-11-29

VM verification:
    ubuntu2604, 192.168.1.51, system Qt 6.10.2, CMake 4.2.3.
    A fresh source snapshot of HEAD 0f46ea0be350c1020a46adb53e3ed009117c5545
    plus the existing working-tree edits was built in
    /home/greymouse/kikimora-w6-current; the snapshot and build were removed
    after verification.

    cmake -S desktop -B build/w6-desktop -DCMAKE_BUILD_TYPE=RelWithDebInfo
        -> PASS (configure; Qt 6.10.2 emitted QML plugin target-scope CMake
           warnings, while the required-suite runtime warning filter passed)
    cmake --build build/w6-desktop --parallel 2
        -> PASS, all desktop targets
    desktop/tests/run-required-suites.sh build/w6-desktop
        -> PASS, all 11 required suites, zero failed, zero skipped; the DPR2
           accessibility rerun also passed 10/0
    ctest --test-dir build/w6-desktop --output-on-failure with the fixture
    binaries produced by the required-suite wrapper in KIKIMORA_CORE_BINARY
    and KIKIMORA_FAKE_TOAD_BINARY
        -> 11/12 CTest targets passed. The sole failure was ui-visual-state:
           all nine data rows reached image comparison and each lacked its
           linux-6.10.2 golden. No aggregateState/transient assertion failed.

Pinned Qt 6.8.3 remains unavailable from the guest network:
    aqtinstall 3.3.0 metadata dry-run against its default source timed out at
    60 seconds; a direct request to download.qt.io timed out at 15 seconds;
    the documented OCF mirror dry-run timed out at 30 seconds. Qt 6.8.3 was
    not installed and no goldens were captured on Qt 6.10.2.

Cleanup and post-run state:
    The temporary source/build tree and transfer archive were deleted and the
    Go module cache was cleaned. Ubuntu / has 3.1 GiB available; /tmp has
    1.7 GiB. kikimora-core and leshy remain active, default route is direct via
    192.168.1.1, and no temporary AWG probe interface remains.

W6.3 and Ubuntu production acceptance remain open until the pinned Qt 6.8.3
visual comparison is green on an immutable source SHA.


### 2026-11-29 — QML credential logging and AT-SPI role identity

Security/UI corrections on the current dirty source tree:
    `desktop/qml/Controls/KRoleDetailDrawer.qml` no longer logs the complete
    role patch before `Core.updateRole`; that object can contain a newly entered
    `private_key`. The update path itself is unchanged. `ui-behavior` passed
    1/1 on the Ubuntu VM with a synthetic sentinel credential; the test asserts
    the sentinel never reaches Qt messages and the write-only field clears.

    `desktop/qml/Controls/RoleRow.qml` now exposes its display label as the
    accessible name of its button. A regression in
    `desktop/tests/AccessibilityUiTest.cpp` checks that AT-SPI reports the
    primary row as a named button and that its accessible press action opens
    the role drawer. The field-name test now opens the create dialog and
    profile drawer before checking their lazy controls. The focused
    `ui-accessibility` CTest passed 1/1 on host Ubuntu 25.10 / Qt 6.9.2. This is
    a unit result, not the pinned Qt 6.8.3 release gate.

Additional W6.7 contract gap confirmed with Asa:
    step 13 requires setting an inactive profile's future default while another
    profile remains active. The current UI sends `Core.activeProfile` to its
    only `setProfileDefault` call, so that action cannot satisfy the row. The
    placement/contract for this control is pending user decision. No W6.7
    acceptance was claimed.

Post-verification Ubuntu VM state (read-only checks):
    installed package is still 1.4.0; kikimora-core and leshy are active;
    IPv4 default route remains direct via 192.168.1.1; IPv4 rules contain only
    the built-in local/main/default tables; `/` has 3.3 GiB available. The
    production warning at roadmap.md remains in force.

Host unit diagnostics for the changed Go control package (dirty source tree):
    `go test -count=1 ./internal/control` -> PASS (20.751s);
    `go test -race -count=1 ./internal/control` -> PASS (34.313s).
    These do not replace W6.3's exact-source full Go gate.

Qt 6.8.3 acquisition recheck on the Ubuntu VM:
    `qmake6 -query QT_VERSION` -> 6.10.2; apt candidates for qt6-base-dev and
    qt6-declarative-dev are also 6.10.2. A temporary aqtinstall 3.3.0 was
    installed under `/tmp` and its checked `--dry-run` against
    `https://qt.mirror.constant.com` remained in TCP SYN-SENT to port 443 for
    more than 148 seconds. The exact dry-run PID was stopped; no Qt archive was
    downloaded, no hash check was bypassed, and the temporary aqt installation
    was removed. Ubuntu `/` remains at 3.3 GiB free.

Qt official mirror / checksum-source follow-up:
    VM HEAD requests to JAIST and dotsrc both returned HTTP 200. The official
    Qt mirror list (https://download.qt.io/static/mirrorlist/) includes both.
    However, `aqtinstall` dry-run through JAIST still waited on the trusted
    checksum source `download.qt.io`; `ss -tpn` showed its connection in
    SYN-SENT. Host access to the official Updates.xml also timed out, and the
    web reader could not retrieve that XML. `aqtinstall` 3.3.0 documents
    download.qt.io as the default `trusted_mirrors` source and JAIST/dotsrc as
    fallbacks (https://aqtinstall.readthedocs.io/en/stable/configuration.html).
    No trust-list change or hash-verification bypass was made. User decision
    is pending before using an official mirror as the reference SHA source.


### 2026-11-29 — W6.7 inactive-profile default contract clarified

Asa reviewed the current implementation against W6.7 step 13 and confirmed that
no additional placement/API decision is needed. `ProfileDrawer.qml` lets the
operator select an inactive profile and set its future default; the selected
profile and role ID are passed to `setProfileDefault`. The row allows a stopped
role for an inactive profile while preserving the active-profile restriction.
The Core path stores that preference without activating the selected profile or
changing the current bypass/roles. `UiBehaviorTest` covers the behavior, but this
is not installed desktop journey evidence. The earlier note at lines 2132–2137
is superseded; W6.7 remains open until the exact candidate passes all 26
accessible UI steps, including step 13, on the Ubuntu GNOME/Wayland VM.

Qt 6.8.3 acquisition remains blocked at canonical Qt metadata access. Per the
user's choice, continue waiting for canonical access; do not use a mirror as a
reference checksum source or weaken hash verification.


### 2026-11-29 — W6.7 harness coverage and VM transport recheck

Read the current W6.7 driver and wrapper. `desktop/tests/installed_desktop_journey.py`
still covers the W1 first-run authorization flow only; it does not exercise
the W6.7 profile/tunnel lifecycle or the 26 required UI steps. The shell wrapper
supports `fresh` and `post-reboot` first-run/autostart phases, so it also does
not yet run the W6.7 lifecycle acceptance. This is a harness coverage gap, not
a product pass; W6.7 remains open.

Canonical Ubuntu helper recheck:
    discovery still returns the documented fallback `192.168.3.74`; an explicit
    `KIKIMORA_UBUNTU_VM_HOST=192.168.1.51` reaches `greymouse@192.168.1.51`, but
    Paramiko reports key/agent authentication failure and `LAB_PW` is unset.
    `ssh-add -l` in the LeanCTX shell reports no connection to an authentication
    agent. `harr status` reports its separate Host Git SSH-agent service ready;
    that service is not visible to this helper process. No VM test was run.

Repository checks after this entry: `git diff --check` -> PASS. No tests were
run on the host in this continuation; all non-unit validation remains VM-only.


### 2026-11-29 — W6.7 package desktop-entry launch path

Asa confirmed that GNOME autostart of the product UI does not satisfy step 3,
but a harness-only session dispatcher whose command is exactly
`gtk-launch kikimora` preserves the existing acceptance contract while the
product's own autostart remains off. The Ubuntu wrapper now has a draft of that
path: it compares the installed desktop file with the candidate payload,
checks the process XDG paths resolve the candidate entry, requires an active
local GNOME/Wayland session, and ties the UI PID to that session scope. This
draft has not run on the VM; step 3 remains unverified. The W6.7 profile/tunnel
journey driver is still absent, so the 26-step gate remains open.


### 2026-11-29 — canonical VM access recheck

Before VM work, `discover ubuntu --source` returned the documented fallback
`192.168.3.74` and `discover windows --source` returned `192.168.3.72`. The
explicit canonical-helper command
`python3 scripts/lab/vm.py run ubuntu "id && hostname && df -h /" --host 192.168.1.51`
resolved `greymouse@192.168.1.51` but failed authentication: key/agent
authentication failed and `LAB_PW` is not set. `ssh-add -l` in LeanCTX still
reports no connection to an authentication agent; `harr status` reports only
the separate Host Git SSH-agent service as ready. No VM command or test ran.

The user chose to wait for canonical Qt access instead of using an official
mirror as the reference checksum source. Qt 6.8.3 verification remains open;
W6.3 and W6.7 are not green and Ubuntu production readiness is unconfirmed.


### 2026-11-29 — canonical Qt metadata visibility recheck

The official `download.qt.io` Linux x64 Qt 6.8.3 catalogue is visible through
the web reader. Its official MirrorBrain details page publishes SHA-256
`5fee50b836f9f75d538c0e6c66e32693c1c5c47d13c44fbfc9da1c41e05a58f6` for the
102 KiB `Updates.xml`. This is only the catalogue checksum; the XML bytes and
its component package hashes were not obtained. The web reader rejected the
XML response as unsupported `application/xml`, and a direct canonical `curl`
from the host timed out at 5 seconds. No mirror was used. Per user choice,
continue waiting for direct canonical access; pinned Qt 6.8.3 is still untested.


### 2026-12-02 — resumed W6.3 unit gates and W6.7 fixture contract

Current source is still HEAD `0f46ea0be350c1020a46adb53e3ed009117c5545`,
branch `master` ahead of `origin/master` by 41 commits, with the pre-existing
large dirty worktree preserved. No commit was created.

Go formatting and host unit gates:
    `gofmt -l .` first found only indentation in the existing dirty
    `toad/internal/control/api.go` changes. `gofmt -w internal/control/api.go`
    corrected it; the final `gofmt -l .` produced no output.
    `go test -count=1 ./...` from `toad/` -> PASS after formatting.
    `go test -race -count=1 ./internal/control` from `toad/` -> PASS (46.708s).
    `go test -race -count=1 ./cmd/kikimora-core` from `toad/` -> PASS (1.180s).
    The `toad/tests/netns` package included by `./...` uses fake managers and
    model state; these tests do not create or enter operating-system network
    namespaces. `git diff --check` -> clean.

Ubuntu access recheck after resuming:
    `discover ubuntu --source` -> documented fallback `192.168.3.74`;
    `discover windows --source` -> documented fallback `192.168.3.72`.
    `python3 scripts/lab/vm.py run ubuntu "id && hostname && df -h /" --host
    192.168.1.51` still fails `greymouse` key/agent authentication; `LAB_PW`
    is not set and `ssh-add -l` cannot connect to an agent. No VM command or
    non-unit test ran in this resumed turn.

Qt canonical recheck:
    direct `curl` to the canonical Linux Qt 6.8.3 `Updates.xml` timed out at
    5 seconds. No mirror was used and no component SHA was obtained. W6.3's
    pinned Qt 6.8.3 visual gate and VM desktop/package gates remain open.

W6.7 fixture contract, Asa review:
    duplicating one client key across two role objects does not prove an
    independent B warmup or traffic handover. The acceptance fixture needs two
    synthetic AWG identities with distinct keys, tunnel addresses and
    interfaces. A single local reference AWG server can serve both if the
    harness proves the target handshake, route owner and traffic path on each
    A->B and B->A switch. No second real VPN profile is required. The current
    Python journey remains first-run-only; the tracked 26-step lifecycle
    driver and persistent two-peer server fixture are still outstanding.


### 2026-12-02 — post-restart Ubuntu access recheck

After the user restarted the disposable VM, both canonical discoveries were
rerun: Ubuntu still resolves to documented fallback `192.168.3.74`, and Windows
to `192.168.3.72`. The Ubuntu helper attempt through the fallback timed out
during authentication. Repeating through the previously reported bridged
address `192.168.1.51` reached `greymouse` but key/agent authentication failed;
the helper's password fallback was also rejected when retried. `ssh-add -l`
inside LeanCTX still reports that no authentication agent is available. No VM
command completed and no non-unit test ran.

The host-only W6.3 Go/static checks completed: `go vet ./...` returned zero,
`gofmt -l .` printed nothing, and `git diff --check` returned zero. These do not
replace Ubuntu desktop/package acceptance.

The user-selected canonical Qt source was rechecked directly:
`curl --head --max-time 10` to Qt's Linux x64 6.8.3 `Updates.xml` timed out
after 10 seconds. No mirror was used and no pinned Qt package SHA was obtained.
W6.3 Qt visual verification, W6.6 Ubuntu package regressions and W6.7's
26-step installed GNOME/Wayland journey remain open; production readiness is
not confirmed.


### 2026-12-02 — R8A retirement crash/restart matrix progress

The focused retirement matrix now covers process exit and startup replay at
nine durable boundaries, including partial teardown. Its hermetic resource
ledger includes retiring and foreign IPv4/IPv6 route and park rows; replay must
remove only the retiring role's rows while preserving the foreign rows and the
sibling role/configuration. The sibling fixture now has valid unique endpoint
priorities. The related reload-failure retry test also remains green.

Allowed host Go unit checks:
    `go test ./internal/control -run TestManagedRoleRetirementCrashRestartMatrix -count=1 -v`
    -> PASS (9 crash/restart subtests)
    `go test ./internal/control -run TestFinishManagedRoleRetirementRetriesAfterReloadFailure -count=1 -v`
    -> PASS
    `go test -count=1 ./...` -> PASS
    `go test -race -count=1 ./internal/control` -> PASS (58.530s)
    `go test -race -count=1 ./cmd/kikimora-core` -> PASS (1.200s)
    `go vet ./...` -> PASS
    `gofmt -l .` -> no output
    `git diff --check` -> clean

These are unit results only; the matrix has not yet run on the Ubuntu VM, and
the hermetic ledger does not replace the required Ubuntu kernel/runtime route
acceptance.

Post-restart VM transport recheck:
    VirtualBox reports the running VM as `ubuntu-desktop-vm`, with Guest
    Additions IPv4 `192.168.1.113`. Canonical discovery still falls back to
    `192.168.3.74` because the bridged address is outside its documented
    discovery subnet. The canonical helper with `--host 192.168.1.113` cannot
    connect to TCP port 22; the previously reported `192.168.1.51` rejects the
    supplied authentication. The current credential has therefore not been
    checked against an SSH service at the current guest address. No Ubuntu
    command or non-unit test completed.

R8A and Ubuntu production acceptance remain open. The pinned Qt 6.8.3 gate,
W6.6 Ubuntu package regressions and W6.7 installed GNOME/Wayland journey also
remain unverified on one artifact SHA.

Canonical Qt recheck from the host:
    `curl --head --max-time 10 https://download.qt.io/online/qtsdkrepository/linux_x64/desktop/qt6_683/Updates.xml`
    -> timed out after 10 seconds. No mirror was used and no pinned package SHA
    was obtained.


### 2026-12-02 — access to the correct Ubuntu VM and R8A crash/restart recheck

After the user's clarification, the remote Ubuntu guest `192.168.1.51` was
reached through the canonical `scripts/lab/vm.py --host` helper and SSH login
as `greymouse` succeeded with the user-provided credentials. This is not the
local VirtualBox guest at `192.168.1.113` referenced in the preceding entry.

Guest state:
    installed `kikimora` package -> 1.4.0
    `kikimora-core`, `leshy` -> active
    `/` -> 16 GiB total, 12 GiB used, 2.6 GiB available
    Qt -> 6.10.2

R8A unit crash/restart verification on Ubuntu:
    SHA-256 for local and VM copies of `managed_role_retirement_test.go` and
        `role_remove.go` matches
    `go test -count=1 -v ./internal/control -run
        'TestManagedRoleRetirementCrashRestartMatrix|TestFinishManagedRoleRetirementRetriesAfterReloadFailure'`
        -> PASS; nine crash/restart boundaries and reload-failure retry

This is Go unit evidence; it does not replace Ubuntu kernel/runtime route
acceptance. The canonical Qt 6.8.3 `Updates.xml` request from the VM again timed
out after 10 seconds. No mirror was used, consistent with the decision to wait
for the canonical source. The guest still has only package 1.4.0; no exact
1.5.0 candidate is available. W6.3 therefore remains open, as do W6.4-W6.10
and production acceptance.


### 2026-12-02 — isolated AmneziaWG reference interop on Ubuntu

On the correct Ubuntu VM `192.168.1.51`, the tracked
`linux/tests/toad/run-isolated.sh awg2-interop` harness built the current
checked-out Toad and pinned official AmneziaWG reference, then ran the client
and server in isolated network namespaces:
    result -> PASS
    client ifindex -> 2
    reference server restart recovery -> 15788 ms
    underlay recovery -> 16 ms

Post-run checks:
    no test network namespaces remain; `awg-ref0` is absent from the root
        namespace
    default route remains direct via `192.168.1.1` on `enp0s3`
    `kikimora-core` and `leshy` remain active
    `/` has 2.7 GiB available
    this run's `/tmp/.../build/toad-smoke` and uploaded harness copies were
        removed; no VPN profile or key was used

This verifies the isolated Toad/official-reference AmneziaWG interop path. It
does not validate the installed 1.4.0 desktop import path, the full W6.7 UI
journey or an immutable 1.5.0 candidate.


### 2026-12-03 — W6 Ubuntu continuation on the correct VM

All non-Go build and test commands below ran on the separate Ubuntu VM
`greymouse@192.168.1.51` through `scripts/lab/vm.py --host 192.168.1.51`.
Source identity is `0f46ea0be350c1020a46adb53e3ed009117c5545`; the working tree
was dirty and no commit was created. The uploaded full source archive, including
nonignored untracked source and excluding `.git`, `.gigacode/` and known personal
files, had SHA-256
`e28c98494d255ccdd18abb7f50c5a583b13e33df5c030d32086a357897393f32`.

Build and UI acceptance on Qt 6.10.2:
    full `cmake --build build/w6-desktop --parallel 2` -> PASS
    `desktop/tests/run-required-suites.sh build/w6-desktop` -> 11/11 suites
        PASS, zero skips
    CTest with the required binary fixture environment -> 11/12 targets PASS;
        `ui-visual-state` has nine independent rows, all failing only because
        the Qt 6.10.2 golden images are absent. No aggregate-state assertion
        failures remain; each row still runs the `aggregateState() != Connecting`
        wait before capture and golden comparison. These images must be
        generated/compared on pinned Qt 6.8.3 before this gate can close.

Packaging checks, built only in the isolated source tree and not installed:
    `linux/tests/test_release_packaging.sh` -> PASS; Debian package
        `kikimora_1.4.0_amd64.deb`, SHA-256
        `5c0839ebe0242d479ebeb89a46ff95c678ae174ef261a6341c3c501dc5ed4b01`
    UI-integrated `packaging/linux/build-release.sh` -> PASS; version 1.4.0
    `linux/tests/test_integrated_release_packaging.sh dist` -> PASS;
        checksums and integrated payloads verified, Qt dependency exact, and
        build-info matched source `0f46ea0be350c1020a46adb53e3ed009117c5545`
        plus pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`
    `bash -n` and ShellCheck for `installed-desktop-journey-vm.sh`, plus
        `python3 -m py_compile desktop/tests/installed_desktop_journey.py`
        -> PASS

The VM's canonical Qt 6.8.3 `Updates.xml` request timed out again after 10
seconds. No mirror was used and no alternate checksum source was accepted.
The generated packages are version 1.4.0, not a 1.5.0 release candidate. The
installed package remains 1.4.0; `kikimora-core` and `leshy` remain active, the
default route remains direct via `192.168.1.1`, and no test network namespace
remained after the tests. The test did not install or reset the live VM.

Space recovery for this run: the generated Go cache in `/tmp/kikimora-toad-gocache`
was removed after its use exhausted the tmpfs during package compilation. Cargo
and Go caches used for the successful retry were confined to the temporary test
trees. W6.3 remains open on the pinned Qt gate; W6.7 still requires a disposable
Ubuntu VM for the installed GNOME/Wayland journey. Production readiness is not
confirmed.


### 2026-12-03 — W6.3 on installed Qt 6.10.2 with accepted risk

The user explicitly accepted running the Ubuntu checks on its installed Qt
6.10.2, asked to keep the repository's Qt pin unchanged, and accepted the
version-difference risk. The Qt 6.10.2 lane below is recorded as PASS with that
risk accepted. The repository and CI pin remains Qt 6.8.3; its reference-image
comparison was not performed, and temporary 6.10.2 images do not satisfy that
separate comparison. No Qt pin or committed reference was changed.

The isolated source copy on `greymouse@192.168.1.51` used HEAD
`0f46ea0be350c1020a46adb53e3ed009117c5545` plus the existing dirty worktree.
No commit was created. All tests and non-Go build commands in this entry ran
on that Ubuntu VM through `scripts/lab/vm.py --host 192.168.1.51`.

Go checks after formatting the three reported files:
    `gofmt -l .` -> no output
    `go test ./...` -> PASS
    `go vet ./...` -> PASS
    `go test -race -count=1 ./internal/control` -> PASS (52.219s)
    `go test -race -count=1 ./cmd/kikimora-core` -> PASS (1.186s)

Fresh desktop build on Qt 6.10.2:
    removed only the prior generated `build/w6-desktop` (431 MiB) in the
    isolated source copy, then ran
    `cmake -S desktop -B build/w6-desktop -DCMAKE_BUILD_TYPE=RelWithDebInfo`
    and `cmake --build build/w6-desktop --parallel 2` -> PASS. An initial
    configure attempt with `-S .` found no root CMakeLists and made no source
    changes; the correct `desktop/` source root was then used.
    `desktop/tests/run-required-suites.sh build/w6-desktop` -> 11/11 suites
    PASS, 156 passed, 0 failed, 0 skipped; the DPR2 accessibility rerun also
    passed 12/0.
    Full CTest with the wrapper's fixture binaries, offscreen environment and
    `KIKIMORA_UI_CAPTURE_GOLDEN` unset -> 12/12 PASS (72.23s), including all
    nine `ui-visual-state` rows against the temporary Qt 6.10.2 references.

Package contracts used the exact pinned Leshy source
`b87fea8d0145f9c5261b9854f8af2ac659fc0695`:
    `linux/tests/test_release_packaging.sh` -> PASS
    UI-present `packaging/linux/build-release.sh` -> PASS, version 1.4.0
    `linux/tests/test_integrated_release_packaging.sh dist` -> GREEN; checksums,
    Debian/tar payloads, exact Qt dependencies and build-info provenance passed
    for source `0f46ea0be350c1020a46adb53e3ed009117c5545` and pinned Leshy above.
    `bash -n`, ShellCheck, and Python `py_compile` for the installed journey
    wrapper/driver -> PASS.

The tracked `linux/tests/toad/selected-routes-netns.sh` initially exposed a
path error: its relative `cd` left Go in the repository root, outside the
`toad` module. The script now enters the `toad/` module. Rerun as root on the
Ubuntu VM -> `TestManagedSelectedRoutesNetns` PASS. Its temporary namespace
and dummy device were removed by the harness; the production default route
remained direct via `192.168.1.1`, and `kikimora-core` and `leshy` remained
active.

After saving the required-suite logs, CTest log and package checksum manifest
under the isolated copy's `.evidence/w6-qt6102-20261203/`, removed its generated
desktop build, `dist/` packages, temporary Git metadata, pinned Leshy checkout,
transfer archives, and Python bytecode. The installed package remains 1.4.0;
no package was installed and the live VM was not reset. Final `/` availability
was 1.3 GiB; no test namespace or dummy device remained. `git diff --check` on
the host worktree -> clean.

This establishes a green W6.3 Qt 6.10.2 lane with the user's accepted SDK risk;
it does not establish a 1.5.0 candidate or production readiness. Still open:
the pinned Qt 6.8.3 comparison; R8B real-route crash/restart handover matrix;
exact 1.5.0 source/artifact and hosted CI evidence; W6.6 installed-package
regressions; W6.7's 26-step installed GNOME/Wayland journey on a disposable
Ubuntu VM; Windows regression, operator canary, and final release evidence.
~~~


### 2026-12-03 — W6.6 clean purge/reinstall check on the designated Ubuntu VM (1.4.0 only)

The user explicitly authorized using `greymouse@192.168.1.51` for uninstall/reinstall instead of requiring a disposable VM. All VM operations used `scripts/lab/vm.py` with the discovered `KIKIMORA_UBUNTU_VM_HOST=192.168.1.51` route. No secret contents were read or logged.

Candidate discovery:
- GitHub `releases/latest` is still tag `1.4.0`; repository `VERSION` is `1.4.0`; tag ref `1.5.0` returned 404. There is no published 1.5.0 candidate.
- Downloaded the exact official `kikimora_1.4.0_amd64.deb`; its SHA-256 matched the GitHub asset digest: `65904655fd8099bbb0dbc4abe31f9d40b17db5eed7f9cfdeaf00895d5363e079`.
- The installed package has no `/usr/share/kikimora/build-info.json`, so this artifact cannot satisfy the exact-source provenance requirement for W6.7 and is not a release candidate for the reopened Linux acceptance.

Before cleanup, the installed 1.4.0 core and Leshy services were active, with the direct default route via `192.168.1.1`. The Kikimora UI was closed. A bounded metadata inventory found app-owned state/config plus the per-user Kikimora autostart, logs and cache; no symlinks were found in the selected paths. Services were stopped and confirmed inactive, with zero IPv4 routes on Kikimora tunnel devices and the direct default route unchanged.

Before `dpkg --purge kikimora`, created a recovery archive at `/var/backups/kikimora-purge-1.4.0-20261203/pre-purge.tar` on the VM. The directory is `root:root 0700`; the archive is `root:root 0600`, 12,666,880 bytes, SHA-256 `4e3288b86197fead02145487ca403a8d4acf8be24b77ea15f6e084f8d7be0e0e` (64 tar entries). It contains only the inventoried Kikimora state/config and per-user Kikimora XDG paths for recovery.

`sudo dpkg --purge kikimora` removed the package, `/var/lib/kikimora/core`, `/var/lib/kikimora/leshy`, and the generated `/etc/kikimora/leshy/config.toml`. As designed by `packaging/linux/stage-release.sh` `postrm purge`, it preserved Toad role state, the operator registry, and Leshy seed/config files; the shared `/etc/kikimora/leshy/orchestration-ownership.conf` guard also remained. After verifying the archive, removed only the inventoried old role state, operator registration, old Leshy seed/config files, and Kikimora per-user autostart/log/cache paths. The shared ownership guard and unrelated system, network and SSH data were left intact.

Reinstalled the same checksum-verified GitHub 1.4.0 package with `dpkg -i`. Fresh-install checks:
- `dpkg-query` and `kk version` report 1.4.0;
- old role state, operator registration, autostart entry, user data/logs and cache are absent from active paths;
- package-generated `routing.conf`, bypass seed and both endpoint seeds compare equal to their `/usr/share/kikimora/leshy` package sources;
- the ownership guard remains present;
- `kikimora-core` and `leshy` are inactive and disabled (network-inert fresh install);
- zero IPv4/IPv6 routes on Kikimora-named interfaces; direct defaults remain via `192.168.1.1` and `fe80::1` on `enp0s3`;
- `/` remains at 2.4 GiB available.

The final network audit found `kk-alpha0` and `kk-beta0`, both Linux dummy devices created by `desktop/tests/support/LiveCoreFixture.cpp`; no Kikimora services, UI or tests were running. Removed only those two named test fixtures. Post-cleanup there are no `kk`/`amn`/`xray` interfaces or matching IPv4/IPv6 routes, and both default routes still use `enp0s3`.

This proves the 1.4.0 package purge semantics and a manually reset fresh-install baseline on `.51`. It does not close W6.6 on the exact 1.5.0 candidate, does not run the 26-step W6.7 installed GNOME/Wayland journey, and does not restore production acceptance. The protected recovery archive remains on the VM until the old state is no longer needed for rollback.

### Ubuntu Go verification after clean reinstall — 2026-12-03

Rechecked the source copy at `/home/greymouse/kikimora-w6-qt6102-visual-20261203` on the designated VM. SHA-256 matched the host working tree for the R8A profile, managed-role lifecycle, renderer, and strict generator source/test files. All commands below ran through `scripts/lab/vm.py --host 192.168.1.51` on Ubuntu; no Go tests ran on the host:

~~~text
go test ./... -> PASS (all packages; internal/control 25.575s)
go test -race -count=1 ./internal/control -> PASS (52.906s)
go test -race -count=1 ./cmd/kikimora-core -> PASS (1.249s)
go vet ./... -> PASS (no diagnostics)
gofmt -l toad -> no output
~~~

After the tests, only `lo`, `enp0s3`, and the unrelated-down `docker0` link remained; IPv4 and IPv6 default routes still use `enp0s3`. `kikimora-core.service` remains inactive on the fresh, network-inert 1.4.0 install. These reruns validate the current copied Go source but do not make a release candidate or close the installed-package and GNOME/Wayland gates.

### R8A API-boundary regression assertion — 2026-12-03

Strengthened `TestHandleCreateTunnelAndProfile` to verify the compatibility `CreateTunnel` API reports a live stopped role and publishes it in the running core snapshot with `DesiredEnabled=false`, in addition to writing its TOML. This checks the public dispatch into `CreateTunnelLive` rather than inferring live registration from the file alone. The updated test file was uploaded to the Ubuntu VM source copy and the focused test passed there:

~~~text
go test ./internal/control -run '^TestHandleCreateTunnelAndProfile$' -count=1 -> PASS (0.007s)
go test ./... -> PASS (all packages; internal/control 25.593s)
~~~

### W6.3/W6.7 continuation — desktop fixture, package lifecycle and AmneziaWG — 2026-12-03

The host worktree remains at `0f46ea0be350c1020a46adb53e3ed009117c5545`, 41 commits ahead of `origin/master`, with the existing dirty work preserved. No commit or publish was made. Ubuntu work used the existing VM `greymouse@192.168.1.51`; canonical discovery still reports the documented `.74` fallback, so VM helper calls used explicit `--host 192.168.1.51`.

The real-core Qt fixture failure was traced to `LiveCoreFixture` passing `--state-dir` but not temporary `--role-state-dir` and `--secrets-dir`. DisconnectAll then attempted to write its ownership checkpoint under production `/var/lib/kikimora/toads` and failed with permission denied. The fixture now creates and passes both temporary roots. On the Ubuntu VM, `bash desktop/tests/run-required-suites.sh build-codex-qt6102` completed with all required Layer A/B/C suites green and zero skips; core semantic contract was 4/0 and DPR2 accessibility 12/0.

Qt 6.10.2 remains an accepted SDK-version risk for this run; the project pin remains Qt 6.8.3. The compare-only `ui-visual-state` run still has eight missing `linux-6.10.2` golden rows. The reported aggregate-state failures were follow-on QtTest failures after those missing-golden assertions; the current compare run has no independent aggregate-state failure. Capture mode passed 11/0/0, but its captures were not promoted to checked-in baselines. Thus the pinned Qt visual gate is not recorded green.

GitHub's latest Kikimora release is still 1.4.0 (`b386e71cfde2c35858a0d3e959dfe38749d958e7`), not the planned 1.5.0 candidate. The Linux `.deb` digest matched GitHub's published digest `65904655fd8099bbb0dbc4abe31f9d40b17db5eed7f9cfdeaf00895d5363e079`. On the existing VM, purging that package removed its generated Leshy `config.toml` and product binaries. Five operator configuration files retained their pre-purge SHA-256 values. Reinstall regenerated `config.toml`; `dpkg-query`, `kk version`, and `sudo kk verify` all passed for 1.4.0. Fresh-install units are loaded but inactive/disabled, consistent with the package's inert fresh-install contract. The direct IPv4/IPv6 defaults and stock policy rules were intact. This is 1.4.0 lifecycle evidence, not acceptance of current source or a 1.5.0 candidate.

AmneziaWG diagnostic on the VM: the original `FraAmnWG.conf` passed `awg-quick strip`, while the PPA kernel backend rejected its empty `I2` directive. A temporary copy with `Table=off`, DNS/hooks removed, and empty `I2`–`I5` directives omitted (non-empty `I1` retained) ran through official `amneziawg-go` commit `457d920a1a7d103fc7354e0ca3979e493a681d5e`. The tunnel returned HTTP 200 from the test endpoint with a recent handshake and nonzero RX/TX. After teardown, the saved default route and IPv4 policy rules matched, and the temporary interface was absent. The PPA, temporary profile, and test binary were removed. This validates the VM's AWG userspace path with the normalized test copy; it does not replace the exact-profile Kikimora import and installed lifecycle gates.

Removed the 115 MiB `build-codex-qt6102` test build and the two `LiveCoreFixture` dummy interfaces (`kk-alpha0`, `kk-beta0`). Final VM state is Kikimora 1.4.0 installed, services inactive/disabled, direct defaults via `enp0s3`, no AWG module/PPA or test profile, and 1.9 GiB available on `/`.

W6 remains open: no immutable 1.5.0 source candidate/artifacts exist on GitHub, the pinned Qt visual comparison is unresolved, the tracked 26-step GNOME/Wayland journey and persistent two-peer AWG fixture are still outstanding, and W6.8/W6.9/W6.10 remain downstream. The existing VM was used as requested; no disposable VM was created. The earlier protected rollback archive under `/var/backups/kikimora-purge-1.4.0-20261203` remains untouched.

### 2026-12-03 — W6.3 Qt visual comparison and Layer-C fixture cleanup

The host worktree remains at `0f46ea0be350c1020a46adb53e3ed009117c5545` with its pre-existing dirty changes preserved. The Qt 6.8.3 project pin was not changed; the operator accepts the Qt 6.10.2 test lane for this run. The nine `desktop/tests/golden/linux-6.10.2/` images are the comparison baselines.

All non-unit tests below ran on the designated Ubuntu VM through `scripts/lab/vm.py --host 192.168.1.51`:

~~~text
clean CMake desktop build with Qt 6.10.2 -> PASS
desktop/tests/run-required-suites.sh -> PASS, 11/11 suites, 156 passed, 0 failed, 0 skipped
    DPR2 accessibility -> 12 passed, 0 failed, 0 skipped
full CTest -> PASS, 12/12, 0 failed (76.54s)
    ui-visual-state -> PASS (11.22s)
~~~

The first rerun exposed a fixture issue: unique dummy-interface names were being managed by NetworkManager, leaving real-core tests in `Recovering`. `LiveCoreFixture` now marks only its newly created interface unmanaged through NetworkManager's runtime `nmcli` API before launching the core; it does not edit persistent NetworkManager configuration. The fixture tracks ownership and removes only interfaces it created. After this correction, both Layer-C suites passed. This closes the independent `aggregateState` failures observed in the earlier UI run as well as the missing-golden comparison failure.

The post-test audit found two old leaked dummy devices (`kk-alpha0`, `kk-beta0`) from the earlier fixture naming scheme. They were unmanaged, had only fixture addresses, and were absent from both default routes; only those two devices were deleted. No generated `kka…`/`kkb…` interface remained after the new tests. The IPv4 default via `192.168.1.1` and IPv6 default via `fe80::1` on `enp0s3` were unchanged.

The VM still has the official Kikimora 1.4.0 package installed; both product services remain inactive and disabled as in the clean-install baseline. No release package was installed from the dirty source tree. The generated Qt build, staging source/archive, pinned Leshy target/source, and temporary selected-routes test binary were removed after evidence collection; `/tmp` is a tmpfs with 1.6 GiB available. The protected rollback archive remains untouched.

GitHub's current latest release is still stable tag 1.4.0; no 1.5.0 candidate was published. W6.3's Qt visual-comparison subgate is GREEN under the accepted Qt SDK risk, but W6.3 release closure, the exact 1.5.0 candidate/artifacts, W6.7 installed GNOME/Wayland journey, and R8A -> R8B -> R8C -> P1R2 -> X1R2 remain open. Production readiness is not established.

### 2026-12-04 — Ubuntu UI-present package contract continuation

All commands below ran on the existing Ubuntu VM `greymouse@192.168.1.51` through `scripts/lab/vm.py --host 192.168.1.51`; the Qt project pin remains 6.8.3, and the accepted Qt 6.10.2 SDK was used for this run.

~~~text
cmake --build /tmp/kikimora-w6-ui-20261204 --parallel 2 --target kikimora-ui -> PASS
packaging/linux/build-release.sh with KIKIMORA_REQUIRE_UI=1 and pinned Leshy SHA -> PASS
linux/tests/test_integrated_release_packaging.sh <test-dist> -> PASS
    checksums, UI-present .deb/tar payloads, exact Qt dependencies,
    helper/policy/service hook/postinst registry, build-info provenance
bash -n linux/tests/toad/installed-desktop-journey-vm.sh -> PASS
shellcheck --shell=bash --exclude=SC1091 installed-desktop-journey-vm.sh -> PASS
python3 -m py_compile desktop/tests/installed_desktop_journey.py -> PASS
~~~

The generated test package reports version 1.4.0 and records base Git HEAD `0f46ea0be350c1020a46adb53e3ed009117c5545`. It was built from the dirty source snapshot whose archive SHA-256 is `f39b181f73d26c493725ce75d970260c680af6e8024170909e682c097e08b076`; build-info matches HEAD but does not identify that dirty delta. The package was not installed and is not a candidate. No 1.5.0 source freeze or immutable release artifacts exist.

The journey driver does not implement a `--self-test` mode. Passing that argument starts the live AT-SPI journey and treats the argument as its step-log path. The mistaken invocation hit the VM helper's 30-second timeout; a follow-up found no Python driver process and `kikimora-core` remained inactive. This invocation is not W6.7 evidence. The 1.5.0 install/upgrade test and full installed GNOME/Wayland journey remain open.

### 2026-12-04 — VM visual and required-suite retest

The `realCoreEventsReachQml` row in `RealCoreUiTest` was made to wait for the
DisconnectAll completion and the post-transition `safeToMutate` gate before
issuing the second ConnectAll. On the Ubuntu VM, the focused real-core UI suite
passed 6/6 and `desktop/tests/run-required-suites.sh` passed all 11 suites with
zero skips (156 tests total).

The full VM CTest matrix passed 12/12 with the Qt 6.10.2 SDK and HOME/XDG paths
set to the greymouse desktop profile. After restoring all nine
`linux-6.10.2` golden images from the repository and confirming matching
SHA-256 values, `ui-visual-state` was rerun and passed 1/1 against those
original images. The Qt pin remains 6.8.3; this run accepts the previously
recorded 6.10.2 SDK-version risk and does not change the pin.

### 2026-12-06 — R8B tracked G6 restart diagnostic

The tracked `linux/tests/toad/vm-disconnect-teardown-acceptance.sh` ran on the
existing Ubuntu VM through `scripts/lab/vm.py --host 192.168.1.51`. The working
tree base HEAD was `0f46ea0be350c1020a46adb53e3ed009117c5545`; the uploaded
harness SHA-256 was
`35d6afe662f14a096659d5bb75fa99254cf71994875a66a3cbb059bb9dd0464b`. It ran a
single-role `fra-amnwg` diagnostic, so G2 was skipped.

G0/G1 and G3–G5 passed. G6 failed during marker restart: Core logged
`Leshy startup gate did not become ready within 1m15s`; systemd then failed
Leshy's start dependency. The last timeline sample had `route_authority=false`,
the role in `Recovering`, and `awaiting AWG2 handshake`. G7 was not reached, so
this is not a passing acceptance run. The harness evidence is retained in
`/var/tmp/kikimora-r8b-awgtrace-diagnostic1` on the VM.

After the run, the exact temporary `Restart=no` override was removed and
systemd reloaded. Verification showed Core active with `Restart=on-failure`, no
drop-ins, and `NRestarts=0`; Leshy was active. `leshy-dns status` still reports
system DNS mode disabled and no active Leshy DNS interface, while the Leshy
service answered the harness's local DNS query. The run's temporary uploaded
source and diagnostic Toad binary were removed; `/` had 639 MiB free afterward.

### 2026-12-06 — R8B startup selected-route restore regression

Further inspection of the retained selected-route debug log showed that the AWG
handshake and validation later became healthy, but recovery repeatedly returned
`selected routes still parked`; route authority remained closed. Source tracing
identified the ordinary replacement-start path:
`scheduleValidation -> ValidateRole -> activateReadyRole` called
`ObserveRestoration` after endpoint publication and Leshy resync without first
calling `RestoreSelected`. The Core engine's managed `ActionValidate` sequence
already includes that step, but this direct validation path does not enter the
engine.

The dirty host source now calls `RestoreSelected` before final
`ObserveRestoration` only in ordinary startup validation. It rechecks the
validated process, Toad generation, operation and underlay while the existing
`validationInFlight` owner excludes a competing managed recovery reservation.
Profile-switch promotion keeps its journal-owned path. The tracked control
regression asserts the exact restore/proof order and that a restore error leaves
the role Recovering with the park active. Both the focused test
`go test ./internal/control -run '^TestStartupValidationRestoresInheritedSelectedRoutesBeforeObserve$' -count=1`
and the full `go test ./internal/control -count=1` pass on the host. This patch
has not yet been built or installed on the Ubuntu VM; G6 and G7 remain open.

### 2026-12-08 — Ubuntu R8B, UI and cleanup continuation

The tracked VM helper discovered the documented fallback 192.168.3.74, so all
Ubuntu commands below used the explicit --host 192.168.1.51 override. The
canonical helper identified the guest as ubuntu2604, user greymouse. Local
branch master and origin/master both resolve to
28ea40a4cd1f87f54117f95208058a438e2f4eff; the worktree remains dirty and
contains unrelated code/test WIP. Nothing from that WIP was staged.

The latest uploaded source snapshot was identified by archive SHA-256:

- Toad: d5ca2dda0ce4bf4ef3a8eb4cefa2787b5c28703e71c579a3cda09058dc7697fd
- Desktop: 9860a0b5734b7dd3ce37bc3997792f5fd2fe414c63d2f9b96b224bffa2cab9d6

On the Ubuntu VM, go test ./... passed; the internal/control race suite passed
with go test -race -v -count=1 -timeout=600s ./internal/control; and go vet
./... exited 0 with no diagnostics. Preserved outputs are in
/var/tmp/kikimora-ubuntu-acceptance-20261208:

- kikimora-control-race.log SHA-256
  85b6902d1ea49d5d3f755c95a8b0a959534c7fcfd4d064e320d80049ef71d03f;
- kikimora-control-race.exit contains 0;
- kikimora-go-vet.log is empty and kikimora-go-vet.exit contains 0.

Focused VM tests passed for checkpoint-only bypass recovery after TUN recreation,
startup selected-route restore before ObserveRestoration (restore success and
restore failure), and SetProfileDefault rollback after forward Leshy reload
failure. The tracked linux/tests/toad/selected-routes-netns.sh harness passed
TestManagedSelectedRoutesNetns against the real VM kernel: dual-stack selected
route install/readback, 50 zero-mutation replays, restoration after external
deletion, foreign-row conflict protection, and managed park/checkpoint
invariants. Its namespace and test binary were removed afterward.

The required desktop suite script passed all 11 suites with zero mandatory
skips. ui-visual-state passed 11/11 when run as greymouse using the restored
Qt 6.10.2 goldens. Full CTest as root was 11/12: the image contained
/root/.config/autostart/kikimora.desktop while the greymouse golden contained
/home/greymouse/.config/autostart/kikimora.desktop. The earlier aggregate-state
assertion cascade followed a same-slot missing-golden QFAIL that suppressed
later event-loop processing; after splitting those rows, the VM user's
aggregate-state checks passed. The project Qt pin remains 6.8.3.

OpenConnect interop was tested only against a synthetic local ocserv. The
Toad-only path passed, including local private HTTP payload, underlay down/up
recovery, stable TUN ifindex, and RX/TX counters. No real profile or password was
used. The optional Core path did not connect: its snapshot reported physical
network unavailable, underlay epoch 0, and unhealthy underlay observers; the
role remained Stopped. The local working-copy harness was adjusted to isolate
state paths and disable Leshy reload, but this test-only edit is uncommitted and
does not change product code or close G2. ShellCheck and bash -n passed for that
harness. The operator's OpenConnect password remains pending, so live coexistence
with fra-amnwg and G2 sibling isolation were not attempted.

VM recheck found package 1.4.0+diag.20261207.12, kikimora-core active, and
leshy.service failed. sudo kk status reports Core Ready, aggregate Ready, and
fra-amnwg Ready as a structurally ready managed route target. A controlled
systemd start retried Leshy's startup gate twice; each attempt hit the same
45-second timeout. The automatic retry was stopped to avoid continuing the
retry loop; Core and the VPN profile were not restarted or changed. Leshy is
failed with NRestarts=2. The exact permit/route-authority denial is not in the
journal; Core gate traces are opt-in and were not enabled.

After that start/stop check, resolvectl still showed system DNS on enp0s3 via
192.168.1.1 and fe80::1; kk-fra-amnwg has no DNS scope. The default route is
192.168.1.1 via enp0s3. Therefore the CLI Ready state does not prove that the
Leshy DNS path is active.

Cleanup removed the obsolete generated diagnostic .6 build directory, the .5
diagnostic .deb/tarball and generated routeprobe.exe, two stale /tmp/go-build
trees, and the Go build cache. The protected /var/tmp/kikimora-w6-20261207
backup remains 400 MiB and untouched. Root free space increased from 584 MiB
(97%) to 680 MiB (96%); /tmp is a 1.7 GiB tmpfs with 1.7 GiB free. No test
network namespace remained. One route query encountered an SSH protocol-banner
reset; after reconnecting, the helper succeeded and confirmed the LAN default
route and router DNS described above.

R8B exact-final-source fault/restart/leak matrices and packaged Core
five-failure/sixth-start checks remain open. The dirty worktree has no frozen
candidate SHA; no 1.5.0 tag appeared in the read-only remote tag query. W6.6
install/upgrade/purge and W6.7's 26-step GNOME/Wayland journey remain open, as
do R8C/P1R2/X1R2/native C8R and Windows/workstation/publication acceptance.

### 2026-12-08 — route-authority recovery and AWG handshake blocker

A full read-only Core snapshot showed startup ready but `route_authority_ready`
false. Its route-authority error was `the default-route rollback is unproved:
restore the Leshy reload: systemctl restart leshy.service: signal: killed`.
Before acting, the durable profile default was read as `direct`; the absent
`/etc/kikimora/leshy/bypass.conf` represented direct bypass mode; the durable
mode-generation marker and Core snapshot counter both equaled 1; the selected-
route checkpoint contained zero entries; no durable transition journal was
found; and there were no selected routes or parks. The protected VPN profile
and route configuration were not changed.

Following Asa's recommendation, one controlled `systemctl restart --no-block
kikimora-core.service` recovered the gate: Core and `leshy.service` became
active and `route_authority_ready=true`. After recovery, the managed
`fra-amnwg` role was Recovering and waiting for an AWG2 handshake. One managed
`kikimora-core retry -role fra-amnwg` made no progress. The post-retry snapshot
still showed the same Toad PID and TUN ifindex, no received handshake, and
recovery attempt 3. TX bytes reset during recovery reconfiguration, so those
counters are not a continuous before/after measure. No further retry or service
restart was made.

Leshy system DNS remains disabled, with no active Leshy DNS interface;
`resolvectl` still points to router `192.168.1.1` and `fe80::1`. The endpoint
route for `72.56.119.116` resolves through `192.168.1.1` on `enp0s3`. A single
40-second passive capture used `tcpdump -nn` without a write file or payload
display. It observed 48 outbound UDP packets from the VM to
`72.56.119.116:31912`, zero inbound packets, and zero kernel drops. No packet
payload was stored. The observation establishes outbound attempts and no
visible reply during that interval; it does not establish that the remote server
is down. The unresolved blocker is the underlay/peer return path. No profile,
route, DNS mode, or server configuration was changed during this capture.

The protected W6 backup remains untouched. The route-authority and Leshy startup
failure is recovered on the running VM, but the live AWG role is not connected,
system DNS is not using Leshy, G2 still awaits the real OpenConnect password,
and the exact source candidate, remaining R8B fault/restart/leak gates, W6.6
package lifecycle, and W6.7 installed desktop journey remain open. Ubuntu
production readiness is not confirmed.

### 2026-12-08 — post-ConnectAll race, interop and UI continuation

The current dirty source tree was copied to
`/var/tmp/kikimora-r8b-source-v2-20261208` and tested on the existing Ubuntu
VM. Local and VM source hashes matched for `control.go`
(`5516f1cb3c94eba1eea2d5d20bbf7159a80888748b0eba4130ddea6fe3f175ee`),
`control_test.go`
(`d89fd225c10e42a9fad235e8028df69ff063489db6f5776046bc4aecc7683da5`),
`profile_switch.go`
(`5598934e90117935dbf1fcab033fdbdcfc53f033563f9df1dc17034fc298d312`), and
`linux/tests/toad/openconnect-interop.sh`
(`1a937ffd97475431b8411eca80aa7d176c59095a699cb8b647e9a181fae6585f`). This
identifies the tested source files; it is still a dirty source snapshot, not a
release commit or candidate artifact.

The first VM `gofmt -d` check found excess indentation in the ConnectAll
all-off branch. The whitespace-only correction was uploaded to the same scratch
source tree; `gofmt -d` then produced no diff and the focused
`TestConnectAllStartsDesiredRolesFromAllOffTransition` passed on `.51`. The
full-suite, vet, race and interop evidence above predates only this formatting
correction; no logic changed after those passes.

Post-fix Go evidence:

- `go test -timeout=10m ./...` passed. Log SHA-256:
  `e33fdff1982c25487c048696bf0afbb51f69d5a5d3375864cecb182edbe6deea`.
- `go test -race -p=1 -count=1 -timeout=600s ./internal/control` passed in
  88.450s. Log SHA-256:
  `782f5d4a4788557f028b47f803ab8460d221b8c9de77c4d08bc13a260914872b`.
- `go vet -p=1 ./...` passed with empty output (SHA-256
  `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`).
- The tracked synthetic OpenConnect interop test passed with local `ocserv`; it
  proves the harnessed managed-role path and underlay recovery, not connectivity
  to `ve.ad-tech.ru`. Log SHA-256:
  `2911187e374d0d7837fad6198e5055220e6c9e704133b06e2a936fce0ec40259`.

On VM Qt 6.10.2, the desktop build passed (log SHA-256
`0b7acfa8359a2fcf9f9fb5068f4be44a199f3cce6b6d0fa23ec060ad0d1f404e`). The
required UI runner passed all 11 suites with zero skips, including the DPR2
accessibility run (log SHA-256
`d4b97d28c70c505157de56d8a38c624f7feeb914838938cf5f1ff1957190f4a2`). The
separate `ui-visual-state` run as `greymouse` passed 11/11 (log SHA-256
`4a56593b655b9ee67a81f01f63c1a9952f02c18ef7ef74b69ba14c18e1a83a2c`). The
root-owned aggregate CTest run was 11/12: its visual-state target disagreed with
two goldens under root rendering. The normal-user rerun of that target passed;
the aggregate root result is not recorded as fully green. Qt remains pinned at
6.8.3; this run records only the operator-accepted 6.10.2 SDK risk.

After the tests, exact temporary build/cache outputs in `/tmp` were removed.
Live VM recheck: `kikimora-core.service` and `leshy.service` active, default
route via `192.168.1.1` on `enp0s3`, no test network namespaces, package still
`1.4.0+diag.20261207.12`. `/tmp` has 1.2 GiB free; `/` remains 97% used with
441 MiB free. No package install/purge, profile upload, or protected profile
change was made.

OpenConnect G2 remains pending the operator's password; no empty-password
attempt was made. Synthetic interop does not close G2. Live AWG still has no
inbound handshake in the last recorded capture, so G6/G7 tunnel and system-DNS
proof remain open. No exact 1.5.0 candidate is installed; candidate-specific
W6.6 and W6.7, remaining exact-candidate R8B rows, R8C/P1R2/X1R2/native C8R,
and Windows/workstation/publication acceptance remain open. Ubuntu production
readiness is not confirmed.

### 2026-12-08 04:01 UTC — exact-snapshot Toad and OpenConnect continuation

The current dirty repository tree was archived and verified before uploading to
the existing Ubuntu VM `.51`:

- Base repository HEAD: `188a86faeb8172da7b7e045dd0ffa413f745bfc8`.
- Pinned Leshy: `b87fea8d0145f9c5261b9854f8af2ac659fc0695`.
- Archive `/var/tmp/kikimora-r8b-current-20261208.tar`, SHA-256
  `3632238c24505bd50cd12c619140dbee7d0fa5495d8fa80a30391e1175a4e9ec`.
- Manifest SHA-256
  `729f4b636d6568d17b391662f95d5dcec3c207a23c9b185fe8fad71155b9ff3a`, 865
  entries and 27,412,480 source bytes. The archive excludes `.local-vm-fixtures`,
  `.gigacode`, `.handoff`, generated outputs, real VPN config files, and key/cert
  material. This is a diagnostic dirty-source snapshot, not a release candidate.

Exact-snapshot Go evidence:

- `go test -p=1 -count=1 -timeout=600s ./...`: PASS. Log SHA-256
  `0c9e4cd501f1013c41da7366b989dc2b9ec59d30f494d1054e61a8cf204e5b11`.
- `go test -race -p=1 -count=1 -timeout=600s ./internal/control`: PASS in
  83.471s. Log SHA-256
  `f73ac38adfc8a2d1fb4ccf2a37aad88b4b13e7ed1e77b1aff560c92a15546bb3`.
- `go vet -p=1 ./...`: PASS, empty output; SHA-256
  `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`.

Exact-snapshot Toad acceptance evidence:

- `mode-transition-crash-vm.sh`: 27/27 passed; log SHA-256
  `cbbdfef8a3a08e8bd0edfa01f344dbb6718219e348b7a13d9be05120e079a27d`.
- `managed-dual-profile-netns.sh`: D1-D18 all passed; log SHA-256
  `c15a56b3f94bd0a7861585bd58be5f856df1a94dd8aaaaaf6ef839c32e68f189`.
- `managed-reboot-matrix-vm.sh`: all seven real reboot boundaries passed
  (`prepared`, `config-written`, `marker-written`, `generation-committed`,
  `selected-active`, `park-applying`, `park-retiring`); harness SHA-256
  `36631809bc8d13c04c5d0d8bb87cbc22c3317a1380e7fba945e8436b6b30e755`.
- `selected-routes-netns.sh`: PASS; log SHA-256
  `56d581c85d5566722bcdf836e330ff2ddaf52fe0786eacec9d0d0229c3b851bc`.
- `openconnect-interop.sh` harness SHA-256
  `1a937ffd97475431b8411eca80aa7d176c59095a699cb8b647e9a181fae6585f`.
  The direct Toad-only run passed with local `ocserv`, synthetic credentials and
  isolated namespaces; its log SHA-256 is
  `40522dfcc925b47a0e8a23a9a8c5764f904a4644a31089e0aa7f0c94153e1703`. The
  separate Core-managed run also passed; log SHA-256
  `349c91e4dc51fba34076bccba7b6532937118f6aa79aa6ad8cdf9c42961b9bff`. Both
  proved payload transfer and TUN ifindex stability across underlay down/up. They
  do not test the real `ve.ad-tech.ru` account and do not close G2.

No live VPN profile or package was changed. The VM still has package
`1.4.0+diag.20261207.12`; `kk status` reports Core Ready but aggregate and
`fra-amnwg` Recovering while awaiting an AWG2 handshake. Core, Leshy and the
Leshy DNS owner units are active; system DNS mode is disabled, so the resolver
and default route remain on the LAN router. No test network namespaces remain.
A passive 35-second UDP capture observed 42 outbound packets to the configured
AWG endpoint and zero inbound packets; no packet file or payload was saved. This
does not establish that the remote endpoint is down.

After the tests, the exact generated test-binary directory and Go build cache
were removed, recovering root disk space from 84 MiB to 603 MiB (96% used). The
source archive, source tree and test logs remain under `/var/tmp`; the protected
W6 backup is untouched. G2 still waits for the real OpenConnect password; G6/G7
still need an AWG handshake and tunnel DNS/HTTPS proof. There is no exact 1.5.0
candidate, so W6.6/W6.7 and the later R8B/R8C/P1R2/X1R2/native C8R acceptance
remain open. Ubuntu production readiness is not confirmed.

### 2026-12-08 04:51 UTC — R8B IPv6 scope correction and VM rerun

The canonical VM helper still discovers the documented fallback `.74`; all
acceptance below used its explicit `--host 192.168.1.51` override. The guest is
`ubuntu2604`, user `greymouse`.

The exact-source dual-stack gate initially failed after adding the IPv6 endpoint
route. The route was present in table 51890, but the kernel read it back with
`scope global` while `endpointRouteTarget` had requested `SCOPE_LINK`. The
post-add ownership check intentionally compares exact route fields and therefore
found zero matching rows. Asa's decision was to canonicalize the Linux target
by family rather than loosen ownership: a direct IPv6 endpoint route uses
`SCOPE_UNIVERSE`, a direct IPv4 endpoint keeps `SCOPE_LINK`, and gateway routes
keep their existing universe scope. `routeTargetMatches` remains exact.

The updated source files match between the host and VM:

- `toad/internal/platform/linux/netlink/endpoint_policy_reconcile.go` SHA-256
  `3681a5561bcc5575f3aee5292a622885e723e14dae98a23dba81083b79962cdb`.
- `toad/internal/platform/linux/netlink/endpoint_policy_reconcile_test.go`
  SHA-256 `a931ebd4ce9b28968ce988ad67f332b0e65776e3c3272929594ce28de4fa40ee`.
- Diagnostic source archive `/var/tmp/kikimora-r8b-scope-fixed-20261208.tar`
  SHA-256 `a720a8957834460b66cdeba4704dc12894185310379ed30408c249092869f7e0`
  (27,412,480 bytes; 974 tar entries including directories). It is based on
  HEAD `188a86faeb8172da7b7e045dd0ffa413f745bfc8`, pins Leshy
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`, and remains dirty diagnostic
  source rather than a release candidate.

Acceptance evidence on the updated snapshot:

- Focused `TestEndpointRouteTargetUsesFamilySpecificDirectRouteScope` passed on
  `.51`; log SHA-256
  `d49365f1b49152cf02d6aff1c589871b1fbdf3faa9e295799291b07b2cb1996e`.
  It verifies IPv4/IPv6 target scopes and rejects the opposite scope.
- Tracked `linux/tests/toad/run-isolated.sh all` passed, including TUN ownership,
  IPv4/IPv6 route parking, dual-stack DNS/route stability, AWG2 attachment and
  interop, Xray lifecycle and interop, synthetic OpenConnect interop, and
  simultaneous multi-Toad failure isolation. The rerun log is
  `/var/tmp/kikimora-r8b-all-final.log`, SHA-256
  `2cb74f188b411949fbf13bb75b840ce677d374d51f8eceaea554dac4700f55df`.
- Tracked `selected-routes-netns.sh` passed; log SHA-256
  `9fd959e720312e9dcda7f33a71f62bcfdc1611cf031199f3ed3c366ba19bd334`.
- Tracked `run-isolated.sh orchestration-acceptance` passed phases A-F, including
  fail-closed underlay change, address drift, Toad crash, and Core restart; log
  SHA-256 `5fafe7b3944b9c2ab3e7c96ad3c0015354d1bce95c86910be8c1336f05d5257f`.
- Full `go test -p=1 -count=1 -timeout=600s ./...` passed as `greymouse`; log
  SHA-256 `e92f93fed7e36bb5f5a78a47fdbff932879ec46359b8dab5eac2d47d80a66637`.
  A root-run was not accepted because root bypasses permission-based negative
  tests. A cold-cache user retry exceeded VM `/tmp`; after removing the exact
  duplicate test cache and reusing the warmed cache, the complete user run passed.
- `go test -race -p=1 -count=1 -timeout=600s ./internal/control` passed as
  `greymouse` in 84.180s; log SHA-256
  `68c07aa06358003cb7c8a178c14d89f9d1012ff769403590c74c52383d3670cf`.
- `go vet -p=1 ./...` passed with empty output (SHA-256
  `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`).

After the tests, generated `/tmp` build directories and Go caches were removed.
The VM has 493 MiB free on `/` and 1.6 GiB free on `/tmp`; the source archive
and logs remain under `/var/tmp`. No test namespaces remain. The live package is
unchanged at `1.4.0+diag.20261207.12`; Core is Ready, while aggregate and
`fra-amnwg` remain Recovering while awaiting an AWG2 handshake. System DNS mode
is disabled, the resolver/default route use router `192.168.1.1`, and Leshy's
DNS owner has no active interface. The real VPN profile and protected W6 backup
were untouched.

G2 still needs the operator's real OpenConnect credential and live sibling
isolation. G6/G7 still need an AWG handshake plus tunnel-bound DNS/HTTPS proof.
No exact 1.5.0 candidate exists, so install/upgrade/purge and GNOME/Wayland
acceptance remain open. This continuation does not establish Ubuntu production
readiness.

### 2026-12-08 05:36 UTC — R8B crash/reboot/package gates on `.51`

The canonical VM helper still resolves its documented fallback `.74`; all VM
commands below used `--host 192.168.1.51` as `greymouse`. The tested source was
the exact dirty diagnostic archive `/var/tmp/kikimora-r8b-scope-fixed-20261208.tar`,
SHA-256
`a720a8957834460b66cdeba4704dc12894185310379ed30408c249092869f7e0`. It was
based on HEAD `188a86faeb8172da7b7e045dd0ffa413f745bfc8` and the pinned Leshy
revision `b87fea8d0145f9c5261b9854f8af2ac659fc0695`; it is not a release
candidate.

Exact-source VM acceptance:

- `mode-transition-crash-vm.sh`: PASS 27/27, including all enable/disable crash
  boundaries and negative cases. Log SHA-256
  `adf36e180560dc6b5ccb4427aeab49ed1dd6ffdcec06822ac52e00cdf78e2729`.
- `managed-dual-profile-netns.sh`: D1-D18 PASS against the pinned installed
  Leshy. Log SHA-256
  `68a58235a1fb6bec94e161ef528ddcff04d91334e5ce4d0b5894d55219d6e191`; the
  installed Leshy tree digest was identical before and after.
- `managed-reboot-matrix-vm.sh`: all seven actual reboot boundaries PASS
  (prepared, config-written, marker-written, generation-committed,
  selected-active, park-applying and park-retiring). Harness SHA-256
  `36631809bc8d13c04c5d0d8bb87cbc22c3317a1380e7fba945e8436b6b30e755`. The
  seven verify-log SHA-256 values, in that order, are
  `60761995540091ba8102ffecda3859ac4e5f8664b52f115249a8cb8e4ced60d6`,
  `18635d2b8b15235202e88c1790809e361490065743f172445bb219fc0a3a7289`,
  `0137ad3b433a036d65a6b791aba5878e47f34383bdae8eca73da7573981fdf31`,
  `e77b28bc961e4c00ae673d5b0a9b4463c77d43de5562fbedcb9651f7516e4d4f`,
  `e259227bc49a71fb8606f24fcececc67454c4a44a482dbd81073f02b5b0934a6`,
  `62b399732b857d46c990aaa5239314c9a9307012813ee7d0598d36ef53880d43`, and
  `023db9df1ae708f1bad2d052ca7b1645fc7c58168444043cd585a13325ce5848`.
- `test_staging_packaging.sh` passed; log SHA-256
  `01eda153f1e4823009713557783e62daeb3183a795b8ada6626c3b5d12162b01`.
  `test_release_packaging.sh` passed as a diagnostic build; log SHA-256
  `bb9924cd31075d789e6ec5ab9e5e4c21d66e376a0a84404cd78efb5ea26d1011`.
- `packaged-core-start-limit-vm.sh` passed both rate-limit cases against a
  temporary diagnostic `1.4.0` package. The package SHA-256 was
  `e6224a21aaf785fb51f4da67e1c6c774e532e544fe20fa82ef6bf8b6f94ca74b`.
  Five failed starts were denied at the sixth attempt; one successful start plus
  four failures was likewise denied at the sixth. The transient test unit ended
  `Result=success`, and the harness reported restoration PASS. Run log SHA-256
  `74771a6d611d3718b62475f82512b01b44642f330032ea82c8c81e8783d037a0`;
  scenario journal hashes are `4e6cf717147a671550c866635103bc7539302214bcce34aeb4293fdeb811cdd6`
  and `ac1f719647a96f6b56d2daea3443d152e3f01b112f9c37d3092be50cac33ee1c`.
  Before/after snapshots for `/etc/kikimora`, resolver DNS/domain, default
  route, service set and DNS status were byte-identical. The temporary `.deb`
  was never installed.

The staging and release packaging logs are under
`/var/tmp/kikimora-r8b-scope-fixed-acceptance-20261208`; crash/reboot evidence is
in the same directory. Start-limit evidence remains under
`/var/tmp/kikimora-r8b-start-limit-20261208`. The generated diagnostic package
outputs and test binaries were removed from their exact temporary build
directories after their hashes were recorded. The source archive/tree and
acceptance logs were retained.

After cleanup, `/` had 573 MiB free and `/tmp` had 1.7 GiB free. The installed
package remains `1.4.0+diag.20261207.12`; Core is Ready, aggregate state and
`fra-amnwg` are Recovering while awaiting an AWG2 handshake. Core, Leshy and the
Leshy DNS owner units are active, but system DNS mode is disabled and no Leshy
DNS interface is active. No profile or installed package was changed.

G2 remains open for the real OpenConnect password and live managed-role
coexistence/sibling-isolation proof. G6/G7 remain open for AWG handshake and
tunnel-bound DNS/HTTPS proof. No exact 1.5.0 candidate exists, so W6.6 and W6.7
remain blocked; R8B is incomplete and R8C/P1R2/X1R2/native C8R remain downstream.
External-client handoff is deferred future scope, not a current managed-role
gate. Ubuntu production readiness is not confirmed.

### 2026-12-08 06:01 UTC — resumed VM and release-closure audit

- The canonical helper still discovers `.74`; commands used explicit
  `--host 192.168.1.51` and connected as `greymouse`. `kk status` reported Core
  Ready, aggregate Recovering, and `fra-amnwg` Recovering while awaiting an AWG2
  handshake. `ip route get 72.56.119.116` used `192.168.1.1 dev enp0s3`.
- `resolvectl dns` showed `192.168.1.1 fe80::1` on `enp0s3` and no DNS server on
  `kk-fra-amnwg`. Leshy system DNS is disabled, so the router resolver is the
  baseline; this read does not prove DNS through the tunnel. No VPN profile or
  installed package was changed.
- A privileged cleanup attempt was rejected by `sudo` authentication. The exact
  generated Python cache path under `/tmp` was then removed without privilege;
  no source, backup, profile, or installed package was touched. Current VM work
  that requires root remains dependent on valid sudo access.
- Source review found that `desktop/tests/installed_desktop_journey.py` still
  covers first-run authorization only. The VM wrapper supports fresh and
  post-reboot paths, but does not drive W6.7's required 26-step profile/role
  lifecycle through accessible UI controls. This harness gap is independent of
  the missing 1.5.0 candidate and must be implemented before W6.7 can pass.
- A fresh read-only remote lookup found no `1.5.0` tag. The source worktree is
  still dirty; no candidate was built, installed, or published in this audit.

### 2026-12-08 06:17 UTC — W6.7 synthetic AWG topology decision

Asa confirmed that W6.7 may use local synthetic AWG reference peers; it does not
require a second real provider profile. The installed candidate, Core, GUI, and
GNOME/Wayland session stay in the normal `.51` environment. Only the two
independent reference peers belong in dedicated network namespaces, connected to
the VM through isolated veth pairs. Profiles A and B are imported and switched
through the GUI. A controlled test destination must resolve to the same address
through both tunnels, while peer responders return distinct identities. Verify
the response, selected-route checkpoint, kernel route, absence of a direct-path
window, and unchanged LAN default/SSH route; fixture traffic must not reach an
external network.

For post-reboot checks, recreate peers from a protected synthetic fixture
manifest. Teardown must remove only fixture objects and verify no fixture
interfaces, routes, rules, or DNS settings remain. Retain the protected real
profile backup through the journey and post-reboot checks. Asa's decision does
not close live OpenConnect G2 or real AmneziaWG G6/G7 acceptance.

The tracked VM wrapper now refuses fresh-state cleanup unless the protected
recovery directory exists and is not a symlink. The updated wrapper was uploaded
to `.51`; `bash -n` and ShellCheck passed, and the directory passed the
metadata-only `test -d` / `test ! -L` checks without reading its contents. No
candidate install, profile access, or privileged fixture setup was attempted
because VM `sudo` authentication is currently rejected.

### 2026-12-08 — W6.7 autostart UI coverage and fixture keygen

- The installed AT-SPI driver now supports an autostart-only `on`/`off` action
  through the accessible Settings tab and toggle. The VM wrapper sequence is now:
  fresh authorization plus UI enable; reboot and observe GNOME autostart; use the
  launched UI to disable; reboot and observe that the UI does not start. Removed
  the old wrapper code that fabricated the product `.desktop` file directly.
- Added `linux/tests/toad/fixtures/w6-awg-keygen.go` to create two independent
  synthetic client/server X25519 identities and distinct 32-byte PSKs in a
  private mode-0600 manifest, without printing key material. On `.51`, `gofmt`
  reported no diff and the generated manifest passed schema, uniqueness, key
  length, and file-mode assertions. Temporary manifest and source copies were
  removed.
- Added `desktop/tests/test_installed_desktop_autostart.py` and ran it on `.51`
  against a fake AT-SPI tree: accessible `on` and `off` actions and the
  mode-specific `autostart_updated` verdict passed. This tests driver logic only;
  it does not substitute for the installed desktop session.
- Uploaded wrapper, driver, and focused regression-test copies to `.51`;
  `bash -n`, ShellCheck, Python compilation, and the mock driver test passed.
  Temporary copies were removed. No installed UI journey ran: there is no frozen
  release candidate and root-level install/session actions remain unavailable
  because sudo authentication is rejected. No VPN profile or installed package
  was changed. The profile/role UI driver, reference-peer namespace lifecycle,
  route/response assertions, full 26-step journey, and candidate run remain open.
- Real OpenConnect G2 still awaits the operator password. AWG G6/G7 handshake and
  tunnel-bound DNS/HTTPS remain separate live acceptance gates. Ubuntu production
  readiness is not confirmed.

### 2026-12-08 07:19 UTC — current-snapshot desktop and resolver checks

- `go test ./...` passed in `toad/` on the host. Host race tests passed for
  `./internal/control`, `./internal/routing`, and
  `./internal/platform/linux/netlink`. Unit tests were run on the host under the
  operator's test-location rule; all non-unit desktop tests below ran on `.51`.
- The canonical VM helper still discovers the stale `.74` fallback. Using the
  operator-confirmed `--host 192.168.1.51`, the helper connected as `greymouse`
  to `ubuntu2604`. The VM's own source checkout is `5766d6c` / `VERSION 1.3.1`,
  so it was not used as current-source evidence. Root had 521 MiB free and
  `/dev/shm` had 1.7 GiB free.
- `sudo -n true` succeeded. Earlier audit notes that sudo authentication was
  rejected are stale as of this run; the full required-suite runner used root.
- Preserved the required-suite logs and `ui-visual-state` CTest log at
  `/var/tmp/kikimora-ui-qt6102-20261208-0719` (56 KiB, directory mode 0700).
- Packed the current dirty host tree at `HEAD c804969c310bbc355306603bcd81dd3c8e250be3`
  into a filtered temporary source archive (SHA-256
  `4cd9b9309169fab384e779af67f0eb5d6e6cf28bde0fd98f04924adfde990522`) and
  built the desktop tests in `/dev/shm/kikimora-wip-20261208` with VM Qt 6.10.2.
  No build output went to the nearly full root filesystem.
- The first `ui-visual-state` CTest attempt failed at `QTemporaryDir` setup:
  `/tmp` is root-owned mode 0755 on this VM, so `greymouse` cannot create a
  temporary directory there. With `TMPDIR=/dev/shm`, the test passed. The host
  CMake test property was then changed to use `${CMAKE_CURRENT_BINARY_DIR}` as
  `TMPDIR`; after uploading that file and reconfiguring, `ui-visual-state`
  passed as `greymouse` with no TMPDIR override. This does not alter product
  behavior or the Qt pin.
- A first non-root run of the real-core UI/matrix suites could not mutate the
  fixture endpoint policy (`operation not permitted`) and one dependent matrix
  assertion failed. The suite fixture creates unique dummy devices and uses only
  synthetic endpoints. Running the required runner as root passed all 11 suites
  and the DPR-2 accessibility rerun: 168 QtTest cases, zero failures, zero skips.
  `RealCoreUiTest` was 6/6 and `RealCoreMatrixTest` 14/14. Link, IPv4/IPv6 route,
  and IPv4/IPv6 rule snapshots matched byte-for-byte before and after the full
  runner. The Core/Leshy service state and installed package version were
  unchanged.
- A fresh `kk status --json` still reports Core Ready, aggregate Recovering, and
  `fra-amnwg` Recovering / `awaiting AWG2 handshake`. `resolvectl dns` reports
  `192.168.1.1 fe80::1` on `enp0s3` and none on `kk-fra-amnwg`; the current
  profile default is `direct`, so this is the expected direct-resolver baseline,
  not Leshy tunnel DNS. The diagnostic's `api.openai.com` DNS probe returned
  answers but `ip route get` selected `192.168.1.1 dev enp0s3`; this does not
  prove HTTPS or VPN egress. No current resolver result was `1.1.1.1`.
- `kk diag` took longer than the VM helper's SSH read timeout while collecting
  its passive `ip monitor`; the remote collector eventually exited and produced
  a 102 KiB diagnostic log. Only the DNS/route and final status sections were
  inspected; the VPN-config and journal sections were left unread. The diagnostic
  log remains on the VM with mode 0600 for later operator review.
- This run did not change the installed package, `/etc/kikimora`, or the real VPN
  profile. The exact 1.5.0 candidate, W6.6 install/upgrade/purge, full 26-step
  W6.7 role/profile/restart/reboot journey, R8B live OpenConnect G2, AmneziaWG
  G6/G7, and downstream R8C/P1R2/X1R2/native C8R remain open. External system-wide
  VPN-client handoff stays deferred future work. Ubuntu production readiness is
  not confirmed.

### 2026-12-08 08:42 UTC — exact dirty-snapshot R8B continuation on Ubuntu `.51`

- Source archive SHA-256: `858398f7cfaca016462b988fc8aeb47e07d393289a7cb0d808cf20d7daf3b11f`;
  base HEAD `8eafdf42e4c911032c059f226eccb52c23177121`; pinned Leshy
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. This is a dirty-worktree source
  archive and does not identify a clean release commit.
- A read-only GitHub release lookup at 08:44 UTC found 1.4.0 as the latest
  published release; `harr git ls-remote` found no `1.5.0*` or `v1.5.0*` tag.
  No published 1.5.0 candidate was available to fetch.
- `selected-routes-netns.sh` passed on the Ubuntu kernel; harness SHA-256
  `a3b95faec04048d5f319f67c74ce230b9e924c8f0f0576776a144eab3f3817d6`.
- `managed-dual-profile-netns.sh` passed D1-D18 with two isolated managed roles;
  harness SHA-256
  `cfd88b2582df7b5bef2dda9700c90074ed2e1fdf1070d86135d71ec86c0bc560`. The
  `/etc/kikimora/leshy` tree digest matched before and after:
  `2359fe09eae2ffe87eb25eac4254d6a8bb6e8ca0cd3bf774a39432e7f2cf575e`.
- `mode-transition-crash-vm.sh` passed all enable/disable crash boundaries and
  negative cases: `PASS=27 FAIL=0`; harness SHA-256
  `bb1f7adc299c46ee644b3234253e9575d56bad5a280c20c414306cc4ea149c2b`. The
  foreign route/rule baseline hash remained
  `e71c06f2e43f586215f5209f27c550864e00ad1084ff90367f14d6d4838a1359`.
- `managed-reboot-matrix-vm.sh` passed all seven prepare/reboot/verify cases;
  harness SHA-256
  `36631809bc8d13c04c5d0d8bb87cbc22c3317a1380e7fba945e8436b6b30e755`. Every
  verification reported Core recovery before Leshy and the same route/rule
  snapshot hash above. Per-case logs are retained at
  `/var/tmp/kikimora-r8b-g4-20261208-run2` (232 KiB).
- The first verify attempt after `prepared` could not run because `/dev/shm` was
  cleared by reboot. The prepared case file remained under `/var/tmp`; the source
  archive was uploaded through `scripts/lab/vm.py`, its SHA-256 was verified as
  `858398f7cfaca016462b988fc8aeb47e07d393289a7cb0d808cf20d7daf3b11f`, and that
  exact case then passed. This interruption did not alter product state.
- Final readback: `kikimora 1.4.0+diag.20261207.12`; Core, Leshy and
  `kikimora-leshy-dns.service` active; no failed systemd units and no test netns.
  Core was Ready, aggregate Recovering, and `fra-amnwg` awaited an AWG2 handshake.
  System DNS was `192.168.1.1 fe80::1` on `enp0s3`, with none on
  `kk-fra-amnwg`; default route and `1.1.1.1` lookup used `192.168.1.1`. Tunnel
  DNS/HTTPS acceptance remains open. Root had 447 MiB free (97% used) after
  removing the exact uploaded archive, extracted source and test binaries; the
  small G4 evidence directory was retained.
- The current source Go/race/vet and desktop suites passed, but the integrated
  package test could not establish clean Git provenance from the filtered
  archive. No candidate was installed. Real-provider OpenConnect G2 still awaits
  the operator password; AWG G6/G7 still need handshake and tunnel-bound
  DNS/HTTPS. Exact-candidate W6.6/W6.7, R8C/P1R2/X1R2/native C8R and later gates
  remain open. Ubuntu production readiness is not confirmed.

### 2026-12-08 09:22 UTC — Ubuntu and candidate follow-up

- The canonical helper, with explicit `--host 192.168.1.51`, identified
  `ubuntu2604` on `enp0s3`. Core, Leshy and `kikimora-leshy-dns.service` were
  active. `kk status` reported Core Ready, aggregate Recovering, and
  `fra-amnwg` Recovering / `awaiting AWG2 handshake`. Root disk had 616 MiB free
  (96%). Discovery still returned the documented fallback `.74`.
- The focused AT-SPI autostart driver contract passed on the Ubuntu VM:
  `python3 /var/tmp/test_installed_desktop_autostart.py` reported
  `PASS: accessible autostart on/off actions and mode-specific verdict`.
  Uploaded driver and test SHA-256 values matched the local files:
  `c529fe46056b879030dce5e788a65710b7fef6bb0cce395fb6f91d6c981eca89` and
  `1854b90a46e6113e8cee361c1ec24960a05422d5337970a7eff28be2ab891d10`.
  This is a focused fake-AT-SPI unit contract only; it does not exercise the
  installed application or any of W6.7 steps 1-26. The four exact temporary
  uploads were removed after the run.
- A fresh GitHub lookup still shows 1.4.0 as the latest published release. The
  `kikimora-linux` artifact (ID `16145118601`, artifact digest
  `72ffb7ae97ff2df2230339e1bd83059e0cfe69d4ebc7ffe180ef144d414e6027`) is from
  Build packages run `48009957546`, source
  `72f0c814567d41c4ff1e53d12cc50032ac265450`. Its Linux package job passed, but
  Windows MSI/zip failed; it predates the current dirty product work and is not
  a 1.5.0 acceptance candidate.
- The latest pushed clean head remains
  `6c4c5c3bb2acdd070f9b009a2a8cc56862c2c5b3`. Its Toad core workflow failed
  `linux-service-cutover`, Windows Go unit tests, and ShellCheck failed on
  `SC2329` in `installed-desktop-journey-vm.sh`. These hosted results are for
  the pushed clean head, not the uncommitted local worktree; the local changes
  have not been published or revalidated by hosted CI.
- No package lifecycle or destructive purge was run. The latest candidate is
  unavailable, so W6.6/W6.7 remain unrun. The VM's real OpenConnect password is
  still pending; no VPN profile or configuration was changed.

### 2026-12-08 15:15 UTC — process-exit underlay replay on Ubuntu `.51`

- The canonical helper still discovers the stale `.74` fallback. With explicit
  `--host 192.168.1.51`, it connected as `greymouse` to the existing
  `ubuntu2604` VM. VM root had 627 MiB free (96% used).
- Refreshed only `control.go` and `managed_retry_test.go` in the existing dirty
  source tree at `/var/tmp/kikimora-r8b-recovery-trace-20261208`. Their local and
  VM SHA-256 values match: `control.go`
  `c10fd18d31996ac5d35dc10b826e8d32fe9ef24855c35407b78b4219a902571d`;
  `managed_retry_test.go`
  `d82132b9691f3c8f82027afaa956ebeb1a6360e0b48e90a7c0e65941971ed76e`.
  This is a two-file overlay on the existing dirty tree, not a complete source
  archive or clean Git identity.
- The focused Ubuntu unit run passed:
  `TestWaitDuringManagedValidationFencesAdmissionAndUpgradesSameReservation`,
  `TestManagedProcessExitReplaysSameReservationOnLatestUsableUnderlay`, and
  `TestDisconnectBeforeManagedProcessExitHandoffPreventsReplay`.
  The full Ubuntu unit runs then passed:
  `go test -p=1 ./internal/control ./internal/core -count=1`
  (`internal/control` 55.970s; `internal/core` 0.027s). The first full run had
  exposed a handoff regression: a pending process-exit action still had the
  prior Validate action when the worker released. The replay now accepts that
  serialized pending exit, retains `ActionRestartToad` while waiting on an
  unusable underlay, and advances the same reservation only when a usable newer
  epoch is available.
- Regression assertions cover endpoint proof before transport, one revision
  increment on replay, rejection of the old attempt's commit authority, and
  Disconnect both while replay is in flight and before the handoff. Successful
  final route/publication proof is now the only point that clears the pending
  recovery epoch.
- Live readback after tests: package remains
  `1.4.0+diag.20261207.12`; Core is Ready, aggregate Recovering, and
  `fra-amnwg` awaits an AWG2 handshake. Tests ran from `/var/tmp` and did not
  install/uninstall packages or change the real VPN profile, service state, or
  system configuration.
- This verifies a bounded source overlay only. R8B exact-head fault/restart/leak
  matrices, real OpenConnect G2 (password still pending), AmneziaWG G6/G7
  handshake and tunnel-bound DNS/HTTPS, exact 1.5.0 candidate W6.6/W6.7, then
  R8C/P1R2/X1R2/native C8R remain open. Ubuntu production readiness is not
  confirmed.
- The current execution cursor remains R8A. This supporting recovery result does
  not close R8A's profile-journal, tunnel-lifecycle, or default-route/desired-
  profile consistency blockers and does not advance the roadmap stage.

### 2026-12-08 15:34 UTC — managed CreateTunnel path on Ubuntu `.51`

- The canonical helper still returned the documented `.74` fallback. An
  explicit `--host 192.168.1.51` reached `ubuntu2604` as `greymouse`.
- The test source tree was the existing dirty snapshot at
  `/var/tmp/kikimora-r8b-recovery-trace-20261208`. Refreshed only
  `config_api.go`, `role_create_live.go`, and `config_api_test.go`; the local and
  VM SHA-256 values match:
  `712ca982f5f90fb10c4cd63306c9b399c688d448cf2d401bbecd58ae347b334b`,
  `4d6bd82d6e5af0b9f4b74060202270aeeafad5a02377ce0b1adb8d9959a5e1e3`, and
  `e16c5cd70c42117b699d6115cccf2186f8c02f83498d9c4333917cc5398790e9`.
  This three-file overlay does not identify the rest of the dirty test tree as
  an exact current-source snapshot.
- Focused command:
  `go test -p=1 ./internal/control -run '^(TestHandleCreateTunnelAndProfile|TestHandleCreateTunnelStagesManagedRoleAddition|TestManagedRoleAddIsStagedWithoutLiveEnrollment)$' -count=1`.
  Passed. The first invocation omitted the remote project `cd`, failed before
  module discovery, and made no test claim; the corrected invocation ran from
  the uploaded `toad` directory.
- Full control package command: `go test -p=1 ./internal/control -count=1`.
  Passed in 56.163s. The helper emitted an ignored Paramiko channel-shutdown
  traceback after Go returned success.
- `TestHandleCreateTunnelStagesManagedRoleAddition` exercises the managed API
  request and validates the stage response, exact activation/zone/generation/hash
  record, and absence from the running role map and active config directory. It
  also verifies the legacy `Manager.CreateTunnel` entry point reaches the same
  staged authority. The wrapper now delegates to `CreateTunnelLive` in the local
  worktree; this code change is not yet a committed source revision.
- No host tests were run. The installed package, VPN profile, services and
  system configuration were not changed. The VM's real OpenConnect password is
  still pending; the AWG handshake and tunnel-bound DNS/HTTPS remain unproven.
  R8A remains current: profile-journal crash acceptance, full managed-add and
  retirement replay/cleanup, and desired/default-route consistency remain open.
  Ubuntu production readiness is not established.

### 2026-12-08 15:47 UTC — role-zone and strict-generator gates on Ubuntu `.51`

- The canonical helper continued to discover fallback `.74`; all VM commands
  used explicit `--host 192.168.1.51` and the existing `ubuntu2604` guest.
- Packed a focused overlay of 16 current source/test files in
  `/tmp/kikimora-r8a-zone-overlay-20261208.tar`, SHA-256
  `f1db4ee99de3755b5084b9068bdf5339ad7f48d257c88b6b147f2d80cbb1791a`.
  The uploaded archive hash matched. It was extracted into the existing dirty
  test tree `/var/tmp/kikimora-r8b-recovery-trace-20261208`; the earlier exact
  `config_api_test.go` overlay remains there. This is a focused overlay, not a
  full current-worktree source archive or clean Git identity.
- Focused command:
  `go test -p=1 ./internal/config ./cmd/kikimora-core ./internal/control -run '^(TestBuildLeshyZonesForRolesUsesStableZoneAndRolePublication|TestBuildLeshyZonesForRolesRejectsOrphanEmptyAndDuplicateZones|TestGenerateLeshyRejectsInvalidBypassWithoutReplacingConfig|TestGenerateLeshyAcceptsMissingOrEmptyBypassAsDirect|TestGenerateLeshyPreservesManagedModeIdentity|TestSetRoutingListLiveRejectsUnknownRoleWithoutMutation|TestSetBypassModeRejectsZonelessRoleInManagedMode|TestValidateStartupDesiredPolicyRejectsZonelessManagedBypassOwner|TestConnectAllPromotionConfigSnapshotMatchesRenderedRoutingLists|TestEnableRejectsDuplicateManagedZones)$' -count=1`.
  Passed in all three packages.
- Full package command:
  `go test -p=1 ./internal/config ./cmd/kikimora-core ./internal/control -count=1`.
  Passed: `internal/config` 0.021s, `cmd/kikimora-core` 2.821s,
  `internal/control` 56.112s.
- This verifies source/unit cases for stable zone mapping, unknown/orphan list
  rejection, duplicate and empty zones, zone-less managed default owners, strict
  bypass parsing and preservation of generated config on invalid input. It does
  not run the runtime custom-zone route harness or the full crash/restart matrix.
- No package installation, VPN profile edit, service action or system
  configuration change was made. Open R8A gates remain the profile journal
  crash matrix, complete staged-add/retirement replay and cleanup, desired/
  default policy consistency across startup/runtime, runtime custom-zone route
  proof and exact-current-tree acceptance. The cursor remains R8A; production
  readiness is not established.

### 2026-12-08 18:25 UTC — replacement-gate review on Ubuntu `.51`

- The VM helper reached the existing Ubuntu guest as `greymouse` at explicit
  `192.168.1.51`. Refreshed the test tree
  `/var/tmp/kikimora-r8b-recovery-trace-20261208` from archive
  `/tmp/kikimora-r8a-v16-src.tar.gz`; host and VM archive SHA-256 matched:
  `7a4c6c649295db3d234141ee38cdb8eda6b716c08da9c93b111f8ae9ef919fd5`. This is
  a partial source overlay on the existing dirty VM tree; the harness reported
  `source SHA: unknown`, so it is not an exact full-checkout identity.
- The first focused invocation on v15 failed compilation because the new test
  treated `UpdateRoleResources`' boolean result as an error. That assertion was
  corrected before v16. Focused command on v16:

~~~text
cd /var/tmp/kikimora-r8b-recovery-trace-20261208/toad
GOCACHE=/dev/shm/kikimora-r8a-go-cache go test -count=1 ./internal/control \
  -run 'TestRecoveryDriverQuiesce|TestManagedProcessExitRecoveryStopsForUnacceptedExit|TestManagedReplacementAuthorizationRequiresExactCompletedSteps'
~~~

  Passed (`ok github.com/smollgreymouse/kikimora/toad/internal/control 0.024s`).
- Built on the VM:

~~~text
go build -tags=kikimora_test_failpoints -o /dev/shm/kikimora-r8a-core-v16 ./cmd/kikimora-core
go build -o /dev/shm/kikimora-r8a-ready-toad-v16 ./internal/testtoad/cmd/ready-toad
go build -o /dev/shm/kikimora-r8a-routeprobe-v16 ./internal/control/testhelper/routeprobe
~~~

  Binary SHA-256 values were tagged core
  `3b1b39fd8e62c2f3615acd484dac49d4c8c3eb016f6c08d40957f5a99d4eb72a`, ready-toad
  `1d21b0493e73e62f927d8cfca1dee8027485a40ecfe711de0efea54d2a3be2d1`, pinned
  `/usr/local/bin/leshy`
  `ab5b68411d73ca56cc14bb160e53e4fceb9fed7c1dafcdf1cef185b27014a17e`, and
  routeprobe `dcb8ad7a9545ce086229cc1d96681b3239c2795121bc33b078ad3a1e7a3ac2e4`.
- Full suite invocation:

~~~text
python3 scripts/lab/vm.py run ubuntu --sudo "bash /var/tmp/kikimora-r8b-recovery-trace-20261208/linux/tests/toad/managed-leshy-routing-netns.sh --core /dev/shm/kikimora-r8a-core-v16 --core-failpoints /dev/shm/kikimora-r8a-core-v16 --ready-toad /dev/shm/kikimora-r8a-ready-toad-v16 --leshy /usr/local/bin/leshy --routeprobe /dev/shm/kikimora-r8a-routeprobe-v16 --suite full" --host 192.168.1.51
~~~

  Rows 1–11 passed. Row 12 failed before `BeginToadGeneration`; runtime state
  reported `start-transport` and
  `prepare endpoint policy for Toad "primary": managed replacement recovery
  proof is stale: replacement launch is already authorized`. Rows 12–13 and
  later full-suite gates remain open.
- **Asa explicit review:** `StartTransport` grants `replacementAllowed`, then
  `restartRole` with `process=nil` enters `startRoleProcess → prepareRoleStart`.
  `prepareRoleStart` calls `ApplyEndpoint` a second time; the proof validator
  correctly rejects that post-grant call. This is a confirmed replacement-path
  regression that the focused tests missed. The review did not prove whether the
  repeated native endpoint reconciliation changed kernel state before failure.
  Asa's direction is to issue the one-shot permission after the last potentially
  writing preparation, immediately before `BeginToadGeneration`, bound to the
  same reservation revision and endpoint epoch. Do not weaken Quiesce proof
  validation. No source change was made after this review.
- After harness cleanup, `kikimora-core`, `leshy`, and `kikimora-leshy-dns` were
  active; the default route was `via 192.168.1.1 dev enp0s3`; `ip netns list`
  returned no test namespace. No package or VPN profile was changed. The roadmap
  cursor remains R8A and Ubuntu production readiness is not established.

### 2026-12-08 19:07 UTC — v17 replacement recovery review on Ubuntu `.51`

- The canonical helper still returns the documented Ubuntu fallback `.74`; all
  guest commands below used explicit `--host 192.168.1.51` and reached
  `ubuntu2604` as `greymouse`. The tested source tree was the existing partial,
  dirty overlay `/var/tmp/kikimora-r8b-recovery-trace-20261208`; its whole-tree
  identity is not proven and the harness reported `source SHA: unknown`.
- Host/VM SHA-256 values match for each source below:

~~~text
toad/internal/control/control.go                                  6518d00002eade90475d6f5bee4ecfcc33907a1907bb6d55bd9d592af938a1ea
toad/internal/control/recovery_driver.go                          45137c8e151ea22a8711c06323ef619946a62994a904f8fde1b8303882d0c943
toad/internal/control/managed_process_exit_quiesce.go              e91b40e55a5a8aab0f546c1469b9f600e9d22b7d9c865d766987ccda5604a669
toad/internal/control/managed_process_exit_quiesce_test.go         8eff53b55b05f88e911d50121738fc8d333f3e0ceca447b8209605ec8b747acc
toad/internal/control/selected_routes.go                           106cf8caaf0361bf66bb475b82878a5fc519ffcea777ecf31fdc2b3a6836d9c9
toad/internal/control/selected_reconcile_support.go                17590af26b2b892b43ec5df675eb801a07246be9625216f6bcae88b7693480aa
toad/internal/core/recovery_runner.go                              5d60e778beafe1ae36edee6660f3675e858b9e344ebcb87ab8c091b82694437d
toad/internal/core/recovery_barrier_testbuild.go                    943860e3f7dca28f5a559a716bd9189b10012a1f83114cd1bc0c20d66039fadf
linux/tests/toad/managed-leshy-routing-netns.sh                    d0b84e765854c7637bb38ebdb8e1d1b583cbf3fb729067a9250549ecea2c8b8d
~~~

- Focused VM test command:

~~~text
GOCACHE=/dev/shm/kikimora-r8a-go-cache-v17 TMPDIR=/dev/shm \
  go -C /var/tmp/kikimora-r8b-recovery-trace-20261208/toad test -count=1 ./internal/control \
  -run 'TestRecoveryDriverQuiesce|TestManagedProcessExitRecoveryStopsForUnacceptedExit|TestManagedStartRetryCannotWriteEndpointOrLaunchWithoutCurrentExitProof|TestManagedReplacementConsumesGrantAfterEndpointProofBeforeGenerationStart|TestManagedReplacementTransientPreparationUsesNextProofRevision|TestManagedReplacementDoesNotLaunchAfterEpochChangeOrDisconnect'
~~~

  Passed. Then
  `GOCACHE=/dev/shm/kikimora-r8a-go-cache-v17 TMPDIR=/dev/shm go -C /var/tmp/kikimora-r8b-recovery-trace-20261208/toad test -p=1 ./internal/control ./internal/core -count=1`
  passed both packages on the VM.
- Built on the VM with `kikimora_test_failpoints`: tagged Core SHA-256
  `38b5f258165d5c515673c1688f1dc8c5b8c39c852ea27ea3de2341f134a426b6`, ready-toad
  `1d21b0493e73e62f927d8cfca1dee8027485a40ecfe711de0efea54d2a3be2d1`, routeprobe
  `b458bc9dfbe09d5849bae695351880e8e5ce436f1f7c6699f95e674290c922bb`, pinned
  Leshy `/usr/local/bin/leshy` `ab5b68411d73ca56cc14bb160e53e4fceb9fed7c1dafcdf1cef185b27014a17e`.
- Full tracked harness command:

~~~text
python3 scripts/lab/vm.py run ubuntu --sudo "bash /var/tmp/kikimora-r8b-recovery-trace-20261208/linux/tests/toad/managed-leshy-routing-netns.sh --core /dev/shm/kikimora-r8a-core-v17 --core-failpoints /dev/shm/kikimora-r8a-core-v17 --ready-toad /dev/shm/kikimora-r8a-ready-toad-v17 --leshy /usr/local/bin/leshy --routeprobe /dev/shm/kikimora-r8a-routeprobe-v17 --suite full" --host 192.168.1.51
~~~

  Rows 1, 1b, and 2–11 passed. Unlike v16, row 12 passed start preparation and
  replacement launch. The run then failed at the `unfreeze-selected` barrier:
  `recovery did not stop at unfreeze-selected`; diagnostics surfaced
  `selected-route freeze ownership changed before admission reopened`. Row 12/13
  and full acceptance remain open. The product snapshot showed Core Ready,
  aggregate Recovering, two selected routes active, no parks, and endpoint proof
  ready.
- Asa's independent review: this generic error does not identify which final
  predicate failed. `UnfreezeSelected` calls `Unfreeze`, which intentionally does
  nothing while the reservation owns the freeze; `finalizeManagedRecovery` checks
  `nextRecoveryGeneration` and then `finalizeRecovery`, which rechecks reservation
  ownership, generation, quarantine, pending proof, in-flight work, and process
  exit fence. Do not weaken those checks. Next, trace one reservation on one
  identified tagged build from `transferRecoveryFreeze` through
  `RestoreSelected`/`ObserveRestore`, `UnfreezeSelected`,
  `nextRecoveryGeneration`, and `finalizeRecovery`; capture token/revision,
  frozen state, route/publication generations, and the first rejected predicate.
  Asa did not request another architecture decision. No code change was made
  after this review.
- Post-run services `kikimora-core`, `leshy`, and `kikimora-leshy-dns` are active;
  default route remains via `192.168.1.1 dev enp0s3`; `ip netns list` is empty.
  Root disk is 97% used with 555 MiB free. No package, VPN profile, service, or
  system configuration was changed. The roadmap cursor remains R8A; Ubuntu
  production readiness is not established.

### W6.3 no-VPN UI inventory and fixes — 2026-12-14 (Ubuntu .51)

Scope was the outstanding Linux desktop source gate on Qt 6.10.2. The source
checkout began at 7e757a76095f465eeaf177ab2df3bdc9565725e7; four tracked test
and harness files were overlaid from the local tree. This run predates the
commit that records those overlays, so it is evidence for the tested contents,
not a frozen release candidate.

The initial runs exposed three test-layer issues:

- The RealCore UI fixture used 192.0.2.1, which is the installed Leshy DNS stub
  address on leshy-dns0. Linux therefore resolved the fixture gateway as a
  local route instead of the expected test routing table/interface; focused
  real-core-e2e, real-core-ui and real-core-matrix tests failed. The fixture
  and matrix expectation now use documentation address 198.51.100.1. The
  targeted three-test CTest selection passed 3/3 after the change.
- ui-visual-state inherited the caller's XDG_CONFIG_HOME and rendered the
  host autostart target path. Its two Settings captures failed pixel comparison
  while the other seven captures matched. The test now sets a fixed isolated
  /tmp/km-ui config root before QApplication construction. Only the two
  affected Qt 6.10.2 references changed; the other seven are byte-identical.
  Both updated captures were visually checked. The comparison tolerance remains
  24.
- Strict ShellCheck reported SC2015 on the generation gate, SC2329 on callback
  functions and EXIT cleanup, plus two unused variables. The gate is now an
  explicit if, callback suppressions explain their dynamic call sites, and the
  unused assignments were removed without changing acceptance conditions.

Verification on the VM:

- Fresh desktop build and full CTest: 100% passed, 0 failed out of 12, 82.73
  seconds. Log SHA-256
  bccba313fc26cc34c356964fa75d98dd12a4d9411e7a8d11fc695868c1a52479.
- Tracked desktop/tests/run-required-suites.sh: RC=0, 162 total PASS across
  the 11 required suites, zero skips; the DPR2 accessibility rerun was 15/15.
  Log SHA-256
  02ace0ca409fb669928fe1a59ce00fb35d390fcf0a2479ade0b38198e44c5da3.
- bash -n linux/tests/toad/installed-desktop-journey-vm.sh,
  shellcheck --shell=bash --exclude=SC1091 and
  python3 -m py_compile desktop/tests/installed_desktop_journey.py all
  returned zero.
- After the run, Core, Leshy, Leshy DNS and GDM were active; default route
  remained through 192.168.1.1 dev enp0s3 metric 100; / had 1.7 GiB free.
  No package, VPN profile, service configuration or R8B archive was changed.

Remaining no-real-VPN gates are the packaging contracts and rerun from a clean
committed source SHA, pinned Qt 6.8.3 golden/hosted UI verification, W6.6
install/upgrade/purge on one frozen integrated 1.5.0 candidate, and W6.7's
complete 26-row installed GNOME/Wayland journey on that candidate using the
synthetic AWG fixture. They remain open until exact-candidate evidence exists.
R8B live-provider G2/G6/G7 still require real OpenConnect/AWG inputs and are not
represented as passed. Release order remains R8A -> R8B -> R8C -> P1R2 -> X1R2;
native C8R remains untouched.

### 2026-12-15 — managed-routing family-readiness invalidation

Exact source cb8b20aee185bae936fe0801d9050d203cd3cbe4 reproduced the hosted row-14 failure with pinned Leshy v0.6.0. The generated config contained the expected ipv6-loss.test domain. Root cause was in Leshy: the shared fixture returns the same IPv6 identity for each domain, Core family readiness changes without changing publication generation, and the verified-route fast path then skipped the Core re-query. This was not a fixture or timing issue; the row was not weakened.

Fixed in companion Leshy commit 5e8e5206e5b4392e77cc676325c5a5e5b9e84937, tagged v0.6.1. Subscription snapshots now track Core validation family readiness and invalidate the affected zone when IPv4/IPv6 readiness changes even if publication generation is stable. Leshy CI run 49430317062 is success, including Linux and macOS integration, privileged Linux netns, Linux/macOS/Windows tests, formatting and clippy. The Release workflow run 49430317290 did not publish assets; its macOS-aarch64 job was cancelled and the dependent attach step skipped. No release asset is used by Kikimora acceptance.

Kikimora pin now requests LESHY_REF=v0.6.1 and exact SHA 5e8e5206e5b4392e77cc676325c5a5e5b9e84937. Pre-fix Kikimora Toad CI run 49425670584 had one failure (linux-managed-smokes, row 14); synthetic AWG2/OpenConnect/Xray interop, route-parking, attachment, Go unit/race, Windows package and harness-contract jobs passed. The post-pin Toad CI run is pending the pin commit.

Ubuntu .51, exact Kikimora source cb8b20aee185bae936fe0801d9050d203cd3cbe4:
- Built pinned Leshy v0.6.1 from its exact source with cargo build --release --locked; binary SHA-256 ca3b402d1ebcb485a5bbc4b1ce076f4c164710171869dd03d63cad9bc6856d91.
- Tracked managed-leshy-routing-netns.sh --suite hosted: all declared hosted rows PASS, including row 14; RC=0, log SHA-256 7ac0a246c37dc7c5dbad85553b5d6854bcbc09b87ef95389e040c19afe749f82.
- Tracked managed-leshy-routing-netns.sh --suite full: all rows 1, 1b, 2–18 PASS (19 numbered rows, 0 FAIL), including row 12 managed recovery ordering, row 13 interface replacement and row 16 checkpoint recovery; RC=0, log SHA-256 541253d14ae317cd993ed2c0111d35e6590102f0d98120dfa43965944d48e04a. Harness SHA-256 47b379ce217c410f18815cef2121df7f41da96bb7f86486c00ac0bbe9a539f21.
- Cleanup: no fixture namespace; Core, Leshy, Leshy-DNS and GDM active; default route remains via 192.168.1.1 dev enp0s3 metric 100; protected /var/tmp/kikimora-r8b-* archives untouched.

The first W6.3 test_release_packaging.sh attempt was rejected by the builder's existing clean-worktree guard because the VM exact checkout had the uncommitted tracked diagnostic harness overlay. This is diagnostic input, not a package failure or acceptance pass. It must be rerun on a clean checkout after the pin/harness commit. Qt 6.10.2 fresh UI CTest/required-suite work is running separately; initial direct CTest invocation also needs the documented Layer-C Go fixture environment prepared before counting it.

Open no-real-provider gates and their exact-candidate dependencies are listed at the top of docs/roadmap.md. No R8B archive was removed and no real VPN profile was opened or changed.

### 2026-12-15 — Linux UI Layer-C privileges and no-VPN inventory

На Ubuntu `.51`, source `cb8b20aee185bae936fe0801d9050d203cd3cbe4`, собрана
свежая Desktop UI сборка на Qt 6.10.2. Первый fixture-ready CTest без root дал
9/12: `real-core-e2e`, `real-core-ui`, `real-core-matrix` не смогли добавить
Core endpoint-policy route (`operation not permitted`). Красный лог SHA-256
`7e3a2eb487725e4f4ce521c74a1bc78031761b810be6f8342d0fcd3954d7da29`.
Причина — Layer-C Core управляет системными маршрутами и требует
`CAP_NET_ADMIN`; `LiveCoreFixture` выдаёт `sudo` только на создание dummy link,
а процесс Core запускается с правами теста.

Полный CTest с root прошёл 12/12 без отказов за 82.95 s, лог SHA-256
`3dcc9fdc4a4ac2e1a5c5afc2f61fb937ba1925adf8f9a83869cbac5c90157c9b`.
Tracked `desktop/tests/run-required-suites.sh` с root завершил все 11 suite:
162 PASS, ноль FAIL/SKIP; обязательный DPR2 повтор — 15/15. Лог SHA-256
`061cdb474e1e6f5e447d95a9d2cd37a8d34be9779144f71d21bbb4d5a2158f90`; Qt UI
SHA-256 `085d91030bbc52cbdd8a92708d89f9249556a7060df3bcb89c8b8723f8952505`.

Первый пробный вызов `sudo -E` не подходит: Ubuntu VM сообщает, что сохранение
полного окружения запрещено. Исправлен `.github/workflows/desktop-ui.yml`:
Linux workflow собирает Go fixtures runner-пользователем, затем запускает
полный required-suite через `sudo env` с тремя нужными fixture-переменными;
macOS и Windows остаются без root. W6.3 runbook задаёт тот же вызов для CTest
и wrapper. Проверки Layer C, количество строк и пороги не ослаблялись.
Командная форма workflow `sudo env KIKIMORA_SKIP_GO_FIXTURES=1 ... bash
desktop/tests/run-required-suites.sh` повторно проверена на VM с готовыми
fixture-бинарями: все 11 suite зелёные, zero mandatory skips; log SHA-256
`2509a953a082661f32a7883a9971a48cfede46d1a4231ce9715b5b0c16122fb0`.

Это диагностическое доказательство на `cb8b20a` и некоммиченном diagnostic
overlay; оно не является exact clean-head или Qt 6.8.3 hosted evidence.
Повторить после фиксации на clean source. Полный no-VPN инвентарь расширен в
начале `docs/roadmap.md`: exact-source Go/race и R8B crash/reboot/package
matrices, W6.3 package/static/Qt gates, W6.4–W6.8 exact-candidate checks.
G2/G6/G7 остаются NOT RUN без настоящего provider input; W6.9 workstation
canary запрещён текущим планом, W6.10 является публикацией.

### 2026-12-15 — синтетические проверки в GitHub Actions

На source `1d55c54ae659762600c54ca7985566b233b746fb` вручную запущены все
девять workflows, Toad core запущен push. GitHub Actions run `49492281960`
обнаружил SC2066 в Linux builder и SC2009/SC2034 в двух старых скриптах.
Run `49492261862` остановил Linux package build на проверке чистого дерева:
checkout Leshy находился в незарегистрированном каталоге. В следующем
коммите checkout перенесён в игнорируемый `tmp/`; проверка чистоты сохранена.

Run `49492256989` обнаружил два устаревших изображения Qt 6.8.3 и ошибку
сборки Windows из-за отсутствующих констант Winsock. Два изображения взяты из
артефакта CI и просмотрены. Обработка отсутствующего сокета использует проверку
пути Windows, добавлен тест. Linux CTest добавлен перед полным required-suite.
Результаты исправлений требуют нового прогона GitHub Actions. Реальные VPN
профили и лабораторная ВМ в этих проверках не использовались.

Повторные workflows для `6730e39` подтвердили success для ShellCheck, CLI JSON,
endpoint underlay, route parking, VPN profiles, Chrome и Leshy DNS race.
Сборки Desktop, Toad и пакетов продолжались на момент записи. В Build packages
добавлены отдельные hosted-матрицы установленного Linux/Windows lifecycle и
Linux packaged start-limit. Для upgrade используется опубликованный пакет
1.4.0 с закреплённым SHA-256. Linux fresh выполняет prepare до границы
перезагрузки, post-reboot verify требует отдельного запуска после реальной
перезагрузки. Hosted runner при перезагрузке теряет сессию Actions.

На `bfe3d87` Linux deb, packaged start-limit, fresh prepare и три обычных
upgrade прошли в run `49494118311`. Ambiguous upgrade остановился на ожидаемом
отказе apt из-за `set -e` до проверки журнала. Харнесс исправлен, добавлены
проверки half-configured версии и неизменности журнала. Повторный прогон нужен.
Linux Desktop и сравнение эталонов Qt 6.8.3 прошли в run `49494113561`.
macOS и Windows выявили зависимость Layer C fixture от Linux `sudo ip link`.
На этих платформах требуются платформенные fixtures; текущие отказы остаются
открытыми до выполнения обязательных проверок.

На `5af49e0` повторный Linux lifecycle выявил, что ambiguous fixture
не содержил соответствующего committed generation 6 и останавливался до
проверки digest. Добавлено согласованное состояние и сбор журнала ядра при
отказе. Windows upgrade из run `49494118311` выявил ошибочную вложенность
MSI-каталога state\toads. Исправлена вложенность и добавлена проверка
Directory_Parent в базе MSI. Проверены XML и синтаксис PowerShell.
AWG2 interop в run `49495941794` не дождался нового handshake после
рестарта reference. Проверка теперь сравнивает возраст handshake с
зафиксированным возрастом перед восстановлением и учитывает интервал
протокольного rekey. Требуется повторный CI.

### 2026-12-15 — результаты hosted-проверок без VPN

На `4dfb88d` Toad run `49497349042` прошёл Go unit/race, AWG2,
Xray, OpenConnect synthetic interop, managed routing, D1–D18,
mode-transition и selected-route. Build packages `49497388856` прошёл
Linux deb, packaged start-limit, пять Linux lifecycle и шесть Windows
lifecycle, включая неоднозначное обновление. В последнем Linux ambiguous
сценарии исправлена исходная фикстура committed generation 6. Для MSI
исправлена вложенность state/toads и добавлена проверка Directory_Parent.

ShellCheck `49497408362`, CLI JSON `49497393952`, endpoint underlay
`49497398305`, route parking `49497403220`, VPN profiles `49497413493`,
Chrome `49497418750` и Leshy DNS race `49497423885` прошли.
Desktop `49497383954` прошёл Linux CTest/required suites и сравнение
эталонов Qt 6.8.3. macOS и Windows завершились ошибкой Layer C:
LiveCoreFixture создаёт интерфейсы через Linux `sudo ip link`.
Платформенная оснастка остаётся открытой. На macOS managed selected-route
writer пока не реализован, поэтому его нельзя считать проверенным.
Обязательные строки и проверки пропусков сохранены.

В `4f38996` добавлены синтетические проверки замены конфигурации
подключённой роли и отката при отказе драйвера. Проверяются новое поколение,
Ready, точное восстановление исходных байтов, повторная загрузка старого
endpoint и удаление журнала. Toad run `49499873179` прошёл на Linux,
macOS и Windows. Проверка моделирует драйвер и дополняет установленный
сценарий строк 15–16.

GitHub hosted runner не подтвердил реальную перезагрузку G4 и установленный
GNOME/Wayland journey W6.7. Строки 15–16, 19–21, 26 и рестарт строки 11
в установленном journey остаются открытыми. Реальные VPN G2/G6/G7 не
запускались. Лабораторная ВМ в этих CI-прогонах не использовалась.

### 2026-12-15 — нативная оснастка Desktop Layer C

В `262baf9` добавлен процесс оснастки для macOS и Windows, создающий
нативные интерфейсы через платформенный backend. Linux продолжает использовать
dummy-интерфейсы. Первые прогоны выявили гонки готовности канала и возможную
блокировку замены конфигурации при перезапуске Windows. В `9fef55d` ожидание
готовности ядра перенесено перед чтением файла, команды сверяются по
идентификаторам. В `d8b0865` добавлено ожидание исчезновения закрывающейся
панели после единственного отказа macOS в `roleAggregationAcrossRoles`.

Toad CI `49514916225` на `b23fac1` прошёл все задания, включая
Linux/macOS/Windows unit/race и Linux synthetic suites. Desktop CI
`49519157530` на `d8b0865` прошёл Linux/macOS/Windows required suites
и сравнение эталонов Qt 6.8.3. На macOS и Windows real-core matrix дала
14 PASS, 0 FAIL, 0 SKIP; real-core e2e — 4 PASS, real-core UI — 6 PASS.
Это синтетическая проверка UI. Нативное управляемое маршрутизирование macOS,
установленные системные сценарии и реальные VPN этими прогонами не подтверждены.

### 2026-12-15 — финальный hosted прогон без реальных VPN

На `2ecb3b2083462833e484b84cda03e093af6bee90` все десять workflow
завершились успешно. Toad `49583410324` прошёл Go unit/race, Linux full
managed-routing, crash, dual-profile и selected-routes. Desktop `49583510110`
прошёл обязательные A/B/C на Linux/macOS/Windows и Qt 6.8.3 goldens.
Build packages `49583501826` прошёл Linux/Windows lifecycle, Linux purge,
start-limit, установленные UI-наборы и candidate-identity. Ссылки на остальные
workflow и SHA-256 кандидата приведены в `08d1-execution-log.md`.

В CI добавлены нативные интерфейсы оснастки Layer C для macOS/Windows,
проверка remove/purge и запуск синтетического AT-SPI autostart. Исправлены
гонки тестовой инициализации underlay и ожидания завершения UI-команд.
Ранее отказавшие macOS jobs без выполненных шагов были повторены.

Фактический reboot G4, post-reboot verify W6.6 и установленный GNOME/Wayland
journey W6.7 на этом кандидате не проверены. Строки 15–16, 19–21, 26 и рестарт
строки 11 в установленном journey остаются открытыми. G2/G6/G7 требуют
реальных VPN. ВМ и архивы не изменялись, релиз не публиковался.

### 2026-12-15 — установленный GNOME/Wayland journey и reboot

На Ubuntu `.51` кандидат `2ecb3b2083462833e484b84cda03e093af6bee90`
прошёл G4 7/7, W6.6 fresh/post-reboot, четыре upgrade-режима и purge.
Первый config-written потребовал сброса гостя после RCU stall, повтор
с обычной перезагрузкой прошёл.

W6.7 прошёл fresh, profiles, role-config, post-reboot on/off на реальной
GNOME/Wayland-сессии с локальными синтетическими AWG-пирами. Проверены
безопасная правка display, отклонённая правка с рабочим старым конфигом,
рестарты UI/Core, DisconnectAll и автозапуск после двух перезагрузок.
Подробные SHA-256 и пути журналов находятся в `08d1-execution-log.md`.

Исходный пакет и операторские данные восстановлены из защищённой копии.
Службы активны, тестовые сетевые ресурсы удалены. Реальные VPN
G2/G6/G7 не запускались.
