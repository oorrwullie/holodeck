#!/usr/bin/env python3
"""Explicitly run on a dedicated, authorized acceptance host; no deployment."""
import argparse
import base64
import json
import subprocess
import uuid


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--client", default="holodeck")
    p.add_argument("--address", default="127.0.0.1:9443")
    p.add_argument("--server-name", default="")
    for k in ("ca", "cert", "key"):
        p.add_argument("--" + k, required=True)
    p.add_argument("--capability", default="workspace-acceptance")
    p.add_argument("--session", default=None)
    args = p.parse_args()
    base = [args.client, "-address", args.address, "-ca", args.ca, "-cert", args.cert, "-key", args.key, "-timeout", "90s"]
    if args.server_name:
        base += ["-server-name", args.server_name]
    session = args.session or "workspace-" + uuid.uuid4().hex
    print("Preserve session ID:", session, flush=True)

    def call(*argv, data=None, expect_failure=False):
        result = subprocess.run(base + (["-stdin"] if data is not None else []) + list(argv),
                                input=data, capture_output=True, timeout=95, check=False)
        if expect_failure:
            if not result.returncode:
                raise RuntimeError("unexpected successful RPC")
            return None
        if result.returncode:
            raise RuntimeError(f"{argv[0]} failed; preserve session {session}")
        return json.loads(result.stdout)

    def open_workspace(suffix):
        w = call("open-workspace", session + suffix, args.capability)
        if not w.get("workspace") or not int(w.get("expires_unix", "0")):
            raise RuntimeError("not a bounded workspace")
        print("Workspace:", w["id"], flush=True)
        return w

    def run(w, step, mode, data=None, expect_failure=False):
        return call("run-workspace", w["id"], str(w["generation"]), session + step,
                    "/holodeck-probe", mode, data=data, expect_failure=expect_failure)

    def finish(ticket, expected):
        done = call("wait", ticket["id"])
        if done["state"] != "OPERATION_STATE_" + expected or done.get("output_truncated"):
            raise RuntimeError("unexpected ticket result " + ticket["id"])
        return done

    w = open_workspace("-main")
    same = open_workspace("-main")
    if same["id"] != w["id"] or same["expires_unix"] != w["expires_unix"]:
        raise RuntimeError("workspace retry changed identity or expiry")
    payload = b"persistent checkpoint\x00\n"
    first = run(w, "-write", "workspace-write", data=payload)
    finish(first, "SUCCEEDED")
    finish(run(w, "-failed", "fail"), "FAILED")
    read = finish(run(w, "-read", "workspace-read"), "SUCCEEDED")
    if base64.b64decode(read["stdout"]) != payload:
        raise RuntimeError("workspace content changed")
    if run(w, "-write", "workspace-write", data=payload)["id"] != first["id"]:
        raise RuntimeError("historical command not recovered")
    run(w, "-write", "workspace-write", data=b"changed", expect_failure=True)
    retired = call("retire", w["id"], str(w["generation"]), session + "-retire")
    if retired["state"] != "SANDBOX_STATE_RETIRED":
        raise RuntimeError("retirement unconfirmed")
    if run(w, "-write", "workspace-write", data=payload)["id"] != first["id"]:
        raise RuntimeError("terminal retry lost")
    w = open_workspace("-cancel")
    ticket = run(w, "-sleep", "sleep")
    call("cancel", ticket["id"])
    finish(ticket, "CANCELLED")
    if call("inspect", w["id"])["state"] != "SANDBOX_STATE_RETIRED":
        raise RuntimeError("cancel did not destroy workspace")
    print("Workspace acceptance fixture passed; independently verify absence, expiry and restart behavior.")


if __name__ == "__main__":
    main()
