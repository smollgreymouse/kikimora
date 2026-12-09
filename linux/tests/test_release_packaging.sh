#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# Static contract for the chapter-08 canonical Linux console/runtime package.
set -Eeuo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
ARCH="${KIKIMORA_ARCH:-$(dpkg --print-architecture 2>/dev/null || echo amd64)}"
VERSION="$(tr -d '[:space:]' < "$ROOT/VERSION")"

echo "==> building chapter-08 console package"
# The console contract is unconditional: an operator KIKIMORA_UI_BIN must not
# leak the desktop payload into the artifact this test pins.
unset KIKIMORA_UI_BIN
KIKIMORA_OUT_DIR="$TMP/dist" bash "$ROOT/packaging/linux/build-release.sh" >/dev/null
DEB="$TMP/dist/kikimora_${VERSION}_${ARCH}.deb"
TGZ="$TMP/dist/kikimora-${VERSION}-linux-${ARCH}.tar.gz"
[[ -f "$DEB" && -f "$TGZ" && -f "$TMP/dist/SHA256SUMS" ]]

[[ "$(dpkg-deb --field "$DEB" Package)" == kikimora ]]
[[ "$(dpkg-deb --field "$DEB" Version)" == "$VERSION" ]]
[[ "$(dpkg-deb --field "$DEB" Architecture)" == "$ARCH" ]]
deps="$(dpkg-deb --field "$DEB" Depends)"
for dep in bash iproute2 systemd openconnect network-manager; do
  grep -Eq "(^|, )[[:space:]]*$dep([[:space:]]|,|$)" <<<"$deps" || {
    echo "FAIL: missing package dependency $dep: $deps" >&2
    exit 1
  }
done
if grep -Eqi '(^|[,[:space:]])libqt|qt6' <<<"$deps"; then
  echo "FAIL: chapter-08 console package must not depend on Qt: $deps" >&2
  exit 1
fi

dpkg-deb -x "$DEB" "$TMP/root"
dpkg-deb -e "$DEB" "$TMP/control"

required=(
  usr/local/bin/kikimora-core
  usr/local/bin/kikimora-toad
  usr/local/sbin/kikimora
  usr/local/bin/kk
  usr/local/bin/leshy
  usr/local/libexec/kikimora/cli/common.sh
  usr/local/libexec/kikimora/cli/orchestration.sh
  usr/local/libexec/kikimora/endpoint-providers/static
  usr/local/libexec/kikimora/endpoint-providers/command
  usr/local/libexec/kikimora/endpoint-providers/happ
  usr/local/libexec/kikimora/leshy/build-config-go
  usr/local/libexec/kikimora/leshy/check-config
  usr/local/sbin/leshy-dns
  usr/lib/systemd/system/kikimora-core.service
  usr/lib/systemd/system/leshy.service
  usr/lib/systemd/system/leshy.service.d/kikimora-dns-hooks.conf
  usr/lib/systemd/system/kikimora-leshy-dns.service
  usr/lib/tmpfiles.d/kikimora-core.conf
  usr/lib/sysusers.d/kikimora-core.conf
  usr/share/kikimora/VERSION
  usr/share/kikimora/build-info.json
  usr/share/kikimora/orchestration-ownership.conf
  usr/share/kikimora/leshy/routing.conf
  usr/share/kikimora/leshy/domains/bypass.txt
  usr/share/kikimora/leshy/endpoints/primary.txt
  usr/share/kikimora/leshy/endpoints/secondary.txt
  etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf
  usr/share/bash-completion/completions/kikimora
  usr/local/share/zsh/site-functions/_kikimora
  usr/share/fish/vendor_completions.d/kikimora.fish
)
for path in "${required[@]}"; do
  [[ -e "$TMP/root/$path" || -L "$TMP/root/$path" ]] || {
    echo "FAIL: missing package path $path" >&2
    exit 1
  }
done

expected_leshy_sha="$(grep -E '^LESHY_SHA=' "$ROOT/.github/managed-routing-companion.env" | cut -d= -f2 | tr -d '[:space:]')"
python3 - "$TMP/root/usr/share/kikimora/build-info.json" "${KIKIMORA_BUILD_TYPE:-release}" \
  "$ROOT" "$VERSION" "$expected_leshy_sha" \
  "${KIKIMORA_SOURCE_BASE_SHA:-}" "${KIKIMORA_SOURCE_SNAPSHOT_SHA256:-}" <<'PY'
import json
import subprocess
import sys

path, build_type, root, version, leshy_sha, base_sha, snapshot_sha = sys.argv[1:]
with open(path, encoding="utf-8") as source:
    info = json.load(source)

assert info.get("schema") == 1, f"unexpected build-info schema: {info}"
assert info.get("version") == version, f"unexpected build-info version: {info}"
assert info.get("build_type") == build_type, f"unexpected build type: {info}"
assert info.get("leshy_sha") == leshy_sha, f"build-info Leshy SHA differs from companion pin: {info}"

if build_type == "release":
    source_sha = subprocess.check_output(
        ["git", "-C", root, "rev-parse", "HEAD"], text=True
    ).strip()
    assert info.get("source_sha") == source_sha, f"release source SHA mismatch: {info}"
    assert "source_snapshot_sha256" not in info and "source_base_sha" not in info, info
elif build_type == "diagnostic":
    assert info.get("source_base_sha") == base_sha, f"diagnostic base SHA mismatch: {info}"
    assert info.get("source_snapshot_sha256") == snapshot_sha, f"diagnostic snapshot SHA mismatch: {info}"
    assert "source_sha" not in info, f"diagnostic package must not claim a commit source SHA: {info}"
else:
    raise AssertionError(f"unsupported build type in package test: {build_type}")
PY

# The static per-role domain seeds died with aac0bdf: the routing directory
# holds one live <role>.txt list per role, seeded by the core. The package
# must not resurrect them.
for forbidden in usr/share/kikimora/leshy/domains/primary.txt usr/share/kikimora/leshy/domains/secondary.txt; do
  if [[ -e "$TMP/root/$forbidden" ]]; then
    echo "FAIL: dead domain seed resurrected in package: $forbidden" >&2
    exit 1
  fi
done

for forbidden in   usr/bin/kikimora-ui   usr/share/applications/kikimora.desktop   usr/share/icons/hicolor/256x256/apps/kikimora.png; do
  if [[ -e "$TMP/root/$forbidden" || -L "$TMP/root/$forbidden" ]]; then
    echo "FAIL: UI payload leaked into console package: $forbidden" >&2
    exit 1
  fi
done

# The Go runtime owns tunnel lifecycle, endpoint policy and route parking.
# The legacy bash watcher services must not ship in this package.
for forbidden in   usr/local/libexec/kikimora/leshy/route-watch   usr/local/libexec/kikimora/leshy/health-watch   usr/local/libexec/kikimora/leshy/reconcile   usr/local/libexec/kikimora/leshy/route-lifecycle   usr/lib/systemd/system/leshy-route-watch.service   usr/lib/systemd/system/leshy-health-watch.service   usr/share/kikimora/leshy/vpn.conf; do
  if [[ -e "$TMP/root/$forbidden" || -L "$TMP/root/$forbidden" ]]; then
    echo "FAIL: legacy bash watcher payload leaked into package: $forbidden" >&2
    exit 1
  fi
done

service="$TMP/root/usr/lib/systemd/system/kikimora-core.service"
grep -Fq 'ExecStart=/usr/local/bin/kikimora-core serve' "$service"
grep -Fq -- '--config-dir /etc/kikimora/toads' "$service"
grep -Fq -- '--state-dir /var/lib/kikimora/core' "$service"
grep -Fq -- '--leshy-publication-dir /run/kikimora/leshy/vpn' "$service"
if grep -Fq -- '--legacy-vpn-config' "$service"; then
  echo "FAIL: canonical service must not require legacy vpn.conf" >&2
  exit 1
fi

for bin in usr/local/bin/kikimora-core usr/local/bin/kikimora-toad usr/local/sbin/kikimora; do
  [[ "$(stat -c '%a' "$TMP/root/$bin")" == 755 ]] || {
    echo "FAIL: executable mode for $bin" >&2
    exit 1
  }
done
[[ "$(readlink "$TMP/root/usr/local/bin/kk")" == /usr/local/sbin/kikimora ]]

"$TMP/root/usr/local/bin/kikimora-core" version | grep -Fq "$VERSION"
"$TMP/root/usr/local/bin/kikimora-toad" version | grep -Fq "$VERSION"
"$TMP/root/usr/local/bin/kikimora-core" help 2>&1 | grep -Fq 'watch [--socket PATH] [--json]'
grep -Fq 'watch [--json]' "$TMP/root/usr/local/libexec/kikimora/cli/help.sh"

# Leshy runtime: the shipped binary must be the 0.6.x series — the config
# contract (deny failure mode, dev route targets, zone modes) is written
# against it, and 0.6.x carries the v2-only managed wire.
leshy_version="$("$TMP/root/usr/local/bin/leshy" --version 2>&1 || true)"
grep -Eq '^leshy 0\.6\.' <<<"$leshy_version" || {
  echo "FAIL: unexpected Leshy version in package: ${leshy_version:-no output}" >&2
  exit 1
}

leshy_unit="$TMP/root/usr/lib/systemd/system/leshy.service"
grep -Fq 'ExecStart=/usr/local/bin/leshy /etc/kikimora/leshy/config.toml' "$leshy_unit"
grep -Fq 'ConditionPathExists=/etc/kikimora/leshy/config.toml' "$leshy_unit"
# Phase E (08D1 31.3/31.22): the hard packaged dependency is the unit bytes
# themselves - Leshy never starts against a core whose mode recovery did not
# complete, and the readiness barrier runs before ExecStart.
grep -Fq 'Requires=kikimora-core.service' "$leshy_unit"
grep -Fq 'After=kikimora-core.service' "$leshy_unit"
grep -Fq 'ExecStartPre=/usr/local/bin/kikimora-core wait-leshy-startup --socket /run/kikimora/leshy-startup.sock --timeout 45s' "$leshy_unit"
dns_hooks="$TMP/root/usr/lib/systemd/system/leshy.service.d/kikimora-dns-hooks.conf"
# The DNS integration must not run from an ExecStartPost of leshy.service: the
# unit is still "activating" there, so leshy-dns refuses to enable the resolver
# and the previous "-" prefix hid that failure after every cold boot.
if grep -Eq '^[A-Za-z][A-Za-z]*=.*leshy-dns' "$dns_hooks"; then
  echo "FAIL: kikimora-dns-hooks.conf still owns leshy-dns hooks" >&2
  exit 1
fi
if grep -q '^ExecStartPost=' "$dns_hooks"; then
  echo "FAIL: DNS hooks must not run from ExecStartPost" >&2
  exit 1
fi
dns_unit="$TMP/root/usr/lib/systemd/system/kikimora-leshy-dns.service"
grep -Fq 'After=leshy.service' "$dns_unit"
grep -Fq 'PartOf=leshy.service' "$dns_unit"
grep -Fq 'WantedBy=leshy.service' "$dns_unit"
grep -Fq 'ExecStopPost=-/usr/local/sbin/leshy-dns suspend' "$dns_unit"
grep -Eq "^ExecStart=/bin/sh -c '.*leshy-dns resume" "$dns_unit"
# The unit restores the opt-in integration; it must never switch system
# DNS onto Leshy by itself (the installer promises exactly that).
if grep -Eq '^[A-Za-z][A-Za-z]*=.*leshy-dns enable' "$dns_unit"; then
  echo "FAIL: the DNS unit must not enable system DNS on its own" >&2
  exit 1
fi
grep -Fq 'Wants=leshy.service kikimora-leshy-dns.service' \
  "$TMP/root/usr/lib/systemd/system/kikimora-core.service"
grep -Fq 'build-config-go' "$TMP/control/postinst"
grep -Fq '/etc/kikimora/leshy/config.toml' "$TMP/control/postinst"

# Package install is inert with respect to ownership/cutover and VPN desired
# state. Upgrade/remove/purge have explicit lifecycle semantics.
for script in prerm postinst postrm; do
  [[ -x "$TMP/control/$script" ]]
done
# The postinst may call `systemctl start kikimora-core.service` inside the
# restart-after-upgrade conditional: the service starts inert (all roles
# disabled) and the start only fires on upgrade of an active install. What
# must NEVER happen is ConnectAll or orchestration cutover from postinst.
if grep -Eq 'ConnectAll|orchestration[[:space:]]+cutover' "$TMP/control/postinst"; then
  echo "FAIL: fresh postinst must not cut over VPN ownership" >&2
  exit 1
fi
# The unconditional path must not enable the service either.
sed '/restart-after-upgrade/,/^[[:space:]]*fi[[:space:]]*$/d' "$TMP/control/postinst" |
  if grep -Eq 'systemctl[[:space:]]+enable'; then
    echo "FAIL: fresh postinst must not enable the service" >&2
    exit 1
  fi || true
grep -Fq '0750 /etc/kikimora/toads' "$TMP/control/postinst"
grep -Fq '0700 /etc/kikimora/secrets' "$TMP/control/postinst"
grep -Fq 'restart-after-upgrade' "$TMP/control/prerm"
grep -Fq 'systemctl stop kikimora-core.service' "$TMP/control/prerm"
grep -Fq 'systemctl disable kikimora-core.service' "$TMP/control/prerm"
grep -Fq 'restart-after-upgrade' "$TMP/control/postinst"
grep -Fq 'systemctl start kikimora-core.service' "$TMP/control/postinst"
grep -Fq 'purge)' "$TMP/control/postrm"
grep -Fq 'rm -rf /var/lib/kikimora' "$TMP/control/postrm"
grep -Fq 'rm -rf /run/kikimora' "$TMP/control/postrm"
upgrade_postrm="$(awk '/^[[:space:]]*upgrade\)/,/^[[:space:]]*failed-upgrade\|abort-upgrade\)/' "$TMP/control/postrm")"
grep -Fq 'Keep the marker' <<<"$upgrade_postrm"
if grep -Fq 'rm -f /run/kikimora-package/restart-after-upgrade' <<<"$upgrade_postrm"; then
  echo "FAIL: old-package postrm upgrade must preserve the restart marker for new postinst" >&2
  exit 1
fi
grep -Fq 'systemctl restart kikimora-core.service' "$TMP/control/postrm"
grep -Fq 'rm -rf /etc/kikimora' "$TMP/control/postrm"

# No real profiles, bearer links, or credential files may be in the artifact.
if find "$TMP/root" -type f \( -name '*.secret' -o -name 'real-vps-*' -o -name '*password.secret' -o -name '*token.secret' \) | grep -q .; then
  echo "FAIL: credential/test profile leaked into package" >&2
  exit 1
fi

core_count="$(find "$TMP/root" -type f -name kikimora-core | wc -l)"
toad_count="$(find "$TMP/root" -type f -name kikimora-toad | wc -l)"
[[ "$core_count" == 1 && "$toad_count" == 1 ]]

(cd "$TMP/dist" && sha256sum -c SHA256SUMS >/dev/null)
tar -tzf "$TGZ" >"$TMP/tar.list"
for path in ./usr/local/bin/kikimora-core ./usr/local/bin/kikimora-toad ./usr/local/sbin/kikimora; do
  grep -qx "$path" "$TMP/tar.list"
done
if grep -Eq 'kikimora-ui|usr/share/applications/kikimora.desktop' "$TMP/tar.list"; then
  echo "FAIL: UI payload leaked into console tarball" >&2
  exit 1
fi

echo "chapter-08 Linux console package: PASS"
echo "deb=$DEB"
sha256sum "$DEB"
