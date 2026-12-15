#!/usr/bin/env bash
set -Eeuo pipefail

DEB=/home/nmkartsev/Downloads/kikimora_1.4.0_amd64.deb
EXPECTED_SHA=65904655fd8099bbb0dbc4abe31f9d40b17db5eed7f9cfdeaf00895d5363e079
LOGIN_USER=nmkartsev
MIGRATION=/var/backups/kikimora-migration
STAMP="$(date +%Y%m%d-%H%M%S)"
RESCUE="$MIGRATION/pre-clean-$STAMP"
LOG=/tmp/kikimora-clean-reinstall.log

exec > >(tee "$LOG") 2>&1
chmod 0644 "$LOG" 2>/dev/null || true

die() { echo "STOP: $*" >&2; exit 1; }
step() { echo; echo "===== $* ====="; }

[[ $EUID -eq 0 ]] || die "run through pkexec/root"
[[ -f "$DEB" ]] || die "release deb missing: $DEB"
actual="$(sha256sum "$DEB" | awk '{print $1}')"
[[ "$actual" == "$EXPECTED_SHA" ]] || die "release deb checksum mismatch: $actual"

install -d -o root -g root -m 0700 "$MIGRATION"
[[ ! -e "$RESCUE" ]] || die "rescue directory collision: $RESCUE"
install -d -o root -g root -m 0700 "$RESCUE/files"

step "Record pre-clean evidence"
{
  date -Is
  uname -a
  echo "--- packages ---"
  dpkg-query -W -f='${Package} ${Version} ${Status}\n' kikimora kikimora-next 2>/dev/null || true
  echo "--- services ---"
  systemctl is-active kikimora-core.service kikimora-core-next.service     kikimora-leshy-dns.service leshy.service leshy-route-watch.service     leshy-health-watch.service 2>/dev/null || true
  echo "--- enablement ---"
  systemctl is-enabled kikimora-core.service kikimora-core-next.service     kikimora-leshy-dns.service leshy.service leshy-route-watch.service     leshy-health-watch.service 2>/dev/null || true
  echo "--- user ---"
  id "$LOGIN_USER" || true
} > "$RESCUE/evidence-before.txt"

# Preserve current mixed state for forensic/manual recovery. This is not
# claimed to be a pristine 1.0.0 backup.
save_path() {
  local p="$1"
  [[ -e "$p" || -L "$p" ]] || return 0
  cp -a --parents -- "$p" "$RESCUE/files"
}
for p in   /etc/kikimora /etc/leshy /var/lib/kikimora /var/backups/kikimora   /usr/local/libexec/kikimora /usr/local/share/kikimora /usr/share/kikimora   /usr/local/bin/kk /usr/local/bin/kk-next /usr/local/bin/leshy   /usr/local/bin/kikimora-core /usr/local/bin/kikimora-toad   /usr/local/sbin/kikimora /usr/local/sbin/leshy-dns   /usr/bin/kikimora-ui /opt/kikimora-next /etc/kikimora-next   /usr/share/kikimora-next   /etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf   /etc/NetworkManager/conf.d/90-kikimora-next-unmanaged.conf   /usr/share/bash-completion/completions/kikimora   /etc/bash_completion.d/kikimora   /usr/local/share/zsh/site-functions/_kikimora   /usr/share/fish/vendor_completions.d/kikimora.fish   /usr/share/applications/kikimora.desktop   /etc/xdg/autostart/kikimora.desktop   /usr/share/icons/hicolor/256x256/apps/kikimora.png   /etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/chromium/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/opt/chrome_for_testing/native-messaging-hosts/com.kikimora.domain_manager.json
do
  save_path "$p"
done

# Preserve every legacy systemd unit/drop-in/installer backup and old completion backup.
while IFS= read -r -d '' p; do save_path "$p"; done < <(
  find /etc/systemd/system -maxdepth 2     \( -name 'leshy*' -o -name 'kikimora*' \) -print0 2>/dev/null
)
for dir in   /usr/local/sbin   /usr/share/bash-completion/completions   /etc/bash_completion.d   /usr/local/share/zsh/site-functions   /usr/share/fish/vendor_completions.d
do
  [[ -d "$dir" ]] || continue
  while IFS= read -r -d '' p; do save_path "$p"; done < <(
    find "$dir" -maxdepth 1 -type f       \( -name 'kikimora.backup-*' -o -name 'leshy-dns.backup-*'          -o -name 'kikimora*.backup-*' -o -name '_kikimora.backup-*' \)       -print0 2>/dev/null
  )
done
sync
echo "Rescue snapshot: $RESCUE"

step "Stop UI, DNS and every old/new service"
pkill -x kikimora-ui 2>/dev/null || true
if [[ -x /usr/local/sbin/leshy-dns ]]; then
  /usr/local/sbin/leshy-dns disable 2>/dev/null ||     /usr/local/sbin/leshy-dns suspend 2>/dev/null || true
fi
systemctl stop kikimora-core.service kikimora-core-next.service   kikimora-leshy-dns.service leshy-route-watch.service   leshy-health-watch.service leshy.service 2>/dev/null || true
systemctl disable kikimora-core.service kikimora-core-next.service   kikimora-leshy-dns.service leshy-route-watch.service   leshy-health-watch.service leshy.service 2>/dev/null || true
if [[ -x /usr/local/libexec/kikimora/leshy/route-lifecycle ]]; then
  /usr/local/libexec/kikimora/leshy/route-lifecycle cleanup 2>/dev/null || true
  /usr/local/libexec/kikimora/leshy/route-lifecycle clear-parking 2>/dev/null || true
fi
if [[ -x /usr/local/libexec/kikimora/leshy/route-watch ]]; then
  /usr/local/libexec/kikimora/leshy/route-watch endpoint clear --force 2>/dev/null || true
fi
ip link delete leshy-dns0 2>/dev/null || true

step "Purge Debian packages"
DEBIAN_FRONTEND=noninteractive apt-get purge -y kikimora kikimora-next 2>/dev/null || {
  # One or both package names may be unknown; purge the known installed one.
  DEBIAN_FRONTEND=noninteractive apt-get purge -y kikimora || true
  DEBIAN_FRONTEND=noninteractive apt-get purge -y kikimora-next || true
}

step "Remove all legacy/new Kikimora product residue (migration archive excluded)"
rm -rf --   /etc/kikimora /etc/leshy /var/lib/kikimora /var/backups/kikimora   /usr/local/libexec/kikimora /usr/local/share/kikimora /usr/share/kikimora   /opt/kikimora-next /etc/kikimora-next /usr/share/kikimora-next   /run/kikimora /run/kikimora-package /run/vpn
rm -f --   /usr/local/bin/kk /usr/local/bin/kk-next /usr/local/bin/leshy   /usr/local/bin/kikimora-core /usr/local/bin/kikimora-toad   /usr/local/sbin/kikimora /usr/local/sbin/leshy-dns   /usr/bin/kikimora-ui   /etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf   /etc/NetworkManager/conf.d/90-kikimora-next-unmanaged.conf   /usr/share/bash-completion/completions/kikimora   /etc/bash_completion.d/kikimora   /usr/local/share/zsh/site-functions/_kikimora   /usr/share/fish/vendor_completions.d/kikimora.fish   /usr/share/applications/kikimora.desktop   /etc/xdg/autostart/kikimora.desktop   /usr/share/icons/hicolor/256x256/apps/kikimora.png   /etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/chromium/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/opt/chrome_for_testing/native-messaging-hosts/com.kikimora.domain_manager.json   /usr/lib/tmpfiles.d/kikimora-core.conf   /usr/lib/sysusers.d/kikimora-core.conf   /usr/lib/systemd/system/kikimora-core.service   /usr/lib/systemd/system/kikimora-core-next.service   /usr/lib/systemd/system/kikimora-leshy-dns.service   /usr/lib/systemd/system/leshy.service
rm -rf --   /usr/lib/systemd/system/leshy.service.d   /etc/systemd/system/leshy.service.d   /etc/systemd/system/kikimora-core.service.d   /etc/systemd/system/kikimora-leshy-dns.service.d

find /etc/systemd/system -maxdepth 2   \( -name 'leshy.service' -o -name 'leshy-route-watch.service'      -o -name 'leshy-health-watch.service' -o -name 'kikimora-core.service'      -o -name 'kikimora-core-next.service' -o -name 'kikimora-leshy-dns.service'      -o -name 'leshy*.backup-*' -o -name 'kikimora*.backup-*' \)   -exec rm -rf -- {} + 2>/dev/null || true
for dir in   /usr/local/sbin   /usr/share/bash-completion/completions   /etc/bash_completion.d   /usr/local/share/zsh/site-functions   /usr/share/fish/vendor_completions.d
do
  [[ -d "$dir" ]] || continue
  find "$dir" -maxdepth 1 -type f     \( -name 'kikimora.backup-*' -o -name 'leshy-dns.backup-*'        -o -name 'kikimora*.backup-*' -o -name '_kikimora.backup-*' \)     -delete 2>/dev/null || true
done

systemctl daemon-reload
systemctl reset-failed 2>/dev/null || true
getent passwd kikimora >/dev/null && userdel kikimora || true
getent group kikimora >/dev/null && groupdel kikimora || true

step "Verify truly clean pre-install state"
for p in   /etc/kikimora /var/lib/kikimora /usr/local/libexec/kikimora   /usr/local/bin/kk /usr/local/sbin/kikimora /usr/local/bin/leshy   /usr/local/bin/kikimora-core /usr/local/bin/kikimora-toad /usr/bin/kikimora-ui   /etc/systemd/system/leshy.service /etc/systemd/system/leshy-route-watch.service   /etc/systemd/system/leshy-health-watch.service /usr/lib/systemd/system/leshy.service   /usr/lib/systemd/system/kikimora-core.service
do
  [[ ! -e "$p" && ! -L "$p" ]] || die "residue remains: $p"
done
live_process_exists() {
  local name="$1"
  ps -C "$name" -o stat= 2>/dev/null | awk 'NF && $1 !~ /^Z/ { found=1 } END { exit !found }'
}
live_process_exists leshy && die "leshy process remains"
live_process_exists kikimora-core && die "kikimora-core process remains"
live_process_exists kikimora-toad && die "kikimora-toad process remains"
live_process_exists kikimora-ui && die "kikimora-ui process remains"
if dpkg-query -W -f='${db:Status-Status}' kikimora 2>/dev/null | grep -qx installed; then
  die "kikimora package still installed"
fi
echo "CLEAN PRE-INSTALL STATE: PASS"

step "Install exact Kikimora 1.4.0 release"
DEBIAN_FRONTEND=noninteractive apt-get install -y "$DEB"

step "Grant desktop user socket access and start clean core"
getent group kikimora >/dev/null || die "kikimora group not created by package"
usermod -aG kikimora "$LOGIN_USER"
systemctl daemon-reload
systemctl enable --now kikimora-core.service

step "Verify installed units and socket"
[[ "$(systemctl show -p FragmentPath --value leshy.service)" == "/usr/lib/systemd/system/leshy.service" ]]   || die "leshy.service is not the packaged unit"
[[ "$(systemctl show -p FragmentPath --value kikimora-core.service)" == "/usr/lib/systemd/system/kikimora-core.service" ]]   || die "core is not the packaged unit"
systemctl is-active --quiet kikimora-core.service || die "core is not active"
for _ in {1..20}; do
  [[ -S /run/kikimora/core.sock ]] && break
  sleep 0.25
done
[[ -S /run/kikimora/core.sock ]] || die "core socket not created"
stat -c '%A %a %U %G %n' /run/kikimora /run/kikimora/core.sock
id "$LOGIN_USER"
runuser -u "$LOGIN_USER" -g "$LOGIN_USER" -G kikimora --   /usr/local/bin/kikimora-core status --socket /run/kikimora/core.sock --json   > "$RESCUE/clean-core-status.json"
echo "USER SOCKET/API ACCESS: PASS"

step "Final state"
dpkg-query -W -f='${Package} ${Version} ${Status}\n' kikimora
systemctl is-enabled kikimora-core.service || true
systemctl is-active kikimora-core.service leshy.service kikimora-leshy-dns.service || true
find /etc/kikimora -maxdepth 2 -type f -printf '%p\n' 2>/dev/null | sort
echo
echo "RESCUE=$RESCUE"
echo "RESULT=CLEAN_REINSTALL_PASS"
echo "NOTE: current GNOME session predates group membership; relogin/reboot is still needed for normal autostart UI."
