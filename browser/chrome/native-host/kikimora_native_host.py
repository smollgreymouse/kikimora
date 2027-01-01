#!/usr/bin/python3
"""Chrome Native Messaging bridge for Kikimora domain management.

The extension talks to the local Kikimora core control socket, the same
authority the desktop UI uses. Routing lists are per-role (for example
``frankfurt``); the legacy ``primary``/``secondary`` zones are gone.
"""

from __future__ import annotations

import json
import os
import re
import socket
import struct
import sys
from typing import Any, BinaryIO

HOST_NAME = "com.kikimora.domain_manager"
EXTENSION_ID = "amllchapajpfdibbngeghpjbbofemaif"
ALLOWED_ORIGIN = f"chrome-extension://{EXTENSION_ID}/"
CORE_SOCKET = "/run/kikimora/core.sock"
CORE_SOCKET_ENV = "KIKIMORA_CORE_SOCKET"
API_VERSION = 3
MAX_REQUEST_BYTES = 64 * 1024
MAX_RESPONSE_BYTES = 16 * 1024 * 1024
DOMAIN_RE = re.compile(
    r"^(?:\*\.)?(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$"
)
IPV4_RE = re.compile(
    r"^(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)"
    r"(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$"
)
IPV6_RE = re.compile(r"^[0-9a-f:]+(?:/[0-9]{1,3})?$")
ROLE_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$")
BYPASS_ROLE = "bypass"


class RequestError(ValueError):
    """A safe validation error that can be returned to the extension."""


def read_exact(stream: BinaryIO, size: int) -> bytes:
    chunks: list[bytes] = []
    remaining = size
    while remaining:
        chunk = stream.read(remaining)
        if not chunk:
            raise EOFError("unexpected end of native message")
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def read_message(stream: BinaryIO) -> dict[str, Any] | None:
    header = stream.read(4)
    if not header:
        return None
    if len(header) != 4:
        raise RequestError("invalid native message header")

    (length,) = struct.unpack("=I", header)
    if length == 0 or length > MAX_REQUEST_BYTES:
        raise RequestError("invalid native message length")

    payload = read_exact(stream, length)
    try:
        message = json.loads(payload.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise RequestError("invalid JSON request") from exc
    if not isinstance(message, dict):
        raise RequestError("request must be a JSON object")
    return message


def write_message(stream: BinaryIO, message: dict[str, Any]) -> None:
    payload = json.dumps(message, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    stream.write(struct.pack("=I", len(payload)))
    stream.write(payload)
    stream.flush()


def normalize_domain(value: Any) -> str:
    if not isinstance(value, str):
        raise RequestError("domain must be a string")
    domain = value.strip().lower().rstrip(".")
    if not DOMAIN_RE.fullmatch(domain):
        raise RequestError("invalid domain name")
    return domain


def _is_ipv4(value: str) -> bool:
    return bool(IPV4_RE.fullmatch(value))


def normalize_entry(value: Any) -> str:
    """Validate one routing list entry: domain, wildcard, IP or CIDR."""
    if not isinstance(value, str):
        raise RequestError("entry must be a string")
    entry = value.strip().lower()
    if not entry or entry.startswith("#"):
        raise RequestError("invalid routing entry")
    if DOMAIN_RE.fullmatch(entry.rstrip(".")):
        return entry.rstrip(".")
    if _is_ipv4(entry):
        return entry
    if "/" in entry and ":" not in entry:
        address, _, prefix = entry.partition("/")
        if not prefix.isdigit() or not 0 <= int(prefix) <= 32 or not _is_ipv4(address):
            raise RequestError("invalid routing entry")
        return f"{address}/{int(prefix)}"
    if ":" in entry and IPV6_RE.fullmatch(entry):
        return entry
    raise RequestError("invalid routing entry")


def normalize_role(value: Any) -> str:
    if not isinstance(value, str):
        raise RequestError("role must be a string")
    role = value.strip()
    if role == BYPASS_ROLE:
        raise RequestError("bypass is not a role")
    if not ROLE_RE.fullmatch(role):
        raise RequestError("invalid role name")
    return role


def _recv_exact(connection: socket.socket, size: int) -> bytes:
    chunks: list[bytes] = []
    remaining = size
    while remaining:
        chunk = connection.recv(remaining)
        if not chunk:
            raise RequestError("unexpected end of core response")
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def core_request(method: str, extra: dict[str, Any] | None = None) -> dict[str, Any]:
    """Call the local Kikimora core control socket (4-byte big-endian JSON)."""
    request: dict[str, Any] = {
        "version": API_VERSION,
        "id": "kikimora-chrome-extension",
        "method": method,
    }
    if extra:
        request.update(extra)
    payload = json.dumps(request, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    path = os.environ.get(CORE_SOCKET_ENV, CORE_SOCKET)

    try:
        connection = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        connection.settimeout(180)
        connection.connect(path)
    except FileNotFoundError as exc:
        raise RequestError(f"Kikimora core is not running (socket not found: {path})") from exc
    except PermissionError as exc:
        raise RequestError(f"access to the Kikimora core socket is denied: {path}") from exc
    except OSError as exc:
        raise RequestError(f"cannot connect to the Kikimora core socket: {exc}") from exc

    try:
        connection.sendall(struct.pack(">I", len(payload)) + payload)
        (length,) = struct.unpack(">I", _recv_exact(connection, 4))
        if length == 0 or length > MAX_RESPONSE_BYTES:
            raise RequestError("invalid Kikimora core response length")
        raw = _recv_exact(connection, length)
    except socket.timeout as exc:
        raise RequestError("Kikimora core request timed out") from exc
    except OSError as exc:
        raise RequestError(f"Kikimora core connection failed: {exc}") from exc
    finally:
        connection.close()

    try:
        response = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise RequestError("invalid Kikimora core response") from exc
    if not isinstance(response, dict):
        raise RequestError("invalid Kikimora core response")
    return response


def require_core_ok(response: dict[str, Any]) -> dict[str, Any]:
    if not response.get("ok"):
        error = response.get("error")
        detail = response.get("error_detail")
        if not error and isinstance(detail, dict):
            error = detail.get("message")
        raise RequestError(str(error or "Kikimora core rejected the request"))
    return response


def parse_domain_list(content: str) -> list[str]:
    entries: list[str] = []
    for raw_line in content.splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        try:
            entry = normalize_entry(line)
        except RequestError as exc:
            raise RequestError("Kikimora returned an invalid routing list entry") from exc
        if entry not in entries:
            entries.append(entry)
    return sorted(entries)


def apply_entry_change(content: str, action: str, entry: str) -> str:
    """Return the list content with one entry added or removed.

    Comment and blank lines are preserved; entries stay grouped as they were,
    and a new entry is appended.
    """
    lines = content.splitlines()
    kept: list[str] = []
    found = False
    for raw_line in lines:
        stripped = raw_line.strip()
        if not stripped or stripped.startswith("#"):
            kept.append(raw_line)
            continue
        try:
            current = normalize_entry(stripped)
        except RequestError:
            kept.append(raw_line)
            continue
        if current == entry:
            found = True
            if action == "add":
                kept.append(raw_line)
            continue
        kept.append(raw_line)

    if action == "add":
        if not found:
            kept.append(entry)
    elif action == "remove" and not found:
        raise RequestError(f"entry not found: {entry}")

    return _join_lines(kept)


def _join_lines(lines: list[str]) -> str:
    return "".join(f"{line}\n" for line in lines)


def role_states(response: dict[str, Any]) -> dict[str, str]:
    states: dict[str, str] = {}
    snapshot = response.get("snapshot")
    if isinstance(snapshot, dict):
        for role in snapshot.get("roles") or []:
            if isinstance(role, dict) and isinstance(role.get("id"), str):
                state = role.get("state")
                if isinstance(state, str):
                    states[role["id"]] = state
    return states


def fetch_routing_lists() -> tuple[dict[str, list[str]], dict[str, str]]:
    response = require_core_ok(core_request("GetRoutingLists"))
    raw_lists = response.get("lists")
    if not isinstance(raw_lists, dict):
        raise RequestError("Kikimora core returned no routing lists")
    states = role_states(response)
    roles: dict[str, list[str]] = {}
    for name, content in sorted(raw_lists.items()):
        if not isinstance(name, str) or not isinstance(content, str):
            raise RequestError("Kikimora core returned an invalid routing list")
        roles[name] = parse_domain_list(content)
    return roles, states


def list_domains() -> dict[str, Any]:
    roles, states = fetch_routing_lists()
    role_rows = [
        {
            "name": name,
            "state": states.get(name, ""),
            "domains": domains,
            "count": len(domains),
        }
        for name, domains in roles.items()
    ]
    return {
        "ok": True,
        "roles": role_rows,
        "zones": roles,
        "counts": {name: len(domains) for name, domains in roles.items()},
    }


def change_domain(action: str, entry: str, role: str) -> dict[str, Any]:
    if action not in {"add", "remove"}:
        raise RequestError("unsupported domain change")
    response = require_core_ok(core_request("GetRoutingLists"))
    raw_lists = response.get("lists")
    if not isinstance(raw_lists, dict):
        raise RequestError("Kikimora core returned no routing lists")
    if role not in raw_lists:
        raise RequestError(f"unknown role: {role}")
    original = raw_lists[role] if isinstance(raw_lists[role], str) else ""
    existing = parse_domain_list(original)

    if action == "add" and entry in existing:
        return {
            "ok": True,
            "action": action,
            "domain": entry,
            "zone": role,
            "message": f"Domain already exists in {role}: {entry}",
        }
    updated = apply_entry_change(original, action, entry)
    saved = require_core_ok(core_request("SetRoutingList", {"list": role, "content": updated}))
    verb = "Added" if action == "add" else "Removed"
    message = str(saved.get("message") or f"{verb}: {entry} ({role})")
    return {
        "ok": True,
        "action": action,
        "domain": entry,
        "zone": role,
        "message": f"{verb}: {entry} ({role})",
        "core_message": message,
    }


def process_message(message: dict[str, Any]) -> dict[str, Any]:
    action = message.get("action")
    if action == "ping":
        return {"ok": True, "host": HOST_NAME, "extension_id": EXTENSION_ID}

    if action == "list-domains":
        return list_domains()

    if action not in {"add-domain", "remove-domain"}:
        raise RequestError("unsupported action")

    change = "add" if action == "add-domain" else "remove"
    entry = normalize_entry(message.get("domain"))
    role = normalize_role(message.get("zone"))
    return change_domain(change, entry, role)


def validate_origin(argv: list[str]) -> None:
    if len(argv) < 2 or argv[1].rstrip("/") != ALLOWED_ORIGIN.rstrip("/"):
        raise RequestError("caller origin is not allowed")


def main(argv: list[str] | None = None) -> int:
    argv = argv or sys.argv
    try:
        validate_origin(argv)
        request = read_message(sys.stdin.buffer)
        if request is None:
            return 0
        response = process_message(request)
    except RequestError as exc:
        response = {"ok": False, "error": str(exc)}
    except Exception as exc:  # Keep protocol output valid even on unexpected failure.
        print(f"kikimora-native-host: {exc}", file=sys.stderr)
        response = {"ok": False, "error": "unexpected native host error"}

    write_message(sys.stdout.buffer, response)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
