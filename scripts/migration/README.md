# Cold migration: unmanaged Bash 1.0.0 -> Debian 1.4.0

Run from a local terminal, not over a connection dependent on the old VPN.
Download the new package and dependencies first. Do not use --force on the
old stop. Disconnect the old external VPN clients before the stop.

```bash
sudo bash scripts/migration/stop-backup.sh --dry-run
sudo bash scripts/migration/stop-backup.sh
sudo apt install ./kikimora_1.4.0_amd64.deb
```

The first script does not install or configure the new product. It captures
legacy enablement, calls the installed old CLI stop, disables legacy
autostart, verifies inactive services/processes, no leshy-dns0, no endpoint
table 51890 and no legacy parking metric 42760, then moves known dedicated
paths into /var/backups/kikimora-migration/legacy-1.0.0/files.
Runtime files are quarantined separately and never restored.

To roll back, close the new UI, disconnect new roles and stop the new core
and Leshy gracefully. Remove the new package before invoking restore:

```bash
sudo apt remove kikimora
sudo bash scripts/migration/restore-start.sh --dry-run
sudo bash scripts/migration/restore-start.sh
```

The restore refuses an installed Kikimora/Leshy package or running product
services. It moves known new residuals to a separate timestamped new-*
directory, restores legacy files, reloads systemd, restores old unit
enablement and invokes the original CLI start/status. External VPN clients
must be reconnected independently. Prefer apt remove to purge if retaining
new runtime/configuration for diagnosis. Neither script deletes an archive.
No manual route flushes, no removal of unrelated system files, no automatic
profile conversion or modification of per-user browser/Qt settings.

A phase manifest records progress. A retry resumes a partially completed
move if exactly one source/destination exists; ambiguous state aborts.
After a successful restore the same legacy installation may be backed up
again for another migration attempt: the script requires the previous
legacy payload to have been fully moved back out of the archive, records a
fresh inventory/enablement state, and reuses the legacy archive. Every
failed/new installation quarantined during restore receives a distinct
timestamped new-* archive (with a numeric suffix on same-second collisions).
Cross-filesystem moves rely on GNU mv preserving metadata; power-loss
recovery is not a tested transactional filesystem guarantee.

Filesystem-only tests, with no real systemctl/kk/network calls:

```bash
bash scripts/migration/test-migration.sh
```

--test-root requires a dedicated directory containing .kikimora-test-root.
It simulates service commands; passing it does not prove live DNS or
network recovery. Live commands require root.
