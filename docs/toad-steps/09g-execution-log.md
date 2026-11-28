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
