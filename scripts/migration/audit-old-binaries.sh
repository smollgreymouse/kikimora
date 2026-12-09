#!/usr/bin/env bash
set -Eeuo pipefail
OUT=/tmp/kikimora-old-binary-candidates.txt
exec > >(tee "$OUT") 2>&1
touch "$OUT"; chmod 0644 "$OUT"
R=/var/backups/kikimora-migration/pre-clean-20261127-150454/files
for dir in "$R/usr/local/bin" "$R/usr/local/sbin" "$R/usr/local/libexec/kikimora"; do
  [[ -d "$dir" ]] || continue
  find "$dir" -maxdepth 2 \( -type f -o -type l \) -printf '%p -> %l\n' | sort
done
echo "=== candidate versions ==="
while IFS= read -r p; do
  [[ -x "$p" && -f "$p" ]] || continue
  case "$(basename "$p")" in
    kikimora|kikimora.backup-*|leshy|leshy.backup-*|leshy-dns|leshy-dns.backup-*)
      echo "--- $p"
      timeout 2 "$p" --help 2>/dev/null | head -2 || true
      timeout 2 "$p" version 2>/dev/null | head -2 || true
      ;;
  esac
done < <(find "$R/usr/local/bin" "$R/usr/local/sbin" -maxdepth 1 -type f 2>/dev/null | sort)
