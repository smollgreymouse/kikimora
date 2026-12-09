#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=linux/tests/toad/lib/netns.sh
source "$ROOT/lib/netns.sh"

require_root
require_commands ip ss curl python3 openssl ocpasswd ocserv openconnect awk grep sed jq
ensure_tun_device

TOAD_BIN="${TOAD_BIN:-$ROOT/../../../toad/kikimora-toad}"
OPENCONNECT_BIN="${OPENCONNECT_BIN:-$(command -v openconnect)}"
OCSERV_BIN="${OCSERV_BIN:-$(command -v ocserv)}"
CORE_BIN="${CORE_BIN:-}"
UI_TEST_BIN="${UI_TEST_BIN:-}"
[[ -x "$TOAD_BIN" ]] || { echo "ERROR: TOAD_BIN is not executable: $TOAD_BIN" >&2; exit 1; }
[[ -x "$OPENCONNECT_BIN" ]] || { echo "ERROR: OPENCONNECT_BIN is not executable: $OPENCONNECT_BIN" >&2; exit 1; }
[[ -x "$OCSERV_BIN" ]] || { echo "ERROR: OCSERV_BIN is not executable: $OCSERV_BIN" >&2; exit 1; }

CLIENT_NS="toad-oc-client-$$"
SERVER_NS="toad-oc-server-$$"
CLIENT_IF="oc-client0"
SERVER_IF="oc-server0"
TUN_IF="kk-oc0"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/toad-openconnect-interop.XXXXXX")"
STATE_DIR="$TMP/state"
CORE_STATE_DIR="$TMP/core-state"
CONFIG_DIR="$TMP/configs"
ROLE_STATE_DIR="$TMP/role-state"
SECRETS_DIR="$TMP/secrets"
OWNERSHIP_CONFIG="$TMP/ownership.toml"
ENDPOINT_PROVIDER_DIR="$TMP/providers"
PUBLICATION_DIR="$TMP/publication"
LESHY_ROOT="$TMP/leshy"
OCSERV_PID=""
TOAD_PID=""
CORE_SOCKET=""
PAYLOAD_PID=""
CORE_STATUS_JSON=""

trace_harness() {
    [[ "${KIKIMORA_TEST_RECOVERY_TRACE:-}" == "1" ]] || return 0
    printf '%s [harness-trace] %s\n' "$(date -u --iso-8601=ns)" "$*"
}

cleanup() {
    local status=$?
    set +e
    if [[ -n "$CORE_BIN" && -S "$CORE_SOCKET" ]]; then
        ip netns exec "$CLIENT_NS" "$CORE_BIN" disconnect --socket "$CORE_SOCKET" >/dev/null 2>&1 || true
    fi
    if [[ -n "$TOAD_PID" ]]; then kill -INT "$TOAD_PID" 2>/dev/null; wait "$TOAD_PID" 2>/dev/null; fi
    if [[ -n "$OCSERV_PID" ]]; then kill -TERM "$OCSERV_PID" 2>/dev/null; wait "$OCSERV_PID" 2>/dev/null; fi
    if [[ -n "$PAYLOAD_PID" ]]; then kill -TERM "$PAYLOAD_PID" 2>/dev/null; wait "$PAYLOAD_PID" 2>/dev/null; fi
    if (( status != 0 )); then
        echo "--- Toad log ---" >&2
        sed -n '1,240p' "$TMP/toad.log" >&2 2>/dev/null || true
        echo "--- ocserv log ---" >&2
        sed -n '1,240p' "$TMP/ocserv.log" >&2 2>/dev/null || true
        dump_namespace "$CLIENT_NS"
        dump_namespace "$SERVER_NS"
    fi
    netns_delete_if_present "$CLIENT_NS"
    netns_delete_if_present "$SERVER_NS"
    rm -rf -- "$TMP"
    exit "$status"
}
trap cleanup EXIT INT TERM

mkdir -p "$STATE_DIR" "$CORE_STATE_DIR" "$CONFIG_DIR" "$ROLE_STATE_DIR" \
    "$SECRETS_DIR" "$ENDPOINT_PROVIDER_DIR" "$PUBLICATION_DIR" "$LESHY_ROOT/domains"
cat >"$OWNERSHIP_CONFIG" <<'EOF'
routing_owner = "go"
tunnel_owner = "go"
endpoint_owner = "go"
EOF
printf 'default\n' >"$CONFIG_DIR/profiles.list"
# ocserv worker processes run as nobody and must be able to traverse to the
# worker<->main/sec-mod IPC socket under $TMP. Keep directory listing forbidden
# while allowing path traversal; all credential/key files remain mode 0600.
chmod 0711 "$TMP"
chmod 0700 "$STATE_DIR"

netns_create_pair "$CLIENT_NS" "$SERVER_NS" "$CLIENT_IF" "$SERVER_IF" "192.0.2.1/30" "192.0.2.2/30"
if [[ -n "$CORE_BIN" ]]; then
    # Core-managed role admission needs a real underlay snapshot. Keep the
    # default synthetic and confined to this namespace; the gateway is the
    # local ocserv peer, with no NAT or public route.
    ip -n "$CLIENT_NS" route add default via 192.0.2.2 dev "$CLIENT_IF"
else
    assert_no_default_route "$CLIENT_NS"
fi
assert_no_default_route "$SERVER_NS"
assert_no_root_interface "$TUN_IF"

# Private application endpoint. There is no NAT and no public route.
ip -n "$SERVER_NS" addr add 10.66.0.1/32 dev lo
ip netns exec "$SERVER_NS" python3 -u -m http.server 8080 --bind 10.66.0.1 >"$TMP/payload.log" 2>&1 &
PAYLOAD_PID=$!

# Runtime-only self-signed server certificate. The client verifies its SPKI pin.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
    -subj '/CN=ocserv.test' \
    -keyout "$TMP/server.key" -out "$TMP/server.crt" >/dev/null 2>&1
chmod 0600 "$TMP/server.key"
PIN="pin-sha256:$(openssl x509 -in "$TMP/server.crt" -pubkey -noout | \
    openssl pkey -pubin -outform DER 2>/dev/null | openssl dgst -sha256 -binary | openssl base64 -A)"

TEST_USER="toad-test"
TEST_PASSWORD="synthetic-openconnect-password"
printf '%s\n%s\n' "$TEST_PASSWORD" "$TEST_PASSWORD" | \
    ocpasswd -c "$TMP/ocpasswd" "$TEST_USER" >/dev/null 2>&1
chmod 0600 "$TMP/ocpasswd"
printf '%s\n' "$TEST_PASSWORD" >"$TMP/client-password"
chmod 0600 "$TMP/client-password"

OCSERV_RUN_USER=nobody
OCSERV_RUN_GROUP=nogroup
if [[ "${KIKIMORA_ROOTLESS_TEST_NS:-0}" == 1 ]]; then
    OCSERV_RUN_USER=root
    OCSERV_RUN_GROUP=root
fi

cat >"$TMP/ocserv.conf" <<EOF
pid-file = $TMP/ocserv.pid
socket-file = $TMP/ocserv.sock
auth = "plain[passwd=$TMP/ocpasswd]"
# The Ubuntu/Debian ocserv package enables seccomp worker isolation by default.
# The hermetic test runs ocserv inside its own disposable network namespace, so
# disabling worker isolation here avoids libc/GnuTLS/seccomp incompatibilities
# that otherwise abort TLS before authentication on some distro builds. This is
# test-server hardening policy only; it does not weaken the production client.
isolate-workers = false
tcp-port = 4443
udp-port = 4443
listen-host = 192.0.2.2
run-as-user = $OCSERV_RUN_USER
run-as-group = $OCSERV_RUN_GROUP
server-cert = $TMP/server.crt
server-key = $TMP/server.key
device = ocserv
ipv4-network = 10.77.0.0/24
route = 10.66.0.1/255.255.255.255
max-clients = 4
max-same-clients = 2
keepalive = 5
dpd = 10
mobile-dpd = 10
try-mtu-discovery = true
EOF

ip netns exec "$SERVER_NS" "$OCSERV_BIN" -f -d 1 -c "$TMP/ocserv.conf" >"$TMP/ocserv.log" 2>&1 &
OCSERV_PID=$!

ocserv_listening() {
    ip netns exec "$SERVER_NS" ss -lnt | grep -q ':4443 '
}
wait_until 5000 ocserv_listening || {
    echo "ERROR: ocserv did not listen on 4443" >&2
    exit 1
}

cat >"$CONFIG_DIR/openconnect.toml" <<EOF
name = "openconnect-interop"
protocol = "openconnect"
interface = "$TUN_IF"
profiles = ["default"]
mtu = 1380
state_dir = "$STATE_DIR"
leshy_zone = "primary"

[endpoint_policy]
rule_priority = 52

[openconnect]
gateway = "https://192.0.2.2:4443"
vpn_protocol = "anyconnect"
username = "$TEST_USER"
password_file = "$TMP/client-password"
token_mode = "none"
server_cert = "$PIN"
disable_udp = false
disable_ipv6 = true
reconnect_timeout = 20
openconnect_binary = "$OPENCONNECT_BIN"
EOF
chmod 0600 "$CONFIG_DIR/openconnect.toml"

run_ui_test() {
    local mode="$1"
    [[ -n "$UI_TEST_BIN" ]] || return 0
    QT_QPA_PLATFORM=offscreen QT_QUICK_BACKEND=software \
        KIKIMORA_UI_SOCKET="$CORE_SOCKET" KIKIMORA_UI_TEST_MODE="$mode" \
        ip netns exec "$CLIENT_NS" "$UI_TEST_BIN" >>"$TMP/toad.log" 2>&1 \
        || { echo "ERROR: headless UI test failed (mode=$mode)" >&2; exit 1; }
}

core_underlay_ready() {
    CORE_STATUS_JSON="$(ip netns exec "$CLIENT_NS" "$CORE_BIN" status \
        --socket "$CORE_SOCKET" --json 2>&1)" || return 1
    jq -e '
        .startup_ready == true and
        .route_authority_ready == true and
        .observers.netlink_healthy == true and
        .observers.underlay_converger_healthy == true and
        (.underlay.epoch // 0) > 0 and
        (.underlay.ipv4 != null or .underlay.ipv6 != null)
    ' <<<"$CORE_STATUS_JSON" >/dev/null
}

if [[ -n "$CORE_BIN" ]]; then
    CORE_SOCKET="$TMP/core.sock"
    ip netns exec "$CLIENT_NS" env KIKIMORA_RESTART_MARKER="$TMP/core-restart.pending" \
        "$CORE_BIN" serve --socket "$CORE_SOCKET" \
        --config-dir "$CONFIG_DIR" --state-dir "$CORE_STATE_DIR" \
        --ownership-config "$OWNERSHIP_CONFIG" \
        --role-state-dir "$ROLE_STATE_DIR" --secrets-dir "$SECRETS_DIR" \
        --endpoint-provider-dir "$ENDPOINT_PROVIDER_DIR" \
        --leshy-publication-dir "$PUBLICATION_DIR" \
        --leshy-config "$LESHY_ROOT/config.toml" \
        --routing-dir "$LESHY_ROOT/domains" \
        --bypass-config "$LESHY_ROOT/bypass.json" \
        --leshy-startup-gate-socket "${CORE_SOCKET}.leshy-startup" \
        --toad-binary "$TOAD_BIN" --leshy-reload=false \
        --diagnostics-host-sources=false >"$TMP/toad.log" 2>&1 &
    TOAD_PID=$!
    for _ in $(seq 1 100); do
        [[ -S "$CORE_SOCKET" ]] && break
        kill -0 "$TOAD_PID" 2>/dev/null || { echo "ERROR: Kikimora core exited" >&2; exit 1; }
        sleep 0.05
    done
    [[ -S "$CORE_SOCKET" ]] || { echo "ERROR: timed out waiting for Kikimora core socket" >&2; exit 1; }
    if ! wait_until 15000 core_underlay_ready; then
        echo "ERROR: Core did not converge the synthetic underlay before OpenConnect admission" >&2
        printf '%s\n' "$CORE_STATUS_JSON" >&2
        exit 1
    fi
    if [[ -n "$UI_TEST_BIN" ]]; then
        run_ui_test lifecycle
    else
        ip netns exec "$CLIENT_NS" "$CORE_BIN" start --socket "$CORE_SOCKET" >>"$TMP/toad.log" 2>&1 \
            || { echo "ERROR: Kikimora core failed to connect OpenConnect role" >&2; exit 1; }
    fi
else
    ip netns exec "$CLIENT_NS" "$TOAD_BIN" run -config "$CONFIG_DIR/openconnect.toml" >"$TMP/toad.log" 2>&1 &
    TOAD_PID=$!
fi

wait_until 15000 ip -n "$CLIENT_NS" link show dev "$TUN_IF" >/dev/null 2>&1 || {
    echo "ERROR: $TUN_IF did not appear" >&2
    if [[ -n "$CORE_BIN" ]]; then
        CORE_STATUS_JSON="$(ip netns exec "$CLIENT_NS" "$CORE_BIN" status \
            --socket "$CORE_SOCKET" --json 2>&1 || true)"
        echo "--- Core status after TUN timeout ---" >&2
        printf '%s\n' "$CORE_STATUS_JSON" >&2
        jq -r '.roles[]? | {id, state, desired_enabled, available_actions, recovery, validation, endpoint}' \
            <<<"$CORE_STATUS_JSON" >&2 || true
    fi
    exit 1
}
assert_process_alive "$TOAD_PID" kikimora-toad
IFINDEX="$(interface_ifindex "$CLIENT_NS" "$TUN_IF")"

state_online() {
    [[ -s "$STATE_DIR/state.json" ]] && grep -q '"state": "online"' "$STATE_DIR/state.json"
}
wait_until 5000 state_online || {
    echo "ERROR: Toad never published online OpenConnect state" >&2
    exit 1
}
run_ui_test observe-ready

# Kikimora/Leshy own routing. OpenConnect's replacement script must not install
# server-pushed routes, so install only the explicit payload route for the gate.
if ip -n "$CLIENT_NS" route show 10.66.0.1/32 | grep -q .; then
    echo "ERROR: OpenConnect backend installed payload route itself" >&2
    exit 1
fi
ip -n "$CLIENT_NS" route add 10.66.0.1/32 dev "$TUN_IF"

probe_payload() {
    ip netns exec "$CLIENT_NS" curl -4fsS --interface "$TUN_IF" --connect-timeout 3 --max-time 8 \
        http://10.66.0.1:8080/ | grep -q 'Directory listing'
}
wait_until 8000 probe_payload || {
    echo "ERROR: real OpenConnect payload probe failed" >&2
    exit 1
}

RX_BEFORE="$(ip netns exec "$CLIENT_NS" cat "/sys/class/net/$TUN_IF/statistics/rx_bytes")"
TX_BEFORE="$(ip netns exec "$CLIENT_NS" cat "/sys/class/net/$TUN_IF/statistics/tx_bytes")"
[[ "$RX_BEFORE" =~ ^[0-9]+$ && "$TX_BEFORE" =~ ^[0-9]+$ ]] || exit 1
assert_ifindex "$CLIENT_NS" "$TUN_IF" "$IFINDEX" "initial payload"

# Ordinary underlay loss must be recovered by the same OpenConnect child and
# must not recreate the route-target TUN.
trace_harness "underlay-link-down interface=$CLIENT_IF"
ip -n "$CLIENT_NS" link set "$CLIENT_IF" down
sleep 1
assert_ifindex "$CLIENT_NS" "$TUN_IF" "$IFINDEX" "underlay down"
trace_harness "underlay-link-up interface=$CLIENT_IF"
ip -n "$CLIENT_NS" link set "$CLIENT_IF" up
if [[ -n "$CORE_BIN" ]]; then
    # A manually-added default route is removed when its veth goes down. Restore
    # the synthetic gateway route as the underlay comes back so Core can observe
    # and reconcile a real endpoint path for the reconnect.
    ip -n "$CLIENT_NS" route replace default via 192.0.2.2 dev "$CLIENT_IF"
    trace_harness "synthetic-default-route-restored gateway=192.0.2.2 interface=$CLIENT_IF"
fi
diagnose_recovery_path() {
    if [[ -n "$CORE_BIN" ]]; then
        CORE_STATUS_JSON="$(ip netns exec "$CLIENT_NS" "$CORE_BIN" status \
            --socket "$CORE_SOCKET" --json 2>&1 || true)"
        echo "--- Core status after underlay recovery failure ---" >&2
        jq '{startup_ready, route_authority_ready, observers, underlay,
             roles: [.roles[]? | {id, state, reason, desired_enabled, pid, generation,
                                  operation, validated_underlay_epoch, endpoint,
                                  recovery, validation, publication}]}' \
            <<<"$CORE_STATUS_JSON" >&2 || true
        echo "--- client rules/routes/neighbours ---" >&2
        ip -n "$CLIENT_NS" rule show >&2 || true
        ip -n "$CLIENT_NS" route show table all >&2 || true
        ip -n "$CLIENT_NS" route get 192.0.2.2 >&2 || true
        ip -n "$CLIENT_NS" neigh show dev "$CLIENT_IF" >&2 || true
        echo "--- server neighbours ---" >&2
        ip -n "$SERVER_NS" neigh show dev "$SERVER_IF" >&2 || true
    fi
}
wait_until 15000 probe_payload || {
    echo "ERROR: OpenConnect did not recover after underlay down/up" >&2
    diagnose_recovery_path
    exit 1
}
assert_ifindex "$CLIENT_NS" "$TUN_IF" "$IFINDEX" "underlay recovery"
run_ui_test observe-ready

RX_AFTER="$(ip netns exec "$CLIENT_NS" cat "/sys/class/net/$TUN_IF/statistics/rx_bytes")"
TX_AFTER="$(ip netns exec "$CLIENT_NS" cat "/sys/class/net/$TUN_IF/statistics/tx_bytes")"
(( RX_AFTER > RX_BEFORE )) || { echo "ERROR: RX counter did not advance" >&2; exit 1; }
(( TX_AFTER > TX_BEFORE )) || { echo "ERROR: TX counter did not advance" >&2; exit 1; }

kill -INT "$TOAD_PID"
wait "$TOAD_PID"
TOAD_PID=""
wait_until 5000 bash -c "! ip -n '$CLIENT_NS' link show dev '$TUN_IF' >/dev/null 2>&1" || {
    echo "ERROR: $TUN_IF survived deliberate Toad shutdown" >&2
    exit 1
}

if [[ "${KIKIMORA_TEST_RECOVERY_TRACE:-}" == "1" ]]; then
    echo "--- recovery trace ---" >&2
    grep -E '\[(core-)?recovery-trace\]' "$TMP/toad.log" >&2 || true
fi
echo "Toad OpenConnect interop passed: real ocserv payload and underlay recovery kept ifindex=$IFINDEX"
