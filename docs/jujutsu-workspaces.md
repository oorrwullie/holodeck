# Jujutsu workspace commissioning

These opt-in image recipes are not deployed profiles. Existing profile IDs and images remain unchanged.

On a trusted preparation machine, acquire the official jj v0.48.0 Linux musl archive for the target architecture. Run:

```sh
python3 deploy/prepare_jj.py --archive /private/release.tar.gz --arch arm64 --output /private/context/jj
```

Stage the reviewed initialization and export helpers, workspace helper and sealed dependencies in the private image context. For PostgreSQL also stage the existing PostgreSQL helper. Build the applicable new Dockerfile with the existing reviewed base and `--network none --pull=false`. Record the image ID and binary digest. Register only a separately reviewed versioned profile.

The trusted project runner now selects the versioned Jujutsu capability and initializes after exact source restoration using `/usr/local/bin/holodeck-jj-init project BASE_COMMIT`. Do not retry a partially completed initialization blindly. Inspect the workspace first.

Agents use jj status, diff, describe, new, log and op log for development. Use jj undo or an explicitly selected operation restore only after inspecting the intended recovery point. Neither operation history nor the warm workspace replaces a durable exported checkpoint.

For a reviewed candidate, select a full jj commit ID using `jj log --no-graph -r @- -T commit_id`. Run the image-local helper `/usr/local/bin/holodeck-jj-export project BASE_COMMIT CANDIDATE changes.bundle`. It creates a local bookmark, exports a verified incremental Git bundle from the selected candidate, and reports the commit, tree and bundle digest. Agents do not run Git. The existing checkpoint capture helper accepts the candidate commit and independently selected tree. Download and verify both artifacts externally before importing into a new review branch. No remotes or credentials inside the workspace.

Run deploy/verify-jj-workspace.sh inside a fresh disposable jj-enabled workspace as UID 10001. It exercises initialization, candidate creation, bookmark recovery and incremental bundle export. This fixture is not a physical acceptance of the shallow checkpoint restoration path. Use the trusted project runner on the dedicated host and independently verify the exported bundle and checkpoint.

On a trusted local machine with the native snapshot helper and the digest-verified
JJ release staged, run `sh deploy/verify-jj-checkpoint.sh /absolute/holodeck-snapshot /absolute/jj-bin-dir`.
This demonstrates exact shallow checkpoint restoration, a changed Jujutsu
candidate, incremental bundle import into the original external repository,
and independent restoration of the exact exported candidate. It substitutes
only the workspace root in temporary helper copies. It does not establish
Docker, UID 10001, ARM64 or physical host behavior.
