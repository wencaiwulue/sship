#!/usr/bin/env bash
# Verifies release-metadata.json generation: the signed APK and the nine CLI
# matrix assets must produce the tag, full version and asset digests the
# updaters expect, and incomplete input must fail without writing anything.
# Also checks the release workflows are wired to the generator and the shared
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

# Every asset upload_release.yml publishes: the nine CLI matrix legs and the
# signed APK. The metadata job requires all of them.
CLI_ASSETS=(
  sship_v1.3.0_darwin_amd64.zip
  sship_v1.3.0_darwin_arm64.zip
  sship_v1.3.0_windows_amd64.zip
  sship_v1.3.0_windows_arm64.zip
  sship_v1.3.0_windows_386.zip
  sship_v1.3.0_linux_amd64.zip
  sship_v1.3.0_linux_386.zip
  sship_v1.3.0_linux_arm64.zip
  sship_v1.3.0_android_arm64.zip
)
APK_ASSET=sship-app_v1.3.0.apk
REQUIRE=()
for asset in "${CLI_ASSETS[@]}" "$APK_ASSET"; do
  REQUIRE+=(--require "$asset")
done

# Builds the fake assets and hashes them the way upload_release.yml does.
make_hashes() {
  mkdir -p "$WORK/hashes"
  for asset in "${CLI_ASSETS[@]}" "$APK_ASSET"; do
    echo "fake $asset" >"$WORK/$asset"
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
  if [ -e "$WORK/release-metadata.json" ]; then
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

echo "# complete metadata from the APK and all nine CLI assets"
make_hashes
python3 "$GENERATOR" --tag v1.3.0 --build-timestamp 202612071530 \
  --hashes-dir "$WORK/hashes" --output "$WORK/release-metadata.json" "${REQUIRE[@]}"
expect_json "sorted(m[\"assets\"]) == sorted(\"${CLI_ASSETS[*]} $APK_ASSET\".split())"
expect_json 'all(v == "sha256:" + open(sys.argv[1].replace("release-metadata.json", "hashes/" + a + ".sha256")).read().strip() for a, v in m["assets"].items())'
expect_json 'm["tag"] == "v1.3.0" and m["version"] == "v1.3.0+202612071530"'
echo "  ok: $(cat "$WORK/release-metadata.json" | tr -d '\n ')"

# The Go updaters must accept the generated file as-is.
expect_json 'm["version"] == m["tag"] + "+202612071530"'
expect_json 'all(v.startswith("sha256:") and len(v) == 71 for v in m["assets"].values())'

echo "# a release missing a required asset is rejected"
rm "$WORK/hashes/$APK_ASSET.sha256"
expect_rejected "missing signed APK" --tag v1.3.0 --build-timestamp 202612071530 \
  --hashes-dir "$WORK/hashes" --output "$WORK/release-metadata.json" "${REQUIRE[@]}"
shasum -a 256 "$WORK/$APK_ASSET" | awk '{print $1}' >"$WORK/hashes/$APK_ASSET.sha256"
for asset in "${CLI_ASSETS[@]}"; do
  mv "$WORK/hashes/$asset.sha256" "$WORK/hashes/$asset.sha256.bak"
  expect_rejected "missing $asset" --tag v1.3.0 --build-timestamp 202612071530 \
    --hashes-dir "$WORK/hashes" --output "$WORK/release-metadata.json" "${REQUIRE[@]}"
  mv "$WORK/hashes/$asset.sha256.bak" "$WORK/hashes/$asset.sha256"
done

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
ANDROID=.github/workflows/android.yml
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
# The metadata job must require the signed APK and every matrix asset before
# it writes anything.
grep -q -- '--require "sship-app_${{ github.event.inputs.tag }}.apk"' "$UPLOAD" \
  || fail "upload_release.yml metadata job does not require the signed APK"
for pair in darwin_amd64 darwin_arm64 windows_amd64 windows_arm64 windows_386 linux_amd64 linux_386 linux_arm64 android_arm64; do
  grep -q -- "--require \"sship_\${{ github.event.inputs.tag }}_${pair}.zip\"" "$UPLOAD" \
    || fail "upload_release.yml metadata job does not require sship_<tag>_${pair}.zip"
done
# Every CLI leg must execute the binary it built and assert its full version.
grep -q 'Version: ${{ github.event.inputs.tag }}+${{ github.event.inputs.buildTimestamp }}' "$UPLOAD" \
  || fail "upload_release.yml does not assert the built binary's full version"
grep -q 'sship${SUFFIX} version' "$UPLOAD" || fail "upload_release.yml does not execute the built sship binary"
# CI must exercise the full Android versionName the release workflow stamps.
grep -q 'FULL_VERSION=v[0-9]*\.[0-9]*\.[0-9]*+[0-9]*' "$ANDROID" \
  || fail "android.yml does not define a test full <tag>+<timestamp> version"
grep -q -- '-PversionNameOverride="$FULL_VERSION"' "$ANDROID" \
  || fail "android.yml does not build assembleRelease with the full versionName override"
echo "  ok: release.yml, upload_release.yml and android.yml"

echo "PASS: release metadata"
