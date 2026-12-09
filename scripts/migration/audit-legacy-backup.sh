#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-legacy-backup-audit.txt
exec > >(tee "$OUT") 2>&1
chmod 0644 "$OUT" 2>/dev/null || true
BASE=/var/backups/kikimora-migration
LEG="$BASE/legacy-1.0.0"
echo "=== Kikimora legacy backup audit ==="
date -Is
echo
if [[ ! -d "$LEG" ]]; then
  echo "RESULT=NO_LEGACY_ARCHIVE"
  exit 2
fi
echo "legacy_dir:"
stat -c '%A %a %U %G %n' "$LEG"
echo
echo "manifest:"
if [[ -f "$LEG/manifest.json" ]]; then
  cat "$LEG/manifest.json"
else
  echo MISSING
fi
echo
echo "payload summary:"
if [[ -d "$LEG/files" ]]; then
  find "$LEG/files" -mindepth 1 -printf '%P\n' | sort | sed -n '1,160p'
  echo "payload_entries=$(find "$LEG/files" -mindepth 1 | wc -l)"
else
  echo "files directory MISSING"
  echo "payload_entries=0"
fi
echo
required=(
 usr/local/sbin/kikimora
 usr/local/bin/kk
 usr/local/bin/leshy
 usr/local/sbin/leshy-dns
 usr/local/libexec/kikimora/cli/service.sh
 usr/local/libexec/kikimora/leshy/route-watch
 etc/systemd/system/leshy.service
 etc/systemd/system/leshy-route-watch.service
 etc/systemd/system/leshy-health-watch.service
 etc/kikimora/leshy/config.toml
)
missing=0
echo "required payload:"
for rel in "${required[@]}"; do
  if [[ -e "$LEG/files/$rel" || -L "$LEG/files/$rel" ]]; then
    echo "OK $rel"
  else
    echo "MISSING $rel"
    missing=$((missing+1))
  fi
done
echo
echo "other migration archives:"
find "$BASE" -maxdepth 2 -mindepth 1 -type d -printf '%p\n' | sort
echo
if (( missing == 0 )); then
  echo "RESULT=COMPLETE_LEGACY_PAYLOAD"
else
  echo "RESULT=LEGACY_PAYLOAD_INCOMPLETE missing=$missing"
  exit 3
fi
