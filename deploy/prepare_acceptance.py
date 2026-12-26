#!/usr/bin/env python3
"""Prepare synthetic fixture and private combined policy; no Docker or deployment."""
import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
TEMPLATES = (
    ("policy.acceptance.example.json", "probe"),
    ("policy.workspace.example.json", "probe"),
    ("policy.go-workspace.example.json", "workspace"),
    ("policy.go-validation.example.json", "validation"),
    ("policy.go-postgres-workspace.example.json", "postgres"),
)
# Sized for the two simultaneous 17.12 PostgreSQL workspaces in acceptance,
# not for arbitrary production workloads.
CAPACITY = {"max_active":2,"cpu_millicores":4000,"memory_bytes":3221225472,
            "disk_bytes":1610612736,"pids":384}
FILES = {
    "go.mod": b"module example.invalid/holodeck-acceptance\n\ngo 1.26.0\n",
    "main.go": b"package main\n\nfunc add(a, b int) int { return a + b }\n\nfunc main() {}\n",
    "main_test.go": b'package main\n\nimport "testing"\n\nfunc TestAdd(t *testing.T) {\n\tif got := add(2, 3); got != 5 {\n\t\tt.Fatalf("got %d", got)\n\t}\n}\n',
}


def sha(data):
    return hashlib.sha256(data).hexdigest()


def policy(images, fingerprint, output):
    if not re.fullmatch(r"[0-9a-f]{64}", fingerprint) or fingerprint == "0"*64:
        raise ValueError("reviewed acceptance client fingerprint required")
    if set(images) != {"probe","workspace","validation","postgres"}:
        raise ValueError("all four reviewed local image IDs are required")
    for image in images.values():
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", image) or image == "sha256:"+"0"*64:
            raise ValueError("exact nonplaceholder local image ID required")
    if len(set(images.values()))!=4:
        raise ValueError("separate reviewed probe, workspace, validation and PostgreSQL images required")
    profiles, capabilities, grants = [], [], []
    for filename, kind in TEMPLATES:
        data = json.loads((HERE / filename).read_text())
        profile, cap = data["profiles"][0], data["capabilities"][0]
        profile["image_digest"] = images[kind]
        profiles.append(profile)
        capabilities.append(cap)
        grants.append({"capability":cap["name"],"actions":["provision","inspect","retire","execute","get_operation","cancel_operation"]})
    obj = {"capacity":CAPACITY,"profiles":profiles,"capabilities":capabilities,
           "principals":[{"id":"holodeck-acceptance","certificate_sha256":[fingerprint],"grants":grants}]}
    fd = os.open(output, os.O_WRONLY|os.O_CREAT|os.O_EXCL, 0o600)
    with os.fdopen(fd,"w") as f:
        json.dump(obj,f,indent=2)
        f.write("\n")
    print("Created private synthetic acceptance policy. Review host budget before use.")


def fixture(go, snapshot, dependencies, toolchain, output):
    if not re.fullmatch(r"go version go[0-9]+\.[0-9]+(?:\.[0-9]+)? linux/(amd64|arm64)",toolchain):
        raise ValueError("expected full reviewed Linux runtime Go version required")
    go,snapshot,dependencies = [pathlib.Path(x).resolve(strict=True) for x in (go,snapshot,dependencies)]
    output = pathlib.Path(output).absolute()
    if os.path.lexists(output):
        raise ValueError("fixture destination already exists")
    stage = pathlib.Path(tempfile.mkdtemp(prefix=".holodeck-fixture-",dir=output.parent))
    try:
        repo = stage/"repo"
        repo.mkdir()
        # Stable Git metadata, no inherited Git config, hooks or credentials.
        home=stage/"home"
        home.mkdir()
        env={"PATH":os.environ["PATH"],"HOME":str(home),"GIT_CONFIG_NOSYSTEM":"1",
             "GIT_CONFIG_GLOBAL":os.devnull,"GIT_AUTHOR_DATE":"2000-01-01T00:00:00Z",
             "GIT_COMMITTER_DATE":"2000-01-01T00:00:00Z","LC_ALL":"C","TZ":"UTC"}
        def git(*args):
            return subprocess.check_output(["git","-C",str(repo),*args],env=env,stderr=subprocess.DEVNULL).strip().decode()
        git("init","--object-format=sha1","-b","main")
        git("config","user.name","Holodeck Acceptance")
        git("config","user.email","fixture@example.invalid")
        git("config","core.hooksPath",os.devnull)
        for name,data in FILES.items():
            (repo/name).write_bytes(data)
            (repo/name).chmod(0o644)
        git("add",".")
        git("commit","-m","synthetic acceptance fixture")
        commit,tree=git("rev-parse","HEAD"),git("rev-parse","HEAD^{tree}")
        git("bundle","create",str(stage/"source.bundle"),"main")
        with (stage/"checkpoint.gz").open("xb") as f:
            subprocess.run([str(snapshot),str(repo),commit],env=env,stdout=f,check=True)
        proxy=stage/"empty-proxy"
        proxy.mkdir()
        result=json.loads(subprocess.check_output([str(dependencies),"build",str(go),str(stage/"checkpoint.gz"),str(proxy),str(stage/"deps")],env=env))
        verified=json.loads(subprocess.check_output([str(dependencies),"verify",str(stage/"deps"),str(stage/"checkpoint.gz")],env=env))
        if result!=verified or not re.fullmatch(r"[0-9a-f]{64}",result["dependency_sha256"]):
            raise ValueError("sealed fixture dependency verification failed")
        manifest=json.loads((stage/"deps"/"manifest.json").read_text())
        if manifest["toolchain"].split()[2]!=toolchain.split()[2]:
            raise ValueError("fixture acquisition and runtime Go releases differ")
        source=(stage/"source.bundle").read_bytes()
        cp=(stage/"checkpoint.gz").read_bytes()
        if not 0<len(source)<=512<<10 or not 0<len(cp)<=64<<10:
            raise ValueError("synthetic fixture unexpectedly large")
        obj={"version":1,"commit":commit,"tree":tree,"git_sha256":sha(source),
             "checkpoint_sha256":sha(cp),"dependency_sha256":result["dependency_sha256"],
             "toolchain":toolchain}
        (stage/"fixture.json").write_text(json.dumps(obj,sort_keys=True)+"\n")
        shutil.rmtree(repo)
        shutil.rmtree(home)
        proxy.rmdir()
        if os.path.lexists(output):
            raise ValueError("fixture destination already exists")
        stage.rename(output)
        print(json.dumps(obj,sort_keys=True))
    finally:
        if stage.exists():
            shutil.rmtree(stage)


def main():
    p=argparse.ArgumentParser(description=__doc__)
    sub=p.add_subparsers(dest="action",required=True)
    f=sub.add_parser("fixture")
    for name in ("go","snapshot","dependencies","toolchain","output"):
        f.add_argument("--"+name,required=True)
    q=sub.add_parser("policy")
    for name in ("probe","workspace","validation","postgres","client-fingerprint","output"):
        q.add_argument("--"+name,required=True)
    a=p.parse_args()
    if a.action=="fixture":
        fixture(a.go,a.snapshot,a.dependencies,a.toolchain,a.output)
    else:
        policy({k:getattr(a,k) for k in ("probe","workspace","validation","postgres")},a.client_fingerprint,a.output)


if __name__=="__main__":
    main()
