# Real project development: exact source, private dependencies, warm workspace

Use the actual reviewed project commit instead of the synthetic acceptance
fixture. This is a trusted operator/consumer workflow, not a new network,
repository credential, runtime parameter or scheduling API.

## 1. Prepare an exact source checkpoint and sealed dependencies

A trusted machine must have the authorized local Git checkout (it may be
shallow), the reviewed native Go toolchain and a reviewed local module proxy.
The caller independently selects full commit and tree IDs. The checkout can
contain uncommitted work; only the committed tree is captured. Do not upload
private keys, credentials, unrelated files or unreviewed source. Keep all
prepared project material private; a public Holodeck repo must never contain
another repository's source, dependency artifact or acceptance logs.

From the trusted Holodeck checkout, build native preparation tools:

```sh
go build -o /private/holodeck-snapshot ./cmd/holodeck-snapshot
go build -o /private/holodeck-dependencies ./cmd/holodeck-dependencies
python3 deploy/project.py prepare \
  --repo /authorized/project --commit "$COMMIT" --tree "$TREE" \
  --go "$(command -v go)" --snapshot /private/holodeck-snapshot \
  --dependencies /private/holodeck-dependencies --proxy /private/reviewed-proxy \
  --toolchain 'go version go1.27.5 linux/arm64' --output /private/prepared-project
```

Select the exact approved native Linux runtime Go version. Preparation
captures the checkpoint, verifies exact Git restoration, packages only the
selected direct/indirect Go requirements with already committed hashes, and
independently verifies the sealed artifact. It does not run project code or
acquire from the network. Modern tidy Go lockfiles need not contain zip sums
for unused modules of dependencies: the builder no longer asks Go for the
unnecessarily broad `download all` graph. It still fails closed for missing
selected hashes, unreviewed versions, modified lockfiles, replace directives,
tampered modules and unsupported repository layouts. Review any legitimate
dependency change in the source repository before rebuilding the image.

Record the independently reported project manifest SHA-256. The private output
contains only `project.json`, `checkpoint.gz` and `deps/`. The manifest pins
the commit, tree, exact wire digest, sealed dependency digest and runtime Go
version. No native Git bundle of the repository history is needed.

## 2. Operator-owned project profile

Build a reviewed Go/PostgreSQL workspace image and ordinary offline validation
image with the **same sealed artifact** using the existing Dockerfiles and
[PostgreSQL](postgres-workspaces.md)/[dependency](dependencies.md) runbooks.
For database-aware independent validation, also build the separate image
from `deploy/Dockerfile.go-postgres-validation` using the same reviewed Go/PostgreSQL
base, the staged `holodeck-go-postgres-validate` binary and the same sealed
artifact. Build with `--network none --pull=false`; review the exact resulting
image ID. Use only the reviewed image contexts. Never include the checkpoint itself,
private keys, repository remotes or source code in the image.

The project profile reserves one active resource, two CPU cores, 3 GiB memory,
2 GiB bounded writable storage and 256 PIDs, with fixed 15-minute workspace
command and 20-minute independent validation deadlines. These are a
provisional **operator-owned versioned profile**, not a knob for agents.
A representative project's cold Go compilation needs substantially more
space than the synthetic fixture. Go workspace images now set
`TMPDIR=/workspace` so the compiler and test binaries use the bounded,
executable workspace rather than the separate 16 MiB noexec /tmp. Workspace
profile versions advanced with this image change. Actual ARM64 memory, timing
and storage headroom still require physical host acceptance; the target must
also accommodate OS and daemon overhead. Do not deploy on an insufficient
host or silently weaken isolation.

Generate a private policy with exact reviewed local image IDs and a dedicated
client certificate fingerprint:

```sh
python3 deploy/project.py policy --workspace-image "$WORKSPACE_IMAGE_ID" \
  --validator-image "$VALIDATOR_IMAGE_ID" --client-fingerprint "$CLIENT_LEAF_SHA256" \
  --output /private/project-policy.json
```

To enable the additional independent database profile, include
`--postgres-validator-image "$POSTGRES_VALIDATOR_IMAGE_ID"` during policy generation.
All three images must be distinct. The added fixed profile has the same
resource ceilings and a provisional 30-minute deadline.

This policy uses separate `go-project-workspace` and
`go-project-validation` capabilities; the latter is still the fixed ordinary
Go checkpoint algorithm, not PostgreSQL evidence. The workspace provides
PostgreSQL for projects that need it. The one-slot capacity intentionally
requires explicitly retiring a warm workspace before submitting a separate
disposable validator. For simultaneous warm and independent validation use
a separately reviewed aggregate policy appropriate to the physical host.
The example policy is for one selected sealed artifact and its reviewed images. Dependency refreshes
or additional projects require separately reviewed versioned image/profile IDs
and capability/grant configuration; never redefine a deployed profile in place.

## 3. Open and hand off to an agent

After real host acceptance and explicit authorization, use trusted native
release tools. Supply the project manifest digest from the trusted preparation
channel. This invocation does not install or start the service:

```sh
python3 deploy/project.py open --authorized-host \
  --client /private/staged/bin/holodeck --dependencies /private/staged/bin/holodeck-dependencies \
  --project /private/prepared-project --project-manifest-sha256 "$PROJECT_MANIFEST" \
  --session project-001 --address PRIVATE_HOST:9443 \
  --ca /private/ca.crt --cert /private/client.crt --key /private/client.key \
  --report /private/project-001
```

The report directory must not exist. The runner verifies the project and
sealed artifact, opens the stable session, uploads the exact bounded
checkpoint, and invokes the image-local restore helper using the independent
commit/tree/digest. The runner initializes colocated Jujutsu and verifies the original commit and tree before handing off the workspace. The authorized agent can then use the returned sandbox ID,
generation and session identity through the existing MCP tools. Do not share
client credentials with the agent or the workspace.

The helper restores a new, shallow Git repository at `/workspace/project`
with a fixed local branch `main`, exact raw commit/tree/regular files,
executable modes and no remote, imported history, hooks, reflog or credentials.
If the selected commit has parents, their IDs remain in its original commit
object; Git treats it as the shallow boundary. No original history is forged.
Existing destinations (even empty ones) are rejected. Failed/interrupted
restore requires inspection; never overwrite a partially restored project
under a new identity to hide uncertainty.

For an agent already holding a workspace and an uploaded checkpoint, the
corresponding existing `holodeck_run` argv is:

```text
["/holodeck-workspace","restore","initial.gz","COMMIT","TREE","SHA256","project"]
```

Use stable step IDs and poll the durable operation. The helper returns the
restored identities. Use Jujutsu for local development. If the trusted project runner
has not already initialized the restored repository, run:

```sh
cd /workspace/project
jj git init --colocate
jj config set --repo user.name "Holodeck Agent"
jj config set --repo user.email "agent@example.invalid"
jj config set --repo 'revset-aliases."trunk()"' main
jj metaedit --update-author
```

Never copy operator configuration or credentials. Verify the original
main commit and tree and confirm that no Git remote exists.

Use `jj status`, `jj diff`, `jj log`, `jj describe` and `jj undo`
for local revision management. Run appropriate project tests before
selecting a candidate checkpoint.

For a single reviewed change based on the restored main bookmark:

```sh
jj describe -m "Describe the reviewed change"
jj bookmark set main -r @
```

Moving main makes the selected revision immutable under the configured
trunk rule. Jujutsu creates a new empty working-copy commit automatically.
Use the selected main commit and tree, not the new working-copy commit,
for checkpoint export.

Git remains the trusted interchange mechanism. Create an incremental
bundle of the selected revision:

```sh
git -C /workspace/project bundle create /workspace/changes.bundle refs/heads/main "^$BASE_COMMIT"
```

Download and verify the whole file using the CLI or MCP stat/chunk reads.
In the original trusted repository, with the reviewed base present, run
`git bundle verify changes.bundle` and fetch to a **new review branch**, never
directly over the current branch. Review source and independent evidence
before any authorized publication. A full standalone Git bundle of a shallow
checkout may omit essential parents and is not supported as a replacement
for this incremental export. Capture exact checkpoint separately for
validation; the snapshot again excludes uncommitted or unrelated files.

## 4. Exercise the representative workflow

Instead of `open`, use `accept` with the same arguments and an explicit new
session/report, plus:

```sh
--verifier /private/staged/bin/holodeck-checkpoint --suite smiddy-postgres
```

Use `--suite go` for ordinary Go only. Use `--suite postgres` for a generic
Go/PostgreSQL project (`smiddy-postgres` remains an alias). The PostgreSQL
suite runs warm ordinary Go tests, starts/verifies the workspace-local
PostgreSQL fixture and runs the fixed all-package race suite, serializing
package execution with `-p 1`. It then exports the original exact committed
checkpoint, compares full bytes and explicitly retires the warm workspace.
It submits the same source to the separately granted
`go-project-postgres-validation` capability. The fresh disposable validator
runs ordinary checks plus the fixed PostgreSQL race check and the trusted
verifier explicitly expects `go-postgres17-offline-v1` report v4. There is
no fallback to ordinary Go evidence if the additional capability or fixture
is unavailable. Neither profile establishes separate restricted runtime-role
acceptance or container persistence. See [checkpoint validation](checkpoint-validation.md)
for the exact evidence contract.
The private report retains workspace and operation IDs, terminal output
and independent validation evidence. No automatic reruns, cleanup on
uncertain failures, or GitHub workflow calls occur.

The representative project preparation and local offline compile/test can
be exercised without a physical target. Actual PostgreSQL execution,
ARM64 image behavior, resource ceilings, live agent transport and runtime
absence must still be checked on the dedicated host. Review this report
and the [host acceptance](release-acceptance.md) gates before real workloads.


## 5. Synthetic independent PostgreSQL acceptance

Before using private project code, copy the original dependency-free fixture
from `deploy/testdata/postgres-project/` in the verified release to a new
trusted temporary Git repository. Commit both files, select that commit/tree
and use section 1 with an empty reviewed local proxy. Build all three reviewed
images, generate the opt-in policy, and run the same section 4 acceptance with
`--suite postgres`. Do not use the application's production database.

The fixture skips its database test during ordinary Go checks, but when the
fixed database validation marker is present it requires the supplied local
DSN, executes SQL through the pinned `psql`, verifies the server version,
Unix-socket connection and an inserted value. In the independent report require
`profile=go-postgres17-offline-v1`, `version=4`, `postgres_version=170012`
and all five checks passing. Inspect actual Docker absence and resource peaks
afterward. A unit test of orchestration is not a substitute for this host gate.
