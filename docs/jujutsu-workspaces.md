# Jujutsu workspace commissioning

These opt-in image recipes are not deployed profiles. Existing profile IDs and images remain unchanged.

On a trusted preparation machine, acquire the official jj v0.48.0 Linux musl archive for the target architecture. Run:

```sh
python3 deploy/prepare_jj.py --archive /private/release.tar.gz --arch arm64 --output /private/context/jj
```

Stage the reviewed initialization helper, workspace helper and sealed dependencies in the private image context. For PostgreSQL also stage the existing PostgreSQL helper. Build the applicable new Dockerfile with the existing reviewed base and `--network none --pull=false`. Record the image ID and binary digest. Register only a separately reviewed versioned profile.

After exact source restoration, initialize using `holodeck-jj-init project BASE_COMMIT`. Do not retry a partially completed initialization blindly. Inspect the workspace first.

Agents use jj status, diff, describe, new, log and op log for development. Use jj undo or an explicitly selected operation restore only after inspecting the intended recovery point. Neither operation history nor the warm workspace replaces a durable exported checkpoint.

For a reviewed candidate, select a full jj commit ID, create a local bookmark, and run jj git export. The trusted compatibility helper can create an incremental Git bundle from that exported bookmark excluding the independently selected base. The existing checkpoint capture helper accepts the candidate commit and independently selected tree. Download and verify both artifacts externally before importing into a new review branch. No remotes or credentials inside the workspace.

Run deploy/verify-jj-workspace.sh inside a fresh disposable jj-enabled workspace as UID 10001. It exercises initialization, candidate creation, bookmark recovery and incremental bundle export. This synthetic fixture does not establish compatibility with the exact shallow checkpoint restoration path; that separate physical acceptance gate is mandatory before automatic provisioning.
