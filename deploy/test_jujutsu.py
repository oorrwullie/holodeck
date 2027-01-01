import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import prepare_jujutsu as jj


class JujutsuTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.archive = self.root / "release.tar.gz"
        self.output = self.root / "jujutsu"
        self.binary = b"synthetic executable"
        self.license = b"synthetic license"

    def make_archive(self, members):
        with tarfile.open(self.archive, "w:gz") as archive:
            for name, data in members:
                info = tarfile.TarInfo(name)
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))

    def pinned_stage(self):
        archive_digest = hashlib.sha256(
            self.archive.read_bytes()
        ).hexdigest()
        binary_digest = hashlib.sha256(self.binary).hexdigest()

        with patch.dict(jj.ARCHIVES, {"arm64": archive_digest}), \
             patch.dict(jj.BINARY_SHA256, {"arm64": binary_digest}):
            return jj.stage(self.archive, "arm64", self.output)

    def test_verified_staging(self):
        self.make_archive([
            ("./jj", self.binary),
            ("./LICENSE", self.license),
        ])

        self.assertEqual(self.pinned_stage(), self.output)
        self.assertEqual(
            (self.output / "jj").read_bytes(), self.binary
        )
        self.assertEqual(
            (self.output / "LICENSE").read_bytes(), self.license
        )
        self.assertEqual(
            (self.output / "jj").stat().st_mode & 0o777, 0o555
        )
        self.assertEqual(
            (self.output / "LICENSE").stat().st_mode & 0o777, 0o444
        )

        with self.assertRaises(FileExistsError):
            self.pinned_stage()

    def test_oversized_archive(self):
        self.archive.write_bytes(b"oversized")
        with patch.object(jj, "MAX_ARCHIVE_BYTES", 4):
            with self.assertRaisesRegex(ValueError, "size limit"):
                jj.stage(self.archive, "arm64", self.output)
        self.assertFalse(self.output.exists())

    def test_untrusted_archive(self):
        self.make_archive([
            ("jj", self.binary),
            ("LICENSE", self.license),
        ])

        with self.assertRaises(ValueError):
            jj.stage(self.archive, "arm64", self.output)

        self.assertFalse(self.output.exists())

    def test_unreviewed_architecture(self):
        with self.assertRaises(ValueError):
            jj.stage(self.archive, "unknown", self.output)

        self.assertFalse(self.output.exists())

    def test_missing_license(self):
        self.make_archive([("jj", self.binary)])

        with self.assertRaises(ValueError):
            self.pinned_stage()

        self.assertFalse(self.output.exists())

    def test_binary_mismatch(self):
        self.make_archive([
            ("jj", b"unexpected executable"),
            ("LICENSE", self.license),
        ])

        with self.assertRaises(ValueError):
            self.pinned_stage()

        self.assertFalse(self.output.exists())

    def test_duplicate_binary(self):
        self.make_archive([
            ("jj", self.binary),
            ("./jj", self.binary),
            ("LICENSE", self.license),
        ])

        with self.assertRaises(ValueError):
            self.pinned_stage()

        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
