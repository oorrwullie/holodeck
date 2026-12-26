# Foundation architecture

Holodeck manages isolated resources; it does not supervise development methodology, implement CI, publish source to GitHub, or make autonomous task decisions. First target is a secure execution capability; persistent development workspaces follow.

## Boundaries

- Canonical gRPC contract, with CLI/MCP clients to follow. Caller identity is bound to a verified client TLS certificate and an administrator grant, not a request field.
- The policy compiles server-owned profile definitions and maps named capabilities to exactly one profile. Configuration is immutable for the lifetime of a server instance. Profile IDs are versioned; the durable lifecycle implementation must reject incompatible redefinitions across restarts (not yet implemented).
- Grants authorize individual actions. Future resource operations must resolve authoritative ownership and apply both principal and action checks. Idempotency keys are scoped by authenticated principal and operation, and mismatches must fail.
- Runtime adapters own side effects. They must enforce the complete fixed isolation policy (no default external networking, host sockets, host mounts, privilege escalation, unbounded resources or credentials). Labels are identity hints, not authorization or proof of configuration.
- Persist intent before external operations. Distinguish confirmed absence from unavailable/uncertain state; reconcile on startup; quarantine rather than overwrite or delete unrelated resources.
- Independent validation and publication never inherit the development environment's credentials, cache or Git config.

## Foundation acceptance

- Public protobuf service, generated Go bindings, reproducible generator versions.
- Server requires verified client certificates and an explicitly granted fingerprint.
- Policy validation rejects bad references, ambiguous duplicates and unbounded limits; caller cannot customize profiles.
- Discovery presents only granted actions and advertises execution not ready.
- Unimplemented runtime methods fail closed at the service boundary, even for authenticated consumers.
- Tests cover policy, ownership, runtime observation checks and real TLS gRPC calls.

## Pending acceptance before execution

The first backend is not selected by this commit. The example profile is illustrative. Real provisioning, persistence, execution, cancellation, containment, filesystem and network controls, independent resource enforcement, profile continuity across restart, recovery, and consumer integration are deployment gates. No runtime or host suitability is established by this foundation alone.
