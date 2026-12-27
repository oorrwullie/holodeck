# Engineering rationale

Holodeck starts with a question: where can an agent do useful development work without inheriting authority over the infrastructure around it?

This guide explains the rationale visible in the current architecture and protocols. It is not a complete chronological record of the original design discussions.

## Why a dedicated environment?

Conventional CI validates a submitted change. Agent development also needs an environment in which work can be explored, revised and checkpointed before publication. Holodeck supplies isolated resources, not a CI engine, autonomous coordinator or source publication service. Those responsibilities remain with external consumers.

## Why two resource lifecycles?

Development benefits from continuity; execution benefits from disposability. Reusable workspaces preserve authorized source state, while one-shot sandboxes have bounded execution and cleanup. Durable checkpoints must survive independently of disposable resources. Uncertain resources are reconciled or quarantined rather than blindly replayed.

See [workspaces](workspaces.md) and [execution](execution.md).

## Why Jujutsu rather than interactive Git?

Agent development involves frequent revisions, recovery and changes to incomplete work. Jujutsu's working-copy snapshots, operation history and conflict representation are useful for that style of work. Git remains the external interchange and publication mechanism. Local change management does not imply remote credentials or publication authority.

The prior disposable experiment used jj 0.48.0. Production image integration, initialization, export compatibility and acceptance remain pending. Operation recovery does not replace durable checkpoints or independent validation.

See the [protocols and transition notes](protocols.md#transition).

## Why keep authority outside?

Caller-controlled profiles, host sockets, credentials and arbitrary mounts would undermine the isolation boundary. Administrators define immutable profiles and individual grants; authenticated identities and authoritative ownership govern resource access. Discovery exposes granted capabilities rather than arbitrary infrastructure controls.

See [architecture](architecture.md) and [lifecycle](lifecycle.md).

## Why validate outside the development workspace?

A development environment is not independent evidence of its own correctness. Exact source checkpoints and reviewed sealed dependencies enable separate validation without inheriting development credentials, caches or Git configuration. This reduces hidden inputs but does not by itself prove production containment.

See [checkpoint validation](checkpoint-validation.md) and [dependencies](dependencies.md).

## Why gRPC and MCP?

A canonical typed service contract separates consumers from runtime adapters. MCP makes authorized capabilities accessible to compatible agents without making MCP the source of authority. Docker is the first runtime adapter, not a commitment to one runtime forever.

See [architecture](architecture.md) and [MCP](mcp.md).

## Why behavior before tests?

Useful consumer behavior defines the increment. Tests and actual use establish confidence; passing fixtures alone do not establish usability or live-host isolation. Security and deployment acceptance remain independent gates.

See [product behavior](protocols.md#product-behavior-drives-development) and [release acceptance](release-acceptance.md).
