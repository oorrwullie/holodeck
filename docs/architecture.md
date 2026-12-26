# Architecture

Holodeck manages isolated resources; it does not supervise development methodology, implement CI, publish source to GitHub, or make autonomous task decisions. First target is a secure execution capability; reusable development workspaces are separately opted in.

## Boundaries

- Canonical gRPC contract, with CLI/MCP clients to follow. Caller identity is bound to a verified client TLS certificate and an administrator grant, not a request field.
- The policy compiles server-owned profile definitions and maps named capabilities to exactly one profile. Configuration is immutable for the lifetime of a server instance. Profile IDs are versioned; the durable lifecycle implementation rejects incompatible redefinitions across restarts.
- Grants authorize individual actions. Resource operations resolve authoritative ownership and apply both principal and action checks. Idempotency keys are scoped by authenticated principal and operation, and mismatches must fail.
- Runtime adapters own side effects. They must enforce the complete fixed isolation policy (no default external networking, host sockets, host mounts, privilege escalation, unbounded resources or credentials). Labels are identity hints, not authorization or proof of configuration.
- Persist intent before external operations. Distinguish confirmed absence from unavailable/uncertain state; reconcile on startup; quarantine rather than overwrite or delete unrelated resources.
- Independent validation and publication never inherit the development environment's credentials, cache or Git config.

## Foundation acceptance

- Public protobuf service, generated Go bindings, reproducible generator versions.
- Server requires verified client certificates and an explicitly granted fingerprint.
- Policy validation rejects bad references, ambiguous duplicates and unbounded limits; caller cannot customize profiles.
- Discovery presents only granted actions and advertises whether execution is explicitly enabled.
- Runtime methods fail closed at the service boundary unless lifecycle is enabled; execution additionally requires explicit opt-in.
- Tests cover policy, ownership, runtime observation checks and real TLS gRPC calls.

## Lifecycle acceptance

See [lifecycle](lifecycle.md). The runtime interface permits additional adapters without exposing runtime details to consumers. Docker is the first adapter, not a commitment to a single runtime.

## Pending acceptance before execution

See [execution](execution.md) for one-shot sandbox execution, tickets and verified cleanup. Actual host isolation, resource enforcement, execution and cancellation acceptance, reusable workspace host acceptance, consumer integration, and deployment acceptance remain gates. See [workspace semantics](workspaces.md). Mock protocol coverage does not establish real containment.
