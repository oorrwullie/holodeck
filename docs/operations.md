# Operational hardening

Holodeck remains a dedicated, single-supervisor, single-ledger service.
Agents cannot choose their runtime settings, invoke administrative actions,
or acquire a Docker socket. This slice adds capacity reservations, inventory
fencing, abandonment cleanup and content-free operator diagnostics.

## Host capacity

Set an explicit `capacity` object in the administrator-owned policy before
enabling lifecycle. The committed examples have different budgets matching
their intended workloads; review one against the actual dedicated host.
For example, the two-instance PostgreSQL acceptance profile reserves:

```json
{
  "capacity": {
    "max_active": 2,
    "cpu_millicores": 4000,
    "memory_bytes": 3221225472,
    "disk_bytes": 1610612736,
    "pids": 384
  }
}
```

These are aggregate reservations of the **full** immutable profile limits,
not measured current consumption. Provisioning, ready, executing, retiring
and quarantined records all reserve resources, including uncertain creates.
Only verified retirement releases them. Admission and durable intent
publication are serialized by the supervisor. Existing stable retries do
not consume another slot. A smaller budget on restart fences new
provisioning until sufficient capacity is released; existing sessions
are not silently evicted or resized. Pending provisioning is not started
over the new budget.

The daemon rejects a profile larger than its aggregate budget and checks
the requested CPU and memory budget against Docker's reported host values
at startup, leaving at least 512 MiB or one eighth of reported memory,
whichever is greater. A host with inadequate headroom refuses startup;
the operator must select an approved smaller profile or larger host.
This check is not physical memory reservation, live memory pressure
monitoring or proof of delegated parent cgroup headroom. Account for
OS/runtime overhead, other services, image/dependency storage and actual
cgroup limits on the target host. Tmpfs consumes memory within the
sandbox memory limit; the writable-storage budget is a separate ceiling.
Never treat the sum of current RSS measurements as available admission
capacity. The maximum active count remains eight; tenant-specific quotas
and multi-host placement are not part of this single-host slice.

## Inventory and recovery

The dedicated rootless Docker namespace must contain only Holodeck-owned
containers. The supervisor enumerates **all** containers, including
stopped ones, before recovering intents, admitting new sandboxes or
accepting new command tickets. An unknown container, duplicate identity,
unexpected labels/name, retired record still present, mismatched backend
ID or unavailable inventory denies new work. Old operation polling and
verified cleanup are still permitted. Recovery refuses to start when
inventory is inconsistent. Inventory is a discrepancy check, not a
substitute for authoritative exact-container isolation inspection.
Never adopt containers based on labels alone. Never automatically
delete unknown containers.

An unused disposable sandbox now has a fixed five-minute lease from
intent creation. It cannot accept a command after expiry. A previously
accepted command keeps its original fixed execution deadline; the reaper
does not race active work. All new Docker containers use finite PID 1
sleep: workspace lifetime or disposable lease plus maximum command time
plus 60 seconds of cleanup grace. The runtime sleep stops a container
even if its supervisor is down; removal still requires verified cleanup.
Existing pre-hardening disposable containers used infinite sleep;
retire them before upgrading. A legacy unused ledger record without a
lease gets one during recovery, but isolation/configuration mismatches
still fail closed. Do not restore a stale ledger over running containers.

The reaper retries durable pending retirements, including transient
runtime-unavailable expiry and lost delete responses. Identity or
isolation mismatches still quarantine; uncertain command cleanup still
follows the existing UNCERTAIN ticket contract. No command is replayed
as a recovery action.

## Telemetry and offline maintenance

The daemon logs a bounded JSON status snapshot on startup and once per
minute: states/counts, ledger records and tickets against their ceilings,
reserved resources and aggregate budget, over-capacity and inventory
status. It includes no command, input, output, credential, owner or
idempotency key. Inventory OK means no unexpected listed containers;
it is not a per-resource health guarantee. The authenticated gRPC server
also limits transport streams, global active handler calls and handler
deadline (45 seconds); accepted command tickets remain independent of
the request lifetime. No public metrics/admin listener or extra client
grants are required.

Stop the supervisor before performing local operator maintenance.
The command opens the existing private ledger exclusively; it will
not perform startup recovery, open a listener or create a new ledger:

```sh
holodeckd -maintenance status -policy /private/policy.json \
  -docker-socket /run/user/1001/docker.sock -state /private/ledger.db
```

The report includes aggregate status and the quarantined sandbox/backend
IDs for investigation; it returns an error if the runtime inventory is
unavailable or inconsistent. Review the actual dedicated runtime with
the local operator's authorized Docker client. Do not delete resources
of unknown identity. If an exact, previously recorded immutable backend
ID has already been removed, explicitly reclaim its quarantine slot:

```sh
holodeckd -maintenance release-quarantine -sandbox EXACT_SANDBOX_ID \
  -policy /private/policy.json -docker-socket /run/user/1001/docker.sock \
  -state /private/ledger.db
```

This operation never deletes or starts a container. It checks exact ID
and name absence, independently checks runtime inventory for the original
identity, and only then changes the quarantined record to retired. It
preserves the original sandbox ID, all keys, historical tickets and
uncertain outcomes. It refuses ambiguous creates without a stable
backend ID; those still require separate operator investigation. It
cannot be invoked through gRPC or MCP and cannot run alongside another
process holding the same ledger. Do not delete or edit the ledger
manually to free capacity.

Record/ticket exhaustion is intentionally fail-closed (4,096 intents,
8,192 operations, 1,024 accepted commands per workspace); status reports
these totals for planning. There is no automatic history pruning,
archive rotation or multi-ledger migration yet. Preserve the ledger and
review the retention design before exhaustion.

## Acceptance boundary

Routine tests exercise reservations across principals, duplicate retries,
quarantine accounting and absent-only release, rejected inventory drift,
lease expiration and transient retirement recovery, host capacity checks,
RPC concurrency and deadline, and the exact rootless Docker request
configuration. These are real ledger/transport tests with runtime
fixtures, **not** a live physical-host benchmark or evidence of actual
kernel isolation. On the dedicated host, verify startup refuses incorrect
budget/foreign-container cases, systemd lifecycle, TTL cleanup even
during supervisor outage, actual resource enforcement and no lingering
containers. Do not perform these experiments against Terry's production
runtime.
