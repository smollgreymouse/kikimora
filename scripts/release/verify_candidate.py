#!/usr/bin/env python3
"""Verify the integrated candidate artifacts and write their identity manifest."""

import argparse
import hashlib
import io
import json
import re
import subprocess
import tarfile
import zipfile
from pathlib import Path


def sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def tar_info(archive, name):
    matches = [member for member in archive.getmembers()
               if member.name.removeprefix("./") == name and member.isfile()]
    if len(matches) != 1:
        raise ValueError(f"expected exactly one {name} in tar archive")
    return json.load(archive.extractfile(matches[0]))


def check_info(info, expected):
    for key, value in expected.items():
        if info.get(key) != value:
            raise ValueError(f"build-info {key}: got {info.get(key)!r}, expected {value!r}")


def check_linux_sums(directory, artifacts):
    recorded = {}
    for line in (directory / "SHA256SUMS").read_text(encoding="utf-8").splitlines():
        match = re.fullmatch(r"([0-9a-f]{64})  (.+)", line)
        if not match or match[2] in recorded:
            raise ValueError("invalid or duplicate Linux checksum entry")
        recorded[match[2]] = match[1]
    actual = {path.name: sha256(path) for path in artifacts}
    if recorded != actual:
        raise ValueError("Linux checksums do not match the candidate artifacts")


def verify(linux_dir, windows_dir, version, source_sha, leshy_sha):
    if not re.fullmatch(r"[0-9a-f]{40}", source_sha) or not re.fullmatch(r"[0-9a-f]{40}", leshy_sha):
        raise ValueError("source and Leshy SHAs must be 40 lowercase hex characters")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("invalid release version")
    deb = linux_dir / f"kikimora_{version}_amd64.deb"
    tar = linux_dir / f"kikimora-{version}-linux-amd64.tar.gz"
    msi = windows_dir / f"kikimora-{version}-windows-amd64.msi"
    zip_path = windows_dir / f"kikimora-{version}-windows-amd64.zip"
    artifacts = [deb, tar, msi, zip_path]
    for path in artifacts:
        if not path.is_file() or path.stat().st_size == 0:
            raise ValueError(f"missing or empty artifact: {path}")
    check_linux_sums(linux_dir, [deb, tar])
    expected = dict(schema=1, version=version, build_type="release",
                    source_sha=source_sha, leshy_sha=leshy_sha)
    info_path = "usr/share/kikimora/build-info.json"
    deb_tar = subprocess.check_output(["dpkg-deb", "--fsys-tarfile", str(deb)])
    with tarfile.open(fileobj=io.BytesIO(deb_tar)) as archive:
        check_info(tar_info(archive, info_path), expected)
    with tarfile.open(tar, "r:gz") as archive:
        check_info(tar_info(archive, info_path), expected)
    with zipfile.ZipFile(zip_path) as archive:
        name = f"kikimora-{version}-windows-amd64/build-info.json"
        if archive.namelist().count(name) != 1:
            raise ValueError(f"expected exactly one {name} in zip")
        check_info(json.loads(archive.read(name)), expected)
    return {**expected, "artifacts": {path.name: sha256(path) for path in artifacts}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--linux-dir", type=Path, required=True)
    parser.add_argument("--windows-dir", type=Path, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--source-sha", required=True)
    parser.add_argument("--leshy-sha", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    result = verify(args.linux_dir, args.windows_dir, args.version, args.source_sha, args.leshy_sha)
    args.output.write_text(json.dumps(result, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(args.output.read_text(encoding="utf-8"), end="")


if __name__ == "__main__":
    main()
