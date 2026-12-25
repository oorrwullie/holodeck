#!/usr/bin/env python3
"""Opt-in acceptance through authenticated Holodeck CLI; synthetic data only."""
import argparse
import base64
import json
import subprocess

HELPER = "/holodeck-postgres"
PSQL = "/usr/lib/postgresql/17/bin/psql"
DSN = "postgresql://holodeck@/postgres?host=%2Fworkspace%2F.holodeck-postgres%2Fsocket&port=5432&sslmode=disable"


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--client", default="holodeck")
    p.add_argument("--address", default="127.0.0.1:9443")
    p.add_argument("--server-name", default="")
    for k in ("ca", "cert", "key"):
        p.add_argument("--" + k, required=True)
    p.add_argument("--capability", default="go-postgres-workspace")
    p.add_argument("--session", required=True, help="unique stable acceptance run identity")
    args = p.parse_args()
    base = [args.client, "-address", args.address, "-ca", args.ca, "-cert",
            args.cert, "-key", args.key, "-timeout", "120s"]
    if args.server_name:
        base += ["-server-name", args.server_name]
    session = args.session
    print("Preserve session identity:", session, flush=True)

    def call(*argv, data=None):
        r = subprocess.run(base + (["-stdin"] if data is not None else []) + list(argv),
                           input=data, capture_output=True, timeout=125, check=False)
        if r.returncode:
            raise RuntimeError(f"{argv[0]} failed; preserve {session}, inspect before retry")
        return json.loads(r.stdout)

    def open_workspace(suffix):
        w = call("open-workspace", session + "-" + suffix, args.capability)
        if not w.get("workspace") or not int(w.get("expires_unix", "0")):
            raise RuntimeError("not a bounded workspace")
        print("Workspace:", suffix, w["id"], flush=True)
        return w

    def step(w, name, *argv, data=None, success=True):
        ticket = call("run-workspace", w["id"], str(w["generation"]),
                      session + "-" + name, *argv, data=data)
        print("Ticket:", name, ticket["id"], flush=True)
        done = call("wait", ticket["id"])
        expected = "SUCCEEDED" if success else "FAILED"
        if (done["state"] != "OPERATION_STATE_" + expected or
                done.get("output_truncated") or "exit_code" not in done or
                (int(done["exit_code"]) == 0) != success):
            raise RuntimeError("unexpected execution outcome: " + ticket["id"])
        return base64.b64decode(done.get("stdout", ""), validate=True).decode().strip()

    def helper(w, name, action):
        return step(w, name, HELPER, action)

    def sql(w, name, statement, *, user="holodeck", success=True):
        return step(w, name, PSQL, "-X", "-w", "-A", "-t", "-q",
                    "-v", "ON_ERROR_STOP=1", "-U", user, "-c", statement,
                    success=success)

    def check(value, expected):
        if value != expected:
            raise RuntimeError(f"unexpected result: {value!r}; expected {expected!r}")

    def retire(w, name):
        result = call("retire", w["id"], str(w["generation"]), session + "-" + name)
        check(result["state"], "SANDBOX_STATE_RETIRED")

    a = open_workspace("a")
    check(helper(a, "a-start", "start"), "ready")
    check(helper(a, "a-dsn", "dsn"), DSN)
    check(sql(a, "a-config", "SELECT current_setting('server_version_num'), "
              "current_setting('listen_addresses'), current_setting('unix_socket_directories')"),
          "170012||/workspace/.holodeck-postgres/socket")
    # TCP connection must fail, even within the workspace.
    step(a, "a-no-tcp", PSQL, "-X", "-w", "-h", "127.0.0.1", "-U", "holodeck",
         "-d", "postgres", "-c", "SELECT 1", success=False)
    sql(a, "a-create", "CREATE TABLE holodeck_fixture (id integer PRIMARY KEY); "
        "INSERT INTO holodeck_fixture VALUES (42); CREATE ROLE fixture_reader LOGIN; "
        "GRANT SELECT ON holodeck_fixture TO fixture_reader")
    check(sql(a, "a-read-role", "SELECT id FROM holodeck_fixture", user="fixture_reader"), "42")
    sql(a, "a-denied-role", "INSERT INTO holodeck_fixture VALUES (43)",
        user="fixture_reader", success=False)
    check(helper(a, "a-stop", "stop"), "stopped")
    check(helper(a, "a-restart", "start"), "ready")
    check(sql(a, "a-persist", "SELECT id FROM holodeck_fixture"), "42")
    check(open_workspace("a")["id"], a["id"])

    b = open_workspace("b")
    if a["id"] == b["id"]:
        raise RuntimeError("isolated sessions aliased")
    check(helper(b, "b-start", "start"), "ready")
    check(sql(b, "b-clean", "SELECT to_regclass('public.holodeck_fixture') IS NULL"), "t")
    check(sql(b, "b-role-clean", "SELECT NOT EXISTS (SELECT 1 FROM pg_roles "
              "WHERE rolname='fixture_reader')"), "t")
    sql(b, "b-create", "CREATE TABLE holodeck_fixture (id integer); INSERT INTO holodeck_fixture VALUES (99)")
    check(sql(a, "a-still-isolated", "SELECT id FROM holodeck_fixture"), "42")
    retire(b, "b-retire")
    retire(a, "a-retire")
    c = open_workspace("c")
    check(helper(c, "c-start", "start"), "ready")
    check(sql(c, "c-clean", "SELECT to_regclass('public.holodeck_fixture') IS NULL"), "t")
    retire(c, "c-retire")
    print("PostgreSQL fixture acceptance passed; separately verify runtime removal, "
          "resource limits, expiry, cancellation and host restart.")


if __name__ == "__main__":
    main()
