#!/usr/bin/env python3
"""Build release-metadata.json for one official release.

The file is generated from the `<asset>.sha256` files the asset jobs of
upload_release.yml produced, so every digest is the hash of an uploaded
asset. Input that would yield metadata the updaters cannot trust (a
non-release tag, a malformed build timestamp, no or malformed hashes, or a
missing `--require`d asset) is rejected and nothing is written: updaters
must never see partial metadata.
"""
import argparse
import json
import pathlib
import re
import sys

TAG = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+$")
BUILD_TIMESTAMP = re.compile(r"^[0-9]{12}$")
SHA256 = re.compile(r"^[0-9a-f]{64}$")
SUFFIX = ".sha256"


def build_metadata(tag, build_timestamp, hashes_dir, required=()):
    if not TAG.match(tag):
        raise ValueError(f"not an official release tag: {tag!r}")
    if not BUILD_TIMESTAMP.match(build_timestamp):
        raise ValueError(f"build timestamp must be 12 UTC digits (YYYYMMDDhhmm): {build_timestamp!r}")
    assets = {}
    for path in sorted(hashes_dir.glob("*" + SUFFIX)):
        digest = path.read_text().strip()
        if not SHA256.match(digest):
            raise ValueError(f"{path.name}: not a sha256 digest")
        assets[path.name[: -len(SUFFIX)]] = "sha256:" + digest
    if not assets:
        raise ValueError(f"no <asset>.sha256 files in {hashes_dir}")
    missing = [name for name in required if name not in assets]
    if missing:
        raise ValueError("missing required assets: " + ", ".join(missing))
    return {
        "tag": tag,
        "version": f"{tag}+{build_timestamp}",
        "assets": assets,
    }


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--tag", required=True, help="release tag, vX.Y.Z")
    parser.add_argument("--build-timestamp", required=True, help="UTC build timestamp, YYYYMMDDhhmm")
    parser.add_argument("--hashes-dir", required=True, type=pathlib.Path, help="directory of <asset>.sha256 files")
    parser.add_argument("--output", required=True, type=pathlib.Path, help="release-metadata.json to write")
    parser.add_argument("--require", action="append", default=[], metavar="ASSET",
                        help="asset name that must have a .sha256 file; repeatable, any gap rejects the metadata")
    args = parser.parse_args(argv)
    try:
        metadata = build_metadata(args.tag, args.build_timestamp, args.hashes_dir, args.require)
    except (OSError, ValueError) as err:
        print(f"release metadata: {err}", file=sys.stderr)
        return 1
    args.output.write_text(json.dumps(metadata, indent=2) + "\n")
    names = "\n".join(f"  {name}" for name in metadata["assets"])
    print(f"{args.output}: {metadata['version']}\n{names}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
