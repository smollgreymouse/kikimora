#!/usr/bin/env bash
set -Eeuo pipefail
HERE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
R="$T/root"
mkdir -p "$R"
touch "$R/.kikimora-test-root"
put() { mkdir -p "$R/$(dirname "$1")"; printf '%s\n' "$2" > "$R/$1"; }
put usr/local/sbin/kikimora old-cli
chmod 755 "$R/usr/local/sbin/kikimora"
mkdir -p "$R/usr/local/bin"
ln -s /usr/local/sbin/kikimora "$R/usr/local/bin/kk"
put usr/local/bin/leshy old-leshy
put usr/local/libexec/kikimora/cli/service.sh old-service
put etc/systemd/system/leshy.service old-unit
put etc/systemd/system/leshy.service.d/route-cleanup.conf old-dropin
put etc/systemd/system/leshy-route-watch.service old-watcher
put etc/kikimora/leshy/config.toml old-config
chmod 600 "$R/etc/kikimora/leshy/config.toml"
put var/lib/kikimora/leshy/state old-state
put usr/local/sbin/kikimora.backup-20260101-000000 older-cli
put etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json old-browser
put run/kikimora/leshy/transient old-runtime
put etc/untouched unrelated
mkdir -p "$R/etc/systemd/system/multi-user.target.wants"
ln -s /etc/systemd/system/leshy.service "$R/etc/systemd/system/multi-user.target.wants/leshy.service"
B="$R/var/backups/kikimora-migration/legacy-1.0.0"
backup() { bash "$HERE/stop-backup.sh" --test-root "$R" "$@"; }
restore() { bash "$HERE/restore-start.sh" --test-root "$R" "$@"; }
fail() { if "$@" >"$T/fail.log" 2>&1; then echo "unexpected success: $*" >&2; exit 1; fi; }
backup --dry-run >/dev/null
test ! -e "$B"
test -f "$R/etc/kikimora/leshy/config.toml"
backup >/dev/null
test ! -e "$R/etc/kikimora"
test ! -L "$R/usr/local/bin/kk"
test ! -e "$R/run/kikimora"
test -L "$B/files/usr/local/bin/kk"
test "$(stat -c %a "$B/files/etc/kikimora/leshy/config.toml")" = 600
fail backup
# Simulate a crash halfway through backup, with one item still at its source.
mkdir -p "$R/usr/local/bin"
mv "$B/files/usr/local/bin/leshy" "$R/usr/local/bin/leshy"
python3 - "$B/manifest.json" <<'PY'
import json, sys
p = sys.argv[1]
with open(p) as f: d = json.load(f)
d["phase"] = "moving"
with open(p, "w") as f: json.dump(d, f)
PY
backup >/dev/null
test ! -e "$R/usr/local/bin/leshy"
test -f "$B/files/usr/local/bin/leshy"
put etc/kikimora/toads/new.toml new-profile
put etc/kikimora/leshy/config.toml new-config
put usr/local/sbin/kikimora new-cli
put usr/local/bin/kikimora-core new-core
put usr/lib/systemd/system/leshy.service new-unit
put run/kikimora/new-runtime new-runtime
restore --dry-run >/dev/null
test "$(cat "$R/usr/local/sbin/kikimora")" = new-cli
# Missing archived file must abort before touching new installation.
mv "$B/files/usr/local/bin/leshy" "$T/leshy"
fail restore
test "$(cat "$R/usr/local/sbin/kikimora")" = new-cli
mv "$T/leshy" "$B/files/usr/local/bin/leshy"
restore >/dev/null
test "$(cat "$R/usr/local/sbin/kikimora")" = old-cli
test "$(cat "$R/etc/kikimora/leshy/config.toml")" = old-config
test "$(stat -c %a "$R/etc/kikimora/leshy/config.toml")" = 600
test "$(readlink "$R/usr/local/bin/kk")" = /usr/local/sbin/kikimora
test -L "$R/etc/systemd/system/multi-user.target.wants/leshy.service"
test ! -e "$R/usr/local/bin/kikimora-core"
test ! -e "$R/etc/kikimora/toads"
test ! -e "$R/run/kikimora"
test "$(cat "$R/etc/untouched")" = unrelated
test "$(cat "$R/etc/opt/chrome/native-messaging-hosts/com.kikimora.domain_manager.json")" = old-browser
Q="$(find "$R/var/backups/kikimora-migration" -maxdepth 1 -type d -name 'new-*' -print -quit)"
test "$(cat "$Q/files/etc/kikimora/toads/new.toml")" = new-profile
test "$(cat "$Q/files/usr/local/sbin/kikimora")" = new-cli
test "$(cat "$Q/runtime-not-restored/run/kikimora/new-runtime")" = new-runtime
fail restore

# A completed rollback must support a complete second migration cycle.
backup --dry-run >/dev/null
test "$(cat "$R/usr/local/sbin/kikimora")" = old-cli
backup >/dev/null
test ! -e "$R/usr/local/sbin/kikimora"
test "$(cat "$B/files/usr/local/sbin/kikimora")" = old-cli
put etc/kikimora/toads/new2.toml new2-profile
put usr/local/sbin/kikimora new2-cli
put usr/local/bin/kikimora-core new2-core
put run/kikimora/new2-runtime new2-runtime
restore >/dev/null
test "$(cat "$R/usr/local/sbin/kikimora")" = old-cli
test ! -e "$R/usr/local/bin/kikimora-core"
test ! -e "$R/etc/kikimora/toads"
Q2="$(find "$R/var/backups/kikimora-migration" -maxdepth 1 -type d -name 'new-*' | sort | tail -1)"
test "$Q2" != "$Q"
test "$(cat "$Q2/files/etc/kikimora/toads/new2.toml")" = new2-profile
test "$(cat "$Q2/files/usr/local/sbin/kikimora")" = new2-cli
test "$(cat "$Q2/runtime-not-restored/run/kikimora/new2-runtime")" = new2-runtime

fail restore
fail bash "$HERE/stop-backup.sh" --test-root "$T"
fail bash "$HERE/stop-backup.sh" --test-root / --dry-run
echo "PASS: dry run, backup, interrupted resume, new quarantine, restore, second full migration cycle, metadata/symlink preservation, guards"
