#!/usr/bin/env python3
"""One-shot installed-systemd proof for managed-role retirement on Ubuntu.

Run only on the existing Ubuntu 26.04 lab VM at 192.168.1.51, as root, after
an ordinary upgrade to the diagnostic candidate. The role and OpenConnect
secret created here are synthetic; the secret is never printed or written to
this evidence record. Pass the tracked deterministic DNS fixture with
--dns-stub; it runs only for this test on the configured loopback upstream.
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import os
import re
import socket
import shlex
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import uuid
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


SOCKET_PATH = "/run/kikimora/core.sock"
LIFECYCLE_PATH = Path("/var/lib/kikimora/core/managed-role-lifecycle.json")
PROFILE_SWITCH_PATH = LIFECYCLE_PATH.parent / "profile-switch.json"
ROLE_STAGE_DIR = Path("/var/lib/kikimora/core/managed-role-stage")
CONFIG_PATH = Path("/etc/kikimora/leshy/config.toml")
TOAD_CONFIG_DIR = Path("/etc/kikimora/toads")
MANAGED_MARKER_PATH = TOAD_CONFIG_DIR / "leshy-managed.json"
AWG_CONFIG_PATH = Path("/etc/kikimora/toads/fra-amnwg.toml")
SECRETS_DIR = Path("/etc/kikimora/secrets")
ROLE_NAME = "codex-r8a-retirement-smoke"
PROFILE_NAME = "default"
EXPECTED_VERSION = "1.5.0"
EVIDENCE_DIR = Path("/var/backups/kikimora-pre-upgrade-20261209")
EVIDENCE_PATH = EVIDENCE_DIR / "managed-retirement-systemd-acceptance.json"
JOURNAL_PATH = EVIDENCE_DIR / "managed-retirement-systemd-acceptance.journal.log"
DROPIN_NAME = "90-kikimora-retirement-acceptance.conf"
PATH_DROPIN_NAME = "zz-kikimora-r8a-dns-fixture-path.conf"
RESTART_DROPIN_NAME = "zz-kikimora-r8a-retirement-restart.conf"
REFUSAL_DROPIN_NAME = "zz-kikimora-r8a-retirement-refuse-stop.conf"
TEST_CONFIG_PREFIX = "kikimora-r8a-dns-fixture-"
UNITS = ("kikimora-core.service", "leshy.service")
LESHY_DNS_LISTENER = "127.0.0.1:15353"
DNS_STUB_UPSTREAM = "127.0.0.1:15354"
DNS_STUB_PORT = 15354
DNS_FIXTURE_A = "203.0.113.10"


class GateFailure(RuntimeError):
    pass


def command(args: list[str], timeout: float = 15.0) -> str:
    result = subprocess.run(
        args,
        check=False,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        timeout=timeout,
    )
    if result.returncode != 0:
        raise GateFailure(f"command failed ({result.returncode}): {args[0]}")
    return result.stdout.strip()


def read_exact(conn: socket.socket, count: int) -> bytes:
    chunks = bytearray()
    while len(chunks) < count:
        part = conn.recv(count - len(chunks))
        if not part:
            raise GateFailure("Core API closed a partial frame")
        chunks.extend(part)
    return bytes(chunks)


def api_call(method: str, *, timeout: float = 15.0, **fields: Any) -> dict[str, Any]:
    payload = json.dumps(
        {"version": 3, "method": method, **fields}, separators=(",", ":")
    ).encode("utf-8")
    if not payload or len(payload) > 1024 * 1024:
        raise GateFailure("Core API request size is invalid")
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as conn:
        conn.settimeout(timeout)
        conn.connect(SOCKET_PATH)
        conn.sendall(struct.pack("!I", len(payload)) + payload)
        size = struct.unpack("!I", read_exact(conn, 4))[0]
        if size == 0 or size > 1024 * 1024:
            raise GateFailure("Core API response size is invalid")
        return json.loads(read_exact(conn, size))


def api_snapshot(timeout: float = 15.0) -> dict[str, Any]:
    response = api_call("Snapshot", timeout=timeout)
    if not response.get("ok") or not isinstance(response.get("snapshot"), dict):
        raise GateFailure("Core API did not return a readable snapshot")
    return response["snapshot"]


def find_role(snapshot: dict[str, Any], name: str) -> dict[str, Any] | None:
    for role in snapshot.get("roles", []):
        if role.get("id") == name:
            return role
    return None


def role_signature(snapshot: dict[str, Any]) -> list[dict[str, Any]]:
    roles = []
    for role in snapshot.get("roles", []):
        roles.append(
            {
                "id": role.get("id", ""),
                "protocol": role.get("protocol", ""),
                "profiles": sorted(role.get("profiles", [])),
                "desired_enabled": bool(role.get("desired_enabled", False)),
            }
        )
    return sorted(roles, key=lambda item: item["id"])


def assert_managed_direct(snapshot: dict[str, Any]) -> None:
    if not snapshot.get("startup_ready") or snapshot.get("core_state") != "Ready":
        raise GateFailure("Core is not startup-ready")
    if not snapshot.get("route_authority_ready"):
        raise GateFailure("Core route authority is not startup-ready")
    if not snapshot.get("managed_mode"):
        raise GateFailure("Core is not in managed mode")
    if snapshot.get("active_profile") != PROFILE_NAME:
        raise GateFailure("the expected active profile changed")
    if snapshot.get("profile_defaults", {}).get(PROFILE_NAME) != "direct":
        raise GateFailure("the active profile no longer defaults to direct")


def lifecycle() -> dict[str, Any]:
    try:
        value = json.loads(LIFECYCLE_PATH.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {"adds": [], "retirements": []}
    except (OSError, json.JSONDecodeError) as exc:
        raise GateFailure("managed-role lifecycle record cannot be read") from exc
    if not isinstance(value, dict):
        raise GateFailure("managed-role lifecycle record has an invalid shape")
    return value


def find_retirement(value: dict[str, Any], name: str) -> dict[str, Any] | None:
    for item in value.get("retirements", []):
        if item.get("role") == name:
            return item
    return None


def find_add(value: dict[str, Any], name: str) -> dict[str, Any] | None:
    for item in value.get("adds", []):
        if item.get("role") == name:
            return item
    return None


def assert_no_pending_profile_switch() -> None:
    """No file means no profile/default-policy transaction or StopRequest."""
    try:
        PROFILE_SWITCH_PATH.lstat()
    except FileNotFoundError:
        return
    except OSError as exc:
        raise GateFailure("the durable profile-switch journal cannot be inspected") from exc
    raise GateFailure("a profile-switch/default-policy/StopRequest journal is pending")


def assert_staged_role_inventory(
    expected_add: dict[str, Any] | None = None,
) -> tuple[dict[str, Any], list[str]]:
    record = lifecycle()
    adds = record.get("adds", [])
    if record.get("retirements") or len(adds) != 1:
        raise GateFailure("the managed-role lifecycle does not contain exactly one staged add")
    add = find_add(record, ROLE_NAME)
    if add is None or (expected_add is not None and add != expected_add):
        raise GateFailure("the staged add does not identify the synthetic role")
    operation_id = str(add.get("operation_id", ""))
    zone = str(add.get("zone", ""))
    activation_id = str(add.get("activation_id", ""))
    generation = add.get("generation")
    config_sha256 = str(add.get("config_sha256", ""))
    if not re.fullmatch(r"[0-9a-f]{32}", operation_id):
        raise GateFailure("the staged add has no valid operation identity")
    if not zone or not re.fullmatch(r"[0-9a-f]{32}", activation_id):
        raise GateFailure("the staged add has no valid managed zone or activation")
    if type(generation) is not int or generation < 1:
        raise GateFailure("the staged add has no valid managed-mode generation")
    if not re.fullmatch(r"[0-9a-f]{64}", config_sha256):
        raise GateFailure("the staged add has no valid config digest")

    try:
        marker = json.loads(MANAGED_MARKER_PATH.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise GateFailure("the committed managed marker cannot be read before promotion") from exc
    if not isinstance(marker, dict):
        raise GateFailure("the committed managed marker has an invalid shape")
    if marker.get("activation_id") != activation_id or marker.get("mode_generation") != generation:
        raise GateFailure("the staged add does not match the current managed activation")
    zones = marker.get("managed_zones")
    if (
        not isinstance(zones, list)
        or any(not isinstance(item, str) for item in zones)
        or len(set(zones)) != len(zones)
        or zone in zones
    ):
        raise GateFailure("the staged add zone is already present in the committed marker")

    stage_path = ROLE_STAGE_DIR / f"{ROLE_NAME}.toml"
    try:
        entries = {item.name for item in ROLE_STAGE_DIR.iterdir()}
        stage_stat = stage_path.lstat()
        stage_bytes = stage_path.read_bytes()
    except OSError as exc:
        raise GateFailure("the staged role TOML is missing or unreadable") from exc
    if entries != {stage_path.name}:
        raise GateFailure("the staged-role directory contains unexpected entries")
    if not stat.S_ISREG(stage_stat.st_mode) or stage_stat.st_uid != 0 or stat.S_IMODE(stage_stat.st_mode) != 0o600:
        raise GateFailure("the staged role TOML is not a root-owned mode-0600 regular file")
    if hashlib.sha256(stage_bytes).hexdigest() != config_sha256:
        raise GateFailure("the staged role TOML does not match its lifecycle digest")
    if (TOAD_CONFIG_DIR / f"{ROLE_NAME}.toml").exists():
        raise GateFailure("the synthetic role already has an active TOML before promotion")
    return add, list(zones)


def assert_staged_role_add(snapshot: dict[str, Any]) -> tuple[dict[str, Any], list[str]]:
    """Prove managed Create staged the exact role that startup must promote."""
    if find_role(snapshot, ROLE_NAME) is not None:
        raise GateFailure("managed OpenConnect add became live before startup promotion")
    return assert_staged_role_inventory()


def assert_promoted_role_add(
    add: dict[str, Any], previous_zones: list[str], snapshot: dict[str, Any]
) -> dict[str, Any]:
    assert_managed_direct(snapshot)
    role = find_role(snapshot, ROLE_NAME)
    if role is None or role.get("protocol") != "openconnect":
        raise GateFailure("startup did not promote the staged OpenConnect role")
    if role.get("desired_enabled") or (role.get("session") or {}).get("connected"):
        raise GateFailure("the promoted synthetic role unexpectedly became desired or connected")
    record = lifecycle()
    if record.get("adds") or record.get("retirements"):
        raise GateFailure("startup did not clear the staged add lifecycle record")
    active_path = TOAD_CONFIG_DIR / f"{ROLE_NAME}.toml"
    try:
        remaining_stages = list(ROLE_STAGE_DIR.iterdir()) if ROLE_STAGE_DIR.exists() else []
    except OSError as exc:
        raise GateFailure("the managed-role staging directory cannot be inspected after promotion") from exc
    if remaining_stages:
        raise GateFailure("startup left staged-role files behind after promotion")
    try:
        active_stat = active_path.lstat()
        active_digest = hashlib.sha256(active_path.read_bytes()).hexdigest()
        marker = json.loads(MANAGED_MARKER_PATH.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise GateFailure("the promoted role TOML or managed marker cannot be read") from exc
    if not stat.S_ISREG(active_stat.st_mode) or active_stat.st_uid != 0:
        raise GateFailure("the promoted role TOML is not a root-owned regular file")
    if active_digest != add.get("config_sha256"):
        raise GateFailure("the promoted role TOML does not match the staged config digest")
    if not isinstance(marker, dict):
        raise GateFailure("the committed managed marker has an invalid shape after promotion")
    zones = marker.get("managed_zones")
    zone = add.get("zone")
    if (
        marker.get("activation_id") != add.get("activation_id")
        or marker.get("mode_generation") != add.get("generation")
        or not isinstance(zones, list)
        or any(not isinstance(item, str) for item in zones)
        or len(zones) != len(previous_zones) + 1
        or len(set(zones)) != len(zones)
        or set(zones) != set(previous_zones) | {zone}
    ):
        raise GateFailure("startup did not preserve old managed zones and add exactly one new zone")
    return role


def assert_synthetic_role_secret() -> None:
    secret_path = SECRETS_DIR / f"{ROLE_NAME}.password"
    try:
        info = secret_path.lstat()
    except OSError as exc:
        raise GateFailure("the synthetic OpenConnect password file is missing") from exc
    if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or stat.S_IMODE(info.st_mode) != 0o600:
        raise GateFailure("the synthetic OpenConnect password file is not root-owned mode 0600")


def unit_show(unit: str, properties: list[str]) -> dict[str, str]:
    output = command(
        ["systemctl", "show", unit, "--no-pager", *[f"-p{prop}" for prop in properties]]
    )
    result: dict[str, str] = {}
    for line in output.splitlines():
        if "=" in line:
            key, value = line.split("=", 1)
            result[key] = value
    return result


def unit_dependencies() -> dict[str, dict[str, str]]:
    """Startup dependency sets with a normalized order.

    systemd reorders the properties it prints after every daemon-reload even
    when the dependency set is unchanged, so equality must not depend on the
    printed order.
    """
    raw = {
        "core": unit_show("kikimora-core.service", ["Wants", "Before", "After"]),
        "leshy": unit_show("leshy.service", ["Requires", "After", "Before"]),
    }
    return {
        unit: {key: " ".join(sorted(value.split())) for key, value in properties.items()}
        for unit, properties in raw.items()
    }


def assert_startup_dependencies(values: dict[str, dict[str, str]]) -> None:
    core = values["core"]
    leshy = values["leshy"]
    if "leshy.service" not in core.get("Wants", "").split():
        raise GateFailure("Core no longer Wants leshy.service")
    if "leshy.service" not in core.get("Before", "").split():
        raise GateFailure("Core no longer orders before leshy.service")
    if "kikimora-core.service" not in leshy.get("Requires", "").split():
        raise GateFailure("Leshy no longer Requires kikimora-core.service")
    if "kikimora-core.service" not in leshy.get("After", "").split():
        raise GateFailure("Leshy no longer orders after kikimora-core.service")


def lifecycle_summary(value: dict[str, Any]) -> dict[str, Any]:
    item = find_retirement(value, ROLE_NAME)
    if item is None:
        return {"present": False}
    return {
        "present": True,
        "role": ROLE_NAME,
        "phase": item.get("phase", ""),
        "operation_id": item.get("operation_id", ""),
    }


def normalize_resolver(text: str) -> str:
    return re.sub(r"(?m)^Link \d+ \(([^)]+)\)$", r"Link (\1)", text).strip()


def protected_path_digest(path: Path, *, exclude_relative: str | None = None) -> str:
    """Hash names, ownership, permissions and bytes without exposing contents."""
    digest = hashlib.sha256()

    def add_entry(entry: Path, relative: str) -> None:
        info = entry.lstat()
        digest.update(relative.encode("utf-8", errors="surrogateescape"))
        digest.update(b"\0")
        digest.update(f"{stat.S_IFMT(info.st_mode)}:{stat.S_IMODE(info.st_mode)}:{info.st_uid}:{info.st_gid}".encode())
        digest.update(b"\0")
        if stat.S_ISLNK(info.st_mode):
            digest.update(os.readlink(entry).encode("utf-8", errors="surrogateescape"))
        elif stat.S_ISREG(info.st_mode):
            with entry.open("rb") as stream:
                for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(chunk)
        elif not stat.S_ISDIR(info.st_mode):
            raise GateFailure("protected VPN state contains an unexpected file type")

    if path.is_symlink() or not path.exists():
        raise GateFailure(f"protected VPN baseline path is missing or is a symlink: {path}")
    if path.is_file():
        add_entry(path, ".")
    elif path.is_dir():
        add_entry(path, ".")
        for root, directories, files in os.walk(path, followlinks=False):
            directories.sort()
            files.sort()
            parent = Path(root)
            entries = [parent / name for name in directories + files]
            for entry in entries:
                relative = entry.relative_to(path).as_posix()
                if relative != exclude_relative:
                    add_entry(entry, relative)
    else:
        raise GateFailure("protected VPN baseline path is not a regular file or directory")
    return digest.hexdigest()


def protected_profile_hashes(*, exclude_synthetic_secret: bool = False) -> dict[str, str]:
    excluded_secret = f"{ROLE_NAME}.password" if exclude_synthetic_secret else None
    return {
        "awg_profile_sha256": protected_path_digest(AWG_CONFIG_PATH),
        "secret_tree_sha256": protected_path_digest(SECRETS_DIR, exclude_relative=excluded_secret),
    }


def dns_query(host: str, port: int, name: str) -> dict[str, Any]:
    try:
        result = subprocess.run(
            [
                "dig",
                f"@{host}",
                "-p",
                str(port),
                name,
                "A",
                "+time=1",
                "+tries=1",
                "+noall",
                "+comments",
                "+answer",
                "+noedns",
            ],
            check=False,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
            timeout=5.0,
        )
    except (OSError, subprocess.TimeoutExpired):
        return {"status": "timeout", "answer_count": 0, "answers": [], "exit_code": None}
    status_match = re.search(r"status: ([A-Z]+)", result.stdout)
    answer_match = re.search(r"ANSWER: (\d+)", result.stdout)
    answers = []
    for line in result.stdout.splitlines():
        fields = line.split()
        if len(fields) >= 5 and fields[-2].upper() == "A":
            answers.append(fields[-1].rstrip("."))
    return {
        "status": status_match.group(1) if status_match else "no_response",
        "answer_count": int(answer_match.group(1)) if answer_match else 0,
        "answers": answers,
        "exit_code": result.returncode,
    }


def dns_test_topology(config_path: Path = CONFIG_PATH) -> tuple[str, list[str]]:
    try:
        config = tomllib.loads(config_path.read_text(encoding="utf-8"))
        server = config["server"]
        listen_address = str(server["listen_address"])
        upstreams = server["default_upstream"]
    except (OSError, KeyError, ValueError, tomllib.TOMLDecodeError):
        raise GateFailure("generated Leshy test DNS configuration is unreadable")
    if not isinstance(upstreams, list) or not all(isinstance(item, str) for item in upstreams):
        raise GateFailure("generated Leshy default_upstream is not a string list")
    if listen_address != LESHY_DNS_LISTENER or upstreams != [DNS_STUB_UPSTREAM]:
        raise GateFailure(
            "test DNS topology mismatch; expected Leshy listener "
            f"{LESHY_DNS_LISTENER} and only upstream {DNS_STUB_UPSTREAM}"
        )
    return listen_address, upstreams


def leshy_fixture_dns_probe(
    query_name: str, config_path: Path = CONFIG_PATH
) -> dict[str, Any]:
    try:
        listen_address, upstreams = dns_test_topology(config_path)
        host, port_text = listen_address.rsplit(":", 1)
        port = int(port_text)
    except (GateFailure, ValueError):
        return {"ok": False, "status": "invalid_test_topology", "answer_count": 0}
    result = dns_query(host, port, query_name)
    return {
        "ok": result["exit_code"] == 0
        and result["status"] == "NOERROR"
        and result["answer_count"] == 1
        and result["answers"] == [DNS_FIXTURE_A],
        "status": result["status"],
        "answer_count": result["answer_count"],
        "answers": result["answers"],
        "query_name": query_name,
        "listener": listen_address,
        "upstreams": upstreams,
    }


def assert_system_dns_disabled(status: str) -> None:
    if not re.search(r"(?im)^System DNS mode:\s*disabled\s*$", status):
        raise GateFailure("system DNS must already be disabled for the scoped fixture test")


def assert_dns_stub_port_free() -> None:
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        try:
            probe.bind(("127.0.0.1", DNS_STUB_PORT))
        except OSError as exc:
            raise GateFailure(
                f"test DNS stub port 127.0.0.1:{DNS_STUB_PORT} is already occupied"
            ) from exc


def start_dns_fixture(path: Path, scope_suffix: str) -> subprocess.Popen:
    if not path.is_file():
        raise GateFailure("tracked DNS fixture path is missing")
    assert_dns_stub_port_free()
    process = subprocess.Popen(
        [sys.executable, str(path)],
        env={
            "DNS_STUB_PORT": str(DNS_STUB_PORT),
            "DNS_STUB_ALLOWED_SUFFIX": scope_suffix,
        },
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    try:
        deadline = time.monotonic() + 5.0
        ready_name = f"ready.{scope_suffix}"
        while time.monotonic() < deadline:
            if process.poll() is not None:
                raise GateFailure("the test DNS fixture exited during startup")
            answer = dns_query("127.0.0.1", DNS_STUB_PORT, ready_name)
            if (
                answer["status"] == "NOERROR"
                and answer["answer_count"] == 1
                and answer["answers"] == [DNS_FIXTURE_A]
            ):
                refused = dns_query("127.0.0.1", DNS_STUB_PORT, "example.com")
                if refused["status"] != "REFUSED" or refused["answer_count"] != 0:
                    raise GateFailure("the scoped DNS fixture did not refuse out-of-scope names")
                assert_dns_fixture_running(process, "after readiness probes")
                return process
            time.sleep(0.1)
        raise GateFailure("the scoped DNS fixture did not answer its readiness query")
    except Exception:
        stop_dns_fixture(process)
        raise


def stop_dns_fixture(process: subprocess.Popen) -> None:
    if process.poll() is None:
        process.terminate()
    try:
        process.wait(timeout=5.0)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait(timeout=5.0)


def assert_dns_fixture_running(process: subprocess.Popen, phase: str) -> None:
    if process.poll() is not None:
        raise GateFailure(f"the owned DNS test fixture exited {phase}")


def capture_state(
    dns_query_name: str | None,
    leshy_config_path: Path = CONFIG_PATH,
    *,
    exclude_synthetic_secret: bool = False,
) -> dict[str, Any]:
    snapshot = api_snapshot()
    assert_managed_direct(snapshot)
    try:
        leshy_config_sha = hashlib.sha256(leshy_config_path.read_bytes()).hexdigest()
    except OSError as exc:
        raise GateFailure("generated Leshy configuration is not readable") from exc
    protected_hashes = protected_profile_hashes(exclude_synthetic_secret=exclude_synthetic_secret)
    fixture_dns = (
        {"ok": None, "status": "not_probed"}
        if dns_query_name is None
        else leshy_fixture_dns_probe(dns_query_name, leshy_config_path)
    )
    return {
        "version": command(["dpkg-query", "-W", "-f=${Version}", "kikimora"]),
        "active_profile": snapshot.get("active_profile"),
        "profile_defaults": snapshot.get("profile_defaults", {}),
        "role_signature": role_signature(snapshot),
        "routes": command(["ip", "route", "show", "table", "main"]),
        "rules": command(["ip", "rule", "show"]),
        "resolver": normalize_resolver(command(["resolvectl", "status"])),
        "dns_status": command(["kk", "dns", "status"]),
        "leshy_config_sha256": leshy_config_sha,
        **protected_hashes,
        "leshy_fixture_dns": fixture_dns,
    }


def state_digest(value: Any) -> str:
    raw = json.dumps(value, sort_keys=True, separators=(",", ":")).encode("utf-8")
    return hashlib.sha256(raw).hexdigest()


def evidence_state(value: dict[str, Any]) -> dict[str, Any]:
    return {
        "package_version": value["version"],
        "active_profile": value["active_profile"],
        "profile_default": value["profile_defaults"].get(PROFILE_NAME),
        "role_names": [item["id"] for item in value["role_signature"]],
        "route_table_sha256": state_digest(value["routes"]),
        "policy_rules_sha256": state_digest(value["rules"]),
        "resolver_state_sha256": state_digest(value["resolver"]),
        "dns_mode_sha256": state_digest(value["dns_status"]),
        "leshy_config_sha256": value["leshy_config_sha256"],
        "awg_profile_sha256": value["awg_profile_sha256"],
        "secret_tree_sha256": value["secret_tree_sha256"],
        "leshy_fixture_dns": value["leshy_fixture_dns"],
    }


def assert_unchanged(
    before: dict[str, Any], after: dict[str, Any], *, compare_config: bool = True
) -> None:
    keys = [
        "active_profile",
        "profile_defaults",
        "role_signature",
        "routes",
        "rules",
        "resolver",
        "dns_status",
        "awg_profile_sha256",
        "secret_tree_sha256",
    ]
    if compare_config:
        keys.append("leshy_config_sha256")
    for key in keys:
        if before[key] != after[key]:
            raise GateFailure(f"protected baseline changed: {key}")


def write_dropin(unit: str, content: str, name: str = DROPIN_NAME) -> Path:
    directory = Path("/run/systemd/system") / f"{unit}.d"
    path = directory / name
    if path.exists():
        raise GateFailure(f"refusing to overwrite an existing drop-in for {unit}")
    directory.mkdir(mode=0o755, parents=True, exist_ok=True)
    fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o644)
    with os.fdopen(fd, "w", encoding="utf-8") as stream:
        stream.write(content)
        stream.flush()
        os.fsync(stream.fileno())
    return path


def remove_dropin(path: Path | None) -> None:
    if path is None:
        return
    try:
        path.unlink()
    except FileNotFoundError:
        return
    try:
        path.parent.rmdir()
    except OSError:
        pass


def create_runtime_test_dir() -> Path:
    try:
        path = Path(tempfile.mkdtemp(prefix=TEST_CONFIG_PREFIX, dir="/run"))
        os.chmod(path, 0o700)
    except OSError as exc:
        raise GateFailure("cannot create the temporary Leshy config directory under /run") from exc
    info = path.stat()
    if info.st_uid != 0 or info.st_mode & 0o077:
        raise GateFailure("temporary Leshy config directory is not root-only")
    return path


def _unquoted(text: str) -> str:
    return re.sub(r'"(?:[^"\\]|\\.)*"|\'(?:[^\'\\]|\\.)*\'', '""', text)


def _value_depth(text: str) -> int:
    cleaned = _unquoted(text)
    return cleaned.count("[") + cleaned.count("{") - cleaned.count("]") - cleaned.count("}")


def rewrite_server_fields(text: str) -> str:
    """Change only the listener and upstream in a generated Leshy config."""
    try:
        original = tomllib.loads(text)
    except tomllib.TOMLDecodeError as exc:
        raise GateFailure("generated Leshy config is not valid TOML") from exc
    if not isinstance(original.get("server"), dict):
        raise GateFailure("generated Leshy config has no server table")
    lines = text.splitlines(keepends=True)
    headers = [i for i, line in enumerate(lines) if line.strip() == "[server]"]
    if len(headers) != 1:
        raise GateFailure("generated Leshy config must contain exactly one [server] table")
    start = headers[0]
    end = next(
        (
            i for i in range(start + 1, len(lines))
            if re.match(r"^\s*\[{1,2}[^\]]+\]{1,2}\s*(?:#.*)?$", lines[i])
        ),
        len(lines),
    )
    replacements = {
        "listen_address": json.dumps(LESHY_DNS_LISTENER),
        "default_upstream": json.dumps([DNS_STUB_UPSTREAM], separators=(",", ":")),
    }
    for key, value in replacements.items():
        pattern = re.compile(rf"^\s*{re.escape(key)}\s*=")
        matches = [i for i in range(start + 1, end) if pattern.match(lines[i])]
        if len(matches) > 1:
            raise GateFailure(f"generated Leshy config has duplicate server.{key} fields")
        if not matches:
            if key in original["server"]:
                raise GateFailure(f"generated Leshy server.{key} is not a single-line field")
            replacement = f"{key} = {value}\n"
            lines.insert(end, replacement)
            end += 1
            continue
        first = matches[0]
        # A generated value may span several lines (e.g. a multi-line array),
        # so consume the whole balanced value span before replacing it.
        last = first
        depth = _value_depth(lines[first])
        while depth > 0:
            last += 1
            if last >= end:
                raise GateFailure(f"generated Leshy server.{key} has an unterminated value")
            depth += _value_depth(lines[last])
        lines[first : last + 1] = [f"{key} = {value}\n"]
        end -= last - first
    rendered = "".join(lines)
    try:
        changed = tomllib.loads(rendered)
    except tomllib.TOMLDecodeError as exc:
        raise GateFailure("temporary Leshy config is not valid TOML") from exc
    expected = copy.deepcopy(original)
    expected["server"]["listen_address"] = LESHY_DNS_LISTENER
    expected["server"]["default_upstream"] = [DNS_STUB_UPSTREAM]
    if changed != expected:
        raise GateFailure("test config changed Leshy settings beyond listener/upstream")
    return rendered


def create_test_config(source: Path, test_dir: Path) -> Path:
    try:
        text = source.read_text(encoding="utf-8")
        rendered = rewrite_server_fields(text)
        path = test_dir / "config.toml"
        fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            stream.write(rendered)
            stream.flush()
            os.fsync(stream.fileno())
    except (OSError, UnicodeError) as exc:
        raise GateFailure("cannot create the root-only temporary Leshy test config") from exc
    info = path.stat()
    if info.st_uid != 0 or info.st_mode & 0o077:
        raise GateFailure("temporary Leshy config is not root-only")
    dns_test_topology(path)
    return path


def unit_exec_argv(unit: str, property_name: str = "ExecStart") -> list[str]:
    raw = unit_show(unit, [property_name]).get(property_name, "")
    marker = "argv[]="
    start = raw.find(marker)
    end = raw.find(" ; ignore_errors=", start)
    if start < 0 or end < 0:
        raise GateFailure(f"cannot read effective {property_name} argv for {unit}")
    try:
        argv = shlex.split(raw[start + len(marker) : end])
    except ValueError as exc:
        raise GateFailure(f"cannot parse effective {property_name} argv for {unit}") from exc
    if not argv:
        raise GateFailure(f"effective {property_name} argv is empty for {unit}")
    return argv


def systemd_arg(value: str) -> str:
    if any(char in value for char in ("\x00", "\r", "\n")):
        raise GateFailure("systemd command argument contains a control character")
    return '"' + value.replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%") + '"'


def systemd_execstart(argv: list[str]) -> str:
    return " ".join(systemd_arg(arg) for arg in argv)


def core_config_path(argv: list[str]) -> Path:
    indexes = [i for i, arg in enumerate(argv) if arg == "--leshy-config"]
    if not indexes:
        return CONFIG_PATH
    if len(indexes) != 1 or indexes[0] + 1 >= len(argv):
        raise GateFailure("Core has an invalid --leshy-config argument")
    return Path(argv[indexes[0] + 1])


def assert_unit_config_paths(expected: Path) -> None:
    core_argv = unit_exec_argv("kikimora-core.service")
    leshy_argv = unit_exec_argv("leshy.service")
    if core_argv[:2] != ["/usr/local/bin/kikimora-core", "serve"]:
        raise GateFailure("Core unit is not using the packaged serve command")
    if core_config_path(core_argv) != expected:
        raise GateFailure("Core is not using the expected Leshy config path")
    if leshy_argv != ["/usr/local/bin/leshy", str(expected)]:
        raise GateFailure("Leshy is not using the same config path as Core")


def create_path_dropins(test_config_path: Path) -> list[Path]:
    core_argv = unit_exec_argv("kikimora-core.service")
    if core_argv[:2] != ["/usr/local/bin/kikimora-core", "serve"]:
        raise GateFailure("Core unit is not using the packaged serve command")
    if core_config_path(core_argv) != CONFIG_PATH:
        raise GateFailure("Core already overrides its package Leshy config path")
    leshy_argv = unit_exec_argv("leshy.service")
    if leshy_argv != ["/usr/local/bin/leshy", str(CONFIG_PATH)]:
        raise GateFailure("Leshy does not use the packaged config path")
    core_argv.extend(["--leshy-config", str(test_config_path)])
    leshy_argv[1] = str(test_config_path)
    core_dropin = write_dropin(
        "kikimora-core.service",
        "[Service]\nExecStart=\nExecStart=" + systemd_execstart(core_argv) + "\n",
        PATH_DROPIN_NAME,
    )
    try:
        leshy_dropin = write_dropin(
            "leshy.service",
            "[Service]\nExecStart=\nExecStart=" + systemd_execstart(leshy_argv) + "\n",
            PATH_DROPIN_NAME,
        )
    except Exception:
        remove_dropin(core_dropin)
        raise
    return [core_dropin, leshy_dropin]


def install_restart_dropins(owned: list[Path], restart: list[Path]) -> None:
    created: list[Path] = []
    try:
        for unit in UNITS:
            created.append(
                # This proof restarts Core and Leshy far more often than an
                # operator ever would. Default start limiting (5 starts per 10 s)
                # then refuses a legitimate restart with start-limit-hit and
                # aborts the run mid-retirement. Disable it for the duration of
                # the test; Restart=no still prevents automatic retries.
                write_dropin(
                    unit,
                    "[Unit]\nStartLimitIntervalSec=0\n\n[Service]\nRestart=no\n",
                    RESTART_DROPIN_NAME,
                )
            )
    except Exception:
        for path in created:
            remove_dropin(path)
        raise
    owned.extend(created)
    restart.extend(created)


def restore_standard_paths(
    *,
    test_config_path: Path,
    path_dropins: list[Path],
    restart_dropins: list[Path],
    owned_dropins: list[Path],
    dependencies: dict[str, dict[str, str]],
    original_state: dict[str, Any],
    test_core_invocation: str,
    test_leshy_invocation: str,
    original_config_sha256: str,
) -> dict[str, Any]:
    assert_no_pending_profile_switch()
    record = lifecycle()
    if record.get("adds") or record.get("retirements"):
        raise GateFailure("refusing path restoration while lifecycle state remains")
    if any(job["unit"] in UNITS for job in jobs_for()):
        raise GateFailure("refusing path restoration while Core/Leshy jobs remain pending")

    command(["systemctl", "stop", "kikimora-core.service", "leshy.service"], timeout=30.0)
    for unit in UNITS:
        if unit_show(unit, ["ActiveState"]).get("ActiveState") != "inactive":
            raise GateFailure(f"{unit} did not stop before restoring package config paths")
    if lifecycle().get("adds") or lifecycle().get("retirements"):
        raise GateFailure("lifecycle state changed while stopping for path restoration")
    if any(job["unit"] in UNITS for job in jobs_for()):
        raise GateFailure("Core/Leshy has a pending job before package-path startup")
    assert_no_pending_profile_switch()

    for path in list(path_dropins):
        remove_dropin(path)
        path_dropins.remove(path)
        if path in owned_dropins:
            owned_dropins.remove(path)
    command(["systemctl", "daemon-reload"])
    assert_unit_config_paths(CONFIG_PATH)
    if unit_dependencies() != dependencies:
        raise GateFailure("removing test-path overrides changed service dependencies")

    try:
        command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
    except subprocess.TimeoutExpired as exc:
        pending = [job for job in jobs_for() if job["unit"] in UNITS]
        if pending:
            raise GateFailure(
                "package-path recovery timed out with Core/Leshy jobs pending; "
                "Restart=no and the temporary config are preserved"
            ) from exc
        raise GateFailure("package-path recovery timed out on its first attempt") from exc
    wait_active(UNITS, 75.0)
    restored_snapshot, restored_core, restored_leshy = coherent_startup_snapshot(20.0)
    assert_managed_direct(restored_snapshot)
    if find_role(restored_snapshot, ROLE_NAME) is not None:
        raise GateFailure("retired synthetic role reappeared during package-path recovery")
    if lifecycle().get("adds") or lifecycle().get("retirements"):
        raise GateFailure("package-path recovery created or retained lifecycle state")
    if any(job["unit"] in UNITS for job in jobs_for()):
        raise GateFailure("Core/Leshy has a pending job after package-path recovery")
    assert_unit_config_paths(CONFIG_PATH)

    core_state = unit_show(
        "kikimora-core.service", ["ActiveState", "InvocationID", "NRestarts", "Restart"]
    )
    leshy_state = unit_show(
        "leshy.service",
        ["ActiveState", "InvocationID", "NRestarts", "Restart", "ExecStartPre", "Result"],
    )
    if core_state.get("Restart") != "no" or leshy_state.get("Restart") != "no":
        raise GateFailure("package-path recovery did not retain the temporary restart guard")
    if (
        core_state.get("InvocationID") != restored_core.get("InvocationID")
        or leshy_state.get("InvocationID") != restored_leshy.get("InvocationID")
        or core_state.get("InvocationID") == test_core_invocation
        or leshy_state.get("InvocationID") == test_leshy_invocation
    ):
        raise GateFailure("package-path recovery invocation identities are inconsistent")
    prestart = leshy_state.get("ExecStartPre", "")
    if "wait-leshy-startup" not in prestart or "code=exited" not in prestart or "status=0" not in prestart:
        raise GateFailure("package-path Leshy ExecStartPre did not pass")
    if leshy_state.get("Result") != "success":
        raise GateFailure("Leshy did not start successfully on the package config path")

    restored_state = capture_state(None, CONFIG_PATH)
    assert_system_dns_disabled(restored_state["dns_status"])
    if hashlib.sha256(CONFIG_PATH.read_bytes()).hexdigest() != original_config_sha256:
        raise GateFailure("production Leshy config changed during fixture acceptance")
    assert_unchanged(original_state, restored_state)

    for path in list(restart_dropins):
        remove_dropin(path)
        restart_dropins.remove(path)
        if path in owned_dropins:
            owned_dropins.remove(path)
    command(["systemctl", "daemon-reload"])
    for unit in UNITS:
        props = unit_show(unit, ["ActiveState", "Restart", "InvocationID"])
        if props.get("ActiveState") != "active" or props.get("Restart") != "on-failure":
            raise GateFailure(f"standard service policy was not restored for {unit}")
    if unit_dependencies() != dependencies:
        raise GateFailure("service dependencies changed after restart-policy restoration")
    if (
        unit_show("kikimora-core.service", ["InvocationID"]).get("InvocationID")
        != core_state.get("InvocationID")
        or unit_show("leshy.service", ["InvocationID"]).get("InvocationID")
        != leshy_state.get("InvocationID")
    ):
        raise GateFailure("restoring restart policy unexpectedly restarted a service")
    if test_config_path == CONFIG_PATH:
        raise GateFailure("temporary and package Leshy config paths are not isolated")
    return {
        "core_invocation": core_state["InvocationID"],
        "leshy_invocation": leshy_state["InvocationID"],
        "core_config_path": str(core_config_path(unit_exec_argv("kikimora-core.service"))),
        "leshy_config_path": unit_exec_argv("leshy.service")[1],
        "system_dns_mode": "disabled",
        "production_config_sha256": original_config_sha256,
    }


def save_evidence(value: dict[str, Any]) -> None:
    EVIDENCE_DIR.mkdir(mode=0o700, parents=True, exist_ok=True)
    if EVIDENCE_DIR.stat().st_uid != 0 or EVIDENCE_DIR.stat().st_mode & 0o077:
        raise GateFailure("VM evidence directory is not root-only")
    fd, temporary_name = tempfile.mkstemp(prefix=".retirement-", dir=EVIDENCE_DIR)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            json.dump(value, stream, indent=2, sort_keys=True)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary_name, EVIDENCE_PATH)
        os.chmod(EVIDENCE_PATH, 0o600)
    finally:
        try:
            os.unlink(temporary_name)
        except FileNotFoundError:
            pass


def jobs_for(unit: str | None = None) -> list[dict[str, str]]:
    output = command(["systemctl", "list-jobs", "--no-legend", "--no-pager"])
    jobs = []
    for line in output.splitlines():
        fields = line.split()
        if len(fields) >= 4 and (unit is None or fields[1] == unit):
            jobs.append(
                {"id": fields[0], "unit": fields[1], "type": fields[2], "state": fields[3]}
            )
    return jobs


def monitor_jobs(stop: threading.Event, observations: list[dict[str, str]]) -> None:
    while not stop.is_set():
        try:
            observations.extend(jobs_for("leshy.service"))
        except (GateFailure, subprocess.TimeoutExpired):
            pass
        stop.wait(0.025)


def wait_active(units: tuple[str, ...], timeout: float) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if all(unit_show(unit, ["ActiveState"]).get("ActiveState") == "active" for unit in units):
            if not [job for job in jobs_for() if job["unit"] in units]:
                return
        time.sleep(0.1)
    raise GateFailure("Core/Leshy did not become active with no pending Leshy job")


def coherent_startup_snapshot(timeout: float) -> tuple[dict[str, Any], dict[str, str], dict[str, str]]:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            core_before = unit_show("kikimora-core.service", ["ActiveState", "InvocationID"])
            leshy_before = unit_show("leshy.service", ["ActiveState", "InvocationID"])
            snapshot = api_snapshot(timeout=5.0)
            core_after = unit_show("kikimora-core.service", ["ActiveState", "InvocationID"])
            leshy_after = unit_show("leshy.service", ["ActiveState", "InvocationID"])
            retirement = find_retirement(lifecycle(), ROLE_NAME)
            if (
                core_before == core_after
                and leshy_before == leshy_after
                and core_after.get("ActiveState") == "active"
                and leshy_after.get("ActiveState") == "active"
                and core_after.get("InvocationID")
                and leshy_after.get("InvocationID")
                and snapshot.get("startup_ready") is True
                and snapshot.get("route_authority_ready") is True
                and snapshot.get("core_state") == "Ready"
                and retirement is None
            ):
                return snapshot, core_after, leshy_after
        except (GateFailure, OSError, subprocess.TimeoutExpired, json.JSONDecodeError):
            pass
        time.sleep(0.1)
    raise GateFailure(
        "Core/Leshy did not produce a coherent Ready snapshot with stable invocations, "
        "route authority, and a cleared retirement tombstone"
    )


def ordered_job_states(observations: list[dict[str, str]]) -> dict[str, dict[str, Any]]:
    by_id: dict[str, dict[str, Any]] = {}
    for observation in observations:
        current = by_id.setdefault(
            observation["id"], {"unit": observation["unit"], "type": observation["type"], "states": []}
        )
        if current["unit"] != observation["unit"] or current["type"] != observation["type"]:
            raise GateFailure("a systemd job identity changed during startup")
        states = current["states"]
        if not states or states[-1] != observation["state"]:
            states.append(observation["state"])
    return by_id


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--dns-stub",
        required=True,
        help="path to the tracked linux/tests/toad/fixtures/dns-stub.py on this VM",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    if os.geteuid() != 0:
        raise GateFailure("run this installed-systemd acceptance as root")
    if command(["dpkg-query", "-W", "-f=${Version}", "kikimora"]) != EXPECTED_VERSION:
        raise GateFailure("the expected diagnostic candidate is not installed")
    if not EVIDENCE_DIR.is_dir() or not (EVIDENCE_DIR / "baseline.after-upgrade.txt").is_file():
        raise GateFailure("the protected pre-upgrade backup and baseline are missing")
    if not (EVIDENCE_DIR / "kikimora-system-data.tar.gz").is_file():
        raise GateFailure("the protected VPN/configuration archive is missing")
    if not (EVIDENCE_DIR / "kikimora_1.4.0+diag.20261207.12_amd64.deb").is_file():
        raise GateFailure("the protected installed-version recovery package is missing")
    if not CONFIG_PATH.is_file():
        raise GateFailure("generated Leshy config is missing")
    dns_status_before = command(["kk", "dns", "status"])
    assert_system_dns_disabled(dns_status_before)
    assert_dns_stub_port_free()

    backup_stat = EVIDENCE_DIR.stat()
    if backup_stat.st_uid != 0 or backup_stat.st_mode & 0o077:
        raise GateFailure("protected VM backup directory permissions changed")
    if EVIDENCE_PATH.exists() or JOURNAL_PATH.exists():
        print("FAIL: refusing to overwrite evidence from an earlier acceptance attempt", file=sys.stderr)
        return 1

    initial_lifecycle = lifecycle()
    if initial_lifecycle.get("adds") or initial_lifecycle.get("retirements"):
        raise GateFailure("a managed-role lifecycle operation is already pending")
    assert_no_pending_profile_switch()
    if any(job["unit"] in UNITS for job in jobs_for()):
        raise GateFailure("Core/Leshy already has a pending systemd job")
    if find_role(api_snapshot(), ROLE_NAME) is not None:
        raise GateFailure("the synthetic role name is already in use")
    try:
        stale_stages = list(ROLE_STAGE_DIR.iterdir()) if ROLE_STAGE_DIR.exists() else []
    except OSError as exc:
        raise GateFailure("the managed-role staging directory cannot be inspected") from exc
    if stale_stages:
        raise GateFailure("the managed-role staging directory is not empty")
    if (TOAD_CONFIG_DIR / f"{ROLE_NAME}.toml").exists():
        raise GateFailure("the synthetic role already has an active TOML")
    synthetic_secret_path = SECRETS_DIR / f"{ROLE_NAME}.password"
    try:
        synthetic_secret_path.lstat()
    except FileNotFoundError:
        pass
    except OSError as exc:
        raise GateFailure("the synthetic OpenConnect secret path cannot be inspected") from exc
    else:
        raise GateFailure("the synthetic OpenConnect password path already exists")

    core_original = unit_show(
        "kikimora-core.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
    )
    leshy_original = unit_show(
        "leshy.service",
        [
            "ActiveState", "Restart", "NRestarts", "InvocationID", "ExecStartPre",
            "Result", "RefuseManualStop",
        ],
    )
    if core_original.get("ActiveState") != "active" or leshy_original.get("ActiveState") != "active":
        raise GateFailure("Core and Leshy must both be active before the test")
    if core_original.get("Restart") != "on-failure" or leshy_original.get("Restart") != "on-failure":
        raise GateFailure("the production restart policies are not at their expected baseline")
    if leshy_original.get("RefuseManualStop", "").lower() in ("yes", "true", "1"):
        raise GateFailure("Leshy already refuses manual stop before the test")
    dependencies = unit_dependencies()
    assert_startup_dependencies(dependencies)
    if "wait-leshy-startup" not in leshy_original.get("ExecStartPre", ""):
        raise GateFailure("the installed Leshy ExecStartPre startup check is missing")
    if not core_original.get("InvocationID") or not leshy_original.get("InvocationID"):
        raise GateFailure("the running Core or Leshy invocation has no identity")
    assert_unit_config_paths(CONFIG_PATH)
    original_config_sha256 = hashlib.sha256(CONFIG_PATH.read_bytes()).hexdigest()
    original_state = capture_state(None, CONFIG_PATH)
    assert_system_dns_disabled(original_state["dns_status"])

    dns_scope_suffix = f"r8a-retirement-{uuid.uuid4().hex}.test"
    dns_before_name = f"before.{dns_scope_suffix}"
    dns_after_name = f"after.{dns_scope_suffix}"
    evidence: dict[str, Any] = {
        "started_at_utc": datetime.now(timezone.utc).isoformat(),
        "candidate": EXPECTED_VERSION,
        "scenario": "synthetic disconnected OpenConnect managed-role retirement",
        "role": ROLE_NAME,
        "dns_fixture": {
            "listener": LESHY_DNS_LISTENER,
            "upstream": DNS_STUB_UPSTREAM,
            "stub_port": DNS_STUB_PORT,
            "scope_suffix": dns_scope_suffix,
            "before_query": dns_before_name,
            "after_query": dns_after_name,
            "expected_a": DNS_FIXTURE_A,
            "system_dns_mode": "disabled",
            "config_path": "not-created",
            "source_config_sha256": original_config_sha256,
        },
        "steps": [],
        "result": "running",
    }
    owned_dropins: list[Path] = []
    path_dropins: list[Path] = []
    restart_dropins: list[Path] = []
    creation_attempted = False
    removal_attempted = False
    tombstone_operation_id = ""
    tombstone_original_phase = ""
    tombstone_last_observation: dict[str, Any] = {
        "present": False,
        "phase": "not_observed",
        "operation_id": "",
    }
    refusal_dropin: Path | None = None
    dns_fixture_process: subprocess.Popen | None = None
    test_config_dir: Path | None = None
    test_config_path: Path | None = None
    restoration_complete = False
    restoration_attempted = False
    preserve_runtime = False
    retirement_proof_complete = False
    test_core_invocation = core_original["InvocationID"]
    test_leshy_invocation = leshy_original["InvocationID"]
    try:
        test_config_dir = create_runtime_test_dir()
        test_config_path = create_test_config(CONFIG_PATH, test_config_dir)
        evidence["dns_fixture"]["config_path"] = str(test_config_path)
        evidence["dns_fixture"]["test_config_sha256"] = hashlib.sha256(
            test_config_path.read_bytes()
        ).hexdigest()
        dns_fixture_process = start_dns_fixture(Path(args.dns_stub), dns_scope_suffix)
        evidence["dns_fixture"]["pid"] = dns_fixture_process.pid
        path_dropins.extend(create_path_dropins(test_config_path))
        owned_dropins.extend(path_dropins)
        install_restart_dropins(owned_dropins, restart_dropins)
        command(["systemctl", "daemon-reload"])
        if unit_dependencies() != dependencies:
            raise GateFailure("temporary config overrides changed service dependencies")
        for unit in UNITS:
            if unit_show(unit, ["Restart"]).get("Restart") != "no":
                raise GateFailure(f"temporary Restart=no was not loaded for {unit}")
        command(["systemctl", "stop", "kikimora-core.service", "leshy.service"], timeout=30.0)
        for unit in UNITS:
            if unit_show(unit, ["ActiveState"]).get("ActiveState") != "inactive":
                raise GateFailure(f"{unit} did not stop to activate the scoped test config")
        if lifecycle().get("adds") or lifecycle().get("retirements"):
            raise GateFailure("lifecycle state appeared before the test config startup")
        if any(job["unit"] in UNITS for job in jobs_for()):
            raise GateFailure("Core/Leshy has a pending job before test config startup")
        assert_no_pending_profile_switch()
        command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
        wait_active(UNITS, 75.0)
        staged_snapshot, staged_core, staged_leshy = coherent_startup_snapshot(20.0)
        assert_managed_direct(staged_snapshot)
        assert_unit_config_paths(test_config_path)
        if lifecycle().get("adds") or lifecycle().get("retirements"):
            raise GateFailure("test config startup changed managed-role lifecycle state")
        if any(job["unit"] in UNITS for job in jobs_for()):
            raise GateFailure("Core/Leshy has a pending job after test config startup")
        staged_leshy_details = unit_show("leshy.service", ["Restart", "ExecStartPre", "Result"])
        staged_core_details = unit_show("kikimora-core.service", ["Restart"])
        prestart = staged_leshy_details.get("ExecStartPre", "")
        if "wait-leshy-startup" not in prestart or "code=exited" not in prestart or "status=0" not in prestart:
            raise GateFailure("test-path Leshy ExecStartPre did not pass")
        if staged_leshy_details.get("Result") != "success":
            raise GateFailure("Leshy did not start successfully on the temporary config")
        if staged_leshy_details.get("Restart") != "no" or staged_core_details.get("Restart") != "no":
            raise GateFailure("test config startup did not retain the temporary restart guard")
        core_before = unit_show(
            "kikimora-core.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
        )
        leshy_before = unit_show(
            "leshy.service", ["ActiveState", "Restart", "NRestarts", "InvocationID", "ExecStartPre", "Result", "RefuseManualStop"]
        )
        if (
            core_before.get("Restart") != "no"
            or leshy_before.get("Restart") != "no"
            or core_before.get("InvocationID") != staged_core.get("InvocationID")
            or leshy_before.get("InvocationID") != staged_leshy.get("InvocationID")
            or core_before.get("NRestarts") != core_original.get("NRestarts")
            or leshy_before.get("NRestarts") != leshy_original.get("NRestarts")
        ):
            raise GateFailure("test config startup identity or automatic-restart count changed")
        test_core_invocation = core_before["InvocationID"]
        test_leshy_invocation = leshy_before["InvocationID"]

        before = capture_state(dns_before_name, test_config_path)
        assert_dns_fixture_running(dns_fixture_process, "after the preflight Leshy fixture query")
        assert_system_dns_disabled(before["dns_status"])
        if before["version"] != EXPECTED_VERSION:
            raise GateFailure("package version changed during preflight")
        if hashlib.sha256(CONFIG_PATH.read_bytes()).hexdigest() != original_config_sha256:
            raise GateFailure("production Leshy config changed while staging the fixture")
        evidence["before"] = evidence_state(before)
        evidence["fixture_dns_before"] = before["leshy_fixture_dns"]
        evidence["staged_start"] = {
            "core_invocation": test_core_invocation,
            "leshy_invocation": test_leshy_invocation,
            "core_config_path": str(core_config_path(unit_exec_argv("kikimora-core.service"))),
            "leshy_config_path": unit_exec_argv("leshy.service")[1],
        }
        save_evidence(evidence)
        if not before["leshy_fixture_dns"].get("ok"):
            probe = before["leshy_fixture_dns"]
            raise GateFailure(
                f"preflight Leshy fixture DNS query failed (status={probe.get('status')}, "
                f"answers={probe.get('answer_count')}, values={probe.get('answers')})"
            )

        snapshot = api_snapshot()
        assert_managed_direct(snapshot)
        assert_no_pending_profile_switch()
        creation_attempted = True
        response = api_call(
            "CreateOpenConnectTunnel",
            timeout=60.0,
            openconnect={
                "name": ROLE_NAME,
                "profile": PROFILE_NAME,
                "gateway": "vpn.invalid",
                "username": "synthetic-acceptance-only",
                "auth_method": "password",
                "secret": "synthetic-not-a-real-credential",
            },
        )
        if not response.get("ok"):
            raise GateFailure("Core rejected creation of the synthetic OpenConnect role")
        snapshot = api_snapshot()
        assert_managed_direct(snapshot)
        staged_add, previous_managed_zones = assert_staged_role_add(snapshot)
        evidence["staged_add"] = {
            "operation_id": staged_add["operation_id"],
            "role": ROLE_NAME,
            "zone": staged_add["zone"],
            "generation": staged_add["generation"],
            "config_sha256": staged_add["config_sha256"],
        }
        evidence["steps"].append("synthetic managed OpenConnect role durably staged")
        evidence["before"] = evidence_state(before)
        save_evidence(evidence)

        assert_no_pending_profile_switch()
        if any(job["unit"] in UNITS for job in jobs_for()):
            raise GateFailure("Core/Leshy has a pending job before staged-add promotion")
        promotion_core_before = unit_show(
            "kikimora-core.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
        )
        promotion_leshy_before = unit_show(
            "leshy.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
        )
        if (
            promotion_core_before.get("ActiveState") != "active"
            or promotion_leshy_before.get("ActiveState") != "active"
            or promotion_core_before.get("Restart") != "no"
            or promotion_leshy_before.get("Restart") != "no"
            or promotion_core_before.get("InvocationID") != core_before.get("InvocationID")
            or promotion_leshy_before.get("InvocationID") != leshy_before.get("InvocationID")
            or promotion_core_before.get("NRestarts") != core_before.get("NRestarts")
            or promotion_leshy_before.get("NRestarts") != leshy_before.get("NRestarts")
        ):
            raise GateFailure("Core/Leshy changed unexpectedly after staging the managed add")
        command(["systemctl", "stop", "kikimora-core.service", "leshy.service"], timeout=30.0)
        for unit in UNITS:
            if unit_show(unit, ["ActiveState"]).get("ActiveState") != "inactive":
                raise GateFailure(f"{unit} did not stop for staged-add promotion")
        if any(job["unit"] in UNITS for job in jobs_for()):
            raise GateFailure("Core/Leshy has a pending job before staged-add promotion")
        assert_no_pending_profile_switch()
        stopped_add, stopped_zones = assert_staged_role_inventory(staged_add)
        if stopped_add != staged_add or stopped_zones != previous_managed_zones:
            raise GateFailure("staged-add inventory changed while Core/Leshy stopped")
        command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
        wait_active(UNITS, 75.0)
        promoted_snapshot, promoted_core, promoted_leshy = coherent_startup_snapshot(20.0)
        promoted_role = assert_promoted_role_add(staged_add, previous_managed_zones, promoted_snapshot)
        assert_no_pending_profile_switch()
        assert_unit_config_paths(test_config_path)
        if any(job["unit"] in UNITS for job in jobs_for()):
            raise GateFailure("Core/Leshy has a pending job after staged-add promotion")
        promoted_core_details = unit_show(
            "kikimora-core.service", ["ActiveState", "Restart", "NRestarts", "InvocationID"]
        )
        promoted_leshy_details = unit_show(
            "leshy.service",
            ["ActiveState", "Restart", "NRestarts", "InvocationID", "ExecStartPre", "Result"],
        )
        if (
            promoted_core_details.get("ActiveState") != "active"
            or promoted_leshy_details.get("ActiveState") != "active"
            or promoted_core_details.get("Restart") != "no"
            or promoted_leshy_details.get("Restart") != "no"
            or promoted_core_details.get("InvocationID") != promoted_core.get("InvocationID")
            or promoted_leshy_details.get("InvocationID") != promoted_leshy.get("InvocationID")
            or promoted_core_details.get("NRestarts") != promotion_core_before.get("NRestarts")
            or promoted_leshy_details.get("NRestarts") != promotion_leshy_before.get("NRestarts")
            or promoted_core_details.get("InvocationID") == promotion_core_before.get("InvocationID")
            or promoted_leshy_details.get("InvocationID") == promotion_leshy_before.get("InvocationID")
        ):
            raise GateFailure("staged-add promotion changed a service restart count or invocation unexpectedly")
        prestart = promoted_leshy_details.get("ExecStartPre", "")
        if "wait-leshy-startup" not in prestart or "code=exited" not in prestart or "status=0" not in prestart:
            raise GateFailure("Leshy's startup barrier did not pass during staged-add promotion")
        if promoted_leshy_details.get("Result") != "success":
            raise GateFailure("Leshy did not start successfully after staged-add promotion")

        assert_dns_fixture_running(dns_fixture_process, "after staged-add promotion")
        assert_synthetic_role_secret()
        promoted_state = capture_state(
            dns_before_name, test_config_path, exclude_synthetic_secret=True
        )
        assert_system_dns_disabled(promoted_state["dns_status"])
        if not promoted_state["leshy_fixture_dns"].get("ok"):
            raise GateFailure("the scoped Leshy DNS fixture failed after staged-add promotion")
        if (
            promoted_state["active_profile"] != before["active_profile"]
            or promoted_state["profile_defaults"] != before["profile_defaults"]
        ):
            raise GateFailure("staged-add promotion changed the active profile or its default")
        expected_other_roles = [item for item in before["role_signature"] if item["id"] != ROLE_NAME]
        promoted_other_roles = [
            item for item in promoted_state["role_signature"] if item["id"] != ROLE_NAME
        ]
        if promoted_other_roles != expected_other_roles:
            raise GateFailure("staged-add promotion changed an existing role")
        for key in (
            "routes", "rules", "resolver", "dns_status", "leshy_config_sha256",
            "awg_profile_sha256", "secret_tree_sha256",
        ):
            if promoted_state[key] != before[key]:
                raise GateFailure(f"staged-add promotion changed protected state: {key}")
        test_core_invocation = promoted_core_details["InvocationID"]
        test_leshy_invocation = promoted_leshy_details["InvocationID"]
        core_before = promoted_core_details
        leshy_before = promoted_leshy_details
        evidence["promoted_add"] = {
            "operation_id": staged_add["operation_id"],
            "config_sha256": staged_add["config_sha256"],
            "desired_enabled": bool(promoted_role.get("desired_enabled")),
            "connected": bool((promoted_role.get("session") or {}).get("connected")),
            "core_invocation": test_core_invocation,
            "leshy_invocation": test_leshy_invocation,
            "core_nrestarts": promoted_core_details.get("NRestarts", ""),
            "leshy_nrestarts": promoted_leshy_details.get("NRestarts", ""),
            "leshy_execstartpre_passed": True,
            "synthetic_secret_mode_0600": True,
            "protected_state_unchanged": True,
        }
        evidence["steps"].append("Core startup promoted the disconnected managed role; protected baseline held")
        save_evidence(evidence)

        refusal_dropin = write_dropin(
            "leshy.service", "[Unit]\nRefuseManualStop=yes\n", REFUSAL_DROPIN_NAME
        )
        owned_dropins.append(refusal_dropin)
        command(["systemctl", "daemon-reload"])
        refusal_state = unit_show("leshy.service", ["RefuseManualStop", "ActiveState", "InvocationID", "NRestarts"])
        if refusal_state.get("RefuseManualStop", "").lower() not in ("yes", "true", "1"):
            raise GateFailure("systemd did not load the temporary RefuseManualStop guard")
        if refusal_state.get("InvocationID") != leshy_before.get("InvocationID"):
            raise GateFailure("Leshy invocation changed while installing the restart guard")

        removal_attempted = True
        assert_no_pending_profile_switch()
        remove_response = api_call("RemoveTunnel", timeout=90.0, role=ROLE_NAME)
        if remove_response.get("ok"):
            raise GateFailure("Leshy restart unexpectedly succeeded; no replay tombstone was prepared")
        error = str(remove_response.get("error", ""))
        if "systemctl restart leshy.service" not in error:
            raise GateFailure("role removal failed for a reason other than the guarded Leshy restart")
        record = lifecycle()
        retirement = find_retirement(record, ROLE_NAME)
        if record.get("adds") or retirement is None:
            raise GateFailure("the expected retirement tombstone was not retained")
        if retirement.get("phase") != "resources_clean" or not retirement.get("operation_id"):
            raise GateFailure("the retained tombstone is not the expected resources_clean operation")
        tombstone_operation_id = str(retirement["operation_id"])
        tombstone_original_phase = str(retirement["phase"])
        tombstone_last_observation = {
            "present": True,
            "phase": tombstone_original_phase,
            "operation_id": tombstone_operation_id,
        }
        leshy_after_refusal = unit_show(
            "leshy.service", ["ActiveState", "InvocationID", "NRestarts", "Result"]
        )
        if leshy_after_refusal.get("ActiveState") != "active":
            raise GateFailure("systemd stopped Leshy while refusing the restart")
        if leshy_after_refusal.get("InvocationID") != leshy_before.get("InvocationID"):
            raise GateFailure("Leshy invocation changed despite the restart refusal")
        if leshy_after_refusal.get("NRestarts") != leshy_before.get("NRestarts"):
            raise GateFailure("Leshy restarted while preparing the tombstone")
        if test_config_path.exists() and ROLE_NAME in test_config_path.read_text(encoding="utf-8"):
            raise GateFailure("synthetic role still appears in generated Leshy policy")

        remove_dropin(refusal_dropin)
        command(["systemctl", "daemon-reload"])
        owned_dropins.remove(refusal_dropin)
        refusal_dropin = None
        if unit_show("leshy.service", ["RefuseManualStop"]).get("RefuseManualStop", "").lower() in ("yes", "true", "1"):
            raise GateFailure("temporary Leshy restart guard was not removed")
        evidence["steps"].append("systemd refused the Leshy restart before stop; tombstone retained")
        evidence["retirement"] = {
            "operation_id": tombstone_operation_id,
            "original_phase": tombstone_original_phase,
            "last_observed": tombstone_last_observation,
            "leshy_invocation_before": leshy_before["InvocationID"],
            "leshy_invocation_after_refusal": leshy_after_refusal["InvocationID"],
        }
        save_evidence(evidence)

        for unit in UNITS:
            if unit_show(unit, ["Restart"]).get("Restart") != "no":
                raise GateFailure(f"temporary Restart=no was not retained for {unit}")
        if unit_dependencies() != dependencies:
            raise GateFailure("temporary restart overrides changed service dependencies")

        command(["systemctl", "stop", "kikimora-core.service", "leshy.service"], timeout=30.0)
        for unit in UNITS:
            if unit_show(unit, ["ActiveState"]).get("ActiveState") != "inactive":
                raise GateFailure(f"{unit} did not stop for the controlled start")
        record = lifecycle()
        retirement = find_retirement(record, ROLE_NAME)
        tombstone_last_observation = (
            {
                "present": False,
                "phase": "absent_before_start",
                "operation_id": "",
            }
            if retirement is None
            else {
                "present": True,
                "phase": str(retirement.get("phase", "unknown")),
                "operation_id": str(retirement.get("operation_id", "")),
            }
        )
        evidence["retirement"]["last_observed"] = tombstone_last_observation
        if retirement is None or retirement.get("operation_id") != tombstone_operation_id or retirement.get("phase") != "resources_clean":
            raise GateFailure("the original retirement identity changed before Core startup")
        assert_no_pending_profile_switch()

        jobs: list[dict[str, str]] = []
        monitor_stop = threading.Event()
        monitor = threading.Thread(target=monitor_jobs, args=(monitor_stop, jobs), daemon=True)
        started = datetime.now(timezone.utc)
        monitor.start()
        try:
            try:
                command(["systemctl", "start", "kikimora-core.service"], timeout=100.0)
            except subprocess.TimeoutExpired as exc:
                pending = [job for job in jobs_for() if job["unit"] in UNITS]
                evidence["controlled_start_client_timeout"] = True
                evidence["pending_jobs_after_start_timeout"] = pending
                if pending:
                    raise GateFailure(
                        "systemctl start timed out while Core/Leshy unit jobs remained pending; "
                        "Restart=no overrides are being preserved"
                    ) from exc
                raise GateFailure(
                    "systemctl start client timed out; the first-attempt startup result "
                    "is not accepted even though no Core/Leshy job remains"
                ) from exc
            wait_active(UNITS, 75.0)
            final_snapshot, coherent_core, coherent_leshy = coherent_startup_snapshot(20.0)
        finally:
            monitor_stop.set()
            monitor.join(timeout=3.0)

        unique_jobs = ordered_job_states(jobs)
        if len(unique_jobs) != 1:
            raise GateFailure("did not observe exactly one Leshy startup job")
        job_id, job = next(iter(unique_jobs.items()))
        if job["unit"] != "leshy.service" or job["type"] != "start" or not (
            "waiting" in job["states"]
            and "running" in job["states"]
            and job["states"].index("waiting") < job["states"].index("running")
        ):
            raise GateFailure("the same Leshy start job did not pass waiting to running")

        core_after = unit_show(
            "kikimora-core.service", ["ActiveState", "InvocationID", "NRestarts", "Restart"]
        )
        leshy_after = unit_show(
            "leshy.service",
            ["ActiveState", "InvocationID", "NRestarts", "Restart", "ExecStartPre", "Result"],
        )
        if core_after.get("ActiveState") != "active" or leshy_after.get("ActiveState") != "active":
            raise GateFailure("Core and Leshy are not active after controlled startup")
        if (
            core_after.get("InvocationID") != coherent_core.get("InvocationID")
            or leshy_after.get("InvocationID") != coherent_leshy.get("InvocationID")
        ):
            raise GateFailure("Core or Leshy invocation changed after the coherent startup snapshot")
        if core_after.get("Restart") != "no" or leshy_after.get("Restart") != "no":
            raise GateFailure("controlled startup did not run under temporary Restart=no")
        if core_after.get("NRestarts") != core_before.get("NRestarts"):
            raise GateFailure("Core automatically retried during the controlled startup")
        if leshy_after.get("NRestarts") != leshy_before.get("NRestarts"):
            raise GateFailure("Leshy automatically retried during the controlled startup")
        if not core_after.get("InvocationID") or core_after.get("InvocationID") == core_before.get("InvocationID"):
            raise GateFailure("the controlled Core start did not create a new invocation")
        if leshy_after.get("InvocationID") == leshy_before.get("InvocationID"):
            raise GateFailure("the queued Leshy job did not create a new invocation")
        prestart = leshy_after.get("ExecStartPre", "")
        if "wait-leshy-startup" not in prestart or "code=exited" not in prestart or "status=0" not in prestart:
            raise GateFailure("the first Leshy ExecStartPre did not pass")
        if leshy_after.get("Result") != "success":
            raise GateFailure("the Leshy startup result is not successful")

        assert_managed_direct(final_snapshot)
        if find_role(final_snapshot, ROLE_NAME) is not None:
            raise GateFailure("the retired synthetic role reappeared after startup")
        final_lifecycle = lifecycle()
        final_retirement = find_retirement(final_lifecycle, ROLE_NAME)
        tombstone_last_observation = (
            {"present": False, "phase": "cleared", "operation_id": ""}
            if final_retirement is None
            else {
                "present": True,
                "phase": str(final_retirement.get("phase", "unknown")),
                "operation_id": str(final_retirement.get("operation_id", "")),
            }
        )
        evidence["retirement"]["last_observed"] = tombstone_last_observation
        if final_retirement is not None or final_lifecycle.get("adds"):
            raise GateFailure("the managed-role tombstone was not cleared after both proofs")
        after = capture_state(dns_after_name, test_config_path)
        assert_dns_fixture_running(dns_fixture_process, "after the post-start Leshy query")
        assert_system_dns_disabled(after["dns_status"])
        assert_unchanged(before, after, compare_config=False)
        if hashlib.sha256(CONFIG_PATH.read_bytes()).hexdigest() != original_config_sha256:
            raise GateFailure("production Leshy config changed during retirement replay")
        evidence["fixture_dns_after"] = after["leshy_fixture_dns"]
        if not after["leshy_fixture_dns"].get("ok"):
            probe = after["leshy_fixture_dns"]
            raise GateFailure(
                f"Leshy did not return the scoped fixture answer after controlled startup "
                f"(status={probe.get('status')}, answers={probe.get('answers')})"
            )
        pending_after_dns = [job for job in jobs_for() if job["unit"] in UNITS]
        if pending_after_dns:
            raise GateFailure("Core/Leshy has a pending systemd job after the DNS probe")
        post_dns_snapshot, post_dns_core, post_dns_leshy = coherent_startup_snapshot(10.0)
        assert_managed_direct(post_dns_snapshot)
        post_dns_lifecycle = lifecycle()
        post_dns_retirement = find_retirement(post_dns_lifecycle, ROLE_NAME)
        tombstone_last_observation = (
            {"present": False, "phase": "cleared", "operation_id": ""}
            if post_dns_retirement is None
            else {
                "present": True,
                "phase": str(post_dns_retirement.get("phase", "unknown")),
                "operation_id": str(post_dns_retirement.get("operation_id", "")),
            }
        )
        evidence["retirement"]["last_observed"] = tombstone_last_observation
        if post_dns_retirement is not None or post_dns_lifecycle.get("adds"):
            raise GateFailure("managed-role lifecycle state reappeared after the DNS probe")
        if (
            post_dns_core.get("InvocationID") != coherent_core.get("InvocationID")
            or post_dns_leshy.get("InvocationID") != coherent_leshy.get("InvocationID")
        ):
            raise GateFailure("Core or Leshy invocation changed after the DNS probe")
        retirement_proof_complete = True
        evidence["controlled_start"] = {
            "started_at_utc": started.isoformat(),
            "leshy_job_id": job_id,
            "leshy_job_type": job["type"],
            "leshy_job_states": job["states"],
            "core_invocation": core_after.get("InvocationID", ""),
            "leshy_invocation": leshy_after.get("InvocationID", ""),
            "core_nrestarts": core_after.get("NRestarts", ""),
            "leshy_nrestarts": leshy_after.get("NRestarts", ""),
            "leshy_execstartpre_passed": True,
            "tombstone_cleared": True,
        }
        evidence["after"] = evidence_state(after)
        evidence["steps"].append("same queued Leshy start job passed ExecStartPre; tombstone cleared")
        restoration_attempted = True
        restoration = restore_standard_paths(
            test_config_path=test_config_path,
            path_dropins=path_dropins,
            restart_dropins=restart_dropins,
            owned_dropins=owned_dropins,
            dependencies=dependencies,
            original_state=original_state,
            test_core_invocation=post_dns_core["InvocationID"],
            test_leshy_invocation=post_dns_leshy["InvocationID"],
            original_config_sha256=original_config_sha256,
        )
        restoration_complete = True
        evidence["restoration"] = restoration
        evidence["steps"].append("package config paths and service policies restored after retirement proof")
        stop_dns_fixture(dns_fixture_process)
        dns_fixture_process = None
        evidence["dns_fixture"]["stopped"] = True
        assert_dns_stub_port_free()
        test_config_path.unlink()
        test_config_dir.rmdir()
        test_config_path = None
        test_config_dir = None
        evidence["result"] = "PASS"
        evidence["completed_at_utc"] = datetime.now(timezone.utc).isoformat()
        save_evidence(evidence)
        journal = command(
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
        print(f"PASS: managed retirement startup proof; operation_id={tombstone_operation_id}; leshy_job={job_id}")
        print(f"Evidence: {EVIDENCE_PATH}")
        return 0
    except (GateFailure, OSError, subprocess.TimeoutExpired, json.JSONDecodeError) as exc:
        evidence["result"] = "FAIL"
        evidence["failure"] = str(exc)
        if tombstone_operation_id:
            evidence["retirement"] = {
                "operation_id": tombstone_operation_id,
                "original_phase": tombstone_original_phase,
                "last_observed": tombstone_last_observation,
            }
        try:
            save_evidence(evidence)
        except Exception:
            pass
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    finally:
        if refusal_dropin is not None:
            try:
                remove_dropin(refusal_dropin)
                if refusal_dropin in owned_dropins:
                    owned_dropins.remove(refusal_dropin)
                refusal_dropin = None
                command(["systemctl", "daemon-reload"])
            except Exception:
                evidence["cleanup_warning"] = "temporary Leshy stop guard could not be removed"
                preserve_runtime = True

        if removal_attempted:
            try:
                final_record = lifecycle()
                final_retirement = find_retirement(final_record, ROLE_NAME)
                tombstone_last_observation = (
                    {
                        "present": False,
                        "phase": "cleared" if tombstone_operation_id else "absent",
                        "operation_id": "",
                    }
                    if final_retirement is None
                    else {
                        "present": True,
                        "phase": str(final_retirement.get("phase", "unknown")),
                        "operation_id": str(final_retirement.get("operation_id", "")),
                    }
                )
                if tombstone_operation_id:
                    evidence.setdefault(
                        "retirement",
                        {
                            "operation_id": tombstone_operation_id,
                            "original_phase": tombstone_original_phase,
                        },
                    )["last_observed"] = tombstone_last_observation
                elif final_retirement is not None:
                    tombstone_operation_id = str(final_retirement.get("operation_id", ""))
                    tombstone_original_phase = str(final_retirement.get("phase", "unknown"))
                    evidence["retirement"] = {
                        "operation_id": tombstone_operation_id,
                        "original_phase": tombstone_original_phase,
                        "last_observed": tombstone_last_observation,
                    }
                else:
                    evidence["retirement"] = {
                        "operation_id": "",
                        "original_phase": "unknown",
                        "last_observed": tombstone_last_observation,
                        "outcome": "unknown",
                        "adds_present": bool(final_record.get("adds")),
                    }
                if final_record.get("adds") or final_record.get("retirements"):
                    evidence.setdefault(
                        "cleanup_warning",
                        "did not retry RemoveTunnel; inspect the latest lifecycle observation",
                    )
            except Exception:
                evidence.setdefault(
                    "cleanup_warning",
                    "did not retry RemoveTunnel because lifecycle state could not be verified",
                )

        if not restoration_attempted and not restoration_complete and not preserve_runtime:
            try:
                record = lifecycle()
                pending = [job for job in jobs_for() if job["unit"] in UNITS]
                may_restore = not creation_attempted or retirement_proof_complete
                if record.get("adds") or record.get("retirements") or pending or not may_restore:
                    preserve_runtime = True
                    evidence["pending_jobs_at_cleanup"] = pending
                    evidence["cleanup_warning"] = (
                        "preserved the scoped fixture and unit paths because lifecycle state "
                        "is pending, uncertain, or not yet proved retired"
                    )
                elif restart_dropins:
                    if test_config_path is None:
                        raise GateFailure("temporary config path is missing during recovery")
                    restoration_attempted = True
                    restoration = restore_standard_paths(
                        test_config_path=test_config_path,
                        path_dropins=path_dropins,
                        restart_dropins=restart_dropins,
                        owned_dropins=owned_dropins,
                        dependencies=dependencies,
                        original_state=original_state,
                        test_core_invocation=test_core_invocation,
                        test_leshy_invocation=test_leshy_invocation,
                        original_config_sha256=original_config_sha256,
                    )
                    evidence["restoration"] = restoration
                    restoration_complete = True
                elif path_dropins:
                    core_now = unit_show(
                        "kikimora-core.service", ["ActiveState", "InvocationID", "Restart"]
                    )
                    leshy_now = unit_show(
                        "leshy.service", ["ActiveState", "InvocationID", "Restart"]
                    )
                    if (
                        core_now.get("ActiveState") != "active"
                        or leshy_now.get("ActiveState") != "active"
                        or core_now.get("InvocationID") != core_original.get("InvocationID")
                        or leshy_now.get("InvocationID") != leshy_original.get("InvocationID")
                    ):
                        raise GateFailure("unit state is uncertain while removing unused test paths")
                    for path in list(path_dropins):
                        remove_dropin(path)
                        path_dropins.remove(path)
                        if path in owned_dropins:
                            owned_dropins.remove(path)
                    command(["systemctl", "daemon-reload"])
                    assert_unit_config_paths(CONFIG_PATH)
                    if unit_dependencies() != dependencies:
                        raise GateFailure("service dependencies changed while removing unused test paths")
                    restoration_complete = True
                else:
                    restoration_complete = True
            except Exception as cleanup_exc:
                preserve_runtime = True
                evidence["cleanup_warning"] = (
                    "safe package-path restoration could not be proved; temporary config and "
                    "restart guards were preserved"
                )
                evidence["cleanup_detail"] = str(cleanup_exc)

        if restoration_attempted and not restoration_complete:
            preserve_runtime = True
            evidence.setdefault(
                "cleanup_warning",
                "package-path restoration already ran and did not complete; no retry was attempted",
            )
        if not restoration_complete:
            preserve_runtime = True
        if preserve_runtime:
            evidence.setdefault(
                "cleanup_warning",
                "test runtime was preserved for review; do not retry before lifecycle state is resolved",
            )
            evidence["preserved_runtime"] = {
                "config_path": str(test_config_path) if test_config_path else "",
                "config_dir": str(test_config_dir) if test_config_dir else "",
                "fixture_pid": dns_fixture_process.pid if dns_fixture_process else None,
                "path_dropins": [str(path) for path in path_dropins],
                "restart_dropins": [str(path) for path in restart_dropins],
                "refusal_dropin": str(refusal_dropin) if refusal_dropin else "",
            }
        elif dns_fixture_process is not None:
            try:
                stop_dns_fixture(dns_fixture_process)
                evidence["dns_fixture"]["stopped"] = True
                dns_fixture_process = None
                assert_dns_stub_port_free()
            except Exception:
                evidence["cleanup_warning"] = "the owned DNS test fixture could not be stopped"
                preserve_runtime = True
        if restoration_complete and not preserve_runtime and test_config_path is not None:
            try:
                test_config_path.unlink(missing_ok=True)
                if test_config_dir is not None:
                    test_config_dir.rmdir()
            except Exception:
                evidence["cleanup_warning"] = "temporary Leshy config directory could not be removed"
        try:
            save_evidence(evidence)
        except Exception:
            pass


if __name__ == "__main__":
    raise SystemExit(main())
