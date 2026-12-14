#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# installed-desktop-journey-vm.sh — the 09G-W0.2/W1 installed desktop journey
# (JRN-21/JRN-01/JRN-09): launches the real packaged /usr/bin/kikimora-ui
# through the desktop session machinery in the desktop user's REAL
# GNOME/Wayland session and drives it with AT-SPI (python3-pyatspi). This is
# NOT the offscreen component lane (guest-run-suites.sh).
#
# Phases:
#   fresh       — remove any existing package, clean product state, install
#                 the exact candidate, restart GDM so GNOME itself launches
#                 the UI inside the local active session, run the first-run
#                 authorization journey, then enable autostart through the UI;
#   post-reboot — observe the requested autostart state. The on phase toggles
#                 autostart off through the UI; reboot once more and run the
#                 off phase to verify that the UI change persists.
#   profiles   — W6.7 rows 7-11 and 18 against the installed candidate and the
#                 local AWG fixture (fixtures/w6-journey-peers.sh): import a
#                 role from a payload, connect it, read the fixture marker by
#                 address, make it the default route and read the marker by
#                 name, disconnect it, then remove the stopped non-owner role.
#                 The phase installs nothing and starts nothing that the
#                 product needs an operator for: it requires the core to run
#                 in managed mode (the desktop cannot enable it; `kk start`)
#                 and enables the DNS integration with `kk dns enable`.
#   role-config — ensure the two W6 fixture roles are available (promoting
#                 staged imports only through the normal Core startup), then
#                 resume rows 15-16 and 19-21/26 on an installed candidate;
#                 it does not reinstall or remove product data.
#
# Session launch contract (W6.7 step 3): `gtk-launch kikimora` must run in the
# local active GNOME session so the installed package desktop entry is the one
# actually launched. Running it directly from this SSH-driven root harness
# creates a Remote=yes process and polkit rejects Initialize. A temporary,
# harness-only GNOME session entry therefore runs the exact `gtk-launch
# kikimora` command; it is removed as soon as the process appears. It is not the
# product autostart entry, which remains off for the first-run journey and is
# tested separately through the UI.
#
# Usage (root, on the existing Ubuntu acceptance VM, with its protected
# recovery backup retained through the post-reboot checks):
#   sudo bash installed-desktop-journey-vm.sh \
#       --candidate /abs/kikimora_VERSION_ARCH.deb \
#       --expected-version 1.4.0 \
#       --expected-source-sha <40hex> \
#       --expected-deb-sha256 <64hex> \
#       --user greymouse \
#       --artifact-dir /abs/dir \
#       --phase fresh|post-reboot|profiles|role-config \
#       [--autostart off|on]  # post-reboot sequence: on, reboot, then off
#       [--fixture-dir /abs/dir --awg-ref-bin /abs/bin --awg-keygen-bin /abs/bin]
#                              # profiles/role-config phases: the private fixture directory
#                              # (0700) and the reference-peer binaries
set -Eeuo pipefail

CANDIDATE=""
EXPECTED_VERSION=""
EXPECTED_SOURCE_SHA=""
EXPECTED_DEB_SHA256=""
JOURNEY_USER=""
ARTIFACT_DIR=""
PHASE="fresh"
AUTOSTART="off"
FIXTURE_DIR=""
AWG_REF_BIN=""
AWG_KEYGEN_BIN=""
YDOTOOLD_PID=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --candidate) CANDIDATE="$2"; shift 2 ;;
        --expected-version) EXPECTED_VERSION="$2"; shift 2 ;;
        --expected-source-sha) EXPECTED_SOURCE_SHA="$2"; shift 2 ;;
        --expected-deb-sha256) EXPECTED_DEB_SHA256="$2"; shift 2 ;;
        --user) JOURNEY_USER="$2"; shift 2 ;;
        --artifact-dir) ARTIFACT_DIR="$2"; shift 2 ;;
        --phase) PHASE="$2"; shift 2 ;;
        --autostart) AUTOSTART="$2"; shift 2 ;;
        --fixture-dir) FIXTURE_DIR="$2"; shift 2 ;;
        --awg-ref-bin) AWG_REF_BIN="$2"; shift 2 ;;
        --awg-keygen-bin) AWG_KEYGEN_BIN="$2"; shift 2 ;;
        *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
done

case "$PHASE" in fresh|post-reboot|profiles|role-config) ;; *) echo "--phase must be fresh|post-reboot|profiles|role-config" >&2; exit 2 ;; esac
case "$AUTOSTART" in off|on) ;; *) echo "--autostart must be off|on" >&2; exit 2 ;; esac
[[ -n "$EXPECTED_VERSION" ]] || { echo "--expected-version is required" >&2; exit 2; }
case "$JOURNEY_USER" in
    ''|[^a-z_]*|*[!a-z_0-9-]*) echo "--user must match ^[a-z_][a-z0-9_-]*\$" >&2; exit 2 ;;
esac
case "$EXPECTED_SOURCE_SHA" in
    ''|*[!0-9a-f]*) echo "--expected-source-sha must be 40 lowercase hex" >&2; exit 2 ;;
esac
[[ "${#EXPECTED_SOURCE_SHA}" -eq 40 ]] || { echo "--expected-source-sha must be 40 hex" >&2; exit 2; }
[[ "${#EXPECTED_DEB_SHA256}" -eq 64 ]] || { echo "--expected-deb-sha256 must be 64 hex" >&2; exit 2; }
case "$EXPECTED_DEB_SHA256" in *[!0-9a-f]*) echo "--expected-deb-sha256 must be 64 hex" >&2; exit 2 ;; esac
[[ -f "$CANDIDATE" && "$CANDIDATE" = /* ]] || { echo "--candidate must be an absolute file path" >&2; exit 2; }
[[ -d "$ARTIFACT_DIR" && "$ARTIFACT_DIR" = /* ]] || { echo "--artifact-dir must be an absolute directory" >&2; exit 2; }
[[ "$(id -u)" -eq 0 ]] || { echo "must run as root" >&2; exit 2; }
if [[ "$PHASE" == profiles || "$PHASE" == role-config ]]; then
    # The fixture keeps synthetic key material: a real private directory only.
    [[ -d "$FIXTURE_DIR" && ! -L "$FIXTURE_DIR" ]] || { echo "--fixture-dir must be a real directory" >&2; exit 2; }
    [[ "$(stat -c '%a' "$FIXTURE_DIR")" == 700 ]] || { echo "--fixture-dir must be mode 0700" >&2; exit 2; }
    [[ -x "$AWG_REF_BIN" && -x "$AWG_KEYGEN_BIN" ]] || { echo "--awg-ref-bin and --awg-keygen-bin must be executable" >&2; exit 2; }
    [[ "$AUTOSTART" == off ]] || { echo "--autostart applies to post-reboot only" >&2; exit 2; }
else
    [[ -z "$FIXTURE_DIR$AWG_REF_BIN$AWG_KEYGEN_BIN" ]] || { echo "fixture options apply to --phase profiles only" >&2; exit 2; }
fi

CANDIDATE="$(readlink -f "$CANDIDATE")"
ARTIFACT_DIR="$(readlink -f "$ARTIFACT_DIR")"
PROFILES_STEPS_LOG="$ARTIFACT_DIR/profiles-steps.log"
PROFILES_CHECKS_LOG="$ARTIFACT_DIR/profiles-checks.log"
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
JOURNEY_PY="$SCRIPT_DIR/../../../desktop/tests/installed_desktop_journey.py"
[[ -f "$JOURNEY_PY" ]] || { echo "journey driver missing: $JOURNEY_PY" >&2; exit 2; }

note() { echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

# T1R2 identity contract (09G-W6.1): this harness must state which source tree
# and which harness bytes produced the evidence. The hosted CI contract checks
# both lines, so an evidence bundle can never be attributed to the wrong SHA.
HARNESS_SHA256="$(sha256sum "${BASH_SOURCE[0]}" | cut -d' ' -f1)"
SOURCE_SHA="$(git -C "$SCRIPT_DIR" rev-parse HEAD 2>/dev/null || echo unknown)"
note "harness sha256: $HARNESS_SHA256"
note "source sha: $SOURCE_SHA"

JOURNEY_USER_UID="$(id -u "$JOURNEY_USER")" || fail "user $JOURNEY_USER does not exist"
RUNTIME_DIR="/run/user/$JOURNEY_USER_UID"
# Root-protected evidence directories may have an inaccessible parent even when
# ARTIFACT_DIR itself is user-owned. Keep AT-SPI output in the user's runtime
# directory, then copy the completed evidence back as root.
chown "$JOURNEY_USER_UID:$JOURNEY_USER_UID" "$ARTIFACT_DIR" 2>/dev/null || true
JOURNEY_RUNTIME_DIR=""

POLKIT_RULE="/etc/polkit-1/rules.d/49-kikimora-installed-journey.rules"
USER_AUTOSTART="/home/$JOURNEY_USER/.config/autostart/kikimora.desktop"
JOURNEY_LAUNCHER="/home/$JOURNEY_USER/.config/autostart/kikimora-journey-launch.desktop"
PROFILES_RELOAD_PROBE_PID=""
PROFILES_ROUTE_MONITOR_PID=""
# shellcheck disable=SC2317,SC2329  # reached through the EXIT trap, never directly.
cleanup() {
    rm -f "$POLKIT_RULE" 2>/dev/null || true
    rm -f "$JOURNEY_LAUNCHER" 2>/dev/null || true
    if [[ -n "$JOURNEY_RUNTIME_DIR" && "$JOURNEY_RUNTIME_DIR" == "$RUNTIME_DIR"/kikimora-installed-journey-* ]]; then
        rm -rf -- "$JOURNEY_RUNTIME_DIR"
        JOURNEY_RUNTIME_DIR=""
    fi
    if [[ -n "${PROFILES_RELOAD_PROBE_PID:-}" ]]; then
        kill "$PROFILES_RELOAD_PROBE_PID" 2>/dev/null || true
        wait "$PROFILES_RELOAD_PROBE_PID" 2>/dev/null || true
        PROFILES_RELOAD_PROBE_PID=""
    fi
    if [[ -n "${PROFILES_ROUTE_MONITOR_PID:-}" ]]; then
        kill "$PROFILES_ROUTE_MONITOR_PID" 2>/dev/null || true
        wait "$PROFILES_ROUTE_MONITOR_PID" 2>/dev/null || true
        PROFILES_ROUTE_MONITOR_PID=""
    fi
    if [[ -n "${YDOTOOLD_PID:-}" ]]; then
        kill "$YDOTOOLD_PID" 2>/dev/null || true
        wait "$YDOTOOLD_PID" 2>/dev/null || true
        rm -f /tmp/.ydotool_socket 2>/dev/null || true
        YDOTOOLD_PID=""
    fi
    # Harness hygiene: the launched UI does not survive the harness run.
    # (xdg autostart only fires at session start, so nothing respawns it.)
    pkill -u "$JOURNEY_USER" -x kikimora-ui 2>/dev/null || true
    if [[ -n "${FIXTURE_DIR:-}" && -d "$FIXTURE_DIR" ]]; then
        # A failed run must not leave reference peers, links or sockets.
        AWG_REF_BIN="${AWG_REF_BIN:-}" W6_KEYGEN_BIN="${AWG_KEYGEN_BIN:-}" \
            bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" down "$FIXTURE_DIR" >>"$ARTIFACT_DIR/fixture.log" 2>&1 || true
    fi
}
trap cleanup EXIT

note "phase=$PHASE autostart=$AUTOSTART user=$JOURNEY_USER candidate=$CANDIDATE"

# Fresh install cleanup removes /etc/kikimora and per-user application data.
# Fail closed unless the operator's protected recovery copy is still present.
# This checks only the directory entry; it never reads or prints profile data.
PROTECTED_RECOVERY_DIR="/var/tmp/kikimora-w6-20261207"
if [[ "$PHASE" != profiles && "$PHASE" != role-config ]]; then
    [[ -d "$PROTECTED_RECOVERY_DIR" && ! -L "$PROTECTED_RECOVERY_DIR" ]] \
        || fail "protected recovery backup is missing or is not a real directory: $PROTECTED_RECOVERY_DIR"
fi

# ---- step 1: artifact provenance before any install/mutation ----
actual_deb_sha="$(sha256sum "$CANDIDATE" | cut -d' ' -f1)"
[[ "$actual_deb_sha" == "$EXPECTED_DEB_SHA256" ]] \
    || fail "candidate sha256 $actual_deb_sha != expected $EXPECTED_DEB_SHA256"
deb_version="$(dpkg-deb --field "$CANDIDATE" Version)"
[[ "$deb_version" == "$EXPECTED_VERSION" ]] \
    || fail "candidate Version $deb_version != expected $EXPECTED_VERSION"

PROV="$ARTIFACT_DIR/build-info.json"
dpkg-deb -x "$CANDIDATE" "$ARTIFACT_DIR/prov-extract"
cp "$ARTIFACT_DIR/prov-extract/usr/share/kikimora/build-info.json" "$PROV" \
    || fail "the candidate carries no usr/share/kikimora/build-info.json (build with 09G-W0.2 provenance)"
PACKAGE_DESKTOP="$ARTIFACT_DIR/prov-extract/usr/share/applications/kikimora.desktop"
[[ -f "$PACKAGE_DESKTOP" ]] || fail "candidate has no usr/share/applications/kikimora.desktop"
DESKTOP_SHA256="$(sha256sum "$PACKAGE_DESKTOP" | cut -d' ' -f1)"
printf 'command=gtk-launch kikimora\npackage_desktop_sha256=%s\n' "$DESKTOP_SHA256" \
    >"$ARTIFACT_DIR/desktop-launch.txt"
bi_source="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["source_sha"])' "$PROV")"
bi_leshy="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["leshy_sha"])' "$PROV")"
bi_version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$PROV")"
[[ "$bi_version" == "$EXPECTED_VERSION" ]] \
    || fail "build-info version $bi_version != expected $EXPECTED_VERSION"
[[ "$bi_source" == "$EXPECTED_SOURCE_SHA" ]] \
    || fail "build-info source_sha $bi_source != expected $EXPECTED_SOURCE_SHA"
note "artifact provenance OK: version=$deb_version source=$bi_source leshy=$bi_leshy"

# ---- W6.7 profiles phase: helpers ----------------------------------------
# Leshy routes by name: a default-route owner carries the addresses a
# resolved name returns, never a literal address and never the host's default
# route. The fixture peers answer HTTP on port 80 for any destination with
# their own marker, so the same marker answers by address and by name.
PROFILES_NAME="${KIKIMORA_JOURNEY_NAME:-example.com}"
PROFILES_ROLE="role-a"
PROFILES_ROLE_B="role-b"
PROFILES_PROFILE_B="profile-b"
PROFILES_PROFILE_B_RENAMED="profile-b-renamed"
PROFILES_HOST_DEFAULT=""
PROFILES_HOST_LAN=""

profiles_snapshot() { kk status --json >"$ARTIFACT_DIR/core-snapshot.json" 2>/dev/null; }
profiles_json() {
    # profiles_json <python expression over `s`>: prints its result
    python3 -c 'import json,sys
try:
    s = json.load(open(sys.argv[1]))
except Exception as error:
    sys.exit("unreadable core snapshot: %s" % error)
print(eval(sys.argv[2]))' "$ARTIFACT_DIR/core-snapshot.json" "$1"
}

profiles_field() {
    # profiles_field <role> <python expression over `r`>
    profiles_json "next(($2 for r in s[\"roles\"] if r[\"id\"] == \"$1\"), None)"
}

# shellcheck disable=SC2317,SC2329  # called indirectly from the selected profile journey.
profiles_role_unchanged() {
    # profiles_role_unchanged <role> <expected-state> <expected-desired>
    local role="$1" expected_state="$2" expected_desired="$3"
    profiles_snapshot
    [[ "$(profiles_field "$role" 'r.get("state")')" == "$expected_state" && \
       "$(profiles_field "$role" 'r.get("desired_enabled")')" == "$expected_desired" ]]
}

profiles_wait_role() {
    # profiles_wait_role <role> <expression over r> <seconds> <what>
    local role="$1" expr="$2" tries="$3" what="$4" value=""
    for _ in $(seq 1 "$tries"); do
        profiles_snapshot
        value="$(profiles_field "$role" "str($expr)")"
        [[ "$value" != "None" ]] && break
        sleep 1
    done
    printf '    %s: %s\n' "$what" "$value" | tee -a "$PROFILES_STEPS_LOG"
    [[ "$value" != "None" && "$value" != "False" ]] || fail "profiles: $what was not reached (last: $value)"
}

profiles_probe_after_generation() {
    # A newly replaced WireGuard process has not completed a handshake until
    # traffic is emitted through its interface. Start the marker probe only
    # after Core publishes a generation newer than the one being replaced;
    # this avoids both probing the old TUN and waiting for Ready before sending
    # the packet that establishes the replacement tunnel.
    local role="$1" old_generation="$2" dest="$3" port="$4" marker="$5"
    local generation="0" response=""
    for _ in $(seq 1 120); do
        generation="$(kk status --json 2>/dev/null | jq -r --arg role "$role" \
            '.roles[] | select(.id == $role) | .generation // 0' 2>/dev/null || echo 0)"
        if [[ "$generation" =~ ^[0-9]+$ ]] && (( generation > old_generation )); then
            printf 'new_generation=%s; sending marker traffic\n' "$generation"
            break
        fi
        sleep 0.1
    done
    if [[ ! "$generation" =~ ^[0-9]+$ ]] || (( generation <= old_generation )); then
        echo "replacement generation was not observed"
        return 1
    fi
    for _ in $(seq 1 24); do
        response="$(curl -s -m 1 --interface "kk-$role" "http://$dest:$port/" 2>/dev/null || true)"
        if [[ "$response" == "$marker" ]]; then
            printf 'PASS marker=%s generation=%s\n' "$marker" "$generation"
            return 0
        fi
        sleep 0.2
    done
    printf 'FAIL marker=%s generation=%s last_response=%s\n' "$marker" "$generation" \
        "${response:-<none>}"
    return 1
}

profiles_trace() {
    printf '%s %s\n' "$(date --iso-8601=ns)" "$*" >>"$ARTIFACT_DIR/profiles-timeline.log"
}
profiles_row() {
    profiles_trace "ROW $1"
    printf '\nROW %s\n' "$1" | tee -a "$PROFILES_STEPS_LOG"
}
profiles_no_restart() {
    # profiles_no_restart <rows>: the core unit kept its invocation since the
    # last controlled start. The systemd invocation changes on every start,
    # automatic or manual; NRestarts counts automatic ones only.
    local invocation_after
    invocation_after="$(systemctl show kikimora-core -p InvocationID --value)"
    profiles_note "core invocation before rows $1: $PROFILES_BASE_INVOCATION, after: $invocation_after"
    profiles_check "no core restart happened during rows $1" test "$invocation_after" = "$PROFILES_BASE_INVOCATION"
}

profiles_promote_staged_add() {
    # profiles_promote_staged_add <role>: a managed install stages the add;
    # only a core startup promotes it (prepareManagedRoleLifecycleStartup),
    # so the role is not listed after the import and a second import is
    # refused until the core restarts. Recorded as an open product gap on
    # every run: the live managed add is never promoted in-session. The
    # journey promotes it the only way the product offers.
    local role="$1" staged="" live="" role_id=""
    for _ in $(seq 1 20); do
        if python3 -c 'import json,sys
sys.exit(0 if any(a["role"] == sys.argv[1] for a in json.load(open(sys.argv[2])).get("adds", [])) else 1)' \
                "$role" /var/lib/kikimora/core/managed-role-lifecycle.json 2>/dev/null; then
            staged=1; break
        fi
        profiles_snapshot
        role_id="$(profiles_field "$role" 'r.get("id")')"
        if [[ -n "$role_id" && "$role_id" != None ]]; then
            live=1
            break
        fi
        sleep 1
    done
    if [[ -n "$staged" ]]; then
        profiles_note "OPEN GAP: the import of $role is staged and not listed live; the core promotes it only at startup"
        PROFILES_PROMOTION_RESTARTS="${PROFILES_PROMOTION_RESTARTS:-0}"
        PROFILES_PROMOTION_RESTARTS=$((PROFILES_PROMOTION_RESTARTS + 1))
        systemctl reset-failed kikimora-core.service leshy.service kikimora-leshy-dns.service
        systemctl restart kikimora-core.service
    elif [[ -n "$live" ]]; then
        profiles_note "$role is listed live after the import"
    else
        fail "profiles: import of $role was neither staged nor loaded by Core"
    fi
    for _ in $(seq 1 60); do
        kk status --json 2>/dev/null | grep -q '"startup_ready":true' && break
        sleep 1
    done
    PROFILES_BASE_INVOCATION="$(systemctl show kikimora-core -p InvocationID --value)"
    # startup_ready is not the UI's readiness: its mutation controls enable
    # only on Core.safeToMutate, which in managed mode also needs the route
    # authority. The UI reconnects on its own; the step waits for its button.
    profiles_ui_step "wait-mutation"
}

profiles_seed_role_config_fixture_if_needed() {
    # The profiles phase removes its roles in row 17, while role-config needs
    # the same exact peer identities for rows 15-16 and 19-21/26. Re-import
    # only missing roles through the installed UI and promote each staged add
    # through the ordinary Core startup contract. A prior interrupted staged
    # add is resumed instead of imported twice.
    local role suffix payload staged
    [[ -f "$FIXTURE_DIR/manifest.json" ]] \
        || fail "role-config: fixture manifest is missing before role seeding"
    for role in "$PROFILES_ROLE" "$PROFILES_ROLE_B"; do
        profiles_snapshot
        [[ "$(profiles_field "$role" 'r.get("id")')" != "None" ]] && continue
        staged=""
        if python3 -c 'import json,sys; p=sys.argv[2]; d=json.load(open(p)); sys.exit(0 if any(x.get("role")==sys.argv[1] for x in d.get("adds",[])) else 1)' \
            "$role" /var/lib/kikimora/core/managed-role-lifecycle.json >/dev/null 2>&1; then
            staged=1
            profiles_note "role-config: resume the existing staged import for $role"
        else
            case "$role" in
                "$PROFILES_ROLE") suffix="a" ;;
                "$PROFILES_ROLE_B") suffix="b" ;;
                *) fail "role-config: no fixture payload mapping for $role" ;;
            esac
            payload="$ARTIFACT_DIR/.role-config-$role.txt"
            [[ -f "$FIXTURE_DIR/payload-$suffix.txt" ]] \
                || fail "role-config: fixture payload is missing for $role"
            install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 \
                "$FIXTURE_DIR/payload-$suffix.txt" "$payload"
            profiles_ui_step "import:$role:$payload"
            rm -f "$payload"
        fi
        profiles_promote_staged_add "$role"
        profiles_snapshot
        profiles_wait_role "$role" \
            "r[\"state\"] if r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" \
            90 "role-config fixture role $role is promoted and Stopped"
        [[ -n "$staged" ]] || profiles_note "role-config: imported the matching fixture payload for $role"
    done
}

profiles_note() {
    profiles_trace "NOTE $*"
    printf '    %s\n' "$*" | tee -a "$PROFILES_STEPS_LOG"
}

profiles_check() {
    # profiles_check <label> <command...>: record the outcome, fail closed.
    local label="$1"; shift
    if "$@" >>"$PROFILES_CHECKS_LOG" 2>&1; then
        profiles_trace "PASS $label"
        printf '    PASS %s\n' "$label" | tee -a "$PROFILES_STEPS_LOG"
    else
        profiles_trace "FAIL $label"
        printf '    FAIL %s (see %s)\n' "$label" "$PROFILES_CHECKS_LOG" | tee -a "$PROFILES_STEPS_LOG"
        fail "profiles: $label"
    fi
}

# shellcheck disable=SC2317,SC2329  # invoked indirectly as a profiles_check callback.
profiles_no_selected_route_entries() {
    # A missing checkpoint is safe; every checkpoint that remains must be
    # structurally readable and contain no selected routes.
    python3 -c 'import json,pathlib,sys
root = pathlib.Path("/var/lib/kikimora/toads")
for path in sorted(root.glob("*/selected-routes.json")):
    try:
        checkpoint = json.loads(path.read_text(encoding="utf-8"))
    except Exception as error:
        sys.exit("unreadable selected-route checkpoint %s: %s" % (path, error))
    entries = checkpoint.get("entries")
    if not isinstance(entries, list):
        sys.exit("selected-route checkpoint has no entries list: %s" % path)
    if entries:
        sys.exit("selected routes remain in %s: %d" % (path, len(entries)))'
}

profiles_ui_step() {
    # profiles_ui_step <journey step>: one driver process as the desktop user.
    local step="$1" rc=0
    profiles_trace "UI START $step"
    # shellcheck disable=SC2024  # root appends the evidence; the driver runs as the desktop user.
    sudo -u "$JOURNEY_USER" env "${JOURNEY_ENV[@]}" python3 "$JOURNEY_PY" \
        "$STEP_LOG" "--profile=$step" >>"$JOURNEY_LOG" 2>&1 || rc=$?
    profiles_trace "UI EXIT $step rc=$rc"
    [[ "$rc" -eq 0 ]] || fail "profiles: the installed UI did not complete '$step' (exit $rc, see $JOURNEY_LOG)"
    grep -Fq "profiles_ok" "$JOURNEY_LOG" || fail "profiles: '$step' has no profiles_ok verdict"
    profiles_note "UI: $step"
}

profiles_launch_ui() {
    # A UI that survived a core restart keeps a stale tree; start a fresh one
    # through the desktop entry in the captured session.
    pkill -u "$JOURNEY_USER" -x kikimora-ui 2>/dev/null || true
    sleep 2
    sudo -u "$JOURNEY_USER" env XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
        DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
        ${WAYLAND_DISPLAY:+WAYLAND_DISPLAY="$WAYLAND_DISPLAY"} ${USER_DISPLAY:+DISPLAY="$USER_DISPLAY"} \
        ${USER_XDG_SESSION_TYPE:+XDG_SESSION_TYPE="$USER_XDG_SESSION_TYPE"} \
        ${USER_XDG_CURRENT_DESKTOP:+XDG_CURRENT_DESKTOP="$USER_XDG_CURRENT_DESKTOP"} \
        gtk-launch kikimora >/dev/null 2>&1 &
    for _ in $(seq 1 30); do
        UI_PID="$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)" || true
        [[ -n "$UI_PID" ]] && break
        sleep 1
    done
    [[ -n "$UI_PID" ]] || fail "profiles: gtk-launch kikimora did not start the installed UI"
    sleep 12
}

profiles_host_path() {
    # What must survive the whole phase: the host's own default route and the
    # path to its underlay gateway. Selected routes and the endpoint rule of
    # a running role are the product's own and are asserted separately. A
    # lone default route may receive a new DHCP metric without changing that
    # physical path; route-watch has the same gateway+device contract.
    local gateway
    gateway="$(ip -4 route show default | awk '{for (i = 1; i < NF; i++) if ($i == "via") print $(i + 1)}' | head -1)"
    PROFILES_HOST_DEFAULT_RAW="$(ip -4 route show default)"
    PROFILES_HOST_DEFAULT="$(profiles_default_route_identity "$PROFILES_HOST_DEFAULT_RAW")"
    PROFILES_HOST_LAN="$(ip -4 route get "$gateway" 2>/dev/null | head -1)"
    printf '%s\n' "$PROFILES_HOST_DEFAULT_RAW" >"$ARTIFACT_DIR/host-path-default-baseline.txt"
    printf '%s\n' "$PROFILES_HOST_DEFAULT" >"$ARTIFACT_DIR/host-path-default-identity-baseline.txt"
    printf '%s\n' "$PROFILES_HOST_LAN" >"$ARTIFACT_DIR/host-path-lan-baseline.txt"
}

profiles_default_route_identity() {
    local routes="$1" route_count
    route_count="$(awk 'NF { count++ } END { print count + 0 }' <<<"$routes")"
    if [[ "$route_count" -eq 1 ]]; then
        # With one default candidate, its metric cannot select a different
        # underlay. Preserve every other route attribute in the identity.
        sed -E 's/(^|[[:space:]])metric[[:space:]]+[0-9]+/\1metric <dynamic>/g' <<<"$routes"
        return
    fi
    # Multiple defaults can use metric ordering to select a different path;
    # keep their complete route records strict in that case.
    printf '%s\n' "$routes"
}

# shellcheck disable=SC2317,SC2329  # invoked indirectly as a profiles_check callback.
profiles_host_path_unchanged() {
    local gateway current_default_raw current_default current_lan
    gateway="$(ip -4 route show default | awk '{for (i = 1; i < NF; i++) if ($i == "via") print $(i + 1)}' | head -1)"
    current_default_raw="$(ip -4 route show default)"
    current_default="$(profiles_default_route_identity "$current_default_raw")"
    current_lan="$(ip -4 route get "$gateway" 2>/dev/null | head -1)"
    if [[ -n "$PROFILES_HOST_LAN" && "$current_default" == "$PROFILES_HOST_DEFAULT" \
        && "$current_lan" == "$PROFILES_HOST_LAN" ]]; then
        if [[ "$current_default_raw" != "$PROFILES_HOST_DEFAULT_RAW" ]]; then
            {
                printf 'baseline default: <%s>\n' "$PROFILES_HOST_DEFAULT_RAW"
                printf 'current default: <%s>\n' "$current_default_raw"
            } >>"$ARTIFACT_DIR/host-route-metadata-changes.log"
        fi
        return 0
    fi
    {
        printf 'baseline default: <%s>\nbaseline default identity: <%s>\nbaseline gateway path: <%s>\n' \
            "$PROFILES_HOST_DEFAULT_RAW" "$PROFILES_HOST_DEFAULT" "$PROFILES_HOST_LAN"
        printf 'current default: <%s>\ncurrent default identity: <%s>\ncurrent gateway path: <%s>\n' \
            "$current_default_raw" "$current_default" "$current_lan"
    } >>"$ARTIFACT_DIR/host-path-mismatch.log"
    return 1
}

# shellcheck disable=SC2317,SC2329  # invoked indirectly as a profiles_check callback.
profiles_rules_unchanged() {
    # profiles_rules_unchanged <reference rules>
    [[ "$(ip -4 rule show)" == "$1" ]]
}

# shellcheck disable=SC2317,SC2329  # called indirectly from the selected phase journey.
profiles_marker_by_address() {
    # The role's own interface: proves the tunnel and the peer, independent of
    # the default-route policy. Readiness is asynchronous: retry the exact
    # marker while the managed tunnel finishes its first handshake/data path.
    local role="${4:-$PROFILES_ROLE}" answer=""
    for _ in $(seq 1 20); do
        answer="$(curl -s -m 2 --interface "kk-$role" "http://$1:$2/" 2>/dev/null || true)"
        [[ "$answer" == "$3" ]] && return 0
        sleep 1
    done
    printf 'marker probe for %s expected %s, last answer %s\n' \
        "$role" "$3" "${answer:-<none>}" >&2
    return 1
}

profiles_name_address() {
    # Leshy's own listener: what the system resolver would hand out.
    dig @127.0.0.1 -p 53053 "$PROFILES_NAME" A +short +time=5 +tries=2 2>/dev/null | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' | head -1
}

run_profiles_journey() {
    local dest port marker_a marker_b address answer
    PROFILES_STEPS_LOG="$ARTIFACT_DIR/profiles-steps.log"
    PROFILES_CHECKS_LOG="$ARTIFACT_DIR/profiles-checks.log"
    : >"$PROFILES_STEPS_LOG"
    : >"$PROFILES_CHECKS_LOG"
    : >"$ARTIFACT_DIR/profiles-timeline.log"
    ip -ts monitor route >"$ARTIFACT_DIR/profiles-route-monitor.log" 2>&1 &
    PROFILES_ROUTE_MONITOR_PID=$!
    profiles_trace "route monitor started pid=$PROFILES_ROUTE_MONITOR_PID"

    profiles_row "preconditions"
    systemctl is-active --quiet kikimora-core.service || fail "profiles: kikimora-core.service is not active"
    profiles_snapshot
    # The desktop cannot enable managed routing: `kk start` (root) does. The
    # phase refuses instead of doing it, so the gap stays visible.
    [[ "$(profiles_json "s.get(\"managed_mode\")")" == "True" ]] \
        || fail "profiles: the core is not in managed mode (managed_mode=false); the desktop cannot enable it, run: kk start"
    [[ "$(profiles_json "len(s.get(\"roles\", []))")" == "0" ]] \
        || fail "profiles: the install already carries roles; the journey starts from none"
    profiles_note "managed mode: generation $(profiles_json "s.get(\"mode_generation\")")"
    kk dns enable >>"$PROFILES_CHECKS_LOG" 2>&1 || fail "profiles: kk dns enable failed"
    profiles_note "DNS integration: $(kk dns status 2>/dev/null | head -1)"

    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" up "$FIXTURE_DIR" >>"$ARTIFACT_DIR/fixture.log" 2>&1 \
        || fail "profiles: the fixture did not come up (see $ARTIFACT_DIR/fixture.log)"
    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" selftest "$FIXTURE_DIR" >>"$ARTIFACT_DIR/fixture.log" 2>&1 \
        || fail "profiles: the fixture selftest failed (see $ARTIFACT_DIR/fixture.log)"
    profiles_note "fixture up, selftest passed"
    dest="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["destination"])' "$FIXTURE_DIR/fixture.json")"
    port="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["destination_port"])' "$FIXTURE_DIR/fixture.json")"
    marker_a="$(cat "$FIXTURE_DIR/expect-a.txt")"
    marker_b="$(cat "$FIXTURE_DIR/expect-b.txt")"
    profiles_note "destination $dest:$port, markers A '$marker_a' and B '$marker_b', name $PROFILES_NAME"
    PROFILES_PROMOTION_RESTARTS=0

    # The driver runs as the desktop user; the payload is synthetic key
    # material, so it gets a private copy that is removed after the import.
    local payload="$ARTIFACT_DIR/.payload-a.txt"
    install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 "$FIXTURE_DIR/payload-a.txt" "$payload"

    profiles_host_path
    PROFILES_INITIAL_RULES="$(ip -4 rule show)"
    profiles_note "host default route: $PROFILES_HOST_DEFAULT"

    profiles_row "7: import a role from payload A"
    profiles_ui_step "import:$PROFILES_ROLE:$payload"
    rm -f "$payload"
    # The import is promoted the only way a managed install offers; the
    # helper logs the gap and re-reads the core invocation after its start.
    profiles_promote_staged_add "$PROFILES_ROLE"
    profiles_wait_role "$PROFILES_ROLE" "r[\"state\"]" 30 "role state after the import"
    [[ "$(profiles_field "$PROFILES_ROLE" "r[\"protocol\"]")" == "amneziawg2" ]] || fail "profiles: imported role is not amneziawg2"
    [[ "$(profiles_field "$PROFILES_ROLE" "r.get(\"desired_enabled\")")" == "False" ]] || fail "profiles: an imported role is desired before CONNECT"
    [[ "$(profiles_field "$PROFILES_ROLE" "(r.get(\"configured\") or {}).get(\"awg\", {}).get(\"allowed_ips\")")" == "['0.0.0.0/0']" ]] \
        || fail "profiles: the imported role does not carry the payload's AllowedIPs"
    # The systemd invocation changes on every start, automatic or manual;
    # NRestarts counts automatic ones only.
    PROFILES_BASE_INVOCATION="$(systemctl show kikimora-core -p InvocationID --value)"
    # The UI reconnects to the restarted core on its own; give it a moment.
    sleep 8

    profiles_row "8: CONNECT"
    profiles_ui_step "role-action:$PROFILES_ROLE:CONNECT"
    profiles_wait_role "$PROFILES_ROLE" "(r[\"state\"], (r.get(\"publication\") or {}).get(\"published\")) if r[\"state\"] == \"Ready\" and (r.get(\"publication\") or {}).get(\"published\") else None" 90 "state, publication published"

    profiles_row "9: the tunnel carries data"
    sleep 5
    profiles_check "marker by address through the role interface" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_check "host default route is not the tunnel" \
        bash -c '! ip -4 route show default | grep -q " kk-"'

    PROFILES_READY_RULES="$(ip -4 rule show)"

    profiles_row "10: the role becomes the default route"
    profiles_ui_step "default:$PROFILES_ROLE"
    profiles_wait_role "$PROFILES_ROLE" "s[\"bypass_mode\"] if s[\"bypass_mode\"] == \"$PROFILES_ROLE\" and s[\"profile_defaults\"].get(\"default\") == \"$PROFILES_ROLE\" and not s[\"composition_transition\"][\"active\"] else None" 30 "bypass mode, profile default"
    address="$(profiles_name_address)"
    [[ -n "$address" ]] || fail "profiles: $PROFILES_NAME did not resolve through Leshy"
    profiles_note "$PROFILES_NAME resolves to $address"
    for _ in $(seq 1 10); do
        ip -4 route get "$address" | grep -q "dev kk-$PROFILES_ROLE" && break
        sleep 1
    done
    profiles_check "the resolved address routes through the role interface" \
        bash -c "ip -4 route get $address | grep -q 'dev kk-$PROFILES_ROLE'"
    answer="$(curl -s -m 8 "http://$PROFILES_NAME/")"
    profiles_note "http://$PROFILES_NAME/ answered '${answer}'"
    [[ "$answer" == "$marker_a" ]] || fail "profiles: the name did not return marker '$marker_a' through the default route (got '$answer')"
    profiles_check "host default route and LAN path unchanged while the role owns the default" profiles_host_path_unchanged
    profiles_check "ip rules unchanged by the default-route change" profiles_rules_unchanged "$PROFILES_READY_RULES"
    profiles_check "no default route points into the tunnel" bash -c '! ip -4 route show table all | grep "^default" | grep -q " kk-"'

    profiles_row "11: DISCONNECT releases the default route"
    profiles_ui_step "role-action:$PROFILES_ROLE:DISCONNECT"
    profiles_snapshot
    profiles_wait_role "$PROFILES_ROLE" "s[\"bypass_mode\"] if s[\"bypass_mode\"] == \"direct\" and r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" 60 "bypass mode, role state"
    profiles_check "no selected route is registered" \
        bash -c "! grep -q '\"prefix\"' /var/lib/kikimora/toads/$PROFILES_ROLE/selected-routes.json 2>/dev/null && ! kk status --json | grep -q '\"registered\":[1-9]'"
    profiles_check "the role interface is gone" bash -c "! ip link show dev kk-$PROFILES_ROLE"
    profiles_check "the endpoint rule is gone" bash -c '! ip -4 rule show | grep -q 51890'
    profiles_check "the generated config has no zone" bash -c "! grep -q '^\[\[zones\]\]' /etc/kikimora/leshy/config.toml"
    address="$(profiles_name_address)"
    [[ -n "$address" ]] || fail "profiles: $PROFILES_NAME stopped resolving after the disconnect"
    profiles_check "the resolved address no longer uses the tunnel" \
        bash -c "! ip -4 route get $address | grep -q ' kk-'"
    profiles_check "host default route and LAN path unchanged after the disconnect" profiles_host_path_unchanged

    profiles_no_restart "8-11"

    profiles_row "12: a second role and profile B"
    local payload_b="$ARTIFACT_DIR/.payload-b.txt"
    install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 "$FIXTURE_DIR/payload-b.txt" "$payload_b"
    profiles_ui_step "import:$PROFILES_ROLE_B:$payload_b"
    rm -f "$payload_b"
    profiles_promote_staged_add "$PROFILES_ROLE_B"
    profiles_wait_role "$PROFILES_ROLE_B" "r[\"state\"] if r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" 30 "role state after the import"
    [[ "$(profiles_field "$PROFILES_ROLE_B" "r[\"protocol\"]")" == "amneziawg2" ]] || fail "profiles: the second imported role is not amneziawg2"
    profiles_check "the committed marker lists both role zones" python3 -c \
        'import json,sys; sys.exit(0 if sorted(json.load(open(sys.argv[1]))["managed_zones"]) == sorted(sys.argv[2:]) else 1)' \
        /etc/kikimora/toads/leshy-managed.json "$PROFILES_ROLE" "$PROFILES_ROLE_B"
    profiles_ui_step "profile-create:$PROFILES_PROFILE_B:$PROFILES_ROLE_B"
    profiles_wait_role "$PROFILES_ROLE_B" "r.get(\"profiles\") if \"$PROFILES_PROFILE_B\" in (r.get(\"profiles\") or []) else None" 15 "profiles of the second role"
    profiles_snapshot
    [[ "$(profiles_json "\"$PROFILES_PROFILE_B\" in s.get(\"profiles\", [])")" == "True" ]] \
        || fail "profiles: $PROFILES_PROFILE_B is not a profile after its creation"
    profiles_check "the active profile did not change on creation" \
        bash -c "! kk status --json | grep -q '\"active_profile\":\"$PROFILES_PROFILE_B\"'"

    profiles_row "13: profile B stores its disconnected role as its future default"
    profiles_ui_step "profile-default:$PROFILES_PROFILE_B:$PROFILES_ROLE_B"
    profiles_snapshot
    profiles_wait_role "$PROFILES_ROLE_B" "(\"$PROFILES_PROFILE_B\", s[\"bypass_mode\"], s.get(\"active_profile\")) if s[\"profile_defaults\"].get(\"$PROFILES_PROFILE_B\") == \"$PROFILES_ROLE_B\" and s.get(\"active_profile\") == \"default\" and s[\"bypass_mode\"] == \"direct\" and r[\"state\"] == \"Stopped\" else None" 30 "profile B default, bypass mode, active profile"
    profiles_check "the generated config still has no zone" bash -c "! grep -q '^\\[\\[zones\\]\\]' /etc/kikimora/leshy/config.toml"

    profiles_row "14: switch A to B and back in one action each"
    # Row 11 disconnects the effective default owner through the protected
    # direct handover, which also records `direct` as profile A's preference.
    # Restore A's explicit preference while its role is Ready so this row
    # actually exercises both profile-owner handovers instead of assuming the
    # preference from row 10 survived DISCONNECT.
    profiles_ui_step "role-action:$PROFILES_ROLE:CONNECT"
    profiles_wait_role "$PROFILES_ROLE" \
        "r[\"state\"] if r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") else None" \
        90 "first role Ready before restoring profile A default"
    profiles_ui_step "profile-default:default:$PROFILES_ROLE"
    profiles_wait_role "$PROFILES_ROLE" \
        "(s.get(\"profile_defaults\") or {}).get(\"default\") if s.get(\"active_profile\") == \"default\" and s[\"bypass_mode\"] == \"$PROFILES_ROLE\" else None" \
        90 "profile A default owner restored"
    profiles_check "marker by address through profile A before switching" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_ui_step "profile-switch:$PROFILES_PROFILE_B"
    profiles_snapshot
    profiles_wait_role "$PROFILES_ROLE_B" "(\"$PROFILES_PROFILE_B\", s[\"bypass_mode\"], r[\"state\"]) if s.get(\"active_profile\") == \"$PROFILES_PROFILE_B\" and s[\"bypass_mode\"] == \"$PROFILES_ROLE_B\" and not s[\"composition_transition\"][\"active\"] and r[\"state\"] == \"Ready\" and (r.get(\"publication\") or {}).get(\"published\") else None" 90 "active profile, bypass mode, second role"
    profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Stopped\" else None" 30 "first role after the switch to B"
    profiles_check "marker by address through the second role interface" \
        bash -c "[[ \"\$(curl -s -m 8 --interface kk-$PROFILES_ROLE_B http://$dest:$port/)\" == \"$marker_b\" ]]"
    address="$(profiles_name_address)"
    [[ -n "$address" ]] || fail "profiles: $PROFILES_NAME did not resolve through Leshy under profile B"
    profiles_note "$PROFILES_NAME resolves to $address under profile B"
    for _ in $(seq 1 10); do
        ip -4 route get "$address" | grep -q "dev kk-$PROFILES_ROLE_B" && break
        sleep 1
    done
    profiles_check "the resolved address routes through the second role interface" \
        bash -c "ip -4 route get $address | grep -q 'dev kk-$PROFILES_ROLE_B'"
    answer="$(curl -s -m 8 "http://$PROFILES_NAME/")"
    profiles_note "http://$PROFILES_NAME/ answered '${answer}'"
    [[ "$answer" == "$marker_b" ]] || fail "profiles: the name did not return marker '$marker_b' through profile B (got '$answer')"
    profiles_check "host default route and LAN path unchanged while profile B owns the default" profiles_host_path_unchanged
    profiles_check "no default route points into the tunnel" bash -c '! ip -4 route show table all | grep "^default" | grep -q " kk-"'
    profiles_ui_step "profile-switch:default"
    # B->A connects A's stored default (role-a, row 10) and hands over from
    # role-b, so A does not return to "direct".
    profiles_snapshot
    profiles_wait_role "$PROFILES_ROLE" "(\"default\", s[\"bypass_mode\"], r[\"state\"]) if s.get(\"active_profile\") == \"default\" and s[\"bypass_mode\"] == \"$PROFILES_ROLE\" and not s[\"composition_transition\"][\"active\"] else None" 90 "active profile, bypass mode, first role"
    # The switch moves only the target profile's default (planProfileSwitch
    # stages and connects it and runs the handover); the specification of row
    # 14 says nothing about the other profile's role, so its state is recorded,
    # not asserted.
    profiles_note "second role after the switch back: $(profiles_field "$PROFILES_ROLE_B" "str(r[\"state\"])")"
    # The switch rewrites the desired state while the handover runs; the
    # inactive profile's stored preference is read once the switch is over.
    stored_default=""
    for _ in $(seq 1 30); do
        profiles_snapshot
        stored_default="$(profiles_json "repr(s.get(\"profile_defaults\", {}).get(\"$PROFILES_PROFILE_B\"))")"
        [[ "$stored_default" == "'$PROFILES_ROLE_B'" ]] && break
        sleep 1
    done
    profiles_note "profile B stored default after the switch back: $stored_default"
    profiles_check "profile B keeps its stored default after the switch back" \
        test "$stored_default" = "'$PROFILES_ROLE_B'"
    # "Ready" in the status precedes the tunnel carrying data: the handover
    # brings the interface up a moment later (lab VM 2026-12-13: one run
    # answered nothing on the first request right after the switch).
    answer=""
    for _ in $(seq 1 20); do
        sleep 1
        answer="$(curl -s -m 4 --interface "kk-$PROFILES_ROLE" "http://$dest:$port/")"
        [[ "$answer" == "$marker_a" ]] && break
    done
    profiles_note "marker by address through the first role interface after the switch back: '${answer}'"
    profiles_check "marker by address through the first role interface after the switch back" \
        test "$answer" = "$marker_a"
    profiles_check "host default route and LAN path unchanged after the switch back" profiles_host_path_unchanged

    profiles_row "15: edit the connected role display name through safe reload"
    old_display="$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("display_name")')"
    old_endpoint="$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')"
    old_generation="$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')"
    [[ -n "$old_display" && -n "$old_endpoint" && "$old_generation" != 0 ]] \
        || fail "profiles: role A has no display, endpoint or process generation baseline"
    PROFILES_ROLE_DISPLAY="role-a safe reload"
    profiles_ui_step "role-config:$PROFILES_ROLE:display:$PROFILES_ROLE_DISPLAY"
    profiles_wait_role "$PROFILES_ROLE" "(r[\"state\"], r.get(\"generation\"), (r.get(\"configured\") or {}).get(\"display_name\")) if r[\"state\"] == \"Ready\" and r.get(\"generation\", 0) > $old_generation and (r.get(\"configured\") or {}).get(\"display_name\") == \"$PROFILES_ROLE_DISPLAY\" else None" 60 "replacement generation, display name and Ready state"
    profiles_check "successful edit changes the display name" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("display_name")')" != "$old_display"
    profiles_check "successful edit preserves the configured endpoint" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')" = "$old_endpoint"
    profiles_check "successful edit leaves the default owner and policy healthy" \
        bash -c "kk status --json | grep -q '\"bypass_mode\":\"$PROFILES_ROLE\"' && ! kk status --json | grep -q '\"route_authority_error\":\"'"
    profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Ready\" else None" 20 "role Ready after successful edit"
    profiles_check "marker after successful live configuration reload" \
        bash -c "[[ \"\$(curl -s -m 8 --interface kk-$PROFILES_ROLE http://$dest:$port/)\" == \"$marker_a\" ]]"
    profiles_check "host default route and LAN path unchanged after successful edit" profiles_host_path_unchanged

    profiles_row "16: reject an invalid display edit and retain the working config"
    rejected_generation="$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')"
    profiles_ui_step "role-config-reject:$PROFILES_ROLE:display: bad "
    profiles_snapshot
    profiles_check "rejected edit leaves the configured display name unchanged" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("display_name")')" = "$PROFILES_ROLE_DISPLAY"
    profiles_check "rejected edit does not replace the running generation" \
        test "$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')" = "$rejected_generation"
    profiles_check "rejected edit leaves the role Ready" \
        test "$(profiles_field "$PROFILES_ROLE" 'r.get("state")')" = Ready
    profiles_check "rejected edit leaves the endpoint unchanged" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')" = "$old_endpoint"
    profiles_check "old config still carries the fixture marker after rejection" \
        bash -c "[[ \"\$(curl -s -m 8 --interface kk-$PROFILES_ROLE http://$dest:$port/)\" == \"$marker_a\" ]]"
    profiles_check "host default route and LAN path unchanged after rejected edit" profiles_host_path_unchanged

    profiles_row "18: rename and remove profile B"
    # Before the role removal: a retirement at resources_clean blocks policy
    # mutations until the next core start finalizes it.
    profiles_ui_step "profile-rename:$PROFILES_PROFILE_B:$PROFILES_PROFILE_B_RENAMED"
    profiles_snapshot
    for _ in $(seq 1 15); do
        [[ "$(profiles_json "\"$PROFILES_PROFILE_B_RENAMED\" in s.get(\"profiles\", [])")" == "True" ]] && break
        profiles_snapshot; sleep 1
    done
    profiles_check "the renamed profile is listed and the old name is gone" python3 -c \
        'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if sys.argv[2] in s["profiles"] and sys.argv[3] not in s["profiles"] else 1)' \
        "$ARTIFACT_DIR/core-snapshot.json" "$PROFILES_PROFILE_B_RENAMED" "$PROFILES_PROFILE_B"
    profiles_check "the stored default followed the renamed profile" python3 -c \
        'import json,sys; s=json.load(open(sys.argv[1])); d=s["profile_defaults"]; sys.exit(0 if d.get(sys.argv[2]) == sys.argv[3] and sys.argv[4] not in d else 1)' \
        "$ARTIFACT_DIR/core-snapshot.json" "$PROFILES_PROFILE_B_RENAMED" "$PROFILES_ROLE_B" "$PROFILES_PROFILE_B"
    profiles_ui_step "profile-remove:$PROFILES_PROFILE_B_RENAMED"
    profiles_snapshot
    for _ in $(seq 1 15); do
        [[ "$(profiles_json "\"$PROFILES_PROFILE_B_RENAMED\" not in s.get(\"profiles\", [])")" == "True" ]] && break
        profiles_snapshot; sleep 1
    done
    profiles_check "only the default profile remains" python3 -c \
        'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["profiles"] == ["default"] else 1)' \
        "$ARTIFACT_DIR/core-snapshot.json"
    profiles_check "the active profile is still default" python3 -c \
        'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("active_profile", "default") == "default" else 1)' \
        "$ARTIFACT_DIR/core-snapshot.json"
    profiles_row "17: remove the stopped non-owner roles live"
    # Row 14 leaves the first role as the default owner and the second one
    # Ready. An owner cannot be retired, and a loaded role is not a "stopped
    # non-owner" (09G W6.7 row 17): return the default preference to direct,
    # then stop both connected roles through their own actions before removal.
    profiles_snapshot
    if [[ "$(profiles_field "$PROFILES_ROLE_B" "r.get(\"desired_enabled\")")" == "True" ]]; then
        profiles_ui_step "role-action:$PROFILES_ROLE_B:DISCONNECT"
        profiles_wait_role "$PROFILES_ROLE_B" "r[\"state\"] if r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" 60 "second role state"
    fi
    if [[ "$(profiles_json "repr((s.get(\"profile_defaults\") or {}).get(\"default\"))")" != "'direct'" ]]; then
        profiles_ui_step "default:direct"
        profiles_wait_role "$PROFILES_ROLE" "s[\"bypass_mode\"] if s[\"bypass_mode\"] == \"direct\" and s[\"profile_defaults\"][\"default\"] == \"direct\" and not s[\"composition_transition\"][\"active\"] else None" 30 "bypass mode, profile default after the preference returned to direct"
        profiles_ui_step "wait-mutation"
    fi
    if [[ "$(profiles_field "$PROFILES_ROLE" "r.get(\"desired_enabled\")")" == "True" ]]; then
        profiles_ui_step "role-action:$PROFILES_ROLE:DISCONNECT"
        profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" 60 "first role state before removal"
    fi
    profiles_ui_step "role-remove:$PROFILES_ROLE"
    for _ in $(seq 1 30); do
        profiles_snapshot
        [[ "$(profiles_json "[r[\"id\"] for r in s.get(\"roles\", [])]")" == "['$PROFILES_ROLE_B']" ]] && break
        sleep 1
    done
    profiles_check "only the second role is loaded" \
        bash -c "! test -e /etc/kikimora/toads/$PROFILES_ROLE.toml && test -e /etc/kikimora/toads/$PROFILES_ROLE_B.toml"
    profiles_ui_step "wait-mutation"
    profiles_ui_step "role-remove:$PROFILES_ROLE_B"
    local gone=""
    for _ in $(seq 1 30); do
        profiles_snapshot
        [[ "$(profiles_json "len(s.get(\"roles\", []))")" == "0" ]] && { gone=1; break; }
        sleep 1
    done
    [[ -n "$gone" ]] || fail "profiles: the role is still loaded after its removal"
    profiles_check "no role configuration remains" bash -c "! ls /etc/kikimora/toads/*.toml 2>/dev/null"
    profiles_no_restart "12-17"
    # The UI removes a role card as soon as Core drops it from the in-memory
    # registry, before the same request finishes marker/config reconciliation,
    # the permitted Leshy reload and the final durable tombstone clear. Wait
    # for that in-flight live retirement to finish, but keep the check strict:
    # a lifecycle record still present after this bounded window is a failure.
    for _ in $(seq 1 90); do
        [[ ! -e /var/lib/kikimora/core/managed-role-lifecycle.json ]] && break
        sleep 1
    done
    # A live removal must finish in the session; no Core start is used to
    # repair a stuck journal.
    profiles_check "no retirement is pending after the live removals" bash -c '! test -e /var/lib/kikimora/core/managed-role-lifecycle.json'
    profiles_check "the committed marker lists no zone after the live removals" python3 -c \
        'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["managed_zones"] == [] else 1)' \
        /etc/kikimora/toads/leshy-managed.json
    profiles_check "the core holds no route-authority error after the live removals" \
        bash -c "! kk status --json | grep -q '\"route_authority_error\":\"'"
    # One controlled start proves the result is durable.
    profiles_note "one controlled core start checks that the removals are durable"
    systemctl restart kikimora-core.service
    for _ in $(seq 1 60); do
        kk status --json 2>/dev/null | grep -q '"startup_ready":true' && break
        sleep 1
    done
    profiles_check "no selected-route record remains" \
        bash -c '! grep -l "\"prefix\"" /var/lib/kikimora/toads/*/selected-routes.json 2>/dev/null | grep -q .'
    profiles_check "the committed marker lists no zone" python3 -c \
        'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["managed_zones"] == [] else 1)' \
        /etc/kikimora/toads/leshy-managed.json
    profiles_check "no retirement is pending after the start" bash -c '! test -e /var/lib/kikimora/core/managed-role-lifecycle.json'
    profiles_check "the core holds no route-authority error after the start" bash -c "! kk status --json | grep -q '\"route_authority_error\":\"'"
    profiles_check "the core is active after the start" systemctl is-active --quiet kikimora-core.service
    profiles_check "only the default profile remains at the end" python3 -c \
        'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["profiles"] == ["default"] else 1)' \
        "$ARTIFACT_DIR/core-snapshot.json"

    profiles_row "teardown"
    bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" down "$FIXTURE_DIR" >>"$ARTIFACT_DIR/fixture.log" 2>&1 \
        || fail "profiles: the fixture left something behind (see $ARTIFACT_DIR/fixture.log)"
    profiles_check "no role interface remains" bash -c '! ip -o link show | grep -q ": kk-"'
    profiles_check "no fixture route remains" bash -c '! ip -4 route show | grep -E "10\.99\.1[12]\."'
    profiles_check "no endpoint rule remains" bash -c '! ip -4 rule show | grep -q 51890'
    profiles_check "no park row remains" bash -c '! ip -4 route show table all type unreachable | grep -q .'
    profiles_check "host default route and LAN path are the ones the phase started with" profiles_host_path_unchanged
    profiles_check "ip rules are the ones the phase started with" profiles_rules_unchanged "$PROFILES_INITIAL_RULES"
    profiles_snapshot
    cp "$ARTIFACT_DIR/core-snapshot.json" "$ARTIFACT_DIR/core-snapshot-final.json"
    printf 'profiles_journey_complete\n' | tee -a "$PROFILES_STEPS_LOG"
}

run_role_config_recovery_journey() {
    local old_display old_endpoint old_generation new_generation ui_before ui_after core_before
    local core_before_ui core_restarts_before
    local dest port marker_a marker_b fixture_state role_b_state role_b_desired
    PROFILES_STEPS_LOG="$ARTIFACT_DIR/role-config-steps.log"
    PROFILES_CHECKS_LOG="$ARTIFACT_DIR/role-config-checks.log"
    : >"$PROFILES_STEPS_LOG"
    : >"$PROFILES_CHECKS_LOG"
    systemctl is-active --quiet kikimora-core.service || fail "role-config: kikimora-core.service is not active before fixture seeding"
    profiles_snapshot
    [[ "$(profiles_json 's.get("managed_mode")')" == "True" ]] \
        || fail "role-config: managed routing is not active before fixture seeding"
    profiles_seed_role_config_fixture_if_needed
    profiles_row "preconditions for rows 15-16, 19-21, 26"
    systemctl is-active --quiet kikimora-core.service || fail "role-config: kikimora-core.service is not active"
    profiles_snapshot
    [[ "$(profiles_json 's.get("managed_mode")')" == "True" ]] \
        || fail "role-config: managed routing is not active"
    [[ -n "$(profiles_field "$PROFILES_ROLE" 'r["id"]')" && -n "$(profiles_field "$PROFILES_ROLE_B" 'r["id"]')" ]] \
        || fail "role-config: expected the existing role-a and role-b fixture roles"
    [[ "$(profiles_field "$PROFILES_ROLE" 'r["protocol"]')" == "amneziawg2" ]] \
        || fail "role-config: role-a is not the expected AWG fixture role"

    # This phase resumes roles imported by the profiles phase. Reusing the
    # manifest is essential: a new random fixture would have different peer
    # keys, so a successful fixture selftest would not prove these roles can
    # connect to it. Compare only public keys and never print them.
    [[ -f "$FIXTURE_DIR/manifest.json" ]] \
        || fail "role-config: reuse the fixture manifest from the import phase"
    [[ "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("peer_public_key", "")')" == \
       "$(jq -r '.a.server.public_key_base64' "$FIXTURE_DIR/manifest.json")" ]] \
        || fail "role-config: fixture A key does not match the already imported role; reuse the profiles-phase fixture directory"
    [[ "$(profiles_field "$PROFILES_ROLE_B" '(r.get("configured") or {}).get("awg", {}).get("peer_public_key", "")')" == \
       "$(jq -r '.b.server.public_key_base64' "$FIXTURE_DIR/manifest.json")" ]] \
        || fail "role-config: fixture B key does not match the already imported role; reuse the profiles-phase fixture directory"

    ip -ts monitor route >"$ARTIFACT_DIR/host-route-monitor.log" 2>&1 &
    PROFILES_ROUTE_MONITOR_PID=$!
    profiles_host_path
    PROFILES_INITIAL_RULES="$(ip -4 rule show)"
    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" up "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: the fixture did not come up"
    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" selftest "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: fixture selftest failed"
    # Recovery may intentionally leave every role stopped. Before CONNECT,
    # each fixture endpoint must use the physical main-route path and never an
    # AWG interface. The connected-role checks below additionally require the
    # strict endpoint-policy table pin (51890).
    profiles_check "stopped fixture endpoints use the physical underlay" \
        bash -c 'ip -4 route get 10.99.11.2 | grep -q " via " && ! ip -4 route get 10.99.11.2 | grep -q " dev w67" && ip -4 route get 10.99.12.2 | grep -q " via " && ! ip -4 route get 10.99.12.2 | grep -q " dev w67"'

    # Existing Toad sockets can already have conntrack entries for the
    # configured endpoint before the fixture installs its local NAT. Restart
    # Core now so each desired role opens a fresh UDP flow through that NAT;
    # this keeps the fixture deterministic without changing the product's
    # physical-underlay endpoint policy. Row 11's restart proof below remains
    # a separate restart after the connected-role edit.
    systemctl restart kikimora-core.service \
        || fail "role-config: Core preflight restart failed"
    for _ in $(seq 1 120); do
        if systemctl is-active --quiet kikimora-core.service && \
           kk status --json 2>/dev/null | grep -q '"startup_ready":true'; then
            break
        fi
        sleep 1
    done
    systemctl is-active --quiet kikimora-core.service \
        || fail "role-config: Core did not return after fixture preflight restart"
    kk status --json 2>/dev/null | grep -q '"startup_ready":true' \
        || fail "role-config: Core startup readiness gate failed after fixture preflight restart"

    dest="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["destination"])' "$FIXTURE_DIR/fixture.json")"
    port="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["destination_port"])' "$FIXTURE_DIR/fixture.json")"
    marker_a="$(cat "$FIXTURE_DIR/expect-a.txt")"
    marker_b="$(cat "$FIXTURE_DIR/expect-b.txt")"
    profiles_note "fixture selftest passed; marker A is $marker_a"

    if [[ "$(profiles_field "$PROFILES_ROLE" 'r.get("desired_enabled")')" == True ]]; then
        profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") else None" 90 "role A reconnects to the matching fixture"
    fi
    if [[ "$(profiles_field "$PROFILES_ROLE_B" 'r.get("desired_enabled")')" == True ]]; then
        profiles_wait_role "$PROFILES_ROLE_B" "r[\"state\"] if r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") else None" 90 "role B reconnects to the matching fixture"
        profiles_check "role B reaches its matching fixture marker after preflight restart" \
            profiles_marker_by_address "$dest" "$port" "$marker_b" "$PROFILES_ROLE_B"
    fi
    core_before_ui="$(systemctl show kikimora-core -p InvocationID --value)"
    printf '%s\n' "$core_before_ui" >"$ARTIFACT_DIR/core-invocation-before-ui-restart.txt"

    role_b_state="$(profiles_field "$PROFILES_ROLE_B" 'r.get("state")')"
    role_b_desired="$(profiles_field "$PROFILES_ROLE_B" 'r.get("desired_enabled")')"
    if [[ "$(profiles_field "$PROFILES_ROLE" 'r["state"]')" != Stopped || \
          "$(profiles_field "$PROFILES_ROLE" 'r.get("desired_enabled")')" != False ]]; then
        profiles_ui_step "role-action:$PROFILES_ROLE:DISCONNECT"
        profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") else None" 60 "role A stopped through its own action"
    fi
    profiles_check "per-role disconnect leaves role B unchanged" \
        profiles_role_unchanged "$PROFILES_ROLE_B" "$role_b_state" "$role_b_desired"
    profiles_ui_step "role-action:$PROFILES_ROLE:CONNECT"
    profiles_wait_role "$PROFILES_ROLE" "r[\"state\"] if r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") else None" 90 "role A Ready before connected edit"
    profiles_check "connected role A endpoint is policy-pinned through the physical underlay" \
        bash -c 'ip -4 route get 10.99.11.2 | grep -q "table 51890" && ip -4 route get 10.99.11.2 | grep -q " via " && ! ip -4 route get 10.99.11.2 | grep -q " dev w67"'
    role_b_state="$(profiles_field "$PROFILES_ROLE_B" 'r.get("state")')"
    role_b_desired="$(profiles_field "$PROFILES_ROLE_B" 'r.get("desired_enabled")')"
    if [[ "$role_b_state" == Ready && "$role_b_desired" == True ]]; then
        profiles_check "connected role B endpoint is policy-pinned through the physical underlay" \
            bash -c 'ip -4 route get 10.99.12.2 | grep -q "table 51890" && ip -4 route get 10.99.12.2 | grep -q " via " && ! ip -4 route get 10.99.12.2 | grep -q " dev w67"'
    elif [[ "$role_b_state" == Stopped && "$role_b_desired" == False ]]; then
        profiles_check "stopped role B endpoint uses the physical underlay" \
            bash -c 'ip -4 route get 10.99.12.2 | grep -q " via " && ! ip -4 route get 10.99.12.2 | grep -q " dev w67"'
    else
        fail "role-config: role B has no proven connected or stopped endpoint state"
    fi
    profiles_check "role A reaches its matching fixture marker before connected edit" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_check "per-role connect leaves role B unchanged" \
        profiles_role_unchanged "$PROFILES_ROLE_B" "$role_b_state" "$role_b_desired"
    if [[ "$(profiles_json 's.get("bypass_mode")')" != "$PROFILES_ROLE" ]]; then
        profiles_ui_step "default:$PROFILES_ROLE"
    fi
    profiles_wait_role "$PROFILES_ROLE" "s[\"bypass_mode\"] if s[\"bypass_mode\"] == \"$PROFILES_ROLE\" and r[\"state\"] == \"Ready\" else None" 60 "row 11 default owner before edit"

    profiles_row "15: edit the connected role display through safe reload"
    old_display="$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("display_name")')"
    old_endpoint="$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')"
    old_generation="$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')"
    [[ -n "$old_display" && -n "$old_endpoint" && "$old_generation" != 0 ]] \
        || fail "role-config: role A has no endpoint/display/generation baseline"
    PROFILES_ROLE_DISPLAY="role-a safe reload $(date +%s)"
    : >"$ARTIFACT_DIR/role-config-marker-probe.log"
    profiles_probe_after_generation "$PROFILES_ROLE" "$old_generation" "$dest" "$port" "$marker_a" \
        >>"$ARTIFACT_DIR/role-config-marker-probe.log" 2>&1 &
    PROFILES_RELOAD_PROBE_PID=$!
    profiles_ui_step "role-config:$PROFILES_ROLE:display:$PROFILES_ROLE_DISPLAY"
    wait "$PROFILES_RELOAD_PROBE_PID" || fail "role-config: replacement tunnel did not carry its fixture marker"
    PROFILES_RELOAD_PROBE_PID=""
    profiles_note "replacement generation carried the fixture marker while the UI awaited Ready"
    profiles_wait_role "$PROFILES_ROLE" "(r[\"state\"], r.get(\"generation\"), (r.get(\"configured\") or {}).get(\"display_name\")) if r[\"state\"] == \"Ready\" and r.get(\"generation\", 0) > $old_generation and (r.get(\"configured\") or {}).get(\"display_name\") == \"$PROFILES_ROLE_DISPLAY\" else None" 90 "replacement generation with edited display and Ready state"
    new_generation="$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')"
    profiles_check "safe reload advances the role process generation" test "$new_generation" -gt "$old_generation"
    profiles_check "safe reload preserves the endpoint" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')" = "$old_endpoint"
    profiles_check "the tunnel still carries the fixture marker after safe reload" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_check "the default owner and route authority remain healthy" \
        bash -c "kk status --json | grep -q '\"bypass_mode\":\"$PROFILES_ROLE\"' && ! kk status --json | grep -q '\"route_authority_error\":\"'"
    profiles_check "the host default route and LAN path are unchanged" profiles_host_path_unchanged

    profiles_row "16: reject one invalid edit and prove the old config still works"
    old_generation="$new_generation"
    profiles_ui_step "role-config-reject:$PROFILES_ROLE:display: bad "
    profiles_snapshot
    profiles_check "rejected edit keeps the prior configured display" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("display_name")')" = "$PROFILES_ROLE_DISPLAY"
    profiles_check "rejected edit does not replace the running generation" \
        test "$(profiles_field "$PROFILES_ROLE" 'r.get("generation", 0)')" = "$old_generation"
    profiles_check "rejected edit leaves the old role Ready" \
        test "$(profiles_field "$PROFILES_ROLE" 'r.get("state")')" = Ready
    profiles_check "rejected edit preserves the old endpoint" \
        test "$(profiles_field "$PROFILES_ROLE" '(r.get("configured") or {}).get("awg", {}).get("endpoint")')" = "$old_endpoint"
    profiles_check "the old config still reaches the peer after rejection" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_check "rejected edit leaves no role-update journal" \
        bash -c '! test -e /var/lib/kikimora/core/role-config-update.json'
    profiles_check "the host default route and LAN path remain unchanged" profiles_host_path_unchanged

    profiles_row "supplemental: DISCONNECT a Recovering owner with live bypass records"
    address="$(profiles_name_address)"
    [[ -n "$address" ]] || fail "role-config: Leshy did not resolve $PROFILES_NAME before peer loss"
    answer="$(curl -s -m 8 "http://$PROFILES_NAME/" 2>/dev/null || true)"
    profiles_check "the default owner's live DNS route carries the fixture marker" test "$answer" = "$marker_a"
    profiles_wait_role "$PROFILES_ROLE" \
        "r.get(\"selected_routes\", {}).get(\"active\", 0) if r[\"state\"] == \"Ready\" and r.get(\"selected_routes\", {}).get(\"active\", 0) > 0 else None" \
        15 "a selected bypass route is active before peer loss"

    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" down "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: could not stop the fixture peers for the recovery regression"
    # AWG2 deliberately treats a handshake as recent for 180 seconds (the
    # protocol's REJECT_AFTER_TIME). Keep the Recovering/publication/route
    # assertions strict, but allow that full health window to expire.
    profiles_wait_role "$PROFILES_ROLE" \
        "(r[\"state\"], (r.get(\"publication\") or {}).get(\"published\"), r.get(\"selected_routes\", {}).get(\"active\", 0)) if r[\"state\"] == \"Recovering\" and not (r.get(\"publication\") or {}).get(\"published\") and r.get(\"selected_routes\", {}).get(\"active\", 0) > 0 else None" \
        210 "the default owner is Recovering with its selected route evidence retained"
    profiles_check "route authority stays ready before the operator action" \
        bash -c 'kk status --json | grep -q "\"route_authority_ready\":true" && ! kk status --json | grep -q "\"route_authority_error\":\""'
    profiles_ui_step "role-action:$PROFILES_ROLE:DISCONNECT"
    profiles_wait_role "$PROFILES_ROLE" \
        "(s[\"bypass_mode\"], r[\"state\"], r.get(\"desired_enabled\")) if s[\"bypass_mode\"] == \"direct\" and r[\"state\"] == \"Stopped\" and not r.get(\"desired_enabled\") and s.get(\"route_authority_ready\") else None" \
        90 "DISCONNECT drains the Recovering owner and commits direct"
    profiles_check "DISCONNECT removes all selected-route checkpoints" profiles_no_selected_route_entries
    profiles_check "DISCONNECT removes the role interface" bash -c "! ip link show dev kk-$PROFILES_ROLE"
    profiles_check "DISCONNECT removes the endpoint policy rule" bash -c '! ip -4 rule show | grep -q 51890'
    profiles_check "DISCONNECT leaves no parked unreachable route" \
        bash -c '! ip -4 route show table all type unreachable | grep -q .'

    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" up "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: the fixture did not recover after the DISCONNECT regression"
    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" selftest "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: fixture selftest failed after the DISCONNECT regression"
    profiles_ui_step "role-action:$PROFILES_ROLE:CONNECT"
    profiles_wait_role "$PROFILES_ROLE" \
        "r[\"state\"] if r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") and (r.get(\"publication\") or {}).get(\"published\") else None" \
        90 "role A reconnects after the Recovering-owner DISCONNECT"
    profiles_check "role A still carries the fixture marker after reconnect" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_ui_step "default:$PROFILES_ROLE"
    profiles_wait_role "$PROFILES_ROLE" \
        "s[\"bypass_mode\"] if s[\"bypass_mode\"] == \"$PROFILES_ROLE\" and r[\"state\"] == \"Ready\" else None" \
        60 "role A becomes the default owner again after the recovery regression"

    profiles_row "19: restart the UI through the installed desktop entry"
    ui_before="$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)"
    [[ -n "$ui_before" ]] || fail "role-config: the UI was not running before its restart"
    pkill -u "$JOURNEY_USER" -x kikimora-ui || fail "role-config: could not stop the old UI process"
    for _ in $(seq 1 20); do
        pgrep -u "$JOURNEY_USER" -x kikimora-ui >/dev/null || break
        sleep 0.25
    done
    profiles_launch_ui
    ui_after="$UI_PID"
    [[ "$ui_after" != "$ui_before" ]] || fail "role-config: UI restart reused the old process"
    profiles_ui_step "assert-ready"
    profiles_check "the core stayed on the same invocation during UI restart" \
        test "$(systemctl show kikimora-core -p InvocationID --value)" = "$core_before_ui"

    profiles_row "20: restart Core with the connected default owner"
    core_before="$(systemctl show kikimora-core -p InvocationID --value)"
    core_restarts_before="$(systemctl show kikimora-core -p NRestarts --value)"
    printf '%s\n' "$core_before" >"$ARTIFACT_DIR/core-invocation-before-core-restart.txt"
    systemctl restart kikimora-core.service \
        || fail "role-config: Core restart command failed"
    for _ in $(seq 1 120); do
        if systemctl is-active --quiet kikimora-core.service && \
           kk status --json 2>/dev/null | grep -q '"startup_ready":true'; then
            break
        fi
        sleep 1
    done
    systemctl is-active --quiet kikimora-core.service \
        || fail "role-config: Core did not return after restart"
    profiles_snapshot
    profiles_wait_role "$PROFILES_ROLE" "(s[\"bypass_mode\"], r[\"state\"], r.get(\"desired_enabled\")) if s[\"bypass_mode\"] == \"$PROFILES_ROLE\" and r[\"state\"] == \"Ready\" and r.get(\"desired_enabled\") else None" 90 "row 11 owner and connected role after Core restart"
    profiles_check "Core has no automatic restart" test "$(systemctl show kikimora-core -p NRestarts --value)" = "$core_restarts_before"
    profiles_check "the connected role tunnel still carries the marker after Core restart" \
        profiles_marker_by_address "$dest" "$port" "$marker_a"
    profiles_check "the host default route and LAN path survive Core restart" profiles_host_path_unchanged
    profiles_ui_step "assert-ready"
    profiles_check "the authorized UI process survived Core restart" \
        test "$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)" = "$ui_after"
    profiles_check "Core invocation changed exactly for the requested restart" \
        test "$(systemctl show kikimora-core -p InvocationID --value)" != "$core_before"

    profiles_row "26: final DisconnectAll through the UI"
    profiles_ui_step "disconnect-all"
    for _ in $(seq 1 90); do
        profiles_snapshot
        fixture_state="$(profiles_json 'all(not(r.get("desired_enabled")) and r.get("state") == "Stopped" for r in s.get("roles", []))')"
        [[ "$fixture_state" == True ]] && break
        sleep 1
    done
    [[ "$fixture_state" == True ]] || fail "role-config: DisconnectAll did not stop every configured role"
    profiles_check "all configured roles are Stopped and undesired" \
        python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if all(not r.get("desired_enabled") and r.get("state")=="Stopped" for r in s.get("roles",[])) else 1)' "$ARTIFACT_DIR/core-snapshot.json"
    profiles_check "no Kikimora TUN interface remains" bash -c '! ip -brief link | grep -q "^kk-"'
    profiles_check "no selected route uses a Kikimora interface" bash -c '! ip -4 route show table all | grep -q " dev kk-"'
    profiles_check "all surviving selected-route checkpoints are empty" profiles_no_selected_route_entries
    profiles_check "no endpoint policy rule remains" bash -c '! ip -4 rule show | grep -q 51890'
    profiles_check "no parked unreachable route remains" bash -c '! ip -4 route show table all type unreachable | grep -q .'
    profiles_check "no role update journal remains" bash -c '! test -e /var/lib/kikimora/core/role-config-update.json'
    profiles_check "the core remains active and route authority is healthy" \
        bash -c 'systemctl is-active --quiet kikimora-core.service && ! kk status --json | grep -q "\"route_authority_error\":\""'
    profiles_check "the host default route and LAN path remain unchanged" profiles_host_path_unchanged

    profiles_row "fixture teardown"
    AWG_REF_BIN="$AWG_REF_BIN" W6_KEYGEN_BIN="$AWG_KEYGEN_BIN" \
        bash "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" down "$FIXTURE_DIR" \
        >>"$ARTIFACT_DIR/fixture.log" 2>&1 || fail "role-config: fixture teardown failed"
    profiles_check "no fixture interface remains" bash -c '! ip -o link show | grep -q "w67[ab]h"'
    profiles_check "no fixture endpoint NAT table remains" \
        bash -c '! nft list table ip w67_endpoint_nat >/dev/null 2>&1'
    profiles_check "host default route and LAN path are unchanged after fixture teardown" profiles_host_path_unchanged
    profiles_row "supplemental: close ProfileDrawer through its accessible button"
    profiles_ui_step "profile-close"
    profiles_snapshot
    cp "$ARTIFACT_DIR/core-snapshot.json" "$ARTIFACT_DIR/core-snapshot-final.json"
    printf 'role_config_recovery_journey_complete\n' | tee -a "$PROFILES_STEPS_LOG"
}

# ---- step 4: clean product state, install the exact candidate ----
# Stop first: a running core would make prerm set the upgrade restart marker
# and postinst would start the service again — that would defeat JRN-09.
if [[ "$PHASE" != profiles && "$PHASE" != role-config ]]; then
    systemctl stop kikimora-core.service leshy.service 2>/dev/null || true
fi
# Fresh-phase hygiene only: a stale UI from a previous run must not be
# mistaken for the journey launch. The post-reboot rows OBSERVE the
# session, so killing the autostarted UI here would fake their result.
if [[ "$PHASE" == "fresh" ]]; then
    pkill -u "$JOURNEY_USER" -x kikimora-ui 2>/dev/null || true
fi
if [[ "$PHASE" == "fresh" ]]; then
    if [[ "$(dpkg -l kikimora 2>/dev/null | grep -c '^ii' || true)" -gt 0 ]]; then
        DEBIAN_FRONTEND=noninteractive apt-get remove -y kikimora >/dev/null 2>&1 || true
    fi
    rm -rf /etc/kikimora /var/lib/kikimora /run/kikimora 2>/dev/null || true
    rm -rf "/home/$JOURNEY_USER/.config/kikimora" "/home/$JOURNEY_USER/.local/share/kikimora" 2>/dev/null || true
    # The W1 journey must start from the pre-authorization state: the desktop
    # user is NOT in the kikimora socket group and no per-user autostart
    # entry exists (acceptance row 10a later proves the off state).
    deluser "$JOURNEY_USER" kikimora 2>/dev/null || true
    systemctl disable kikimora-core.service 2>/dev/null || true
    rm -f "$USER_AUTOSTART" 2>/dev/null || true
fi
# The fresh phase installs the candidate. A post-reboot row OBSERVES what the
# persisted state does at the next login, so reinstalling there would be wrong
# on two counts: it mutates the system under observation, and it replaces
# /usr/bin/kikimora-ui under the process GNOME just launched, which leaves that
# process pointing at "kikimora-ui (deleted)". Verify the installed package
# instead, at least as strictly as installing it again would.
if [[ "$PHASE" == "profiles" || "$PHASE" == "role-config" ]]; then
    # The profiles phase drives what is installed; reinstalling would replace
    # the UI binary under the session and restart the core under observation.
    installed_version="$(dpkg-query -W -f='${Version}' kikimora 2>/dev/null || true)"
    [[ "$installed_version" == "$EXPECTED_VERSION" ]] \
        || fail "profiles: installed kikimora version ${installed_version:-none} != expected $EXPECTED_VERSION"
    dpkg --verify kikimora >"$ARTIFACT_DIR/verify.log" 2>&1 \
        || fail "profiles: installed files differ from the candidate package (see $ARTIFACT_DIR/verify.log)"
    for relative in usr/local/bin/kikimora-core usr/bin/kikimora-ui usr/share/kikimora/build-info.json; do
        [[ -f "$ARTIFACT_DIR/prov-extract/$relative" ]] \
            || fail "profiles: candidate payload is missing $relative"
        cmp -s "$ARTIFACT_DIR/prov-extract/$relative" "/$relative" \
            || fail "profiles: installed $relative differs from the exact candidate payload"
    done
    note "profiles: candidate $EXPECTED_VERSION payload and installed Core/UI/build-info match exactly (no reinstall)"
elif [[ "$PHASE" == "fresh" ]]; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y --reinstall "$CANDIDATE" \
        >"$ARTIFACT_DIR/install.log" 2>&1 || fail "candidate install failed (see $ARTIFACT_DIR/install.log)"
elif [[ "$PHASE" == "post-reboot" ]]; then
    installed_version="$(dpkg-query -W -f='${Version}' kikimora 2>/dev/null || true)"
    [[ "$installed_version" == "$EXPECTED_VERSION" ]] \
        || fail "post-reboot: installed kikimora version ${installed_version:-none} != expected $EXPECTED_VERSION"
    dpkg --verify kikimora >"$ARTIFACT_DIR/verify.log" 2>&1 \
        || fail "post-reboot: installed files differ from the candidate package (see $ARTIFACT_DIR/verify.log)"
    note "post-reboot: candidate $EXPECTED_VERSION already installed and verified (no reinstall)"
fi
cmp -s "$PACKAGE_DESKTOP" /usr/share/applications/kikimora.desktop \
    || fail "installed kikimora.desktop differs from the exact candidate payload"
note "gtk-launch payload verified: $DESKTOP_SHA256"

# ---- the VM-only polkit rule (authorized enrollment only) ----
cat > "$POLKIT_RULE" <<POLKIT
polkit.addRule(function(action, subject) {
    if (action.id == "io.github.smollgreymouse.kikimora.authorize-user" &&
        subject.user == "$JOURNEY_USER" &&
        subject.local &&
        subject.active) {
        return polkit.Result.YES;
    }
});
POLKIT
chmod 0644 "$POLKIT_RULE"
note "polkit enrollment rule installed for $JOURNEY_USER (removed on every exit)"

# ---- fresh phase: run the exact candidate desktop entry through gtk-launch
# from GNOME's local active session. The temporary trigger is separate from
# the product autostart entry, which remains disabled. ----
if [[ "$PHASE" == "fresh" ]]; then
    sudo -u "$JOURNEY_USER" mkdir -p "/home/$JOURNEY_USER/.config/autostart"
    sudo -u "$JOURNEY_USER" tee "$JOURNEY_LAUNCHER" >/dev/null <<'ENTRY'
[Desktop Entry]
Type=Application
Name=Kikimora installed journey launch
Exec=gtk-launch kikimora
Terminal=false
X-GNOME-Autostart-enabled=true
ENTRY
    note "temporary session trigger for gtk-launch kikimora installed; product autostart remains off"
    systemctl restart gdm3.service
fi

# ---- step 2: the user's active graphical session ----
# A desktop account typically owns several sessions (manager/user scopes);
# the journey must run inside the active Wayland/X11 one, not the first hit.
wait_graphical_session() {
    for _ in $(seq 1 60); do
        for sid in $(loginctl list-sessions --no-legend 2>/dev/null | awk -v u="$JOURNEY_USER" '{for (i = 2; i <= NF; i++) if ($i == u) print $1}'); do
            sid_type="$(loginctl show-session "$sid" -p Type --value 2>/dev/null || true)"
            sid_state="$(loginctl show-session "$sid" -p State --value 2>/dev/null || true)"
            if [[ "$sid_type" == "wayland" || "$sid_type" == "x11" ]] && [[ "$sid_state" == "active" ]]; then
                echo "$sid"
                return 0
            fi
        done
        sleep 2
    done
    return 1
}

SESSION_ID="$(wait_graphical_session)" || fail "no active graphical loginctl session for $JOURNEY_USER"
SESSION_TYPE="$(loginctl show-session "$SESSION_ID" -p Type --value)"
SESSION_STATE="$(loginctl show-session "$SESSION_ID" -p State --value)"
SESSION_REMOTE="$(loginctl show-session "$SESSION_ID" -p Remote --value)"
SESSION_DISPLAY="$(loginctl show-session "$SESSION_ID" -p Display --value)"
note "session $SESSION_ID: Type=$SESSION_TYPE State=$SESSION_STATE Remote=$SESSION_REMOTE Display=$SESSION_DISPLAY"
[[ "$SESSION_TYPE" == "wayland" ]] || fail "W6.7 requires a GNOME/Wayland session; got $SESSION_TYPE"
[[ "$SESSION_STATE" == "active" ]] || fail "the graphical session is not active"
[[ "$SESSION_REMOTE" == "no" ]] || fail "the graphical session is remote, not the local console session"

# ---- step 3: the existing graphical-session environment ----
XDG_RUNTIME_DIR="$RUNTIME_DIR"
DBUS_SESSION_BUS_ADDRESS="unix:path=$RUNTIME_DIR/bus"
USER_ENV="$(sudo -u "$JOURNEY_USER" env XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
    DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
    systemctl --user show-environment)" || fail "systemctl --user show-environment failed"
WAYLAND_DISPLAY="$(sed -n 's/^WAYLAND_DISPLAY=//p' <<<"$USER_ENV")"
USER_XDG_SESSION_TYPE="$(sed -n 's/^XDG_SESSION_TYPE=//p' <<<"$USER_ENV")"
USER_DISPLAY="$(sed -n 's/^DISPLAY=//p' <<<"$USER_ENV")"
USER_XDG_CURRENT_DESKTOP="$(sed -n 's/^XDG_CURRENT_DESKTOP=//p' <<<"$USER_ENV")"
XDG_DATA_HOME="$(sed -n 's/^XDG_DATA_HOME=//p' <<<"$USER_ENV")"
XDG_DATA_DIRS="$(sed -n 's/^XDG_DATA_DIRS=//p' <<<"$USER_ENV")"
[[ -n "$XDG_DATA_HOME" ]] || XDG_DATA_HOME="/home/$JOURNEY_USER/.local/share"
[[ -n "$XDG_DATA_DIRS" ]] || XDG_DATA_DIRS="/usr/local/share:/usr/share"
if [[ "$SESSION_TYPE" == "wayland" ]]; then
    [[ -n "$WAYLAND_DISPLAY" ]] || fail "the Wayland session has no WAYLAND_DISPLAY in the user environment"
    [[ "$USER_XDG_SESSION_TYPE" == "wayland" ]] || fail "the user environment is not wayland"
else
    [[ -n "$USER_DISPLAY" ]] || fail "the X11 session has no DISPLAY in the user environment"
    [[ "$USER_XDG_SESSION_TYPE" == "x11" ]] || fail "the user environment is not x11"
fi
note "graphical session env captured (type=$USER_XDG_SESSION_TYPE desktop=${USER_XDG_CURRENT_DESKTOP:-unset})"

# gtk-launch resolves desktop IDs through XDG_DATA_HOME first, then
# XDG_DATA_DIRS. Fail closed if any earlier entry shadows the candidate.
RESOLVED_DESKTOP=""
USER_DESKTOP="$XDG_DATA_HOME/applications/kikimora.desktop"
if [[ -e "$USER_DESKTOP" ]]; then
    RESOLVED_DESKTOP="$USER_DESKTOP"
else
    IFS=: read -r -a GTK_DATA_DIRS <<<"$XDG_DATA_DIRS"
    for data_dir in "${GTK_DATA_DIRS[@]}"; do
        [[ -n "$data_dir" ]] || continue
        candidate_entry="$data_dir/applications/kikimora.desktop"
        if [[ -e "$candidate_entry" ]]; then
            RESOLVED_DESKTOP="$candidate_entry"
            break
        fi
    done
fi
[[ -n "$RESOLVED_DESKTOP" ]] \
    || fail "gtk-launch cannot resolve kikimora.desktop in the session XDG paths"
[[ "$(readlink -f "$RESOLVED_DESKTOP")" == "$(readlink -f /usr/share/applications/kikimora.desktop)" ]] \
    || fail "gtk-launch would resolve $RESOLVED_DESKTOP instead of the candidate desktop entry"
printf 'resolved_desktop=%s\nxdg_data_home=%s\nxdg_data_dirs=%s\n' \
    "$RESOLVED_DESKTOP" "$XDG_DATA_HOME" "$XDG_DATA_DIRS" \
    >>"$ARTIFACT_DIR/desktop-launch.txt"

# AT-SPI accessibility bus reachable from that session; never launch a second bus.
sudo -u "$JOURNEY_USER" env XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
    DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
    gdbus call --session --dest org.a11y.Bus --object-path /org/a11y/bus \
    --method org.a11y.Bus.GetAddress >/dev/null \
    || fail "the session AT-SPI accessibility bus is not reachable"

# Qt registers its AT-SPI bridge only when the session's toolkit
# accessibility is enabled. This is a disposable-VM setup prerequisite
# (same lane as the python3-pyatspi package), never a product dependency:
# the harness fails closed instead of mutating the user's settings.
A11Y_TOOLKIT="$(sudo -u "$JOURNEY_USER" env XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
    DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
    gsettings get org.gnome.desktop.interface toolkit-accessibility 2>/dev/null || echo unavailable)"
[[ "$A11Y_TOOLKIT" == "true" ]] \
    || fail "the session has toolkit-accessibility=$A11Y_TOOLKIT; enable it in the disposable VM setup (gsettings set org.gnome.desktop.interface toolkit-accessibility true)"

# ---- dependency preflight ----
command -v gtk-launch >/dev/null || fail "gtk-launch missing (install desktop-file-utils)"
if [[ "$PHASE" == profiles || "$PHASE" == role-config ]]; then
    command -v dig >/dev/null || fail "dig missing (install dnsutils)"
    command -v curl >/dev/null || fail "curl missing"
    command -v ydotool >/dev/null || fail "ydotool missing"
    command -v wl-copy >/dev/null || fail "wl-copy missing (install wl-clipboard)"
    [[ -x "$SCRIPT_DIR/fixtures/w6-journey-peers.sh" ]] || fail "fixture script missing: $SCRIPT_DIR/fixtures/w6-journey-peers.sh"
    # The name field is typed through ydotool; the daemon is a harness
    # prerequisite of this disposable VM lane, like python3-pyatspi.
    # A previous interrupted run can leave the socket pathname behind after
    # its daemon exits. Reuse it only while a daemon is actually alive.
    if [[ -S /tmp/.ydotool_socket ]] && ! pgrep -x ydotoold >/dev/null 2>&1; then
        rm -f /tmp/.ydotool_socket
    fi
    if [[ ! -S /tmp/.ydotool_socket ]]; then
        ydotoold --socket-path=/tmp/.ydotool_socket --socket-perm=0666 &
        YDOTOOLD_PID=$!
        for _ in $(seq 1 20); do [[ -S /tmp/.ydotool_socket ]] && break; sleep 0.2; done
        [[ -S /tmp/.ydotool_socket ]] || fail "ydotoold did not create /tmp/.ydotool_socket"
    fi
fi
command -v gdbus >/dev/null || fail "gdbus missing"
sudo -u "$JOURNEY_USER" env XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
    DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
    python3 -c 'import pyatspi' || fail "python3-pyatspi missing (harness preflight)"

# ---- step 5: install assertions ----
if [[ "$PHASE" == "fresh" ]]; then
    if systemctl is-active --quiet kikimora-core.service; then
        fail "kikimora-core.service was pre-started after a fresh install (JRN-09)"
    fi
fi
note "core service state: $(systemctl is-active kikimora-core.service 2>/dev/null || echo unknown)/$(systemctl is-enabled kikimora-core.service 2>/dev/null || echo unknown)"
[[ -x /usr/bin/kikimora-ui ]] || fail "/usr/bin/kikimora-ui is not installed"
[[ -f /usr/share/applications/kikimora.desktop ]] || fail "kikimora.desktop is not installed"
# W1.6: the package stages no system-wide autostart entry.
[[ ! -f /etc/xdg/autostart/kikimora.desktop ]] \
    || fail "the package staged a system-wide /etc/xdg/autostart entry (W1.6 regression)"

# ---- steps 6-7: the UI process in the local active session ----
UI_PID=""
if [[ "$PHASE" == profiles || "$PHASE" == role-config ]]; then
    profiles_launch_ui
elif [[ "$PHASE" == "fresh" ]]; then
    # GNOME invokes the exact gtk-launch command from the temporary trigger.
    for _ in $(seq 1 60); do
        UI_PID="$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)" || true
        if [[ -n "$UI_PID" ]]; then break; fi
        sleep 1
    done
    [[ -n "$UI_PID" ]] || fail "gtk-launch kikimora never started the installed UI in the fresh session"
    rm -f "$JOURNEY_LAUNCHER"
    [[ ! -e "$USER_AUTOSTART" ]] || fail "product autostart became enabled before its UI acceptance step"
else
    # Post-reboot autostart rows: observe, do not launch. The durable
    # evidence is the UI's own log (a "ui start pid=" line written when the
    # session launched it): a live-pgrep check here would be hostage to the
    # operator's SSH session churn, which has swept GNOME-launched UIs
    # mid-observation on this lane. The boot time anchors "at the next
    # login".
    BOOT_TS="$(awk '/btime/ {print $2}' /proc/stat)"
    UI_LOG_DIR="/home/$JOURNEY_USER/.local/share/Kikimora/logs"
    UI_LOG="$UI_LOG_DIR/kikimora-ui-$(date +%Y%m%d).log"
    [[ -f "$UI_LOG" ]] || UI_LOG=""

    # 0 when the UI log holds a "ui start pid=" line from the current boot.
    ui_started_at_boot() {
        python3 - "$1" "$2" <<'PYBOOT'
import datetime
import sys

log_path, boot_ts = sys.argv[1], float(sys.argv[2])
with open(log_path, encoding="utf-8", errors="replace") as handle:
    for line in handle:
        if "ui start pid=" not in line:
            continue
        stamp = line.split(" ", 1)[0]
        try:
            when = datetime.datetime.fromisoformat(stamp).timestamp()
        except Exception:
            continue
        if when >= boot_ts:
            sys.exit(0)
sys.exit(1)
PYBOOT
    }

    if [[ "$AUTOSTART" == "off" ]]; then
        if [[ -n "$UI_LOG" ]] && ui_started_at_boot "$UI_LOG" "$BOOT_TS"; then
            fail "autostart off: a UI instance started at the next login (a per-user entry exists?)"
        fi
        note "autostart off: no UI started at the next login (the UI log has no post-boot start line)"
    else
        [[ -n "$UI_LOG" ]] || fail "autostart on: the UI log is missing ($UI_LOG)"
        ui_found=""
        for _ in $(seq 1 30); do
            if ui_started_at_boot "$UI_LOG" "$BOOT_TS"; then
                ui_found=1
                break
            fi
            sleep 1
        done
        [[ -n "$ui_found" ]] || fail "autostart on: the session never launched the UI at the next login (no ui start line)"
        UI_PID="$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)" || true
        note "autostart on: the session launched the UI at the next login (log evidence; live pid ${UI_PID:-none})"
    fi
fi

if [[ -n "$UI_PID" ]]; then
    UI_EXE="$(readlink -f "/proc/$UI_PID/exe")"
    [[ "$UI_EXE" == "/usr/bin/kikimora-ui" ]] \
        || fail "the UI process is not /usr/bin/kikimora-ui (got '${UI_EXE:-none}')"
    PROC_ENV="$(tr '\0' '\n' < "/proc/$UI_PID/environ")"
    PROC_XDG_CURRENT_DESKTOP="$(sed -n 's/^XDG_CURRENT_DESKTOP=//p' <<<"$PROC_ENV")"
    [[ "$PROC_XDG_CURRENT_DESKTOP" =~ (^|:)GNOME(:|$) ]] \
        || fail "W6.7 requires GNOME; UI environment has XDG_CURRENT_DESKTOP=${PROC_XDG_CURRENT_DESKTOP:-unset}"
    grep -Fxq "DBUS_SESSION_BUS_ADDRESS=$DBUS_SESSION_BUS_ADDRESS" <<<"$PROC_ENV" \
        || fail "the UI process lost the captured session bus"
    if [[ "$SESSION_TYPE" == "wayland" ]]; then
        grep -Fxq "WAYLAND_DISPLAY=$WAYLAND_DISPLAY" <<<"$PROC_ENV" \
            || fail "the UI process lost WAYLAND_DISPLAY"
    else
        grep -Fxq "DISPLAY=$USER_DISPLAY" <<<"$PROC_ENV" \
            || fail "the UI process lost DISPLAY"
    fi
    PROC_XDG_DATA_HOME="$(sed -n 's/^XDG_DATA_HOME=//p' <<<"$PROC_ENV")"
    PROC_XDG_DATA_DIRS="$(sed -n 's/^XDG_DATA_DIRS=//p' <<<"$PROC_ENV")"
    [[ -n "$PROC_XDG_DATA_HOME" ]] || PROC_XDG_DATA_HOME="/home/$JOURNEY_USER/.local/share"
    [[ -n "$PROC_XDG_DATA_DIRS" ]] || PROC_XDG_DATA_DIRS="/usr/local/share:/usr/share"
    PROC_DESKTOP=""
    if [[ -e "$PROC_XDG_DATA_HOME/applications/kikimora.desktop" ]]; then
        PROC_DESKTOP="$PROC_XDG_DATA_HOME/applications/kikimora.desktop"
    else
        IFS=: read -r -a PROC_DATA_DIRS <<<"$PROC_XDG_DATA_DIRS"
        for data_dir in "${PROC_DATA_DIRS[@]}"; do
            [[ -n "$data_dir" ]] || continue
            if [[ -e "$data_dir/applications/kikimora.desktop" ]]; then
                PROC_DESKTOP="$data_dir/applications/kikimora.desktop"
                break
            fi
        done
    fi
    [[ -n "$PROC_DESKTOP" ]] \
        || fail "the UI process XDG paths do not resolve kikimora.desktop"
    [[ "$(readlink -f "$PROC_DESKTOP")" == "$(readlink -f /usr/share/applications/kikimora.desktop)" ]] \
        || fail "the UI process XDG paths resolve $PROC_DESKTOP instead of the candidate desktop entry"
    if [[ "$PHASE" == profiles || "$PHASE" == role-config ]]; then
        # Launched by gtk-launch from this harness into the captured session
        # environment: the unit is the harness's own, so only the process
        # identity and the session environment are proven above.
        printf 'ui_pid=%s\nui_exe=%s\nsession_id=%s\nresolved_desktop=%s\n' \
            "$UI_PID" "$UI_EXE" "$SESSION_ID" "$PROC_DESKTOP" >>"$ARTIFACT_DIR/desktop-launch.txt"
        note "profiles: installed /usr/bin/kikimora-ui pid $UI_PID runs with the session environment"
    else
    SESSION_SCOPE="$(loginctl show-session "$SESSION_ID" -p Scope --value)"
    [[ -n "$SESSION_SCOPE" ]] || fail "loginctl returned no scope for the active session"
    PROC_CGROUP="$(tr '\n' ' ' < "/proc/$UI_PID/cgroup")"
    if [[ "$PROC_CGROUP" != *"/$SESSION_SCOPE"* ]]; then
        # GNOME does not run autostart entries inside session-N.scope: gnome-session
        # hands each entry to the user manager, which creates
        # user@<uid>.service/app.slice/app-gnome-<entry>-<pid>.scope. That is the
        # documented launch path of this harness (a temporary GNOME session entry
        # runs `gtk-launch kikimora`), so requiring the session scope rejects the
        # only way the installed desktop entry can start. The slice still proves the
        # process was launched by this user's session machinery and not by the
        # SSH-driven harness: only gnome-session creates app-gnome-* units.
        [[ "$PROC_CGROUP" == *"/user@$JOURNEY_USER_UID.service/app.slice/app-gnome-kikimora"* ]] \
            || fail "the UI PID is outside active session scope $SESSION_SCOPE and outside the GNOME autostart slice of $JOURNEY_USER ($PROC_CGROUP)"
        note "UI runs in the GNOME autostart slice of $JOURNEY_USER (not the session scope; GNOME-owned unit)"
    fi
    printf 'ui_pid=%s\nui_exe=%s\nsession_id=%s\nsession_scope=%s\nresolved_desktop=%s\n' \
        "$UI_PID" "$UI_EXE" "$SESSION_ID" "$SESSION_SCOPE" "$PROC_DESKTOP" \
        >>"$ARTIFACT_DIR/desktop-launch.txt"
    note "installed /usr/bin/kikimora-ui pid $UI_PID is in local Wayland session $SESSION_ID ($SESSION_SCOPE)"
    fi
fi

# ---- step 8: the AT-SPI journey as the same user with the same session ----
# Fresh runs authorize the first-run UI and then exercise the autostart
# control through AT-SPI. Post-reboot phases observe the persisted state.
JOURNEY_RUNTIME_DIR="$(mktemp -d "$RUNTIME_DIR/kikimora-installed-journey-XXXXXX")"
chown "$JOURNEY_USER_UID:$JOURNEY_USER_UID" "$JOURNEY_RUNTIME_DIR"
chmod 0700 "$JOURNEY_RUNTIME_DIR"
STEP_LOG="$JOURNEY_RUNTIME_DIR/at-spi-steps.jsonl"
install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 /dev/null "$STEP_LOG"
JOURNEY_LOG="$ARTIFACT_DIR/ui-journey.log"
JOURNEY_ENV=(
    "XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR"
    # The driver dumps the accessible tree it saw next to the step log when
    # a tree-shaped assertion fails; use a path traversable by the desktop user.
    "JOURNEY_ARTIFACT_DIR=$JOURNEY_RUNTIME_DIR"
    "DBUS_SESSION_BUS_ADDRESS=$DBUS_SESSION_BUS_ADDRESS"
    "XDG_SESSION_TYPE=$USER_XDG_SESSION_TYPE"
)
if [[ -n "$WAYLAND_DISPLAY" ]]; then JOURNEY_ENV+=("WAYLAND_DISPLAY=$WAYLAND_DISPLAY"); fi
if [[ -n "$USER_DISPLAY" ]]; then JOURNEY_ENV+=("DISPLAY=$USER_DISPLAY"); fi
if [[ -n "$USER_XDG_CURRENT_DESKTOP" ]]; then JOURNEY_ENV+=("XDG_CURRENT_DESKTOP=$USER_XDG_CURRENT_DESKTOP"); fi
if [[ "$PHASE" == profiles ]]; then
    JOURNEY_RC=0
    run_profiles_journey || JOURNEY_RC=$?
elif [[ "$PHASE" == role-config ]]; then
    JOURNEY_RC=0
    run_role_config_recovery_journey || JOURNEY_RC=$?
elif [[ "$PHASE" == "fresh" ]]; then
    JOURNEY_RC=0
    # The journey runs as the desktop user; the log redirect must also be
    # written by that user. The step log lives in the accessible runtime dir.
    install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 /dev/null "$JOURNEY_LOG"
    install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 /dev/null "$STEP_LOG"
    # shellcheck disable=SC2024
    sudo -u "$JOURNEY_USER" env "${JOURNEY_ENV[@]}" python3 "$JOURNEY_PY" "$STEP_LOG" --autostart=on \
        >>"$JOURNEY_LOG" 2>&1 || JOURNEY_RC=$?
    if [[ "$JOURNEY_RC" -eq 0 ]]; then
        grep -Fq '"autostart-state"' "$STEP_LOG" \
            || fail "the AT-SPI log has no successful autostart state step"
    fi
else
    JOURNEY_RC=0
    : >"$JOURNEY_LOG"
    if [[ "$AUTOSTART" == "off" ]]; then
        note "autostart off observed after reboot"
    else
        note "autostart on observed after reboot; the UI remains active for the accessible off toggle"
    fi
fi

# ---- step 9: toggle autostart off through the UI after the reboot-on row ----
if [[ "$PHASE" == "post-reboot" && "$AUTOSTART" == "on" ]]; then
    # This UI instance was launched by GNOME from the persisted autostart
    # setting. Exercise the reverse transition through the same accessible
    # control before the operator reboots to verify the off state.
    install -o "$JOURNEY_USER" -g "$JOURNEY_USER" -m 0600 /dev/null "$STEP_LOG"
    JOURNEY_RC=0
    # shellcheck disable=SC2024  # root opens the evidence log; the command runs as the desktop user.
    sudo -u "$JOURNEY_USER" env "${JOURNEY_ENV[@]}" \
        python3 "$JOURNEY_PY" "$STEP_LOG" --autostart=off \
        >>"$JOURNEY_LOG" 2>&1 || JOURNEY_RC=$?
    [[ "$JOURNEY_RC" -eq 0 ]] \
        || fail "the accessible UI did not disable autostart (see $JOURNEY_LOG)"
    grep -Fq '"autostart-state"' "$STEP_LOG" \
        || fail "the AT-SPI log has no successful autostart state step"
    grep -Fq '"autostart_updated"' "$STEP_LOG" \
        || fail "the AT-SPI log has no autostart_updated verdict"
    [[ ! -e "$USER_AUTOSTART" ]] \
        || fail "autostart remains enabled after the accessible UI toggle"
    note "autostart disabled through the UI; reboot and rerun with --autostart off"
fi

if [[ -d "$JOURNEY_RUNTIME_DIR" ]]; then
    cp -a -- "$JOURNEY_RUNTIME_DIR/." "$ARTIFACT_DIR/"
fi

# ---- step 10: collect evidence ----
journalctl -u kikimora-core.service -b >"$ARTIFACT_DIR/core-journal.log" 2>&1 || true
systemctl status kikimora-core.service --no-pager >"$ARTIFACT_DIR/core-status.log" 2>&1 || true
/usr/local/bin/kikimora-core status --socket /run/kikimora/core.sock --json \
    >"$ARTIFACT_DIR/core-snapshot.json" 2>/dev/null || true
cp "$POLKIT_RULE" "$ARTIFACT_DIR/polkit-rule.used" 2>/dev/null || true

# ---- step 11: verdict ----
if [[ "$PHASE" == profiles ]]; then
    [[ "$JOURNEY_RC" -eq 0 ]] || fail "the profiles journey failed (exit $JOURNEY_RC, see $JOURNEY_LOG and $ARTIFACT_DIR/profiles-steps.log)"
    grep -q "profiles_journey_complete" "$ARTIFACT_DIR/profiles-steps.log" \
        || fail "the profiles journey did not reach its last assertion"
    note "profiles journey: rows 7-11 and 18 passed on the installed candidate"
elif [[ "$PHASE" == role-config ]]; then
    [[ "$JOURNEY_RC" -eq 0 ]] || fail "the role-config/restart journey failed (exit $JOURNEY_RC, see $JOURNEY_LOG and $PROFILES_STEPS_LOG)"
    grep -q "role_config_recovery_journey_complete" "$PROFILES_STEPS_LOG" \
        || fail "the role-config/restart journey did not reach its last assertion"
    note "role-config journey: rows 15-16, 19-21, 26 and row 11 restart proof passed"
elif [[ "$PHASE" == "fresh" ]]; then
    if [[ "$JOURNEY_RC" -ne 0 ]]; then
        fail "the journey did not authorize the first run (exit $JOURNEY_RC, see $JOURNEY_LOG)"
    fi
    grep -q "first_run_authorized" "$JOURNEY_LOG" \
        || fail "the journey success is not the pinned first_run_authorized reason (see $JOURNEY_LOG)"
    # W1 acceptance row 8: the authorized user needed NO new supplementary group.
    if id -nG "$JOURNEY_USER" | grep -qw kikimora; then
        fail "the journey user acquired the kikimora supplementary group (the old authorization contract)"
    fi
    # W1 acceptance row 6: the SAME process survives and its own UI log
    # records a successful handshake AFTER the invoke timestamp (the driver
    # printed INVOKE_TS=<unix time> for this grep) — the in-session
    # reconnect proof.
    UI_LOG_DIR="/home/$JOURNEY_USER/.local/share/Kikimora/logs"
    invoke_ts="$(sed -n 's/.*INVOKE_TS=\([0-9.]*\).*/\1/p' "$JOURNEY_LOG" | tail -1)"
    [[ -n "$invoke_ts" ]] || fail "the journey driver printed no invoke timestamp"
    if ! grep -q "first_run_authorized" "$JOURNEY_LOG"; then
        fail "the journey verdict is not first_run_authorized"
    fi
    live_pid="$(pgrep -u "$JOURNEY_USER" -x kikimora-ui | head -1)" || true
    [[ -n "$live_pid" ]] || fail "the UI process died during the first-run journey"
    [[ "$live_pid" == "$UI_PID" ]]         || fail "the UI process changed identity during the journey ($UI_PID -> $live_pid)"
    ui_log="$UI_LOG_DIR/kikimora-ui-$(date +%Y%m%d).log"
    [[ -f "$ui_log" ]] || fail "the UI log is missing: $ui_log"
    # The pkexec -> helper -> systemctl enable --now -> ExecStartPost ACL
    # chain takes seconds; poll for the same-session reconnect instead of
    # racing it. The UI process stays alive the whole time (row 6).
    reconnect_ok=""
    for _ in $(seq 1 60); do
        if python3 - "$ui_log" "$invoke_ts" <<'PYRECONNECT'
import datetime
import sys

log_path, invoke_ts = sys.argv[1], float(sys.argv[2])
with open(log_path, encoding="utf-8", errors="replace") as handle:
    for line in handle:
        if '"id":"handshake"' not in line and '"id": "handshake"' not in line:
            continue
        stamp = line.split(" ", 1)[0].lstrip("[")
        try:
            when = datetime.datetime.fromisoformat(
                stamp.replace("Z", "+00:00")).timestamp()
        except Exception:
            continue
        if when >= invoke_ts and '"ok":true' in line.replace(" ", ""):
            print("PASS: a successful handshake landed after the invoke "
                  "(same-session reconnect)")
            sys.exit(0)
sys.exit(1)
PYRECONNECT
        then
            reconnect_ok=1
            break
        fi
        sleep 1
    done
    [[ -n "$reconnect_ok" ]]         || fail "no successful handshake after the Initialize invoke within 60s — the same-session reconnect did not happen"
    # The helper's enable --now may still be finishing; wait for the core it
    # activated before reading row 7's snapshot.
    core_up=""
    for _ in $(seq 1 30); do
        if systemctl is-active --quiet kikimora-core.service; then
            core_up=1
            break
        fi
        sleep 1
    done
    [[ -n "$core_up" ]] || fail "the core never activated after the authorized first run"
    /usr/local/bin/kikimora-core status --socket /run/kikimora/core.sock --json         >"$ARTIFACT_DIR/core-snapshot.json" 2>/dev/null || true
    # W1 acceptance row 7: no VPN role is desired or connected after the first run.
    python3 - "$ARTIFACT_DIR/core-snapshot.json" <<'PYVERIFY'
import json
import sys

try:
    snapshot = json.load(open(sys.argv[1]))
except Exception as error:
    sys.exit("FAIL: the core snapshot is unreadable after the authorized first run: %s" % error)
roles = snapshot.get("roles", [])
if roles:
    sys.exit("FAIL: the fresh install carries roles after the first run: %s"
             % [role.get("id") for role in roles])
if not snapshot.get("startup_ready"):
    sys.exit("FAIL: the core is not startup_ready after the authorized first run")
print("PASS: core startup_ready with zero roles after the authorized first run")
PYVERIFY
    [[ -f "$USER_AUTOSTART" ]] \
        || fail "the UI did not persist autostart enabled after the accessible toggle"
    grep -Fxq "Exec=/usr/bin/kikimora-ui --background" "$USER_AUTOSTART" \
        || fail "the UI autostart entry does not target the installed background application"
    note "journey authorized; autostart enabled through the UI and ready for the reboot-on row"
else
    [[ "$JOURNEY_RC" -eq 0 ]] || fail "the post-reboot autostart row failed (see $JOURNEY_LOG)"
fi
note "installed desktop journey: phase=$PHASE autostart=$AUTOSTART evidence in $ARTIFACT_DIR"
exit "$JOURNEY_RC"
