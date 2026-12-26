# Contained execution (milestone 3)

Holodeck now exposes one-shot execution tickets for the first disposable validation workload. This is intentionally not the persistent development-workspace API.

## Contract

- Administrators must explicitly opt in with `-enable-execution` after target-host acceptance. Discovery reports this flag, not live runtime health.
- Provision a sandbox, then call Execute with its ID, generation, owner-scoped idempotency key and structured argv. No new image, environment, working directory, UID, mount, network, credential or timeout fields are accepted. A caller may deliberately invoke a shell inside the sandbox, but Holodeck never runs a host shell.
- A sandbox accepts **one** execution ticket. Exact retries return that ticket, including its terminal result; different argv or sandbox with the same owner/key conflicts. Another execution key cannot reuse a consumed sandbox.
- Non-interactive only: stdin is bounded to 512 KiB; up to 128 arguments, 8192 bytes each, 32768 bytes combined, valid UTF-8, no NULs. Interactive stdin and long-running reusable workspaces are deferred.
- Execute grants include the supervisor's mandatory cleanup of that sandbox; they do not grant the independent Retire RPC. GetOperation and CancelOperation remain separate owner-scoped grants.
- Execute returns a durable running ticket without waiting for command completion. RPC cancellation does not cancel accepted work. Poll GetOperation, or explicitly CancelOperation. Retirement is rejected while the ticket is running.
- Profile deadline covers runtime execution (including preflight and attachment). Cleanup has a separate deadline of up to 45 seconds. Shutdown cancels workers and waits for cleanup. One execution per sandbox bounds active workers by lifecycle capacity.
- Stdout and stderr share the server-owned output byte limit; additional bytes are consumed and discarded, with truncation indicated. Output is raw bytes; no terminal interpretation. The result is durable in the private ledger. Commands and stdin are not logged or persisted; the argv and input fingerprint is retained for idempotency. Treat captured output as potentially sensitive.
- Successful or failed commands include the observed exit code only after exact sandbox absence is verified. Cancellation and timeout are terminal only after confirmed cleanup. A transport error or unsafe/unverified cleanup produces UNCERTAIN; a sandbox whose cleanup cannot be verified is quarantined. Quarantine requires operator intervention, not automatic deletion.
- On restart, previously running commands are never replayed. Holodeck attempts verified removal of their owned sandbox, then records UNCERTAIN, with retired/quarantined sandbox state as appropriate. Cleanup authority is derived from the prior durable execution acceptance even if policy was revoked meanwhile; RPC grants still gate retrieval.
- The local bbolt ledger atomically persists ticket and sandbox state before execution and at finalization. A failed final write leaves the durable running ticket fenced for restart recovery; the daemon logs its ID and never reports a manufactured result. Tombstones and ticket results count against the existing 4096-record lifetime bound.

## Docker adapter

Docker exec create uses the verified full container ID, fixed nonroot UID:GID, fixed workspace, no privilege, bounded finite stdin, no TTY, and stdout/stderr attachment. Exec ID is validated and inspected against the immutable container ID; the actual container configuration is rechecked before starting. The attached stream uses Docker's non-TTY framing with fixed-size buffers. For nonempty stdin a dedicated local Unix connection upgrades to a raw full-duplex stream; write-half close sends EOF without discarding output, under the same server-owned deadline. An exit status is read only from an inspected stopped exec. A lost create/start/inspect response is not replayed. Force removal of the verified container is the cancellation/descendant cleanup mechanism; a disconnected attachment alone is not proof a process stopped.

## Validation gate

The opt-in flag is for controlled host acceptance, not certification. Before production, exercise on the dedicated rootless ARM64 host: observed exec UID and cgroup/namespace/seccomp limits, actual network denial and no host mounts, large/malformed output, timeout, cancellation with descendants, early PID 1 exit, daemon and supervisor crash/restart, exact deletion and independent resource checks. The current HTTP fixtures and Go race tests do not prove kernel containment or actual Docker attach behavior. See [consumer integration and host acceptance](integration.md).

Reference: [Docker Engine API v1.44](https://docs.docker.com/reference/api/engine/version/v1.44/).

Reusable workspace execution is a separate administrator-selected profile mode; see [workspace semantics](workspaces.md). The disposable contract described above remains unchanged.
