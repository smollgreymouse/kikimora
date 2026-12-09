#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-old-candidates.txt
exec > >(tee "$OUT") 2>&1
touch "$OUT"; chmod 0644 "$OUT"
R=/var/backups/kikimora-migration/pre-clean-20261127-150454/files
echo "=== backup-like candidates in rescue ==="
find "$R" -type f -o -type l 2>/dev/null | grep -E 'backup-|legacy|pre-|old' | sort
echo
echo "=== executable versions / types ==="
while IFS= read -r p; do
  [[ -f "$p" || -L "$p" ]] || continue
  case "$p" in
    *kikimora*|*leshy*)
      echo "--- $p"
      file -b "$p" 2>/dev/null || true
      if [[ -x "$p" ]]; then
        timeout 2 "$p" --help 2>/dev/null | head -2 || true
        timeout 2 "$p" version 2>/dev/null | head -2 || true
      fi
      ;;
  esac
done < <(find "$R" -type f -o -type l 2>/dev/null | grep -E 'kikimora|leshy' | sort)
