# Sealed offline Go dependencies

Holodeck uses Go's native file-proxy format, not an agent-populated shared extracted module cache. Dependency acquisition is an explicitly separate, trusted administrative step. All workspaces remain network-disabled. The existing Docker policy and canonical RPC contract are unchanged.

## Build and review

Use an approved local Go proxy directory (for example a dedicated, reviewed acquisition cache's `cache/download`), populated separately from approved origins with normal Go checksum verification. Do not use an agent's writable module cache, arbitrary URL, credentials, private module secrets or live network access in Holodeck. This command does **not** acquire missing dependencies from outside the local proxy or run repository code.

From a trusted checked-out commit, produce the exact source snapshot with `holodeck-snapshot`. Its root `go.mod` and canonical `go.sum` are the dependency authority. Missing locked checksums, changed module/source checksums, unavailable versions, local or versioned replace directives, automatic toolchain upgrades, and changes to the input lockfiles fail closed. Multi-module workspaces, vendor-only flows, and dependencies outside the selected locked graph are not supported by this first Go-specific staging mechanism. The builder seals exactly the modern Go module's explicitly selected direct and indirect requirements using ordinary `go mod download`, not `go mod download all`. The latter may require unused transitive zip sums that `go mod tidy` deliberately omits. All selected module and go.mod hashes must already be locked; unexpected or missing selected modules, or any lockfile mutation, fail closed. If a real build needs more modules, review and commit the appropriate tidy requirements and sums before restaging.

```sh
go build -o holodeck-dependencies ./cmd/holodeck-dependencies
holodeck-dependencies build /absolute/path/to/go checkpoint.gz /absolute/reviewed/proxy /absolute/build-context/deps
holodeck-dependencies verify /absolute/build-context/deps checkpoint.gz
```

Build runs only Go's module metadata and download commands with a fresh temporary cache, a file-only proxy, `GOSUMDB=off`, no VCS, no inherited credentials, and the local toolchain. Disabling sumdb here is deliberate: all downloaded module and go.mod hashes must match committed h1 entries. This is not a substitute for upstream checksum authentication during acquisition. The tool is intended to run in an operator-controlled, quota-limited preparation environment with a reviewed local proxy; the artifact limits are not a hard quota on Go's temporary acquisition directory.

Every selected module contributes its native `.info`, `.mod`, and `.zip`; no extracted tree, build cache, mutable list, lock file or arbitrary host paths are included. The canonical manifest includes exact go.mod/go.sum SHA-256, acquisition toolchain, sorted per-file raw SHA-256 and length. Verification checks all files, exact directory set, complete triplets, no symlinks and strict canonical manifest encoding. Artifact limits: 3,072 files, 64 MiB per zip, 1 MiB per metadata file, 256 MiB aggregate. The manifest digest is stable for identical artifact bytes and acquisition toolchain metadata. Keep it with the independently reviewed release/profile record. Verify before building and reject alterations. Build publishes only a verified new directory; use a private parent and do not race builders targeting the same path.

## Image preparation

Stage the `deps/` directory beside the reviewed native helper binaries in the build context. Development workspace contexts also require the verified `jujutsu/` directory described in the [Jujutsu runbook](jujutsu.md). Both `deploy/Dockerfile.go-workspace` and `deploy/Dockerfile.go-validation` copy the same artifact format into `/opt/holodeck/dependencies`, root-owned and read-only. Use a reviewed preloaded architecture-specific base with the **same Go release** as acquisition, and build with no network/pulls. The image IDs differ; select each exact resulting ID in its own versioned administrator profile. Even a dependency-free source needs an empty sealed artifact built from its module inputs. Do not modify an already deployed profile definition in place; use a newly versioned profile when the reviewed image changes.

The workspace starts with a writable, bounded module cache in its existing tmpfs and only the baked file proxy. Warm tests reuse that cache; an agent can edit code freely, but a new dependency/version outside the artifact requires a reviewed refresh and new image/profile. No agent can request a network exception. The agent's cache is never imported into independent validation.

The disposable validator v2 verifies the manifest and all artifact bytes against the exact snapshot's module inputs **before running any source checks**. It requires matching Go release (acquisition may be amd64 and validation arm64). Each check starts with its own source, module cache, build cache, home and temp directory. Go resolves only from the immutable file proxy and checks committed sums; no direct fallback. Readonly module semantics prevent lockfile repair in validation. Missing dependencies or invalid artifacts fail closed. Separate fresh writable module caches allow bounded cleanup, not cross-check trust.

## Evidence

Report schema v3 includes the exact dependency manifest SHA-256. The consumer pins it independently along with commit, tree, source-bundle digest and full runtime toolchain. `checkpoint.Prepare` and `InspectBundle` now require this additional expected digest. The offline verifier CLI takes it before the ticket/result arguments. Previous schema v2 evidence is not sufficient for the new profile and must be revalidated as a new authorized job. Go version release matching permits a different preparation architecture; full runtime version must still match the consumer expectation. The artifact digest is not a signature or a claim that arbitrary source tests are trustworthy.

## Acceptance

Routine tests create an original synthetic local proxy with locked module sums, verify repeatable packaging, reject modified module bytes, missing hashes, replace directives, extra/symlink/missing files and wrong module input. A local opt-in compiles the synthetic dependent program against the sealed mirror, verifies the extracted cache with Go and demonstrates missing-dependency failure with an empty cache. Run:

```sh
HOLODECK_LOCAL_DEPENDENCIES=1 go test -run TestLocalOfflineDependencyBuild -v ./dependency
HOLODECK_LOCAL_VALIDATION=1 go test -run TestLocalRealGoFixture -v ./validation
```

On the dedicated host, independently check actual image/profile acceptance and run a reviewed nontrivial dependency-bearing Go workspace plus disposable checkpoint using the same artifact. Confirm both are network-disabled and a mismatched lockfile/artifact fails. Physical-host acceptance remains pending; no deployment or registry push is authorized by this change.
