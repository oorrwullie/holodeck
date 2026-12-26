# Holodeck

A secure, self-hosted sandbox service for reproducible agent execution and persistent development workspaces.

**Status: foundation only.** Authenticated capability discovery is implemented. Provisioning, command execution and runtime cleanup are deliberately disabled until backend and isolation acceptance work is complete. Do not deploy for untrusted workloads yet.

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

## Foundation server

An administrator must provide a server TLS certificate/private key, trusted client CA, and policy containing authorized client certificate fingerprints. The server defaults to loopback, requires TLS 1.3 mutual authentication and only exposes discovery; no execution is possible.

```sh
go run ./cmd/holodeckd -policy config.local.json -tls-cert server.crt -tls-key server.key -client-ca client-ca.crt
```

The example policy uses placeholder image and client certificate digests. It is not a deployable execution profile.
