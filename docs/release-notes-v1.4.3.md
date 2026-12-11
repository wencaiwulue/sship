# v1.4.3

## Improved

- **Reconnects keep trying after the network comes back.** Once a connection
  has been established, a reconnect that fails for a temporary reason, for
  example because the computer woke from sleep or the phone came back online
  and the network is not ready yet, is now retried until it succeeds or until
  you stop the client. The wait before each attempt is 1, 2, 4, 8, then 16
  seconds. A connection that is established and interrupted again starts over
  at 1 second.
- **Errors that cannot fix themselves still stop at once.** A rejected login,
  a wrong address or key file, a changed host key or a server that is not
  running ends the reconnect with that error, as before.
- **First connections are unchanged.** The command line still exits at once
  when the first connection fails. The Android app still makes at most five
  attempts for a first connection.

## Upgrade notes

- No server update is needed for this release.
- Run `sship upgrade` on the computer, or use the app's update check, to
  install it.

## Full changes

- [#48](https://github.com/wencaiwulue/sship/pull/48) — fix two intermittent test failures on the server side
- [#49](https://github.com/wencaiwulue/sship/pull/49) — keep retrying transient reconnect failures
