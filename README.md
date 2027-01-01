# Holodeck

![Holodeck — amber grid in standby mode](docs/assets/holodeck-banner.svg)

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

**A place for agents to build, experiment, and prove their work.**

Holodeck is self-hosted infrastructure for AI agent development and execution. It gives agents isolated sandboxes and reusable development workspaces, while keeping control of your infrastructure in your hands.

## Why Holodeck?

An agent needs somewhere to work. Giving it unrestricted access to your development machine, credentials or container daemon is not a good default. Holodeck separates the environment where work happens from the authority to decide what that work may do.

## The Holodeck Protocols

Three foundational protocols establish the ground rules:

1. **Safety protocols remain active.** Occupants cannot disable or weaken isolation, bypass limits, or alter their own grants. Stop and report an incompatible workload.
2. **Authority stays outside.** Administrators select immutable profiles and grant individual actions. Never introduce host sockets, credentials, unauthorized mounts, external networking or privilege escalation.
3. **Bound every execution.** Respect CPU, memory, PID, disk, network, time, output and aggregate concurrency ceilings. Use native isolated services where practical; container-capable workloads require a separately reviewed isolated runtime, not untrusted Compose against the host daemon.

Read all eight [Holodeck Protocols](docs/protocols.md) before operating or developing with Holodeck. Agents should also read [AGENTS.md](AGENTS.md).

## What can it do?

- Reuse development workspaces without conflating them with disposable execution sandboxes.
- Discover authorized capabilities and request bounded execution through authenticated interfaces.
- Transfer files and export exact source checkpoints.
- Validate checkpoints independently using sealed offline dependencies.
- Support Go development and dedicated PostgreSQL workspace profiles.
- Integrate with consumers through gRPC and MCP.

## How it works

```mermaid
flowchart TD
    A[Agent or trusted consumer] --> B[Authenticated gRPC / MCP interfaces]
    O[Administrator] --> P[Policy and immutable profiles]
    P --> B
    B --> W[Reusable development workspace]
    B --> S[Disposable execution sandbox]
    W --> C[Exported checkpoint]
    C --> V[Independent validation]
    V --> T[Trusted external consumer]
```

A typical workflow is to discover authorized capabilities, develop in a workspace, export a checkpoint, validate it independently and publish through a trusted external consumer. Publication authority remains outside the sandbox.

## Engineering by design

Holodeck is as much about what an agent **should not** control as what it can accomplish. Its design choices are worth exploring:

- **Why not just use CI?** Development is an ongoing activity; validation is a separate responsibility. [Explore the distinction](docs/engineering-rationale.md#why-a-dedicated-environment).
- **Why keep a workspace but throw away a sandbox?** Continuity and disposability solve different problems. [Explore resource lifecycles](docs/engineering-rationale.md#why-two-resource-lifecycles).
- **Why Jujutsu instead of interactive Git?** Local revision and recovery need not grant remote publication authority. [Explore the development workflow](docs/engineering-rationale.md#why-jujutsu-rather-than-interactive-git).
- **Who decides what an agent can do?** The occupant never controls the safety protocols. [Explore the trust boundary](docs/engineering-rationale.md#why-keep-authority-outside).
- **Can an agent prove its own work?** Independent validation needs independent inputs and authority. [Explore reproducible verification](docs/engineering-rationale.md#why-validate-outside-the-development-workspace).

Read the full [engineering rationale](docs/engineering-rationale.md) for the design choices, trade-offs and remaining acceptance gates.

## Getting started

Holodeck is written in Go. Start with the [installation and development guide](docs/getting-started.md), then explore the [project onboarding workflow](docs/project-development.md).

| Explore | Documentation |
| --- | --- |
| Design and trust boundaries | [Architecture](docs/architecture.md) |
| Workspace behavior | [Workspaces](docs/workspaces.md) |
| Agent integration | [MCP](docs/mcp.md) |
| Execution | [Execution contract](docs/execution.md) |
| Independent verification | [Checkpoint validation](docs/checkpoint-validation.md) |
| Operations | [Operational hardening](docs/operations.md) |
| Release verification | [Release and host acceptance](docs/release-acceptance.md) |

## Project status

**Operational — January 1, 2027.** Holodeck has completed live ARM64 commissioning on a Raspberry Pi 5. Authenticated ChatGPT MCP access through an owner-private unified gateway supports capability discovery, isolated execution, session recovery, persistence, checkpoint transfer and retirement. Self-hosted Woodpecker CI is operational.

Jujutsu 0.48.0 is the required development workflow and is now active in the commissioned Go (`go-workspace-v4`) and PostgreSQL (`go-postgres17-workspace-v3`) profiles. Both exact ARM64 images passed authenticated synthetic development acceptance, including source restoration, undo, Go tests, vet, Git bundle export, checkpoint capture and retirement. The PostgreSQL profile also passed PostgreSQL 17.12 startup, SQL execution and shutdown.

A separate `go-offline-v2` validator verified the exact Go checkpoint, trusted dependency manifest and toolchain, passing formatting, vet, tests and ARM64 build. See the [commissioning evidence](https://github.com/oorrwullie/holodeck/pull/24#issuecomment-8282776952).

Execution remains opt-in; unrestricted untrusted workloads are not approved. Independent PostgreSQL-specific validation and further transport hardening remain future work.

## Contributing

Interested in safer agent execution, reproducible development or infrastructure engineering? Contributions, thoughtful questions and real-world feedback are welcome. Start with [the contribution guide](CONTRIBUTING.md) and [open issues](https://github.com/oorrwullie/holodeck/issues).

## License

Holodeck is licensed under the [Apache License 2.0](LICENSE).
