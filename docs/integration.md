# Consumer integration and target-host acceptance

Holodeck is a separate execution authority, not a Smiddy tool registry or a Foreman. The service owns sandbox lifecycle, isolation, execution tickets and cleanup. Consumers never receive the Docker socket or choose runtime parameters.

## Smiddy consumer contract

Use the public Go package `github.com/oorrwullie/holodeck/client` and generated v1 API. Pin a reviewed Holodeck release/commit in Smiddy. The authenticated connection uses its dedicated client certificate, a trusted server CA and mandatory verified TLS. No insecure fallback.

1. Durably persist Smiddy's own request/job identity, capability selected by trusted policy, reviewed argv and bounded input before dispatch. Do not use a new ID on a retry.
2. Call Submit. It verifies advertised enablement and the two grants before provisioning, then derives distinct stable provision and execution keys from the consumer JobID, so either lost response can be recovered by retrying the identical request. It returns the sandbox identity when available, and the operation ticket after acceptance. No arbitrary extra Docker permissions are required.
3. Persist the ticket ID in Smiddy's existing PostgreSQL/River operation record. Poll with Wait or GetOperation. CancelOperation requires its own owner-scoped grant. A local poll deadline does **not** cancel accepted work.
4. Translate only SUCCEEDED with exit code zero and nontruncated, valid expected structured output to a usable result. FAILED is a workload failure, TIMED_OUT and CANCELLED represent confirmed cleanup, UNCERTAIN is not evidence of a pass. Do not blindly retry uncertain execution under a new job ID. Validate output schemas independently.
5. A one-shot sandbox is retired automatically. The consumer can inspect the returned state if granted. Provision-only failures may require an explicit authorized retirement; never retire on an ambiguous Execute response until reconciled by the original key.

```go
c, err := client.Dial(client.TLSConfig{
    Address: trustedAddress, Certificate: smiddyCertificate, Roots: trustedCA,
})
// Handle err and defer c.Close().
sandbox, ticket, err := c.Submit(ctx, client.Request{
    JobID: durableJobID, Capability: trustedCapability,
    Argv: reviewedArgv, Stdin: validatedJSON,
})
// Persist ticket ID; on ambiguous errors retry the identical request.
result, err := c.Wait(ctx, ticket.Id)
// Check error, result state, exit code and truncation before decoding stdout.
```

The first contract supports binary stdin up to 512 KiB, finite noninteractive input, absolute bounds on argv and aggregate output. It does not expose credentials, a network, host paths, or user-chosen execution profiles. A reviewed image must provide the deterministic tool executable. See [offline checkpoint validation](checkpoint-validation.md) for the bounded exact Git source path. Smiddy's dependency staging and dynamic Wasm ABI remain separate work; this SDK does not make either capability automatically safe or implemented. No Smiddy repository files are changed by Holodeck's milestone.

## Dedicated test-host staging (no production deployment)

Administrator-owned rootless Linux Docker with cgroup v2/systemd and delegated CPU/memory/PID limits is required. Docker must support API v1.44. A disposable test account and dedicated runtime namespace are mandatory. Do not share its Docker socket with other services or agents. See [lifecycle](lifecycle.md) and [execution](execution.md).

Build native binaries on a trusted Go development machine (set GOARCH=arm64 for the Pi):

```sh
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/holodeckd ./cmd/holodeckd
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/holodeck ./cmd/holodeck
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/holodeck-probe ./cmd/holodeck-probe
```

Transfer the reviewed binaries, Dockerfile, acceptance policy template, service and runner to the isolated test host by your normal trusted mechanism. As the dedicated host account, build the scratch acceptance image without a network or base-image pull:

```sh
docker --host "unix://${XDG_RUNTIME_DIR}/docker.sock" build --network none --pull=false \
  -f deploy/Dockerfile.probe -t holodeck-probe:acceptance dist
docker --host "unix://${XDG_RUNTIME_DIR}/docker.sock" image inspect --format '{{.Id}}' holodeck-probe:acceptance
```

In a private copy of `deploy/policy.acceptance.example.json`, replace the placeholder image ID with that exact local image ID, and the certificate digest with the SHA-256 fingerprint of the dedicated acceptance client's DER leaf certificate (not the CA). Use your trusted CA and server certificate with the correct DNS/IP SAN. Keep the server keys, client keys, and policy private. Do not include private key material in any image or repository.

The example user unit is loopback-only with execution disabled. Review it before installing. Create private directories (0700) for the config and ledger:

```sh
install -d -m 0700 ~/.config/holodeck ~/.local/state/holodeck ~/.local/bin ~/.config/systemd/user
install -m 0755 dist/holodeckd dist/holodeck ~/.local/bin/
install -m 0644 deploy/holodeck.service ~/.config/systemd/user/
# Put reviewed policy.json, server.crt, server.key and client-ca.crt in ~/.config/holodeck (0600 keys).
systemctl --user daemon-reload
systemctl --user start holodeck
```

Confirm lifecycle/discovery via the CLI using a dedicated client certificate. For controlled acceptance only, use a user-service drop-in setting `Environment=HOLODECK_EXECUTION=-enable-execution` and restart. Keep approved test policy and loopback binding; never expose the service to arbitrary remote clients. Enable lingering/automatic startup only after owner approval and verification.

## Automated probe

The scratch image contains the static test fixture only, including its idle process. Run the acceptance program on the test host (Python 3 and CLI required):

```sh
python3 deploy/acceptance.py --client ~/.local/bin/holodeck \
  --ca /path/to/server-ca.crt --cert /path/to/acceptance.crt --key /path/to/acceptance.key
```

The runner checks UID/GID, no-new-privileges, seccomp, effective capabilities, loopback-only network interfaces, readonly root, writable workspace, absent common Docker socket paths, actual cgroup CPU/memory/swap/PID values, binary stdin digest, output bound, failed exit code, cancel, timeout, exact terminal retry and reported retirement. It prints operation and sandbox IDs. Use a new prefix only for an intentionally new acceptance run, not to resolve an uncertain previous run.

The optional flags override **expected values** to match a reviewed acceptance profile; they never alter server-owned isolation. These are fixture observations, not proof against malicious code.

## Independent host acceptance (required before Smiddy deployment)

- For each printed sandbox ID, independently confirm no container remains using the dedicated Docker daemon's filter `label=io.holodeck.sandbox=ID`. Check logs/ledger for quarantined records; never delete foreign containers or reset the ledger to hide faults.
- On a separate authorized test image, check actual workspace/tmpfs pressure, memory/CPU/PID enforcement, inability to reach a controlled network test endpoint or host sentinel files, process descendants after cancellation and timeout, and early PID 1 exit.
- Exercise restart during provisioning, active execution and retirement; simulate Docker unavailability and verify terminal uncertainty/quarantine rather than reporting success or replaying work.
- Test different authorized principals and an untrusted certificate using real endpoints. Verify Smiddy uses its own dedicated certificate and only intended capability/action grants.
- For remote Smiddy, choose the private host interface and correct certificate SAN, restrict the network firewall to the intended consumer, and validate connectivity before any production change. Do not publish the Docker socket, state directory or unauthenticated endpoint.
- Record actual hardware, kernel, Docker version, effective profile and test outcomes. Obtain explicit approval before production installation, enabling execution for real workloads or modifying Terry.

The local development environment cannot certify these live-host properties. Passing fixture tests and cross-compiling binaries is evidence of implementation readiness, not deployment acceptance.
