#!/usr/bin/env bash
# Verifies release-metadata.json generation: two fake hashed assets must
# produce the tag, full version and asset digests the updaters expect, and
# incomplete input must fail instead of publishing partial metadata. Also
# checks the release workflows are wired to the generator and the shared
# build timestamp.
set -euo pipefail

cd "$(dirname "$0")/.."
GENERATOR=scripts/release-metadata.py
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# Builds two fake assets and hashes them the way upload_release.yml does.
make_hashes() {
  mkdir -p "$WORK/hashes"
  echo "fake cli archive" >"$WORK/sship_v1.3.0_linux_amd64.zip"
  echo "fake apk" >"$WORK/sship-app_v1.3.0.apk"
  for asset in sship_v1.3.0_linux_amd64.zip sship-app_v1.3.0.apk; do
    shasum -a 256 "$WORK/$asset" | awk '{print $1}' >"$WORK/hashes/$asset.sha256"
  done
}

expect_equal() {
  local what=$1 actual=$2 expected=$3
  if [ "$actual" != "$expected" ]; then
    fail "$what: expected '$expected', got '$actual'"
  fi
}

# expect_rejected <description> <generator args...>: the generator must fail
# and leave no output file behind.
expect_rejected() {
  local what=$1
  shift
  rm -f "$WORK/release-metadata.json"
  if python3 "$GENERATOR" --output "$WORK/release-metadata.json" "$@" 2>"$WORK/err"; then
    fail "$what: accepted invalid input"
  fi
  if [ -s "$WORK/release-metadata.json" ]; then
    fail "$what: wrote a metadata file despite rejecting the input"
  fi
  echo "  rejected: $(cat "$WORK/err")"
}

# expect_json <python expression over `m`>
expect_json() {
  python3 - "$WORK/release-metadata.json" "$1" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
assert eval(sys.argv[2]), m
PY
}

echo "# complete metadata from two hashed assets"
make_hashes
CLI_SHA=$(cat "$WORK/hashes/sship_v1.3.0_linux_amd64.zip.sha256")
APK_SHA=$(cat "$WORK/hashes/sship-app_v1.3.0.apk.sha256")
python3 "$GENERATOR" --tag v1.3.0 --build-timestamp 202612071530 \
  --hashes-dir "$WORK/hashes" --output "$WORK/release-metadata.json"
expect_json 'm == {"tag": "v1.3.0", "version": "v1.3.0+202612071530", "assets": {"sship_v1.3.0_linux_amd64.zip": "sha256:'"$CLI_SHA"'", "sship-app_v1.3.0.apk": "sha256:'"$APK_SHA"'"}}'
echo "  ok: $(cat "$WORK/release-metadata.json" | tr -d '\n ')"

# The Go updaters must accept the generated file as-is.
expect_json 'm["version"] == m["tag"] + "+202612071530"'
expect_json 'all(v.startswith("sha256:") and len(v) == 71 for v in m["assets"].values())'

echo "# metadata without the APK hash (unsigned release) omits the asset"
rm "$WORK/hashes/sship-app_v1.3.0.apk.sha256"
python3 "$GENERATOR" --tag v1.3.0 --build-timestamp 202612071530 \
  --hashes-dir "$WORK/hashes" --output "$WORK/release-metadata.json"
expect_json 'list(m["assets"]) == ["sship_v1.3.0_linux_amd64.zip"]'
echo "  ok: APK asset absent"

echo "# incomplete input is rejected"
expect_rejected "no hashed assets" --tag v1.3.0 --build-timestamp 202612071530 --hashes-dir "$WORK/empty"
expect_rejected "missing tag" --build-timestamp 202612071530 --hashes-dir "$WORK/hashes"
expect_rejected "pre-release tag" --tag v1.3.0-rc1 --build-timestamp 202612071530 --hashes-dir "$WORK/hashes"
expect_rejected "missing build timestamp" --tag v1.3.0 --hashes-dir "$WORK/hashes"
expect_rejected "short build timestamp" --tag v1.3.0 --build-timestamp 20261207 --hashes-dir "$WORK/hashes"
echo "bogus" >"$WORK/hashes/sship_v1.3.0_darwin_arm64.zip.sha256"
expect_rejected "malformed digest" --tag v1.3.0 --build-timestamp 202612071530 --hashes-dir "$WORK/hashes"
rm "$WORK/hashes/sship_v1.3.0_darwin_arm64.zip.sha256"

echo "# workflow wiring"
RELEASE=.github/workflows/release.yml
UPLOAD=.github/workflows/upload_release.yml
grep -q 'BUILD_TIMESTAMP=\$(date -u +%Y%m%d%H%M)' "$RELEASE" || fail "release.yml does not set one UTC build timestamp"
grep -q '"buildTimestamp": "${{ env.BUILD_TIMESTAMP }}"' "$RELEASE" || fail "release.yml does not dispatch buildTimestamp"
grep -q '^      buildTimestamp:' "$UPLOAD" || fail "upload_release.yml does not declare the buildTimestamp input"
grep -q "needs: \[build, android-apk\]" "$UPLOAD" || fail "upload_release.yml metadata job does not wait for all assets"
if ! grep -q 'BUILD_TIMESTAMP=${{ github.event.inputs.buildTimestamp }}' "$UPLOAD"; then
  fail "upload_release.yml does not pass buildTimestamp to the CLI builds"
fi
grep -q 'versionNameOverride="${{ github.event.inputs.tag }}+${{ github.event.inputs.buildTimestamp }}"' "$UPLOAD" \
  || fail "upload_release.yml does not put the build timestamp into the Android versionName"
grep -q "python3 $GENERATOR" "$UPLOAD" || fail "upload_release.yml does not generate metadata with $GENERATOR"
grep -q 'gh release upload.*release-metadata.json' "$UPLOAD" || fail "upload_release.yml does not upload release-metadata.json"
grep -q -- '--clobber' "$UPLOAD" || fail "upload_release.yml lost --clobber"
echo "  ok: release.yml and upload_release.yml"

echo "PASS: release metadata"
