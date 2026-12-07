#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# vm-disconnect-teardown-acceptance.sh — issue #31 acceptance gates on the
# Ubuntu VM against the installed Kikimora package.
#
# Covers the managed-role acceptance gates (section C):
#   G1 baseline of the connected state;
#   G2 DisconnectRole isolates: only that role's resources go, the sibling
#      stays Ready;
#   G3 DisconnectAll leaves zero Kikimora-owned network state and is
#      idempotent (the second call mutates nothing), including a live synthetic
#      bypass route/checkpoint while durable bypass.conf stays untouched;
#   G4 the idle core still accepts ConnectAll and restores the configured
#      synthetic bypass owner after desired intent commits;
#   G5 graceful stop (systemctl stop, no restart marker) releases the same
#      network state as DisconnectAll, drains bypass ownership and stops the
#      DNS owner with the core;
#   G6 marker restart reaches Ready on Leshy's first attempt (NRestarts does
#      not increase) and the marker is removed after the stop;
#   G7 UDP/53-drop TCP/53-pass fixture: Leshy with dns_protocol=tcp resolves
#      while upstream UDP is blocked; the operator's config is restored
#      afterwards.
#
# Env: ROLES (two role names, default "awg oc"), RECONNECT_TIMEOUT (seconds,
# default 180), KIKIMORA_ROLE_STATE_DIR (default /var/lib/kikimora/toads),
# SKIP_DNS_FIXTURE=1 to skip G7. The explicit non-release
# VM_DISCONNECT_SINGLE_ROLE_SUBSET=1 mode accepts one real role for G3-G7 when
# no sibling profile is provisioned; it records G2 as skipped and can never be
# used for a release run. VM_DISCONNECT_CAPTURE_ROUTE_DEBUG=1 enables a
# temporary core debug capture after G0/G1 and before G3, so the controlled
# restart cannot contaminate the captured baseline. An optional
# VM_DISCONNECT_AWG_TRACE_BIN_DIR prepends a diagnostic kikimora-toad binary to
# the service PATH for raw AWG health tracing. Cleanup removes the systemd
# override and records its separate restart.

set -Eeuo pipefail

CORE_BIN="${KIKIMORA_CORE_BIN:-/usr/local/bin/kikimora-core}"
CORE_SOCK="${KIKIMORA_CORE_SOCK:-/run/kikimora/core.sock}"
PUB_DIR="${KIKIMORA_PUB_DIR:-/run/kikimora/leshy/vpn}"
LESHY_CONFIG="${KIKIMORA_LESHY_CONFIG:-/etc/kikimora/leshy/config.toml}"
BYPASS_CONFIG="${KIKIMORA_BYPASS_CONFIG:-/etc/kikimora/leshy/bypass.conf}"
ROLE_STATE_DIR="${KIKIMORA_ROLE_STATE_DIR:-/var/lib/kikimora/toads}"
OUT_DIR="${VM_DISCONNECT_ACCEPTANCE_OUT:-/tmp/vm-disconnect-acceptance-$$}"
MARKER="/run/kikimora/core-restart.pending"
ROLES=${ROLES:-"awg oc"}
RECONNECT_TIMEOUT=${RECONNECT_TIMEOUT:-180}
read -r -a ROLE_ARR <<<"$ROLES"
RELEASE_RUN=0
if [[ "${1:-}" == "--release" ]]; then
    RELEASE_RUN=1
fi
SINGLE_ROLE_SUBSET="${VM_DISCONNECT_SINGLE_ROLE_SUBSET:-0}"
DEBUG_CAPTURE="${VM_DISCONNECT_CAPTURE_ROUTE_DEBUG:-0}"
DEBUG_DROPIN_DIR="/run/systemd/system/kikimora-core.service.d"
DEBUG_DROPIN_PATH="$DEBUG_DROPIN_DIR/90-kikimora-r8b-route-debug.conf"
DEBUG_LOG_PATH=""
AWG_HEALTH_TRACE_PATH=""
AWG_TRACE_BIN_DIR="${VM_DISCONNECT_AWG_TRACE_BIN_DIR:-}"
DEBUG_CAPTURE_INSTALLED=0
DEBUG_SERVICE_USED=0
DEBUG_CLEANUP_FAILED=0
TIMELINE_PID=""
G6_START_TIMESTAMP=""

mkdir -p "$OUT_DIR"
fail() { echo "ERROR: $*" >&2; exit 1; }
pass() { echo "PASS: $*"; }
enable_route_debug_capture() {
    [[ "$DEBUG_CAPTURE" == "1" ]] || return 0
    (( DEBUG_CAPTURE_INSTALLED )) && return 0
    [[ "$OUT_DIR" =~ ^/(var/)?tmp/[A-Za-z0-9._/-]+$ ]] ||
        fail "debug capture requires OUT_DIR under /tmp or /var/tmp with a simple path"
    [[ ! -e "$DEBUG_DROPIN_PATH" ]] || fail "temporary debug drop-in already exists: $DEBUG_DROPIN_PATH"
    DEBUG_LOG_PATH="$OUT_DIR/selected-route-debug.log"
    AWG_HEALTH_TRACE_PATH="$OUT_DIR/awg-health-trace.jsonl"
    if [[ -n "$AWG_TRACE_BIN_DIR" && ! -x "$AWG_TRACE_BIN_DIR/kikimora-toad" ]]; then
        fail "diagnostic kikimora-toad binary is missing or not executable: $AWG_TRACE_BIN_DIR/kikimora-toad"
    fi
    mkdir -p "$DEBUG_DROPIN_DIR"
    {
        printf '[Service]\nEnvironment=KIKIMORA_DEBUG_LOG=%s\nEnvironment=KIKIMORA_AWG_HEALTH_TRACE=%s\n' \
            "$DEBUG_LOG_PATH" "$AWG_HEALTH_TRACE_PATH"
        if [[ -n "$AWG_TRACE_BIN_DIR" ]]; then
            printf 'Environment=PATH=%s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n' "$AWG_TRACE_BIN_DIR"
        fi
    } >"$DEBUG_DROPIN_PATH"
    DEBUG_CAPTURE_INSTALLED=1
    chmod 0644 "$DEBUG_DROPIN_PATH"
    systemctl daemon-reload
    echo "selected-route debug log: $DEBUG_LOG_PATH"
    echo "AWG health trace: $AWG_HEALTH_TRACE_PATH"
}
SKIPPED=""
GATE_FAILURES=""
[[ "$SINGLE_ROLE_SUBSET" == "0" || "$SINGLE_ROLE_SUBSET" == "1" ]] ||
    fail "VM_DISCONNECT_SINGLE_ROLE_SUBSET must be 0 or 1"
if [[ "$SINGLE_ROLE_SUBSET" == "1" && "$RELEASE_RUN" == "1" ]]; then
    fail "single-role subset is not valid for a release run"
fi
[[ "$DEBUG_CAPTURE" == "0" || "$DEBUG_CAPTURE" == "1" ]] ||
    fail "VM_DISCONNECT_CAPTURE_ROUTE_DEBUG must be 0 or 1"

HARNESS_PATH="$(readlink -f "${BASH_SOURCE[0]}")"
HARNESS_SHA256="$(sha256sum "$HARNESS_PATH" | cut -d' ' -f1)"
# The source SHA comes from the checkout when the harness runs from one;
# otherwise the host MUST supply it through VM_DISCONNECT_SOURCE_SHA.
SOURCE_SHA="${VM_DISCONNECT_SOURCE_SHA:-$(git -C "$(dirname "$0")/../.." rev-parse HEAD 2>/dev/null || echo unknown)}"

CONFIG_BACKUP=""
BYPASS_BACKUP=""
BYPASS_SHA256=""
BYPASS_STAT=""
RESTORE_LIVE_STATE=0
cleanup() {
    local restore_state="${1:-1}"
    # The fixture and the marker must never outlive the script, whatever way
    # it ends; every step is idempotent so INT/TERM re-entry is safe.
    if [[ -n "$TIMELINE_PID" ]]; then
        kill "$TIMELINE_PID" 2>/dev/null || true
        wait "$TIMELINE_PID" 2>/dev/null || true
        TIMELINE_PID=""
    fi
    if [[ -n "$G6_START_TIMESTAMP" ]]; then
        journalctl -u kikimora-core.service -u leshy.service --since "$G6_START_TIMESTAMP" --no-pager \
            >"$OUT_DIR/g6-startup-journal.log" 2>&1 || true
    fi
    iptables -D OUTPUT -p udp --dport 53 ! -o lo -j REJECT 2>/dev/null || true
    if [[ -n "$CONFIG_BACKUP" && -f "$CONFIG_BACKUP" ]]; then
        cp "$CONFIG_BACKUP" "$LESHY_CONFIG"
        systemctl restart leshy.service 2>/dev/null || true
    fi
    if [[ -n "$BYPASS_BACKUP" && -f "$BYPASS_BACKUP" ]]; then
        local current_sha="" current_stat=""
        current_sha="$(sha256sum "$BYPASS_CONFIG" 2>/dev/null | cut -d' ' -f1 || true)"
        current_stat="$(stat -c '%d:%i:%s:%a:%y' "$BYPASS_CONFIG" 2>/dev/null || true)"
        if [[ ! -f "$BYPASS_CONFIG" || "$current_sha" != "$BYPASS_SHA256" || "$current_stat" != "$BYPASS_STAT" ]]; then
            cp -a "$BYPASS_BACKUP" "$BYPASS_CONFIG"
        fi
    fi
    rm -f "$MARKER"
    if (( RESTORE_LIVE_STATE && restore_state != 0 )); then
        systemctl start kikimora-core.service 2>/dev/null || true
        core connect-all >/dev/null 2>&1 || true
        wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}" >/dev/null 2>&1 || true
    fi
    if (( DEBUG_CAPTURE_INSTALLED )); then
        {
            echo "scope=debug-capture-cleanup (outside G0-G7)"
            echo "leshy_nrestarts_before=$(systemctl show leshy.service -p NRestarts --value 2>/dev/null || echo unavailable)"
            if ! rm -f "$DEBUG_DROPIN_PATH"; then
                DEBUG_CLEANUP_FAILED=1
                echo "dropin_removal=FAIL"
            else
                echo "dropin_removal=PASS"
            fi
            if ! systemctl daemon-reload; then
                DEBUG_CLEANUP_FAILED=1
                echo "daemon_reload=FAIL"
            else
                echo "daemon_reload=PASS"
            fi
            DEBUG_CAPTURE_INSTALLED=0
            rmdir "$DEBUG_DROPIN_DIR" 2>/dev/null || true
            if (( DEBUG_SERVICE_USED )) && systemctl is-active --quiet kikimora-core.service; then
                if ! systemctl restart kikimora-core.service; then
                    DEBUG_CLEANUP_FAILED=1
                    echo "debug_environment_restart=FAIL"
                else
                    echo "debug_environment_restart=PASS"
                    if (( RESTORE_LIVE_STATE )) && ! wait_managed_ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}"; then
                        DEBUG_CLEANUP_FAILED=1
                        echo "post_restart_product_ready=FAIL"
                    else
                        echo "post_restart_product_ready=PASS"
                    fi
                fi
            else
                echo "debug_environment_restart=SKIP(core-not-active-or-not-used)"
            fi
            echo "leshy_nrestarts_after=$(systemctl show leshy.service -p NRestarts --value 2>/dev/null || echo unavailable)"
        } >"$OUT_DIR/debug-cleanup.txt" 2>&1
        cat "$OUT_DIR/debug-cleanup.txt"
    fi
}
# One EXIT path: the owned cleanup runs first, then the failure-evidence
# summary preserves the original exit code.
on_exit() {
    rc=$?
    cleanup "$rc"
    if (( DEBUG_CLEANUP_FAILED )); then
        rc=1
    fi
    if [[ $rc -ne 0 ]]; then
        {
            echo "rc=$rc"
            echo "source sha: $SOURCE_SHA"
            echo "harness sha256: $HARNESS_SHA256"
            echo "roles: $ROLES"
            echo "--- service states ---"
            systemctl is-active kikimora-core.service leshy.service 2>&1 || true
        } >"$OUT_DIR/failure.txt" 2>&1
        echo "failure evidence: $OUT_DIR/failure.txt" >&2
    fi
    exit "$rc"
}
trap on_exit EXIT
trap cleanup INT TERM

core() { "$CORE_BIN" "$@" --socket "$CORE_SOCK"; }
# generate-leshy is a local file operation: its flag set has no --socket.
core_local() { "$CORE_BIN" "$@"; }
role_field() { # role_field <role> <json-field>
    python3 -c "
import json, sys
try:
    data = json.load(open('$OUT_DIR/status.json'))
except Exception:
    sys.exit(0)
for r in data.get('roles') or []:
    if r.get('id') == '$1':
        print(json.dumps(r.get('$2')))
        break
" 2>/dev/null
}
wait_roles_state() { # wait_roles_state <state> <timeout-seconds> <role...>
    local want="$1"
    local deadline=$((SECONDS + $2)); shift 2
    while (( SECONDS <= deadline )); do
        core status --json >"$OUT_DIR/status.json" 2>/dev/null || true
        local ok=1 r
        for r in "$@"; do
            [[ "$(role_field "$r" state | tr -d '"')" == "$want" ]] || ok=0
        done
        ((ok)) && return 0
        sleep 2
    done
    return 1
}
wait_managed_ready() { # wait_managed_ready <timeout-seconds> <role...>
    local deadline=$((SECONDS + $1)); shift
    while (( SECONDS <= deadline )); do
        core status --json >"$OUT_DIR/status.json" 2>/dev/null || true
        if python3 - "$OUT_DIR/status.json" "$@" <<'PY'
import json
import sys

try:
    snapshot = json.load(open(sys.argv[1]))
except (OSError, ValueError):
    raise SystemExit(1)
if not snapshot.get("route_authority_ready") or snapshot.get("mode_transition") != "none":
    raise SystemExit(1)
roles = {item.get("id"): item for item in snapshot.get("roles", [])}
for name in sys.argv[2:]:
    role = roles.get(name)
    if not role or role.get("state") != "Ready":
        raise SystemExit(1)
    if not role.get("validation", {}).get("healthy"):
        raise SystemExit(1)
    publication = role.get("publication", {})
    interface = role.get("interface", {}).get("name")
    if not publication.get("published") or not publication.get("zone"):
        raise SystemExit(1)
    if not interface or publication.get("interface") != interface:
        raise SystemExit(1)
PY
        then
            return 0
        fi
        sleep 2
    done
    return 1
}
start_g6_timeline() {
    local timeline="$OUT_DIR/g6-startup-timeline.jsonl"
    python3 - "$CORE_BIN" "$CORE_SOCK" "$ROLE_STATE_DIR" "${ROLE_ARR[0]}" "$timeline" <<'PY' >/dev/null 2>&1 &
import datetime
import json
import pathlib
import subprocess
import sys
import time

core_bin, core_socket, state_root, role_id, output_path = sys.argv[1:]
prefixes = ("8.47.69.0/32", "8.6.112.0/32")

def command(args, timeout=1):
    try:
        result = subprocess.run(args, capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.TimeoutExpired) as exc:
        return f"ERROR:{type(exc).__name__}"
    return result.stdout.strip() if result.returncode == 0 else f"EXIT:{result.returncode}"

def unit(name):
    raw = command(["systemctl", "show", f"{name}.service", "--no-pager",
                   "-p", "ActiveState", "-p", "SubState", "-p", "NRestarts",
                   "-p", "InvocationID", "-p", "MainPID", "-p", "ActiveEnterTimestamp"])
    return dict(line.split("=", 1) for line in raw.splitlines() if "=" in line)

checkpoint_path = pathlib.Path(state_root) / role_id / "selected-routes.json"
with open(output_path, "a", buffering=1) as timeline:
    while True:
        row = {"timestamp": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds")}
        raw_status = command([core_bin, "status", "--json", "--socket", core_socket])
        row["status_sampled_at"] = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds")
        try:
            snapshot = json.loads(raw_status)
            role = next(item for item in snapshot.get("roles", []) if item.get("id") == role_id)
            row["core"] = {
                "state": snapshot.get("core_state"),
                "aggregate": snapshot.get("aggregate_state"),
                "startup_ready": snapshot.get("startup_ready"),
                "route_authority_ready": snapshot.get("route_authority_ready"),
                "mode_transition": snapshot.get("mode_transition"),
            }
            row["role"] = {
                "state": role.get("state"),
                "reason": role.get("reason"),
                "generation": role.get("generation"),
                "pid": role.get("pid"),
                "interface": role.get("interface"),
                "endpoint": role.get("endpoint"),
                "session": {key: role.get("session", {}).get(key) for key in (
                    "connected", "last_handshake_age_ms", "rx_bytes", "tx_bytes", "endpoint"
                )},
                "validation": role.get("validation"),
                "publication": role.get("publication"),
                "selected_routes": role.get("selected_routes"),
                "recovery": role.get("recovery"),
            }
        except (ValueError, StopIteration):
            row["status_error"] = raw_status[:200]
        row["units"] = {name: unit(name) for name in ("kikimora-core", "leshy", "kikimora-leshy-dns")}
        row["routes"] = {
            prefix: {
                "rows": command(["ip", "-4", "route", "show", "table", "all", "exact", prefix]),
                "selected": command(["ip", "-4", "route", "get", prefix[:-3]]),
            }
            for prefix in prefixes
        }
        try:
            checkpoint = json.loads(checkpoint_path.read_text())
            row["checkpoint"] = {
                "generation": checkpoint.get("route_generation", checkpoint.get("generation")),
                "entries": [
                    {key: entry.get(key) for key in ("zone", "prefix", "state", "desired", "owned", "role")}
                    for entry in checkpoint.get("entries", [])
                    if entry.get("zone") == "bypass" and entry.get("prefix") in prefixes
                ],
            }
        except (OSError, ValueError):
            row["checkpoint"] = "unavailable"
        row["restart_marker_present"] = pathlib.Path("/run/kikimora/core-restart.pending").exists()
        timeline.write(json.dumps(row, separators=(",", ":")) + "\n")
        time.sleep(1)
PY
    TIMELINE_PID=$!
}
stop_g6_timeline() {
    if [[ -n "$TIMELINE_PID" ]]; then
        kill "$TIMELINE_PID" 2>/dev/null || true
        wait "$TIMELINE_PID" 2>/dev/null || true
        TIMELINE_PID=""
    fi
    if [[ -n "$G6_START_TIMESTAMP" ]]; then
        journalctl -u kikimora-core.service -u leshy.service --since "$G6_START_TIMESTAMP" --no-pager \
            >"$OUT_DIR/g6-startup-journal.log" 2>&1 || true
    fi
}
dig_leshy() { # dig_leshy <outfile> [host]: retry while the Leshy listener settles
    local out="$1"
    local host="${2:-example.com}"
    for _ in 1 2 3 4 5; do
        if dig @127.0.0.1 -p 53053 "$host" A +time=3 +tries=1 +short >"$out" 2>&1 && [[ -s "$out" ]]; then
            return 0
        fi
        sleep 2
    done
    return 1
}
snapshot_bypass_config() {
    [[ -s "$BYPASS_CONFIG" ]] || fail "configured bypass owner is missing or empty: $BYPASS_CONFIG"
    BYPASS_OWNER="$(tr -d '[:space:]' <"$BYPASS_CONFIG")"
    [[ "$BYPASS_OWNER" != "direct" ]] || fail "R8B synthetic bypass gate requires a configured tunnel owner"
    local configured=0 r
    for r in "${ROLE_ARR[@]}"; do
        [[ "$r" == "$BYPASS_OWNER" ]] && configured=1
    done
    (( configured )) || fail "bypass owner '$BYPASS_OWNER' is not one of ROLES (${ROLE_ARR[*]})"
    BYPASS_BACKUP="$OUT_DIR/bypass.conf.bak"
    cp -a "$BYPASS_CONFIG" "$BYPASS_BACKUP"
    BYPASS_SHA256="$(sha256sum "$BYPASS_CONFIG" | cut -d' ' -f1)"
    BYPASS_STAT="$(stat -c '%d:%i:%s:%a:%y' "$BYPASS_CONFIG")"
}
assert_bypass_config_unchanged() {
    [[ -f "$BYPASS_CONFIG" ]] || fail "durable bypass config disappeared: $BYPASS_CONFIG"
    local current_sha current_stat
    current_sha="$(sha256sum "$BYPASS_CONFIG" | cut -d' ' -f1)"
    current_stat="$(stat -c '%d:%i:%s:%a:%y' "$BYPASS_CONFIG")"
    [[ "$current_sha" == "$BYPASS_SHA256" ]] || fail "bypass.conf bytes changed during all-off transition"
    [[ "$current_stat" == "$BYPASS_STAT" ]] || fail "bypass.conf metadata changed during all-off transition"
}
assert_bypass_zone_presence() { # assert_bypass_zone_presence present|absent
    local want="$1"
    [[ -s "$LESHY_CONFIG" ]] || fail "generated Leshy config is missing or empty: $LESHY_CONFIG"
    if [[ "$want" == "present" ]]; then
        grep -Fq 'name = "bypass"' "$LESHY_CONFIG" || fail "generated Leshy config lacks the configured synthetic bypass zone"
    else
        if grep -Fq 'name = "bypass"' "$LESHY_CONFIG"; then
            fail "generated Leshy config retained the synthetic bypass zone while all roles were off"
        fi
    fi
}
checkpoint_has_bypass_prefix() { # checkpoint_has_bypass_prefix <prefix> [active] [owner]
    python3 - "$ROLE_STATE_DIR" "$1" "${2:-any}" "${3:-}" <<'PY'
import json
import pathlib
import sys

root, prefix, wanted, owner = sys.argv[1:]
if owner:
    paths = [pathlib.Path(root) / owner / "selected-routes.json"]
else:
    paths = pathlib.Path(root).glob("*/selected-routes.json")
for path in paths:
    try:
        checkpoint = json.loads(path.read_text())
    except (OSError, ValueError):
        continue
    if owner and checkpoint.get("role") != owner:
        continue
    for entry in checkpoint.get("entries", []):
        if entry.get("zone") != "bypass" or entry.get("prefix") != prefix:
            continue
        if owner and entry.get("role") != owner:
            continue
        if wanted == "any" or str(entry.get("state", "")).lower() == wanted:
            raise SystemExit(0)
raise SystemExit(1)
PY
}
selected_route_present() { # selected_route_present <IPv4-prefix>
    local host="${1%/32}"
    ip -4 route show table main | awk -v host="$host" '$1 == host { found=1 } END { exit !found }'
}
wait_bypass_prefix_state() { # wait_bypass_prefix_state <prefix> present|absent <timeout>
    local prefix="$1" want="$2" deadline=$((SECONDS + $3))
    while (( SECONDS <= deadline )); do
        if [[ "$want" == "present" ]]; then
            if selected_route_present "$prefix" && checkpoint_has_bypass_prefix "$prefix" active "$BYPASS_OWNER"; then
                return 0
            fi
        elif ! selected_route_present "$prefix" && ! checkpoint_has_bypass_prefix "$prefix"; then
            return 0
        fi
        sleep 1
    done
    return 1
}
choose_unlisted_bypass_host() {
    python3 - /etc/kikimora <<'PY'
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
patterns = []
for path in root.rglob("*.txt"):
    if path.name == "bypass.txt":
        continue
    try:
        lines = path.read_text().splitlines()
    except OSError:
        continue
    for raw in lines:
        pattern = raw.strip()
        if not pattern or pattern.startswith("#"):
            continue
        try:
            patterns.append(re.compile(pattern, re.IGNORECASE))
        except re.error:
            # A malformed existing list must not make a candidate appear unlisted.
            patterns.append(re.compile(re.escape(pattern), re.IGNORECASE))

for host in ("example.com", "example.net", "example.org", "iana.org", "cloudflare.com", "kernel.org"):
    if not any(pattern.search(host) for pattern in patterns):
        print(host)
        raise SystemExit(0)
raise SystemExit("no known DNS test hostname is absent from every ordinary routing list")
PY
}
resolve_bypass_prefix() { # resolve_bypass_prefix <host> <outfile>
    local host="$1" out="$2" address
    dig_leshy "$out" "$host" || return 1
    address="$(python3 - "$out" <<'PY'
import ipaddress
import pathlib
import sys

for token in pathlib.Path(sys.argv[1]).read_text().split():
    try:
        address = ipaddress.ip_address(token)
    except ValueError:
        continue
    if address.version == 4:
        print(address)
        raise SystemExit(0)
raise SystemExit("Leshy returned no IPv4 address")
PY
)" || return 1
    BYPASS_PREFIX="$address/32"
    wait_bypass_prefix_state "$BYPASS_PREFIX" present 30
}

echo "=== issue #31 disconnect/teardown acceptance gates ==="
echo "Output: $OUT_DIR"
echo "--- harness identities ---"
echo "harness: $HARNESS_PATH"
echo "harness sha256: $HARNESS_SHA256"
echo "source sha: $SOURCE_SHA"
[[ "$SOURCE_SHA" != "unknown" ]] || fail "the source SHA is unknown: run from a checkout or set VM_DISCONNECT_SOURCE_SHA"
if [[ $RELEASE_RUN -eq 1 ]]; then
    pass "release-run contract: any skipped row below fails the run"
fi

# ---------------------------------------------------------------------------
# G0. Preflight: configured roles, core reachable, no restart marker
# ---------------------------------------------------------------------------
echo "--- G0. Preflight ---"
core status --json >"$OUT_DIR/status.json" || fail "core status unavailable"
for r in "${ROLE_ARR[@]}"; do
    [[ -n "$(role_field "$r" id | tr -d '"')" ]] ||
        fail "role $r not configured (have: $(python3 -c "import json;print(' '.join(x['id'] for x in json.load(open('$OUT_DIR/status.json'))['roles']))"))"
done
[[ -e "$MARKER" ]] && fail "stale restart marker $MARKER present; remove it before the run"
if [[ "$SINGLE_ROLE_SUBSET" == "1" ]]; then
    (( ${#ROLE_ARR[@]} == 1 )) || fail "single-role subset requires exactly one role in ROLES"
    SKIPPED+="G2(two-role-isolation-requires-second-profile) "
else
    (( ${#ROLE_ARR[@]} == 2 )) || fail "ROLES must name exactly two roles"
fi
snapshot_bypass_config
BYPASS_HOST="$(choose_unlisted_bypass_host)" || fail "cannot choose an unlisted synthetic-bypass DNS hostname"
if [[ "$SINGLE_ROLE_SUBSET" == "1" ]]; then
    pass "preflight: one real role configured (${ROLE_ARR[*]}); G2 sibling isolation is explicitly excluded"
else
    pass "preflight: two roles configured (${ROLE_ARR[*]}), core reachable, no restart marker"
fi

# Roles must start connected: the gates exercise release from a live state.
if ! wait_roles_state Ready 5 "${ROLE_ARR[@]}"; then
    core connect-all >/dev/null
    wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}" || fail "roles did not reach Ready"
fi
RESTORE_LIVE_STATE=1
pass "roles connected and Ready"

# ---------------------------------------------------------------------------
# G1. Baseline of the connected state
# ---------------------------------------------------------------------------
echo "--- G1. Baseline ---"
capture_net() { # capture_net <file>
    {
        echo "=== routes v4 ==="; ip -4 route show
        echo "=== routes v6 ==="; ip -6 route show
        echo "=== table 51890 v4 ==="; ip -4 route show table 51890 2>/dev/null
        echo "=== table 51890 v6 ==="; ip -6 route show table 51890 2>/dev/null
        echo "=== rules v4 ==="; ip -4 rule show
        echo "=== rules v6 ==="; ip -6 rule show
        echo "=== parks (table 254, unreachable metric 42760) ==="
        ip -4 route show table 254 | grep 'unreachable.*metric 42760' || true
        ip -6 route show table 254 | grep 'unreachable.*metric 42760' || true
    } >"$1"
}
capture_net "$OUT_DIR/net-connected.txt"
ls -la "$PUB_DIR" >"$OUT_DIR/publications-connected.txt" 2>/dev/null || true
pass "baseline captured"
if [[ "$DEBUG_CAPTURE" == "1" ]]; then
    enable_route_debug_capture
    DEBUG_SERVICE_USED=1
    echo "--- diagnostic debug-capture startup restart (outside G0-G7) ---"
    systemctl restart kikimora-core.service
    wait_managed_ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}" ||
        fail "core did not regain Ready, healthy validation, publication, and route authority after the diagnostic restart"
    DEBUG_ENV_ACTUAL="$(systemctl show kikimora-core.service -p Environment --value)"
    [[ "$DEBUG_ENV_ACTUAL" == *"KIKIMORA_DEBUG_LOG=$DEBUG_LOG_PATH"* ]] ||
        fail "systemd did not pass the opt-in debug log path to kikimora-core"
    [[ "$DEBUG_ENV_ACTUAL" == *"KIKIMORA_AWG_HEALTH_TRACE=$AWG_HEALTH_TRACE_PATH"* ]] ||
        fail "systemd did not pass the opt-in AWG health trace path to kikimora-core"
    pass "systemd accepted the temporary [Service] debug Environment"
    pass "diagnostic restart recovered the managed Ready state; G0/G1 baseline was captured before the drop-in"
fi

# The core withdraws publications asynchronously on the disable event, so a
# just-finished DisconnectAll may be observed mid-settle: the assertion waits
# a bounded window for the owned state to drain before declaring residue.
debug_owned_state() {
    echo "DEBUG residue: t4=[$(ip -4 route show table 51890 2>/dev/null)]" \
        "t6=[$(ip -6 route show table 51890 2>/dev/null)]" \
        "r4=[$(ip -4 rule show | grep 'lookup 51890' || true)]" \
        "r6=[$(ip -6 rule show | grep 'lookup 51890' || true)]" \
        "p4=[$(ip -4 route show table 254 | grep 'unreachable.*metric 42760' || true)]" \
        "p6=[$(ip -6 route show table 254 | grep 'unreachable.*metric 42760' || true)]" \
        "pub=[$(find "$PUB_DIR" -maxdepth 1 -type f -printf '%f ' 2>/dev/null)]" >&2
}

wait_owned_state_gone() { # wait_owned_state_gone <timeout-seconds>
    local deadline=$((SECONDS + $1))
    while (( SECONDS <= deadline )); do
        # owned_state_clean exits 0 exactly when nothing is left.
        if owned_state_clean; then
            return 0
        fi
        sleep 1
    done
    debug_owned_state
    return 1
}

owned_state_clean() { # exit 0 when no owned routes/rules/parks/publications remain
    local owned=0 c1 c2 c3 c4 c5 c6 c7
    c1="$(ip -4 route show table 51890 2>/dev/null)"
    c2="$(ip -6 route show table 51890 2>/dev/null)"
    c3="$(ip -4 rule show | grep 'lookup 51890' || true)"
    c4="$(ip -6 rule show | grep 'lookup 51890' || true)"
    c5="$(ip -4 route show table 254 | grep 'unreachable.*metric 42760' || true)"
    c6="$(ip -6 route show table 254 | grep 'unreachable.*metric 42760' || true)"
    c7="$(find "$PUB_DIR" -maxdepth 1 -name '*.dev' 2>/dev/null || true)"
    [[ -n "$c1" ]] && owned=1
    [[ -n "$c2" ]] && owned=1
    [[ -n "$c3" ]] && owned=1
    [[ -n "$c4" ]] && owned=1
    [[ -n "$c5" ]] && owned=1
    [[ -n "$c6" ]] && owned=1
    [[ -n "$c7" ]] && owned=1
    if [[ "$owned" == "1" ]]; then
        echo "residue: t4=[$c1] t6=[$c2] r4=[$c3] r6=[$c4] p4=[$c5] p6=[$c6] dev=[$c7]" >&2
    fi
    return "$owned"
}

# ---------------------------------------------------------------------------
# G2. DisconnectRole isolates the sibling
# ---------------------------------------------------------------------------
echo "--- G2. DisconnectRole isolation ---"
if [[ "$SINGLE_ROLE_SUBSET" == "1" ]]; then
    echo "SKIP: sibling isolation needs a second real role profile"
else
    core disconnect --role "${ROLE_ARR[0]}" >/dev/null
    wait_roles_state Stopped 20 "${ROLE_ARR[0]}" || fail "${ROLE_ARR[0]} did not stop"
    [[ -e "$PUB_DIR/${ROLE_ARR[0]}.dev" ]] && fail "${ROLE_ARR[0]} publication survived DisconnectRole"
    [[ -e "$PUB_DIR/${ROLE_ARR[1]}.dev" ]] || fail "${ROLE_ARR[1]} publication was removed by a sibling disconnect"
    core status --json >"$OUT_DIR/status.json"
    [[ "$(role_field "${ROLE_ARR[1]}" state | tr -d '"')" == "Ready" ]] || fail "${ROLE_ARR[1]} left Ready by the sibling disconnect"
    pass "DisconnectRole removed only ${ROLE_ARR[0]}'s resources; ${ROLE_ARR[1]} stayed Ready"

    echo "--- G2b. Reconnect ${ROLE_ARR[0]} ---"
    core connect --role "${ROLE_ARR[0]}" >/dev/null
    wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[0]}" || fail "${ROLE_ARR[0]} did not reconnect"
    pass "${ROLE_ARR[0]} reconnected to Ready"
fi

# ---------------------------------------------------------------------------
# G3. DisconnectAll: zero owned state, then idempotent
# ---------------------------------------------------------------------------
echo "--- G3. DisconnectAll zero-residual ---"
resolve_bypass_prefix "$BYPASS_HOST" "$OUT_DIR/dig-bypass-before-disconnect.txt" ||
    fail "could not resolve an unlisted host through the configured synthetic bypass owner"
pass "real synthetic bypass route active before DisconnectAll: $BYPASS_HOST -> $BYPASS_PREFIX (owner $BYPASS_OWNER)"
core disconnect-all >/dev/null
wait_roles_state Stopped 30 "${ROLE_ARR[@]}" || fail "roles did not stop"
if ! wait_owned_state_gone 10; then
    capture_net "$OUT_DIR/net-after-disconnectall.txt"
    fail "Kikimora-owned network state survived DisconnectAll (see net-after-disconnectall.txt)"
fi
wait_bypass_prefix_state "$BYPASS_PREFIX" absent 10 || fail "synthetic bypass route or checkpoint survived DisconnectAll: $BYPASS_PREFIX"
assert_bypass_zone_presence absent
assert_bypass_config_unchanged
systemctl is-active --quiet kikimora-core || fail "core must stay alive after DisconnectAll"
pass "DisconnectAll drained synthetic bypass route/checkpoint and removed Leshy bypass zone; bypass.conf stayed unchanged"
pass "DisconnectAll left zero owned routes/rules/parks/publications; core still alive"

echo "--- G3b. Idempotent DisconnectAll ---"
wait_owned_state_gone 10 || true
capture_net "$OUT_DIR/net-idem-before.txt"
core disconnect-all >/dev/null
sleep 2
capture_net "$OUT_DIR/net-idem-after.txt"
if ! diff -u "$OUT_DIR/net-idem-before.txt" "$OUT_DIR/net-idem-after.txt" >"$OUT_DIR/net-idem.diff"; then
    fail "second DisconnectAll mutated the network (see net-idem.diff)"
fi
pass "second DisconnectAll produced no further mutations"

# ---------------------------------------------------------------------------
# G4. The idle core still accepts ConnectAll
# ---------------------------------------------------------------------------
echo "--- G4. ConnectAll from idle ---"
core connect-all >/dev/null
wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}" || fail "roles did not reconnect after DisconnectAll"
assert_bypass_config_unchanged
assert_bypass_zone_presence present
resolve_bypass_prefix "$BYPASS_HOST" "$OUT_DIR/dig-bypass-after-connectall.txt" ||
    fail "ConnectAll did not restore the synthetic bypass route after desired intent committed"
pass "ConnectAll restored configured bypass owner after roles reached Ready: $BYPASS_HOST -> $BYPASS_PREFIX"

# ---------------------------------------------------------------------------
# G5. Graceful stop releases the same state; DNS owner goes with the core
# ---------------------------------------------------------------------------
echo "--- G5. Graceful stop equivalence ---"
[[ -e "$MARKER" ]] && fail "restart marker must not exist before the plain stop"
wait_bypass_prefix_state "$BYPASS_PREFIX" present 10 || fail "synthetic bypass route is not active before graceful stop"
DNS_WAS_ACTIVE=0
if systemctl is-active --quiet kikimora-leshy-dns.service; then
    DNS_WAS_ACTIVE=1
fi
systemctl stop kikimora-core.service
if ! wait_owned_state_gone 10; then
    capture_net "$OUT_DIR/net-after-stop.txt"
    fail "graceful stop left owned network state (see net-after-stop.txt)"
fi
wait_bypass_prefix_state "$BYPASS_PREFIX" absent 10 || fail "graceful ReleaseProduct left synthetic bypass route/checkpoint: $BYPASS_PREFIX"
assert_bypass_zone_presence absent
assert_bypass_config_unchanged
systemctl is-active --quiet kikimora-core && fail "core still active after stop"
if (( DNS_WAS_ACTIVE )); then
    systemctl is-active --quiet kikimora-leshy-dns.service && fail "DNS owner still active after the core stopped"
    pass "DNS owner stopped with the core (PartOf)"
else
    SKIPPED+="G5-PartOf(DNS-owner-not-enabled) "
    pass "DNS owner was not enabled; skip the PartOf observation"
fi
pass "graceful stop released the network exactly like DisconnectAll"
systemctl start kikimora-core.service
wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}" || fail "roles did not reconnect after the graceful stop cycle"
assert_bypass_zone_presence present
assert_bypass_config_unchanged
resolve_bypass_prefix "$BYPASS_HOST" "$OUT_DIR/dig-bypass-after-start.txt" ||
    fail "configured bypass owner did not recover after the graceful start"
pass "roles and configured bypass owner recovered after start: $BYPASS_HOST -> $BYPASS_PREFIX"

# ---------------------------------------------------------------------------
# G6. Restart with the marker keeps the transient fail-closed contract
# ---------------------------------------------------------------------------
echo "--- G6. Marker restart ---"
LESHY_NRESTARTS_BEFORE="$(systemctl show leshy.service -p NRestarts --value)"
G6_START_TIMESTAMP="$(date --iso-8601=seconds)"
echo "G6 timeline starts: $G6_START_TIMESTAMP"
start_g6_timeline
touch "$MARKER"
systemctl restart kikimora-core.service
if ! wait_roles_state Ready "$RECONNECT_TIMEOUT" "${ROLE_ARR[@]}"; then
    stop_g6_timeline
    fail "roles did not recover after the marker restart (see g6-startup-timeline.jsonl and g6-startup-journal.log)"
fi
leshy_deadline=$((SECONDS + RECONNECT_TIMEOUT))
until systemctl is-active --quiet leshy.service; do
    (( SECONDS <= leshy_deadline )) || fail "Leshy did not become active after the marker restart"
    sleep 2
done
sleep 5
LESHY_NRESTARTS_AFTER="$(systemctl show leshy.service -p NRestarts --value)"
echo "G6 Leshy NRestarts: before=$LESHY_NRESTARTS_BEFORE after=$LESHY_NRESTARTS_AFTER"
if [[ "$LESHY_NRESTARTS_AFTER" != "$LESHY_NRESTARTS_BEFORE" ]]; then
    GATE_FAILURES+="G6-first-attempt(restarts=$LESHY_NRESTARTS_BEFORE->$LESHY_NRESTARTS_AFTER) "
    echo "FAIL: Leshy required a systemd restart after the marker restart; continue to G7 while Ready"
else
    pass "Leshy completed the marker restart without a systemd retry"
fi
stop_g6_timeline
if [[ "$DEBUG_CAPTURE" == "1" && -n "$AWG_TRACE_BIN_DIR" ]]; then
    [[ -s "$AWG_HEALTH_TRACE_PATH" ]] || fail "instrumented Toad produced no AWG health trace"
    pass "instrumented Toad captured raw AWG handshake timestamps and counters"
fi
[[ -e "$MARKER" ]] && fail "ExecStopPost must remove the restart marker after the stop"
pass "marker restart reached Ready and the marker was cleaned up"

# ---------------------------------------------------------------------------
# G7. UDP/53-drop TCP/53-pass DNS fixture
# ---------------------------------------------------------------------------
echo "--- G7. DNS transport fixture ---"
if [[ "${SKIP_DNS_FIXTURE:-0}" == "1" ]]; then
    SKIPPED+="G7(SKIP_DNS_FIXTURE) "
    echo "SKIP: DNS transport fixture disabled by SKIP_DNS_FIXTURE"
else
    # The cleanup restores this snapshot, so the operator's config survives
    # every exit path — including failures inside the gate.
    CONFIG_BACKUP="$OUT_DIR/config.toml.bak"
    cp "$LESHY_CONFIG" "$CONFIG_BACKUP"
    iptables -A OUTPUT -p udp --dport 53 ! -o lo -j REJECT
    core_local generate-leshy --dns-protocol tcp >/dev/null
    grep -q 'dns_protocol = "tcp"' "$LESHY_CONFIG" || fail "dns_protocol=tcp did not survive regeneration"
    systemctl restart leshy.service
    if dig_leshy "$OUT_DIR/dig-tcp.txt"; then
        pass "Leshy resolves over TCP while upstream UDP/53 is blocked"
    else
        fail "Leshy failed to resolve with dns_protocol=tcp under UDP block (see dig-tcp.txt)"
    fi
    # Revert: restore the operator's original config and prove resolution.
    cp "$CONFIG_BACKUP" "$LESHY_CONFIG"
    CONFIG_BACKUP=""
    systemctl restart leshy.service
    if dig_leshy "$OUT_DIR/dig-revert.txt"; then
        pass "fixture reverted, Leshy resolves on the restored config"
    else
        fail "Leshy stopped resolving after the fixture revert"
    fi
fi

if [[ -n "$GATE_FAILURES" ]]; then
    echo "GATE FAILURES: $GATE_FAILURES" >&2
    exit 1
fi
echo "=== ALL GATES PASSED${SKIPPED:+ (skipped: $SKIPPED)} ==="
if [[ -n "$SKIPPED" ]]; then
    if [[ $RELEASE_RUN -eq 1 ]]; then
        echo "RELEASE RUN FAILED: a release acceptance run must not finish green with skipped rows ($SKIPPED)" >&2
        exit 1
    fi
    echo "non-release run: skipped rows ($SKIPPED) are recorded above and excluded from the mandatory set explicitly"
fi
