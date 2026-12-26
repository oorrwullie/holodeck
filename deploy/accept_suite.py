#!/usr/bin/env python3
"""Run reviewed synthetic acceptance on an explicitly authorized test host."""
import argparse
import hashlib
import json
import os
import pathlib
import platform
import re
import stat
import subprocess
import sys
import time

sys.dont_write_bytecode = True
import release


def checked_file(path, limit):
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= limit:
        raise ValueError("invalid fixture file: " + path.name)
    return path.read_bytes()


def verify_fixture(root, expected, arch):
    raw = checked_file(root / "fixture.json", 4096)
    if not release.hex_id(expected, (64,)) or hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError("fixture manifest differs from trusted expectation")
    obj = json.loads(raw)
    if set(obj) != {"version","commit","tree","git_sha256","checkpoint_sha256","dependency_sha256","toolchain"} or obj["version"] != 1:
        raise ValueError("invalid fixture manifest")
    if not all(release.hex_id(obj[k], (40,)) for k in ("commit","tree")) or not re.fullmatch(r"go version go[0-9]+\.[0-9]+(?:\.[0-9]+)? linux/" + arch, obj["toolchain"]):
        raise ValueError("invalid fixture identity or target")
    for name, key, limit in (("source.bundle","git_sha256",512<<10),
                             ("checkpoint.gz","checkpoint_sha256",64<<10),
                             ("deps/manifest.json","dependency_sha256",1<<20)):
        if hashlib.sha256(checked_file(root/name,limit)).hexdigest() != obj[key]:
            raise ValueError("fixture checksum mismatch: " + name)
    return obj


def commands(a, fixture):
    common = ["--client",str(a.package/"bin/holodeck"),"--address",a.address,
              "--server-name",a.server_name,"--ca",a.ca,"--cert",a.cert,"--key",a.key]
    stages = []
    for name, script, flag in (("probe","acceptance.py","--job-prefix"),
                               ("workspace","workspace_acceptance.py","--session"),
                               ("transfer","transfer_acceptance.py","--session"),
                               ("postgres","postgres_acceptance.py","--session")):
        stages.append((name,[sys.executable,"-B",str(a.package/"deploy"/script),*common,flag,a.run_id+"-"+name]))
    stages.append(("mcp-checkpoint",[str(a.package/"bin/holodeck-accept"),
        "-bridge",str(a.package/"bin/holodeck-mcp"),"-address",a.address,
        "-server-name",a.server_name,"-ca",a.ca,"-cert",a.cert,"-key",a.key,
        "-session",a.run_id+"-mcp","-git-bundle",str(a.fixture/"source.bundle"),
        "-checkpoint",str(a.fixture/"checkpoint.gz"),"-toolchain",fixture["toolchain"],
        "-dependency-sha256",fixture["dependency_sha256"]]))
    return stages


def docker(socket, *argv):
    return subprocess.check_output(["docker","--host","unix://"+str(socket),*argv],
                                   text=True,timeout=30).strip()


def persist(root, report):
    temp = root/"report.tmp"
    with temp.open("w") as f:
        json.dump(report,f,indent=2,sort_keys=True)
        f.write("\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(temp,root/"report.json")


def execute(a):
    if not a.dedicated_host or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,23}",a.run_id):
        raise ValueError("explicit dedicated-host acknowledgement and stable run ID (max 24 characters) required")
    if not re.fullmatch(r"(127\.0\.0\.1|\[::1\]):[0-9]{1,5}",a.address):
        raise ValueError("suite requires a loopback test endpoint")
    arch = {"aarch64":"arm64","arm64":"arm64","x86_64":"amd64"}.get(platform.machine())
    if platform.system()!="Linux" or arch!=a.arch:
        raise ValueError("suite must run natively on the target Linux architecture")
    if not a.docker_socket.is_absolute() or not stat.S_ISSOCK(a.docker_socket.lstat().st_mode):
        raise ValueError("explicit local Docker Unix socket required")
    release.verify(a.package,a.commit,a.arch,a.manifest_sha256)
    fixture = verify_fixture(a.fixture,a.fixture_manifest_sha256,a.arch)
    deps = json.loads(subprocess.check_output([str(a.package/"bin/holodeck-dependencies"),"verify",
                                              str(a.fixture/"deps"),str(a.fixture/"checkpoint.gz")],timeout=60))
    if deps != {"dependency_sha256":fixture["dependency_sha256"]}:
        raise ValueError("sealed fixture verification failed")
    version = docker(a.docker_socket,"version","--format","{{.Server.Version}}")
    security = json.loads(docker(a.docker_socket,"info","--format","{{json .SecurityOptions}}"))
    if not isinstance(security,list) or not any("name=rootless" in s.split(",") for s in security):
        raise ValueError("dedicated rootless Docker required")
    if docker(a.docker_socket,"ps","-aq","--no-trunc"):
        raise ValueError("dedicated daemon must start empty; reconcile existing containers first")
    a.report.mkdir(mode=0o700)
    stages = commands(a,fixture)
    report = {"version":1,"run_id":a.run_id,"commit":a.commit,"release_sha256":a.manifest_sha256,
              "fixture_sha256":a.fixture_manifest_sha256,"fixture":fixture,
              "host":{"architecture":arch,"kernel":platform.release(),"docker":version},
              "automated_passed":False,"manual_acceptance_required":True,
              "stages":[{"name":name,"status":"pending","log":name+".log"} for name,_ in stages]}
    persist(a.report,report)
    for entry, (_,argv) in zip(report["stages"],stages):
        entry["status"]="running"
        persist(a.report,report)
        start=time.monotonic()
        try:
            with (a.report/entry["log"]).open("xb") as log:
                subprocess.run(argv,stdout=log,stderr=log,stdin=subprocess.DEVNULL,timeout=1800,check=True)
            remaining=docker(a.docker_socket,"ps","-aq","--no-trunc").splitlines()
            if remaining:
                entry["remaining_containers"]=remaining
                raise RuntimeError("daemon is not empty after stage")
            entry["status"]="passed"
        except (Exception,KeyboardInterrupt):
            entry["status"]="failed_or_uncertain"
            raise
        finally:
            entry["duration_seconds"]=round(time.monotonic()-start,3)
            persist(a.report,report)
    report["automated_passed"]=True
    persist(a.report,report)
    print("Automated acceptance passed; complete independent manual gates before production.")


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for name in ("package","fixture","report","docker-socket"):
        p.add_argument("--"+name,type=lambda x:pathlib.Path(x).absolute(),required=True)
    for name in ("commit","manifest-sha256","fixture-manifest-sha256","run-id","ca","cert","key"):
        p.add_argument("--"+name,required=True)
    p.add_argument("--arch",choices=("amd64","arm64"),required=True)
    p.add_argument("--address",default="127.0.0.1:9443")
    p.add_argument("--server-name",default="")
    p.add_argument("--dedicated-host",action="store_true")
    a=p.parse_args()
    try:
        execute(a)
    except (Exception,KeyboardInterrupt):
        print("Acceptance failed or uncertain. Preserve the run ID and report; inspect before retry.",file=sys.stderr)
        raise SystemExit(1)


if __name__=="__main__":
    main()
