# Holodeck

A secure, self-hosted sandbox service for reproducible agent execution and persistent development workspaces.

**Status: workbench implementation.** Authenticated discovery, opt-in sandbox lifecycle, disposable non-interactive execution tickets and reusable development workspaces are implemented. Execution remains disabled by default. The Docker adapter has protocol-fixture coverage, not live-host acceptance. Do not deploy for untrusted workloads yet.

## Orientation

Agents and operators must read the [Holodeck Protocols](docs/protocols.md) before using the service. See [agent orientation](AGENTS.md).

## Development

Go 1.26 or later.

```sh
go test ./...
go test -race ./...
go vet ./...
```

The canonical API is in [api/holodeck/v1](api/holodeck/v1/holodeck.proto). Generated Go bindings are checked in. To regenerate, use protoc 37.1 and the pinned plugins:

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
make generate
```

See [architecture](docs/architecture.md) and [example policy](docs/policy.example.json).

## Server

An administrator must provide a server TLS certificate/private key, trusted client CA, and policy containing authorized client certificate fingerprints. The server defaults to loopback, requires TLS 1.3 mutual authentication and exposes discovery by default; execution requires explicit opt-in.

```sh
go run ./cmd/holodeckd -policy config.local.json -tls-cert server.crt -tls-key server.key -client-ca client-ca.crt
```

The example policy uses placeholder image and client certificate digests. It is not a deployable execution profile. See [lifecycle setup and constraints](docs/lifecycle.md) for opt-in provisioning on a dedicated test host. See [execution contract](docs/execution.md), [consumer integration and host acceptance](docs/integration.md), and [offline checkpoint validation](docs/checkpoint-validation.md), and [reusable development workspaces](docs/workspaces.md).

Workspaces support [bounded file transfer and exact checkpoint export](docs/workspace-transfer.md) via the image-local helper.

Go workspaces and disposable validation use [sealed offline dependency artifacts](docs/dependencies.md) prepared from a reviewed local proxy.

Agents can use the [MCP bridge](docs/mcp.md) over stdio or explicitly configured private mTLS HTTP. A separate
[owner-private ChatGPT Site adapter](docs/chatgpt-site.md) supports signed HTTPS
tool calls; it is not published or enabled by default.

For database-backed development use the separate [PostgreSQL workspace profile](docs/postgres-workspaces.md) and opt-in [independent PostgreSQL checkpoint validator](docs/checkpoint-validation.md#explicit-independent-postgresql-profile).

See [operational hardening](docs/operations.md) for aggregate host budgets, inventory checks, leases and offline maintenance.

### Release and host acceptance

See [verified release assembly and dedicated-host acceptance](docs/release-acceptance.md)
for the ARM64/AMD64 package, deterministic synthetic fixture, combined policy
and staged CLI-to-MCP acceptance suite. A passing automated report is not a
production deployment or substitute for independent host acceptance.

For real Go projects, see [checkpoint-only onboarding and project acceptance](docs/project-development.md). This uses exact shallow source restoration, pinned [Jujutsu workspaces](docs/jujutsu-workspaces.md), private sealed dependencies and fixed project-sized workspace profiles.
