# Workspace files and durable checkpoint export

The reviewed development image contains a small static `/holodeck-workspace` helper. It is invoked through the existing authenticated workspace SDK and durable execution tickets, not the Docker archive API, a mounted host directory, or a new privileged service. No new caller-controlled runtime parameters. A profile must allow at least 64 KiB aggregate command output for full-size downloads. The example Go workspace policy is an administrator-owned starting point, not a deployment authorization.

## Transfer semantics

- List one sorted directory (up to 128 observed entries); dot means workspace root. Larger or unsupported listings fail rather than silently omit entries. The staging namespace is excluded.
- Upload a regular/executable file up to 8 MiB, in 512 KiB chunks, to a workspace-relative path. A manifest binds size, SHA-256, destination and executable bit. Write chunks to bounded workspace staging; only a complete digest-verified file atomically replaces the destination. Parent directories are created as needed. A failed transfer leaves the old destination intact unless the final rename already completed and the response was lost; retry the same job to recover the authoritative outcome.
- Download a regular file in 64 KiB chunks, checking exact sizes and the entire SHA-256 before returning any bytes. No partial output on a failed check. The helper rejects unsafe relative paths, final symlinks, nonregular files, excessive bounds and mismatched chunks. Root-scoped filesystem access stays within the opened workspace; internal symlink aliases and same-UID changes are not an independent trust boundary.
- Export an exact Git checkpoint from a repository subdirectory and independently expected full commit/tree IDs. The helper uses the existing canonical snapshot codec, and the consumer decodes and re-verifies before returning the gzip bundle. Dirty/untracked source is excluded. Existing validation limits (512 KiB encoded, 8 MiB expanded and regular committed blobs) still apply. This export is a **validation snapshot**, not a native Git bundle or complete history.

The Go client exposes List, Upload, Download and ExportCheckpoint with a durable Transfer identity. Jobs must be newly chosen for new observations/writes; identical retries return the historical tickets/bytes, not newly read files or another write. Persist exact arguments and input until the result is resolved. A changed file during a multi-command download can cause a digest failure; do not trust partial content or use a new ID merely to hide a failed/uncertain command. A definitive failed transfer may be intentionally restarted under a new job after inspection. In-workspace staged data is reclaimed on normal commit; incomplete staging consumes bounded tmpfs until intentionally removed or retired. The 1,024-ticket workspace and global ticket bounds still apply; larger transfers cost multiple tickets. The server ledger stores command stdout, so **never transfer credentials or secret files**. File transfer is not signed attestation; all code in one workspace shares its same-UID trust domain.

## Checkpoint-only project onboarding

For real development, prefer [exact shallow Git restoration and incremental export](project-development.md) over uploading full source history. Both paths remain supported.

## CLI workflow

Use verified mTLS flags with each invocation (shown omitted). All command operations are sequential: wait for each ticket before the next step. File operations wait for their component tickets automatically. Set a sufficiently large local timeout for multi-chunk transfers. No GitHub Actions minute is spent on these checks.

```sh
holodeck open-workspace session-001 go-workspace

# Import a native Git bundle created in a trusted repository.
git bundle create source.bundle main
holodeck -timeout 300s upload SANDBOX 1 import-001 source.bundle < source.bundle
holodeck run-workspace SANDBOX 1 clone-001 git clone -b main /workspace/source.bundle /workspace/project
holodeck wait TICKET

holodeck list SANDBOX 1 list-001 project
holodeck upload SANDBOX 1 edit-001 project/main.go < main.go
holodeck run-workspace SANDBOX 1 test-001 /bin/sh -c 'cd project && go test ./...'
holodeck wait TICKET

# Commit reviewed source in the workspace using ordinary Git commands.
# Obtain full commit and tree IDs and select them in the trusted consumer.
holodeck -timeout 300s -output checkpoint.gz export-checkpoint SANDBOX 1 checkpoint-001 project COMMIT TREE checkpoint.gz

# For a resumable Git repository, separately export native Git history.
holodeck run-workspace SANDBOX 1 bundle-001 git -C project bundle create /workspace/result.bundle main
holodeck wait TICKET
holodeck -timeout 300s -output result.bundle download SANDBOX 1 download-001 result.bundle
# Inspect/verify the native bundle and reviewed changes in a trusted local repository.
```

With `-output`, the CLI fsyncs a private temporary file and atomically renames only after complete verification; it also syncs the destination directory. Without it, download and checkpoint export write verified raw bytes to stdout; use care with shell redirection. Upload reads bounded stdin directly; `-executable` sets owner executable mode, not arbitrary permission bits. Choose checkpoint destinations outside the project tree to avoid including generated files in a later commit. Publication to GitHub remains separately authorized and performed by the trusted consumer, never by the workspace.

## Host acceptance

Build the Linux helper with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/holodeck-workspace ./cmd/holodeck-workspace`. Stage the [sealed dependency artifact](dependencies.md) at `dist/deps/`. Stage the pinned Jujutsu release at `dist/jujutsu/` using the [Jujutsu runbook](jujutsu.md). Build `deploy/Dockerfile.go-workspace` with the administrator-reviewed preloaded base image and pin the resulting image ID. Configure `deploy/policy.go-workspace.example.json` with the actual image ID and authorized certificate fingerprint; do not change a deployed profile in place. After the separate isolation and workspace acceptance gates, run `python3 deploy/transfer_acceptance.py --ca ... --cert ... --key ...` from a trusted machine with Git and the CLI. The fixture creates an original Go repository, transfers multi-chunk binary data and native Git history, edits a file, runs Go tests entirely offline, commits, exports both checkpoint formats, clones the result locally and checks its commit. No production deployment, external service or credentials are required by the fixture. Real host execution is still required; local filesystem/Git and protocol tests do not establish runtime containment.
