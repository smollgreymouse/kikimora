#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# W6.7 journey peers: two independent AmneziaWG reference peers, each in its own
# network namespace behind an isolated veth pair, plus the `vpn://` payloads the
# installed GUI imports for profiles A and B.
#
# The fixture decision (docs/roadmap.md, "W6.7 fixture decision") requires:
#   * two independent reference peers in dedicated namespaces;
#   * profiles A and B selected onto the same destination address;
#   * distinct responder identity per peer;
#   * the LAN default route and the SSH path untouched;
#   * nothing left behind after teardown.
#
# Layout (root namespace holds only a /30 per peer):
#
#   root  10.99.111.1/30 <-> 10.99.111.2/30 ns w67-a awg w67awg0 10.77.1.1/24
#                                                   responder 10.88.0.1:8080 "peer-A"
#   root  10.99.112.1/30 <-> 10.99.112.2/30 ns w67-b awg w67bwg0 10.78.1.1/24
#                                                   responder 10.88.0.1:8080 "peer-B"
#
# The imported profiles keep endpoints 10.99.11.2:51831 and 10.99.12.2:51832.
# Core pins those endpoints through the physical underlay in table 51890 and
# rejects a veth as a physical path. A narrow local OUTPUT DNAT plus matching
# SNAT redirects only those synthetic UDP packets to the isolated peer veths;
# route lookup and Core's physical-underlay validation still see the original
# endpoint and its real underlay gateway.
#
# Both client payloads carry AllowedIPs 0.0.0.0/0, the server setting a
# default-route owner needs: the client device encrypts only what its AllowedIPs
# cover, so a payload limited to 10.88.0.0/24 can never carry a resolved name
# whatever the core routes. That is safe for the host because the product routes
# by name in managed mode and installs no route from AllowedIPs: the kernel only
# ever receives one route per resolved address, through the role's interface,
# and the endpoint pin (rule 52, table 51890) is looked up before main. The LAN
# default route and the SSH path therefore stay as they are; a journey harness
# must assert both rather than trust this comment.
#
# 10.88.0.1 stays the shared selected destination of both profiles, so a role
# switch is provable by which peer answers `--interface` fetches.
#
# Leshy routes by name: the default-route row sends a resolved name through the
# tunnel, never a literal address, and 10.88.0.1 has no name. Each peer
# therefore also accepts the addresses a public name resolves to and answers
# any HTTP request on port 80 with its own marker (a DNAT onto the responder),
# so the same marker answers by name as by address.
#
# Usage:
#   AWG_REF_BIN=/path/amneziawg-go-ref W6_KEYGEN_BIN=/path/w6-awg-keygen \
#       w6-journey-peers.sh up <private-dir>
#   ... selftest <private-dir>     # product-independent handshake proof
#   ... status <private-dir>
#   ... down <private-dir>
#
# The private directory holds the synthetic key manifest (0600), the generated
# payloads and the responder expectation files. It must be a real directory,
# mode 0700, not a symlink.

set -uo pipefail

MODE="${1:-}"
DIR="${2:-}"

REF_BIN="${AWG_REF_BIN:-}"
KEYGEN_BIN="${W6_KEYGEN_BIN:-}"

NS_A="w67-a"
NS_B="w67-b"
NS_C="w67-c"

HOST_VETH_A="w67ah"
NS_VETH_A="w67an"
HOST_VETH_B="w67bh"
NS_VETH_B="w67bn"
HOST_VETH_C="w67ch"
NS_VETH_C="w67cn"

HOST_IP_A="10.99.111.1/30"
PEER_IP_A="10.99.111.2/30"
ENDPOINT_PORT_A="51831"
TUN_PEER_A="10.77.1.1/24"
TUN_CLIENT_A="10.77.1.2/24"

HOST_IP_B="10.99.112.1/30"
PEER_IP_B="10.99.112.2/30"
ENDPOINT_PORT_B="51832"
TUN_PEER_B="10.78.1.1/24"
TUN_CLIENT_B="10.78.1.2/24"

DESTINATION="10.88.0.1"
RESPONDER_PORT="8080"
NAME_HTTP_PORT="80"
# What the client payloads route: the server-side setting of a default owner.
PAYLOAD_ALLOWED_IPS="0.0.0.0/0"
TUNNEL_SUBNET="10.88.0.0/24"

AWG_A="w67awg0"
AWG_B="w67bwg0"
AWG_C="w67cwg0"

fail() { echo "FAIL: $*" >&2; exit 1; }
note() { echo "== $*"; }

require_dir() {
    [[ -n "$DIR" ]] || fail "usage: w6-journey-peers.sh up|selftest|status|down <private-dir>"
    [[ -d "$DIR" && ! -L "$DIR" ]] || fail "fixture dir must be a real directory: $DIR"
    local mode
    mode="$(stat -c '%a' "$DIR")"
    [[ "$mode" == "700" ]] || fail "fixture dir must be mode 0700 (is $mode): $DIR"
}

nspid() { ip netns list 2>/dev/null | awk -v ns="$1" '$1 == ns {print $2}' | tr -d '()'; }

kill_pidfile() {
    local file="$1" pid
    [[ -f "$file" ]] || return 0
    while read -r pid; do
        [[ -n "$pid" ]] || continue
        kill -TERM "$pid" 2>/dev/null || true
    done <"$file"
    sleep 0.2
    while read -r pid; do
        [[ -n "$pid" ]] || continue
        kill -KILL "$pid" 2>/dev/null || true
    done <"$file"
    rm -f "$file"
}

manifest_field() {
    # manifest_field <json> <a|b> <client|server> <private_key_hex|public_key_hex|private_key_base64|public_key_base64>
    python3 - "$1" "$2" "$3" "$4" <<'PY'
import json, sys
path, peer, side, field = sys.argv[1:5]
with open(path, encoding="utf-8") as handle:
    doc = json.load(handle)
print(doc[peer][side][field])
PY
}

manifest_psk() {
    # manifest_psk <json> <a|b> <base64|hex>
    python3 - "$1" "$2" "$3" <<'PY'
import json, sys
path, peer, form = sys.argv[1:4]
with open(path, encoding="utf-8") as handle:
    doc = json.load(handle)
print(doc[peer]["preshared_key_base64" if form == "base64" else "preshared_key_hex"])
PY
}

start_responder() {
    # start_responder <ns> <marker> <pidfile>
    local ns="$1" marker="$2" pidfile="$3"
    ip netns exec "$ns" nohup python3 - "$DESTINATION" "$RESPONDER_PORT" "$marker" \
        >"$DIR/responder-${marker}.log" 2>&1 <<'PY' &
import http.server, sys

address, port, marker = sys.argv[1], int(sys.argv[2]), sys.argv[3]


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("%s\n" % marker).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


http.server.HTTPServer((address, port), Handler).serve_forever()
PY
    echo $! >"$pidfile"
}

start_reference() {
    # start_reference <ns> <iface> <pidfile> <log>
    local ns="$1" iface="$2" pidfile="$3" log="$4" pid
    ip netns exec "$ns" env LOG_LEVEL=error nohup "$REF_BIN" -f "$iface" >"$log" 2>&1 &
    pid=$!
    echo "$pid" >"$pidfile"
    local sock="/var/run/amneziawg/${iface}.sock" _
    for _ in $(seq 1 200); do
        if [[ -S "$sock" ]] && ip -n "$ns" link show dev "$iface" >/dev/null 2>&1; then
            return 0
        fi
        kill -0 "$pid" 2>/dev/null || fail "reference $iface died while starting (see $log)"
        sleep 0.05
    done
    fail "reference $iface did not create its UAPI socket/interface"
}

uapi_set() {
    # uapi_set <iface> <uapi-body-file>
    python3 - "/var/run/amneziawg/$1.sock" "$2" <<'PY'
import socket, sys

path, body_path = sys.argv[1], sys.argv[2]
with open(body_path, "rb") as handle:
    config = handle.read().rstrip(b"\n")
sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.settimeout(2)
sock.connect(path)
# UAPI: a `set=1` header, the key/value lines, then a blank line terminator.
sock.sendall(b"set=1\n" + config + b"\n\n")
data = bytearray()
while b"\n\n" not in data:
    part = sock.recv(65536)
    if not part:
        break
    data.extend(part)
sock.close()
if b"errno=0\n\n" not in data:
    sys.stderr.write("UAPI set failed: %s\n" % data.decode("utf-8", "replace"))
    sys.exit(1)
PY
}

write_uapi() {
    # write_uapi <path> <private hex> <peer public hex> <allowed ips, one per UAPI line> <port>
    #             <params flavour> [endpoint] [keepalive] [preshared hex]
    # A server allows the client's tunnel address; a client allows the
    # destinations it must send through the tunnel. The preshared key must
    # match the payload: a client that carries PresharedKey against a peer
    # without it completes the handshake exchange but cannot decrypt the
    # response, so it reports a handshake that never settles.
    local path="$1" priv="$2" pub="$3" allowed="$4" port="$5" flavour="$6"
    local endpoint="${7:-}" keepalive="${8:-0}" psk="${9:-}"
    local jc jmin jmax s1 s2 s3 s4 h1 h2 h3 h4 i1 i2 i3 i4 i5
    if [[ "$flavour" == "a" ]]; then
        jc=4; jmin=40; jmax=80; s1=15; s2=16; s3=17; s4=18
        h1=1001; h2=1002; h3=1003; h4=1004
        i1='<r 8><t>'; i2='<rd 6>'; i3='<rc 6>'; i4='<b 0x01020304>'; i5='<r 4><rc 4>'
    else
        jc=5; jmin=50; jmax=90; s1=21; s2=22; s3=23; s4=24
        h1=2001; h2=2002; h3=2003; h4=2004
        i1='<rd 8>'; i2='<r 6><rc 2>'; i3='<b 0x0a0b0c0d>'; i4='<rc 5>'; i5='<r 3><t>'
    fi
    cat >"$path" <<EOF
private_key=$priv
listen_port=$port
replace_peers=true
jc=$jc
jmin=$jmin
jmax=$jmax
s1=$s1
s2=$s2
s3=$s3
s4=$s4
h1=$h1
h2=$h2
h3=$h3
h4=$h4
i1=$i1
i2=$i2
i3=$i3
i4=$i4
i5=$i5
public_key=$pub
replace_allowed_ips=true
persistent_keepalive_interval=$keepalive
EOF
    # One UAPI line per allowed address: the reference peer rejects a
    # comma-separated list on a single line (EINVAL).
    local entry
    for entry in ${allowed//,/ }; do
        printf "allowed_ip=%s\n" "$entry" >>"$path"
    done
    if [[ -n "$psk" ]]; then
        printf "preshared_key=%s\n" "$psk" >>"$path"
    fi
    if [[ -n "$endpoint" ]]; then
        printf "endpoint=%s\n" "$endpoint" >>"$path"
    fi
    chmod 0600 "$path"
}

write_payload() {
    # write_payload <out> <label> <description> <client priv b64> <server pub b64> <psk b64>
    #               <client ip> <endpoint> <flavour>
    local out="$1" label="$2" description="$3" priv="$4" pub="$5" psk="$6"
    local client_ip="$7" endpoint="$8" flavour="$9"
    local jc jmin jmax s1 s2 s3 s4 h1 h2 h3 h4 i1 i2 i3 i4 i5
    if [[ "$flavour" == "a" ]]; then
        jc=4; jmin=40; jmax=80; s1=15; s2=16; s3=17; s4=18
        h1=1001; h2=1002; h3=1003; h4=1004
        i1='<r 8><t>'; i2='<rd 6>'; i3='<rc 6>'; i4='<b 0x01020304>'; i5='<r 4><rc 4>'
    else
        jc=5; jmin=50; jmax=90; s1=21; s2=22; s3=23; s4=24
        h1=2001; h2=2002; h3=2003; h4=2004
        i1='<rd 8>'; i2='<r 6><rc 2>'; i3='<b 0x0a0b0c0d>'; i4='<rc 5>'; i5='<r 3><t>'
    fi
    W67_LABEL="$label" W67_DESCRIPTION="$description" \
    W67_PRIV="$priv" W67_PUB="$pub" W67_PSK="$psk" \
    W67_ADDR="$client_ip" W67_ENDPOINT="$endpoint" W67_ALLOWED="$PAYLOAD_ALLOWED_IPS" \
    W67_JC="$jc" W67_JMIN="$jmin" W67_JMAX="$jmax" \
    W67_S1="$s1" W67_S2="$s2" W67_S3="$s3" W67_S4="$s4" \
    W67_H1="$h1" W67_H2="$h2" W67_H3="$h3" W67_H4="$h4" \
    W67_I1="$i1" W67_I2="$i2" W67_I3="$i3" W67_I4="$i4" W67_I5="$i5" \
    python3 - "$out" <<'PY'
import base64, json, os, sys, zlib

env = os.environ
ini = """[Interface]
PrivateKey = {priv}
Address = {addr}
MTU = 1380
Jc = {jc}
Jmin = {jmin}
Jmax = {jmax}
S1 = {s1}
S2 = {s2}
S3 = {s3}
S4 = {s4}
H1 = {h1}
H2 = {h2}
H3 = {h3}
H4 = {h4}
I1 = {i1}
I2 = {i2}
I3 = {i3}
I4 = {i4}
I5 = {i5}

[Peer]
PublicKey = {pub}
PresharedKey = {psk}
Endpoint = {endpoint}
AllowedIPs = {allowed}
PersistentKeepalive = 1
""".format(
    priv=env["W67_PRIV"], addr=env["W67_ADDR"], pub=env["W67_PUB"],
    psk=env["W67_PSK"], endpoint=env["W67_ENDPOINT"],
    allowed=env["W67_ALLOWED"], jc=env["W67_JC"], jmin=env["W67_JMIN"],
    jmax=env["W67_JMAX"], s1=env["W67_S1"], s2=env["W67_S2"],
    s3=env["W67_S3"], s4=env["W67_S4"], h1=env["W67_H1"], h2=env["W67_H2"],
    h3=env["W67_H3"], h4=env["W67_H4"], i1=env["W67_I1"], i2=env["W67_I2"],
    i3=env["W67_I3"], i4=env["W67_I4"], i5=env["W67_I5"],
)

document = {
    "description": env["W67_DESCRIPTION"],
    "hostName": env["W67_LABEL"],
    "defaultContainer": "amnezia-awg2",
    "containers": [
        {
            "container": "amnezia-awg2",
            "awg": {"last_config": json.dumps({"config": ini})},
        }
    ],
}
raw = json.dumps(document).encode()
# qCompress-compatible framing: 4-byte big-endian size + zlib stream.
framed = len(raw).to_bytes(4, "big") + zlib.compress(raw, 9)
with open(sys.argv[1], "w", encoding="utf-8") as handle:
    handle.write("vpn://" + base64.urlsafe_b64encode(framed).decode().rstrip("=") + "\n")
PY
}

setup_peer() {
    # setup_peer <flavour a|b>
    local flavour="$1"
    local ns veth_host veth_ns host_ip peer_ip port tun_peer client_ip iface marker
    if [[ "$flavour" == "a" ]]; then
        ns="$NS_A"; veth_host="$HOST_VETH_A"; veth_ns="$NS_VETH_A"; host_ip="$HOST_IP_A"
        peer_ip="$PEER_IP_A"; port="$ENDPOINT_PORT_A"; tun_peer="$TUN_PEER_A"
        client_ip="$TUN_CLIENT_A"; iface="$AWG_A"; marker="peer-A"
    else
        ns="$NS_B"; veth_host="$HOST_VETH_B"; veth_ns="$NS_VETH_B"; host_ip="$HOST_IP_B"
        peer_ip="$PEER_IP_B"; port="$ENDPOINT_PORT_B"; tun_peer="$TUN_PEER_B"
        client_ip="$TUN_CLIENT_B"; iface="$AWG_B"; marker="peer-B"
    fi

    ip netns add "$ns" || fail "cannot create namespace $ns"
    ip -n "$ns" link set lo up
    ip link add "$veth_host" type veth peer name "$veth_ns" \
        || fail "cannot create veth pair for $ns"
    ip link set "$veth_ns" netns "$ns"
    ip addr add "$host_ip" dev "$veth_host"
    ip link set "$veth_host" up
    ip -n "$ns" addr add "$peer_ip" dev "$veth_ns"
    ip -n "$ns" link set "$veth_ns" up

    start_reference "$ns" "$iface" "$DIR/pid-$flavour" "$DIR/reference-$flavour.log"
    write_uapi "$DIR/uapi-$flavour.conf" \
        "$(manifest_field "$DIR/manifest.json" "$flavour" server private_key_hex)" \
        "$(manifest_field "$DIR/manifest.json" "$flavour" client public_key_hex)" \
        "${client_ip%/*}/32,$PAYLOAD_ALLOWED_IPS" "$port" "$flavour" "" 0 \
        "$(manifest_psk "$DIR/manifest.json" "$flavour" hex)"
    uapi_set "$iface" "$DIR/uapi-$flavour.conf" || fail "UAPI configuration failed for $flavour"
    ip -n "$ns" addr add "$tun_peer" dev "$iface"
    ip -n "$ns" link set "$iface" up
    # The responder lives on the *same* destination address in both peers; the
    # marker it returns is the only difference.
    ip -n "$ns" addr add "${DESTINATION}/32" dev lo
    # A resolved name's address is the destination of an ordinary HTTP request;
    # hand it to the responder so the marker answers by name as well.
    ip netns exec "$ns" nft -f - >"$DIR/nft-$flavour.log" 2>&1 <<NFT \
        || fail "cannot install the marker redirection in $ns"
table ip w67_marker {
    chain prerouting {
        type nat hook prerouting priority dstnat; policy accept;
        iifname "$iface" tcp dport $NAME_HTTP_PORT dnat to $DESTINATION:$RESPONDER_PORT
    }
}
NFT
    start_responder "$ns" "$marker" "$DIR/pid-responder-$flavour"
    echo "$marker" >"$DIR/expect-$flavour.txt"
}

cmd_up() {
    require_dir
    [[ -n "$REF_BIN" && -x "$REF_BIN" ]] || fail "AWG_REF_BIN must point to an executable reference peer"
    [[ -n "$KEYGEN_BIN" && -x "$KEYGEN_BIN" ]] || fail "W6_KEYGEN_BIN must point to the w6-awg-keygen helper"

    cmd_down >/dev/null 2>&1 || true

    if [[ ! -f "$DIR/manifest.json" ]]; then
        "$KEYGEN_BIN" "$DIR/manifest.json" >/dev/null || fail "key material generation failed"
        chmod 0600 "$DIR/manifest.json"
        note "synthetic key manifest created"
    else
        note "reusing the existing synthetic key manifest"
    fi

    setup_peer a
    setup_peer b

    nft -f - <<NFT || fail "cannot install the local fixture endpoint NAT"
table ip w67_endpoint_nat {
    chain output {
        type nat hook output priority -100; policy accept;
        ip daddr 10.99.11.2 udp dport 51831 dnat to 10.99.111.2:51831
        ip daddr 10.99.12.2 udp dport 51832 dnat to 10.99.112.2:51832
    }
    chain postrouting {
        type nat hook postrouting priority srcnat; policy accept;
        ip daddr 10.99.111.2 udp dport 51831 snat to 10.99.111.1
        ip daddr 10.99.112.2 udp dport 51832 snat to 10.99.112.1
    }
}
NFT

    write_payload "$DIR/payload-a.txt" "w67-peer-a" "W6.7 reference peer A" \
        "$(manifest_field "$DIR/manifest.json" a client private_key_base64)" \
        "$(manifest_field "$DIR/manifest.json" a server public_key_base64)" \
        "$(manifest_psk "$DIR/manifest.json" a base64)" \
        "$TUN_CLIENT_A" "10.99.11.2:51831" a
    write_payload "$DIR/payload-b.txt" "w67-peer-b" "W6.7 reference peer B" \
        "$(manifest_field "$DIR/manifest.json" b client private_key_base64)" \
        "$(manifest_field "$DIR/manifest.json" b server public_key_base64)" \
        "$(manifest_psk "$DIR/manifest.json" b base64)" \
        "$TUN_CLIENT_B" "10.99.12.2:51832" b

    cat >"$DIR/fixture.json" <<EOF
{
  "schema": 1,
  "destination": "$DESTINATION",
  "destination_port": $RESPONDER_PORT,
  "tunnel_subnet": "$TUNNEL_SUBNET",
  "peers": {
    "a": {"namespace": "$NS_A", "endpoint": "10.99.11.2:51831", "marker": "peer-A",
          "payload": "payload-a.txt", "label": "w67-peer-a", "client_address": "$TUN_CLIENT_A"},
    "b": {"namespace": "$NS_B", "endpoint": "10.99.12.2:51832", "marker": "peer-B",
          "payload": "payload-b.txt", "label": "w67-peer-b", "client_address": "$TUN_CLIENT_B"}
  }
}
EOF
    note "reference peers up: $NS_A, $NS_B"
    note "payloads: $DIR/payload-a.txt, $DIR/payload-b.txt"
    note "destination $DESTINATION:$RESPONDER_PORT with distinct markers peer-A/peer-B"
    note "any name fetched over HTTP through a peer answers with that peer's marker"
}

cmd_selftest() {
    require_dir
    [[ -n "$REF_BIN" && -x "$REF_BIN" ]] || fail "AWG_REF_BIN must point to an executable reference peer"
    ip netns list | grep -q "^$NS_A\b" || fail "selftest needs peer A up (run: up <dir>)"

    ip netns del "$NS_C" 2>/dev/null || true
    ip link del "$HOST_VETH_C" 2>/dev/null || true
    ip -n "$NS_A" link del "$NS_VETH_C" 2>/dev/null || true

    # A client on its own /30, linked straight into peer A: on-link, no
    # forwarding, no extra routes. Anything that fails here is the payload
    # parameters or the reference configuration, never the host.
    ip netns add "$NS_C" || fail "cannot create selftest namespace"
    ip -n "$NS_C" link set lo up
    ip link add "$HOST_VETH_C" type veth peer name "$NS_VETH_C"
    ip link set "$HOST_VETH_C" netns "$NS_C"
    ip link set "$NS_VETH_C" netns "$NS_A"
    ip -n "$NS_C" addr add 10.99.14.1/30 dev "$HOST_VETH_C"
    ip -n "$NS_C" link set "$HOST_VETH_C" up
    ip -n "$NS_A" addr add 10.99.14.2/30 dev "$NS_VETH_C"
    ip -n "$NS_A" link set "$NS_VETH_C" up

    start_reference "$NS_C" "$AWG_C" "$DIR/pid-selftest" "$DIR/reference-selftest.log"
    write_uapi "$DIR/uapi-selftest.conf" \
        "$(manifest_field "$DIR/manifest.json" a client private_key_hex)" \
        "$(manifest_field "$DIR/manifest.json" a server public_key_hex)" \
        "$TUNNEL_SUBNET" 51999 a "10.99.14.2:$ENDPOINT_PORT_A" 1 \
        "$(manifest_psk "$DIR/manifest.json" a hex)"
    uapi_set "$AWG_C" "$DIR/uapi-selftest.conf" || fail "selftest UAPI configuration failed"
    ip -n "$NS_C" addr add "$TUN_CLIENT_A" dev "$AWG_C"
    ip -n "$NS_C" link set "$AWG_C" up
    ip -n "$NS_C" route add "$TUNNEL_SUBNET" dev "$AWG_C"

    local marker out=""
    marker="$(cat "$DIR/expect-a.txt")"
    for _ in $(seq 1 40); do
        out="$(ip netns exec "$NS_C" timeout 3 python3 - "$DESTINATION" "$RESPONDER_PORT" <<'PY' 2>/dev/null
import sys, urllib.request

try:
    with urllib.request.urlopen(
            "http://%s:%s/" % (sys.argv[1], sys.argv[2]), timeout=2) as response:
        print(response.read().decode().strip())
except Exception as error:
    print("ERR:%s" % error)
PY
)"
        [[ "$out" == "$marker" ]] && break
        sleep 0.5
    done
    if [[ "$out" != "$marker" ]]; then
        echo "selftest last answer: ${out:-none}" >&2
        tail -5 "$DIR/reference-selftest.log" >&2 || true
        fail "the reference pair did not handshake with the fixture payload parameters"
    fi
    note "selftest: reference peer answered '$out' through the tunnel (payload parameters match)"
}

cmd_status() {
    local ns
    for ns in "$NS_A" "$NS_B" "$NS_C"; do
        if nspid "$ns" >/dev/null 2>&1 && ip netns list | grep -q "^$ns\b"; then
            echo "$ns: up"
            ip -n "$ns" -o link show 2>/dev/null | awk -F': ' '{print "   link " $2}' | head -4
        else
            echo "$ns: absent"
        fi
    done
}

cmd_down() {
    nft delete table ip w67_endpoint_nat 2>/dev/null || true
    kill_pidfile "$DIR/pid-selftest" 2>/dev/null || true
    kill_pidfile "$DIR/pid-responder-a" 2>/dev/null || true
    kill_pidfile "$DIR/pid-responder-b" 2>/dev/null || true
    kill_pidfile "$DIR/pid-a" 2>/dev/null || true
    kill_pidfile "$DIR/pid-b" 2>/dev/null || true
    ip netns del "$NS_C" 2>/dev/null || true
    ip netns del "$NS_A" 2>/dev/null || true
    ip netns del "$NS_B" 2>/dev/null || true
    ip link del "$HOST_VETH_C" 2>/dev/null || true
    ip link del "$HOST_VETH_A" 2>/dev/null || true
    ip link del "$HOST_VETH_B" 2>/dev/null || true
    rm -f /var/run/amneziawg/w67*.sock

    # Teardown is only complete when nothing of the fixture survives.
    local residue=""
    for ns in "$NS_A" "$NS_B" "$NS_C"; do
        ip netns list | grep -q "^$ns\b" && residue="$residue ns:$ns"
    done
    for link in "$HOST_VETH_A" "$HOST_VETH_B" "$HOST_VETH_C"; do
        ip link show "$link" >/dev/null 2>&1 && residue="$residue link:$link"
    done
    for sock in /var/run/amneziawg/w67*.sock; do
        [[ -e "$sock" ]] && residue="$residue sock:$sock"
    done
    [[ -z "$residue" ]] || fail "fixture residue after teardown:$residue"
    note "fixture torn down: no namespaces, links or sockets remain"
}

case "$MODE" in
    up) cmd_up ;;
    selftest) cmd_selftest ;;
    status) cmd_status ;;
    down) cmd_down ;;
    *) echo "usage: $0 up|selftest|status|down <private-dir>" >&2; exit 2 ;;
esac
