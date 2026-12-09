#!/usr/bin/env bash
set -Eeuo pipefail
UID_NUM=1000
OUT=/tmp/kikimora-user-manager-restart.txt
exec > >(tee "$OUT") 2>&1
chmod 0644 "$OUT" 2>/dev/null || true

echo "before:"
oldpid="$(systemctl show -p MainPID --value user@${UID_NUM}.service)"
echo "pid=$oldpid"
grep -E '^(Uid|Gid|Groups):' "/proc/$oldpid/status" || true

echo "restarting user@${UID_NUM}.service"
systemctl restart "user@${UID_NUM}.service"

for i in {1..40}; do
  newpid="$(systemctl show -p MainPID --value user@${UID_NUM}.service 2>/dev/null || true)"
  if [[ -n "$newpid" && "$newpid" != 0 && "$newpid" != "$oldpid" && -r "/proc/$newpid/status" ]]; then
    break
  fi
  sleep 0.25
done

echo "after:"
echo "pid=${newpid:-}"
[[ -n "${newpid:-}" && "$newpid" != 0 ]] || { echo "FAIL: new user manager missing"; exit 1; }
grep -E '^(Uid|Gid|Groups):' "/proc/$newpid/status"
if ! awk '/^Groups:/ { for(i=2;i<=NF;i++) if($i==981) ok=1 } END { exit !ok }' "/proc/$newpid/status"; then
  echo "FAIL: new user manager still lacks kikimora gid 981"
  exit 2
fi

echo "PASS: new user manager has kikimora gid 981"
