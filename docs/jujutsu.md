# Jujutsu workspace development

Holodeck uses Jujutsu for local development and Git for trusted
external acquisition, interchange and publication.

## Prepare the pinned release

The reviewed ARM64 release is Jujutsu 0.48.0:

https://github.com/jj-vcs/jj/releases/tag/v0.48.0

Acquire the following archive separately on a trusted machine:

    jj-v0.48.0-aarch64-unknown-linux-musl.tar.gz

The preparation utility verifies the pinned archive and executable
SHA-256 digests before staging the executable and upstream license.

```sh
python3 deploy/prepare_jujutsu.py \
    --archive /trusted/jj-v0.48.0-aarch64-unknown-linux-musl.tar.gz \
    --arch arm64 \
    --output /trusted/context/jujutsu
```

Use a private operator-controlled context. Existing destinations are
rejected. No download occurs during staging or image assembly.
Other architectures require separately reviewed release artifacts.

Both workspace Dockerfiles install the executable at /usr/bin/jj
and the license at /usr/share/doc/jj/LICENSE. Validation images
do not require Jujutsu.

## Development

Read the Holodeck Protocols and project-development runbook.
Use the trusted project runner to initialize the workspace.
Keep Git remotes, external credentials and publication authority
outside Holodeck.

Jujutsu operation history is local and ephemeral. Export durable
checkpoints independently; operation recovery is not a backup.

## Native acceptance

For each reviewed workspace image:

1. Verify its exact image ID, architecture and unprivileged UID/GID.
2. Restore an independently selected synthetic source checkpoint.
3. Initialize colocated Jujutsu and verify the original commit/tree.
4. Verify the synthetic author and absence of Git remotes.
5. Make a local change, describe it and exercise operation undo.
6. Run uncached Go tests and vet.
7. Select the reviewed revision with the main bookmark.
8. Export an incremental Git bundle and verify it externally
   against the original trusted base.
9. For the PostgreSQL image, start the local fixture, verify version
   17.12, execute synthetic SQL, rerun development checks and stop it.
10. Retire the test resource and independently verify runtime absence.

Use the existing authenticated checkpoint export and independent
validation contracts for end-to-end acceptance. Direct isolated Docker
execution establishes image compatibility, not authenticated supervisor
behavior. Preserve both forms of evidence.

New image/profile adoption requires explicit operator authorization.
Do not redefine an existing deployed profile in place.
