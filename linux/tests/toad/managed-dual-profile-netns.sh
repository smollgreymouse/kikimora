#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# managed-dual-profile-netns.sh — PROD4 dual-VPN/profile product acceptance
# (2026-11-16 production-readiness audit §6).
#
# One chain on the real core + real pinned Leshy + two deterministic
# ready-toad roles:
#
#   real core + two concurrently enabled roles + two Leshy zones
#   + selected routes through both at the same time
#   + global bypass/default owner + active profiles
#   + rapid profile switching + restart persistence
#
# Rows D1-D18 of the audit are asserted in order. The harness owns only
# throw-away fixtures: its unique /run/kk-dual-profile-$$ tree (generated
# Leshy config, domain lists, bypass decision, state, publication root) and
# its own network namespace. The installed /etc/kikimora/leshy tree is
# never touched (AUD3, 2026-11-16 post-e7ec9c2 audit §4.6); the only
# host-level mutation is temporarily stopping/restoring the installed
# leshy.service while the shared writer lock is needed, and the run asserts
# that the /etc tree digest is identical before and after.
#
# Usage (root on the Ubuntu VM):
#   sudo bash linux/tests/toad/managed-dual-profile-netns.sh \
#       --core /abs/kikimora-core \
#       --ready-toad /abs/ready-toad \
#       --leshy /abs/leshy \
#       --routeprobe /abs/routeprobe
set -Eeuo pipefail

CORE=""
READY_TOAD=""
LESHY=""
ROUTEPROBE=""
SOURCE_SHA_ARG=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --core) CORE="$2"; shift 2 ;;
        --ready-toad) READY_TOAD="$2"; shift 2 ;;
        --leshy) LESHY="$2"; shift 2 ;;
        --routeprobe) ROUTEPROBE="$2"; shift 2 ;;
        --source-sha) SOURCE_SHA_ARG="$2"; shift 2 ;;
        *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
done

for bin in "$CORE" "$READY_TOAD" "$LESHY" "$ROUTEPROBE"; do
    [[ -n "$bin" ]] || { echo "missing --core/--ready-toad/--leshy/--routeprobe" >&2; exit 2; }
    [[ "$bin" = /* && -x "$bin" ]] || { echo "binary must be an absolute executable path: $bin" >&2; exit 2; }
done

NS="kk-dual-profile-$$"
ROOT="/run/kk-dual-profile-$$"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS_PATH="$(readlink -f "${BASH_SOURCE[0]}")"
HARNESS_SHA256="$(sha256sum "$HARNESS_PATH" | cut -d' ' -f1)"
# The source SHA comes from the checkout when the harness runs from one;
# otherwise the host MUST supply it through --source-sha (T1R §7.2 identity
# contract).
SOURCE_SHA="${SOURCE_SHA_ARG:-$(git -C "$SCRIPT_DIR/../../.." rev-parse HEAD 2>/dev/null || echo unknown)}"
FIXTURES="$SCRIPT_DIR/fixtures"
SOCKET="$ROOT/core.sock"
STATE="$ROOT/state"
PUB="$ROOT/leshy/vpn"
CONFIG="$ROOT/config"
LESHY_ROOT="$ROOT/leshy"
LESHY_CONFIG="$LESHY_ROOT/config.toml"
ROUTING_DIR="$LESHY_ROOT/domains"
BYPASS_CONFIG="$LESHY_ROOT/bypass.conf"
ETC_LESHY_TREE="/etc/kikimora/leshy"
MARKER="$CONFIG/leshy-managed.json"
AUTH_FILE="$STATE/control-route-auth.key"

IF0="kkdual0"
IF1="kkdual1"
V4_0="203.0.113.10"
V6_0="2001:db8:dead::10"
V4_1="203.0.113.20"
V6_1="2001:db8:dead::20"
V4_CATCH="203.0.113.99"

CORE_PID=""
LESHY_PID=""
STUB_PID=""
WATCH_PID=""
LESHY_SERVICE_WAS_ACTIVE=""
DNS_SERVICE_WAS_ACTIVE=""

note() { echo "== $*"; }
pass() { echo "PASS: $*"; }
die() {
    echo "FAIL: $*" >&2
    exit 1
}

print_diagnostics() {
    echo "--- failure diagnostics (PROD4) ---"
    ip -n "$NS" -details -4 route show table main 2>/dev/null || true
    ip -n "$NS" -details -6 route show table main 2>/dev/null || true
    for role in primary secondary; do
        cat "$STATE/$role/selected-routes.json" 2>/dev/null || true
    done
    cat "$MARKER" 2>/dev/null || true
    "$CORE" status --socket "$SOCKET" --json 2>/dev/null || true
    echo "--- core.log ---"; tail -60 "$ROOT/core.log" 2>/dev/null || true
    echo "--- leshy.log ---"; tail -60 "$ROOT/leshy.log" 2>/dev/null || true
    echo "--- ready-toad.log ---"; tail -40 "$ROOT/ready-toad.log" 2>/dev/null || true
    echo "--- d13.out ---"; cat "$ROOT/d13.out" 2>/dev/null || true
    echo "--- d14-watch.jsonl (tail) ---"; tail -20 "$ROOT/d14-watch.jsonl" 2>/dev/null || true
    echo "--- d14.out ---"; cat "$ROOT/d14.out" 2>/dev/null || true
    echo "--- d6-set-bypass.out ---"; cat "$ROOT/d6-set-bypass.out" 2>/dev/null || true
}

cleanup() {
    if [[ -n "${CORE_PID:-}" ]]; then
        kill "$CORE_PID" 2>/dev/null || true
    fi
    if [[ -n "${LESHY_PID:-}" ]]; then
        kill "$LESHY_PID" 2>/dev/null || true
    fi
    # The product reload hook spawns fresh Leshy children whose PIDs the
    # harness does not track: every Leshy bound to THIS run's unique config
    # root is this run's child and must go, or the next run's writer lock is
    # busy.
    pkill -f "leshy $LESHY_CONFIG" 2>/dev/null || true
    if [[ -n "${STUB_PID:-}" ]]; then
        kill "$STUB_PID" 2>/dev/null || true
    fi
    if [[ -n "${WATCH_PID:-}" ]]; then
        kill "$WATCH_PID" 2>/dev/null || true
    fi
    ip netns del "$NS" >/dev/null 2>&1 || true
    rm -rf "$ROOT" >/dev/null 2>&1 || true
    if [[ -n "$LESHY_SERVICE_WAS_ACTIVE" ]]; then
        systemctl start leshy >/dev/null 2>&1 || true
    fi
    if [[ -n "$DNS_SERVICE_WAS_ACTIVE" ]]; then
        systemctl start kikimora-leshy-dns.service >/dev/null 2>&1 || true
    fi
}
on_exit() {
    rc=$?
    if [[ $rc -ne 0 ]]; then print_diagnostics; fi
    cleanup
    exit "$rc"
}
trap on_exit EXIT

# AUD3 §4.6: the installed leshy.service is stopped (shared writer lock), which
# also stops its PartOf DNS companion. Restore both units to their prior active
# state. The /etc/kikimora/leshy tree is never modified; its digest is asserted
# unchanged at the end of the run.
for stale_ns in $(ip netns list 2>/dev/null | awk '{print $1}' | grep '^kk-dual-profile-' || true); do
    ip netns del "$stale_ns" >/dev/null 2>&1 || true
done
if systemctl is-active leshy >/dev/null 2>&1; then
    LESHY_SERVICE_WAS_ACTIVE=1
fi
if systemctl is-active kikimora-leshy-dns.service >/dev/null 2>&1; then
    DNS_SERVICE_WAS_ACTIVE=1
fi
if [[ -n "$LESHY_SERVICE_WAS_ACTIVE" ]]; then
    systemctl stop leshy >/dev/null 2>&1 || true
fi
sleep 1

note "harness identities"
note "harness: $HARNESS_PATH"
note "harness sha256: $HARNESS_SHA256"
note "source sha: $SOURCE_SHA"
ETC_DIGEST_BEFORE="$(find "$ETC_LESHY_TREE" -type f -print0 2>/dev/null | sort -z | xargs -0 sha256sum 2>/dev/null | sha256sum | cut -d' ' -f1)"
note "/etc/kikimora/leshy tree digest before: $ETC_DIGEST_BEFORE"
for bin in "$CORE" "$READY_TOAD" "$LESHY" "$ROUTEPROBE"; do
    note "$bin sha256: $(sha256sum "$bin" | cut -d' ' -f1)"
done

# --- fixture namespace -------------------------------------------------------
note "fixture namespace and two distinct role interfaces"
ip netns add "$NS"
ip -n "$NS" link set lo up
ip -n "$NS" link add kkunderlay0 type dummy
ip -n "$NS" address add 198.51.100.2/24 dev kkunderlay0
ip -n "$NS" link set kkunderlay0 up
ip -n "$NS" route add default via 198.51.100.1 dev kkunderlay0 onlink
# shellcheck disable=SC2086 # the two interface specs are word-split on purpose
for spec in "$IF0 10.203.0.1/24 2001:db8:203::1/64" "$IF1 10.204.0.1/24 2001:db8:204::1/64"; do
    set -- $spec
    ip -n "$NS" link add "$1" type dummy
    ip -n "$NS" address add "$2" dev "$1"
    ip -n "$NS" address add "$3" dev "$1"
    ip -n "$NS" link set "$1" up
done

rm -rf "$ROOT"
mkdir -p "$CONFIG" "$STATE" "$PUB" "$ROUTING_DIR" "$LESHY_ROOT"

# leshy-reload.sh is the PRODUCT reload seam: the core's live policy
# transactions invoke it through --leshy-reload-command, so every routing
# list, bypass and IPv6 change reaches the harness-owned Leshy child exactly
# the way production restarts the system service. No row performs a reload
# outside this hook (AUD2B §3.5).
cat > "$ROOT/leshy-reload.sh" <<RELOAD
#!/usr/bin/env bash
set -u
PIDFILE="$ROOT/leshy.pid"
LOG="$ROOT/leshy.log"
if [[ -f "\$PIDFILE" ]]; then
    oldpid=\$(cat "\$PIDFILE")
    kill -TERM "\$oldpid" 2>/dev/null || true
    for _ in \$(seq 1 50); do
        kill -0 "\$oldpid" 2>/dev/null || break
        sleep 0.1
    done
    kill -KILL "\$oldpid" 2>/dev/null || true
fi
nohup "$LESHY" "$LESHY_CONFIG" >> "\$LOG" 2>&1 &
echo \$! > "\$PIDFILE"
sleep 0.7
RELOAD
chmod +x "$ROOT/leshy-reload.sh"
cat > "$LESHY_CONFIG" <<'TOML'
[server]
listen_address = "127.0.0.1:15353"
default_upstream = ["127.0.0.1:15354"]
route_failure_mode = "servfail"
TOML

cat > "$CONFIG/primary.toml" <<TOML
name = "primary"
protocol = "openconnect"
interface = "$IF0"
mtu = 1380
state_dir = "$STATE/primary"
leshy_zone = "primary"
profiles = ["default", "both", "primary-only"]
address = ["10.203.0.1/24", "2001:db8:203::1/64"]

[openconnect]
gateway = "198.51.100.1"
username = "fixture"
password_file = "$ROOT/fixture-password"
TOML

cat > "$CONFIG/secondary.toml" <<TOML
name = "secondary"
protocol = "openconnect"
interface = "$IF1"
mtu = 1380
state_dir = "$STATE/secondary"
leshy_zone = "secondary"
profiles = ["default", "both", "secondary-only"]
address = ["10.204.0.1/24", "2001:db8:204::1/64"]

[openconnect]
gateway = "198.51.100.1"
username = "fixture"
password_file = "$ROOT/fixture-password"
TOML

printf 'fixture-password\n' > "$ROOT/fixture-password"
cat > "$ROOT/ownership.conf" <<'OWN'
routing_owner = "go"
tunnel_owner = "go"
endpoint_owner = "go"
OWN

echo "$IF0" > "$PUB/primary.dev"
echo "$IF1" > "$PUB/secondary.dev"
printf 'primary.test\nprimary2.test\nprimary3.test\nprimary4.test\nprimary5.test\n' > "$ROUTING_DIR/primary.txt"
printf 'secondary.test\nsecondary2.test\nsecondary3.test\nsecondary4.test\nsecondary5.test\nsecondary6.test\nsecondary7.test\n' > "$ROUTING_DIR/secondary.txt"

ip netns exec "$NS" python3 "$FIXTURES/dns-dual-stub.py" > "$ROOT/stub.log" 2>&1 &
STUB_PID=$!

start_core() {
    KIKIMORA_RESTART_MARKER="$ROOT/core-restart.pending" \
    ip netns exec "$NS" "$CORE" serve \
        --socket "$SOCKET" \
        --leshy-startup-gate-socket "$ROOT/leshy-startup.sock" \
        --state-dir "$STATE" \
        --leshy-publication-dir "$PUB" \
        --leshy-config "$LESHY_CONFIG" \
        --routing-dir "$ROUTING_DIR" \
        --bypass-config "$BYPASS_CONFIG" \
        --config-dir "$CONFIG" \
        --endpoint-provider-dir "$ROOT/providers" \
        --ownership-config "$ROOT/ownership.conf" \
        --toad-binary "$READY_TOAD" \
        --leshy-reload-command "$ROOT/leshy-reload.sh" >> "$ROOT/core.log" 2>&1 &
    CORE_PID=$!
}

start_leshy() {
    ip netns exec "$NS" "$LESHY" "$LESHY_CONFIG" >> "$ROOT/leshy.log" 2>&1 &
    LESHY_PID=$!
    echo "$LESHY_PID" > "$ROOT/leshy.pid"
}

json_field() {
    "$CORE" status --socket "$SOCKET" --json 2>/dev/null | python3 -c '
import json, sys
snap = json.load(sys.stdin)
role_id, path = sys.argv[1], sys.argv[2]
role = next((r for r in snap.get("roles", []) if r.get("id") == role_id), None)
value = role if role is not None else snap
for part in path.split("."):
    if not isinstance(value, dict):
        value = ""
        break
    value = value.get(part, "")
print("" if value is None else value)
' "$1" "$2"
}

top_field() { json_field "__none__" "$1"; }
role_field() { json_field "$1" "$2"; }

wait_startup() {
    local deadline=${1:-40}
    until ip netns exec "$NS" "$CORE" wait-startup --socket "$SOCKET" --timeout 1s >/dev/null 2>&1; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "the core never reached startup readiness"
        sleep 1
    done
}

wait_role() {
    local role=$1 want=$2 deadline=${3:-60}
    until [[ "$(role_field "$role" state)" == "$want" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "role $role never reached $want (state=$(role_field "$role" state), error=$(role_field "$role" last_error))"
        sleep 0.5
    done
}

wait_role_not_ready() {
    local role=$1 deadline=${2:-60}
    while [[ "$(role_field "$role" state)" == "Ready" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "role $role stayed Ready"
        sleep 0.5
    done
}

v4_details() { ip -n "$NS" -details -4 route show table main; }
v6_details() { ip -n "$NS" -details -6 route show table main; }

v4_owned() {
    v4_details | grep -E "(^|[[:space:]])$1(/32)? dev $2 proto static( scope link)?" >/dev/null
}
v6_owned() {
    v6_details | grep -E "(^|[[:space:]])$1(/128)? dev $2 proto static( scope global)? metric 1024( pref medium)?" >/dev/null
}

wait_route4() {
    local prefix=$1 iface=$2 deadline=${3:-100}
    until v4_owned "$prefix" "$iface"; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "selected v4 $prefix on $iface never appeared"
        sleep 0.1
    done
}
wait_route6() {
    local prefix=$1 iface=$2 deadline=${3:-100}
    until v6_owned "$prefix" "$iface"; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "selected v6 $prefix on $iface never appeared"
        sleep 0.1
    done
}
wait_route_gone() {
    local prefix=$1 iface=$2 deadline=${3:-100}
    while v4_owned "$prefix" "$iface" || v6_owned "$prefix" "$iface"; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "selected $prefix on $iface was not drained"
        sleep 0.1
    done
}

iface_hash() {
    { v4_details; v6_details; } | grep " dev $1 " | sort | sha256sum | cut -d' ' -f1
}

dnsq() { ip netns exec "$NS" python3 "$FIXTURES/dnsq.py" "$@"; }
api() {
    ip netns exec "$NS" "$ROUTEPROBE" --socket "$SOCKET" --auth-file "$AUTH_FILE" call "$@"
}
marker_field() {
    python3 -c "import json,sys; print(json.load(open('$MARKER'))[sys.argv[1]])" "$1"
}

# --- D1/D2: both roles Ready, publications stable ----------------------------
note "D1: two roles reach Ready simultaneously"
start_core
wait_startup
ip netns exec "$NS" "$CORE" connect --socket "$SOCKET" --role primary >> "$ROOT/ready-toad.log" 2>&1
ip netns exec "$NS" "$CORE" connect --socket "$SOCKET" --role secondary >> "$ROOT/ready-toad.log" 2>&1
wait_role primary Ready
wait_role secondary Ready
pass "D1: primary and secondary are Ready at the same time"

note "D2: both publication files exist and generations are stable"
[[ -s "$PUB/primary.dev" && -s "$PUB/secondary.dev" ]] || die "D2: a publication file is missing"
GEN0_A=$(role_field primary generation)
GEN1_A=$(role_field secondary generation)
[[ -n "$GEN0_A" && "$GEN0_A" != "0" && -n "$GEN1_A" && "$GEN1_A" != "0" ]] || die "D2: a ToadGeneration is zero"
sleep 1
[[ "$GEN0_A" == "$(role_field primary generation)" ]] || die "D2: primary generation churned"
[[ "$GEN1_A" == "$(role_field secondary generation)" ]] || die "D2: secondary generation churned"
pass "D2: publications exist, generations stable ($GEN0_A/$GEN1_A)"

# --- managed authority and Leshy --------------------------------------------
ip netns exec "$NS" "$CORE" leshy-mode enable --leshy "$LESHY" \
    --socket "$SOCKET" --auth-file "$AUTH_FILE" --control-socket "$SOCKET" \
    > "$ROOT/enable.log" 2>&1 || die "leshy-mode enable failed: $(cat "$ROOT/enable.log")"
[[ -f "$MARKER" ]] || die "the schema2 marker is missing after enable"
start_leshy
sleep 0.7
ACTIVATION=$(marker_field activation_id)
GENERATION=$(marker_field mode_generation)
[[ -n "$ACTIVATION" && -n "$GENERATION" ]] || die "the marker carries no fence"

# --- D3/D4/D5: independent selected routes through both ----------------------
note "D3: primary.test selects routes only through $IF0"
dnsq primary.test 1 > "$ROOT/d3-a.out"
dnsq primary.test 28 > "$ROOT/d3-aaaa.out"
wait_route4 "$V4_0" "$IF0"
wait_route6 "$V6_0" "$IF0"
pass "D3: primary.test A/AAAA -> $IF0"

note "D4: secondary.test selects routes only through $IF1"
dnsq secondary.test 1 > "$ROOT/d4-a.out"
dnsq secondary.test 28 > "$ROOT/d4-aaaa.out"
wait_route4 "$V4_1" "$IF1"
wait_route6 "$V6_1" "$IF1"
pass "D4: secondary.test A/AAAA -> $IF1"

note "D5: both ownership sets coexist"
if ! { v4_owned "$V4_0" "$IF0" && v6_owned "$V6_0" "$IF0"; }; then
    die "D5: primary ownership missing"
fi
if ! { v4_owned "$V4_1" "$IF1" && v6_owned "$V6_1" "$IF1"; }; then
    die "D5: secondary ownership missing"
fi
pass "D5: primary and secondary selected routes coexist"

# --- D6: synthetic catch-all resolves to the bypass owner --------------------
note "D6: catch-all intent maps to the chosen default-route role"
api --method SetBypassMode --params '{"mode":"secondary"}' > "$ROOT/d6-set-bypass.out" \
    || die "D6: SetBypassMode(secondary) failed: $(cat "$ROOT/d6-set-bypass.out")"
dnsq catchall.test 1 > "$ROOT/d6.out"
wait_route4 "$V4_CATCH" "$IF1"
pass "D6: the generated bypass zone resolved to secondary ($IF1)"
api --method SetBypassMode --params '{"mode":"direct"}' > /dev/null \
    || die "D6: resetting the default route to direct failed"

# --- D7/D8: sibling independence on disconnect/recover -----------------------
note "D7: disconnecting primary leaves secondary ownership unchanged"
HASH_BEFORE=$(iface_hash "$IF1")
COUNT_BEFORE=$(role_field secondary selected_routes.registered)
ip netns exec "$NS" "$CORE" disconnect --socket "$SOCKET" --role primary >/dev/null
wait_role_not_ready primary
[[ "$HASH_BEFORE" == "$(iface_hash "$IF1")" ]] || die "D7: secondary kernel ownership churned"
[[ "$COUNT_BEFORE" == "$(role_field secondary selected_routes.registered)" ]] || die "D7: secondary registry churned"
ip netns exec "$NS" "$CORE" connect --socket "$SOCKET" --role primary >> "$ROOT/ready-toad.log" 2>&1
wait_role primary Ready
dnsq primary2.test 1 > /dev/null
dnsq primary2.test 28 > /dev/null
wait_route4 "$V4_0" "$IF0"
wait_route6 "$V6_0" "$IF0"
pass "D7: secondary ownership was untouched and primary recovered"

note "D8: disconnecting secondary leaves primary ownership unchanged"
HASH_BEFORE=$(iface_hash "$IF0")
COUNT_BEFORE=$(role_field primary selected_routes.registered)
ip netns exec "$NS" "$CORE" disconnect --socket "$SOCKET" --role secondary >/dev/null
wait_role_not_ready secondary
[[ "$HASH_BEFORE" == "$(iface_hash "$IF0")" ]] || die "D8: primary kernel ownership churned"
[[ "$COUNT_BEFORE" == "$(role_field primary selected_routes.registered)" ]] || die "D8: primary registry churned"
ip netns exec "$NS" "$CORE" connect --socket "$SOCKET" --role secondary >> "$ROOT/ready-toad.log" 2>&1
wait_role secondary Ready
dnsq secondary2.test 1 > /dev/null
dnsq secondary2.test 28 > /dev/null
wait_route4 "$V4_1" "$IF1"
wait_route6 "$V6_1" "$IF1"
pass "D8: primary ownership was untouched and secondary recovered"

# --- D9/D10: live edits stay role-local -------------------------------------
# AUD2B (2026-11-16 post-e7ec9c2 audit §3.5): the live policy commands are
# fail-closed core transactions. D9/D10 use the API only, never a harness-side
# Leshy restart: the running Leshy watches the generated config the core
# writes, and the fresh DNS queries prove the RUNNING router changed policy.
note "D9: a live routing-list edit for primary does not churn secondary"
HASH_BEFORE=$(iface_hash "$IF1")
# The probe name maps to 203.0.113.66 — an address no other row owns. It can
# only be routed on the PRIMARY interface if the RUNNING Leshy re-read the
# regenerated zone through the product reload seam; upstream forwarding would give
# the same answer with no route.
printf 'primary.test\nprimary2.test\nprimary3.test\nprobe-refresh.test\n' > "$ROOT/primary-list.txt"
ip netns exec "$NS" "$ROUTEPROBE" --socket "$SOCKET" --auth-file "$AUTH_FILE" \
    set-list --list primary --file "$ROOT/primary-list.txt" > /dev/null \
    || die "D9: SetRoutingList(primary) failed"
[[ "$HASH_BEFORE" == "$(iface_hash "$IF1")" ]] || die "D9: secondary ownership churned"
dnsq probe-refresh.test 1 > "$ROOT/d9.out" || true
grep -q 'rcode=0 answers=1' "$ROOT/d9.out" || die "D9: the fresh name did not resolve after the live edit (dns: $(tr '\n' ';' < "$ROOT/d9.out"))"
wait_route4 "203.0.113.66" "$IF0"
pass "D9: the running Leshy applied the live list edit (probe routed on $IF0) and secondary ownership survived"

note "D10: a per-role IPv6 toggle for primary does not alter secondary"
HASH_BEFORE=$(iface_hash "$IF1")
api --method SetRoleIPv6 --params '{"role":"primary","enabled":false}' > /dev/null \
    || die "D10: disabling IPv6 for primary failed"
sleep 1
# The disabled AAAA policy makes the running Leshy answer the primary AAAA
# name with NODATA; the sibling's AAAA ownership is untouched.
dnsq primary3.test 28 > "$ROOT/d10-aaaa-off.out" || true
grep -q 'rcode=0 answers=0' "$ROOT/d10-aaaa-off.out" || die "D10: the running Leshy still answers AAAA for the disabled zone (dns: $(tr '\n' ';' < "$ROOT/d10-aaaa-off.out"))"
[[ "$HASH_BEFORE" == "$(iface_hash "$IF1")" ]] || die "D10: secondary ownership churned"
v6_owned "$V6_1" "$IF1" || die "D10: the sibling AAAA route disappeared"
api --method SetRoleIPv6 --params '{"role":"primary","enabled":true}' > /dev/null \
    || die "D10: restoring IPv6 for primary failed"
# The same primary AAAA prefix must come back through the running Leshy with
# no manual Leshy restart and no role retry.
dnsq primary3.test 28 > "$ROOT/d10-aaaa-on.out" || true
wait_route6 "$V6_0" "$IF0"
grep -q 'rcode=0 answers=1' "$ROOT/d10-aaaa-on.out" || die "D10: the running Leshy did not restore the AAAA answer (dns: $(tr '\n' ';' < "$ROOT/d10-aaaa-on.out"))"
pass "D10: the IPv6 toggle stayed role-local and the same AAAA prefix came back live"

# --- D11/D12/D13: profile composition and latest intent ---------------------
note "D11: both -> primary-only removes only secondary-owned resources"
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" primary-only > /dev/null \
    || die "D11: profile switch failed"
wait_role_not_ready secondary
wait_route_gone "$V4_1" "$IF1"
wait_route_gone "$V6_1" "$IF1"
v4_owned "$V4_0" "$IF0" || die "D11: primary ownership disappeared"
[[ "$(role_field secondary desired_enabled)" == "False" ]] || die "D11: secondary stayed desired"
pass "D11: only secondary-owned resources were removed"

note "D12: primary-only -> both restores secondary and its routes through the real DNS chain"
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" both > /dev/null \
    || die "D12: profile switch back failed"
wait_role secondary Ready
# AUD3 §4.4: the SAME domain queried in D4 must come back through the full
# DNS -> Leshy -> core chain after the leave/rejoin. Using the same prefix is
# mandatory: a fresh IP can miss the stale registry key and hide the defect.
ENSURES_BEFORE=$(role_field secondary selected_routes.ensures)
dnsq secondary.test 1 > "$ROOT/d12-a.out"
dnsq secondary.test 28 > "$ROOT/d12-aaaa.out"
ENSURES_AFTER=$(role_field secondary selected_routes.ensures)
[[ "$ENSURES_AFTER" -gt "$ENSURES_BEFORE" ]] || die "D12: the rejoined role produced no managed Ensure for the same domain (before=$ENSURES_BEFORE after=$ENSURES_AFTER)"
wait_route4 "$V4_1" "$IF1"
wait_route6 "$V6_1" "$IF1"
grep -q 'rcode=0 answers=1' "$ROOT/d12-a.out" || die "D12: Leshy did not route the same A name after the rejoin (dns: $(tr '\n' ';' < "$ROOT/d12-a.out"))"
grep -q 'rcode=0 answers=1' "$ROOT/d12-aaaa.out" || die "D12: Leshy did not route the same AAAA name after the rejoin (dns: $(tr '\n' ';' < "$ROOT/d12-aaaa.out"))"
pass "D12: the same secondary domain re-ensured and re-owned its routes with no Leshy restart and no routeprobe fallback"

note "D13: rapid both -> primary-only -> both keeps the latest intent"
GENERATION_BEFORE=$(role_field secondary generation)
PID_BEFORE=$(role_field secondary pid)
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" primary-only > /dev/null
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" both > /dev/null
# The rapid pair removes and recreates the secondary process. The exposed
# Toad generation and child PID identify that replacement; operation is the
# role action counter and may stay unchanged across a profile switch.
deadline=120
until [[ "$(role_field secondary generation)" != "$GENERATION_BEFORE" &&
         "$(role_field secondary pid)" != "$PID_BEFORE" &&
         "$(role_field secondary state)" == "Ready" &&
         "$(role_field secondary pid)" != "0" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "D13: secondary did not converge to a stable Ready generation"
    sleep 0.5
done
STABLE_GENERATION=$(role_field secondary generation)
STABLE_PID=$(role_field secondary pid)
sleep 1
[[ "$STABLE_GENERATION" == "$(role_field secondary generation)" && "$STABLE_PID" == "$(role_field secondary pid)" ]] || die "D13: secondary generation kept churning"
# AUD3 §4.4: the rapid leave/rejoin repeats the same-prefix DNS proof for the
# DEPARTED role — its registry was retired, so the SAME domain must re-ensure
# through the managed chain with no Leshy restart, no manual RetryRole and no
# routeprobe Ensure. The role that never left keeps its verified key: its
# answer comes from the registry fast path, which is correct behavior.
ENSURES_SECONDARY_BEFORE=$(role_field secondary selected_routes.ensures)
dnsq primary.test 1 > "$ROOT/d13-primary.out"
dnsq secondary.test 1 > "$ROOT/d13-secondary.out"
dnsq primary.test 28 > "$ROOT/d13-primary-aaaa.out"
dnsq secondary.test 28 > "$ROOT/d13-secondary-aaaa.out"
ENSURES_SECONDARY_AFTER=$(role_field secondary selected_routes.ensures)
[[ "$ENSURES_SECONDARY_AFTER" -gt "$ENSURES_SECONDARY_BEFORE" ]] || die "D13: the rapid rejoin produced no managed Ensure for the departed role (before=$ENSURES_SECONDARY_BEFORE after=$ENSURES_SECONDARY_AFTER)"
wait_route4 "$V4_0" "$IF0"
wait_route6 "$V6_0" "$IF0"
wait_route4 "$V4_1" "$IF1"
wait_route6 "$V6_1" "$IF1"
grep -q 'rcode=0 answers=1' "$ROOT/d13-primary.out" || die "D13: Leshy did not route the same primary name after the rapid switch (dns: $(tr '\n' ';' < "$ROOT/d13-primary.out"))"
grep -q 'rcode=0 answers=1' "$ROOT/d13-secondary.out" || die "D13: Leshy did not route the same secondary name after the rapid switch (dns: $(tr '\n' ';' < "$ROOT/d13-secondary.out"))"
[[ "$(top_field active_profile)" == "both" ]] || die "D13: the active profile is not the newest intent"
pass "D13: both roles re-ensured the same domains through the managed chain after the rapid switch"

# --- D14/D15: per-profile default and atomic handover ------------------------
note "D14: one profile switch applies a different default without a direct gap"
api --method SetBypassMode --params '{"mode":"secondary"}' > /dev/null \
    || die "D14: SetBypassMode(secondary) failed"
dnsq catchall.test 1 > "$ROOT/d14-before.out"
wait_route4 "$V4_CATCH" "$IF1"
api --method SetProfileDefault --params '{"profile":"primary-only","mode":"primary"}' > /dev/null \
    || die "D14: configuring primary-only's inactive default failed"
ip netns exec "$NS" "$CORE" watch --socket "$SOCKET" --json > "$ROOT/d14-watch.jsonl" 2>&1 &
WATCH_PID=$!
deadline=100
until grep -q '"bypass_mode":"secondary"' "$ROOT/d14-watch.jsonl" 2>/dev/null; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "D14: the revisioned watcher did not observe the source default"
    sleep 0.05
done
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" primary-only > "$ROOT/d14.out" 2>&1 \
    || die "D14: the atomic switch to primary-only failed: $(cat "$ROOT/d14.out")"
wait_role primary Ready
wait_role_not_ready secondary
[[ "$(top_field active_profile)" == "primary-only" ]] || die "D14: the target profile was not committed"
[[ "$(top_field bypass_mode)" == "primary" ]] || die "D14: the target profile's primary default was not committed"
PRIMARY_ENSURES_BEFORE=$(role_field primary selected_routes.ensures)
dnsq catchall.test 1 > "$ROOT/d14-after.out"
PRIMARY_ENSURES_AFTER=$(role_field primary selected_routes.ensures)
[[ "$PRIMARY_ENSURES_AFTER" -gt "$PRIMARY_ENSURES_BEFORE" ]] || die "D14: the same catch-all intent was not ensured by primary"
wait_route4 "$V4_CATCH" "$IF0"
wait_route_gone "$V4_CATCH" "$IF1"
kill "$WATCH_PID" 2>/dev/null || true
wait "$WATCH_PID" 2>/dev/null || true
WATCH_PID=""
if grep -q '"bypass_mode":"direct"' "$ROOT/d14-watch.jsonl"; then
    die "D14: a revision exposed direct while the default owner was changing"
fi
pass "D14: one profile switch moved the same default intent from secondary to primary without a direct snapshot"

note "D15: returning to both restores its stored secondary default"
ip netns exec "$NS" "$CORE" profiles use --socket "$SOCKET" both > /dev/null \
    || die "D15: returning to both failed"
wait_role secondary Ready
[[ "$(top_field active_profile)" == "both" ]] || die "D15: the both profile was not restored"
[[ "$(top_field bypass_mode)" == "secondary" ]] || die "D15: the stored secondary default was not restored"
dnsq catchall.test 1 > "$ROOT/d15.out"
wait_route4 "$V4_CATCH" "$IF1"
wait_route_gone "$V4_CATCH" "$IF0"
pass "D15: the source profile recovered its own persisted default"

# --- D16a/D16b: graceful stop vs transient restart (AUD4 §5.2) ---------------
# AUD4 (2026-11-16 post-e7ec9c2 audit §5): the two shutdown semantics are
# distinct product rows. D16a proves a graceful stop (no restart marker)
# releases the network and that a plain start is self-healing through demand.
# D16b proves a transient restart (marker present at the shutdown decision)
# keeps the fail-closed parks, restores the checkpoints automatically and
# converges without a manual retry.

demand_stage_ownership() {
    dnsq primary.test 1 > /dev/null
    dnsq primary.test 28 > /dev/null
    dnsq secondary.test 1 > /dev/null
    dnsq secondary.test 28 > /dev/null
    # Keep one real synthetic catch-all row active alongside ordinary role
    # rows so graceful and transient teardown exercise bypass ownership too.
    dnsq catchall.test 1 > /dev/null
    wait_route4 "$V4_0" "$IF0"
    wait_route6 "$V6_0" "$IF0"
    wait_route4 "$V4_1" "$IF1"
    wait_route6 "$V6_1" "$IF1"
    wait_route4 "$V4_CATCH" "$IF1"
}

note "D16a: a graceful stop (no restart marker) releases the network; start self-heals through demand"
demand_stage_ownership
[[ -s "$PUB/primary.dev" && -s "$PUB/secondary.dev" ]] || die "D16a: the publication files were not live before the stop"
[[ ! -e "$ROOT/core-restart.pending" ]] || die "D16a: a stale restart marker would turn the graceful stop into a transient one"
kill "$CORE_PID" 2>/dev/null || true
wait "$CORE_PID" 2>/dev/null || true
CORE_PID=""
# ReleaseProduct retired the selected ownership (admission frozen, registry
# emptied and empty checkpoints durably removed) and removed the selected rows
# from the kernel. The FileBridge publication files are
# content-neutral once the interface is gone: the withdrawn publication
# identity is the snapshot's published=false with the surviving zone, which
# is what the restarted core republishes below.
! v4_owned "$V4_0" "$IF0" || die "D16a: the primary selected row survived the graceful release"
! v4_owned "$V4_1" "$IF1" || die "D16a: the secondary selected row survived the graceful release"
! v6_owned "$V6_0" "$IF0" || die "D16a: the primary AAAA row survived the graceful release"
! v6_owned "$V6_1" "$IF1" || die "D16a: the secondary AAAA row survived the graceful release"
! v4_owned "$V4_CATCH" "$IF1" || die "D16a: the synthetic bypass row survived the graceful release"
for role in primary secondary; do
    python3 - "$STATE/$role/selected-routes.json" <<'PYD16A' || die "D16a: $role checkpoint kept ownership after the graceful release"
import json, sys
try:
    handle = open(sys.argv[1])
except FileNotFoundError:
    sys.exit(0)
with handle:
    checkpoint = json.load(handle)
entries = checkpoint.get("entries", [])
parked = [entry for entry in entries if entry.get("park")]
if entries or parked:
    sys.exit("checkpoint kept ownership after the graceful release")
PYD16A
done
# The fresh core restores the desired profile and the roles come back Ready
# through the ordinary desired-state path; demand re-creates the ownership.
start_core
wait_startup 60
wait_role primary Ready 120
wait_role secondary Ready 120
[[ "$(top_field active_profile)" == "both" ]] || die "D16a: the active profile was not restored"
[[ "$(role_field primary publication.published)" == "True" && "$(role_field secondary publication.published)" == "True" ]] || die "D16a: a publication did not return"
demand_stage_ownership
pass "D16a: the graceful stop released everything and demand re-created both ownership sets"

note "D16b: a transient restart (marker present) restores parks and checkpoints automatically"
demand_stage_ownership
RESTORED_BEFORE_A=$(role_field primary selected_routes.restores)
RESTORED_BEFORE_B=$(role_field secondary selected_routes.restores)
# The restart orchestration touches the marker before "systemctl restart":
# while it exists at the shutdown decision the stop is transient.
: > "$ROOT/core-restart.pending"
kill -TERM "$CORE_PID" 2>/dev/null || true
for _ in $(seq 1 100); do
    kill -0 "$CORE_PID" 2>/dev/null || break
    sleep 0.2
done
if kill -0 "$CORE_PID" 2>/dev/null; then
    note "D16b evidence: the core ignored SIGTERM for 20s; dumping state before failing"
    ls -la "$PUB" || true
    tail -20 "$ROOT/core.log" || true
    die "D16b: the core did not exit on SIGTERM"
fi
wait "$CORE_PID" 2>/dev/null || true
CORE_PID=""
note "D16b evidence: core exited; pub dir:"
ls -la "$PUB" || true
note "D16b evidence: core.log tail:"
tail -25 "$ROOT/core.log" || true
# ShutdownProduct parked the owned rows and withdrew the publications; the
# fail-closed park state must be in the durable checkpoints.
[[ ! -e "$PUB/primary.dev" && ! -e "$PUB/secondary.dev" ]] || die "D16b: a publication survived the transient stop"
PARKS_STAGED=0
for role in primary secondary; do
    python3 - "$STATE/$role/selected-routes.json" <<'PYD16B' || die "D16b: $role checkpoint does not carry the fail-closed park state"
import json, sys
with open(sys.argv[1]) as handle:
    checkpoint = json.load(handle)
parked = [entry for entry in checkpoint.get("entries", []) if entry.get("park")]
sys.exit(0 if parked else "no parked ownership in the checkpoint")
PYD16B
    PARKS_STAGED=$((PARKS_STAGED + 1))
done
[[ "$PARKS_STAGED" == "2" ]] || die "D16b: the fail-closed parks were not staged"
# The packaged restart orchestration removes the marker in ExecStopPost;
# the harness mirrors that exact point before starting the replacement.
rm -f "$ROOT/core-restart.pending"
start_core
wait_startup 60
# No manual retry: the startup restore must converge both desired roles.
wait_role primary Ready 120
wait_role secondary Ready 120
RESTORED_AFTER_A=$(role_field primary selected_routes.restores)
RESTORED_AFTER_B=$(role_field secondary selected_routes.restores)
# `restores` is an in-memory SelectedRouteManager counter, so the replacement
# core starts a fresh counter block. Comparing it with the previous process's
# value is not a restart invariant. Require startup Restore to have run in the
# new process; the checkpoint park, active-route readback and park-retirement
# assertions below prove that this restore completed successfully.
note "D16b restore calls (per-process counter): primary $RESTORED_BEFORE_A -> $RESTORED_AFTER_A; secondary $RESTORED_BEFORE_B -> $RESTORED_AFTER_B"
[[ "$RESTORED_AFTER_A" -gt 0 ]] || die "D16b: primary startup Restore did not run (new-process counter=$RESTORED_AFTER_A)"
[[ "$RESTORED_AFTER_B" -gt 0 ]] || die "D16b: secondary startup Restore did not run (new-process counter=$RESTORED_AFTER_B)"
wait_route4 "$V4_CATCH" "$IF1" || die "D16b: the synthetic bypass row was not restored from the checkpoint"
# The parks retire only after the exact restored ownership is observed.
deadline=120
until [[ "$(role_field primary selected_routes.park_active)" == "0" &&
         "$(role_field secondary selected_routes.park_active)" == "0" &&
         "$(role_field primary selected_routes.park_pending)" == "0" &&
         "$(role_field secondary selected_routes.park_pending)" == "0" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "D16b: the restored parks never retired against the exact ownership"
    sleep 0.5
done
[[ "$(role_field primary publication.published)" == "True" && "$(role_field secondary publication.published)" == "True" ]] || die "D16b: a publication did not become live"
# The same-domain DNS route remains/reconverges through the managed chain.
dnsq primary.test 1 > "$ROOT/d16b-primary.out"
dnsq secondary.test 1 > "$ROOT/d16b-secondary.out"
wait_route4 "$V4_0" "$IF0"
wait_route4 "$V4_1" "$IF1"
grep -q 'rcode=0 answers=1' "$ROOT/d16b-primary.out" || die "D16b: the same primary domain did not route after the transient restart (dns: $(tr '\n' ';' < "$ROOT/d16b-primary.out"))"
grep -q 'rcode=0 answers=1' "$ROOT/d16b-secondary.out" || die "D16b: the same secondary domain did not route after the transient restart (dns: $(tr '\n' ';' < "$ROOT/d16b-secondary.out"))"
pass "D16b: the transient restart restored checkpoints, retired the parks and reconverged without a manual retry"

# --- D17: deterministic same-prefix conflict --------------------------------
note "D17: the same selected prefix claimed by two roles conflicts deterministically"
CONFLICT_IP="203.0.113.77"
CONFLICT_PREFIX="$CONFLICT_IP/32"
ip netns exec "$NS" "$ROUTEPROBE" --socket "$SOCKET" --auth-file "$AUTH_FILE" \
    ensure --zone primary --prefix "$CONFLICT_PREFIX" --activation "$ACTIVATION" --generation "$GENERATION" \
    > "$ROOT/d17-first.out" 2>&1 || die "D17: the first owner could not claim the prefix: $(cat "$ROOT/d17-first.out")"
deadline=50
until v4_owned "$CONFLICT_IP" "$IF0"; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "D17: the first owner's route never appeared (response: $(cat "$ROOT/d17-first.out"); registered=$(role_field primary selected_routes.registered); routes=$(v4_details | tr '\n' '|'))"
    sleep 0.1
done
BEFORE=$(v4_details | grep -E "$CONFLICT_IP" || true)
set +e
ip netns exec "$NS" "$ROUTEPROBE" --socket "$SOCKET" --auth-file "$AUTH_FILE" \
    ensure --zone secondary --prefix "$CONFLICT_PREFIX" --activation "$ACTIVATION" --generation "$GENERATION" \
    > "$ROOT/d17.out" 2>&1
set -e
grep -q '"state":"conflict"' "$ROOT/d17.out" || die "D17: the second owner did not report a conflict: $(cat "$ROOT/d17.out")"
[[ "$BEFORE" == "$(v4_details | grep -E "$CONFLICT_IP" || true)" ]] || die "D17: the first owner's route was mutated"
ip netns exec "$NS" "$ROUTEPROBE" --socket "$SOCKET" --auth-file "$AUTH_FILE" \
    flush --zone primary --activation "$ACTIVATION" --generation "$GENERATION" > /dev/null
pass "D17: the conflict was refused without mutating the first owner"

# --- D18: DisconnectAll drains both roles and all selected records ----------
note "D18: DisconnectAll drains ordinary and synthetic bypass selected records"
[[ "$(top_field bypass_mode)" == "secondary" ]] || die "D18: expected secondary to own the configured default before all-off"
BYPASS_PREFERENCE_BEFORE="$(cat "$BYPASS_CONFIG")"
[[ "$BYPASS_PREFERENCE_BEFORE" == "secondary" ]] || die "D18: durable bypass preference is not secondary"
dnsq catchall.test 1 > "$ROOT/d18-catchall-before.out"
wait_route4 "$V4_CATCH" "$IF1"
pass "D18: synthetic bypass prefix is selected through secondary before all-off"
ip netns exec "$NS" "$CORE" disconnect-all --socket "$SOCKET" > /dev/null
wait_role_not_ready primary
wait_role_not_ready secondary
for role in primary secondary; do
    [[ "$(role_field "$role" selected_routes.registered)" == "0" ]] || die "D18: $role registry did not drain"
done
! v4_owned "$V4_0" "$IF0" || die "D18: primary v4 route survived"
! v4_owned "$V4_1" "$IF1" || die "D18: secondary v4 route survived"
! v4_owned "$V4_CATCH" "$IF1" || die "D18: the synthetic bypass route survived"
[[ "$(top_field bypass_mode)" == "direct" ]] || die "D18: effective bypass did not become direct"
[[ "$(cat "$BYPASS_CONFIG")" == "$BYPASS_PREFERENCE_BEFORE" ]] || die "D18: DisconnectAll changed the durable bypass preference"
dnsq catchall.test 1 > "$ROOT/d18-catchall-direct.out" || die "D18: direct catch-all DNS resolution failed"
grep -q 'rcode=0 answers=1' "$ROOT/d18-catchall-direct.out" || die "D18: direct catch-all DNS response was not successful"
! v4_owned "$V4_CATCH" "$IF1" || die "D18: direct catch-all query recreated the synthetic tunnel route"
pass "D18: all owned records drained, effective owner is direct, and configured preference stayed secondary"

# AUD3 §4.6: the run must not have touched the installed /etc/kikimora/leshy
# tree in any way.
note "installed /etc/kikimora/leshy tree integrity"
ETC_DIGEST_AFTER="$(find "$ETC_LESHY_TREE" -type f -print0 2>/dev/null | sort -z | xargs -0 sha256sum 2>/dev/null | sha256sum | cut -d' ' -f1)"
note "/etc/kikimora/leshy tree digest after: $ETC_DIGEST_AFTER"
[[ "$ETC_DIGEST_AFTER" == "$ETC_DIGEST_BEFORE" ]] || die "the installed /etc/kikimora/leshy tree changed during the run"

note "MANAGED DUAL-PROFILE ACCEPTANCE (PROD4): PASS"
