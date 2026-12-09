#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-rollback-source.txt
exec > >(tee "$OUT") 2>&1
chmod 0644 "$OUT"
echo '=== migration archive ==='
find /var/backups/kikimora-migration -maxdepth 6 -printf '%y %p -> %l\n' 2>/dev/null | sort
echo '=== candidate old binaries ==='
find /var/backups/kikimora-migration /var/backups/kikimora /home/nmkartsev -type f -o -type l 2>/dev/null |
  grep -E '/(kikimora|kk|leshy|leshy-dns)(\.backup-[^/]+)?$|/libexec/kikimora/' |
  head -1000
