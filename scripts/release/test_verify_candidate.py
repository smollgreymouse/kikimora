import hashlib
import io
import json
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

from verify_candidate import check_info, tar_info, verify


class CandidateTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.linux, self.windows = root / "linux", root / "windows"
        self.linux.mkdir()
        self.windows.mkdir()
        self.source, self.leshy = "a" * 40, "b" * 40
        self.info = dict(schema=1, version="1.5.0", build_type="release",
                         source_sha=self.source, leshy_sha=self.leshy)
        data = json.dumps(self.info).encode()
        self.tar_bytes = self.make_tar(data)
        self.deb = self.linux / "kikimora_1.5.0_amd64.deb"
        self.tar = self.linux / "kikimora-1.5.0-linux-amd64.tar.gz"
        self.deb.write_bytes(b"deb fixture")
        with tarfile.open(self.tar, "w:gz") as archive:
            self.add_info(archive, data)
        (self.windows / "kikimora-1.5.0-windows-amd64.msi").write_bytes(b"msi fixture")
        with zipfile.ZipFile(self.windows / "kikimora-1.5.0-windows-amd64.zip", "w") as archive:
            archive.writestr("kikimora-1.5.0-windows-amd64/build-info.json", data)
        self.write_sums()

    @staticmethod
    def add_info(archive, data):
        member = tarfile.TarInfo("./usr/share/kikimora/build-info.json")
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))

    def make_tar(self, data):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w") as archive:
            self.add_info(archive, data)
        return buffer.getvalue()

    def write_sums(self):
        lines = [f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}"
                 for p in (self.deb, self.tar)]
        (self.linux / "SHA256SUMS").write_text("\n".join(lines) + "\n", encoding="utf-8")

    def run_verify(self):
        with patch("verify_candidate.subprocess.check_output", return_value=self.tar_bytes):
            return verify(self.linux, self.windows, "1.5.0", self.source, self.leshy)

    def test_valid_candidate(self):
        self.assertEqual(len(self.run_verify()["artifacts"]), 4)

    def test_changed_artifact(self):
        self.deb.write_bytes(b"changed")
        with self.assertRaisesRegex(ValueError, "checksums"):
            self.run_verify()

    def test_wrong_identity(self):
        self.tar_bytes = self.make_tar(json.dumps({**self.info, "source_sha": "c" * 40}).encode())
        with self.assertRaisesRegex(ValueError, "source_sha"):
            self.run_verify()

    def test_duplicate_metadata(self):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w") as archive:
            for _ in range(2):
                self.add_info(archive, json.dumps(self.info).encode())
        buffer.seek(0)
        with tarfile.open(fileobj=buffer) as archive:
            with self.assertRaisesRegex(ValueError, "exactly one"):
                tar_info(archive, "usr/share/kikimora/build-info.json")

    def test_rejects_diagnostic(self):
        with self.assertRaisesRegex(ValueError, "build_type"):
            check_info({**self.info, "build_type": "diagnostic"}, self.info)


if __name__ == "__main__":
    unittest.main()
