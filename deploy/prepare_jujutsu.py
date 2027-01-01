#!/usr/bin/env python3
"""Stage the reviewed Jujutsu release without network acquisition."""

import argparse
import hashlib
from pathlib import Path
import tarfile
import tempfile
import os

VERSION = "0.48.0"
MAX_ARCHIVE_BYTES = 64 * 1024 * 1024

ARCHIVES = {
    "arm64": "70e76772b37f5ef6bab8f896958b9bff9c9ace880b7219f7ca22a31887603dd9",
}

BINARY_SHA256 = {
    "arm64": "989f38176d7bccdc29d6ebcb9ce9f8fd062f0a492fa7b04968d5f943b34af097",
}


def stage(archive, arch, output):
    archive = Path(archive)
    output = Path(output)

    if arch not in ARCHIVES:
        raise ValueError("unreviewed Jujutsu architecture")

    if output.exists() or output.is_symlink():
        raise FileExistsError(output)

    with archive.open('rb') as source:
        raw = source.read(MAX_ARCHIVE_BYTES + 1)
    if len(raw) > MAX_ARCHIVE_BYTES:
        raise ValueError('Jujutsu archive exceeds size limit')
    if hashlib.sha256(raw).hexdigest() != ARCHIVES[arch]:
        raise ValueError("Jujutsu archive digest mismatch")

    import io

    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as source:
        files = {}
        for member in source.getmembers():
            name = member.name.removeprefix("./")
            if name not in ("jj", "LICENSE"):
                continue
            if not member.isfile() or name in files:
                raise ValueError("invalid Jujutsu archive member")
            files[name] = source.extractfile(member).read()

    if set(files) != {"jj", "LICENSE"}:
        raise ValueError("incomplete Jujutsu archive")

    if hashlib.sha256(files["jj"]).hexdigest() != BINARY_SHA256[arch]:
        raise ValueError("Jujutsu executable digest mismatch")

    if not files["LICENSE"]:
        raise ValueError("missing Jujutsu license")

    with tempfile.TemporaryDirectory(
        prefix=".jj-stage-", dir=output.parent
    ) as temporary:
        staged = Path(temporary) / "jujutsu"
        staged.mkdir(mode=0o700)

        for name, mode in (("jj", 0o555), ("LICENSE", 0o444)):
            target = staged / name
            target.write_bytes(files[name])
            target.chmod(mode)

        if output.exists() or output.is_symlink():
            raise FileExistsError(output)
        os.rename(staged, output)

    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--arch", required=True, choices=ARCHIVES)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()

    stage(args.archive, args.arch, args.output)
    print(f"Verified Jujutsu {VERSION}: {args.output}")


if __name__ == "__main__":
    main()
