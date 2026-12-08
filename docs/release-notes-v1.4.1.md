# v1.4.1

## Fixed

- **Self-update works against real GitHub releases.** The updater in v1.4.0
  rejected the host that GitHub redirects a release download to, so
  `sship upgrade` and the Android in-app update failed with
  `redirect rejected: unexpected host`. The download now accepts GitHub's
  release storage hosts; downloads from any other host are still rejected and
  every download is still verified by its SHA-256.

## Upgrade notes

- v1.4.0 cannot update itself. Install this release manually once: download the
  archive for your platform or the APK from this page. From this release on,
  `sship upgrade` and the app's update check work.
- A server that was started manually must be upgraded by replacing its binary
  and restarting it.
- For everything else that changed since v1.3.0, see the
  [v1.4.0 release notes](https://github.com/wencaiwulue/sship/releases/tag/v1.4.0).

## Full changes

- [#43](https://github.com/wencaiwulue/sship/pull/43) — fix two flaky lease tests
- [#44](https://github.com/wencaiwulue/sship/pull/44) — accept GitHub's release asset redirect hosts
