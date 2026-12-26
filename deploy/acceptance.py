#!/usr/bin/env python3
"""Opt-in test-host acceptance. Does not deploy, enable execution or change policy."""
import argparse
import base64
import hashlib
import json
import subprocess
import uuid

def main():
    p = argparse.ArgumentParser()
    p.add_argument("--client", default="holodeck")
    p.add_argument("--address", default="127.0.0.1:9443")
    p.add_argument("--server-name", default="")
    for name in ("ca", "cert", "key"):
        p.add_argument("--" + name, required=True)
    p.add_argument("--capability", default="acceptance")
    p.add_argument("--job-prefix", default=None)
    p.add_argument("--cpu-millicores", type=int, default=500)
    p.add_argument("--memory-bytes", type=int, default=128 << 20)
    p.add_argument("--pids", type=int, default=32)
    p.add_argument("--output-bytes", type=int, default=4096)
    p.add_argument("--timeout", type=int, default=90, help="client wait budget; must exceed host execution and cleanup deadlines")
    args = p.parse_args()
    base = [args.client, "-address", args.address, "-ca", args.ca, "-cert", args.cert,
            "-key", args.key, "-timeout", f"{args.timeout}s"]
    if args.server_name:
        base += ["-server-name", args.server_name]
    prefix = args.job_prefix or "acceptance-" + uuid.uuid4().hex
    print("Acceptance identity:", prefix, flush=True)

    def call(*command, data=None):
        # No shell or interpolation; the fixed probe is invoked inside Holodeck.
        flags = ["-stdin"] if data is not None else []
        result = subprocess.run(base + flags + list(command), input=data, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, timeout=args.timeout + 5, check=False)
        if result.returncode:
            raise RuntimeError(f"{command[0]} RPC/client failed; preserve job identity {prefix}")
        return json.loads(result.stdout)

    def submit(case, mode, data=None):
        return call("submit", prefix + "-" + case, args.capability, "/holodeck-probe", mode, data=data)

    def finish(ticket, expected):
        done = call("wait", ticket["id"])
        if done["state"] != "OPERATION_STATE_" + expected:
            raise RuntimeError(f"ticket {ticket['id']} expected {expected}, got {done['state']}")
        sandbox = call("inspect", ticket["sandbox_id"])
        if sandbox["state"] != "SANDBOX_STATE_RETIRED":
            raise RuntimeError("sandbox cleanup not confirmed: " + ticket["sandbox_id"])
        print(expected, ticket["id"], ticket["sandbox_id"], flush=True)
        return done

    discovery = call("capabilities")
    if not discovery.get("execution_ready") or not discovery.get("lifecycle_ready"):
        raise RuntimeError("execution not explicitly enabled")
    data = b'{"probe":"Holodeck"}\x00\n'
    first = submit("check", "check", data)
    done = finish(first, "SUCCEEDED")
    if done.get("exit_code") != 0 or done.get("output_truncated"):
        raise RuntimeError("probe failed or evidence truncated")
    proof = json.loads(base64.b64decode(done["stdout"]))
    requirements = ("NoNewPrivs", "Seccomp", "NoCapabilities", "LoopbackOnly", "RootReadOnly",
                    "WorkspaceWritable", "WorkspaceExecutable", "TmpNoExec", "NoDockerSocket")
    if not all(proof.get(field) is True for field in requirements):
        raise RuntimeError("isolation evidence failed")
    quota, period = map(int, proof["CPU"].split())
    if quota * 1000 != args.cpu_millicores * period or int(proof["Memory"]) != args.memory_bytes or int(proof["PIDs"]) != args.pids or proof["Swap"] != "0":
        raise RuntimeError("effective cgroup values differ from acceptance policy")
    if proof["InputSHA256"] != hashlib.sha256(data).hexdigest() or proof["InputBytes"] != len(data):
        raise RuntimeError("stdin digest/length mismatch")
    duplicate = submit("check", "check", data)
    if duplicate["id"] != first["id"] or duplicate["state"] != done["state"]:
        raise RuntimeError("terminal retry did not return original ticket")
    flood = finish(submit("flood", "flood"), "SUCCEEDED")
    if not flood.get("output_truncated") or len(base64.b64decode(flood.get("stdout", ""))) != args.output_bytes:
        raise RuntimeError("output limit not enforced")
    failed = finish(submit("failure", "fail"), "FAILED")
    if failed.get("exit_code") != 1:
        raise RuntimeError("incorrect failed exit status")
    running = submit("cancel", "sleep")
    call("cancel", running["id"])
    finish(running, "CANCELLED")
    finish(submit("deadline", "sleep"), "TIMED_OUT")
    print("Automated probe passed. Independent host checks and crash/descendant acceptance remain required.")

if __name__ == "__main__":
    main()
