# Verified release and dedicated-host acceptance

This is the handoff from implementation to actual host evaluation. It does not
install, configure or start anything automatically. Real kernel and runtime
acceptance is a separate gate. Use a dedicated Linux account, rootless Docker
daemon, cgroup v2 and private operator-owned directories, never the production
daemon or Terry. See [integration](integration.md) and [operations](operations.md).

## 1. Assemble and verify a release

From a trusted reviewed **clean committed** checkout, with the pinned Go
toolchain and verified module cache already present:

```sh
python3 deploy/release.py build --go "$(command -v go)" --arch arm64 \
  --output /private/holodeck-release
```

Choose `amd64` for an x86-64 Linux test host. This builds all eleven binaries
without module acquisition or CGO, and copies an exact allowlist of committed
runbooks, Dockerfiles, service and scripts. Record the reported Git commit,
architecture and manifest SHA-256 through an independent trusted channel;
these are not signatures or proof that the builder itself was trusted.
Transfer the directory with file modes preserved. On the receiving host use
the verification script from a separately trusted reviewed checkout, not
code obtained from an unverified package:

```sh
python3 deploy/release.py verify --package /private/holodeck-release \
  --commit "$REVIEWED_COMMIT" --arch arm64 --manifest-sha256 "$REVIEWED_MANIFEST"
python3 deploy/release.py stage --package /private/holodeck-release \
  --commit "$REVIEWED_COMMIT" --arch arm64 --manifest-sha256 "$REVIEWED_MANIFEST" \
  --output /private/holodeck-staged
```

Staging copies to a new directory and verifies again; existing releases are
never overwritten. Use private, exclusive parent directories, and do not alter
a verified package during use. No credentials belong in it.

## 2. Prepare a synthetic, offline fixture

On a trusted native development machine (not necessarily the Pi), build the
native acquisition tools from the same reviewed commit. Use the exact Go
release selected for the target images; the acquisition architecture may differ.

```sh
mkdir -p /private/fixture-tools
go build -o /private/fixture-tools/holodeck-snapshot ./cmd/holodeck-snapshot
go build -o /private/fixture-tools/holodeck-dependencies ./cmd/holodeck-dependencies
python3 deploy/prepare_acceptance.py fixture --go "$(command -v go)" \
  --snapshot /private/fixture-tools/holodeck-snapshot \
  --dependencies /private/fixture-tools/holodeck-dependencies \
  --toolchain 'go version go1.27.5 linux/arm64' --output /private/holodeck-fixture
sha256sum /private/holodeck-fixture/fixture.json
```

For macOS use `shasum -a 256`. Substitute the exact reviewed native Linux
**runtime** Go version if it differs. The fixture uses a deterministic
dependency-free synthetic Git commit, an exact committed source snapshot and
a sealed empty module proxy; it does not fetch project source or credentials.
Record the fixture manifest digest independently and transfer its directory.
The dependency acquisition tool verifies the sealed artifact before publishing.

## 3. Create four reviewed images and the combined test policy

Use the instructions in [integration](integration.md),
[workspace transfer](workspace-transfer.md), [checkpoint validation](checkpoint-validation.md),
[dependencies](dependencies.md) and [PostgreSQL workspaces](postgres-workspaces.md)
to build the existing images. Use only reviewed local architecture-specific
base images; the exact PostgreSQL release is 17.12. Each image build uses
`docker --host "unix://${XDG_RUNTIME_DIR}/docker.sock" build --network none --pull=false`.
Prepare separate clean contexts containing only these files:

| Dockerfile | Context |
|---|---|
| probe | staged holodeck-probe binary |
| go-workspace | staged holodeck-workspace binary, verified jujutsu/ and fixture deps/ |
| go-validation | staged holodeck-go-validate binary and fixture deps/ |
| go-postgres-workspace | staged holodeck-workspace and holodeck-postgres binaries, verified jujutsu/ and fixture deps/ |

Prepare the pinned Jujutsu binary for both workspace contexts using the [Jujutsu runbook](jujutsu.md).

Go and PostgreSQL bases must be prepared and reviewed separately, using the
documented base arguments. Inspect each built image's exact local ID using
`docker --host "unix://${XDG_RUNTIME_DIR}/docker.sock" image inspect --format '{{.Id}}' IMAGE`.
Create a private policy with one dedicated synthetic client certificate:

```sh
python3 deploy/prepare_acceptance.py policy --probe "$PROBE_ID" \
  --workspace "$WORKSPACE_ID" --validation "$VALIDATOR_ID" --postgres "$POSTGRES_ID" \
  --client-fingerprint "$CLIENT_LEAF_DER_SHA256" --output /private/acceptance-policy.json
```

The combined policy uses fixed reviewed profiles; it permits two simultaneous
workspaces and reserves up to four CPU cores, 3 GiB memory, 1.5 GiB tmpfs and
384 PIDs. Confirm the host can accommodate that budget **plus OS and daemon
headroom**. Smaller hosts can run appropriately selected individual acceptance
procedures but cannot claim full suite success. No user-adjusted sandbox
parameters are introduced.

Use the [integration instructions](integration.md) for explicit test-only
service setup, including dedicated CA, server and client certificates, empty
private state and a **loopback** listener. For this test only, both
`-enable-execution` and `-enable-workspaces` must be explicitly enabled after
review of the host and generated policy; the default service disables both.
Do not grant production identities or expose the service publicly.

## 4. Run the combined acceptance suite

Run from the reviewed checkout on the dedicated target host. The package and
fixture must remain private and immutable during the run. The Docker daemon
must be empty, and must be the same dedicated daemon used by the test service.

```sh
python3 -B deploy/accept_suite.py --dedicated-host \
  --package /private/holodeck-staged --commit "$REVIEWED_COMMIT" --arch arm64 \
  --manifest-sha256 "$REVIEWED_MANIFEST" --fixture /private/holodeck-fixture \
  --fixture-manifest-sha256 "$REVIEWED_FIXTURE" --run-id acceptance-001 \
  --docker-socket "${XDG_RUNTIME_DIR}/docker.sock" \
  --ca /private/server-ca.crt --cert /private/acceptance.crt \
  --key /private/acceptance.key --report /private/acceptance-001
```

The report directory must not exist. The suite verifies identities, runs the
isolation probe, reusable sessions, binary transfer/Git export, PostgreSQL
isolation, then an actual MCP stdio client through the mTLS bridge. The latter
reopens the same workspace, transfers source, edits and tests, captures a
committed checkpoint despite a dirty working tree, compares it with the
independently prepared bytes, retires the workspace, and independently
verifies a fresh disposable validation ticket before confirming cleanup.
The suite checks the dedicated daemon is empty after each stage. It produces
private stage logs and a JSON report with host/release/fixture identities,
stage outcome and duration. It stops on uncertainty without destroying
evidence, deleting containers, or automatically retrying. Preserve the
original stable identities and inspect the ledger/runtime before any
deliberately new run. Interrupted reports are not passes.

## 5. Independent operator gates

A passing automated report is not a production approval. Complete and record
the [independent host acceptance](integration.md#independent-host-acceptance-required-before-smiddy-deployment):
actual kernel isolation and resource enforcement, controlled host and network
sentinels, process-descendant cleanup, restart/expiry/quarantine recovery,
multiple principals and untrusted certificate rejection. Validate the actual
consumer's access boundary and representative project (including dependency
artifact and source-size limits), and obtain explicit approval before real
workload deployment. No physical-host result is asserted by this repository.

### Executable workspace mounts

On the dedicated ARM64 rootless Docker 29.10.2 host, omitting `exec` from
workspace tmpfs options produced an effective `noexec` mount and prevented
Go test binaries from running. Explicit `exec` corrected the behavior in a
separate disposable container. The adapter requests `exec` for `/workspace`
and retains `noexec` for `/tmp`; the probe checks effective mount flags and
the MCP checkpoint stage exercises actual Go test execution. Retire existing
workspaces with the original supervisor before upgrading, since the expected
mount configuration changes. Preserve prior acceptance reports.
