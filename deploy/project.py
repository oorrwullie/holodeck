#!/usr/bin/env python3
"""Prepare a private exact Go project, open a workspace or exercise it.
No GitHub publication, network acquisition, service changes or deployment."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
MAX_CHECKPOINT = 512 << 10
WORKSPACE = "go-project-jj-workspace"
VALIDATOR = "go-project-validation"
POSTGRES_VALIDATOR = "go-project-postgres-validation"
POSTGRES_PROFILE = "go-postgres17-offline-v1"


def digest(data):
    return hashlib.sha256(data).hexdigest()


def hexid(value, length):
    return isinstance(value, str) and len(value) == length and re.fullmatch(r"[0-9a-f]+", value)


def regular(path, limit):
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= limit:
        raise ValueError("invalid project artifact")
    return path.read_bytes()


def toolchain(value):
    return isinstance(value, str) and re.fullmatch(r"go version go[0-9]+\.[0-9]+(?:\.[0-9]+)? linux/(arm64|amd64)", value)


def verified_dependencies(binary, root):
    result = json.loads(subprocess.check_output([str(binary), "verify", str(root/"deps"), str(root/"checkpoint.gz")],
                                                timeout=300))
    if set(result) != {"dependency_sha256"} or not hexid(result["dependency_sha256"], 64):
        raise ValueError("invalid dependency verification")
    return result["dependency_sha256"]


def prepare(a):
    if not hexid(a.commit, len(a.commit)) or len(a.commit) not in (40,64) or not hexid(a.tree,len(a.commit)) or not toolchain(a.toolchain):
        raise ValueError("full reviewed Git IDs and exact runtime Go version required")
    if os.path.lexists(a.output):
        raise ValueError("project destination exists")
    stage = Path(tempfile.mkdtemp(prefix=".project-",dir=a.output.parent))
    try:
        with (stage/"checkpoint.gz").open("xb") as f:
            subprocess.run([str(a.snapshot),str(a.repo),a.commit],stdout=f,timeout=120,check=True)
        cp = regular(stage/"checkpoint.gz",MAX_CHECKPOINT)
        mark = digest(cp)
        # Verify the independently selected tree and round-trip restore before
        # sealing dependencies. No source is run during preparation.
        restored=stage/"restore-probe"
        subprocess.run([str(a.snapshot),"restore",str(stage/"checkpoint.gz"),a.commit,a.tree,mark,str(restored)],timeout=120,check=True)
        shutil.rmtree(restored)
        built=json.loads(subprocess.check_output([str(a.dependencies),"build",str(a.go),str(stage/"checkpoint.gz"),
                                                  str(a.proxy),str(stage/"deps")],timeout=300))
        seal=verified_dependencies(a.dependencies,stage)
        if built != {"dependency_sha256":seal}:
            raise ValueError("dependency seal differs from independent verification")
        dep=json.loads(regular(stage/"deps/manifest.json",2<<20))
        if dep["toolchain"].split()[2] != a.toolchain.split()[2]:
            raise ValueError("acquisition and runtime Go releases differ")
        obj={"version":1,"commit":a.commit,"tree":a.tree,"checkpoint_sha256":mark,
             "dependency_sha256":seal,"toolchain":a.toolchain}
        raw=(json.dumps(obj,sort_keys=True)+"\n").encode()
        (stage/"project.json").write_bytes(raw)
        if os.path.lexists(a.output):
            raise ValueError("project destination exists")
        stage.rename(a.output)
        print(json.dumps({"project_manifest_sha256":digest(raw), "checkpoint_bytes":len(cp), **obj},sort_keys=True))
    finally:
        if stage.exists():
            shutil.rmtree(stage)


def policy(a):
    if not hexid(a.client_fingerprint,64) or a.client_fingerprint=="0"*64:
        raise ValueError("dedicated certificate fingerprint required")
    images = [a.workspace_image,a.validator_image]
    pg_image = getattr(a,"postgres_validator_image",None)
    if pg_image is not None:
        images.append(pg_image)
    for id in images:
        if not re.fullmatch(r"sha256:[0-9a-f]{64}",id) or id=="sha256:"+"0"*64:
            raise ValueError("exact reviewed local image ID required")
    if len(set(images))!=len(images):
        raise ValueError("separate workspace and validator images required")
    obj=json.loads((HERE/"policy.go-project.example.json").read_text())
    kind = getattr(a, "workspace_kind", "go")
    if kind not in ("go", "postgres"):
        raise ValueError("invalid workspace kind")
    workspace_profile = "go-jj-project-v1" if kind == "go" else "go-postgres17-jj-project-v1"
    obj["profiles"][0]["id"] = workspace_profile
    obj["capabilities"][0] = {"name":WORKSPACE,"profile_id":workspace_profile}
    obj["principals"][0]["grants"][0]["capability"] = WORKSPACE
    if pg_image is not None:
        obj["profiles"].append({**obj["profiles"][1],
                                "id":"go-postgres17-offline-project-v1",
                                "max_execution_seconds":1800,
                                "fixed_command":"/holodeck-go-postgres-validate"})
        obj["capabilities"].append({"name":POSTGRES_VALIDATOR,"profile_id":"go-postgres17-offline-project-v1"})
        obj["principals"][0]["grants"].append({**obj["principals"][0]["grants"][1],"capability":POSTGRES_VALIDATOR})
    for p, image in zip(obj["profiles"], images):
        p["image_digest"]=image
    fingerprints = [a.client_fingerprint]
    onboarding = getattr(a, "onboarding_client_fingerprint", None)
    if onboarding is not None:
        if not hexid(onboarding,64) or onboarding == "0"*64 or onboarding == a.client_fingerprint:
            raise ValueError("distinct dedicated onboarding certificate fingerprint required")
        fingerprints.append(onboarding)
    obj["principals"][0]["certificate_sha256"] = fingerprints
    fd=os.open(a.output,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
    with os.fdopen(fd,"w") as f:
        json.dump(obj,f,indent=2)
        f.write("\n")


def load_project(root, expected, dependencies):
    raw=regular(root/"project.json",4096)
    if not hexid(expected,64) or digest(raw)!=expected:
        raise ValueError("project manifest differs from trusted identity")
    obj=json.loads(raw)
    if set(obj)!={"version","commit","tree","checkpoint_sha256","dependency_sha256","toolchain"} or obj["version"]!=1:
        raise ValueError("invalid project manifest")
    commit=obj["commit"]
    if not isinstance(commit,str) or len(commit) not in (40,64) or not hexid(commit,len(commit)) or not hexid(obj["tree"],len(commit)) or not toolchain(obj["toolchain"]):
        raise ValueError("invalid project identity")
    cp=regular(root/"checkpoint.gz",MAX_CHECKPOINT)
    if digest(cp)!=obj["checkpoint_sha256"] or verified_dependencies(dependencies,root)!=obj["dependency_sha256"]:
        raise ValueError("project artifact mismatch")
    return obj,cp


class Workflow:
    def __init__(self,a,root):
        self.a=a
        self.root=root
        self.base=[str(a.client),"-address",a.address,"-server-name",a.server_name,
                   "-ca",a.ca,"-cert",a.cert,"-key",a.key,"-timeout","1920s"]
        self.sid=None

    def call(self,*args,data=None,stdin=False):
        result=subprocess.run(self.base+(["-stdin"] if stdin else [])+list(args),
                              input=data,capture_output=True,timeout=1930)
        if result.returncode or len(result.stdout)>8<<20:
            raise RuntimeError("operation unavailable; preserve session and original job IDs")
        return result.stdout

    def record(self,name,data):
        with (self.root/name).open("xb") as f:
            f.write(data)

    def done(self,raw,key,expected_sid=None,allow_failure=False):
        ticket=json.loads(raw)
        if not hexid(ticket.get("id"),32) or not hexid(ticket.get("sandbox_id"),32) or str(ticket.get("generation"))!="1" or (expected_sid and ticket["sandbox_id"]!=expected_sid):
            raise RuntimeError("ticket identity mismatch")
        self.record(key+"-accepted.json",raw)
        final=self.call("wait",ticket["id"])
        self.record(key+"-terminal.json",final)
        result=json.loads(final)
        if any(result.get(k)!=ticket.get(k) for k in ("id","sandbox_id","generation")) or result.get("output_truncated"):
            raise RuntimeError("terminal identity or output mismatch")
        if not allow_failure and (result.get("state")!="OPERATION_STATE_SUCCEEDED" or result.get("exit_code")!=0):
            raise RuntimeError("workspace command did not succeed")
        return result

    def step(self,key,*argv):
        return self.done(self.call("run-workspace",self.sid,"1",self.a.session+"-"+key,*argv),key,self.sid)

    def open(self,obj,cp):
        if len(obj["commit"]) != 40:
            raise ValueError("Jujutsu profile currently requires SHA-1 Git identities")
        raw=self.call("open-workspace",self.a.session,WORKSPACE)
        self.record("workspace.json",raw)
        w=json.loads(raw)
        if not hexid(w.get("id"),32) or str(w.get("generation"))!="1" or not w.get("workspace") or w.get("capability")!=WORKSPACE or w.get("state")!="SANDBOX_STATE_READY":
            raise RuntimeError("project workspace unavailable")
        self.sid=w["id"]
        print(json.dumps({"session_id":self.a.session,"sandbox_id":self.sid,"generation":1}),flush=True)
        result=json.loads(self.call("upload",self.sid,"1",self.a.session+"-source","initial.gz",data=cp))
        if result!={"size":len(cp),"sha256":obj["checkpoint_sha256"],"executable":False}:
            raise RuntimeError("source upload mismatch")
        original=self.step("restore","/holodeck-workspace","restore","initial.gz",obj["commit"],obj["tree"],obj["checkpoint_sha256"],"project")
        identity=json.loads(base64.b64decode(original["stdout"],validate=True))
        if identity!={"commit":obj["commit"],"tree":obj["tree"],"bundle_sha256":obj["checkpoint_sha256"],"repository":"project"}:
            raise RuntimeError("restore result mismatch")
        initialized=self.step("jj-init","/usr/local/bin/holodeck-jj-init","project",obj["commit"])
        jj_identity=json.loads(base64.b64decode(initialized["stdout"],validate=True))
        if jj_identity!={"base":obj["commit"],"repository":"project","workflow":"jj"}:
            raise RuntimeError("Jujutsu initialization identity mismatch")
        print(json.dumps({"workspace_ready":True,"sandbox_id":self.sid,"generation":1,"workflow":"jj"}),flush=True)

    def accept(self,obj,cp):
        self.step("warm-test","/bin/sh","-c","cd /workspace/project && go test -count=1 ./...")
        if self.a.suite in ("postgres","smiddy-postgres"):
            self.step("postgres-start","/holodeck-postgres","start")
            self.step("postgres-status","/holodeck-postgres","status")
            # All packages run in the independent validator as well.
            self.step("database-test","/bin/sh","-c",
                      'cd /workspace/project && dsn="$(/holodeck-postgres dsn)" && test -n "$dsn" && export HOLODECK_TEST_DATABASE_URL="$dsn" SMIDDY_TEST_DATABASE_URL="$dsn" HOLODECK_POSTGRES_VALIDATION=1 && CGO_ENABLED=1 go test -race -count=1 -p 1 ./...')
        exported=self.call("export-checkpoint",self.sid,"1",self.a.session+"-export","project",obj["commit"],obj["tree"],"export.gz")
        if exported!=cp:
            raise RuntimeError("checkpoint round trip differs from reviewed bytes")
        retired=json.loads(self.call("retire",self.sid,"1",self.a.session+"-retire"))
        if retired.get("id")!=self.sid or str(retired.get("generation"))!="1" or retired.get("state")!="SANDBOX_STATE_RETIRED":
            raise RuntimeError("workspace retirement unconfirmed")
        postgres = self.a.suite in ("postgres","smiddy-postgres")
        capability = POSTGRES_VALIDATOR if postgres else VALIDATOR
        command = "/holodeck-go-postgres-validate" if postgres else "/holodeck-go-validate"
        raw=self.call("submit",self.a.session+"-validate",capability,command,data=cp,stdin=True)
        result=self.done(raw,"validation",allow_failure=True)
        profile_args = ["-profile",POSTGRES_PROFILE] if postgres else []
        proof=subprocess.run([str(self.a.verifier),*profile_args,str(self.a.project/"checkpoint.gz"),obj["commit"],obj["tree"],
                              obj["toolchain"],obj["dependency_sha256"],str(self.root/"validation-accepted.json"),
                              str(self.root/"validation-terminal.json")],capture_output=True,timeout=120)
        if proof.returncode:
            raise RuntimeError("independent checkpoint did not pass")
        self.record("validation-evidence.json",proof.stdout)
        status=json.loads(self.call("inspect",result["sandbox_id"]))
        if status.get("id")!=result["sandbox_id"] or str(status.get("generation"))!="1" or status.get("state")!="SANDBOX_STATE_RETIRED":
            raise RuntimeError("validator retirement unconfirmed")
        print("Project acceptance passed; separately verify actual Docker absence and host gates.")


def run_project(a):
    if not a.authorized_host or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,31}",a.session):
        raise ValueError("explicit authorized host and stable session identity required")
    obj,cp=load_project(a.project,a.project_manifest_sha256,a.dependencies)
    a.report.mkdir(mode=0o700)
    w=Workflow(a,a.report)
    try:
        w.open(obj,cp)
        if a.action=="accept":
            w.accept(obj,cp)
        else:
            print("Workspace imported. Hand off session/sandbox identity, not credentials, to the authorized agent.")
    except (Exception,KeyboardInterrupt):
        print("Outcome failed or uncertain. Preserve original session and report; inspect before retry.")
        raise


def main():
    p=argparse.ArgumentParser(description=__doc__)
    sub=p.add_subparsers(dest="action",required=True)
    prep=sub.add_parser("prepare")
    for name in ("repo","go","snapshot","dependencies","proxy","output"):
        prep.add_argument("--"+name,type=lambda v:Path(v).absolute(),required=True)
    for name in ("commit","tree","toolchain"):
        prep.add_argument("--"+name,required=True)
    pol=sub.add_parser("policy")
    for name in ("workspace-image","validator-image","client-fingerprint","output"):
        pol.add_argument("--"+name,required=True)
    pol.add_argument("--postgres-validator-image")
    pol.add_argument("--onboarding-client-fingerprint")
    pol.add_argument("--workspace-kind",choices=("go","postgres"),default="go")
    for action in ("open","accept"):
        q=sub.add_parser(action)
        for name in ("client","dependencies","project","report"):
            q.add_argument("--"+name,type=lambda v:Path(v).absolute(),required=True)
        for name in ("project-manifest-sha256","session","ca","cert","key"):
            q.add_argument("--"+name,required=True)
        q.add_argument("--address",default="127.0.0.1:9443")
        q.add_argument("--server-name",default="")
        q.add_argument("--authorized-host",action="store_true")
        if action=="accept":
            q.add_argument("--verifier",type=lambda v:Path(v).absolute(),required=True)
            q.add_argument("--suite",choices=("go","postgres","smiddy-postgres"),default="go")
    a=p.parse_args()
    if a.action=="prepare": prepare(a)
    elif a.action=="policy": policy(a)
    else: run_project(a)


if __name__=="__main__":
    main()
