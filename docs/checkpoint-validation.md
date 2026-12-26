# Stretch milestone: offline Go checkpoint validation

Holodeck's first complete checkpoint path takes a trusted local repository and an exact **full Git commit ID**, captures its committed source, and runs a fixed Go validation profile inside a disposable sandbox. No Git credentials, host source mounts, network dependency fetch or consumer-selected runtime parameters are needed.

## Capture and identity

`holodeck-snapshot REPOSITORY FULL_COMMIT_ID` reads raw commit/tree/blob objects using Git plumbing. It rejects moving references, symlinks, submodules, nonregular modes, unsafe paths, duplicate paths and unsupported trees (including empty subtrees not represented by recursive ls-tree). Dirty and untracked files are excluded. Attributes such as export-ignore and export-subst do not affect capture.

The versioned gzip/JSON bundle contains raw commit bytes and regular files with Git modes. The receiver independently reconstructs exact Git blob/tree/commit IDs (SHA-1 or SHA-256 repository format), verifies canonical JSON and bounds encoded/expanded input before extracting. SHA-1 is used only for compatibility with Git object identity, not as a new security primitive. Evidence also includes SHA-256 of the exact wire bundle. A trusted consumer must choose and authorize the expected commit/tree; a self-contained bundle is not a signed provenance assertion.

Limits: 512 KiB encoded, 8 MiB expanded JSON, at most 1024 regular files, at most 1 MiB per blob or commit object. JSON base64 overhead reduces the usable source budget. The general finite stdin ceiling grows to 512 KiB (still within the existing 1 MiB RPC message limit); the host retains its fixed eight-active-record bound. Large repositories and inputs fail closed rather than silently truncating. Git capture runs on the trusted calling machine with a trusted Git binary and repository alias, no remote acquisition.

## Fixed capability

An administrator can set a profile's optional `fixed_command` field. Only that exact absolute executable, with no additional arguments, is accepted by Execute. An omitted field preserves the earlier structured-argv contract and existing ledger profile equality. A change to a profile already bound to a sandbox fails the existing drift/authorization checks.

The reviewed Go validation image contains `/holodeck-go-validate` and a pinned Go toolchain at `/usr/local/go/bin`. The wrapper refuses obvious accidental host invocation (checks UID/GID, seccomp, no-new-privileges, effective capabilities, loopback-only interfaces and readonly root). Those checks do not replace independent host acceptance.

The fixed profile creates a fresh private source copy and scratch/cache/home per check and runs:

- `gofmt -l` for committed Go files (nonempty output is a format failure).
- `go vet ./...`
- `go test -count=1 ./...`
- `GOOS=linux GOARCH=arm64 go build ./...`

CGO is disabled. No inherited host environment, shell interpolation, caller-specified packages/flags, workspace overrides or runtime downloads. Dependency resolution is offline (`GOPROXY=file:///opt/holodeck/dependencies/proxy`, `GOSUMDB=off`, `GOVCS=*:off`, local toolchain); the [sealed dependency artifact](dependencies.md) is reviewed and baked into the read-only image, with a fresh writable module cache per check. Missing dependencies fail rather than enabling network access. Vendor/multi-module support, race testing and larger repository transport remain separate work.

Each check returns status, exit code when observed, duration, bounded combined diagnostic prefix (2 KiB raw per check, base64 in JSON report v3), original byte count, truncation and SHA-256 of all diagnostic bytes. Report includes exact commit/tree, bundle digest, sealed dependency manifest digest and observed toolchain. Consumer must correlate with expected identity/profile and reject uncertainty/truncated whole reports. No check result overrides the supervisor's terminal state or cleanup verification. These checks execute repository-controlled code inside one sandbox: fresh copies prevent normal mutations leaking across checks, but malicious code can interfere with other same-UID processes or falsify test semantics. This is checkpoint evidence, not independent proof of arbitrary adversarial code correctness. Whole-container deletion is the containment boundary.

## Staging after host acceptance

On a trusted build machine, cross-build the helper and validator:

```sh
mkdir -p dist
go build -trimpath -o dist/holodeck-snapshot ./cmd/holodeck-snapshot
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/holodeck-go-validate ./cmd/holodeck-go-validate
```

On the dedicated ARM64 rootless Docker host, use an administrator-reviewed and preloaded Go base image pinned by digest (no secrets, no declared volumes, `/bin/sleep` supports infinity). Stage the reviewed sealed artifact at `dist/deps/` as described in [dependencies](dependencies.md). Review the build context; do not copy source or credentials into the image. The following illustrative build is not a deployment authorization:

```sh
docker --host "unix://${XDG_RUNTIME_DIR}/docker.sock" build --network none --pull=false \
  --build-arg GO_BASE=REVIEWED_PRELOADED_GO_IMAGE_REFERENCE \
  -f deploy/Dockerfile.go-validation -t holodeck-go-validation:reviewed dist
```

BuildKit may resolve image metadata independently of RUN networking; verify/restrict image acquisition separately. Pin the resulting local image ID in a private copy of `deploy/policy.go-validation.example.json`, with the intended dedicated certificate fingerprint. Profile values are examples and must be verified on actual hardware. Merge the profile and grant into an operator-owned policy only after acceptance. Never change an existing versioned profile in place.

## Submit a checkpoint

Capture from the authorized local repository; retain the exact bundle with the durable job record or store its digest and reproducible capture inputs. Retries must use identical bytes and job identity.

```sh
umask 077
holodeck-snapshot /authorized/repository FULL_COMMIT_ID > checkpoint.gz
holodeck -address PRIVATE_HOST:9443 -ca ca.crt -cert client.crt -key client.key \
  -stdin submit STABLE_JOB_ID go-validation /holodeck-go-validate < checkpoint.gz
holodeck -address PRIVATE_HOST:9443 -ca ca.crt -cert client.crt -key client.key \
  -timeout 360s wait OPERATION_ID
```

The CLI result contains raw report stdout as protobuf JSON base64. Do not treat a successful CLI RPC as a successful checkpoint; require terminal SUCCEEDED and exit zero, nontruncated stdout, strict verified report and expected commit/tree/bundle SHA-256. A FAILED ticket may contain valid check diagnostics. TIMED_OUT/CANCELLED/UNCERTAIN are not passing validation. This provides the Holodeck-side Go validation capability that Smiddy can wire to its approved repository alias and durable operation.

## Verification boundary

Automated tests exercise real Git SHA-1/SHA-256 repositories, dirty/untracked exclusion, executable mode, source/tree tampering, symlink/path rejection, deterministic encoding, bounded diagnostics and fixed profile commands. A local opt-in original Go fixture exercises the real toolchain without executing user repository code. Run it explicitly with `HOLODECK_LOCAL_VALIDATION=1 go test -run TestLocalRealGoFixture ./validation`. Docker/native ARM64 acceptance, effective offline dependency cache, actual repo-specific tests and Smiddy-side publication remain required before use in production. No production deployment is authorized by this work.

## Consumer-side evidence verification

The public `checkpoint` package turns an independently reviewed commit/tree,
exact bounded source bundle, pinned full toolchain version and independently selected dependency manifest digest into an immutable
fixed-argv request and expected identity via `checkpoint.Prepare`. Persist the
request/job before submission; persist the authenticated ticket with
`checkpoint.Bind`. After polling, `checkpoint.Verify` correlates operation ID,
sandbox ID and generation, requires normal terminal cleanup-confirmed state,
rejects incomplete or noncanonical JSON, validates report version, expected
source, dependency artifact and toolchain, exact ordered four-check outcomes and diagnostic bounds.
For complete diagnostic prefixes, it independently rehashes the raw bytes.
Truncated diagnostic hashes are retained as reported evidence, not independently
verified full content; an entirely truncated operation result is rejected.

Use `Evidence.Passed` only when Verify succeeds. A normal complete failed
checkpoint can produce usable diagnostic evidence with Passed false. Timeout,
cancellation, uncertain cleanup, mismatched identity, unknown fields, duplicate
fields and missing results fail closed. A successful RPC is not a successful
checkpoint. Report v3 preserves raw diagnostic bytes as base64 rather than
lossy UTF-8 replacement. Earlier experimental v1/v2 reports must be revalidated
as fresh explicitly authorized jobs, not silently upgraded.

For human or CLI-driven testing, save the authenticated submit ticket and
terminal operation JSON. The offline verifier does not connect to the server:

```sh
holodeck-checkpoint checkpoint.gz EXPECTED_COMMIT EXPECTED_TREE \
  'go version go1.27.5 linux/arm64' EXPECTED_DEPENDENCY_SHA256 ticket.json terminal.json
```

Exit 0 means verified passing evidence; exit 1 means verified failing evidence;
exit 2 indicates incomplete, invalid or uncertain evidence. This verifies
correlation/consistency of authenticated Holodeck results, not signatures on
local JSON files or truthfulness of malicious repository-controlled tests.
Transport results must come from the trusted authenticated server. Toolchain and dependency digest expectations come from the reviewed image/artifact record, never from the result itself.


## Explicit independent PostgreSQL profile

The ordinary `go-offline-v2` report v3 and its four ordered checks remain
unchanged. For a project that requires a disposable real database, the
operator may grant the separate fixed executable
`/holodeck-go-postgres-validate` in the reviewed Go/PostgreSQL validation
image. The `go-postgres17-offline-v1` report v4 requires the same four checks
followed by `postgres-race`: `go test -race -count=1 -p 1 ./...` with
`CGO_ENABLED=1`, fixed offline dependencies and a fresh source/cache.
Only this check receives the socket-only fixture DSN through
`HOLODECK_TEST_DATABASE_URL`, its compatibility alias
`SMIDDY_TEST_DATABASE_URL`, and the marker `HOLODECK_POSTGRES_VALIDATION=1`.
No caller database URL, credentials, arbitrary test filters or flags are
accepted. The fixture is started and checked for pinned PostgreSQL 17.12
identity, checked again after execution, and stopped before full evidence
is emitted. Failed or uncertain fixture setup, health or shutdown means
incomplete evidence, never a passing checkpoint.

Consumers select the profile independently with
`checkpoint.PrepareForProfile` or `checkpoint.InspectBundleForProfile`;
persist the expected profile with the source and ticket. MCP validate and
verify tools accept an optional `profile` field, defaulting to ordinary Go.
The verifier requires exact expected report version and profile, pinned
`postgres_version=170012`, and all five ordered check results. A normal
ordinary report cannot satisfy PostgreSQL evidence, and vice versa.

```sh
holodeck-checkpoint -profile go-postgres17-offline-v1 checkpoint.gz EXPECTED_COMMIT EXPECTED_TREE \
  'go version go1.27.5 linux/arm64' EXPECTED_DEPENDENCY_SHA256 ticket.json terminal.json
```

The database shares the workload UID inside the disposable container; this is
not a separate trust boundary or proof that arbitrary project tests exercised
all database paths. Projects must contain meaningful database tests and avoid
silently skipping them when the fixture is available. The separate runtime
role/permission gate, production persistence, actual Docker/ARM64 execution
and physical host resource acceptance remain separate. See
[project development](project-development.md#5-synthetic-independent-postgresql-acceptance)
for the synthetic real-SQL host gate.
