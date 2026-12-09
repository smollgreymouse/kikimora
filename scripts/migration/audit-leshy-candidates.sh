#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-leshy-candidates.txt
exec > >(tee "$OUT") 2>&1
touch "$OUT"; chmod 0644 "$OUT"
R=/var/backups/kikimora-migration/pre-clean-20261127-150454/files
echo "=== paths named leshy ==="
find "$R" \( -type f -o -type l \) -iname 'leshy*' -printf '%p -> %l\n' | sort
echo
echo "=== executable ELF candidates under saved /var/backups/kikimora ==="
if [[ -d "$R/var/backups/kikimora" ]]; then
  while IFS= read -r p; do
    desc="$(file -b "$p" 2>/dev/null || true)"
    if [[ "$desc" == *ELF* ]]; then
      echo "--- $p"
      echo "$desc"
      sha256sum "$p"
      timeout 2 "$p" --version 2>/dev/null | head -2 || true
      timeout 2 "$p" version 2>/dev/null | head -2 || true
      timeout 2 "$p" --help 2>/dev/null | head -2 || true
    fi
  done < <(find "$R/var/backups/kikimora" -type f 2>/dev/null | sort)
fi
echo
echo "=== current rescued leshy ==="
p="$R/usr/local/bin/leshy"
file -b "$p" 2>/dev/null || true
sha256sum "$p" 2>/dev/null || true
timeout 2 "$p" --version 2>/dev/null | head -4 || true
timeout 2 "$p" version 2>/dev/null | head -4 || true
timeout 2 "$p" --help 2>/dev/null | head -4 || true
