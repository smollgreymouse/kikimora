#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Prove the packaged kikimora-core.service start limit on the Ubuntu VM without
# installing or replacing the package. A temporary /run drop-in keeps the
# package's StartLimit and restart policy, but runs the candidate Core binary
# with an invalid subcommand so it cannot load profiles or change networking.
# Runtime masks keep systemd's automatic restart jobs from starting Leshy or
# the DNS owner against the fixture, even though the packaged unit Wants them.
#
# Run this tracked harness detached from SSH through systemd-run:
#   sudo systemd-run --unit=<unique-unit> --no-block \
#     --property=TimeoutStartSec=15min --property=RuntimeMaxSec=15min \
#     /bin/bash packaged-core-start-limit-vm.sh \
#       --candidate /var/tmp/<candidate>.deb \
#       --work-dir /var/tmp/kikimora-core-start-limit-<run-id>
#
# It proves two cases against the actual installed unit:
#   1. five failing Core invocations; the sixth request is denied;
#   2. one successful start plus four failing invocations; the sixth is denied.
# It records systemd INVOCATION_IDs, then restores the original unit, services,
# default route, resolver state, and protected /etc/kikimora bytes.

set -Eeuo pipefail
umask 077

UNIT="kikimora-core.service"
INSTALLED_CORE="/usr/local/bin/kikimora-core"
FRAGMENT="/usr/lib/systemd/system/kikimora-core.service"
SYSTEMD_DROPIN_DIR="/run/systemd/system/kikimora-core.service.d"
CORE_STATE_DIR="/var/lib/kikimora/core"
TOAD_STATE_DIR="/var/lib/kikimora/toads"

CANDIDATE=""
WORK_DIR=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --candidate)
            [[ $# -ge 2 ]] || { echo "--candidate needs a path" >&2; exit 2; }
            CANDIDATE="$2"
            shift 2
            ;;
        --work-dir)
            [[ $# -ge 2 ]] || { echo "--work-dir needs a path" >&2; exit 2; }
            WORK_DIR="$2"
            shift 2
            ;;
        *)
            echo "unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

[[ "$(id -u)" -eq 0 ]] || { echo "must run as root" >&2; exit 2; }
[[ "$CANDIDATE" = /* && -f "$CANDIDATE" && -r "$CANDIDATE" ]] \
    || { echo "--candidate must be an absolute readable .deb path" >&2; exit 2; }
[[ "$WORK_DIR" =~ ^/var/tmp/[A-Za-z0-9._-]+$ ]] \
    || { echo "--work-dir must be a simple, new /var/tmp child" >&2; exit 2; }
[[ ! -e "$WORK_DIR" ]] || { echo "refusing existing work directory: $WORK_DIR" >&2; exit 2; }
CANDIDATE="$(readlink -f "$CANDIDATE")"
mkdir -m 0700 -- "$WORK_DIR"
WORK_DIR="$(readlink -f "$WORK_DIR")"

LOG="$WORK_DIR/run.log"
exec > >(tee -a "$LOG") 2>&1

PACKAGE_ROOT="$WORK_DIR/candidate-root"
CORE_BIN="$PACKAGE_ROOT/usr/local/bin/kikimora-core"
PACKAGE_UNIT="$PACKAGE_ROOT/usr/lib/systemd/system/kikimora-core.service"
INVOCATION_LOG="$WORK_DIR/invocations.log"
MODE_FILE="$WORK_DIR/mode"
WRAPPER="$WORK_DIR/core-start-probe.sh"
DROPIN="$SYSTEMD_DROPIN_DIR/zz-kikimora-core-start-limit-$$.conf"

CORE_WAS_ACTIVE=0
LESHY_WAS_ACTIVE=0
DNS_WAS_ACTIVE=0
LESHY_MASKED=0
DNS_MASKED=0
MUTATED=0
DROPIN_INSTALLED=0
DROPIN_DIR_WAS_PRESENT=0
CLEANUP_RUNNING=0
CLEANUP_FAILED=0

note() { printf '[%s] %s\n' "$(date --iso-8601=seconds)" "$*"; }
die() { note "FAIL: $*"; exit 1; }

unit_value() { systemctl show "$UNIT" -p "$1" --value; }
service_state() { systemctl is-active "$1" 2>/dev/null || true; }

tree_hash() {
    local root="$1"
    [[ -d "$root" ]] || { printf 'missing\n'; return 0; }
    find "$root" -type f -print0 | sort -z | xargs -0 -r sha256sum | sha256sum | cut -d' ' -f1
}

safe_core_snapshot() {
    local output="$1"
    local json
    json=$("$INSTALLED_CORE" status --socket /run/kikimora/core.sock --json) \
        || { note "FAIL: installed Core status command failed"; return 1; }
    jq -e '
        .startup_ready == true and
        .route_authority_ready == true and
        .mode_transition == "none" and
        (.composition_transition.active // false) == false and
        all(.roles[];
            (.selected_routes.registered // 0) == 0 and
            (.selected_routes.active // 0) == 0 and
            (.selected_routes.parked // 0) == 0 and
            (.selected_routes.retiring // 0) == 0 and
            (.selected_routes.park_pending // 0) == 0 and
            (.selected_routes.park_applying // 0) == 0 and
            (.selected_routes.park_active // 0) == 0 and
            (.selected_routes.park_retiring // 0) == 0
        )
    ' <<<"$json" >/dev/null \
        || { note "FAIL: Core is not settled with empty selected-route/park state"; return 1; }
    jq -c '{core_state, aggregate_state, startup_ready, route_authority_ready,
            managed_mode, mode_transition, composition_transition,
            roles: [.roles[] | {id, protocol, state, route_ready, selected_routes}]}' \
        <<<"$json" >"$output"
}

capture_state() {
    local prefix="$1"
    local states="$WORK_DIR/$prefix.services"
    printf 'core=%s\nleshy=%s\ndns=%s\n' \
        "$(service_state "$UNIT")" \
        "$(service_state leshy.service)" \
        "$(service_state kikimora-leshy-dns.service)" >"$states"
    ip -4 route show default >"$WORK_DIR/$prefix.default-route"
    resolvectl dns | sed -E 's/^Link [0-9]+/Link/' \
        | awk '/^Global:/ { print; next } /^Link / && $0 ~ /: .+/ { print }' \
        | sort >"$WORK_DIR/$prefix.resolver-dns"
    resolvectl domain | sed -E 's/^Link [0-9]+/Link/' \
        | awk '/^Global:/ { print; next } /^Link / && $0 ~ /: .+/ { print }' \
        | sort >"$WORK_DIR/$prefix.resolver-domain"
    tree_hash /etc/kikimora >"$WORK_DIR/$prefix.etc-kikimora.sha256"
    local status_file="$WORK_DIR/$prefix.kk-status"
    /usr/local/sbin/kikimora status >"$status_file" 2>&1 || return 1
    # The kernel may assign a new ifindex when leshy-dns0 is recreated during restart.
    # Normalize only that ephemeral number; interface, scope, server and DNS mode stay exact.
    /usr/local/sbin/kikimora dns status 2>&1 | sed -E 's/^Link [0-9]+/Link/' >"$WORK_DIR/$prefix.dns-status" || return 1
    safe_core_snapshot "$WORK_DIR/$prefix.core.json" || return 1
}

wait_active_state() {
    local wanted="$1"
    local seconds="$2"
    local waited=0
    while (( waited < seconds )); do
        [[ "$(systemctl show "$UNIT" -p ActiveState --value)" == "$wanted" ]] && return 0
        sleep 1
        waited=$((waited + 1))
    done
    return 1
}

invocation_count() {
    if [[ -f "$INVOCATION_LOG" ]]; then
        wc -l <"$INVOCATION_LOG" | tr -d ' '
    else
        printf '0\n'
    fi
}

wait_invocation_count() {
    local wanted="$1"
    local seconds="$2"
    local waited=0
    while (( waited < seconds )); do
        (( $(invocation_count) >= wanted )) && return 0
        sleep 1
        waited=$((waited + 1))
    done
    return 1
}

validate_invocations() {
    local wanted_success="$1"
    local wanted_fail="$2"
    local lines unique success fail
    lines="$(invocation_count)"
    unique="$(cut -d' ' -f1 "$INVOCATION_LOG" | sort -u | wc -l | tr -d ' ')"
    success="$(awk '$2 == "success" { n++ } END { print n+0 }' "$INVOCATION_LOG")"
    fail="$(awk '$2 == "fail" { n++ } END { print n+0 }' "$INVOCATION_LOG")"
    [[ "$lines" -eq 5 && "$unique" -eq 5 ]] \
        || die "expected exactly five unique systemd invocations; lines=$lines unique=$unique"
    [[ "$success" -eq "$wanted_success" && "$fail" -eq "$wanted_fail" ]] \
        || die "wrong success/failure invocation mix: success=$success fail=$fail"
    cut -d' ' -f1-2 "$INVOCATION_LOG" | tee "$WORK_DIR/invocations-validated.txt"
}

assert_fixture_companions_stopped() {
    [[ "$(service_state leshy.service)" != active ]] \
        || die "Leshy started while Core was running the test fixture"
    [[ "$(service_state kikimora-leshy-dns.service)" != active ]] \
        || die "DNS owner started while Core was running the test fixture"
}

verify_sixth_denied() {
    local label="$1"
    local output="$WORK_DIR/$label.sixth-start.txt"
    local result state rc
    state="$(systemctl show "$UNIT" -p ActiveState --value)"
    [[ "$state" == failed ]] || die "$label: service did not settle in failed state (state=$state)"
    result="$(unit_value Result)"
    note "$label: unit result after automatic retry limit: $result"
    set +e
    systemctl --job-mode=ignore-dependencies start "$UNIT" >"$output" 2>&1
    rc=$?
    set -e
    [[ "$rc" -ne 0 ]] || die "$label: sixth explicit start request unexpectedly succeeded"
    sleep 3
    [[ "$(invocation_count)" -eq 5 ]] \
        || die "$label: a sixth Core invocation occurred after the denied request"
    note "$label: sixth request output retained at $output; journal rate-limit reason is checked by the case runner"
    assert_fixture_companions_stopped
    note "$label: systemd denied the sixth start; exactly five Core invocations recorded"
}

restore_units() {
    local ok=0
    if [[ "$CORE_WAS_ACTIVE" -eq 1 ]]; then
        if ! timeout 150s systemctl start "$UNIT"; then
            note "FAIL: could not start the original Core unit"
            ok=1
        fi
        wait_active_state active 150 || { note "FAIL: original Core unit did not become active"; ok=1; }
    else
        systemctl stop "$UNIT" >/dev/null 2>&1 || true
    fi
    if [[ "$LESHY_WAS_ACTIVE" -eq 1 ]]; then
        timeout 120s systemctl start leshy.service || { note "FAIL: Leshy did not restore"; ok=1; }
    else
        systemctl stop leshy.service >/dev/null 2>&1 || true
    fi
    if [[ "$DNS_WAS_ACTIVE" -eq 1 ]]; then
        timeout 120s systemctl start kikimora-leshy-dns.service || { note "FAIL: DNS owner did not restore"; ok=1; }
    else
        systemctl stop kikimora-leshy-dns.service >/dev/null 2>&1 || true
    fi
    return "$ok"
}

cleanup() {
    local status=$?
    local original_status="$status"
    [[ "$CLEANUP_RUNNING" -eq 0 ]] || exit "$status"
    CLEANUP_RUNNING=1
    trap - EXIT INT TERM
    set +e

    if [[ "$MUTATED" -eq 1 ]]; then
        note "cleanup: stopping the fixture and removing only this runtime drop-in"
        systemctl stop "$UNIT" >/dev/null 2>&1
        if systemctl is-active --quiet "$UNIT"; then
            systemctl kill --kill-whom=all --signal=KILL "$UNIT" >/dev/null 2>&1
            systemctl stop "$UNIT" >/dev/null 2>&1
        fi
        if [[ "$DROPIN_INSTALLED" -eq 1 ]]; then
            rm -f -- "$DROPIN"
            if [[ -e "$DROPIN" ]]; then
                note "FAIL: could not remove temporary unit drop-in"
                CLEANUP_FAILED=1
            else
                if [[ "$DROPIN_DIR_WAS_PRESENT" -eq 0 ]]; then
                    rmdir "$SYSTEMD_DROPIN_DIR" 2>/dev/null || true
                fi
                systemctl daemon-reload
                if [[ -n "$(unit_value DropInPaths)" ]]; then
                    note "FAIL: Core still has a loaded unit drop-in after cleanup"
                    CLEANUP_FAILED=1
                else
                    DROPIN_INSTALLED=0
                fi
            fi
        fi
        if [[ "$DNS_MASKED" -eq 1 ]]; then
            systemctl unmask --runtime kikimora-leshy-dns.service || CLEANUP_FAILED=1
            if [[ "$(systemctl is-enabled kikimora-leshy-dns.service 2>/dev/null || true)" == masked-runtime ]]; then
                CLEANUP_FAILED=1
            else
                DNS_MASKED=0
            fi
        fi
        if [[ "$LESHY_MASKED" -eq 1 ]]; then
            systemctl unmask --runtime leshy.service || CLEANUP_FAILED=1
            if [[ "$(systemctl is-enabled leshy.service 2>/dev/null || true)" == masked-runtime ]]; then
                CLEANUP_FAILED=1
            else
                LESHY_MASKED=0
            fi
        fi
        systemctl daemon-reload || CLEANUP_FAILED=1
        if [[ "$DROPIN_INSTALLED" -eq 0 && "$DNS_MASKED" -eq 0 && "$LESHY_MASKED" -eq 0 ]]; then
            systemctl reset-failed "$UNIT"
            restore_units || CLEANUP_FAILED=1
        else
            note "FAIL: leaving services stopped because fixture unit or dependency masks remain"
            CLEANUP_FAILED=1
        fi
    fi

    if [[ "$MUTATED" -eq 1 && "$DROPIN_INSTALLED" -eq 0 ]]; then
        if capture_state post; then
            cmp -s "$WORK_DIR/pre.services" "$WORK_DIR/post.services" \
                || { note "FAIL: service activity differs from its pre-test state"; CLEANUP_FAILED=1; }
            cmp -s "$WORK_DIR/pre.default-route" "$WORK_DIR/post.default-route" \
                || { note "FAIL: LAN default route changed"; CLEANUP_FAILED=1; }
            cmp -s "$WORK_DIR/pre.resolver-dns" "$WORK_DIR/post.resolver-dns" \
                || { note "FAIL: resolver DNS configuration changed"; CLEANUP_FAILED=1; }
            cmp -s "$WORK_DIR/pre.resolver-domain" "$WORK_DIR/post.resolver-domain" \
                || { note "FAIL: resolver domain configuration changed"; CLEANUP_FAILED=1; }
            cmp -s "$WORK_DIR/pre.dns-status" "$WORK_DIR/post.dns-status" \
                || { note "FAIL: Kikimora DNS mode/status changed"; CLEANUP_FAILED=1; }
            cmp -s "$WORK_DIR/pre.etc-kikimora.sha256" "$WORK_DIR/post.etc-kikimora.sha256" \
                || { note "FAIL: protected /etc/kikimora files changed"; CLEANUP_FAILED=1; }
            note "post-cleanup Core status: $(cat "$WORK_DIR/post.core.json")"
        else
            note "FAIL: post-cleanup status snapshot could not be collected"
            CLEANUP_FAILED=1
        fi
        if [[ "$(unit_value FragmentPath)" != "$FRAGMENT" || -n "$(unit_value DropInPaths)" ]]; then
            note "FAIL: loaded Core unit identity differs after cleanup"
            CLEANUP_FAILED=1
        fi
    fi

    if [[ "$CLEANUP_FAILED" -ne 0 ]]; then status=1; fi
    if [[ "$original_status" -eq 0 && "$CLEANUP_FAILED" -eq 0 ]]; then
        note "PASS: package start-limit test completed and original services/configuration were restored"
    else
        note "FAIL: run status=$original_status cleanup_failed=$CLEANUP_FAILED; inspect $WORK_DIR"
        status=1
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

note "candidate: $CANDIDATE"
note "candidate sha256: $(sha256sum "$CANDIDATE" | cut -d' ' -f1)"
note "candidate package/version: $(dpkg-deb -f "$CANDIDATE" Package) / $(dpkg-deb -f "$CANDIDATE" Version)"
note "installed package/version: $(dpkg-query -W -f='${Version}' kikimora)"
note "work directory: $WORK_DIR"

[[ "$(dpkg-deb -f "$CANDIDATE" Package)" == kikimora ]] \
    || die "candidate .deb package name is not kikimora"
[[ "$(dpkg-deb -f "$CANDIDATE" Architecture)" == "$(dpkg --print-architecture)" ]] \
    || die "candidate architecture does not match the VM"

mkdir -m 0700 -- "$PACKAGE_ROOT"
dpkg-deb -x "$CANDIDATE" "$PACKAGE_ROOT"
[[ -x "$CORE_BIN" && -f "$PACKAGE_UNIT" ]] || die "candidate package lacks Core binary or packaged unit"
[[ -f "$FRAGMENT" ]] || die "installed Core unit fragment is missing"
cmp -s "$PACKAGE_UNIT" "$FRAGMENT" \
    || die "candidate package unit does not match the loaded package fragment; refusing runtime test"
note "candidate unit sha256: $(sha256sum "$PACKAGE_UNIT" | cut -d' ' -f1)"
note "candidate Core sha256: $(sha256sum "$CORE_BIN" | cut -d' ' -f1)"
if [[ -f "$PACKAGE_ROOT/usr/share/kikimora/build-info.json" ]]; then
    jq -c '{source_sha, source_base_sha, source_snapshot_sha256, leshy_sha}' \
        "$PACKAGE_ROOT/usr/share/kikimora/build-info.json" | tee "$WORK_DIR/build-info.json"
fi

for tool in systemctl systemd-run dpkg-deb jq sha256sum resolvectl ip timeout; do
    command -v "$tool" >/dev/null || die "required command is missing: $tool"
done
[[ -x "$INSTALLED_CORE" ]] || die "installed Core executable is missing"
[[ -d "$CORE_STATE_DIR" && -d "$TOAD_STATE_DIR" ]] || die "Core/Toad state directories are missing"

[[ "$(unit_value FragmentPath)" == "$FRAGMENT" ]] || die "unexpected loaded Core unit fragment"
[[ -z "$(unit_value DropInPaths)" ]] || die "Core already has loaded drop-ins"
[[ "$(unit_value StartLimitIntervalUSec)" == 20min ]] || die "effective StartLimitInterval is not 20min"
[[ "$(unit_value StartLimitBurst)" == 5 ]] || die "effective StartLimitBurst is not 5"
[[ "$(unit_value Restart)" == on-failure ]] || die "effective Restart policy is not on-failure"
[[ "$(unit_value RestartUSec)" == 2s ]] || die "effective RestartSec is not 2s"
[[ "$(unit_value TimeoutStartUSec)" == "1min 30s" ]] || die "effective TimeoutStartSec is not 90s"
[[ "$(unit_value UnitFileState)" == enabled ]] || die "Core unit is not enabled"
if [[ -d "$SYSTEMD_DROPIN_DIR" ]] && find "$SYSTEMD_DROPIN_DIR" -maxdepth 1 -type f -name '*.conf' -print -quit | grep -q .; then
    die "unloaded Core runtime drop-in file exists; refusing to alter unit state"
fi
for dependency in leshy.service kikimora-leshy-dns.service; do
    case "$(systemctl is-enabled "$dependency" 2>/dev/null || true)" in
        masked|masked-runtime|masked-transient)
            die "$dependency is already masked; refusing to alter its mask state"
            ;;
    esac
done

[[ "$(service_state "$UNIT")" == active ]] || die "Core must be active before the test"
CORE_WAS_ACTIVE=1
[[ "$(service_state leshy.service)" == active ]] && LESHY_WAS_ACTIVE=1 || LESHY_WAS_ACTIVE=0
[[ "$(service_state kikimora-leshy-dns.service)" == active ]] && DNS_WAS_ACTIVE=1 || DNS_WAS_ACTIVE=0

if systemctl show "$UNIT" -p Job --value | grep -q .; then die "Core has a pending systemd job"; fi
if [[ -e /run/kikimora/core-restart.pending ]]; then die "Core restart marker is pending"; fi
pending="$(find "$CORE_STATE_DIR" "$TOAD_STATE_DIR" -type f \( -name '*transition*.json' -o -name '*pending*.json' -o -name '*journal*.json' \) -print)"
[[ -z "$pending" ]] || die "pending transition/journal files exist; refusing test"
capture_state pre || die "could not capture a safe pre-test snapshot"
note "pre-test Core status: $(cat "$WORK_DIR/pre.core.json")"
note "pre-test service states: $(tr '\n' ' ' <"$WORK_DIR/pre.services")"
note "pre-test LAN default: $(tr '\n' ' ' <"$WORK_DIR/pre.default-route")"
note "pre-test protected /etc/kikimora sha256: $(cat "$WORK_DIR/pre.etc-kikimora.sha256")"

# Prove this candidate binary rejects the probe subcommand quickly before it is
# placed under the real service unit. This command has no serve arguments and
# cannot read role profiles or act on routes.
set +e
timeout 10s "$CORE_BIN" __kikimora_start_limit_probe_preflight \
    >"$WORK_DIR/candidate-probe.stdout" 2>"$WORK_DIR/candidate-probe.stderr"
probe_rc=$?
set -e
[[ "$probe_rc" -ne 0 && "$probe_rc" -ne 124 ]] \
    || die "candidate Core probe did not fail quickly as expected (exit=$probe_rc)"

cat >"$WRAPPER" <<'WRAPPER_EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
CORE_BIN="$SCRIPT_DIR/candidate-root/usr/local/bin/kikimora-core"
MODE_FILE="$SCRIPT_DIR/mode"
INVOCATION_LOG="$SCRIPT_DIR/invocations.log"
MODE="$(<"$MODE_FILE")"
INVOCATION_ID="${INVOCATION_ID:-}"
[[ "$INVOCATION_ID" =~ ^[0-9a-f]{32}$ ]] || exit 91
printf '%s %s\n' "$INVOCATION_ID" "$MODE" >>"$INVOCATION_LOG"
case "$MODE" in
    fail)
        exec "$CORE_BIN" "__kikimora_start_limit_probe_${INVOCATION_ID}"
        ;;
    success)
        exec /usr/bin/sleep 600
        ;;
    *)
        exit 92
        ;;
esac
WRAPPER_EOF
chmod 0755 "$WRAPPER"
: >"$INVOCATION_LOG"

if [[ -d "$SYSTEMD_DROPIN_DIR" ]]; then
    DROPIN_DIR_WAS_PRESENT=1
fi
MUTATED=1
systemctl stop leshy.service >/dev/null 2>&1 || true
systemctl stop kikimora-leshy-dns.service >/dev/null 2>&1 || true
systemctl mask --runtime leshy.service
LESHY_MASKED=1
systemctl mask --runtime kikimora-leshy-dns.service
DNS_MASKED=1
systemctl daemon-reload
install -d -m 0755 "$SYSTEMD_DROPIN_DIR"
DROPIN_INSTALLED=1
cat >"$DROPIN" <<DROPIN_EOF
[Service]
ExecStart=
ExecStart=$WRAPPER
ExecStartPost=
ExecStopPost=
RuntimeDirectory=
StateDirectory=
DROPIN_EOF
chmod 0644 "$DROPIN"
systemctl stop "$UNIT"
systemctl daemon-reload
[[ "$(unit_value StartLimitIntervalUSec)" == 20min && "$(unit_value StartLimitBurst)" == 5 ]] \
    || die "the test drop-in changed the packaged start-limit policy"
[[ "$(unit_value Restart)" == on-failure && "$(unit_value RestartUSec)" == 2s ]] \
    || die "the test drop-in changed the packaged restart policy"
[[ "$(unit_value TimeoutStartUSec)" == "1min 30s" ]] \
    || die "the test drop-in changed the packaged startup timeout"
[[ "$(unit_value ExecStart)" == *"$WRAPPER"* ]] || die "fixture ExecStart did not load"
[[ "$(service_state "$UNIT")" != active ]] || die "the original Core process did not stop"
[[ "$(service_state leshy.service)" != active ]] || die "Leshy remained active during fixture mode"
[[ "$(service_state kikimora-leshy-dns.service)" != active ]] || die "DNS owner remained active during fixture mode"
[[ "$(systemctl is-enabled leshy.service 2>/dev/null || true)" == masked-runtime ]] \
    || die "Leshy is not runtime-masked during fixture mode"
[[ "$(systemctl is-enabled kikimora-leshy-dns.service 2>/dev/null || true)" == masked-runtime ]] \
    || die "DNS owner is not runtime-masked during fixture mode"

run_failure_case() {
    local label="$1"
    local expected_success="$2"
    local expected_fail="$3"
    local output="$WORK_DIR/$label.journal.txt"
    local began
    printf 'fail\n' >"$MODE_FILE"
    began="$(date --iso-8601=seconds)"
    set +e
    systemctl --job-mode=ignore-dependencies start "$UNIT" >"$WORK_DIR/$label.initial-start.txt" 2>&1
    set -e
    wait_invocation_count 5 45 || die "$label: fewer than five Core invocations occurred"
    wait_active_state failed 45 || die "$label: unit did not reach failed/start-limited state"
    assert_fixture_companions_stopped
    validate_invocations "$expected_success" "$expected_fail"
    verify_sixth_denied "$label"
    journalctl -u "$UNIT" --since "$began" --no-pager -o short-iso >"$output" || true
    grep -Eqi 'start-limit-hit|Start request repeated too quickly' "$output" \
        || die "$label: journal lacks systemd's start-limit denial record"
    note "$label journal: $output"
}

note "case 1: five failing candidate Core invocations"
: >"$INVOCATION_LOG"
systemctl reset-failed "$UNIT"
run_failure_case failures-only 0 5

note "case 2: one successful activation plus four failures"
: >"$INVOCATION_LOG"
printf 'success\n' >"$MODE_FILE"
systemctl reset-failed "$UNIT"
systemctl --job-mode=ignore-dependencies start "$UNIT"
wait_active_state active 15 || die "success-count case did not become active"
wait_invocation_count 1 10 || die "success-count case did not record its successful activation"
[[ "$(invocation_count)" -eq 1 ]] || die "success-count case unexpectedly restarted a successful fixture"
assert_fixture_companions_stopped
systemctl stop "$UNIT"
wait_active_state inactive 15 || die "successful fixture did not stop cleanly"
sleep 3
[[ "$(invocation_count)" -eq 1 ]] || die "clean stop incorrectly triggered Restart=on-failure"
printf 'fail\n' >"$MODE_FILE"
run_failure_case success-plus-failures 1 4

note "evidence: $WORK_DIR"
note "temporary Core start-limit harness complete; cleanup will restore the original service set"
