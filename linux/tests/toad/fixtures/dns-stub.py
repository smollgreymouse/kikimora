#!/usr/bin/env python3
"""
Deterministic DNS stub used by every Kikimora managed-routing integration
test (08D1 Phase F, remediation R5).

Canonical answers for the shared fixture identity:

    A     -> 203.0.113.10
    AAAA  -> 2001:db8:dead::10

Any other query type receives NOERROR with zero answers (NODATA).  The
first question is parsed from byte 12: labels are walked to the
terminating zero, then QTYPE and QCLASS are read.  Malformed frames are
dropped safely (no reply) instead of being answered from wrong bytes.

The server binds 127.0.0.1:15354 by default; override the port with the
DNS_STUB_PORT environment variable.

Optional scoped mode: set DNS_STUB_ALLOWED_SUFFIX to a run-specific name under
.test. Only that name and its subdomains receive fixture answers; all other
names receive REFUSED. The default unscoped behavior remains for the existing
netns tests.

Usage:
    python3 dns-stub.py                        # bind :15354
    DNS_STUB_PORT=15355 python3 dns-stub.py    # bind :15355
"""

import os
import socket
import struct

FIXTURE_A = "203.0.113.10"
FIXTURE_AAAA = "2001:db8:dead::10"

QTYPE_A = 1
QTYPE_AAAA = 28
QCLASS_IN = 1


def parse_question(query: bytes):
    """Return (tid, qtype, qclass, question_end, qname_labels) or None for malformed
    frame. The header must declare exactly one question (QDCOUNT=1, the R5
    single-question fixture contract): zero or multiple questions are
    malformed for this fixture and dropped. The question starts at byte 12:
    walk labels to the terminating zero, then read QTYPE and QCLASS."""
    if len(query) < 12:
        return None
    qdcount, = struct.unpack("!H", query[4:6])
    if qdcount != 1:
        return None
    tid = query[:2]
    i = 12
    labels = []
    while i < len(query):
        length = query[i]
        if length == 0:
            i += 1
            break
        if length > 63 or i + 1 + length > len(query):
            return None
        try:
            labels.append(query[i + 1:i + 1 + length].decode("ascii").lower())
        except UnicodeDecodeError:
            return None
        i += 1 + length
    else:
        return None
    if i + 4 > len(query):
        return None
    qtype, qclass = struct.unpack("!HH", query[i:i + 4])
    return tid, qtype, qclass, i, tuple(labels)


def normalize_allowed_suffix(value: str | None) -> str | None:
    suffix = (value or "").strip().rstrip(".").lower()
    if not suffix:
        return None
    labels = suffix.split(".")
    if len(labels) < 2 or labels[-1] != "test":
        raise ValueError("DNS_STUB_ALLOWED_SUFFIX must be a name under .test")
    for label in labels:
        if (
            not label
            or len(label) > 63
            or label.startswith("-")
            or label.endswith("-")
            or not all(char.isascii() and (char.isalnum() or char == "-") for char in label)
        ):
            raise ValueError("DNS_STUB_ALLOWED_SUFFIX contains an invalid DNS label")
    return suffix


def build_reply(query: bytes, allowed_suffix: str | None = None) -> bytes | None:
    parsed = parse_question(query)
    if parsed is None:
        return None
    tid, qtype, qclass, question_end, qname_labels = parsed

    # Single-question, class-IN fixture contract (R5 §7.1).
    if qclass != QCLASS_IN:
        return None

    question = query[12:question_end + 4]
    if allowed_suffix:
        suffix_labels = tuple(allowed_suffix.split("."))
        if qname_labels[-len(suffix_labels):] != suffix_labels:
            # QR=1, response, RD=1, RA=1, RCODE=REFUSED.
            flags = 0x8185
            return tid + struct.pack("!HHHHH", flags, 1, 0, 0, 0) + question

    flags = 0x8180  # QR=1, response, NOERROR
    rdata: bytes | None
    if qtype == QTYPE_A:
        rdata = socket.inet_aton(FIXTURE_A)
    elif qtype == QTYPE_AAAA:
        rdata = socket.inet_pton(socket.AF_INET6, FIXTURE_AAAA)
    else:
        rdata = None

    # Echo the question section verbatim; the fixture never compresses it.
    if rdata is None:
        # NOERROR + zero answers (NODATA).
        return tid + struct.pack("!HHHHH", flags, 1, 0, 0, 0) + question

    # One answer (compressed owner name, 60 s TTL).
    reply = tid + struct.pack("!HHHHH", flags, 1, 1, 0, 0) + question
    reply += b"\xc0\x0c" + struct.pack("!HHIH", qtype, QCLASS_IN, 60, len(rdata)) + rdata
    return reply


def main() -> None:
    port = int(os.environ.get("DNS_STUB_PORT", "15354"))
    try:
        allowed_suffix = normalize_allowed_suffix(os.environ.get("DNS_STUB_ALLOWED_SUFFIX"))
    except ValueError as exc:
        raise SystemExit(str(exc)) from exc
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind(("127.0.0.1", port))
    while True:
        data, peer = sock.recvfrom(4096)
        reply = build_reply(data, allowed_suffix)
        if reply:
            sock.sendto(reply, peer)


if __name__ == "__main__":
    main()
