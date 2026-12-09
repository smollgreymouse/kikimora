#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-rollback-audit.txt
exec > >(tee "$OUT") 2>&1
chmod 0644 "$OUT" || true
BASE=/var/backups/kikimora-migration
echo "=== archives ==="
find "$BASE" -maxdepth 2 -type d -printf '%p
' | sort
echo
for d in "$BASE"/pre-clean-* "$BASE"/new-* "$BASE"/legacy-1.0.0; do
  [[ -d "$d" ]] || continue
  echo "=== $d ==="
  for rel in     usr/local/sbin/kikimora     usr/local/bin/kk     usr/local/bin/leshy     usr/local/sbin/leshy-dns     usr/local/libexec/kikimora/cli/service.sh     usr/local/libexec/kikimora/leshy/route-watch     etc/systemd/system/leshy.service     etc/systemd/system/leshy-route-watch.service     etc/systemd/system/leshy-health-watch.service     etc/systemd/system/leshy.service.d/route-cleanup.conf     etc/kikimora/leshy/config.toml
  do
    p="$d/files/$rel"
    if [[ -e "$p" || -L "$p" ]]; then
      printf 'OK %s
' "$rel"
      case "$rel" in
        usr/local/sbin/kikimora) "$p" --help 2>/dev/null | head -1 || true ;;
      esac
    else
      printf 'MISS %s
' "$rel"
    fi
  done
  echo
done
