# Operator authorization S1

S1 is opt-in and synthetic only. The supervisor has two distinct authority
surfaces: existing mTLS gRPC/MCP for the exact configured agent principal,
and a dedicated HTTPS browser listener for one independently enrolled operator.
The only operation is `synthetic-cupcake` with a lowercase slug detail of 1–64
characters. Its entire effect is a terminal synthetic intent in the existing
bbolt ledger; it does not reach Docker, policy, host commands or dependencies.

## Commissioning (administrator only)

Do not enable S1 in production before explicit acceptance. A separately
commissioned test supervisor must use its own private ledger, runtime namespace,
dedicated rootless Docker endpoint and policy, and separate agent credentials.
Never share the production runtime namespace or ledger. Supply these flags in
addition to the normal supervisor flags:

- `-operator-listen`: dedicated HTTPS TCP address, reachable only as intended.
- `-operator-origin`: exact browser HTTPS origin (no path or trailing slash).
- `-operator-tls-cert`, `-operator-tls-key`: matching server certificate and key,
  trusted by the operator device. TLS 1.3; no plaintext forwarding or reliance on
  forwarded headers. No client certificate is needed on this listener.
- `-operator-agent`: existing static mTLS policy principal.
- `-operator-enrollment-sha256`: SHA-256 of 32 random bytes, hex encoded.

The trusted administrator independently generates the 32 random bytes, supplies
the digest to the supervisor, and delivers the **hex of the original bytes**
only to Kevin through an independent channel. Never generate or reveal the
secret in an agent conversation, tools, logs, agent workspace or service
credentials. Do not use a password or short PIN. The deployment administrator
and host/ledger owner are inherently trusted; they must not be controlled by the
requesting agent. Open `/enroll` at the configured origin in Safari on iPhone,
enter the secret and enroll a passkey with user verification. The secret is sent
only in the HTTPS POST body. Once the credential is durably enrolled the
bootstrap path cannot re-enroll, even with the original secret. Recovery or
rotation is deliberately out of scope; do not delete the production ledger.

Verify `operator_authorization_ready` with the agent's existing MCP
`holodeck_capabilities`. Request `holodeck_request_authorization` with operation,
detail and a stable idempotency key. Open the resulting approval URL on iPhone;
review the exact principal, operation, detail and request ID, then authorize or
deny using the passkey. Return to the conversation and call
`holodeck_consume_authorization` with the exact request, operation, detail and
a distinct stable execution idempotency key. Never change a key after an
ambiguous result. The same exact successful retry returns the original receipt;
another execution key cannot consume the request again.

## Guarantees and limitations

- No approval/enrollment RPC or MCP tool. Browser requests require HTTPS and
  exact origin; WebAuthn signature, RP ID, origin, challenge and user verification
  are independently checked by the maintained go-webauthn library. A client
  boolean, agent mTLS credential, request identifier or URL grants no authority.
- Every two-minute one-use ceremony is bound server-side to the immutable
  request and decision; restart discards ceremonies. User verification is
  required for each approval/denial; a platform passcode can satisfy UV.
  A synced passkey may be used by another authorized device: no claim of
  biometric modality, device attestation or proof of Kevin's physical identity.
- Request lifetime is ten minutes; committed receipts can be recovered after
  expiry but cannot be recreated. Decision + credential update and consumption
  + synthetic intent + execution key index are atomic transactions.
- Bounded: one operator, one configured agent, 4096 lifetime request records
  (including tombstones; full ledger refuses new requests), 32 in-flight
  ceremonies, 8 concurrent HTTP handlers, 32 TCP connections, 64 KiB body,
  8 KiB headers and finite HTTP deadlines. No unbounded logs or automatic
  eviction of replay evidence. A reachable malicious client can exhaust
  capacity temporarily; agent can exhaust its synthetic record budget.
- The isolated supervisor requires a trustworthy clock, TLS/private host keys,
  ledger and admin configuration. Approval URL exposes only the synthetic
  operation metadata; not intended for secrets. No trust in proxy headers.
- Existing runtime profiles and sealed dependency requirements remain unchanged.
  This is not a permissions framework, an admin command interface or project
  onboarding. No production enablement or deployment is implied.
