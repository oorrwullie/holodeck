# PostgreSQL-capable Go workspaces

Use a separate administrator-reviewed capability `go-postgres-workspace`.
It runs the same rootless Docker isolation profile as the ordinary Go
workspace, with PostgreSQL 17.12 installed alongside Go, Git, Jujutsu and the sealed
file proxy. This release matches Smiddy's current PostgreSQL integration
fixture. There is one cluster per workspace, not one shared database server.
No new RPCs, MCP tools, host mounts, published ports, image choices, service
containers, Docker socket or network exceptions are exposed to agents.

## Prepare the image (operator only)

Supply a preloaded, reviewed Debian-based architecture-specific Go/PostgreSQL
base image containing a Go toolchain at `/usr/local/go/bin`, Git, finite
sleep, shell, a native C compiler for the Go race detector, and PostgreSQL 17.12 server/client at
`/usr/lib/postgresql/17/bin`. The base must not declare Docker volumes.
The optional `deploy/Dockerfile.go-postgres-base` builds this base from a
reviewed preloaded Debian Go image and a directory `debs/` containing exact,
reviewed compatible PostgreSQL 17.12 and dependency packages. Acquire and
verify the complete package closure against an authenticated package index
in a separate trusted acquisition step; the Dockerfile does not download
anything and fails if dependencies are missing. It prevents package-managed
service startup and default cluster creation. Record approved base image
and package digests for reproducibility. For example, from a private build context
containing the verified package closure, use `docker build --network none --pull=false
--build-arg GO_BASE=reviewed-go:local -f deploy/Dockerfile.go-postgres-base
-t reviewed-go-postgres:local /trusted/base-context`. Verify the local base
reference resolves to the reviewed image ID before each build. Do not use production database
images with embedded data, secrets or volumes.

Build the final image with the correct native helper binaries and sealed
dependency artifact for the repository (see [sealed dependencies](dependencies.md)):

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o /trusted/context/holodeck-workspace ./cmd/holodeck-workspace
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o /trusted/context/holodeck-postgres ./cmd/holodeck-postgres
# /trusted/context/deps is the already verified dependency artifact.
# Stage verified jujutsu/ using the Jujutsu preparation runbook.
docker build --network none --pull=false --build-arg GO_POSTGRES_BASE=reviewed-go-postgres:local \
  -f deploy/Dockerfile.go-postgres-workspace -t holodeck-go-postgres17:local /trusted/context
docker image inspect holodeck-go-postgres17:local --format '{{.Id}}'
```

Use the exact resulting image ID and authorized certificate fingerprint in
a private copy of `deploy/policy.go-postgres-workspace.example.json`.
The example reserves a host budget for at most two simultaneous database workspaces (3 GiB memory total). Review the [host capacity contract](operations.md) before using it. Each workspace fixes CPU, memory (1.5 GiB), total writable storage (768 MiB),
PIDs, command deadline and workspace lifetime. Size host capacity to
accommodate these limits and Go's build/cache footprint; tmpfs consumes
memory, not persistent disk. Do not increase runtime parameters per agent
request. A separate approved versioned profile is needed if the limits or
packages must change. Execution and workspace opt-ins still default off.

## Develop

Use the existing MCP or CLI workspace operations. No new MCP endpoint or
database-specific authority is required. After opening a workspace, submit
these fixed helper commands via the usual durable step tickets, polling
each until a normal successful terminal result before starting the next:

```sh
/holodeck-postgres start
/holodeck-postgres status
/holodeck-postgres dsn
```

The first start initializes an empty local cluster as the runtime's
unprivileged UID and starts the server with a bounded wait. Repeated start
or status checks require a successful SQL connection to the expected
server version, socket, port, role and database. An explicit stop uses
PostgreSQL fast shutdown and preserves data for the next start inside the
same workspace. Repeated historical tickets do not rerun commands; use
a fresh step identity for each intentionally new status or start.

The generic fixture exposes a single bootstrap role `holodeck` with
superuser permissions to create disposable databases and test roles.
`postgres` is the initial database. The image provides standard
`PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE` settings; `psql -X -w`
uses the local Unix socket. The fixed DSN contains no secrets:

```text
postgresql://holodeck@/postgres?host=%2Fworkspace%2F.holodeck-postgres%2Fsocket&port=5432&sslmode=disable
```

For Smiddy, after uploading an exact project checkpoint into the workspace
and starting the fixture, use the same opt-in environment as its CI:

```sh
cd /workspace/project
export SMIDDY_TEST_DATABASE_URL="$(/holodeck-postgres dsn)"
CGO_ENABLED=1 go test -race -count=1 -p 1 ./internal/postgres ./internal/grpcserver ./internal/mcpbridge
```

Use one generic workload command to set up any additional **synthetic**
database roles or schemas required by the repository. Ordinary
`go test ./...` does not need the database. Do not pass this fixture DSN
outside the workspace, import production data, use production credentials,
or point tests at Terry. Existing independent checkpoint evidence is
still the ordinary offline Go profile; a pass there is not evidence that
PostgreSQL integration tests ran. Container-persistence tests that invoke
Docker directly still belong to dedicated host acceptance, not inside
an agent workspace.

## Boundaries and recovery

PostgreSQL listens **only** on a Unix socket inside the private workspace
tmpfs (`listen_addresses=''`). It uses local trust authentication for
synthetic roles because all workload code in that sandbox already shares
the same UID and trust domain; it is not a tenant or secret boundary.
Host authentication is configured for SCRAM but no TCP listener exists.
Workload code can change its own test cluster or run other local processes;
these fixture settings are not a security boundary. The container still has network mode none and no capabilities, with the
root filesystem read-only and no host bind mounts. PostgreSQL uses mmap
dynamic shared memory to avoid depending on a larger /dev/shm. The
cluster directory, WAL, private socket and log share the existing tmpfs
and cgroup limits. There is no requirement to weaken those limits.

A local controller lock prevents accidental concurrent helper actions.
Failed initialization leaves a marker and never automatically discards
or reinitializes an existing cluster. An uncertain PID, server version,
or readiness mismatch fails closed. Preserve the original ticket and
inspect the workspace; if uncertain, export important source and retire
the workspace. No automatic SQL retries or database reset are attempted.
The server may continue in the background after a normal helper return;
a cancelled, timed-out or ambiguous Holodeck execution still destroys or
quarantines the entire exact workspace. The database is ephemeral: expiry,
retirement, cancellation or container/host restart discards it. Use
reviewed migrations/fixtures and source checkpoints, not a durable
database backup, to recreate test state.

## Verification

Routine Go tests cover controller command construction, state recovery,
concurrency, failure handling and no implicit reinitialization without
requiring a database service. On an unprivileged operator machine with
the exact PostgreSQL binaries installed, explicitly run the real local
fixture test without connecting to any existing PostgreSQL service:

```sh
HOLODECK_LOCAL_POSTGRES=1 go test -run TestLocalPostgresFixture -v ./internal/postgresfixture
```

On the dedicated sandbox host (after separate deployment approval), run
`python3 deploy/postgres_acceptance.py --ca ... --cert ... --key ... --session unique-run`.
This checks actual PostgreSQL version, no TCP listener, durable steps,
SQL role permissions, stop/start persistence, simultaneous workspace
isolation and clean recreation after retirement. Independently verify
container removal, memory/storage ceilings, TTL, cancellation and
supervisor/host restart as part of runtime acceptance. The script prints
stable workspace and ticket identities; a failing acceptance run does
not silently retry under new IDs or hide resources. Retire explicitly
after inspection. Do not run it against a production service.

No runtime, API transport or GitHub workflow changes are necessary for
this profile. Real image, physical-host and actual Smiddy integration
acceptance remain required before deployment.
