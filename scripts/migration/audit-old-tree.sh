#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-old-tree.txt
exec > >(tee "$OUT") 2>&1
touch "$OUT"; chmod 0644 "$OUT"
R=/var/backups/kikimora-migration/pre-clean-20261127-150454/files
echo "=== libexec canonical ==="
find "$R/usr/local/libexec/kikimora" -type f ! -name '*.backup-*' -printf '%P %TY-%Tm-%Td %TH:%TM:%TS
' 2>/dev/null | sort
echo "=== var/lib ==="
find "$R/var/lib/kikimora" -maxdepth 4 -printf '%y %P
' 2>/dev/null | sort
echo "=== etc/kikimora canonical ==="
find "$R/etc/kikimora" -type f ! -name '*.backup-*' -printf '%P
' 2>/dev/null | sort
