# v1.5.0

## New

- **A redesigned Android app.** The app has four pages: Connect, Profiles,
  Logs and Settings.
  - The Connect page shows the current profile, the connection status, one
    main button, the problems that need you, and the local address with
    copy and reset. The app update check moved from this page to Settings.
  - The profile editor is a page of its own. Its fields are in three groups:
    server, connection and advanced. Leaving with unsaved changes asks
    before they are dropped.
  - The Logs page shows the log with two buttons, copy and share, and a log
    level menu. The saved log files are on the Settings page.
- **Chinese and English.** The app follows the language of the phone. All
  screen text is available in both; log lines and technical error texts are
  shown as they are.
- **Log files on Android.** Every log line is also written to a file. Up to
  three files of 2 MB each are kept. Share them from Settings with "Saved log
  files".

## Improved

- **Reconnects continue when the server name does not resolve.** The command
  line client used to stop reconnecting when the server's name could not be
  resolved. It now keeps trying, with the same waits as for other temporary
  failures, until it connects or you stop it. A first connection is still
  not retried, so a wrong address is reported at once.
- **Tap the notification to open the app.** Tapping the VPN status
  notification now opens the Android app. Before, only its "Disconnect"
  button did anything.

## Upgrade notes

- No server update is needed for this release.
- On Android, the update check is on the Settings page.
- On a computer, run `sship upgrade`, or download the new version from the
  release page below.

## Full changes

- [#51](https://github.com/wencaiwulue/sship/pull/51) — Android: save log lines to files and share them
- [#52](https://github.com/wencaiwulue/sship/pull/52) — command line: keep reconnecting when the server name does not resolve
- [#55](https://github.com/wencaiwulue/sship/pull/55) — Android: four-page interface with Chinese and English text
- [#57](https://github.com/wencaiwulue/sship/pull/57) — Android: open the app when the status notification is tapped
- [#59](https://github.com/wencaiwulue/sship/pull/59) — Android: newest log line at the bottom, editor keeps its save state, update check as one row
- [#53](https://github.com/wencaiwulue/sship/pull/53), [#56](https://github.com/wencaiwulue/sship/pull/56) — tests and CI: three checks that failed on a slow runner; the SSH test server returns when a connection arrives during shutdown
- [#54](https://github.com/wencaiwulue/sship/pull/54) — a measurement of the engine in the iOS simulator, for a possible iOS app
- [#58](https://github.com/wencaiwulue/sship/pull/58) — releases are titled with their version number again
