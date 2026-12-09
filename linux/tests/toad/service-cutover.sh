#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# service-cutover.sh — verify service/ownership/cutover contract for
# canonical packaging, not implementation details of wrapper scripts.
#
# The canonical staging builder is packaging/linux/build-release.sh.
# linux/package.sh and desktop/packaging/build-release.sh are thin
# wrappers that delegate to it. We test the delegation contract and
# the payload content through the canonical .deb artifact.

set -Eeuo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)"
SERVICE="$ROOT/linux/files/kikimora-core.service"
OWNERSHIP="$ROOT/linux/files/orchestration-ownership.conf"
PACKAGE_WRAPPER="$ROOT/linux/package.sh"
DESKTOP_WRAPPER="$ROOT/desktop/packaging/build-release.sh"
CANONICAL_BUILDER="$ROOT/packaging/linux/build-release.sh"
STAGE_SCRIPT="$ROOT/packaging/linux/stage-release.sh"
PROVIDERS_DIR="$ROOT/linux/files/endpoint-providers"
RUNNER="$ROOT/linux/tests/toad/run-isolated.sh"
ROOTLESS_RUNNER="$ROOT/linux/tests/toad/run-rootless.sh"
ROOTLESS_PROBE="$ROOT/linux/tests/toad/rootless-netns-probe.sh"
PRIVILEGED_RUNNER="$ROOT/run-privileged-gates.sh"
LEGACY_RECONCILE="$ROOT/linux/files/reconcile"
LEGACY_LIFECYCLE="$ROOT/linux/files/route-lifecycle"
LEGACY_WATCH="$ROOT/linux/files/route-watch"
NM_UNMANAGED="$ROOT/linux/files/90-kikimora-unmanaged.conf"
CLI_ORCHESTRATION="$ROOT/linux/files/kikimora-cli/orchestration.sh"
CLI_SERVICE="$ROOT/linux/files/kikimora-cli/service.sh"
ORCHESTRATION_CUTOVER="$ROOT/linux/tests/toad/orchestration-cutover.sh"
LESHY_DNS_UNIT="$ROOT/linux/files/kikimora-leshy-dns.service"
ROUTE_CLEANUP_DROPIN="$ROOT/linux/files/route-cleanup.conf"
INSTALLER="$ROOT/linux/install.sh"

# ===========================================================================
# Section 1: Service unit file contract
# ===========================================================================
echo "=== Section 1: Service unit file contract ==="

grep -Fxq 'Type=simple' "$SERVICE"
grep -Fxq 'User=root' "$SERVICE"
grep -Fxq 'Group=kikimora' "$SERVICE"
grep -Fxq 'RuntimeDirectory=kikimora' "$SERVICE"
grep -Fxq 'RuntimeDirectoryMode=0750' "$SERVICE"
grep -Eq '^StateDirectory=([^[:space:]]+[[:space:]]+)*kikimora/core([[:space:]]|$)' "$SERVICE"
grep -Eq '^StateDirectory=([^[:space:]]+[[:space:]]+)*kikimora/toads([[:space:]]|$)' "$SERVICE"
grep -Fxq 'StateDirectoryMode=0750' "$SERVICE"
grep -Fq -- '--state-dir /var/lib/kikimora/core' "$SERVICE"
grep -Fxq 'UMask=0007' "$SERVICE"
grep -Fxq 'CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW' "$SERVICE"
grep -Fxq 'AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW' "$SERVICE"
grep -Fxq 'NoNewPrivileges=yes' "$SERVICE"
grep -Fq -- '--ownership-config /etc/kikimora/leshy/orchestration-ownership.conf' "$SERVICE"
if grep -Fq -- '--legacy-vpn-config' "$SERVICE"; then
    echo "ERROR: canonical core service must not require legacy vpn.conf" >&2
    exit 1
fi
grep -Fq -- '--endpoint-provider-dir /usr/local/libexec/kikimora/endpoint-providers' "$SERVICE"
grep -Fq -- '--leshy-publication-dir /run/kikimora/leshy/vpn' "$SERVICE"
if grep -q '^Type=notify$' "$SERVICE"; then
    echo "ERROR: service must not use Type=notify" >&2
    exit 1
fi
exec_start_post_count="$(grep -Ec '^ExecStartPost=' "$SERVICE" || true)"
if [[ "$exec_start_post_count" != "2" ]]; then
    echo "ERROR: service must have exactly the authorization and startup-barrier ExecStartPost hooks" >&2
    exit 1
fi
if ! grep -Fxq 'ExecStartPost=/usr/libexec/kikimora/kikimora-authorize-user --apply-runtime-acl --wait-ms 10000' "$SERVICE"; then
    echo "ERROR: service must apply the operator ACL during startup" >&2
    exit 1
fi
if ! grep -Fxq 'ExecStartPost=/usr/local/bin/kikimora-core wait-startup-barrier --timeout=75s' "$SERVICE"; then
    echo "ERROR: service must wait for the startup authority barrier" >&2
    exit 1
fi
echo "  Service unit contract: OK"

# ===========================================================================
# Section 1b: Leshy DNS integration unit contract
#
# The resolver switch and leshy-dns0 must be restored by systemd after a cold
# boot. While the hooks lived in an ExecStartPost of leshy.service they ran
# with the unit still "activating", so leshy-dns refused with "leshy.service is
# not active" and the leading "-" of that ExecStartPost hid the failure: after
# every reboot the DNS integration stayed disabled until an operator ran
# leshy-dns enable. The integration now owns a dedicated unit that is ordered
# after leshy.service and is pulled in by it.
# ===========================================================================
echo "=== Section 1b: Leshy DNS integration unit contract ==="

if ! grep -Fxq 'Type=oneshot' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must be a oneshot unit" >&2
    exit 1
fi
if ! grep -Fxq 'After=leshy.service' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must start after leshy.service" >&2
    exit 1
fi
if ! grep -Fxq 'PartOf=leshy.service' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must follow leshy.service restart/stop" >&2
    exit 1
fi
if ! grep -Fxq 'WantedBy=leshy.service' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must be pulled in by leshy.service" >&2
    exit 1
fi
if ! grep -Fq 'ExecStopPost=-/usr/local/sbin/leshy-dns suspend' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must suspend the integration on stop" >&2
    exit 1
fi
if ! grep -Eq "^ExecStart=/bin/sh -c '.*leshy-dns resume" "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must restore the opt-in integration" >&2
    exit 1
fi
if grep -Eq '^[A-Za-z][A-Za-z]*=.*leshy-dns enable' "$LESHY_DNS_UNIT"; then
    echo "ERROR: kikimora-leshy-dns.service must not enable system DNS on its own" >&2
    exit 1
fi
if grep -Eq '^[A-Za-z][A-Za-z]*=.*leshy-dns' "$ROUTE_CLEANUP_DROPIN"; then
    echo "ERROR: route-cleanup drop-in still owns leshy-dns hooks" >&2
    exit 1
fi
if grep -q '^ExecStartPost=' "$ROUTE_CLEANUP_DROPIN"; then
    echo "ERROR: the route-cleanup drop-in must not run DNS hooks from ExecStartPost" >&2
    exit 1
fi
# shellcheck disable=SC2016  # grepping install.sh for the literal expansion
if ! grep -Fq 'install_managed_file "${FILES_DIR}/kikimora-leshy-dns.service" "$LESHY_DNS_UNIT" 0644' "$INSTALLER"; then
    echo "ERROR: install.sh does not install kikimora-leshy-dns.service" >&2
    exit 1
fi
if ! grep -Fq 'Wants=leshy.service kikimora-leshy-dns.service' "$SERVICE"; then
    echo "ERROR: kikimora-core.service must pull kikimora-leshy-dns.service into the boot transaction" >&2
    exit 1
fi
echo "  Leshy DNS integration unit contract: OK"

# ===========================================================================
# Section 2: Ownership config contract
# ===========================================================================
echo "=== Section 2: Ownership config contract ==="

# The product runtime is Go-only: the shipped template owns routing, tunnels
# and endpoints so desired-state restore and bounded automatic recovery work
# out of the box (audit 2026-10-28 switched the default from legacy/external).
grep -Fxq 'routing_owner = "go"' "$OWNERSHIP"
grep -Fxq 'tunnel_owner = "go"' "$OWNERSHIP"
grep -Fxq 'endpoint_owner = "go"' "$OWNERSHIP"
echo "  Ownership config: OK"

# ===========================================================================
# Section 3: Wrapper delegation contract
#
# linux/package.sh and desktop/packaging/build-release.sh must delegate
# to the canonical packaging/linux/build-release.sh — they should not
# contain their own payload-install logic.
# ===========================================================================
echo "=== Section 3: Wrapper delegation contract ==="

# linux/package.sh delegates to canonical builder
if ! grep -Fq 'packaging/linux/build-release.sh' "$PACKAGE_WRAPPER"; then
    echo "ERROR: linux/package.sh does not delegate to canonical builder" >&2
    exit 1
fi
if grep -Fq 'install -m' "$PACKAGE_WRAPPER"; then
    echo "ERROR: linux/package.sh contains payload-install logic (wrapper should only delegate)" >&2
    exit 1
fi
if grep -Fq 'kikimora-core.service' "$PACKAGE_WRAPPER"; then
    echo "WARNING: linux/package.sh references kikimora-core.service directly" >&2
    echo "  (wrapper should delegate; this is informational)" >&2
fi
echo "  linux/package.sh: delegates to canonical builder"

# desktop/packaging/build-release.sh delegates to canonical builder
if ! grep -Fq 'packaging/linux/build-release.sh' "$DESKTOP_WRAPPER"; then
    echo "ERROR: desktop/packaging/build-release.sh does not delegate to canonical builder" >&2
    exit 1
fi
if grep -Fq 'install -m' "$DESKTOP_WRAPPER"; then
    echo "ERROR: desktop/packaging/build-release.sh contains payload-install logic" >&2
    exit 1
fi
echo "  desktop/packaging/build-release.sh: delegates to canonical builder"

# Canonical builder exists and sources stage-release.sh
if [[ ! -x "$CANONICAL_BUILDER" ]]; then
    echo "ERROR: canonical builder not executable: $CANONICAL_BUILDER" >&2
    exit 1
fi
if [[ ! -x "$STAGE_SCRIPT" ]]; then
    echo "ERROR: stage-release.sh not executable: $STAGE_SCRIPT" >&2
    exit 1
fi
echo "  Canonical builder: exists and executable"

# ===========================================================================
# Section 4: Endpoint providers exist and are executable
# ===========================================================================
echo "=== Section 4: Endpoint providers ==="

for provider in static command happ; do
    if [[ ! -x "$PROVIDERS_DIR/$provider" ]]; then
        echo "ERROR: endpoint provider $provider not found or not executable" >&2
        exit 1
    fi
done
echo "  Endpoint providers: OK"

# ===========================================================================
# Section 5: CLI orchestration and cutover
# ===========================================================================
echo "=== Section 5: CLI orchestration and cutover ==="

grep -Fq 'orchestration) cmd_orchestration' "$ROOT/linux/kikimora"
grep -Fq 'retire-legacy' "$CLI_ORCHESTRATION"
grep -Fq 'orch_core_service_action' "$CLI_SERVICE"

if [[ ! -x "$ORCHESTRATION_CUTOVER" ]]; then
    echo "ERROR: orchestration-cutover.sh not executable" >&2
    exit 1
fi
echo "  CLI orchestration and cutover: OK"

# ===========================================================================
# Section 6: Legacy lifecycle scripts contain Go ownership references
# ===========================================================================
echo "=== Section 6: Legacy lifecycle scripts ==="

grep -Fq 'Go owns tunnel lifecycle' "$LEGACY_RECONCILE"
grep -Fq 'Go owns route/tunnel lifecycle' "$LEGACY_LIFECYCLE"
grep -Fq 'Go owns orchestration' "$LEGACY_WATCH"
echo "  Legacy lifecycle scripts: OK"

# ===========================================================================
# Section 7: NetworkManager unmanaged devices
# ===========================================================================
echo "=== Section 7: NetworkManager unmanaged devices ==="

grep -Fxq '[keyfile]' "$NM_UNMANAGED"
grep -Fxq 'unmanaged-devices=interface-name:kk-*' "$NM_UNMANAGED"
echo "  NetworkManager config: OK"

# ===========================================================================
# Section 8: Run-isolated runner contract
# ===========================================================================
echo "=== Section 8: Run-isolated runner contract ==="

grep -Fq 'flock 9' "$RUNNER"
grep -Fq 'build_inputs_hash' "$RUNNER"
grep -Fq 'reference_inputs_hash' "$RUNNER"
grep -Fq 'build_go_binary' "$RUNNER"
grep -Fq '.inputs' "$RUNNER"
grep -Fq 'build-only' "$RUNNER"
if grep -Eq '(^|[[:space:]])sudo([[:space:]]|$)' "$RUNNER"; then
    echo "ERROR: run-isolated.sh must not self-elevate with sudo" >&2
    exit 1
fi
[[ -x "$ROOTLESS_RUNNER" ]] || { echo "ERROR: rootless runner missing or not executable" >&2; exit 1; }
[[ -x "$ROOTLESS_PROBE" ]] || { echo "ERROR: rootless capability probe missing or not executable" >&2; exit 1; }
[[ -x "$PRIVILEGED_RUNNER" ]] || { echo "ERROR: privileged gate runner missing or not executable" >&2; exit 1; }

# shellcheck disable=SC2016  # the literal usage banner is what the runner must print
grep -Fq 'usage: $0 <model|probe>' "$ROOTLESS_RUNNER"
grep -Fq 'model suite: PASS' "$ROOTLESS_RUNNER"
grep -Fq 'rootless-netns-probe.sh' "$ROOTLESS_RUNNER"
if grep -Eq 'route-parking|multi-toad|orchestration-acceptance|xray-interop' "$ROOTLESS_RUNNER"; then
    echo "ERROR: rootless runner must not expose authoritative kernel/network gates" >&2
    exit 1
fi
grep -Fq 'UNSUPPORTED_EXIT=77' "$ROOTLESS_PROBE"

grep -Fq 'run-isolated.sh" build-only' "$PRIVILEGED_RUNNER"
# shellcheck disable=SC2016  # literal text grep
grep -Fq 'KIKIMORA_TOAD_BUILD_DIR="$BUILD_DIR"' "$PRIVILEGED_RUNNER"
grep -Fq 'snapshot_host' "$PRIVILEGED_RUNNER"
grep -Fq 'host state unchanged: PASS' "$PRIVILEGED_RUNNER"
grep -Fq '"route-parking" "route-parking"' "$PRIVILEGED_RUNNER"
grep -Fq '"multi-toad" "multi-toad"' "$PRIVILEGED_RUNNER"
grep -Fq '"orchestration-acceptance" "orchestration-acceptance"' "$PRIVILEGED_RUNNER"
grep -Fq '"xray-interop" "xray-interop"' "$PRIVILEGED_RUNNER"

# Runner must use cached build helpers, not raw go build for core/toad
# shellcheck disable=SC2016  # literal text grep
if grep -Fq 'go build -o "$BUILD_DIR/kikimora-toad"' "$RUNNER"; then
    echo "ERROR: runner must use cached build helper for kikimora-toad" >&2
    exit 1
fi
# shellcheck disable=SC2016  # literal text grep
if grep -Fq 'go build -o "$BUILD_DIR/kikimora-core"' "$RUNNER"; then
    echo "ERROR: runner must use cached build helper for kikimora-core" >&2
    exit 1
fi
echo "  Runner split contract: model/probe rootless + privileged kernel gates: OK"

# ===========================================================================
# Section 9: systemd-analyze verify (optional, requires installed binaries)
# ===========================================================================
echo "=== Section 9: systemd-analyze verify ==="

if command -v systemd-analyze >/dev/null 2>&1 && [[ -x /usr/local/bin/kikimora-core ]]; then
    systemd-analyze verify "$SERVICE"
    echo "  systemd-analyze verify: OK"
else
    echo "  systemd-analyze verify: skipped (binaries not installed on host)"
fi

# ===========================================================================
# Done
# ===========================================================================
echo ""
echo "=== ALL SERVICE/CUTOVER CONTRACT TESTS PASSED ==="
exit 0
