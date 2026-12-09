#!/usr/bin/env bash
set -Eeuo pipefail

SRC=/var/backups/kikimora-migration/pre-clean-20261127-150454/files
LOG=/tmp/kikimora-rollback-legacy-clean.log
OLD_KIK="$SRC/usr/local/sbin/kikimora.backup-20260831-155843"
OLD_DNS="$SRC/usr/local/sbin/leshy-dns.backup-20260831-155844"
OLD_LESHY="$SRC/usr/local/bin/leshy"

exec > >(tee "$LOG") 2>&1
touch "$LOG"; chmod 0644 "$LOG" || true

die() { echo "STOP: $*" >&2; exit 1; }
step() { echo; echo "===== $* ====="; }
copy_one() {
  local src="$1" dst="$2"
  [[ -e "$src" || -L "$src" ]] || die "missing source: $src"
  mkdir -p "$(dirname "$dst")"
  cp -a -- "$src" "$dst"
}
latest_backup() {
  local canonical="$1"
  local found
  found="$(find "$(dirname "$canonical")" -maxdepth 1 -type f -name "$(basename "$canonical").backup-*" -printf '%p
' 2>/dev/null | sort | tail -1)"
  [[ -n "$found" ]] || return 1
  printf '%s
' "$found"
}

[[ $EUID -eq 0 ]] || die "root required"
[[ -d "$SRC" ]] || die "rescue source missing"
[[ -x "$OLD_KIK" ]] || die "old Kikimora backup missing"
[[ -x "$OLD_DNS" ]] || die "old leshy-dns backup missing"
[[ -x "$OLD_LESHY" ]] || die "saved Leshy missing"

old_help="$("$OLD_KIK" --help 2>/dev/null || true)"
old_banner="${old_help%%$'\n'*}"
[[ "$old_banner" == *"Kikimora 1.0.0"* ]] || die "selected old CLI is not 1.0.0: $old_banner"
old_leshy="$("$OLD_LESHY" --version 2>/dev/null || true)"
[[ "$old_leshy" == *"leshy 0.6.0"* ]] || die "unexpected saved Leshy: $old_leshy"

step "Stop new desktop/core/runtime"
pkill -x kikimora-ui 2>/dev/null || true
systemctl stop kikimora-core.service kikimora-leshy-dns.service leshy.service 2>/dev/null || true
systemctl disable kikimora-core.service kikimora-leshy-dns.service leshy.service 2>/dev/null || true

step "Purge Kikimora 1.4.0 package"
if dpkg-query -W -f='${db:Status-Status}' kikimora 2>/dev/null | grep -qx installed; then
  DEBIAN_FRONTEND=noninteractive apt-get purge -y kikimora
fi

step "Remove all active new/mixed product files"
rm -rf --   /etc/kikimora   /var/lib/kikimora   /usr/local/libexec/kikimora   /usr/local/share/kikimora   /usr/share/kikimora   /run/kikimora /run/kikimora-package
rm -f --   /usr/local/bin/kk   /usr/local/bin/leshy   /usr/local/bin/kikimora-core   /usr/local/bin/kikimora-toad   /usr/local/sbin/kikimora   /usr/local/sbin/leshy-dns   /usr/bin/kikimora-ui   /etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf   /usr/share/bash-completion/completions/kikimora   /etc/bash_completion.d/kikimora   /usr/local/share/zsh/site-functions/_kikimora   /usr/share/fish/vendor_completions.d/kikimora.fish   /usr/share/applications/kikimora.desktop   /etc/xdg/autostart/kikimora.desktop   /usr/share/icons/hicolor/256x256/apps/kikimora.png   /etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/chromium/native-messaging-hosts/com.kikimora.domain_manager.json   /etc/opt/chrome_for_testing/native-messaging-hosts/com.kikimora.domain_manager.json   /usr/lib/tmpfiles.d/kikimora-core.conf   /usr/lib/sysusers.d/kikimora-core.conf   /usr/lib/systemd/system/kikimora-core.service   /usr/lib/systemd/system/kikimora-leshy-dns.service   /usr/lib/systemd/system/leshy.service
rm -rf --   /usr/lib/systemd/system/leshy.service.d   /etc/systemd/system/leshy.service.d   /etc/systemd/system/kikimora-core.service.d   /etc/systemd/system/kikimora-leshy-dns.service.d
rm -f --   /etc/systemd/system/leshy.service   /etc/systemd/system/leshy-route-watch.service   /etc/systemd/system/leshy-health-watch.service
find /etc/systemd/system -maxdepth 2 -type l   \( -name 'leshy.service' -o -name 'leshy-route-watch.service' -o -name 'leshy-health-watch.service'      -o -name 'kikimora-core.service' -o -name 'kikimora-leshy-dns.service' \)   -delete 2>/dev/null || true
systemctl daemon-reload
systemctl reset-failed 2>/dev/null || true

step "Remove package-only system identity"
if getent passwd kikimora >/dev/null; then userdel kikimora || true; fi
if getent group kikimora >/dev/null; then groupdel kikimora || true; fi

step "Restore old Kikimora 1.0.0 executable set"
install -d -m 0755 /usr/local/sbin /usr/local/bin
cp -a -- "$OLD_KIK" /usr/local/sbin/kikimora
cp -a -- "$OLD_DNS" /usr/local/sbin/leshy-dns
cp -a -- "$OLD_LESHY" /usr/local/bin/leshy
ln -s /usr/local/sbin/kikimora /usr/local/bin/kk

step "Restore old libexec without historical backup files"
install -d -m 0755 /usr/local/libexec/kikimora/cli /usr/local/libexec/kikimora/leshy

# CLI: every old module had installer backup snapshots. Use the newest old
# snapshot for each canonical module; do not restore the backup files themselves.
if [[ -d "$SRC/usr/local/libexec/kikimora/cli" ]]; then
  while IFS= read -r current; do
    base="$(basename "$current")"
    [[ "$base" == *.backup-* ]] && continue
    [[ "$base" == "orchestration.sh" ]] && continue
    selected="$(latest_backup "$current" || true)"
    [[ -n "$selected" ]] || continue
    copy_one "$selected" "/usr/local/libexec/kikimora/cli/$base"
  done < <(find "$SRC/usr/local/libexec/kikimora/cli" -maxdepth 1 -type f -print | sort)
fi

# Legacy Leshy helpers were not replaced by the Go core package on this host;
# restore only canonical files, never their .backup-* history.
if [[ -d "$SRC/usr/local/libexec/kikimora/leshy" ]]; then
  while IFS= read -r current; do
    rel="${current#"$SRC/usr/local/libexec/kikimora/leshy/"}"
    [[ "$rel" == *.backup-* ]] && continue
    copy_one "$current" "/usr/local/libexec/kikimora/leshy/$rel"
  done < <(find "$SRC/usr/local/libexec/kikimora/leshy" -type f ! -name '*.backup-*' -print | sort)
fi

# Native browser helper is optional but was part of the legacy install.
if [[ -d "$SRC/usr/local/libexec/kikimora/browser" ]]; then
  mkdir -p /usr/local/libexec/kikimora/browser
  find "$SRC/usr/local/libexec/kikimora/browser" -type f ! -name '*.backup-*' -print0 |
    while IFS= read -r -d '' current; do
      rel="${current#"$SRC/usr/local/libexec/kikimora/browser/"}"
      copy_one "$current" "/usr/local/libexec/kikimora/browser/$rel"
    done
fi

step "Restore old configuration without config backup history"
install -d -m 0755 /etc/kikimora/leshy
if [[ -d "$SRC/etc/kikimora/leshy" ]]; then
  find "$SRC/etc/kikimora/leshy" -type f ! -name '*.backup-*'     ! -name 'orchestration-ownership.conf' -print0 |
    while IFS= read -r -d '' current; do
      rel="${current#"$SRC/etc/kikimora/leshy/"}"
      copy_one "$current" "/etc/kikimora/leshy/$rel"
    done
fi

# Only legacy Leshy persistent state is relevant; never restore new Go core state.
if [[ -d "$SRC/var/lib/kikimora/leshy" ]]; then
  mkdir -p /var/lib/kikimora
  cp -a -- "$SRC/var/lib/kikimora/leshy" /var/lib/kikimora/leshy
fi

step "Restore legacy systemd units"
for rel in   etc/systemd/system/leshy.service   etc/systemd/system/leshy-route-watch.service   etc/systemd/system/leshy-health-watch.service   etc/systemd/system/leshy.service.d/route-cleanup.conf
do
  copy_one "$SRC/$rel" "/$rel"
done

# Restore only active canonical integration files, no timestamped backups.
for rel in   etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf   etc/bash_completion.d/kikimora   etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json   etc/chromium/native-messaging-hosts/com.kikimora.domain_manager.json
do
  if [[ -e "$SRC/$rel" || -L "$SRC/$rel" ]]; then
    copy_one "$SRC/$rel" "/$rel"
  fi
done

step "Verify no historical backup clutter was restored"
if find /etc/kikimora /usr/local/libexec/kikimora /etc/systemd/system      -maxdepth 5 -name '*.backup-*' -print -quit 2>/dev/null | grep -q .; then
  die "backup-* file leaked into restored active tree"
fi
[[ ! -e /etc/kikimora/leshy/orchestration-ownership.conf ]] ||
  die "new ownership file leaked into legacy config"
[[ ! -e /usr/local/bin/kikimora-core ]] || die "new core leaked into legacy install"
[[ ! -e /usr/local/bin/kikimora-toad ]] || die "new toad leaked into legacy install"
[[ ! -e /usr/bin/kikimora-ui ]] || die "new UI leaked into legacy install"

step "Enable and start old stack"
systemctl daemon-reload
systemctl enable leshy.service leshy-route-watch.service
/usr/local/sbin/kikimora start

step "Final verification"
help_text="$(/usr/local/sbin/kikimora --help 2>/dev/null || true)"
banner="${help_text%%$'\n'*}"
echo "$banner"
[[ "$banner" == *"Kikimora 1.0.0"* ]] || die "legacy CLI version mismatch"
if dpkg-query -W -f='${db:Status-Status}' kikimora 2>/dev/null | grep -qx installed; then
  die "new package still installed"
fi
[[ "$(systemctl show -p FragmentPath --value leshy.service)" == "/etc/systemd/system/leshy.service" ]] ||
  die "leshy.service is not legacy /etc unit"
systemctl is-active --quiet leshy.service || die "legacy leshy not active"
systemctl is-active --quiet leshy-route-watch.service || die "legacy route-watch not active"
systemctl is-active --quiet leshy-health-watch.service || die "legacy health-watch not active"

echo "--- services ---"
systemctl is-active leshy.service leshy-route-watch.service leshy-health-watch.service
echo "--- new services ---"
systemctl is-active kikimora-core.service kikimora-leshy-dns.service 2>/dev/null || true
echo "--- DNS link ---"
ip link show dev leshy-dns0 >/dev/null 2>&1 && echo "leshy-dns0 present" || echo "leshy-dns0 absent"
echo "RESULT=LEGACY_1_0_0_RESTORED_CLEAN"
