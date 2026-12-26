# Sandbox lifecycle (milestone 2)

The authenticated caller selects a capability and idempotency key. Holodeck alone chooses the runtime, image and limits. Provision, inspect and retire have independent grants. Execution, operation retrieval and cancellation are separately enabled by the [execution milestone](execution.md). Discovery reports whether the lifecycle service is configured, not a live per-profile health guarantee.

## Durability

A private local bbolt database is the authoritative intent ledger. It uses an exclusive process lock and synchronous transactions. There is no distributed ownership or external database requirement. Use one ledger and supervisor per dedicated runtime namespace; do not restore a stale ledger over a running runtime or delete it while resources exist.

- Persist provision intent and immutable identity before any runtime side effect.
- Persist the creation-attempt marker before a create request. If the response is lost, inspect for an exact match; if absent, quarantine instead of risking a late duplicate. A crash before the create request can therefore conservatively quarantine an unused slot.
- Verify ownership, actual configuration and stable backend ID. Persist the ID before starting. Starting verifies the already-created ID; it cannot create a replacement.
- Persist retirement intent before deleting. Inspect by the stable ID and exact identity; verify absence after deletion. A reused name or renamed resource is not treated as safe absence.
- On startup reconcile nonterminal records before accepting connections. Unavailable observations block recovery; mismatches are quarantined. Changed/revoked policy does not authorize automatic creation or deletion.
- Quarantine is a durable terminal state requiring human investigation. Holodeck does not silently delete unknown containers, reset the ledger, or automatically reclaim quarantined capacity. A local offline operator can release a known quarantine only after exact verified absence. See [operations](operations.md).

Keys are 1–128 ASCII letters, digits, dots, dashes or underscores; scoped to the authenticated owner and action. Provision retries return the same sandbox or conflict if capability/profile differs. Retirement requires the same sandbox generation and key. Records are never reused. Host-wide reservations are controlled by the explicit administrator capacity policy, with at most eight nonretired records and 4,096 total records including tombstones. There is no automatic tombstone expiry. See [operations](operations.md) for aggregate resources, inventory fencing and abandoned disposable cleanup.

## First adapter: rootless Docker

Dedicated Linux test host only. Configure rootless Docker under a dedicated unprivileged host account, cgroup v2 with systemd and delegated CPU/memory/PID controllers; builtin seccomp required. Holodeck checks the Docker API info before runtime operations. The adapter uses a fixed API v1.44 over a local Unix socket; Docker must support that version. Do not expose the Docker socket to agents, the network, or containers.

Administrators preload a reviewed Linux image containing /bin/sleep supporting finite seconds. The Docker profile's image_digest is the exact local Docker image ID (sha256 of image config), **not** a tag or registry manifest digest. Images with declared volumes are rejected. The image is trusted administrator material and must not contain credentials, sensitive environment defaults or unexpected programs. No pull is performed.

Containers use UID:GID 10001:10001, an immutable root filesystem, no network, dropped capabilities, no-new-privileges, private IPC/cgroup namespaces, no host mounts/devices/ports, no restart policy, bounded memory/no swap, CPU and PID limits, and no Docker log file. Workspace and temporary storage are bounded tmpfs; the disk budget includes 16 MiB /tmp and 8 MiB /dev/shm. Minimum memory and disk are 32 MiB. Tmpfs consumes memory, not persistent disk; **the workspace does not survive a container stop or host reboot**. Persistent development storage is deliberately deferred. Actual enforcement must be confirmed on the target kernel/runtime.

Example command for a test host after provisioning administrator TLS files and a private local state directory (0700, owned by the supervisor):

```sh
holodeckd -policy config.local.json -tls-cert server.crt -tls-key server.key \
  -client-ca client-ca.crt -docker-socket /run/user/1001/docker.sock \
  -state /var/lib/holodeck-private/ledger.db
```

Both socket and state (and an explicit capacity budget in policy) are required together to enable lifecycle; otherwise the daemon exposes discovery only. The socket and ledger cannot be chosen by RPC callers. Server binds loopback by default.

## Validation boundary

Local tests exercise real bbolt transactions/restarts, mTLS gRPC calls, concurrency and an HTTP fixture modeling the Docker API, with a separate Unix-socket transport test where permitted. They do not prove Docker behavior, kernel isolation, no-network enforcement, effective cgroup limits or tmpfs accounting. Live ARM64 acceptance is required before any untrusted execution: verify exact observed config; actual non-root UID/capability/seccomp and namespace restrictions; network denial; memory/CPU/PID/tmpfs enforcement; crash/daemon restart recovery; name collisions; and retirement with no remaining owned resources. Do not expose a production endpoint until these and execution containment tests pass.

References: [Docker rootless resource-limit requirements](https://docs.docker.com/engine/security/rootless/tips/#limiting-resources), [Docker Engine v1.44 API](https://docs.docker.com/reference/api/engine/version/v1.44/).
