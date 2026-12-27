# Private ChatGPT / Sites agent access

Holodeck's canonical gRPC API, CLI, stdio MCP and private mTLS MCP
remain unchanged. This optional adapter supports the already-established
pattern of an owner-private ChatGPT Site making a server-side HTTPS
request to a self-hosted service. It has no Docker/socket/host access,
no public browser UI, no direct GitHub credentials, and no separate
sandbox state. The Site is a consumer, not a supervisor.

```text
ChatGPT agent -> owner-private Sites MCP -> signed HTTPS tool relay
    -> same Holodeck MCP SDK handlers -> dedicated mTLS gRPC principal
    -> Holodeck policy / ledger / sandbox
```

The source implements the boundary; it does not register or publish the
Site, install a plugin, open a firewall, change Routy, or start a service.
Use the native Sites publication workflow only with explicit operator
approval. Actual cloud-to-host connectivity remains unverified.

## 1. Build the server-side adapter

The canonical Go MCP SDK tool list is checked into
`integrations/chatgpt-site/tools.json`. No second handwritten schema
exists. Whenever tools change, regenerate the manifest:

```sh
go run ./cmd/holodeck-mcp -print-site-tools > integrations/chatgpt-site/tools.json
go test ./mcpbridge
node --test integrations/chatgpt-site/worker.test.mjs
node integrations/chatgpt-site/build.mjs /private/holodeck-adapter-stage
```

The last command writes a standalone Worker ES module at
`dist/server/index.js` in a new directory. It requires no package
installation or network access. It has only the stateless
`POST /mcp` route and supports the Sites MCP protocol 2026-07-28
(`server/discover`, `tools/list`, `tools/call`). Discovery and tool
listing are static metadata, usable during publication without a
consumer identity; no upstream calls occur. Calls require the exact
configured Site-scoped owner ID from the platform-authenticated
`oai-authenticated-user-id` header. Never trust this header on a
self-hosted or publicly bypassable Worker. If Sites cannot supply that
identity for tool calls, stop rather than weaken the check.

Integrate the adapter as the `holodeck_` namespace in the existing
**owner-private McDonald’s Cupcake Party Site and installed MCP plugin**.
Do not create a new Site or plugin. Retain its project ID, MCP capability,
audience, existing integrations, storage bindings and independent secrets.
Validate the combined deployable Worker and existing behavior. No agent
can choose the upstream endpoint or credentials.

## 2. Prepare an isolated test principal and server

Start with the [host acceptance](release-acceptance.md) procedure. On
the dedicated test host, issue a separate client certificate and grant
the new principal only the approved **synthetic** capabilities/actions.
Do not reuse Smiddy's, Foreman's, another Site's or the administrator's
identity. The daemon remains on its private mTLS endpoint; the Site
relay is a separate process using the new certificate.

Create a high-entropy independent 32-byte signing key in a private
operator-controlled directory. Generate it directly into a 0600 file,
not into a chat, shell argument, Git commit or workspace:

```sh
umask 077
# Use a new, nonexisting destination; do not overwrite a live credential.
( set -C; openssl rand -hex 32 > /private/holodeck-site-signing.key )
```

For controlled test-host use (not automatic deployment):

```sh
/private/holodeck-staged/bin/holodeck-mcp \
  -address 127.0.0.1:9443 \
  -cert /private/site-principal.crt -key /private/site-principal.key \
  -ca /private/holodeck-ca.crt \
  -site-listen 127.0.0.1:9445 \
  -site-cert /private/relay-server.crt -site-key /private/relay-server.key \
  -site-signing-key /private/holodeck-site-signing.key
```

The separate signed relay mode accepts exactly
`POST /v1/tools/call` over TLS 1.3. It cannot be combined with
`-http-listen`, and does not modify the private mTLS MCP mode. Its
server certificate is separate from the upstream client key. Never
provide private keys or the signing secret in a tool argument, request
body, environment visible to sandboxes, Site source, or logs.

Before remote use, explicitly review the ingress design. The external
URL must be HTTPS with normal certificate validation; if using a reverse
proxy it must preserve the exact signed body/headers and re-encrypt
and authenticate the TLS connection to the relay (or use TLS
passthrough). Do not trust proxy identity headers, expose the gRPC
daemon or Docker socket, downgrade the relay to HTTP, or share the
relay with other consumers. Confirm Routy can support the intended
boundary before using it; this PR neither assumes nor implements
that configuration. For the temporary Gary-to-Reg deployment, use the prepared [restricted SSH and scoped Routy trust commissioning path](../deploy/site-ingress/README.md). Apply ingress rate/connection limits. The service
has bounded request processing but is not a DDoS protection service.
Keep test-only capability grants until independent host and consumer
acceptance is complete.

## 3. Configure the private Site

Set these operator-owned server-side values through native Sites runtime
configuration. Never embed any value in a browser bundle or pass it from
the model:

| Runtime key | Value |
|---|---|
| `HOLODECK_SITE_ENDPOINT` | Exact approved HTTPS URL ending in `/v1/tools/call`, without user info, query or fragment |
| `HOLODECK_SITE_SIGNING_KEY` | Same 64 lowercase hex characters as private relay key, configured as a secret |
| `HOLODECK_SITE_OWNER_ID` | Verified Site-scoped authenticated owner ID, not email or display name |

Obtain the owner ID through the authenticated shared Site's
`gateway_identity` tool. Do not infer or accept an owner ID supplied in tool arguments.
If identification/configuration is not possible, leave the relay
unreachable. With explicit approval publish the combined owner-private Site version,
retain its installed plugin, and begin with discovery only. Neither the Site nor the relay
accepts user-provided endpoints, credentials, profile parameters,
or arbitrary non-Holodeck tool names.

## Protocol and security boundary

The Worker signs the exact UTF-8 JSON request body
`{"name":"holodeck_…","arguments":{…}}`, using:

- `X-Holodeck-Timestamp`: canonical UTC Unix seconds (±60 seconds).
- `X-Holodeck-Nonce`: 16 random bytes, lowercase hexadecimal.
- `X-Holodeck-Content-SHA256`: lowercase hex SHA-256 of the exact body.
- `X-Holodeck-Signature`: lowercase hex HMAC-SHA256 with the dedicated
  32-byte key over these LF-separated fields, no final LF:

```text
holodeck-site-v1
POST
/v1/tools/call
<timestamp>
<nonce>
<body SHA-256>
```

The relay authenticates the signed digest before assigning one of eight
bounded processing slots, then verifies the body against that digest.
It rejects reused nonces, expired/future timestamps, duplicate headers,
unknown paths, browser origins, unsigned requests and excessive bodies.
The JSON input is strict, and the exact registered MCP tool schema still
applies. The canonical gRPC server authorizes every call under the
dedicated certificate, including resource ownership.

The 4,096-entry nonce window fails closed when full; it is in-memory
and is not coordination across replicas or restarts. Run a single relay
process; maintain synchronized clocks. TLS and private secret handling
are essential. A replay across a restart within the timestamp window is
not excluded by this cache, so durable Holodeck stable IDs remain the
mutation replay boundary. Never treat the nonce as a job ID. Generate a
new signed envelope with the identical original *tool arguments* after
reconciling an ambiguous response. No automatic retries or cancellation
occur at either adapter. A compromised Site/signing key has the
authority of its dedicated gRPC principal: stop the relay, revoke or
rotate that credential, and reconcile state. Rotation is an explicit
coordinated restart/update; no automation changes credentials.

## 4. Agent onboarding and acceptance

On first connection, use `holodeck_capabilities` and verify that only
the intended synthetic capabilities are granted and that execution
readiness matches the operator's intent. Use a stable session ID, keep
its sandbox ID and generation, then issue a simple synthetic command,
poll the returned ticket, write/read a small test file, and retire
the session. Follow the [normal MCP agent workflow](mcp.md#agent-workflow)
for Jujutsu development and checkpoint work. All output remains untrusted data.

Before granting real project access, independently verify the Site owner
identity check, unknown viewer rejection, unsigned/tampered/replayed
requests, TLS route, clock synchronization, permission isolation,
session recovery, output bounds and abandoned workspace cleanup. Record
the real request outcome and runtime absence. The local tests cover
the gateway with a real TLS HTTP connection and SDK fake authority,
Worker request handling, shared signature vectors, exact canonical
tool schema and offline standalone Worker build. They do not certify
Sites networking or live sandbox isolation.
