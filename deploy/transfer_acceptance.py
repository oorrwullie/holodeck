#!/usr/bin/env python3
"""Opt-in real Git/file round trip on an authorized, dedicated test host."""
import argparse
import base64
import json
import os
import pathlib
import subprocess
import tempfile
import uuid


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--client", default="holodeck")
    p.add_argument("--address", default="127.0.0.1:9443")
    p.add_argument("--server-name", default="")
    for k in ("ca", "cert", "key"):
        p.add_argument("--" + k, required=True)
    p.add_argument("--capability", default="go-workspace")
    p.add_argument("--session", default=None)
    args = p.parse_args()
    session = args.session or "transfer-" + uuid.uuid4().hex
    print("Preserve session ID:", session, flush=True)
    base = [args.client, "-address", args.address, "-ca", args.ca, "-cert", args.cert, "-key", args.key, "-timeout", "300s"]
    if args.server_name:
        base += ["-server-name", args.server_name]

    def call(*argv, data=None, output=None):
        flags = ["-output", str(output)] if output is not None else []
        result = subprocess.run(base + flags + list(argv), input=data, capture_output=True, timeout=310, check=False)
        if result.returncode:
            raise RuntimeError(f"{argv[0]} failed; preserve {session}")
        return result.stdout

    w = json.loads(call("open-workspace", session, args.capability))
    sid, gen = w["id"], str(w["generation"])
    print("Workspace:", sid, flush=True)

    def step(name, *argv):
        ticket = json.loads(call("run-workspace", sid, gen, session + name, *argv))
        done = json.loads(call("wait", ticket["id"]))
        if done["state"] != "OPERATION_STATE_SUCCEEDED" or done.get("exit_code") != 0 or done.get("output_truncated"):
            raise RuntimeError("workspace command did not succeed: " + ticket["id"])
        return base64.b64decode(done.get("stdout", ""))

    with tempfile.TemporaryDirectory() as tmp:
        root = pathlib.Path(tmp)
        repo = root / "source"
        repo.mkdir()

        env = {**os.environ, "HOME": str(root), "GIT_CONFIG_NOSYSTEM": "1",
               "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_DATE": "2000-01-01T00:00:00Z",
               "GIT_COMMITTER_DATE": "2000-01-01T00:00:00Z"}

        def git(*argv):
            return subprocess.check_output(["git", "-C", str(repo), *argv], env=env, stderr=subprocess.DEVNULL).strip()

        git("init", "--object-format=sha1", "-b", "main")
        git("config", "core.hooksPath", os.devnull)
        git("config", "user.name", "Acceptance Fixture")
        git("config", "user.email", "fixture@example.invalid")
        (repo / "go.mod").write_text("module example.invalid/fixture\n\ngo 1.26\n")
        (repo / "main.go").write_text("package main\nfunc main() {}\n")
        git("add", ".")
        git("commit", "-m", "initial")
        source_bundle = root / "source.bundle"
        git("bundle", "create", str(source_bundle), "main")
        # Binary content crosses both transfer chunk boundaries.
        payload = bytes(range(256)) * 2100
        call("upload", sid, gen, session + "-binary", "binary.dat", data=payload)
        call("download", sid, gen, session + "-download", "binary.dat", output=root / "binary.dat")
        if (root / "binary.dat").read_bytes() != payload:
            raise RuntimeError("binary round trip mismatch")
        listing = json.loads(call("list", sid, gen, session + "-list", "."))
        if not any(e["name"] == "binary.dat" for e in listing):
            raise RuntimeError("directory listing missing file")
        call("upload", sid, gen, session + "-source", "source.bundle", data=source_bundle.read_bytes())
        step("-clone", "git", "clone", "-b", "main", "/workspace/source.bundle", "/workspace/project")
        call("upload", sid, gen, session + "-edit", "project/main.go", data=b"package main\nfunc main() { println(42) }\n")
        step("-test", "/bin/sh", "-c", "cd /workspace/project && go test ./...")
        step("-name", "git", "-C", "project", "config", "user.name", "Acceptance Fixture")
        step("-email", "git", "-C", "project", "config", "user.email", "fixture@example.invalid")
        step("-add", "git", "-C", "project", "add", "main.go")
        step("-commit", "env", "GIT_AUTHOR_DATE=2000-01-02T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-02T00:00:00Z", "git", "-C", "project", "commit", "-m", "checkpoint")
        commit = step("-rev", "git", "-C", "project", "rev-parse", "HEAD").decode().strip()
        tree = step("-tree", "git", "-C", "project", "rev-parse", "HEAD^{tree}").decode().strip()
        call("export-checkpoint", sid, gen, session + "-checkpoint", "project", commit, tree, "checkpoint.gz", output=root / "checkpoint.gz")
        if not (root / "checkpoint.gz").stat().st_size:
            raise RuntimeError("checkpoint export empty")
        step("-bundle", "git", "-C", "project", "bundle", "create", "/workspace/result.bundle", "main")
        call("download", sid, gen, session + "-git-export", "result.bundle", output=root / "result.bundle")
        subprocess.run(["git", "clone", "-b", "main", str(root / "result.bundle"), str(root / "verified")], check=True, capture_output=True)
        got = subprocess.check_output(["git", "-C", str(root / "verified"), "rev-parse", "HEAD"]).decode().strip()
        if got != commit:
            raise RuntimeError("Git history export differs from checkpoint")
        # Historical replay must recover exact bytes, not create another capture.
        call("export-checkpoint", sid, gen, session + "-checkpoint", "project", commit, tree, "checkpoint.gz", output=root / "retry.gz")
        if (root / "retry.gz").read_bytes() != (root / "checkpoint.gz").read_bytes():
            raise RuntimeError("checkpoint retry changed bytes")
    retired = json.loads(call("retire", sid, gen, session + "-retire"))
    if retired["state"] != "SANDBOX_STATE_RETIRED":
        raise RuntimeError("retirement unconfirmed")
    print("Transfer and Git workflow passed. Independently verify runtime absence.")


if __name__ == "__main__":
    main()
