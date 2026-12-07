# Self-Update and Client/Server Compatibility Design

Date: 2026-12-07
Repository: github.com/wencaiwulue/sship
Branch: docs/self-update
Status: design approved, pending written-spec review

## Approved decisions

- `sship version` already exists; extend it rather than adding another version command.
- Startup checks only client/server compatibility. It does not query GitHub or download updates.
- Compatibility is determined by `X.Y`: patch `Z` and build timestamps may differ.
- `sship upgrade` upgrades only the local CLI. It never upgrades or restarts the remote server.
- Android upgrades itself through an in-app download and the Android system installer.
- Android does not upgrade the remote server. Startup only reports compatibility; explicit upgrade actions only update the app.
- Remote auto-install/nohup deployments are not managed by the new upgrade command.
- Keep semantic release tags and add a timestamp as build metadata.

## Background

A v1.3.0 Android client can display `peer sharing error: read control message length: EOF` when its server still runs an older release. Resetting the preferred peer address cannot fix an unsupported control protocol.

The repository already provides `sship version`, auto-install, official release assets and signed Android APKs. The missing pieces are a bounded startup compatibility check, safe self-update and clearer error guidance.

## Version model

A release has two representations:

- GitHub tag: `vX.Y.Z`, for example `v1.3.0`.
- Full version: `vX.Y.Z+YYYYMMDDhhmm`, for example `v1.3.0+202612071530`. The timestamp is UTC.

Rules:

- The tag is used for release selection and auto-install asset names.
- The full version is embedded in CLI and Android builds and is used for upgrade ordering.
- Compatibility compares only `X.Y`. `1.3.0` and `1.3.9` are compatible; `1.3.0` and `1.4.0` are not.
- Build metadata does not affect compatibility.
- Within the same `X.Y.Z`, a newer timestamp is newer; equal or older targets do not downgrade the installation.
- `latest`, `dev` and invalid values are unknown, never implicitly compatible.
- Only official non-draft, non-prerelease releases are eligible. Users may select a specific valid release tag.

CLI build metadata adds a separate full-version linker value while retaining the release tag for auto-install. Android stores the full version in `versionName` and derives the auto-install tag by removing build metadata. `versionCode` remains a monotonically increasing integer.

## Architecture

Add `pkg/update` for shared release metadata, version parsing, compatibility checks, downloads and checksum verification. CLI and mobile reuse these rules and metadata parsing.

Platform-specific installation remains separate:

- CLI: safe extraction and executable replacement with rollback.
- Android: private-cache download, APK signature verification and system-installer handoff.

Do not put Android package-manager calls or desktop executable-replacement details into the shared metadata layer.

## Startup compatibility check

After SSH authentication succeeds and before TUN/peer session creation:

1. Run a bounded remote `sship version` query over the existing SSH connection.
2. Prefer `~/.local/bin/sship`; fall back to `sship` on PATH.
3. Parse the remote full version, or the older tag-only `Version:` output.
4. Compare client and server `X.Y`.
5. Publish the result through connection logs and `engine.Info` for Android.

The check is informational:

- A mismatch produces a prominent warning but does not block ordinary VPN.
- A timeout, missing command or invalid output produces “server version unknown” and does not block connection.
- The compatibility probe makes no GitHub request and downloads no update. Existing `--install-server` behavior remains independent and unchanged.
- Credentials are never logged.
- No peer-sharing setting is changed automatically.

Android warns before presenting the connected state. An older server may still produce a registration EOF; the UI then explains that the server may not support peer sharing and suggests checking versions or upgrading the server.

## Version command

Keep current local output and add remote compatibility checking:

```bash
sship version                 # local version
sship version --check         # query server using the normal SSH flags
```

`--check` performs only the lightweight SSH version query. It does not create TUN, start VPN or auto-install the server.

Example incompatible output:

```text
Client: v1.3.0+202612071530
Server: v1.2.3
Incompatible: major/minor versions differ (1.3 vs 1.2).
Upgrade the client and server to compatible versions.
```

Unknown versions are reported separately from known incompatibility. `--check` exits 0 for compatible versions, 1 for known incompatibility and 2 for unknown/query failure. Ordinary startup remains nonblocking regardless of the check result.

## CLI self-upgrade

```bash
sship upgrade                  # latest official stable release
sship upgrade --version v1.3.1 # selected official stable release
sship upgrade --dry-run        # show current/target/asset without changes
```

`sship upgrade` updates only the executable owned by the current process. It does not execute remote commands and does not modify a server.

Steps:

1. Resolve `os.Executable()` and the current `GOOS/GOARCH`.
2. Fetch official release metadata and select the matching asset.
3. Download into the executable's directory so replacement stays on one filesystem.
4. Verify the archive SHA-256 from release metadata.
5. Extract only expected files, rejecting traversal, symlinks, excessive sizes and unexpected entries.
6. Verify the extracted binary against `checksums.txt`, then run its `version` command and require the expected full version.
7. Back up the current executable and atomically replace it. Windows may rename the running executable before installing the replacement.
8. On replacement failure, restore the old executable and return the original error. On success, remove temporary files and backups.

Additional rules:

- Same or older targets do not downgrade.
- Permission failures are actionable; never invoke sudo automatically.
- No arbitrary URL is accepted.
- Downloads use HTTPS and official GitHub Release storage.
- Dry-run resolves metadata and shows the plan but downloads no binary and writes no installation files.
- Auto-install still uses the release tag, not the full version with build metadata.

## Android self-update

Startup performs compatibility checks only. A manual “Check for app updates” action:

1. Fetches official release metadata and compares full versions.
2. Shows target version and release notes when an update exists.
3. Downloads the APK into private app cache after confirmation.
4. Verifies the APK SHA-256 from metadata.
5. Verifies that its signing certificate matches the currently installed app.
6. Warns that installation interrupts the VPN and launches the system installer through `FileProvider`.
7. Lets Android request user confirmation. Cancellation or failure preserves the old app and cleans temporary files.

The app must not silently install or bypass Android's unknown-source permission. No APK with an invalid hash or mismatched signature reaches the installer.

Signing-key rotation is outside this design. A future rotation requires an explicit migration path; self-update must not weaken the same-signature requirement.

## Release metadata and workflow

The Release workflow generates one build timestamp per release and supplies it to CLI and Android builds. It publishes `release-metadata.json` through the asset workflow.

Example final metadata:

```json
{
  "tag": "v1.3.0",
  "version": "v1.3.0+202612071530",
  "assets": {
    "sship-app_v1.3.0.apk": "sha256:...",
    "sship_v1.3.0_linux_amd64.zip": "sha256:..."
  }
}
```

The metadata is finalized only after asset hashes are available. Updaters treat missing versions or required hashes as incomplete and never install from partial metadata.

The download table and signed-APK upload remain. The full timestamp must be identical across release metadata, CLI builds and Android `versionName`.

## Error guidance

Peer-registration EOF becomes actionable rather than a raw transport error:

```text
Peer registration failed: the server closed the control stream.
Check client/server compatibility with `sship version --check`.
An older server may not support peer sharing.
```

Only errors where allocation can actually help—such as address conflicts or duplicate client IDs—offer “Reset peer address”. Protocol EOF, unknown versions and network interruption do not suggest reset as a fix.

## Security and failure handling

- Pin the update source to the official repository; accept only formal `vX.Y.Z` tags.
- Use HTTPS and validate GitHub Release asset locations.
- Limit archive file count, expanded size and destination paths.
- Require metadata and binary checksums before replacement.
- Require APK hash and signing-certificate match before installation.
- Keep old binaries/APKs until replacement or handoff succeeds.
- Clean temporary files on every tested failure path.
- Do not modify the remote server in any self-update path.
- Do not include passwords, private keys or real user files in update logs or artifacts.

## Testing

### Version and compatibility

- Same `X.Y` with different `Z` is compatible.
- Different `X` or `Y` is incompatible.
- Build timestamps order versions but do not affect compatibility.
- `latest`, `dev` and malformed versions are unknown.

### Startup and version command

- Old servers warn without blocking VPN.
- Timeout/missing remote command reports unknown without blocking.
- Startup makes no GitHub request and downloads nothing.
- `--check` performs no TUN, VPN or auto-install operation.
- Logs contain versions but no credentials.

### CLI updater

- Cover default, targeted and dry-run modes.
- Reject wrong checksums, traversal, symlinks, unexpected files and wrong embedded versions.
- Restore the old executable on replacement failure.
- Verify same/older targets do not downgrade.
- Use a local test release server for end-to-end success and rollback; CI must not depend on real GitHub downloads.
- Assert no remote-server command is issued.

### Android updater

- Startup never queries the latest release.
- Manual check does nothing when current is latest.
- Reject invalid APK hash and mismatched signature.
- Test cancellation, failure, cache cleanup and system-installer Intent generation.
- Run Android unit tests, lint, gomobile binding and APK builds in Android CI.
- Record real-device installation separately; do not claim it from Docker tests.

### Release workflow

- Verify identical timestamp injection across metadata, CLI and Android.
- Verify metadata asset hashes match uploaded files.
- Verify APK hash and signed-APK publication.

## Non-goals

- Automatic remote server upgrade or restart.
- Systemd/Docker server migration.
- A custom update service or `latest.json` hosting endpoint.
- Startup auto-update or forced update prompts.
- Android signing-key rotation.
- Treating patch versions as protocol-incompatible.
- Silent Android installation without system/user consent.

## Acceptance criteria

- Startup reports compatibility without accessing GitHub or blocking ordinary connections.
- `sship version --check` reports local/remote versions and unknown states accurately.
- `sship upgrade` safely updates only the local CLI with verification and rollback.
- Android manually updates itself only after hash and signature verification and system confirmation.
- Release metadata is complete, consistent and tied to one build timestamp.
- No self-update path changes the remote server.
- Existing auto-install, release downloads and Android signing continue to work.
