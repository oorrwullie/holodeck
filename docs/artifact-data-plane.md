# Artifact data plane

Status: agreed architectural direction; implementation and physical acceptance pending.

MCP is the control plane. Bulk bytes must not traverse the model context.
Keep existing bounded interactive file operations. Add artifact references
to trusted source preparation, workspace restore, checkpoint capture,
independent validation and trusted publication.

## Identity and authority

An artifact has immutable SHA-256 digest, byte length, format/version and
provenance. A digest is not an authorization credential. Resolve references
under the authenticated principal's explicit grants. Separate project source,
dependency, checkpoint and evidence permissions. Never accept arbitrary
URLs, host paths or credentials from workspace callers.

## Storage and transfer

Stream into a private bounded staging file; reserve quota before accepting
bytes. Verify exact length and digest before atomic publication. Reject
partial, oversized or malformed artifacts. Use durable metadata and
reconcile interrupted staging/publication on restart. Deduplicate immutable
bytes only within an approved trust boundary. Do not expose existence of
unauthorized artifacts through deduplication responses.

Keep bulk data outside sandbox memory and model messages. Transfer through
the trusted supervisor using bounded streaming; no host filesystem mounts,
network access or artifact-store credentials inside sandboxes. Verify archive
paths, expansion bounds, file types and exact source identities at restore.
Artifact retention and garbage collection must respect active references,
in-flight operations and explicit ownership; never delete unknown resources.

## Proposed interfaces

- PrepareSource(project, exact commit, expected tree, stable job ID)
- RestoreSource(session, artifact reference, stable step ID)
- CaptureCheckpoint(session, stable step ID) -> artifact reference
- ValidateCheckpoint(artifact reference, expected commit/tree/toolchain/
  dependency digest, fixed profile, stable job ID)
- RetrieveEvidence(ticket) -> verified report and artifact references

These are semantic contracts, not finalized RPC names. Trusted publication
consumes a verified checkpoint or incremental bundle outside the sandbox.
No automatic GitHub publication or arbitrary repository access.

## Capacity

2 GiB per bulk artifact and 4–16 GiB writable project profiles are initial
design targets, not deployed defaults. Measure Reg's disk, memory and
concurrency overhead. Bound aggregate storage, staging, open streams,
transfer duration and archive expansion independently. Existing 8 MiB upload
and 512 KiB inline validation limits remain until the reference path passes
acceptance. Do not increase tmpfs to disk-sized limits.

## Acceptance

Prove transfer of artifacts above both existing inline limits with bounded
memory; corruption, truncation, unauthorized reference, quota exhaustion,
concurrent deduplication, crash recovery, interrupted restore and retention
races. Verify no model-visible bulk transfer and no sandbox host access.
Run real Smiddy and Routy lifecycle acceptance, including exact independent
validation and trusted publication. Preserve existing small-file behavior.
