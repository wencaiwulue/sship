# v1.4.2

## New

- **Connectivity self-check.** While connected, the client resolves
  `example.com` through the tunnel every 60 seconds, using only the server's
  own DNS resolver. When three checks in a row fail, the client reconnects
  once. If name resolution still fails after that, Android shows “Connected to
  the server, but name resolution through the tunnel fails” and the CLI logs
  the same warning every five minutes. The warning clears by itself when names
  resolve again.
- This covers the case where the app showed “Connected” although no website
  could be opened, which the tunnel keepalive could not detect. No server
  update is needed.

## Upgrade notes

- No server update is needed for this release.
- From v1.4.1 on, `sship upgrade` and the app's update check work. This is the
  first release that can be installed through them.

## Full changes

- [#46](https://github.com/wencaiwulue/sship/pull/46) — connectivity self-check with one automatic reconnect
