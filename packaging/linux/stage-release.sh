#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
#
# stage-release.sh — canonical Linux staging builder.
#
# Stages all product files into a directory tree suitable for .deb and .tar.gz.
# Called by build-release.sh; not meant to be executed directly.
#
# Usage: stage-release.sh <stage-dir> [arch]

set -Eeuo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=packaging/common/version.sh
source "$ROOT/packaging/common/version.sh"

STAGE="${1:?usage: stage-release.sh <stage-dir> [arch]}"
ARCH="${2:-$(dpkg --print-architecture 2>/dev/null || echo amd64)}"

rm -rf "$STAGE"
install -d "$STAGE/DEBIAN" \
    "$STAGE/usr/local/bin" \
    "$STAGE/usr/local/sbin" \
    "$STAGE/usr/local/libexec/kikimora/endpoint-providers" \
    "$STAGE/usr/local/libexec/kikimora/cli" \
    "$STAGE/usr/local/libexec/kikimora/leshy" \
    "$STAGE/usr/lib/systemd/system" \
    "$STAGE/usr/lib/systemd/system/leshy.service.d" \
    "$STAGE/usr/lib/tmpfiles.d" \
    "$STAGE/usr/lib/sysusers.d" \
    "$STAGE/usr/share/kikimora/leshy/domains" \
    "$STAGE/usr/share/kikimora/leshy/endpoints" \
    "$STAGE/usr/share/bash-completion/completions" \
    "$STAGE/usr/local/share/zsh/site-functions" \
    "$STAGE/usr/share/fish/vendor_completions.d" \
    "$STAGE/etc/NetworkManager/conf.d" \
    "$STAGE/usr/libexec/kikimora" \
    "$STAGE/usr/share/polkit-1/actions"

# ---- Go binaries ----
echo "  Building kikimora-core..."
(cd "$ROOT/toad" && go build -trimpath -ldflags "-s -w -X main.coreVersion=$KIKIMORA_VERSION" \
    -o "$STAGE/usr/local/bin/kikimora-core" ./cmd/kikimora-core)
chmod 755 "$STAGE/usr/local/bin/kikimora-core"

# 09G-W1.3: the pkexec first-run helper ships with every artifact — the
# service ExecStartPost needs its ACL mode, and the desktop first-run path
# invokes it through pkexec at this fixed install path.
echo "  Building kikimora-authorize-user..."
(cd "$ROOT/toad" && go build -trimpath -ldflags "-s -w -X main.helperVersion=$KIKIMORA_VERSION" \
    -o "$STAGE/usr/libexec/kikimora/kikimora-authorize-user" ./cmd/kikimora-authorize-user)
chmod 755 "$STAGE/usr/libexec/kikimora/kikimora-authorize-user"

# 09G-W1.3: the polkit action for the same helper. No GUI annotation: the
# graphical authentication dialog is provided by the desktop polkit agent.
install -m 0644 "$ROOT/linux/files/io.github.smollgreymouse.kikimora.policy" \
    "$STAGE/usr/share/polkit-1/actions/io.github.smollgreymouse.kikimora.policy"

echo "  Building kikimora-toad..."
(cd "$ROOT/toad" && go build -trimpath -ldflags "-s -w -X main.toadVersion=$KIKIMORA_VERSION" \
    -o "$STAGE/usr/local/bin/kikimora-toad" ./cmd/kikimora-toad)
chmod 755 "$STAGE/usr/local/bin/kikimora-toad"

# ---- CLI ----
install -m 0755 "$ROOT/linux/kikimora" "$STAGE/usr/local/sbin/kikimora"
ln -sfn /usr/local/sbin/kikimora "$STAGE/usr/local/bin/kk"

# ---- CLI library files ----
for cli_file in common.sh help.sh dns.sh service.sh status.sh domains.sh config.sh maintenance.sh orchestration.sh; do
    install -m 0644 "$ROOT/linux/files/kikimora-cli/$cli_file" \
        "$STAGE/usr/local/libexec/kikimora/cli/$cli_file"
done

# ---- Endpoint providers ----
for provider in static command happ; do
    if [[ -f "$ROOT/linux/files/endpoint-providers/$provider" ]]; then
        install -m 0755 "$ROOT/linux/files/endpoint-providers/$provider" \
            "$STAGE/usr/local/libexec/kikimora/endpoint-providers/$provider"
    fi
done

# ---- Leshy runtime (Go orchestration steering) ----
# The Go core owns tunnel lifecycle, endpoint policy and route parking, and
# publishes ready interfaces as "<zone>.dev" files. Steering selected traffic
# into those interfaces is Leshy's job: the binary resolves the configured
# domains and installs the kernel routes. The core unit declares
# Wants=leshy.service, so the package must ship the Leshy runtime or the
# dependency stays dangling and nothing is ever routed through the tunnels.
# The legacy bash watcher services (route-watch/health-watch) are NOT part of
# the Go runtime and are deliberately not shipped.
LESHY_BIN_SRC="${KIKIMORA_LESHY_BIN:-}"
LESHY_SRC_DIR="${KIKIMORA_LESHY_SRC:-$ROOT/../leshy}"
if [[ -z "$LESHY_BIN_SRC" ]]; then
    echo "  Building leshy from $LESHY_SRC_DIR..."
    if [[ ! -f "$LESHY_SRC_DIR/Cargo.toml" ]]; then
        echo "FAIL: Leshy sources not found at $LESHY_SRC_DIR" >&2
        echo "      Leshy is required by the kikimora package: provide a checkout" >&2
        echo "      of smollgreymouse/leshy (v0.6.0) via KIKIMORA_LESHY_SRC or a prebuilt" >&2
        echo "      binary via KIKIMORA_LESHY_BIN." >&2
        exit 1
    fi
    (cd "$LESHY_SRC_DIR" && cargo build --release)
    LESHY_BIN_SRC="$LESHY_SRC_DIR/target/release/leshy"
fi
[[ -x "$LESHY_BIN_SRC" ]] || { echo "FAIL: leshy binary not executable: $LESHY_BIN_SRC" >&2; exit 1; }
install -m 0755 "$LESHY_BIN_SRC" "$STAGE/usr/local/bin/leshy"

# Config tooling and the DNS integration helper (imperative helpers, not services).
# build-config-go was deleted by aac0bdf (one generator implementation: the core),
# but postinst and the CLI still call this legacy path - stage the same shim the
# build-config script uses.
cat > "$STAGE/usr/local/libexec/kikimora/leshy/build-config-go" <<'EOF'
#!/usr/bin/env bash
# The router configuration is generated by the core: one implementation for every install.
# This path stays because the installer, the kikimora CLI and the docs call it; it forwards
# the legacy argument order (domains directory, config path, routing.conf) to the core.
set -Eeuo pipefail
exec /usr/local/bin/kikimora-core generate-leshy "$@"
EOF
chmod 0755 "$STAGE/usr/local/libexec/kikimora/leshy/build-config-go"
install -m 0755 "$ROOT/linux/files/build-config" \
    "$STAGE/usr/local/libexec/kikimora/leshy/build-config"
install -m 0755 "$ROOT/linux/files/check-config" \
    "$STAGE/usr/local/libexec/kikimora/leshy/check-config"
install -m 0755 "$ROOT/linux/files/leshy-dns" "$STAGE/usr/local/sbin/leshy-dns"

# Leshy service unit. The canonical core unit pulls it in via Wants=.
install -m 0644 "$ROOT/linux/files/leshy.service" \
    "$STAGE/usr/lib/systemd/system/leshy.service"
# The DNS integration deliberately does not run from this drop-in: as
# ExecStartPost hooks they executed while leshy.service was still "activating",
# so leshy-dns refused with "leshy.service is not active" and the leading "-"
# hid the failure - after a cold boot the resolver switch and leshy-dns0 were
# never applied. kikimora-leshy-dns.service owns the integration instead, is
# pulled in by the core unit, and is ordered after leshy.service. The drop-in
# now only keeps Leshy ordered behind the core.
cat > "$STAGE/usr/lib/systemd/system/leshy.service.d/kikimora-dns-hooks.conf" <<'EOF'
[Unit]
After=kikimora-core.service
EOF
install -m 0644 "$ROOT/linux/files/kikimora-leshy-dns.service" \
    "$STAGE/usr/lib/systemd/system/kikimora-leshy-dns.service"

# Default Leshy configuration seeds. postinst copies them into
# /etc/kikimora/leshy only when the admin has not created their own. The
# per-role lists (primary/secondary) died with aac0bdf: the routing directory
# holds one live <role>.txt list per role now, seeded by the core, and only
# the static bypass seed remains.
install -m 0644 "$ROOT/linux/files/domains/bypass.txt" \
    "$STAGE/usr/share/kikimora/leshy/domains/bypass.txt"
for endpoint_seed in primary.txt secondary.txt; do
    install -m 0644 "$ROOT/linux/files/endpoints/$endpoint_seed" \
        "$STAGE/usr/share/kikimora/leshy/endpoints/$endpoint_seed"
done
printf 'DEFAULT_ZONE=direct\n' > "$STAGE/usr/share/kikimora/leshy/routing.conf"

# ---- System integration ----
install -m 0644 "$ROOT/linux/files/kikimora-core.service" \
    "$STAGE/usr/lib/systemd/system/kikimora-core.service"
install -m 0644 "$ROOT/linux/files/kikimora-core.tmpfiles.conf" \
    "$STAGE/usr/lib/tmpfiles.d/kikimora-core.conf"
install -m 0644 "$ROOT/linux/files/kikimora-core.sysusers.conf" \
    "$STAGE/usr/lib/sysusers.d/kikimora-core.conf"
install -m 0644 "$ROOT/linux/files/orchestration-ownership.conf" \
    "$STAGE/usr/share/kikimora/orchestration-ownership.conf"
install -m 0644 "$ROOT/VERSION" \
    "$STAGE/usr/share/kikimora/VERSION"
install -m 0644 "$ROOT/linux/files/90-kikimora-unmanaged.conf" \
    "$STAGE/etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf"

# 09G-W0.2: deterministic artifact provenance. Release artifacts identify the
# exact clean commit. Diagnostic artifacts identify the full source snapshot
# and its base commit; they deliberately omit source_sha so candidate checks
# cannot mistake a dirty snapshot for a release source.
case "${KIKIMORA_BUILD_TYPE:-release}" in
    release)
        if [[ ! "${KIKIMORA_SOURCE_SHA:-}" =~ ^[0-9a-f]{40}$ ||
              ! "${KIKIMORA_LESHY_SHA:-}" =~ ^[0-9a-f]{40}$ ]]; then
            echo "FAIL: release build-info requires 40-hex source and Leshy SHAs" >&2
            exit 1
        fi
        cat > "$STAGE/usr/share/kikimora/build-info.json" <<JSON
{
  "schema": 1,
  "version": "$KIKIMORA_VERSION",
  "build_type": "release",
  "source_sha": "$KIKIMORA_SOURCE_SHA",
  "leshy_sha": "$KIKIMORA_LESHY_SHA"
}
JSON
        ;;
    diagnostic)
        if [[ ! "${KIKIMORA_SOURCE_BASE_SHA:-}" =~ ^[0-9a-f]{40}$ ||
              ! "${KIKIMORA_SOURCE_SNAPSHOT_SHA256:-}" =~ ^[0-9a-f]{64}$ ||
              ! "${KIKIMORA_LESHY_SHA:-}" =~ ^[0-9a-f]{40}$ ]]; then
            echo "FAIL: diagnostic build-info requires base Git SHA, source snapshot SHA-256, and Leshy SHA" >&2
            exit 1
        fi
        cat > "$STAGE/usr/share/kikimora/build-info.json" <<JSON
{
  "schema": 1,
  "version": "$KIKIMORA_VERSION",
  "build_type": "diagnostic",
  "source_snapshot_sha256": "$KIKIMORA_SOURCE_SNAPSHOT_SHA256",
  "source_base_sha": "$KIKIMORA_SOURCE_BASE_SHA",
  "leshy_sha": "$KIKIMORA_LESHY_SHA"
}
JSON
        ;;
    *)
        echo "FAIL: KIKIMORA_BUILD_TYPE must be release or diagnostic" >&2
        exit 1
        ;;
esac
chmod 0644 "$STAGE/usr/share/kikimora/build-info.json"

# ---- Shell completion ----
install -m 0644 "$ROOT/linux/completions/kikimora.bash" \
    "$STAGE/usr/share/bash-completion/completions/kikimora"
install -m 0644 "$ROOT/linux/completions/_kikimora" \
    "$STAGE/usr/local/share/zsh/site-functions/_kikimora"
install -m 0644 "$ROOT/linux/completions/kikimora.fish" \
    "$STAGE/usr/share/fish/vendor_completions.d/kikimora.fish"

# ---- Desktop UI ----
# Packaging contract (roadmap P1.2):
#   KIKIMORA_REQUIRE_UI unset/0 -> headless console/runtime staging only;
#   KIKIMORA_REQUIRE_UI=1       -> KIKIMORA_UI_BIN must name an executable,
#                                  missing UI is fatal.
# The console/runtime package never auto-detects a UI build: the headless
# artifact contract is independent and must stay deterministic.
REQUIRE_UI="${KIKIMORA_REQUIRE_UI:-0}"
UI_BIN="${KIKIMORA_UI_BIN:-}"
UI_STAGED=0
if [[ "$REQUIRE_UI" == "1" ]]; then
    if [[ -z "$UI_BIN" ]]; then
        echo "FAIL: KIKIMORA_REQUIRE_UI=1 requires KIKIMORA_UI_BIN" >&2
        exit 1
    fi
    if [[ ! -x "$UI_BIN" ]]; then
        echo "FAIL: KIKIMORA_UI_BIN is not an executable: $UI_BIN" >&2
        exit 1
    fi
fi
if [[ -n "$UI_BIN" && -x "$UI_BIN" ]]; then
    install -d "$STAGE/usr/bin"
    install -m 0755 "$UI_BIN" "$STAGE/usr/bin/kikimora-ui"
    # 09G-W1.6: the system-wide /etc/xdg/autostart entry is gone — Linux
    # autostart is per-user only (~/.config/autostart/kikimora.desktop,
    # written by the UI when the operator enables it).
    install -d "$STAGE/usr/share/applications" \
        "$STAGE/usr/share/icons/hicolor/256x256/apps"
    install -m 0644 "$ROOT/desktop/resources/kikimora.png" \
        "$STAGE/usr/share/icons/hicolor/256x256/apps/kikimora.png"
    cat > "$STAGE/usr/share/applications/kikimora.desktop" <<'DESKTOP'
[Desktop Entry]
Type=Application
Name=Kikimora
Comment=Kikimora VPN client
Exec=/usr/bin/kikimora-ui
Icon=kikimora
Terminal=false
Categories=Network;VPN;
StartupNotify=true
DESKTOP
    echo "staged: kikimora-ui, desktop entry, icon (no system autostart)"
    UI_STAGED=1
else
    if [[ "$REQUIRE_UI" == "1" ]]; then
        echo "FAIL: KIKIMORA_REQUIRE_UI=1 but the UI was not staged" >&2
        exit 1
    fi
    echo "staged: no desktop UI (set KIKIMORA_UI_BIN to include it)"
fi

# ---- DEBIAN control file ----
# The headless console/runtime artifact carries no Qt relationships. When the
# UI payload is staged, the Qt runtime moves from Recommends into the exact
# Depends set of roadmap P1.2: the desktop client is part of the product, not
# an optional extra.
# 09G-W1.3: the pkexec first-run helper ships with every artifact — the
# service ExecStartPost needs its ACL mode — so pkexec+acl are runtime
# dependencies of any artifact carrying the helper.
DEPENDS="bash, iproute2, systemd, openconnect, network-manager, bind9-dnsutils, python3, pkexec, acl"
RECOMMENDS="gnome-shell-extension-appindicator, libqt6svg6"
DESCRIPTION_LINES="Kikimora provides a versioned local control API, the kk console client,
 and independently supervised AmneziaWG, Xray (VLESS/REALITY), and
 OpenConnect Toad processes. The optional Qt UI is packaged separately."
if [[ "$UI_STAGED" == "1" ]]; then
    DEPENDS="$DEPENDS, libqt6core6t64 | libqt6core6, libqt6gui6t64 | libqt6gui6, libqt6network6t64 | libqt6network6, libqt6qml6 | libqt6qml6t64, libqt6quick6 | libqt6quick6t64, libqt6quickcontrols2-6 | libqt6quickcontrols2-6t64, libqt6widgets6t64 | libqt6widgets6"
    RECOMMENDS="gnome-shell-extension-appindicator"
    DESCRIPTION_LINES="Kikimora provides a versioned local control API, the kk console client,
 and independently supervised AmneziaWG, Xray (VLESS/REALITY), and
 OpenConnect Toad processes. This build includes the Qt desktop client
 with the tray, the Home/Settings window and the session autostart."
fi
cat > "$STAGE/DEBIAN/control" <<EOF
Package: kikimora
Version: $KIKIMORA_VERSION
Section: net
Priority: optional
Architecture: $ARCH
Maintainer: Kikimora maintainers
Depends: $DEPENDS
Recommends: $RECOMMENDS
Description: Kikimora console VPN control plane and managed Toad runtime
 $DESCRIPTION_LINES
EOF

# ---- DEBIAN prerm ----
cat > "$STAGE/DEBIAN/prerm" <<'PRERM'
#!/bin/sh
set -e

case "${1:-}" in
    upgrade)
        # Preserve whether the installed service was actually running. Fresh
        # installs remain inert, while an active runtime is restarted only as
        # part of an explicit package upgrade.
        if command -v systemctl >/dev/null 2>&1 &&
           systemctl is-active --quiet kikimora-core.service; then
            install -d -o root -g root -m 0755 /run/kikimora-package
            : > /run/kikimora-package/restart-after-upgrade
            # The stop must be transient: the marker is on BEFORE the daemon
            # receives SIGTERM, so it keeps its fail-closed parks instead of
            # releasing the network, and ExecStopPost clears the marker right
            # after the daemon made that decision. Touching it only in postinst
            # left a stale marker that turned the next ordinary stop into an
            # orphaned fail-closed stop (independent re-audit, 2026-10-28).
            mkdir -p /run/kikimora
            touch /run/kikimora/core-restart.pending
            systemctl stop kikimora-core.service
        fi
        ;;
    remove|deconfigure)
        if command -v systemctl >/dev/null 2>&1; then
            # A removal stop releases the network on purpose; no marker.
            systemctl stop kikimora-core.service 2>/dev/null || true
            systemctl disable kikimora-core.service 2>/dev/null || true
            systemctl stop leshy.service 2>/dev/null || true
            systemctl disable leshy.service 2>/dev/null || true
        fi
        ;;
esac

exit 0
PRERM
chmod 0755 "$STAGE/DEBIAN/prerm"

# ---- DEBIAN postinst ----
cat > "$STAGE/DEBIAN/postinst" <<'POSTINST'
#!/bin/sh
set -e

# Create the service group before assigning group-owned paths.
if command -v systemd-sysusers >/dev/null 2>&1; then
    systemd-sysusers /usr/lib/sysusers.d/kikimora-core.conf 2>/dev/null || true
fi

# Create required directories without making secrets world-readable.
install -d -o root -g root -m 0755 /etc/kikimora
install -d -o root -g root -m 0755 /etc/kikimora/leshy
install -d -o root -g kikimora -m 0750 /etc/kikimora/toads
install -d -o root -g root -m 0700 /etc/kikimora/secrets
# 09G-W1.3: the root-owned operator registry (per-uid authorization
# entries written by the pkexec helper). Fresh installs stay network-inert:
# the core is not auto-started here.
install -d -o root -g root -m 0755 /etc/kikimora/operators.d

# Install default ownership config only when missing (preserve admin edits).
if [ ! -f /etc/kikimora/leshy/orchestration-ownership.conf ]; then
    cp /usr/share/kikimora/orchestration-ownership.conf \
       /etc/kikimora/leshy/orchestration-ownership.conf
    chmod 0644 /etc/kikimora/leshy/orchestration-ownership.conf
fi

# Leshy runtime configuration: seed defaults and generate config.toml only
# when missing, so admin domain lists and generated zones survive upgrades.
# Generation failure is non-fatal: the core keeps running, traffic steering
# stays disabled until the config is repaired.
install -d -o root -g root -m 0755 /etc/kikimora/leshy/domains
install -d -o root -g root -m 0755 /etc/kikimora/leshy/endpoints
# Only seeds the package actually stages (aac0bdf dropped the static
# per-role lists): copying a missing seed under set -e left the package
# unconfigured on every fresh install.
for seed in bypass.txt; do
    if [ -f "/usr/share/kikimora/leshy/domains/$seed" ] && [ ! -f "/etc/kikimora/leshy/domains/$seed" ]; then
        cp "/usr/share/kikimora/leshy/domains/$seed" "/etc/kikimora/leshy/domains/$seed"
        chmod 0644 "/etc/kikimora/leshy/domains/$seed"
    fi
done
for seed in primary.txt secondary.txt; do
    if [ -f "/usr/share/kikimora/leshy/endpoints/$seed" ] && [ ! -f "/etc/kikimora/leshy/endpoints/$seed" ]; then
        cp "/usr/share/kikimora/leshy/endpoints/$seed" "/etc/kikimora/leshy/endpoints/$seed"
        chmod 0644 "/etc/kikimora/leshy/endpoints/$seed"
    fi
done
if [ ! -f /etc/kikimora/leshy/routing.conf ]; then
    cp /usr/share/kikimora/leshy/routing.conf /etc/kikimora/leshy/routing.conf
    chmod 0644 /etc/kikimora/leshy/routing.conf
fi
if [ ! -f /etc/kikimora/leshy/config.toml ]; then
    if ! /usr/local/libexec/kikimora/leshy/build-config-go \
        /etc/kikimora/leshy/domains \
        /etc/kikimora/leshy/config.toml \
        /etc/kikimora/leshy/routing.conf >/dev/null 2>&1; then
        echo "kikimora: warning: Leshy config generation failed; traffic steering stays disabled" >&2
        rm -f /etc/kikimora/leshy/config.toml
    fi
fi

if command -v systemd-tmpfiles >/dev/null 2>&1; then
    systemd-tmpfiles --create 2>/dev/null || true
fi
if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload 2>/dev/null || true
    if [ -f /run/kikimora-package/restart-after-upgrade ]; then
        rm -f /run/kikimora-package/restart-after-upgrade
        rmdir /run/kikimora-package 2>/dev/null || true
        # The upgrade stop was already transient (prerm set the marker before
        # SIGTERM, ExecStopPost cleared it once the daemon acted). A plain
        # start has nothing to preserve — but the service MUST be started:
        # without this the upgrade leaves the VPN stopped and the fail-closed
        # parks black-hole the VPN subnets with no daemon to lift them
        # (regression in 6002056, found by the third audit).
        systemctl start kikimora-core.service
    fi
fi

# 09G-W1.3: the old group-based remediation message is gone — desktop users
# authorize themselves in-session through pkexec
# /usr/libexec/kikimora/kikimora-authorize-user --authorize-current-user.

exit 0
POSTINST
chmod 0755 "$STAGE/DEBIAN/postinst"

# ---- DEBIAN postrm ----
cat > "$STAGE/DEBIAN/postrm" <<'POSTRM'
#!/bin/sh
set -e

case "${1:-}" in
    upgrade)
        # Debian runs the old package's postrm upgrade before the new package's
        # postinst. Keep the marker so the new postinst can restart only a
        # service that was active before the upgrade.
        ;;
    failed-upgrade|abort-upgrade)
        if [ -f /run/kikimora-package/restart-after-upgrade ] &&
           command -v systemctl >/dev/null 2>&1; then
            systemctl daemon-reload 2>/dev/null || true
            mkdir -p /run/kikimora
            touch /run/kikimora/core-restart.pending
            systemctl restart kikimora-core.service 2>/dev/null || true
        fi
        rm -f /run/kikimora-package/restart-after-upgrade 2>/dev/null || true
        rmdir /run/kikimora-package 2>/dev/null || true
        ;;
    purge)
        # Purge all Kikimora-owned state, including operator configs, VPN
        # profiles, secrets, and the generated router configuration. A plain
        # remove preserves /etc/kikimora; an explicit purge requests a clean
        # reinstall with no retained Kikimora data.
        rm -rf /var/lib/kikimora
        rm -rf /etc/kikimora
        rm -rf /run/kikimora
        rm -f /run/kikimora-package/restart-after-upgrade 2>/dev/null || true
        rmdir /run/kikimora-package 2>/dev/null || true
        ;;
    *)
        rm -f /run/kikimora-package/restart-after-upgrade 2>/dev/null || true
        rmdir /run/kikimora-package 2>/dev/null || true
        ;;
esac

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload 2>/dev/null || true
fi

exit 0
POSTRM
chmod 0755 "$STAGE/DEBIAN/postrm"

echo "  Staged: $STAGE"
