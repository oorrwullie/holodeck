# Operation Engage: temporary Holodeck Site ingress

This is a staged, **operator-approved** commissioning path, not a deployment.
Run using the reviewed Holodeck checkout. Do not expose the supervisor, Docker
socket, relay port, or SSH forwarding listener to a LAN/public interface.

The transport is:

    Site (HTTPS, public certificate) -> Routy on Gary
       -> HTTPS to 127.0.0.1:9445 on Gary
       -> host-key-pinned SSH local forward
       -> 127.0.0.1:9445 on Reg (TLS 1.3, signed tool relay)
       -> supervisor over dedicated mTLS principal

Routy terminates public HTTPS, then verifies Reg's separate, self-signed
**leaf** certificate through the encrypted tunnel. The leaf has only the
127.0.0.1 IP SAN, is not a CA and is trusted only by Routy's service-specific
bundle, which retains the existing system trust bundle. No global trust store
changes, plaintext cross-host hop, private certificate key transfer, or
TLS verification override. The Site must still use HMAC-signed calls and
its authenticated owner identity. This is intentionally temporary; Sidekick
will replace the enrollment/tunnel mechanics.

## 1. Prepare verified release, policy and identity

Build and independently verify the native ARM64 Holodeck release and the
Jujutsu profiles using the project and release runbooks. On Reg use a separate
client certificate authorized by Holodeck for only the approved synthetic
capabilities initially. Its private key is not the supervisor server key.
The trusted preparation client must have the same logical principal as the
Site relay if it opens/uploads a workspace the Site will later use; use
distinct certificates granted to that scoped principal, not administrator
authority. Do not send client credentials to the Site or to the model.

Before installing anything, confirm actual Gary and Reg LAN addresses
(192.168.68.66 and 192.168.68.85), rootless supervisor endpoint 127.0.0.1:9443,
port 9445 availability, daemon identity and approved policy. Run the local
trust fixture on a trusted checkout:

    sh deploy/site-ingress/verify-relay-trust.sh /absolute/go

On Reg, following explicit installation approval:

    sudo sh deploy/site-ingress/prepare-relay.sh \
      /absolute/staged/bin/holodeck-mcp EXPECTED_BINARY_SHA256 \
      /absolute/site-client.crt /absolute/site-client.key /absolute/server-ca.crt

The binary hash must come from the verified release manifest. The script
installs the separately isolated service, creates the 90-day loopback leaf
and signing key, and checks that a normal TLS client receives 403 for an
unsigned request. If upstream certificate hostname verification fails,
stop and correct the upstream certificate/address through the normal
supervisor configuration; do not disable verification. Transfer only
the emitted public relay certificate and its independently recorded digest
to Gary. The signing key stays in Reg's root-protected relay directory until
the operator enters it directly into the private Site secret field.

## 2. Set up the restricted tunnel

On Gary:

    sudo sh deploy/site-ingress/prepare-gary.sh

Transfer only the emitted SSH public key to Reg using a trusted administrative
connection. On Reg:

    sudo sh deploy/site-ingress/prepare-reg.sh /absolute/gary.pub

The script validates effective SSH forwarding restrictions for the dedicated
account and prints Reg's host public key/fingerprint. Keep the initial admin
connection open. Reload SSH only after reviewing the actual configuration:

    sudo systemctl reload ssh

Verify a second admin connection. Copy Reg's host public key back to Gary
through the trusted admin connection. On Gary, verify the leaf digest from
step 1 and then run:

    sudo sh deploy/site-ingress/activate-gary.sh \
      /absolute/reg-host.pub SHA256:FINGERPRINT /absolute/relay.crt

Confirm the tunnel listener is loopback-only, and restart the isolated tunnel
once to verify recovery. It must still reject unsigned HTTPS requests with 403.

## 3. Stage Routy's limited trust and route

Confirm Routy supports normal HTTPS upstream certificate/hostname validation
using the configured target host (see its current README). If the installed
binary does not support this, stop and report. Do not change TLS settings to
skip verification. Back up /var/routy/cfg.yaml. On Gary:

    sudo sh deploy/site-ingress/prepare-routy-trust.sh /absolute/relay.crt EXPECTED_CERT_SHA256

This stages only a Routy systemd drop-in and a root bundle, not a restart. It
refuses pre-existing environment-file or SSL_CERT_FILE overrides so the operator
can review conflicts rather than overwrite existing trust. The generated bundle
is a snapshot of the system roots; if it is retained beyond the temporary
commissioning period, system trust updates and certificate expiry must be
reviewed. The leaf is valid for 90 days, not a perpetual credential.

Choose an unused owned DNS hostname, and add one **managed HTTPS** subdomain
using Routy's ordinary configuration (not a passthrough route):

    - name: holodeck
      paths:
        - location: /
          upgrade: false
          target: https://127.0.0.1:9445

Use the actual selected hostname. Apply only after review and production
restart authorization. Reload systemd and restart Routy, test existing public
sites and the new hostname's certificate, and check that an unsigned request
to /v1/tools/call returns 403 (not 502 or a plaintext redirect). Do not change
any Woodpecker UI/tunnel or existing DNS routes except the newly selected
hostname. Failure requires rollback, not verification bypass.

## 4. Private Site and acceptance

Build the adapter and integrate it into the existing owner-private
Cupcake Party Site and installed MCP plugin. Publish the verified combined
gateway only after explicit authorization; use the three server-side keys in
[ChatGPT Site integration](../../docs/chatgpt-site.md). Enter secrets directly,
never in chat, shell history or a repository.

First test discovery, then a scoped synthetic open, noninteractive step, poll,
file read/write and retire; verify actual runtime absence. Next use a separately
approved Jujutsu project capability, independently verify a candidate export
and real project validation. A successful TLS response alone is not engagement
completion. Keep the original workspace/job IDs on any ambiguous result.

## Rollback

Revoke only Holodeck gateway access; do not disable/unpublish the shared
Site or affect other integrations. Remove only the new route/DNS entry, remove the
dedicated Routy drop-in and restart Routy after approval. Verify existing
sites and terminate the dedicated SSH tunnel and relay services. Revoke the
relay's client identity and remove the scoped SSH authorized key / Match file
after verifying an existing admin connection. Remove the dedicated trust
bundle only after Routy is no longer using it. Do not disturb the Woodpecker
tunnel, rootless supervisor or unrelated resources. Preserve audit evidence
without retaining unnecessary private keys.
