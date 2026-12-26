import hashlib
import json
import pathlib
import tempfile
import unittest

import accept_suite
import prepare_acceptance
import release


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = pathlib.Path(self.tmp.name)
        self.package = self.root/"package"
        self.package.mkdir()
        for name, mode in release.FILES.items():
            p=self.package/name
            p.parent.mkdir(exist_ok=True,parents=True)
            p.write_bytes(name.encode())
            p.chmod(mode)
        self.commit="a"*40
        raw=release.canonical({"version":1,"commit":self.commit,"target":"linux/arm64",
            "go_version":"go version go1.27.5 linux/amd64",
            "files":{name:release.file_info(self.package/name,mode) for name,mode in release.FILES.items()}})
        (self.package/release.MANIFEST).write_bytes(raw)
        (self.package/release.MANIFEST).chmod(0o644)
        self.digest=release.digest(raw)

    def verify(self):
        return release.verify(self.package,self.commit,"arm64",self.digest)

    def test_stage_and_no_replace(self):
        self.verify()
        dest=self.root/"staged"
        release.stage_release(self.package,dest,self.commit,"arm64",self.digest)
        release.verify(dest,self.commit,"arm64",self.digest)
        with self.assertRaises(ValueError):
            release.stage_release(self.package,dest,self.commit,"arm64",self.digest)

    def test_tamper_and_wrong_identity(self):
        for commit, arch, digest in (("b"*40,"arm64",self.digest),(self.commit,"amd64",self.digest),
                                     (self.commit,"arm64","b"*64)):
            with self.assertRaises(ValueError):
                release.verify(self.package,commit,arch,digest)
        p=self.package/"bin/holodeck"
        p.chmod(0o644)
        with self.assertRaises(ValueError):
            self.verify()
        p.chmod(0o755)
        p.write_bytes(b"tampered")
        with self.assertRaises(ValueError):
            self.verify()

    def test_foreign_entries_and_symlinks(self):
        extra=self.package/"extra"
        extra.write_text("unexpected")
        with self.assertRaises(ValueError):
            self.verify()
        extra.unlink()
        p=self.package/"bin/holodeck"
        dest=self.root/"external"
        p.rename(dest)
        p.symlink_to(dest)
        with self.assertRaises(ValueError):
            self.verify()

    def test_combined_policy(self):
        images={k:"sha256:"+str(i)*64 for i,k in enumerate(("probe","workspace","validation","postgres"),1)}
        output=self.root/"policy.json"
        prepare_acceptance.policy(images,"a"*64,output)
        obj=json.loads(output.read_text())
        self.assertEqual(output.stat().st_mode & 0o777,0o600)
        self.assertEqual(len(obj["capabilities"]),5)
        self.assertEqual(len({p["id"] for p in obj["profiles"]}),5)
        self.assertEqual(obj["principals"][0]["certificate_sha256"],["a"*64])
        self.assertEqual(set(g["capability"] for g in obj["principals"][0]["grants"]),
                         set(c["name"] for c in obj["capabilities"]))
        with self.assertRaises(FileExistsError):
            prepare_acceptance.policy(images,"a"*64,output)
        with self.assertRaises(ValueError):
            prepare_acceptance.policy(images,"0"*64,self.root/"bad.json")

    def test_fixture_identity(self):
        fixture=self.root/"fixture"
        (fixture/"deps").mkdir(parents=True)
        values={}
        for file,key in (("source.bundle","git_sha256"),("checkpoint.gz","checkpoint_sha256"),
                         ("deps/manifest.json","dependency_sha256")):
            (fixture/file).write_bytes(file.encode())
            values[key]=hashlib.sha256(file.encode()).hexdigest()
        obj={**values,"version":1,"commit":"a"*40,"tree":"b"*40,
             "toolchain":"go version go1.27.5 linux/arm64"}
        raw=json.dumps(obj).encode()
        (fixture/"fixture.json").write_bytes(raw)
        mark=hashlib.sha256(raw).hexdigest()
        self.assertEqual(accept_suite.verify_fixture(fixture,mark,"arm64"),obj)
        (fixture/"checkpoint.gz").write_bytes(b"different")
        with self.assertRaises(ValueError):
            accept_suite.verify_fixture(fixture,mark,"arm64")


if __name__=="__main__":
    unittest.main()
