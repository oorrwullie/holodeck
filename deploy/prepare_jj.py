#!/usr/bin/env python3
"""Stage a pinned jj executable from an operator-acquired release archive."""
import argparse
import hashlib
import io
import os
from pathlib import Path
import tarfile

VERSION = "0.48.0"
DIGESTS = {
    "arm64": "70e76772b37f5ef6bab8f896958b9bff9c9ace880b7219f7ca22a31887603dd9",
    "amd64": "8b9f6a597d9c06a6e12cc4462438ce0b19c8bf493344423f8d66a099601ffd2e",
}


def stage(archive, arch, output):
    data = Path(archive).read_bytes()
    if hashlib.sha256(data).hexdigest() != DIGESTS[arch]:
        raise ValueError("release archive digest mismatch")
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as bundle:
        candidates = [m for m in bundle.getmembers()
                      if m.isfile() and Path(m.name).name == "jj"]
        if len(candidates) != 1 or not 0 < candidates[0].size <= 128 * 1024 * 1024:
            raise ValueError("unexpected release executable")
        with bundle.extractfile(candidates[0]) as source:
            binary = source.read()
    # ELF e_machine: AArch64=183, x86-64=62.
    if (binary[:6] != b"\x7fELF\x02\x01" or
            int.from_bytes(binary[18:20], "little") != {"arm64": 183, "amd64": 62}[arch]):
        raise ValueError("unexpected executable architecture")
    fd = os.open(output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o555)
    with os.fdopen(fd, "wb") as target:
        target.write(binary)
    return hashlib.sha256(binary).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True)
    parser.add_argument("--arch", choices=DIGESTS, required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    print(stage(args.archive, args.arch, args.output))


if __name__ == "__main__":
    main()
