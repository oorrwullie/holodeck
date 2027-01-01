# Jujutsu ARM64 acceptance

Date: 2026-12-29 (local)
Target: Raspberry Pi 5, Linux ARM64
Jujutsu: 0.48.0
Go: 1.27.5
PostgreSQL: 17.12

## Verified release artifacts

Archive SHA-256:
70e76772b37f5ef6bab8f896958b9bff9c9ace880b7219f7ca22a31887603dd9

Executable SHA-256:
989f38176d7bccdc29d6ebcb9ce9f8fd062f0a492fa7b04968d5f943b34af097

## Canonical candidate images

Go workspace:
sha256:5558ce5de120107530f04c8a08ce28a93d7e9753463d90ce3eb01269e4dd52f0

PostgreSQL workspace:
sha256:9d892a2a9202b1dbaa2f7ec2e4b18ee14e495ea88ad24f55d39f7507926f057e

Both images built using reviewed local bases, with network
disabled for build commands and no requested base pulls.

## Acceptance results

- Verified release staging: PASS
- Deployment tests: 19/19 PASS
- Native unprivileged execution: PASS
- Exact source restoration: PASS
- Colocated Jujutsu initialization: PASS
- Operation undo: PASS
- Uncached Go tests and vet: PASS
- Incremental Git bundle verification: PASS
- PostgreSQL startup, SQL and shutdown: PASS
- Runtime container absence: PASS

Go incremental bundle SHA-256:
2505d49391a1a206c74f08dc43efe95c5d068a6aff47669f424b6c51c7ef6c53

PostgreSQL incremental bundle SHA-256:
0b024d59b17d2d77ad8b215b4bdd74b0bfd26b6a926afefc1c45538ad2110b0b

## Earlier authenticated experimental acceptance

Jujutsu development, checkpoint export, independent rejection,
corrective workspace development and subsequent independent
validation passed using the experimental workspace image.

Corrected checkpoint SHA-256:
517030c3f8a5f891b7ba516316313fc3593fb7a936132edd8123dfbcdee511d3

Corrected commit:
aadd1e49a2aae07a6c308ee88b301d125ddbe8b8

Corrected tree:
c53234ba4d97aac2ca84d9660a232475e0469711

The independent verifier confirmed the corrected checkpoint passed.
The original operational policy was restored.

## Scope and limitations

Initial verified Jujutsu workspace preparation targets ARM64.
AMD64 workspace preparation is deferred by operator decision.

Canonical candidate images passed direct isolated Docker acceptance.
Authenticated acceptance of these exact images remains outstanding.

The final onboarding implementation includes initial author correction,
exercised natively in the PostgreSQL candidate.

This record summarizes observed commissioning results. It is not
a signed attestation or a substitute for retained raw evidence.

No operational profile adoption is authorized by this record.
