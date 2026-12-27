#!/usr/bin/env python3
"""Build, verify and stage a reviewed Linux release. Never starts services."""
import argparse
import hashlib
import json
import os
import pathlib
import shutil
import stat
import subprocess
import tempfile

BINARIES = (
    "holodeck", "holodeckd", "holodeck-mcp", "holodeck-probe",
    "holodeck-workspace", "holodeck-snapshot", "holodeck-go-validate", "holodeck-go-postgres-validate",
    "holodeck-checkpoint", "holodeck-dependencies", "holodeck-postgres",
    "holodeck-accept",
)
ASSETS = (
    "README.md", "AGENTS.md", "docs/protocols.md", "docs/architecture.md",
    "deploy/Dockerfile.probe", "deploy/Dockerfile.go-workspace",
    "deploy/Dockerfile.go-jj-workspace", "deploy/Dockerfile.go-postgres-jj-workspace",
    "deploy/jj-workspace-init.sh", "deploy/jj-workspace-export.sh", "deploy/prepare_jj.py", "deploy/verify-jj-workspace.sh", "deploy/verify-jj-checkpoint.sh",
    "docs/jujutsu-workspaces.md",
    'deploy/site-ingress/README.md',
    'deploy/site-ingress/activate-gary.sh',
    'deploy/site-ingress/holodeck-site-relay.service',
    'deploy/site-ingress/holodeck-site-tunnel.service',
    'deploy/site-ingress/prepare-gary.sh',
    'deploy/site-ingress/prepare-reg.sh',
    'deploy/site-ingress/prepare-relay.sh',
    'deploy/site-ingress/prepare-routy-trust.sh',
    'deploy/site-ingress/sshd-holodeck-site-tunnel.conf',
    'deploy/site-ingress/verify-relay-trust.sh',

    "deploy/Dockerfile.go-validation", "deploy/Dockerfile.go-postgres-base",
    "deploy/Dockerfile.go-postgres-workspace", "deploy/Dockerfile.go-postgres-validation", "deploy/holodeck.service",
    "deploy/policy.acceptance.example.json", "deploy/policy.workspace.example.json",
    "deploy/policy.go-workspace.example.json", "deploy/policy.go-validation.example.json",
    "deploy/policy.go-postgres-workspace.example.json",
    "deploy/acceptance.py", "deploy/workspace_acceptance.py",
    "deploy/transfer_acceptance.py", "deploy/postgres_acceptance.py",
    "deploy/release.py", "deploy/prepare_acceptance.py", "deploy/accept_suite.py",
    "docs/integration.md", "docs/lifecycle.md", "docs/execution.md",
    "docs/workspaces.md", "docs/workspace-transfer.md", "docs/checkpoint-validation.md",
    "docs/dependencies.md", "docs/mcp.md", "docs/postgres-workspaces.md",
    "docs/operations.md", "docs/release-acceptance.md", "docs/policy.example.json",
    "docs/project-development.md", "deploy/project.py",
    "deploy/testdata/postgres-project/go.mod", "deploy/testdata/postgres-project/database_test.go", "deploy/policy.go-project.example.json",
    "docs/chatgpt-site.md", "integrations/chatgpt-site/tools.json",
    "integrations/chatgpt-site/worker.mjs", "integrations/chatgpt-site/build.mjs",
)
FILES = {**{f"bin/{name}": 0o755 for name in BINARIES},
         **{name: 0o644 for name in ASSETS}}
MAX_FILE = 128 << 20
MANIFEST = "manifest.json"


def canonical(value):
    return (json.dumps(value, sort_keys=True, separators=(",", ":")) + "\n").encode()


def digest(data):
    return hashlib.sha256(data).hexdigest()


def hex_id(value, lengths):
    return isinstance(value, str) and len(value) in lengths and all(c in "0123456789abcdef" for c in value)


def file_info(path, mode):
    st = path.lstat()
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != mode or not 0 < st.st_size <= MAX_FILE:
        raise ValueError(f"unexpected file type, mode or length: {path.name}")
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return {"sha256": h.hexdigest(), "size": st.st_size, "mode": mode}


def manifest_bytes(root):
    path = root / MANIFEST
    st = path.lstat()
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != 0o644 or not 0 < st.st_size <= 65536:
        raise ValueError("invalid manifest file")
    return path.read_bytes()


def verify(root, commit, arch, expected_digest):
    root = pathlib.Path(root)
    if not stat.S_ISDIR(root.lstat().st_mode) or not hex_id(commit, (40, 64)) or arch not in ("amd64", "arm64") or not hex_id(expected_digest, (64,)):
        raise ValueError("invalid package root or independently expected identity")
    raw = manifest_bytes(root)
    if digest(raw) != expected_digest:
        raise ValueError("manifest digest differs from trusted expectation")
    obj = json.loads(raw)
    if canonical(obj) != raw or set(obj) != {"version", "commit", "go_version", "target", "files"}:
        raise ValueError("noncanonical or unknown manifest")
    if (obj["version"] != 1 or obj["commit"] != commit or obj["target"] != "linux/" + arch
            or not isinstance(obj["go_version"], str) or not obj["go_version"].startswith("go version ")
            or set(obj["files"]) != set(FILES)):
        raise ValueError("manifest identity or file set mismatch")
    seen, dirs = set(), set()
    expected_dirs = {str(parent) for p in FILES for parent in pathlib.PurePosixPath(p).parents} - {"."}
    for directory, subdirs, names in os.walk(root, followlinks=False):
        for name in subdirs:
            sub = pathlib.Path(directory) / name
            if not stat.S_ISDIR(sub.lstat().st_mode):
                raise ValueError("unexpected directory symlink")
            dirs.add(sub.relative_to(root).as_posix())
        for name in names:
            f = pathlib.Path(directory) / name
            seen.add(f.relative_to(root).as_posix())
    if seen != set(FILES) | {MANIFEST} or dirs != expected_dirs:
        raise ValueError("unexpected package filesystem entries")
    for name, mode in FILES.items():
        if obj["files"][name] != file_info(root / name, mode):
            raise ValueError(f"file integrity mismatch: {name}")
    return obj


def publish_new(destination, stage):
    # The parent must be a private, operator-controlled directory; never race
    # another writer to the same destination. No existing release is removed.
    if os.path.lexists(destination):
        raise ValueError("destination already exists")
    stage.rename(destination)


def build(repo, go_binary, arch, destination):
    repo, go_binary, destination = map(pathlib.Path, (repo, go_binary, destination))
    repo, go_binary, destination = repo.resolve(), go_binary.resolve(), destination.absolute()
    if arch not in ("amd64", "arm64") or not go_binary.is_file() or os.path.lexists(destination):
        raise ValueError("invalid build inputs or existing destination")
    def git(*args):
        return subprocess.check_output(["git", "-C", str(repo), *args], text=True).strip()
    commit = git("rev-parse", "HEAD")
    if git("status", "--porcelain", "--untracked-files=all") or not hex_id(commit, (40, 64)):
        raise ValueError("release build requires a clean, committed trusted checkout")
    # No acquisition in release assembly. The administrator must populate and
    # verify the Go toolchain/module cache beforehand.
    env = os.environ.copy()
    env.update({"CGO_ENABLED":"0", "GOOS":"linux", "GOARCH":arch,
                "GOAMD64":"v1", "GOARM64":"v8.0", "GOFLAGS":"-mod=readonly",
                "GOPROXY":"off", "GOSUMDB":"off", "GONOPROXY":"none",
                "GONOSUMDB":"none", "GOPRIVATE":"", "GOTOOLCHAIN":"local",
                "GOWORK":"off", "GOENV":"off", "GOVCS":"*:off", "GOTELEMETRY":"off"})
    version = subprocess.check_output([str(go_binary), "version"], cwd=repo, env=env, text=True).strip()
    subprocess.run([str(go_binary), "mod", "verify"], cwd=repo, env=env, check=True)
    stage = pathlib.Path(tempfile.mkdtemp(prefix=".holodeck-release-", dir=destination.parent))
    try:
        (stage / "bin").mkdir()
        for name in BINARIES:
            subprocess.run([str(go_binary), "build", "-trimpath", "-buildvcs=false",
                            "-o", str(stage / "bin" / name), "./cmd/" + name],
                           cwd=repo, env=env, check=True)
            (stage / "bin" / name).chmod(0o755)
        for name in ASSETS:
            # Read the exact committed bytes instead of accepting local extras.
            data = subprocess.check_output(["git", "-C", str(repo), "show", commit + ":" + name])
            target = stage / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            target.chmod(0o644)
        if git("rev-parse", "HEAD") != commit or git("status", "--porcelain", "--untracked-files=all"):
            raise ValueError("trusted checkout changed during build")
        raw = canonical({"version":1,"commit":commit,"target":"linux/"+arch,
                         "go_version":version,"files":{name:file_info(stage/name,mode) for name,mode in FILES.items()}})
        (stage / MANIFEST).write_bytes(raw)
        (stage / MANIFEST).chmod(0o644)
        verify(stage, commit, arch, digest(raw))
        publish_new(destination, stage)
        print(json.dumps({"commit":commit,"target":"linux/"+arch,"manifest_sha256":digest(raw)}))
    finally:
        if stage.exists():
            shutil.rmtree(stage)


def stage_release(source, destination, commit, arch, expected_digest):
    source, destination = pathlib.Path(source), pathlib.Path(destination).absolute()
    verify(source, commit, arch, expected_digest)
    if os.path.lexists(destination):
        raise ValueError("destination already exists")
    stage = pathlib.Path(tempfile.mkdtemp(prefix=".holodeck-stage-", dir=destination.parent))
    try:
        for name in (*FILES, MANIFEST):
            dest = stage / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source / name, dest, follow_symlinks=False)
            dest.chmod(FILES.get(name, 0o644))
        verify(stage, commit, arch, expected_digest)
        publish_new(destination, stage)
    finally:
        if stage.exists():
            shutil.rmtree(stage)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="action", required=True)
    b = sub.add_parser("build")
    b.add_argument("--repo", default=".")
    b.add_argument("--go", required=True)
    b.add_argument("--arch", choices=("amd64","arm64"), required=True)
    b.add_argument("--output", required=True)
    for action in ("verify","stage"):
        v = sub.add_parser(action)
        v.add_argument("--package", required=True)
        v.add_argument("--commit", required=True)
        v.add_argument("--arch", choices=("amd64","arm64"), required=True)
        v.add_argument("--manifest-sha256", required=True)
        if action == "stage":
            v.add_argument("--output", required=True)
    a = p.parse_args()
    if a.action == "build":
        build(a.repo,a.go,a.arch,a.output)
    elif a.action == "verify":
        verify(a.package,a.commit,a.arch,a.manifest_sha256)
        print("Verified release identity and file contents.")
    else:
        stage_release(a.package,a.output,a.commit,a.arch,a.manifest_sha256)
        print("Staged verified files; no services or policies changed.")


if __name__ == "__main__":
    main()
