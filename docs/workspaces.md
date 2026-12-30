# Reusable development workspaces

Holodeck now supports one named session in one verified runtime incarnation. The consumer never selects resource settings. Use an administrator-owned capability whose profile has a positive `workspace_ttl_seconds` (at least the command limit, at most 86,400 seconds). Both `-enable-execution` and `-enable-workspaces` are required, and both default off. Fixed-command independent validation profiles cannot be reusable. The existing disposable client Submit refuses workspace capabilities.

A successful or definitively failed noninteractive command leaves its workspace available for the next command after the supervisor verifies the exact container, running incarnation and isolation. A single command ticket is active at a time; intentionally detached processes may remain inside the same isolated workspace and consume its shared limits. Cancel, timeout, ambiguous runtime outcome or recovery of an interrupted command destroys the entire exact owned sandbox, or quarantines it if absence cannot be established. No command is replayed on restart. An idle workspace can survive a supervisor restart if its runtime incarnation stays unchanged; a container restart never silently restores a workspace. A session is not durable disk storage: the bounded tmpfs is lost on container stop, host restart, expiry or retirement. Export important work before risky commands.

The supervisor records a fixed absolute expiry before provisioning, caps command deadlines at expiry and periodically retires expired sessions. Docker uses a finite PID 1 sleep for workspace profiles as a second lifetime bound while the supervisor is down (measured from container start). No caller extends expiry. A daemon outage may delay removal of stopped containers. The global bounds are the administrator’s aggregate capacity budget (at most eight nonretired sandboxes) and 4,096 intents; at most 1,024 accepted steps per workspace and 8,192 total execution tickets are retained. Capacity exhaustion fails closed, with no automatic deletion of ticket history. A future maintenance/archive policy must preserve idempotency; do not truncate the ledger to make room.

## Consumer workflow

Persist a stable session ID, capability and returned sandbox ID/generation/expiry. Open once and retry the same identity on an ambiguous response. Persist each unique step ID and exact argv/stdin before sending. Poll its ticket using Wait; an RPC deadline does not cancel the command. Inspect or explicitly retire the session using its owner-scoped grants. Never reuse a step ID with changed args or input, or use a new ID just to resolve ambiguity.

The SDK exposes OpenWorkspace and RunWorkspace; the latter also requires the inspect grant. Both are mTLS-authenticated. Old terminal tickets remain accessible after later steps or retirement. Existing v1 disposable ledgers remain readable via a compatibility fallback for old execution keys.

CLI (TLS flags omitted for brevity):

```sh
holodeck open-workspace project-session-001 go-workspace
holodeck -stdin run-workspace SANDBOX 1 import-step /bin/sh -c 'cat > /workspace/checkpoint.bundle' < checkpoint.bundle
holodeck run-workspace SANDBOX 1 clone-step /bin/sh -c 'git clone /workspace/checkpoint.bundle /workspace/project'
holodeck run-workspace SANDBOX 1 check-step /bin/sh -c 'cd /workspace/project && go test ./...'
holodeck wait TICKET
holodeck retire SANDBOX 1 retire-session-001
```

Wait for each previous ticket to complete before submitting the next. Commands run inside the sandbox, not on the supervisor. Input remains 512 KiB; output remains profile-bounded (64 KiB absolute). See [workspace file transfer and checkpoint export](workspace-transfer.md) for bounded chunked transfers and durable export. See [sealed Go dependencies](dependencies.md) for offline staging from reviewed file proxies. Credential isolation for external Git access and MCP remain separate workbench slices. Do not place production credentials in the runtime. Independent validation uses a separate disposable capability and the checkpoint evidence contract, not a result from this workspace.

## Acceptance

Build the reviewed scratch probe image as described in [integration](integration.md), then configure a private copy of `deploy/policy.workspace.example.json` with the actual image ID and certificate fingerprint. Set both opt-ins **only on the dedicated acceptance host**. Run `python3 deploy/workspace_acceptance.py --ca ... --cert ... --key ...`. It checks repeated commands, exact bytes, definitive failure retention, stable provisioning and historical command keys, explicit retirement and destructive cancellation. Independently check exact container absence, host isolation, expiry with the supervisor running and stopped, supervisor restart while idle and active, and host/container restart. Test the actual development image separately. `deploy/Dockerfile.go-workspace` is an offline-build template over an administrator-preloaded Go image containing Git, shell and finite sleep; no external registry pulls are required by Holodeck. It includes the pinned Jujutsu executable and license prepared using the [Jujutsu runbook](jujutsu.md). It copies an administrator-reviewed sealed dependency artifact and defaults to its file-only proxy and bounded in-workspace caches. Review native image and authenticated host acceptance evidence before adopting a new profile.

No live-host acceptance is claimed by protocol fixtures. A container is not a VM; background work and all files in one workspace share a trust domain.
