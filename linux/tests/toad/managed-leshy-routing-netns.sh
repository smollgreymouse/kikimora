#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# managed-leshy-routing-netns.sh — the versioned managed selected-route
# success E2E (08D1 managed-selected-routes-completion §20, remediation
# R7 §9.6, roadmap G2). The real kikimora-core supervises the real
# ready-toad fixture, the real pinned Leshy drives the managed backend and
# the shared DNS fixtures create the exact selected identities inside a
# disposable namespace.
#
# Suites:
#   --suite hosted  the non-crash/non-ifindex-replacement rows that fit
#                   hosted Linux privileges (CI, R7 §9.6): rows 1-11, 14,
#                   15, 17, 18 of §20.3.
#   --suite full    every §20.3 row in order, including the tagged recovery
#                   trigger (12), the withdraw-selected barrier ifindex
#                   replacement (13) and the restart checkpoint row (16).
#                   This is the Ubuntu VM Phase G gate.
#
# Usage (root):
#   sudo bash linux/tests/toad/managed-leshy-routing-netns.sh \
#       --core /abs/kikimora-core \
#       --ready-toad /abs/ready-toad \
#       --leshy /abs/leshy \
#       --routeprobe /abs/routeprobe \
#       [--core-failpoints /abs/kikimora-core-tagged] \
#       [--suite hosted|full]
set -Eeuo pipefail

if [[ "$(id -u)" -ne 0 ]]; then
    echo "must run as root: sudo $0" >&2
    exit 1
fi
if [[ "${KK_MANAGED_ROUTING_PRIVATE_MOUNT_NS:-}" != "1" ]]; then
    exec unshare --mount --propagation private \
        env KK_MANAGED_ROUTING_PRIVATE_MOUNT_NS=1 bash "$(readlink -f "${BASH_SOURCE[0]}")" "$@"
fi

CORE=""
CORE_FAILPOINTS=""
READY_TOAD=""
LESHY=""
ROUTEPROE=""
SUITE="hosted"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --core) CORE="$2"; shift 2 ;;
        --core-failpoints) CORE_FAILPOINTS="$2"; shift 2 ;;
        --ready-toad) READY_TOAD="$2"; shift 2 ;;
        --leshy) LESHY="$2"; shift 2 ;;
        --routeprobe) ROUTEPROE="$2"; shift 2 ;;
        --suite) SUITE="$2"; shift 2 ;;
        *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
done

[[ "$SUITE" == "hosted" || "$SUITE" == "full" ]] || { echo "--suite must be hosted|full" >&2; exit 2; }
if [[ "$SUITE" == "full" && -z "$CORE_FAILPOINTS" ]]; then
    echo "--suite full requires --core-failpoints (the tagged core)" >&2
    exit 2
fi
for bin in "$CORE" "$READY_TOAD" "$LESHY" "$ROUTEPROE"; do
    [[ -n "$bin" ]] || { echo "missing --core/--ready-toad/--leshy/--routeprobe" >&2; exit 2; }
    [[ "$bin" = /* && -x "$bin" ]] || { echo "binary must be an absolute executable path: $bin" >&2; exit 2; }
done
if [[ -n "$CORE_FAILPOINTS" ]]; then
    [[ "$CORE_FAILPOINTS" = /* && -x "$CORE_FAILPOINTS" ]] || { echo "binary must be an absolute executable path: $CORE_FAILPOINTS" >&2; exit 2; }
fi
if [[ "$SUITE" == "full" ]]; then
    # The tagged core must own the live state directory throughout the recovery
    # barriers. Keep its barrier hook disarmed until rows 12-13 explicitly arm it.
    CORE="$CORE_FAILPOINTS"
fi

NS="kk-leshy-routing-$$"
ROOT="/run/kk-managed-routing"
DIAGNOSTICS="/dev/shm/kikimora-r8a-current-diagnostics"
ISOLATED_LESY_DIR="$ROOT/system-leshy"
ISOLATED_RUNTIME_DIR="$ROOT/system-runtime"
PRODUCT_RUNTIME_DIR="/run/kikimora"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FIXTURES="$SCRIPT_DIR/fixtures"
SOCKET="$ROOT/core.sock"
STATE="$ROOT/state"
PUB="$ROOT/leshy-vpn"
MANAGED_IF="kkmanaged0"
UNDERLAY_IF="kkunderlay0"
ZONE_DOMAIN="example.com"
SELECTED_V4="203.0.113.10"
SELECTED_V6="2001:db8:dead::10"

CORE_PID=""
LESHY_PID=""
STUB_PID=""
CORE_SERVICE_WAS_ACTIVE=0
LESHY_SERVICE_WAS_ACTIVE=0
DNS_SERVICE_WAS_ACTIVE=0
PRODUCT_KIKIMORA_DIR_CREATED=0
PRODUCT_LESYH_DIR_CREATED=0
PRODUCT_LESYH_MOUNTED=0
PRODUCT_RUNTIME_DIR_CREATED=0
PRODUCT_RUNTIME_MOUNTED=0

note() { echo "== $*"; }
pass() { echo "PASS: $*"; }
die() {
    echo "FAIL: $*" >&2
    exit 1
}

# print_diagnostics emits the §20.4 failure evidence before the trap cleanup.
print_diagnostics() {
    echo "--- failure diagnostics (§20.4) ---"
    ip -n "$NS" -details -4 route show table main 2>/dev/null || true
    ip -n "$NS" -details -6 route show table main 2>/dev/null || true
    cat "$STATE/primary/selected-routes.json" 2>/dev/null || true
    cat "$ROOT/config/leshy-managed.json" 2>/dev/null || true
    echo "--- generated Leshy configuration ---"
    if [[ -n "${LESHY_CONFIG:-}" && -f "$LESHY_CONFIG" ]]; then
        sed -n '1,240p' "$LESHY_CONFIG" 2>/dev/null || true
    else
        echo "generated Leshy configuration is unavailable"
    fi
    echo "--- fixture routing list ---"
    cat /etc/kikimora/leshy/domains/primary.txt 2>/dev/null || true
    "$CORE" status --socket "$SOCKET" --json 2>/dev/null || true
    echo "--- core.log ---"; tail -50 "$ROOT/core.log" 2>/dev/null || true
    echo "--- leshy.log ---"; tail -50 "$ROOT/leshy.log" 2>/dev/null || true
    echo "--- ready-toad.log ---"; tail -50 "$ROOT/ready-toad.log" 2>/dev/null || true
}

cleanup() {
    local cleanup_failed=0
    if [[ -n "${CORE_PID:-}" ]]; then kill "$CORE_PID" 2>/dev/null || true; fi
    if [[ -n "${LESHY_PID:-}" ]]; then kill "$LESHY_PID" 2>/dev/null || true; fi
    if [[ -n "${STUB_PID:-}" ]]; then kill "$STUB_PID" 2>/dev/null || true; fi
    if [[ -n "${CORE_PID:-}" ]]; then wait "$CORE_PID" 2>/dev/null || true; fi
    if [[ -n "${LESHY_PID:-}" ]]; then wait "$LESHY_PID" 2>/dev/null || true; fi
    if [[ -n "${STUB_PID:-}" ]]; then wait "$STUB_PID" 2>/dev/null || true; fi
    ip netns del "$NS" >/dev/null 2>&1 || true
    if [[ "$PRODUCT_RUNTIME_MOUNTED" -eq 1 ]]; then
        umount "$PRODUCT_RUNTIME_DIR" || cleanup_failed=1
    fi
    if [[ "$PRODUCT_RUNTIME_DIR_CREATED" -eq 1 ]]; then
        rmdir "$PRODUCT_RUNTIME_DIR" || cleanup_failed=1
    fi
    if [[ "$PRODUCT_LESYH_MOUNTED" -eq 1 ]]; then
        umount /etc/kikimora/leshy || cleanup_failed=1
    fi
    if [[ "$PRODUCT_LESYH_DIR_CREATED" -eq 1 ]]; then
        rmdir /etc/kikimora/leshy || cleanup_failed=1
    fi
    if [[ "$PRODUCT_KIKIMORA_DIR_CREATED" -eq 1 ]]; then
        rmdir /etc/kikimora || cleanup_failed=1
    fi
    if [[ "$CORE_SERVICE_WAS_ACTIVE" -eq 1 ]]; then
        systemctl is-active --quiet kikimora-core.service || cleanup_failed=1
    fi
    if [[ "$LESHY_SERVICE_WAS_ACTIVE" -eq 1 ]]; then
        systemctl is-active --quiet leshy.service || cleanup_failed=1
    fi
    if [[ "$DNS_SERVICE_WAS_ACTIVE" -eq 1 ]]; then
        systemctl is-active --quiet kikimora-leshy-dns.service || cleanup_failed=1
    fi
    if [[ "$cleanup_failed" -ne 0 ]]; then
        echo "FAIL: fixture cleanup or installed service-state verification failed" >&2
    fi
    return "$cleanup_failed"
}
on_exit() {
    local rc=$?
    if [[ $rc -ne 0 ]]; then print_diagnostics; fi
    cleanup || rc=1
    exit "$rc"
}
trap on_exit EXIT

# Capture installed service activity for a post-test invariant. The fixture
# uses private configuration and runtime mounts and never stops or reloads
# these services.
if systemctl is-active --quiet kikimora-core.service; then
    CORE_SERVICE_WAS_ACTIVE=1
fi
if systemctl is-active --quiet leshy.service; then
    LESHY_SERVICE_WAS_ACTIVE=1
fi
if systemctl is-active --quiet kikimora-leshy-dns.service; then
    DNS_SERVICE_WAS_ACTIVE=1
fi

# Kill only fixture-owned leftovers under this harness's private runtime root,
# then remove stale harness namespaces. The private mount namespace below
# prevents fixture configuration or lock files from replacing/contending with
# installed product state.
pkill -f "$ROOT" 2>/dev/null || true
for stale_ns in $(ip netns list 2>/dev/null | awk '{print $1}' | grep '^kk-leshy-routing-' || true); do
    ip netns del "$stale_ns" >/dev/null 2>&1 || true
done
sleep 1

# status_field extracts one JSON field from the core status snapshot.
status_field() {
    "$CORE" status --socket "$SOCKET" --json 2>/dev/null | python3 -c "
import json, sys
snap = json.load(sys.stdin)
role = next((r for r in snap.get('roles', []) if r.get('id') == 'primary'), {})
path = '$1'.split('.')
# Role fields win; top-level snapshot fields (managed_mode, mode_transition,
# startup_ready, ...) are the fallback.
value = role if role else snap
for part in path:
    if not isinstance(value, dict):
        value = {}
        break
    value = value.get(part, '')
if value == '' and '$1'.split('.')[0] not in role:
    value = snap
    for part in path:
        if not isinstance(value, dict):
            value = {}
            break
        value = value.get(part, '')
print(value if value is not None else '')
"
}

# capture_selected_route_diagnostics freezes a read-only snapshot of the live
# tagged-core registry plus the checkpoint, product status and exact v6 row at
# the two row-12/13 boundaries under investigation.
capture_selected_route_diagnostics() {
    local label="$1"
    case "$label" in
        row12-unfreeze-selected|row13-before-kill) ;;
        *) die "unsupported selected-route diagnostic label: $label" ;;
    esac
    mkdir -p "$DIAGNOSTICS"
    python3 - "$SOCKET" "$label" "$DIAGNOSTICS" <<'PY'
import json
import socket
import struct
import sys

socket_path, label, diagnostics_dir = sys.argv[1:]
request = {
    "version": 1,
    "id": "capture-" + label,
    "method": "TestCaptureSelectedRouteSnapshot",
    "role": "primary",
    "profile": label,
}
payload = json.dumps(request).encode()
client = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
client.settimeout(10)
client.connect(socket_path)
client.sendall(struct.pack("!I", len(payload)) + payload)

def receive_exact(size):
    data = bytearray()
    while len(data) < size:
        part = client.recv(size - len(data))
        if not part:
            raise SystemExit("control socket closed during selected-route diagnostic")
        data.extend(part)
    return bytes(data)

length = struct.unpack("!I", receive_exact(4))[0]
if length <= 0 or length > 1024 * 1024:
    raise SystemExit(f"invalid control response size: {length}")
response = json.loads(receive_exact(length))
if not response.get("ok"):
    raise SystemExit(response.get("error") or "selected-route diagnostic request failed")
with open(f"{diagnostics_dir}/{label}-control-response.json", "w", encoding="utf-8") as handle:
    json.dump(response, handle, indent=2)
client.close()
PY
    "$CORE" status --socket "$SOCKET" --json > "$DIAGNOSTICS/$label-product.json"
    cp "$STATE/primary/selected-routes.json" "$DIAGNOSTICS/$label-checkpoint.json"
    ip -n "$NS" -details -6 route show table main "$SELECTED_V6/128" \
        > "$DIAGNOSTICS/$label-kernel-route.txt"
    note "selected-route diagnostics captured at $label"
}

# v4_details/v6_details print the exact main-table selected lines.
v4_details() { ip -n "$NS" -details -4 route show table main; }
v6_details() { ip -n "$NS" -details -6 route show table main; }

# selected_v4_present requires the exact owned /32 identity (row 5).
# `ip -details` prefixes lines with the scope class ("unicast ") and omits
# the default "metric 0" from the read-back.
selected_v4_present() {
    v4_details | grep -E "${SELECTED_V4}(/32)? dev ${MANAGED_IF} proto static scope link( metric 0)?\b" >/dev/null
}
selected_v4_checkpoint_owned_ifindex() {
    python3 - "$STATE/primary/selected-routes.json" "${SELECTED_V4}/32" <<'PY'
import json, sys

with open(sys.argv[1]) as handle:
    checkpoint = json.load(handle)
matches = [entry for entry in checkpoint.get("entries", []) if entry.get("prefix") == sys.argv[2]]
if len(matches) != 1:
    raise SystemExit(f"expected one checkpoint entry for {sys.argv[2]}, got {len(matches)}")
owned = matches[0].get("owned")
if not isinstance(owned, dict) or not isinstance(owned.get("ifindex"), int):
    raise SystemExit(f"checkpoint entry for {sys.argv[2]} has no owned ifindex")
print(owned["ifindex"])
PY
}
park_v4_present() {
    ip -n "$NS" -details -4 route show table main \
        | grep -E "unreachable.*${SELECTED_V4}(/32)?.*metric 42760\\b" >/dev/null
}
park_v6_present() {
    ip -n "$NS" -details -6 route show table main \
        | grep -E "unreachable.*${SELECTED_V6}(/128)?.*metric 42760\\b" >/dev/null
}
wait_for_barrier() {
    local step="$1"
    local waiting="$ROOT/barrier/primary.${step}.waiting"
    local deadline=100
    until [[ -e "$waiting" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "row 12/13: recovery did not stop at $step"
        sleep 0.1
    done
}
release_barrier() {
    local step="$1"
    local waiting="$ROOT/barrier/primary.${step}.waiting"
    touch "$ROOT/barrier/primary.${step}.continue"
    local deadline=50
    until [[ ! -e "$waiting" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "row 12/13: $step barrier did not release"
        sleep 0.1
    done
}
selected_v6_present() {
    # The v6 read-back prints the inferred "scope global" and "pref medium".
    v6_details | grep -E "${SELECTED_V6}(/128)? dev ${MANAGED_IF} proto static( scope global)? metric 1024( pref medium)?\b" >/dev/null
}

dnsq() { ip netns exec "$NS" python3 "$FIXTURES/dnsq.py" "$@"; }

# ---------------------------------------------------------------------------
# T1.1 (roadmap §17): print the source/binary identities at start so an evidence
# directory can be tied to the exact inputs that produced it.
note "harness identities"
note "harness: $(readlink -f "${BASH_SOURCE[0]}")"
note "harness sha256: $(sha256sum "$(readlink -f "${BASH_SOURCE[0]}")" | cut -d' ' -f1)"
SOURCE_SHA="$(git -C "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/../.." rev-parse HEAD 2>/dev/null || echo "${VM_ACCEPTANCE_SOURCE_SHA:-unknown}")"
note "source sha: $SOURCE_SHA"
[[ "$SOURCE_SHA" == "unknown" ]] && note "WARNING: source SHA unknown — set VM_ACCEPTANCE_SOURCE_SHA when running outside a checkout"
for bin in "$CORE" "$READY_TOAD" "$LESHY" "$ROUTEPROE"; do
    note "$bin sha256: $(sha256sum "$bin" | cut -d' ' -f1)"
done

note "fixture namespace and devices (§20.2)"
ip netns add "$NS"
ip -n "$NS" link set lo up
ip -n "$NS" link add "$UNDERLAY_IF" type dummy
ip -n "$NS" address add 198.51.100.2/24 dev "$UNDERLAY_IF"
ip -n "$NS" link set "$UNDERLAY_IF" up
ip -n "$NS" route add default via 198.51.100.1 dev "$UNDERLAY_IF" onlink
ip -n "$NS" link add "$MANAGED_IF" type dummy
ip -n "$NS" address add 10.203.0.1/24 dev "$MANAGED_IF"
ip -n "$NS" address add 2001:db8:203::1/64 dev "$MANAGED_IF"
ip -n "$NS" link set "$MANAGED_IF" up

cd "$(dirname "$0")/../../.."
mkdir -p "$ROOT/config" "$STATE" "$PUB"
# Deterministic re-runs: reset ONLY the fixture tree this harness owns. The
# marker/journal/checkpoint/generation live under $ROOT. A private mount
# redirects the product-path Leshy fixture into this directory, leaving the
# installed config and routing lists visible to the host unchanged.
    rm -rf "$ROOT/state" "$ROOT/config" "$ROOT/leshy-vpn" "$ROOT/system-leshy" "$ROOT/system-runtime" "$ROOT/barrier" "$ROOT/diagnostics" "$ROOT/core.log" "$ROOT/leshy.log" "$ROOT/ready-toad.log" "$ROOT/enable.log" "$DIAGNOSTICS"
mkdir -p "$ROOT/config" "$STATE" "$PUB" "$ISOLATED_LESY_DIR/domains" "$ISOLATED_RUNTIME_DIR"
if [[ ! -d "$PRODUCT_RUNTIME_DIR" ]]; then
    mkdir -p "$PRODUCT_RUNTIME_DIR"
    PRODUCT_RUNTIME_DIR_CREATED=1
fi
mount --bind "$ISOLATED_RUNTIME_DIR" "$PRODUCT_RUNTIME_DIR"
PRODUCT_RUNTIME_MOUNTED=1
if [[ ! -d /etc/kikimora ]]; then
    mkdir -p /etc/kikimora
    PRODUCT_KIKIMORA_DIR_CREATED=1
fi
if [[ ! -d /etc/kikimora/leshy ]]; then
    mkdir -p /etc/kikimora/leshy
    PRODUCT_LESYH_DIR_CREATED=1
fi
mount --bind "$ISOLATED_LESY_DIR" /etc/kikimora/leshy
PRODUCT_LESYH_MOUNTED=1
# The zones rebuild from the routing lists on every regeneration: leftover
# test lists would become phantom zones, so the harness clears the list
# directory it owns. The server section is pre-seeded so the regenerated
# managed config resolves through the deterministic DNS stub.
rm -f /etc/kikimora/leshy/domains/*.txt
cat > /etc/kikimora/leshy/config.toml <<'TOML'
[server]
listen_address = "127.0.0.1:15353"
default_upstream = ["127.0.0.1:15354"]
route_failure_mode = "servfail"
TOML

cat > "$ROOT/config/primary.toml" <<'TOML'
name = "primary"
protocol = "openconnect"
interface = "kkmanaged0"
mtu = 1380
state_dir = "/run/kk-managed-routing/state/primary"
leshy_zone = "primary"
address = ["10.203.0.1/24", "2001:db8:203::1/64"]

[openconnect]
gateway = "198.51.100.1"
username = "fixture"
password_file = "/run/kk-managed-routing/fixture-password"
TOML

# A production-valid openconnect role needs a credential file; the ready-toad
# fixture never establishes a transport, so the bytes are irrelevant.
printf 'fixture-password\n' > "$ROOT/fixture-password"

# The installed service runs with the Go lifecycle ownership (08D1 §11.2):
# without it the committed desired state is deliberately not restored at
# startup and no role process would come back after the restart rows.
cat > "$ROOT/ownership.conf" <<'OWN'
routing_owner = "go"
tunnel_owner = "go"
endpoint_owner = "go"
OWN

# The zone's route-target input carries the managed device (the same
# <zone>.dev contract the core's generated config points at).
echo "kkmanaged0" > "$PUB/primary.dev"
# The generated Leshy config and routing lists still default to the product
# path /etc/kikimora/leshy (the U5 runtime-path injection lands later); the
# harness owns that fixture tree.
mkdir -p /etc/kikimora/leshy/domains

ip netns exec "$NS" python3 "$FIXTURES/dns-stub.py" > "$ROOT/stub.log" 2>&1 &
STUB_PID=$!

start_core() {
    local bin="$1"
    local barrier_mode="${2:-off}"
    local -a launch_env=()
    if [[ "$barrier_mode" == "multi" ]]; then
        launch_env=(env \
            KK_RECOVERY_BARRIER_STEP="park,withdraw-selected,restore-selected,observe-restoration,unfreeze-selected" \
            KK_RECOVERY_BARRIER_ROLE="primary" \
            KK_RECOVERY_BARRIER_DIR="$ROOT/barrier" \
            KK_RECOVERY_BARRIER_ARM_FILE="$ROOT/barrier/armed" \
            KK_TEST_SELECTED_ROUTE_DIAGNOSTICS_DIR="$DIAGNOSTICS")
    fi
    ip netns exec "$NS" "${launch_env[@]}" "$bin" serve \
        --socket "$SOCKET" \
        --state-dir "$STATE" \
        --leshy-publication-dir "$PUB" \
        --config-dir "$ROOT/config" \
        --endpoint-provider-dir "$ROOT/providers" \
        --ownership-config "$ROOT/ownership.conf" \
        --leshy-reload=false \
        --toad-binary "$READY_TOAD" >> "$ROOT/core.log" 2>&1 &
    CORE_PID=$!
}

# LESHY_CONFIG points at the config the core's managed transaction generated
# (the exact production path Leshy runs under after a cutover).
LESHY_CONFIG="/etc/kikimora/leshy/config.toml"
AUTH_FILE="$STATE/control-route-auth.key"

start_leshy() {
    ip netns exec "$NS" "$LESHY" "$LESHY_CONFIG" >> "$ROOT/leshy.log" 2>&1 &
    LESHY_PID=$!
}

# The zone's domain set comes from the role's routing list. It is staged
# directly before the core starts (fixture staging in the pre-U5 layout,
# where the routing directory is still the fixed product path): pushing it
# through SetRoutingList here would run the Leshy reload hook, which
# restarts the system service and races the enable transaction for the
# shared writer lock. The SetRoutingList API path itself is proven by the
# Windows row G gate and the §20.3 row 17 API rows.
# late.test is never queried before row 15 so the fail-closed proof there is
# a genuine classification (the fixture answers every name identically).
printf 'example.com
ipv6-loss.test
ipv6-restored.test
late.test
' > /etc/kikimora/leshy/domains/primary.txt

# ---------------------------------------------------------------------------
note "row 1: the ready-toad role reaches Ready with both families"
if [[ "$SUITE" == "full" ]]; then
    start_core "$CORE" multi
else
    start_core "$CORE"
fi
deadline=30
until ip netns exec "$NS" "$CORE" wait-startup --socket "$SOCKET" --timeout 1s >/dev/null 2>&1; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 1: the core never reached startup readiness"
    sleep 1
done

ip netns exec "$NS" "$CORE" connect --socket "$SOCKET" --role primary >> "$ROOT/ready-toad.log" 2>&1
deadline=60
until [[ "$(status_field state)" == "Ready" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 1: role primary never reached Ready (state=$(status_field state))"
    sleep 1
done
[[ "$(status_field validation.families.ipv4.ready)" == "True" ]] || die "row 1: IPv4 family is not Ready"
[[ "$(status_field validation.families.ipv6.ready)" == "True" ]] || die "row 1: IPv6 family is not Ready"
GEN1="$(status_field generation)"
[[ -n "$GEN1" && "$GEN1" != "0" ]] || die "row 1: ToadGeneration is zero"
pass "row 1: role Ready, both families, generation $GEN1"

note "row 1b: the production managed-mode transaction"
ip netns exec "$NS" "$CORE" leshy-mode enable --leshy "$LESHY"     --socket "$SOCKET" --auth-file "$AUTH_FILE" --control-socket "$SOCKET"     > "$ROOT/enable.log" 2>&1     || die "row 1b: leshy-mode enable failed: $(cat "$ROOT/enable.log")"
grep -q 'routing_backend = "kikimora"' "$LESHY_CONFIG"     || die "row 1b: the generated managed config does not use the kikimora backend"
grep -q '^kikimora_activation_id' "$LESHY_CONFIG"     || die "row 1b: the generated managed config carries no activation fence"
[[ "$(status_field managed_mode)" == "True" ]] || die "row 1b: the core is not in managed mode"
pass "row 1b: the schema2 marker committed and the managed config was generated"

note "row 2: the Leshy managed handshake"
# I3 (2026-11-20): the managed wire is v2-only — Leshy advertises
# managed_selected_routes_v2 + privileged_control_auth_v1 and never the
# removed v1 string.
LESHY_CAPS=$(ip netns exec "$NS" "$LESHY" capabilities --json 2>/dev/null || true)
grep -q managed_selected_routes_v2 <<<"$LESHY_CAPS" \
    || die "row 2: Leshy does not advertise managed_selected_routes_v2: $LESHY_CAPS"
grep -q privileged_control_auth_v1 <<<"$LESHY_CAPS" \
    || die "row 2: Leshy does not advertise privileged_control_auth_v1: $LESHY_CAPS"
if grep -q managed_selected_routes_v1 <<<"$LESHY_CAPS"; then
    die "row 2: the removed v1 string must never be advertised: $LESHY_CAPS"
fi
start_leshy
sleep 1
kill -0 "$LESHY_PID" 2>/dev/null || die "row 2: Leshy exited at startup"
pass "row 2: Leshy advertises and runs the managed backend"

note "row 3: neither selected host route exists before the first query"
selected_v4_present && die "row 3: the /32 already exists before any query"
selected_v6_present && die "row 3: the /128 already exists before any query"
pass "row 3: no selected routes before the first query"

note "rows 4-6: the first A/AAAA queries create the exact selected identities"
A_RESULT=$(dnsq "$ZONE_DOMAIN" 1)
[[ "$A_RESULT" == "rcode=0 answers=1"* ]] || die "rows 4: A query did not return NOERROR/1: $A_RESULT"
deadline=50
until selected_v4_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 4: the exact /32 never appeared: $(v4_details)"
    sleep 0.1
done
AAAA_RESULT=$(dnsq "$ZONE_DOMAIN" 28)
[[ "$AAAA_RESULT" == "rcode=0 answers=1"* ]] || die "row 6: AAAA query did not return NOERROR/1: $AAAA_RESULT"
deadline=50
until selected_v6_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 6: the exact /128 never appeared: $(v6_details)"
    sleep 0.1
done
v4_details | grep -E "${SELECTED_V4}" | grep -v via | head -1 > "$ROOT/v4-identity.txt"
v6_details | grep -E "${SELECTED_V6}" | head -1 > "$ROOT/v6-identity.txt"
pass "rows 4-6: exact selected identities installed ($(cat "$ROOT/v4-identity.txt"))"

note "row 7: 1000 A + 1000 AAAA duplicates do not churn the kernel"
ROUTE_HASH_BEFORE=$( { v4_details; v6_details; } | sort | sha256sum | cut -d' ' -f1)
REGISTERED_BEFORE=$(status_field selected_routes.registered)
for _ in $(seq 1 1000); do
    dnsq "$ZONE_DOMAIN" 1 > /dev/null
    dnsq "$ZONE_DOMAIN" 28 > /dev/null
done
REGISTERED_AFTER=$(status_field selected_routes.registered)
[[ "$REGISTERED_BEFORE" == "$REGISTERED_AFTER" ]] || die "row 7: the registry size changed under duplicates ($REGISTERED_BEFORE -> $REGISTERED_AFTER)"
ROUTE_HASH_AFTER=$( { v4_details; v6_details; } | sort | sha256sum | cut -d' ' -f1)
[[ "$ROUTE_HASH_BEFORE" == "$ROUTE_HASH_AFTER" ]] || die "row 7: the route table churned under duplicates"
pass "row 7: 2000 duplicate queries left the kernel state byte-stable (registered=$REGISTERED_AFTER)"

note "rows 8-9: external selected deletes are restored by the event path"
ip -n "$NS" route del "$SELECTED_V4/32" table main 2>/dev/null || ip -n "$NS" route del "$SELECTED_V4" table main
deadline=50
until selected_v4_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 8: the externally deleted /32 was not restored within 5s"
    sleep 0.1
done
ip -n "$NS" -6 route del "$SELECTED_V6/128" table main 2>/dev/null || ip -n "$NS" -6 route del "$SELECTED_V6" table main
deadline=50
until selected_v6_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 9: the externally deleted /128 was not restored within 5s"
    sleep 0.1
done
pass "rows 8-9: both externally deleted selected routes were restored within 5s"

note "rows 10-11: a foreign same-prefix row is preserved and refused"
# Retire our exact selected fixture first (through the API), then stage the
# foreign row. The query must conflict (SERVFAIL) and never rewrite it.
# Every route RPC carries the schema2 activation fence the marker committed.
MARKER_ACTIVATION="$(python3 -c "import json; print(json.load(open('$ROOT/config/leshy-managed.json'))['activation_id'])")"
MARKER_GENERATION="$(python3 -c "import json; print(json.load(open('$ROOT/config/leshy-managed.json'))['mode_generation'])")"
[[ -n "$MARKER_ACTIVATION" && -n "$MARKER_GENERATION" ]] || die "row 10: the schema2 marker is missing its fence"
ip netns exec "$NS" "$ROUTEPROE" --socket "$SOCKET" --auth-file "$AUTH_FILE" flush \
    --zone primary --activation "$MARKER_ACTIVATION" --generation "$MARKER_GENERATION" \
    > /dev/null || die "row 10: FlushZone refused: $(cat "$ROOT/flush.out" 2>/dev/null || true)"
deadline=50
until ! selected_v4_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 10: the selected /32 never retired after FlushZone"
    sleep 0.1
done
ip -n "$NS" route add "$SELECTED_V4/32" dev lo metric 99 || die "row 10: the foreign row could not be staged"
FOREIGN_BEFORE=$(ip -n "$NS" -details -4 route show table main | grep -E "${SELECTED_V4}" || true)
[[ -n "$FOREIGN_BEFORE" ]] || die "row 10: the foreign row is not visible after staging"
# The fixture answers carry a 60s TTL and row 7 primed Leshy's cache: restart
# Leshy (same generated config) so the conflicting query is re-classified
# against the foreign row instead of served from cache.
kill "$LESHY_PID" 2>/dev/null || true
LESHY_PID=""
sleep 1
start_leshy
sleep 1
kill -0 "$LESHY_PID" 2>/dev/null || die "row 10: Leshy did not restart on the generated config"
FOREIGN_RESULT=$(dnsq "$ZONE_DOMAIN" 1 || true)
[[ "$FOREIGN_RESULT" == "rcode=2"* ]] || die "row 10: a conflicting foreign row must SERVFAIL (got: $FOREIGN_RESULT)"
FOREIGN_AFTER=$(ip -n "$NS" -details -4 route show table main | grep -E "${SELECTED_V4}" || true)
[[ "$FOREIGN_BEFORE" == "$FOREIGN_AFTER" ]] || die "row 10: the foreign row was rewritten ($FOREIGN_BEFORE -> $FOREIGN_AFTER)"
pass "row 10: the foreign row survived the refused query byte-identically"
ip -n "$NS" route del "$SELECTED_V4/32" dev lo metric 99 2>/dev/null || ip -n "$NS" route del "$SELECTED_V4" dev lo metric 99 || true
# The event-driven audit may have integrity-quarantined the role while the
# foreign row existed (§31.21, 100ms event debounce). The production way out
# is the operator retry (§37.10): with the conflict gone it clears the
# quarantine and the managed recovery restores and unfreezes the role.
ip netns exec "$NS" "$CORE" retry --role primary --socket "$SOCKET" > /dev/null
deadline=100
until [[ "$(status_field state)" == "Ready" && "$(status_field recovery.step)" == "" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 11: the role never recovered after the foreign row was removed (state=$(status_field state) step=$(status_field recovery.step))"
    sleep 0.1
done
RESTORE_RESULT=""
deadline=20
until [[ "$RESTORE_RESULT" == "rcode=0 answers=1"* ]]; do
    RESTORE_RESULT=$(dnsq "$ZONE_DOMAIN" 1 || true)
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 11: the managed route was not restored by the query: $RESTORE_RESULT"
    sleep 0.5
done
deadline=50
until selected_v4_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 11: the selected /32 never returned after the foreign row was removed"
    sleep 0.1
done
AAAA_RESTORE_RESULT=""
deadline=20
until [[ "$AAAA_RESTORE_RESULT" == "rcode=0 answers=1"* ]]; do
    AAAA_RESTORE_RESULT=$(dnsq "$ZONE_DOMAIN" 28 || true)
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 11: the managed /128 did not return after the foreign row was removed: $AAAA_RESTORE_RESULT"
    sleep 0.5
done
deadline=50
until selected_v6_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 11: the selected /128 never returned after the foreign row was removed"
    sleep 0.1
done
pass "row 11: managed queries restored both selected families"

if [[ "$SUITE" == "full" ]]; then
    # The tagged core started at row 1 with barriers dormant. Arm the hook only
    # for the controlled row-12/13 Toad restarts below.
    note "rows 12-13: arm tagged-core barriers for controlled managed recovery"
    mkdir -p "$ROOT/barrier"
    rm -f "$ROOT/barrier"/primary.*.waiting "$ROOT/barrier"/primary.*.continue
    touch "$ROOT/barrier/armed"
    if ! selected_v4_present || ! selected_v6_present; then
        die "row 12/13 setup: tagged core did not restore the selected routes"
    fi

    note "row 12: managed recovery proves park/withdraw/restore ordering"
    TOAD_PID=$(status_field pid)
    [[ -n "$TOAD_PID" && "$TOAD_PID" != "0" ]] || die "row 12: no live Toad process to restart"
    TOAD_PID_BEFORE_ROW12="$TOAD_PID"
    kill -9 "$TOAD_PID"
    for step in park withdraw-selected restore-selected observe-restoration unfreeze-selected; do
        wait_for_barrier "$step"
        case "$step" in
            park)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 12: selected routes must coexist with parks after Park"
                fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 12: exact IPv4/IPv6 parks are missing after Park"
                fi
                ;;
            withdraw-selected)
                if selected_v4_present; then die "row 12: /32 survived WithdrawSelected"; fi
                if selected_v6_present; then die "row 12: /128 survived WithdrawSelected"; fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 12: exact parks did not protect both prefixes after WithdrawSelected"
                fi
                ;;
            restore-selected)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 12: selected routes were not restored before park retirement"
                fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 12: parks retired before selected-route restoration"
                fi
                ;;
            observe-restoration)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 12: selected routes disappeared during restoration proof"
                fi
                if [[ "$(status_field parking.count)" != "0" ]] || park_v4_present || park_v6_present; then
                    die "row 12: parks survived ObserveRestore"
                fi
                ;;
            unfreeze-selected)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 12: selected routes disappeared before unfreeze"
                fi
                if [[ "$(status_field parking.count)" != "0" ]] || park_v4_present || park_v6_present; then
                    die "row 12: parking remained active at unfreeze"
                fi
                [[ "$(status_field state)" == "Ready" && "$(status_field recovery.step)" == "" ]] \
                    || die "row 12: Ready finalization or recovery-step clear did not precede the unfreeze barrier"
                capture_selected_route_diagnostics row12-unfreeze-selected
                ;;
        esac
        release_barrier "$step"
    done
    deadline=300
    until [[ "$(status_field state)" == "Ready" && "$(status_field recovery.step)" == "" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "row 12: managed recovery did not finish after unfreeze"
        sleep 0.1
    done
    TOAD_PID_AFTER_ROW12=$(status_field pid)
    [[ "$TOAD_PID_AFTER_ROW12" != "$TOAD_PID_BEFORE_ROW12" ]] \
        || die "row 12: recovery did not publish a replacement Toad process"
    pass "row 12: Park/WithdrawSelected/Restore/ObserveRestore/Unfreeze completed in order"

    note "row 13: replace the managed fixture interface during recovery"
    TOAD_PID=$(status_field pid)
    TOAD_IFINDEX_BEFORE=$(status_field "interface.ifindex")
    CHECKPOINT_IFINDEX_BEFORE=$(selected_v4_checkpoint_owned_ifindex) \
        || die "row 13: could not read the selected checkpoint's owned ifindex before restart"
    [[ -n "$TOAD_PID" && "$TOAD_PID" != "0" && "$TOAD_IFINDEX_BEFORE" =~ ^[1-9][0-9]*$ ]] \
        || die "row 13: no live Toad process or fixture-device ifindex before restart"
    [[ "$CHECKPOINT_IFINDEX_BEFORE" == "$TOAD_IFINDEX_BEFORE" ]] \
        || die "row 13: checkpoint ifindex $CHECKPOINT_IFINDEX_BEFORE differs from device $TOAD_IFINDEX_BEFORE"
    capture_selected_route_diagnostics row13-before-kill
    kill -9 "$TOAD_PID"
    RECREATED_IFINDEX=""
    for step in park withdraw-selected restore-selected observe-restoration unfreeze-selected; do
        wait_for_barrier "$step"
        case "$step" in
            park)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 13: selected routes must coexist with parks after Park"
                fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 13: exact parks are missing after Park"
                fi
                ;;
            withdraw-selected)
                if selected_v4_present; then die "row 13: /32 survived WithdrawSelected"; fi
                if selected_v6_present; then die "row 13: /128 survived WithdrawSelected"; fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 13: exact parks are not winning after WithdrawSelected"
                fi
                ip -n "$NS" link del "$MANAGED_IF" \
                    || die "row 13: could not remove the old managed fixture interface"
                ip -n "$NS" link add "$MANAGED_IF" type dummy \
                    || die "row 13: could not recreate the managed fixture interface"
                ip -n "$NS" address add 10.203.0.1/24 dev "$MANAGED_IF"
                ip -n "$NS" address add 2001:db8:203::1/64 dev "$MANAGED_IF"
                ip -n "$NS" link set "$MANAGED_IF" up
                RECREATED_IFINDEX=$(ip -n "$NS" -o link show "$MANAGED_IF" | cut -d: -f1)
                [[ "$RECREATED_IFINDEX" =~ ^[1-9][0-9]*$ && "$RECREATED_IFINDEX" != "$TOAD_IFINDEX_BEFORE" ]] \
                    || die "row 13: recreated interface did not get a new ifindex ($TOAD_IFINDEX_BEFORE -> $RECREATED_IFINDEX)"
                if ! park_v4_present || ! park_v6_present; then
                    die "row 13: parks disappeared while the interface was replaced"
                fi
                ;;
            restore-selected)
                [[ "$(status_field interface.ifindex)" == "$RECREATED_IFINDEX" ]] \
                    || die "row 13: Toad did not observe the recreated interface before selected restore"
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 13: selected routes were not restored to the recreated interface"
                fi
                if [[ "$(status_field parking.count)" == "0" ]] || ! park_v4_present || ! park_v6_present; then
                    die "row 13: parks retired before restored routes were observed"
                fi
                ;;
            observe-restoration)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 13: selected routes disappeared during restoration proof"
                fi
                if [[ "$(status_field parking.count)" != "0" ]] || park_v4_present || park_v6_present; then
                    die "row 13: parks survived ObserveRestore"
                fi
                ;;
            unfreeze-selected)
                if ! selected_v4_present || ! selected_v6_present; then
                    die "row 13: selected routes disappeared before unfreeze"
                fi
                if [[ "$(status_field parking.count)" != "0" ]] || park_v4_present || park_v6_present; then
                    die "row 13: parking remained active at unfreeze"
                fi
                [[ "$(status_field state)" == "Ready" && "$(status_field recovery.step)" == "" ]] \
                    || die "row 13: Ready finalization or recovery-step clear did not precede the unfreeze barrier"
                ;;
        esac
        release_barrier "$step"
    done
    deadline=300
    until [[ "$(status_field state)" == "Ready" && "$(status_field recovery.step)" == "" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "row 13: ifindex recovery did not finish after unfreeze"
        sleep 0.1
    done
    TOAD_PID_AFTER=$(status_field pid)
    TOAD_IFINDEX_AFTER=$(status_field "interface.ifindex")
    CHECKPOINT_IFINDEX_AFTER=$(selected_v4_checkpoint_owned_ifindex) \
        || die "row 13: could not read the selected checkpoint's owned ifindex after restart"
    [[ -n "$TOAD_PID_AFTER" && "$TOAD_PID_AFTER" != "0" && "$TOAD_PID_AFTER" != "$TOAD_PID" ]] \
        || die "row 13: recovery did not publish a replacement Toad process"
    [[ "$TOAD_IFINDEX_AFTER" == "$RECREATED_IFINDEX" && "$TOAD_IFINDEX_AFTER" != "$TOAD_IFINDEX_BEFORE" ]] \
        || die "row 13: Toad did not retain the recreated ifindex ($TOAD_IFINDEX_BEFORE -> $TOAD_IFINDEX_AFTER)"
    [[ "$CHECKPOINT_IFINDEX_AFTER" == "$TOAD_IFINDEX_AFTER" ]] \
        || die "row 13: checkpoint owns ifindex $CHECKPOINT_IFINDEX_AFTER, device is $TOAD_IFINDEX_AFTER"
    if ! selected_v4_present || ! selected_v6_present; then
        die "row 13: selected routes were not restored on the recreated interface"
    fi
    pass "row 13: recovery replaced ifindex $TOAD_IFINDEX_BEFORE with $TOAD_IFINDEX_AFTER and restored ownership"
    A_RESTORED=$(dnsq "$ZONE_DOMAIN" 1)
    [[ "$A_RESTORED" == "rcode=0 answers=1"* ]] || die "row 13: the A query broke after the recovery: $A_RESTORED"
    rm -f "$ROOT/barrier/armed"
fi

note "row 14: family suppression follows the interface address truth"
ip -n "$NS" address del 2001:db8:203::1/64 dev "$MANAGED_IF"
deadline=50
until [[ "$(status_field validation.families.ipv6.ready)" != "True" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 14: ready-toad never published the IPv6 loss"
    sleep 0.1
done
[[ "$(status_field validation.families.ipv4.ready)" == "True" ]] || die "row 14: IPv4 readiness collapsed with IPv6"
# The family drift re-validates the role (§20.3 row 14): the short recovery
# freezes the route state, so the queries wait for it to settle first.
deadline=100
until [[ "$(status_field recovery.step)" == "" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 14: the family-drift revalidation never settled (step=$(status_field recovery.step))"
    sleep 0.1
done
A_AFTER_LOSS=$(dnsq "ipv6-loss.test" 1)
[[ "$A_AFTER_LOSS" == "rcode=0 answers=1"* ]] || die "row 14: the A query broke after the IPv6 loss: $A_AFTER_LOSS"
AAAA_SUPPRESSED=$(dnsq "ipv6-loss.test" 28)
[[ "$AAAA_SUPPRESSED" == "rcode=0 answers=0"* ]] || die "row 14: AAAA must be family-suppressed (NODATA) after the loss: $AAAA_SUPPRESSED"
selected_v4_present || die "row 14: the v4 selected row disappeared during suppression"
ip -n "$NS" address add 2001:db8:203::1/64 dev "$MANAGED_IF"
deadline=50
until [[ "$(status_field validation.families.ipv6.ready)" == "True" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 14: IPv6 readiness never returned"
    sleep 0.1
done
# The re-added address re-validates the role again; the crash row needs the
# route table quiet, so wait for the recovery to settle first.
deadline=100
until [[ "$(status_field recovery.step)" == "" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 14: the IPv6 re-validation never settled (step=$(status_field recovery.step))"
    sleep 0.1
done
AAAA_RESTORED=$(dnsq "ipv6-restored.test" 28)
[[ "$AAAA_RESTORED" == "rcode=0 answers=1"* ]] || die "row 14: the AAAA answer did not return after address restoration: $AAAA_RESTORED"
pass "row 14: family suppression engaged and recovered with the address"

note "row 15: killing the core fails closed with no local fallback"
# §20.3 row 15/16 pair: the core is KILLED (crash semantics). A graceful stop
# would release the network and empty the registry checkpoint by design; the
# crash leaves the exact selected ownership durable so the restart row can
# prove the checkpoint reconstruction.
ROUTES_BEFORE_KILL=$( { v4_details; v6_details; } | sort | sha256sum | cut -d' ' -f1)
kill -9 "$CORE_PID"
wait "$CORE_PID" 2>/dev/null || true
CORE_PID=""
kill -0 "$LESHY_PID" 2>/dev/null || die "row 15: Leshy died with the core"
# late.test was never queried before this row, so the fail-closed proof is a
# genuine classification against the dead controller (the example.com answers
# are inside Leshy's 60s-TTL cache and would read as a false fallback).
CORE_DOWN_RESULT=$(dnsq late.test 1 || true)
[[ "$CORE_DOWN_RESULT" == "rcode=2"* ]] || die "row 15: the zone query must fail closed with the core down: $CORE_DOWN_RESULT"
CORE_DOWN_AAAA=$(dnsq late.test 28 || true)
[[ "$CORE_DOWN_AAAA" == "rcode=2"* ]] || die "row 15: the AAAA zone query must fail closed with the core down: $CORE_DOWN_AAAA"
# After the crash the core-owned selected routes legitimately persist (the
# fail-closed crash posture the restart row reconciles). The proof here is
# that the route table did not CHANGE while the core was down: no Leshy-owned
# fallback appeared and no owned row was silently cleaned.
ROUTES_AFTER_KILL=$( { v4_details; v6_details; } | sort | sha256sum | cut -d' ' -f1)
[[ "$ROUTES_BEFORE_KILL" == "$ROUTES_AFTER_KILL" ]] || die "row 15: the route table changed with the core down (a local fallback installed or owned rows mutated)"
pass "row 15: the core died, Leshy stayed up and the route table stayed frozen"

if [[ "$SUITE" == "full" ]]; then
    note "row 16: a restart reconstructs checkpoint ownership without DNS"
    # Row 15 already killed the Core and left CORE_PID empty. Start a fresh
    # process over that crash checkpoint; do not kill the old PID a second time.
    unset KK_RECOVERY_BARRIER_STEP KK_RECOVERY_BARRIER_ROLE KK_RECOVERY_BARRIER_DIR
    start_core "$CORE_FAILPOINTS"
    ip netns exec "$NS" "$CORE" wait-startup --socket "$SOCKET" --timeout 30s >/dev/null
    # The role reconnects after the restore: wait for Ready like the hosted
    # branch does — a single-shot check raced the connect (G2 round 4).
    deadline=60
    until [[ "$(status_field state)" == "Ready" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "row 16: the restarted core did not restore the role"
        sleep 1
    done
    [[ "$(status_field selected_routes.registered)" == "2" ]] \
        || die "row 16: restarted Core did not reconstruct both checkpointed selected routes"
    [[ "$(status_field selected_routes.active)" == "2" ]] \
        || die "row 16: restarted Core did not restore both checkpointed ownership records"
    if ! selected_v4_present || ! selected_v6_present; then
        die "row 16: the restarted Core did not retain both exact selected kernel routes"
    fi
    pass "row 16: the new Core reconstructed both checkpointed ownership records without DNS"
else
    # The hosted suite skips the tagged recovery barriers (rows 12-13) and the
    # exact checkpoint-only row 16. Row 15 killed the core, so restart the same
    # core over the same state for rows 17-18.
    note "rows 16h: a plain restart restores the committed managed state"
    start_core "$CORE"
    ip netns exec "$NS" "$CORE" wait-startup --socket "$SOCKET" --timeout 30s >/dev/null
    deadline=60
    until [[ "$(status_field state)" == "Ready" ]]; do
        deadline=$((deadline - 1))
        [[ $deadline -gt 0 ]] || die "rows 16h: the restarted role never reached Ready"
        sleep 1
    done
    [[ "$(status_field managed_mode)" == "True" ]] || die "rows 16h: the restart lost managed mode (state=$(status_field state) reg=$(status_field selected_routes.registered))"
    selected_v4_present || die "rows 16h: the checkpointed selected ownership was not reconstructed at startup (state=$(status_field state) managed=$(status_field managed_mode) reg=$(status_field selected_routes.registered) v4=$(v4_details | grep -c "$SELECTED_V4" || true))"
    pass "rows 16h: the restart restored managed mode and the selected ownership"
fi

# The restart (or the trigger rows) rebuilt the registry state; refresh the
# fence values the marker now carries before the privileged RPC rows.
MARKER_ACTIVATION="$(python3 -c "import json; print(json.load(open('$ROOT/config/leshy-managed.json'))['activation_id'])")"
MARKER_GENERATION="$(python3 -c "import json; print(json.load(open('$ROOT/config/leshy-managed.json'))['mode_generation'])")"

note "row 17: Forget and FlushZone retire exact identities"
ip netns exec "$NS" "$ROUTEPROE" --socket "$SOCKET" --auth-file "$AUTH_FILE" flush \
    --zone primary --activation "$MARKER_ACTIVATION" --generation "$MARKER_GENERATION" \
    > "$ROOT/flush.out" 2>&1 || die "row 17: FlushZone refused: $(cat "$ROOT/flush.out")"
deadline=50
until ! selected_v4_present && ! selected_v6_present; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 17: FlushZone did not retire the exact selected identities"
    sleep 0.1
done
pass "row 17: FlushZone retired the exact selected identities"

note "row 18: DisconnectAll drains the registry before the local rollback"
ip netns exec "$NS" "$CORE" disconnect-all --socket "$SOCKET" > /dev/null
deadline=90
until [[ "$(status_field selected_routes.registered)" == "0" ]]; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 18: the registry never drained (registered=$(status_field selected_routes.registered))"
    sleep 1
done
[[ "$(status_field parking.count)" == "0" ]] || die "row 18: parks survived the drain"
[[ "$(status_field parking.active)" != "True" ]] || die "row 18: an active park survived the drain"
# The disable transaction takes the Leshy writer lock: the harness Leshy must
# be stopped first — the same precondition a production operator has.
old_leshy="$LESHY_PID"
kill "$old_leshy" 2>/dev/null || true
LESHY_PID=""
deadline=50
until ! kill -0 "$old_leshy" 2>/dev/null; do
    deadline=$((deadline - 1))
    [[ $deadline -gt 0 ]] || die "row 18: the harness Leshy never stopped for the mode transaction"
    sleep 0.1
done
ip netns exec "$NS" "$CORE" leshy-mode disable --socket "$SOCKET" --auth-file "$AUTH_FILE" > "$ROOT/disable.log" 2>&1 || die "row 18: leshy-mode disable failed: $(cat "$ROOT/disable.log")"
pass "row 18: the registry drained and the managed rollback was accepted"

note "MANAGED-LESHY ROUTING SUCCESS ($SUITE suite): PASS"
