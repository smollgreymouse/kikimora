#!/usr/bin/env python3
"""Retirement replay acceptance for an already-promoted managed role.

Companion to `managed-role-retirement-installed-vm.py`. That harness starts from
a clean VM and performs Create -> promote -> RemoveTunnel -> replay in one
stateful run. This script starts exactly where its promotion gate stops: one
synthetic managed role is installed, disconnected and `desired=false`, the
lifecycle record is empty and the committed marker carries the role's zone.

It then proves only the retirement half of R8A:

  1. `RemoveTunnel` keeps a durable `resources_clean` tombstone when the Leshy
     restart is refused by systemd, and the running Leshy invocation and its
     automatic-restart counter do not change.
  2. Exactly one controlled Core start replays that tombstone: the same Leshy
     start job passes `ExecStartPre`, the role disappears from the API, the
     active TOML, secret and routing list are gone, the tombstone is cleared and
     the committed marker keeps every other zone with the same activation and
     generation.
  3. The protected profile/route/DNS/AWG baseline is unchanged, and the
     package `Restart=on-failure` policy is restored without another restart.

Run only on the existing Ubuntu 26.04 lab VM at 192.168.1.51, as root, after
the promotion gate left its synthetic role installed. The script writes its own
evidence file and refuses to overwrite any earlier record. No real VPN
credential is read or needed: the role is the synthetic OpenConnect one.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import subprocess
import sys
import threading
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
GATE_PATH = HERE / "managed-role-retirement-installed-vm.py"


def load_gate() -> Any:
    spec = importlib.util.spec_from_file_location("managed_retirement_gate", GATE_PATH)
    if spec is None or spec.loader is None:
        raise SystemExit(f"cannot load the companion harness at {GATE_PATH}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


gate = load_gate()
GateFailure = gate.GateFailure
ROLE_NAME = gate.ROLE_NAME
UNITS = gate.UNITS
RESTART_DROPIN = "zz-kikimora-r8a-replay-restart.conf"
REFUSAL_DROPIN = "zz-kikimora-r8a-replay-refuse-stop.conf"
EVIDENCE_DIR = gate.EVIDENCE_DIR
EVIDENCE_PATH = EVIDENCE_DIR / "managed-retirement-replay-acceptance.json"
JOURNAL_PATH = EVIDENCE_DIR / "managed-retirement-replay-acceptance.journal.log"


def marker() -> dict[str, Any]:
    try:
        value = json.loads(gate.MANAGED_MARKER_PATH.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise GateFailure("the committed managed marker cannot be read") from exc
    if not isinstance(value, dict):
        raise GateFailure("the committed managed marker has an invalid shape")
    zones = value.get("managed_zones")
    activation = value.get("activation_id")
    generation = value.get("mode_generation")
    if (
        not isinstance(zones, list)
        or any(not isinstance(item, str) for item in zones)
        or len(set(zones)) != len(zones)
        or not isinstance(activation, str)
        or not re.fullmatch(r"[0-9a-f]{32}", activation)
        or type(generation) is not int
        or generation < 1
    ):
        raise GateFailure("the committed managed marker has no valid zones or identity")
    return value


def marker_summary(value: dict[str, Any]) -> dict[str, Any]:
    return {
        "managed_zones": list(value.get("managed_zones", [])),
        "activation_id": value.get("activation_id", ""),
        "mode_generation": value.get("mode_generation"),
    }


def retirement_state() -> dict[str, Any]:
    item = gate.find_retirement(gate.lifecycle(), ROLE_NAME)
    if item is None:
        return {"present": False, "phase": "", "operation_id": ""}
    return {
        "present": True,
        "phase": str(item.get("phase", "")),
        "operation_id": str(item.get("operation_id", "")),
    }


def assert_inactive(units: tuple[str, ...]) -> None:
    for unit in units:
        state = gate.unit_show(unit, ["ActiveState"]).get("ActiveState")
        if state != "inactive":
            raise GateFailure(f"{unit} did not stop (ActiveState={state})")


def normalized_dependencies() -> dict[str, dict[str, str]]:
    """Compare dependency sets, not the order systemd happens to print them in."""
    raw = gate.unit_dependencies()
    return {
        unit: {key: " ".join(sorted(value.split())) for key, value in properties.items()}
        for unit, properties in raw.items()
    }


def install_restart_guards(owned: list[Path]) -> None:
    for unit in UNITS:
        owned.append(gate.write_dropin(unit, "[Service]\nRestart=no\n", RESTART_DROPIN))
    gate.command(["systemctl", "daemon-reload"])
    for unit in UNITS:
        if gate.unit_show(unit, ["Restart"]).get("Restart") != "no":
            raise GateFailure(f"temporary Restart=no was not loaded for {unit}")


def remove_paths(paths: list[Path]) -> None:
    for path in list(paths):
        gate.remove_dropin(path)
        if path in paths:
            paths.remove(path)


def restore_restart_guards(owned: list[Path]) -> None:
    remove_paths(owned)
    gate.command(["systemctl", "daemon-reload"])
    for unit in UNITS:
        if gate.unit_show(unit, ["Restart"]).get("Restart") != "on-failure":
            raise GateFailure(f"the packaged Restart=on-failure policy was not restored for {unit}")


def save_evidence(value: dict[str, Any]) -> None:
    payload = json.dumps(value, indent=2, sort_keys=True) + "\n"
    fd = os.open(EVIDENCE_PATH, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as stream:
        stream.write(payload)
        stream.flush()
        os.fsync(stream.fileno())


def assert_role_precondition(snapshot: dict[str, Any]) -> dict[str, Any]:
    role = gate.find_role(snapshot, ROLE_NAME)
    if role is None:
        raise GateFailure("the promoted synthetic role is not present; nothing to retire")
    if role.get("protocol") != "openconnect":
        raise GateFailure("the synthetic role is not the expected OpenConnect role")
    if role.get("desired_enabled") or (role.get("session") or {}).get("connected"):
        raise GateFailure("the synthetic role must be disconnected and desired=false before retirement")
    if gate.PROFILE_NAME not in (role.get("profiles") or []):
        raise GateFailure("the synthetic role is not a member of the active profile")
    return role


def parse_args() -> "argparse.Namespace":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--preflight-only",
        action="store_true",
        help="validate the promoted-role precondition and stop before any mutation",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    if os.geteuid() != 0:
        raise GateFailure("run this installed-systemd acceptance as root")
    if gate.command(["dpkg-query", "-W", "-f=${Version}", "kikimora"]) != gate.EXPECTED_VERSION:
        raise GateFailure("the expected diagnostic candidate is not installed")
    if not EVIDENCE_DIR.is_dir() or not (EVIDENCE_DIR / "baseline.after-upgrade.txt").is_file():
        raise GateFailure("the protected pre-upgrade backup and baseline are missing")
    if EVIDENCE_PATH.exists() or JOURNAL_PATH.exists():
        print("FAIL: refusing to overwrite evidence from an earlier acceptance attempt", file=sys.stderr)
        return 1

    initial_marker = marker()
    zone = ROLE_NAME
    if initial_marker["managed_zones"].count(zone) != 1:
        raise GateFailure("the committed marker does not carry the synthetic zone exactly once")
    initial_zones = list(initial_marker["managed_zones"])
    if gate.lifecycle().get("adds") or gate.lifecycle().get("retirements"):
        raise GateFailure("a managed-role lifecycle operation is already pending")
    gate.assert_no_pending_profile_switch()
    if any(job["unit"] in UNITS for job in gate.jobs_for()):
        raise GateFailure("Core/Leshy already has a pending systemd job")
    if gate.find_retirement(gate.lifecycle(), ROLE_NAME) is not None:
        raise GateFailure("a retirement for the synthetic role is already recorded")
    active_toml = gate.TOAD_CONFIG_DIR / f"{ROLE_NAME}.toml"
    if not active_toml.is_file():
        raise GateFailure("the promoted synthetic role has no active TOML")
    gate.assert_synthetic_role_secret()
    try:
        stages = list(gate.ROLE_STAGE_DIR.iterdir()) if gate.ROLE_STAGE_DIR.exists() else []
    except OSError as exc:
        raise GateFailure("the managed-role staging directory cannot be inspected") from exc
    if stages:
        raise GateFailure("the managed-role staging directory is not empty")

    core_original = gate.unit_show(
        "kikimora-core.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
    )
    leshy_original = gate.unit_show(
        "leshy.service",
        ["ActiveState", "Restart", "NRestarts", "InvocationID", "ExecStartPre", "Result"],
    )
    for unit, state in (("kikimora-core.service", core_original), ("leshy.service", leshy_original)):
        if state.get("ActiveState") != "active":
            raise GateFailure(f"{unit} is not active before the retirement")
        if state.get("Restart") != "on-failure":
            raise GateFailure(f"{unit} does not carry the packaged Restart=on-failure policy")
    dependencies = normalized_dependencies()
    gate.assert_startup_dependencies(dependencies)
    if "wait-leshy-startup" not in leshy_original.get("ExecStartPre", ""):
        raise GateFailure("the installed Leshy ExecStartPre startup check is missing")
    snapshot = gate.api_snapshot()
    gate.assert_managed_direct(snapshot)
    role_before = assert_role_precondition(snapshot)
    before = gate.capture_state(None)
    other_roles_before = [item for item in before["role_signature"] if item["id"] != ROLE_NAME]
    if args.preflight_only:
        print(
            json.dumps(
                {
                    "candidate": gate.EXPECTED_VERSION,
                    "marker": marker_summary(initial_marker),
                    "role": {
                        "protocol": role_before.get("protocol", ""),
                        "profiles": sorted(role_before.get("profiles", [])),
                        "desired_enabled": bool(role_before.get("desired_enabled")),
                        "connected": bool((role_before.get("session") or {}).get("connected")),
                    },
                    "services": {
                        "core": core_original.get("ActiveState"),
                        "leshy": leshy_original.get("ActiveState"),
                        "core_nrestarts": core_original.get("NRestarts"),
                        "leshy_nrestarts": leshy_original.get("NRestarts"),
                    },
                },
                indent=2,
                sort_keys=True,
            )
        )
        print("PREFLIGHT OK: no mutation was attempted")
        return 0

    started = datetime.now(timezone.utc)
    evidence: dict[str, Any] = {
        "started_at_utc": started.isoformat(),
        "candidate": gate.EXPECTED_VERSION,
        "scenario": "managed-role retirement replay for an already-promoted synthetic role",
        "role": ROLE_NAME,
        "steps": [],
        "marker_before": marker_summary(initial_marker),
        "role_before": {
            "protocol": role_before.get("protocol", ""),
            "profiles": sorted(role_before.get("profiles", [])),
            "desired_enabled": bool(role_before.get("desired_enabled")),
            "connected": bool((role_before.get("session") or {}).get("connected")),
        },
        "before": gate.evidence_state(before),
        "result": "running",
    }

    owned: list[Path] = []
    refusal: Path | None = None
    core_before = core_original
    leshy_before = leshy_original
    tombstone: dict[str, Any] = {"present": False}
    test_core_invocation = core_original.get("InvocationID", "")
    test_leshy_invocation = leshy_original.get("InvocationID", "")
    replay_started = False
    restored = False
    try:
        install_restart_guards(owned)
        if normalized_dependencies() != dependencies:
            raise GateFailure("temporary restart overrides changed service dependencies")
        refusal = gate.write_dropin("leshy.service", "[Unit]\nRefuseManualStop=yes\n", REFUSAL_DROPIN)
        owned.append(refusal)
        gate.command(["systemctl", "daemon-reload"])
        refusal_state = gate.unit_show(
            "leshy.service", ["RefuseManualStop", "ActiveState", "InvocationID", "NRestarts"]
        )
        if refusal_state.get("RefuseManualStop", "").lower() not in ("yes", "true", "1"):
            raise GateFailure("systemd did not load the temporary RefuseManualStop guard")
        if refusal_state.get("InvocationID") != leshy_before.get("InvocationID"):
            raise GateFailure("the Leshy invocation changed while installing the restart guard")

        gate.assert_no_pending_profile_switch()
        response = gate.api_call("RemoveTunnel", timeout=90.0, role=ROLE_NAME)
        if response.get("ok"):
            raise GateFailure("role removal reported success under RefuseManualStop; no replay tombstone was exercised")
        removal_error = str(response.get("error", ""))
        leshy_after_refusal = gate.unit_show(
            "leshy.service", ["ActiveState", "InvocationID", "NRestarts", "Result"]
        )
        if leshy_after_refusal.get("ActiveState") != "active":
            raise GateFailure("systemd stopped Leshy while refusing the restart")
        if leshy_after_refusal.get("InvocationID") != leshy_before.get("InvocationID"):
            raise GateFailure("the Leshy invocation changed despite the restart refusal")
        if leshy_after_refusal.get("NRestarts") != leshy_before.get("NRestarts"):
            raise GateFailure("Leshy automatically restarted while preparing the tombstone")
        record = gate.lifecycle()
        item = gate.find_retirement(record, ROLE_NAME)
        if record.get("adds") or item is None:
            raise GateFailure("the expected retirement tombstone was not retained")
        if item.get("phase") != "resources_clean" or not re.fullmatch(
            r"[0-9a-f]{32}", str(item.get("operation_id", ""))
        ):
            raise GateFailure("the retained tombstone is not a resources_clean operation with an identity")
        tombstone = {
            "present": True,
            "phase": str(item.get("phase", "")),
            "operation_id": str(item.get("operation_id", "")),
            "zone": str(item.get("zone", "")),
        }
        evidence["removal"] = {
            "api_ok": False,
            "error": removal_error,
            "leshy_invocation_before": leshy_before.get("InvocationID", ""),
            "leshy_invocation_after_refusal": leshy_after_refusal.get("InvocationID", ""),
            "leshy_nrestarts_unchanged": True,
        }
        evidence["tombstone"] = dict(tombstone)
        evidence["steps"].append("RemoveTunnel retained the resources_clean tombstone under a refused Leshy restart")
        save_evidence(evidence)

        if refusal is not None:
            gate.remove_dropin(refusal)
            owned.remove(refusal)
            refusal = None
        gate.command(["systemctl", "daemon-reload"])
        if gate.unit_show("leshy.service", ["RefuseManualStop"]).get("RefuseManualStop", "").lower() in (
            "yes",
            "true",
            "1",
        ):
            raise GateFailure("the temporary Leshy restart guard was not removed")

        for unit in UNITS:
            if gate.unit_show(unit, ["Restart"]).get("Restart") != "no":
                raise GateFailure(f"temporary Restart=no was not retained for {unit}")
        if normalized_dependencies() != dependencies:
            raise GateFailure("temporary restart overrides changed service dependencies")

        gate.command(["systemctl", "stop", "kikimora-core.service", "leshy.service"], timeout=30.0)
        assert_inactive(UNITS)
        stopped = retirement_state()
        if (
            stopped["present"] != tombstone["present"]
            or stopped["phase"] != tombstone["phase"]
            or stopped["operation_id"] != tombstone["operation_id"]
        ):
            raise GateFailure("the retirement tombstone identity changed before the replay start")
        gate.assert_no_pending_profile_switch()

        jobs: list[dict[str, str]] = []
        monitor_stop = threading.Event()
        monitor = threading.Thread(target=gate.monitor_jobs, args=(monitor_stop, jobs), daemon=True)
        monitor.start()
        replay_started = True
        try:
            gate.command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
            gate.wait_active(UNITS, 75.0)
            final_snapshot, coherent_core, coherent_leshy = gate.coherent_startup_snapshot(20.0)
        finally:
            monitor_stop.set()
            monitor.join(timeout=3.0)
        unique_jobs = gate.ordered_job_states(jobs)
        if len(unique_jobs) != 1:
            raise GateFailure("did not observe exactly one Leshy startup job during the replay")
        job_id, job = next(iter(unique_jobs.items()))
        if job["unit"] != "leshy.service" or job["type"] != "start" or not (
            "waiting" in job["states"]
            and "running" in job["states"]
            and job["states"].index("waiting") < job["states"].index("running")
        ):
            raise GateFailure("the same Leshy start job did not pass waiting to running")

        core_after = gate.unit_show(
            "kikimora-core.service", ["ActiveState", "InvocationID", "NRestarts", "Restart"]
        )
        leshy_after = gate.unit_show(
            "leshy.service",
            ["ActiveState", "InvocationID", "NRestarts", "Restart", "ExecStartPre", "Result"],
        )
        if core_after.get("ActiveState") != "active" or leshy_after.get("ActiveState") != "active":
            raise GateFailure("Core and Leshy are not active after the controlled replay start")
        if (
            core_after.get("InvocationID") != coherent_core.get("InvocationID")
            or leshy_after.get("InvocationID") != coherent_leshy.get("InvocationID")
        ):
            raise GateFailure("Core or Leshy invocation changed after the coherent startup snapshot")
        if core_after.get("Restart") != "no" or leshy_after.get("Restart") != "no":
            raise GateFailure("the controlled replay start did not run under temporary Restart=no")
        if core_after.get("NRestarts") != core_before.get("NRestarts"):
            raise GateFailure("Core automatically retried during the replay start")
        if leshy_after.get("NRestarts") != leshy_before.get("NRestarts"):
            raise GateFailure("Leshy automatically retried during the replay start")
        if core_after.get("InvocationID") == core_before.get("InvocationID"):
            raise GateFailure("the controlled Core start did not create a new invocation")
        if leshy_after.get("InvocationID") == leshy_before.get("InvocationID"):
            raise GateFailure("the queued Leshy job did not create a new invocation")
        prestart = leshy_after.get("ExecStartPre", "")
        if "wait-leshy-startup" not in prestart or "code=exited" not in prestart or "status=0" not in prestart:
            raise GateFailure("the first Leshy ExecStartPre did not pass during the replay")
        if leshy_after.get("Result") != "success":
            raise GateFailure("the Leshy startup result is not successful after the replay")

        gate.assert_managed_direct(final_snapshot)
        if gate.find_role(final_snapshot, ROLE_NAME) is not None:
            raise GateFailure("the retired synthetic role reappeared after the replay start")
        final_lifecycle = gate.lifecycle()
        if gate.find_retirement(final_lifecycle, ROLE_NAME) is not None or final_lifecycle.get("adds"):
            raise GateFailure("the retirement tombstone was not cleared by the replay start")
        final_marker = marker()
        expected_zones = [item for item in initial_zones if item != zone]
        if sorted(final_marker["managed_zones"]) != sorted(expected_zones):
            raise GateFailure("the replay did not reconcile the committed marker zones")
        if zone in final_marker["managed_zones"]:
            raise GateFailure("the retired zone survived in the committed marker")
        if (
            final_marker["activation_id"] != initial_marker["activation_id"]
            or final_marker["mode_generation"] != initial_marker["mode_generation"]
        ):
            raise GateFailure("the replay changed the activation identity or mode generation")
        if active_toml.exists():
            raise GateFailure("the retired role TOML survived the replay")
        secret_path = gate.SECRETS_DIR / f"{ROLE_NAME}.password"
        if secret_path.exists():
            raise GateFailure("the retired role secret survived the replay")
        routing_path = Path("/var/lib/kikimora/routing") / ROLE_NAME
        if routing_path.exists():
            raise GateFailure("the retired role routing list survived the replay")

        evidence["controlled_start"] = {
            "leshy_job_id": job_id,
            "leshy_job_states": job["states"],
            "core_invocation": core_after.get("InvocationID", ""),
            "leshy_invocation": leshy_after.get("InvocationID", ""),
            "core_nrestarts": core_after.get("NRestarts", ""),
            "leshy_nrestarts": leshy_after.get("NRestarts", ""),
            "leshy_execstartpre_passed": True,
            "tombstone_cleared": True,
        }
        evidence["marker_after"] = marker_summary(final_marker)
        evidence["steps"].append("one controlled Core start replayed the tombstone; marker reconciled")
        save_evidence(evidence)

        restore_restart_guards(owned)
        restored = True
        for unit, before_state in (("kikimora-core.service", core_after), ("leshy.service", leshy_after)):
            after_state = gate.unit_show(
                unit, ["ActiveState", "Restart", "InvocationID", "NRestarts"]
            )
            if after_state.get("ActiveState") != "active":
                raise GateFailure(f"{unit} is not active after restoring the package policy")
            if after_state.get("Restart") != "on-failure":
                raise GateFailure(f"{unit} did not return to Restart=on-failure")
            if after_state.get("InvocationID") != before_state.get("InvocationID"):
                raise GateFailure(f"{unit} restarted while restoring the package policy")
        if normalized_dependencies() != dependencies:
            raise GateFailure("restoring the package policy changed service dependencies")

        after = gate.capture_state(None)
        other_roles_after = [item for item in after["role_signature"] if item["id"] != ROLE_NAME]
        if other_roles_after != other_roles_before:
            raise GateFailure("the retirement changed another role")
        for key in (
            "active_profile",
            "profile_defaults",
            "routes",
            "rules",
            "resolver",
            "dns_status",
            "awg_profile_sha256",
            "leshy_config_sha256",
        ):
            if before[key] != after[key]:
                raise GateFailure(f"protected baseline changed: {key}")
        before_secrets = gate.protected_path_digest(gate.SECRETS_DIR, exclude_relative=f"{ROLE_NAME}.password")
        after_secrets = gate.protected_path_digest(gate.SECRETS_DIR)
        if before_secrets != after_secrets:
            raise GateFailure("the retirement changed a secret other than the synthetic one")

        evidence["after"] = gate.evidence_state(after)
        evidence["restoration"] = {
            "restart_policy": "on-failure",
            "invocations_unchanged": True,
            "dependencies_unchanged": True,
            "service_active": True,
        }
        evidence["steps"].append("package restart policy restored without another restart")
        evidence["result"] = "PASS"
        evidence["completed_at_utc"] = datetime.now(timezone.utc).isoformat()
        save_evidence(evidence)
        journal = gate.command(
            [
                "journalctl",
                "--since",
                started.strftime("%Y-%m-%d %H:%M:%S UTC"),
                "-u",
                "kikimora-core.service",
                "-u",
                "leshy.service",
                "--no-pager",
                "-o",
                "short-iso",
            ],
            timeout=30.0,
        )
        JOURNAL_PATH.write_text(journal + "\n", encoding="utf-8")
        os.chmod(JOURNAL_PATH, 0o600)
        print(f"PASS: managed retirement replay; operation_id={tombstone.get('operation_id', '')}; leshy_job={job_id}")
        print(f"Evidence: {EVIDENCE_PATH}")
        return 0
    except (GateFailure, OSError, subprocess.TimeoutExpired, json.JSONDecodeError) as exc:
        evidence["result"] = "FAIL"
        evidence["failure"] = str(exc)
        evidence["tombstone"] = dict(tombstone)
        try:
            save_evidence(evidence)
        except Exception:
            pass
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    finally:
        if refusal is not None:
            try:
                gate.remove_dropin(refusal)
                owned.remove(refusal)
            except Exception:
                pass
        if owned:
            try:
                remove_paths(owned)
                gate.command(["systemctl", "daemon-reload"])
            except Exception:
                pass
        if not restored:
            try:
                core_state = gate.unit_show("kikimora-core.service", ["ActiveState"]).get("ActiveState")
                if replay_started or core_state != "active":
                    gate.command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
                    gate.wait_active(UNITS, 75.0)
            except Exception:
                pass


if __name__ == "__main__":
    raise SystemExit(main())
