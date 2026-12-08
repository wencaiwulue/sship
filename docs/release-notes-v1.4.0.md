# v1.4.0

## New

- **Client/server compatibility check.** On connect, the client reads the
  server's version over the existing SSH connection and warns when the `X.Y`
  parts differ. The check never blocks the connection and never contacts GitHub.
  `sship version --check` reports the result with exit code 0 (compatible),
  1 (incompatible) or 2 (unknown).
- **Self-update for the CLI and the Android app.** `sship upgrade` updates the
  local executable from an official stable release after verifying the archive
  and binary SHA-256 and the embedded version, keeps a backup for rollback and
  never downgrades; `--dry-run` and `--version` are available. The Android app
  can check for, download and install a new APK after verifying its hash and
  signing certificate; installation always goes through the system installer.
  Neither updater changes the remote server.
- **DHCP-style lifecycle for peer addresses.** A client that asks for an address
  held by another peer, or outside the pool, receives a different free address.
  When a client reconnects before the server has released its previous session,
  the server probes the old session and hands the lease over if it does not
  answer, so the client keeps its address instead of being rejected as a
  duplicate. Each lease lasts five minutes and is renewed by the client. A lease
  that expires is reported and the address is no longer used; the VPN connection
  itself is not affected.

## Changed

- **Default peer address pool is now `198.19.0.0/16`.** It replaces
  `198.18.0.0/16`, which is widely used as a fake-ip range by proxy tools.
  After the server is upgraded, every client receives an address in the new
  pool once. Clients running this release switch automatically; older clients
  need the reset peer address action once. A server with a configured
  `peer-address-pool` keeps its own pool.
- **`sship version` shows the full build version.** The `Version` line is
  `vX.Y.Z+YYYYMMDDhhmm` with a UTC build timestamp; the `Release` line still
  shows the release tag. Scripts that read the tag from the `Version` line must
  read the `Release` line instead.
- **Release assets carry update metadata.** Every release is built with one UTC
  timestamp and publishes `release-metadata.json` with the SHA-256 of each of
  its ten assets.

## Fixed

- **Disconnect no longer hangs on a stalled connection.** When the tunnel
  connection had stopped acknowledging data, Stop waited forever and Android's
  Disconnect button did nothing. The SSH connection is now closed before the
  tunnel session, which releases the stalled write.
- **Android log lines carry a UTC timestamp with their date.**

## Upgrade notes

- Upgrade the server and the clients together. A client and server with
  different `X.Y` versions show a compatibility warning that does not block the
  connection.
- Clients running v1.3.0 or older have no updater yet and must be upgraded
  manually one more time: download the archive or APK from this page. From this
  release on, `sship upgrade` and the app's update check work.
- A server that was started manually must be upgraded by replacing its binary
  and restarting it.

## Full changes

- [#39](https://github.com/wencaiwulue/sship/pull/39) — version compatibility check, CLI self-update and Android in-app update
- [#40](https://github.com/wencaiwulue/sship/pull/40) — disconnect fix for a stalled connection and UTC log timestamps
- [#41](https://github.com/wencaiwulue/sship/pull/41) — DHCP-style lifecycle for peer addresses
