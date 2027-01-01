# Ubiquitous Holosuites

Project registration is a trusted operation; routine workspace use is not
an operator task. This design extends project-development.md without
weakening the existing execution or source verification boundaries.

## Registration

Register a stable project identity with authorized repository, reviewed
toolchain, sealed dependency digest, immutable image IDs, capability
grants and validation profile. Keep credentials outside the sandbox.
Reuse identical reviewed dependency artifacts where possible. Refresh
only changed dependency inputs; never redefine deployed profiles in place.
No caller-selected image, host path, network policy or resource ceiling.

## Routine use

An authorized consumer selects a registered project and exact source
commit/tree. A trusted source preparation channel supplies the verified
checkpoint without exposing repository credentials. Provision using
stable session identity, restore exact source, initialize the approved
local version-control workflow, execute and poll durable tickets.
Export verified changes and independently validate the exact checkpoint.
Retire explicitly; reconcile uncertainty before repeating mutations.
Publication remains outside the sandbox.

A registration is not a permanent workspace. Capacity exhaustion must
remain bounded; the consumer can defer or retry after reconciliation.
Do not introduce an unbounded queue or bypass admission limits.

## Operation Engage acceptance

- Smiddy: exact source, sealed Go dependencies, ordinary and PostgreSQL
  validation, checkpoint export and trusted PR publication.
- Routy: exact source, sealed Go dependencies, ordinary validation,
  isolated loopback multi-process TLS/HTTP2/TCP regression tests.
- Both: new workspace without operator terminal assistance after
  registration, recovery by stable identity, independent validation,
  explicit retirement and runtime absence.
- Woodpecker: independently observe CI, diagnose failures and perform
  approved repository-scoped pipeline controls.

## Open implementation gates

The current project.py preparation and open workflows are trusted
operator/consumer commands, not an autonomous project catalog.
Design a bounded source preparation interface before granting access.
Do not allow arbitrary Git URLs, shell commands or dependency downloads
through that interface. Review transfer limits (8 MiB upload and
512 KiB simple checkpoint validation) against real project snapshots.
Verify shallow Jujutsu restoration and export before making it standard.
Reconcile actual Reg resource ceilings with project profiles.
No new deployment, credentials or network exposure is authorized by
this document.
