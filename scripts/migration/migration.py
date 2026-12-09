#!/usr/bin/env python3
"""Cold migration of the unmanaged Linux Bash installation. No live tests."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import subprocess
import sys
import time

UNITS = ("leshy.service", "leshy-route-watch.service", "leshy-health-watch.service")
NEW_UNITS = ("kikimora-core.service", "kikimora-leshy-dns.service")
# Dedicated product paths only. Never move a shared parent directory.
PATHS = (
    "etc/kikimora", "var/lib/kikimora", "var/backups/kikimora",
    "usr/local/libexec/kikimora", "usr/local/share/kikimora", "usr/share/kikimora",
    "usr/local/bin/kk", "usr/local/sbin/kikimora", "usr/local/bin/leshy",
    "usr/local/sbin/leshy-dns", "usr/local/bin/kikimora-core",
    "usr/local/bin/kikimora-toad", "usr/bin/kikimora-ui",
    "etc/NetworkManager/conf.d/90-kikimora-unmanaged.conf",
    "usr/share/bash-completion/completions/kikimora",
    "etc/bash_completion.d/kikimora",
    "usr/local/share/zsh/site-functions/_kikimora",
    "usr/share/fish/vendor_completions.d/kikimora.fish",
    "usr/lib/tmpfiles.d/kikimora-core.conf", "usr/lib/sysusers.d/kikimora-core.conf",
    "usr/share/applications/kikimora.desktop", "etc/xdg/autostart/kikimora.desktop",
    "usr/share/icons/hicolor/256x256/apps/kikimora.png",
    *("etc/" + d + "/native-messaging-hosts/com.kikimora.domain_manager.json"
      for d in ("opt/chrome", "chromium", "opt/chrome_for_testing")),
    *(d + "/" + u for d in ("etc/systemd/system", "usr/lib/systemd/system")
      for u in (*UNITS, *NEW_UNITS)),
    "etc/systemd/system/leshy.service.d", "usr/lib/systemd/system/leshy.service.d",
    "etc/systemd/system/kikimora-core.service.d",
    "etc/systemd/system/kikimora-leshy-dns.service.d",
)
VOLATILE = ("run/kikimora", "run/kikimora-package")
BASE = "var/backups/kikimora-migration"
REQUIRED = ("usr/local/sbin/kikimora", "usr/local/bin/kk", "usr/local/bin/leshy",
            "usr/local/libexec/kikimora/cli/service.sh", "etc/systemd/system/leshy.service")

def die(message):
    raise RuntimeError(message)

def exists(p):
    return os.path.lexists(p)

def run(*args, check=True):
    return subprocess.run(args, check=check, text=True, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE)

def live(*args):
    print("+", *args, flush=True)
    if not fake:
        subprocess.run(args, check=True)

def path(rel):
    p = root / rel
    # Do not traverse symlink parents (Ubuntu /lib is avoided by using /usr/lib).
    for parent in p.parents:
        if parent == root:
            break
        if parent.is_symlink():
            die(f"symlink parent: {parent}")
    return p

def inventory():
    found = set()
    for rel in PATHS:
        p = path(rel)
        if exists(p):
            found.add(rel)
        # Old installer stores timestamped sibling backups.
        if p.parent.is_dir() and not p.parent.is_symlink():
            for item in p.parent.glob(p.name + ".backup-*"):
                found.add(str(item.relative_to(root)))
    # Also collect dedicated enablement links, not their shared wants directories.
    unitdir = path("etc/systemd/system")
    if unitdir.is_dir():
        for d in unitdir.iterdir():
            if d.is_dir() and not d.is_symlink() and d.name.endswith((".wants", ".requires")):
                for u in (*UNITS, *NEW_UNITS):
                    if exists(d / u):
                        found.add(str((d / u).relative_to(root)))
    return sorted(found)

def save(data):
    tmp = legacy / ".manifest.tmp"
    with tmp.open("w") as f:
        json.dump(data, f, indent=2)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, manifest)

def move(src, dst):
    if not exists(src) or exists(dst):
        die(f"cannot move (missing source or occupied destination): {src} -> {dst}")
    dst.parent.mkdir(parents=True, exist_ok=True)
    # GNU mv preserves owner/mode/symlinks across filesystems; never overwrite.
    subprocess.run(["mv", "--no-clobber", "--no-target-directory", "--", str(src), str(dst)], check=True)
    if exists(src) or not exists(dst):
        die(f"move did not complete: {src} -> {dst}")

def move_set(items, srcbase, dstbase):
    # Resumable after an interruption: exactly one side must exist.
    for rel in items:
        src, dst = srcbase / rel, dstbase / rel
        if exists(src) and not exists(dst):
            move(src, dst)
        elif exists(dst) and not exists(src):
            continue
        else:
            die(f"ambiguous move state: {src} / {dst}")

def package_absent():
    if fake:
        return
    for name in ("kikimora", "kikimora-next", "leshy"):
        r = run("dpkg-query", "-W", "-f=${db:Status-Status}", name, check=False)
        if r.returncode == 0 and r.stdout.strip() not in ("not-installed", "config-files"):
            die(f"package {name} still present ({r.stdout.strip()}); remove it using APT first")

def verify_stopped():
    if fake:
        return
    for u in (*UNITS, *NEW_UNITS):
        state = run("systemctl", "show", "-p", "ActiveState", "--value", u, check=False).stdout.strip()
        if state != "inactive":
            die(f"{u}: expected inactive, got {state!r}")
    for proc in ("leshy", "kikimora-core", "kikimora-toad", "kikimora-ui"):
        r = run("pgrep", "-x", proc, check=False)
        if r.returncode != 1:
            die(f"process check failed or still running: {proc}")
    r = run("ip", "link", "show", "dev", "leshy-dns0", check=False)
    if r.returncode == 0:
        die("leshy-dns0 still exists; inspect DNS cleanup")
    # Reserved by the installed legacy route-watch/route-lifecycle.
    # Check both families, but do not delete kernel routes ourselves.
    for family in ("-4", "-6"):
        rules = json.loads(run("ip", family, "-j", "-N", "rule", "show").stdout)
        routes = json.loads(run("ip", family, "-j", "-N", "route", "show", "table", "all").stdout)
        if any(str(r.get("table")) == "51890" for r in rules + routes):
            die(f"{family}: endpoint table 51890 still has rules/routes")
        if any(str(r.get("metric")) == "42760" for r in routes):
            die(f"{family}: legacy route parking metric 42760 remains")

def enabled_states():
    if fake:
        return {u: ("static" if "health" in u else "enabled") for u in UNITS}
    states = {u: run("systemctl", "is-enabled", u, check=False).stdout.strip() for u in UNITS}
    if any(s not in ("enabled", "disabled", "static") for s in states.values()):
        die(f"unexpected legacy enablement: {states}")
    return states

def volatile_move(dest):
    for rel in VOLATILE:
        if exists(path(rel)):
            move(path(rel), dest / rel)

def fresh_archive(prefix):
    stamp = time.strftime("%Y%m%d-%H%M%S")
    for suffix in range(1000):
        name = f"{prefix}-{stamp}" if suffix == 0 else f"{prefix}-{stamp}-{suffix}"
        candidate = base / name
        if not exists(candidate):
            return candidate
    die(f"cannot allocate unique {prefix} archive name")

def backup():
    package_absent()
    if exists(legacy):
        if not manifest.is_file():
            die(f"backup directory exists without manifest: {legacy}")
        data = json.loads(manifest.read_text())
        if data["phase"] in ("stopping", "moving"):
            print("Resuming backup phase:", data["phase"])
        elif data["phase"] == "restored":
            # A completed rollback moved the legacy payload back out of the
            # archive. Allow the same old installation to be staged again for
            # another clean migration attempt, but only if none of the saved
            # legacy paths still exists inside the archive.
            occupied = [rel for rel in data.get("paths", ())
                        if exists(legacy / "files" / rel)]
            if occupied:
                die("cannot begin another migration cycle; previous legacy archive "
                    f"still contains payload: {occupied[0]}")
            for rel in REQUIRED:
                if not exists(path(rel)):
                    die(f"restored legacy installation incomplete: {rel}")
            before = inventory()
            states = enabled_states()
            print("Starting another migration cycle")
            print("Backup paths:", *before, sep="\n  ")
            print("Original enablement:", states)
            data = {"phase": "stopping", "enabled": states, "paths": before}
            if not args.dry_run:
                save(data)
        else:
            die(f"backup already exists (phase {data['phase']}); inspect before retry")
    else:
        for rel in REQUIRED:
            if not exists(path(rel)):
                die(f"legacy installation incomplete: {rel}")
        before = inventory()
        states = enabled_states()
        print("Backup paths:", *before, sep="\n  ")
        print("Original enablement:", states)
        data = {"phase": "stopping", "enabled": states, "paths": before}
        if not args.dry_run:
            legacy.mkdir(mode=0o700)
            save(data)
    if args.dry_run:
        print("DRY RUN: no changes; would run old kk stop, disable units, verify, move and reload")
        return
    if data["phase"] == "stopping":
        live(str(path("usr/local/sbin/kikimora")), "stop")
        # No --force: let the legacy endpoint preflight reject active conflicting VPNs.
        verify_stopped()
        enabled = [u for u in UNITS if data["enabled"][u] == "enabled"]
        if enabled:
            live("systemctl", "disable", *enabled)
        # Enablement links removed by systemctl are restored from saved state.
        data["paths"] = inventory()
        data["phase"] = "moving"
        save(data)
    verify_stopped()
    move_set(data["paths"], root, legacy / "files")
    volatile_move(legacy / "runtime-not-restored")
    live("systemctl", "daemon-reload")
    verify_stopped()
    data["phase"] = "backed-up"
    save(data)
    print("Backup complete:", legacy)

def restore():
    package_absent()
    if not manifest.is_file() or manifest.is_symlink():
        die("legacy backup manifest missing")
    data = json.loads(manifest.read_text())
    if data["phase"] not in ("backed-up", "quarantining", "restoring", "starting"):
        die(f"backup is not complete (phase {data['phase']}); inspect before proceeding")
    if data["phase"] in ("backed-up", "quarantining", "restoring"):
        verify_stopped()
    # Validate backup before moving new files. Never restore runtime state.
    for rel in data["paths"]:
        if not exists(legacy / "files" / rel) and not (
                data["phase"] in ("restoring", "starting") and exists(path(rel))):
            die(f"missing saved legacy path: {rel}")
    if data["phase"] == "backed-up":
        leftovers = inventory()
        print("New residual paths to quarantine:", *leftovers, sep="\n  ")
        if args.dry_run:
            print("DRY RUN: would quarantine new residuals, restore old files and start")
            return
        quarantine = fresh_archive("new")
        quarantine.mkdir(mode=0o700)
        data.update(phase="quarantining", new=str(quarantine.relative_to(root)), residuals=leftovers)
        save(data)
    elif args.dry_run:
        print("DRY RUN: pending restore phase:", data["phase"])
        return
    quarantine = path(data["new"])
    if data["phase"] == "quarantining":
        move_set(data["residuals"], root, quarantine / "files")
        volatile_move(quarantine / "runtime-not-restored")
        if inventory():
            die("unexpected files remain after new-install quarantine")
        data["phase"] = "restoring"
        save(data)
    if data["phase"] == "restoring":
        move_set(data["paths"], legacy / "files", root)
        data["phase"] = "starting"
        save(data)
    live("systemctl", "daemon-reload")
    for u, state in data["enabled"].items():
        if state == "enabled":
            live("systemctl", "enable", u)
        elif state == "disabled":
            live("systemctl", "disable", u)
    live(str(path("usr/local/sbin/kikimora")), "start")
    if not fake:
        for u in UNITS:
            if run("systemctl", "is-active", u, check=False).stdout.strip() != "active":
                die(f"legacy service not active: {u}")
        live(str(path("usr/local/sbin/kikimora")), "status")
    data["phase"] = "restored"
    save(data)
    print("Legacy restored. New residuals:", quarantine)

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("action", choices=("backup", "restore"))
parser.add_argument("--dry-run", action="store_true")
parser.add_argument("--test-root", type=Path, help="explicit fake filesystem; never calls kk/systemctl/APT")
args = parser.parse_args()
fake = args.test_root is not None
root = args.test_root.resolve() if fake else Path("/")
try:
    if fake and (root == Path("/") or not root.is_dir() or not (root / ".kikimora-test-root").is_file()):
        die("test-root must be an existing non-root directory with .kikimora-test-root marker")
    if not fake and os.geteuid() != 0:
        die("run as root (sudo)")
    base = path(BASE)
    legacy = base / "legacy-1.0.0"
    manifest = legacy / "manifest.json"
    if base.is_symlink() or legacy.is_symlink():
        die("unsafe backup directory")
    if args.dry_run:
        (backup if args.action == "backup" else restore)()
    else:
        base.mkdir(mode=0o700, parents=True, exist_ok=True)
        if base.stat().st_uid != os.geteuid() or base.stat().st_mode & 0o077:
            die("backup directory must be owned by the invoking uid and mode 0700")
        fd = os.open(base / ".lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            (backup if args.action == "backup" else restore)()
except (RuntimeError, OSError, subprocess.CalledProcessError, ValueError, KeyError) as e:
    print("STOP:", e, file=sys.stderr)
    sys.exit(1)
