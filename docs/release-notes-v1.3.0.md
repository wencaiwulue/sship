# v1.3.0

## New

- **Client-to-client networking over an existing server connection.** Clients
  can register a virtual internal address and expose dynamically started
  localhost TCP/UDP services through the reverse yamux stream—no public address,
  extra listener, or per-service registration is needed.
- **Peer-sharing controls for CLI and Android.** Sharing can be disabled for an
  outbound-only client, which can still reach other peers without exposing its
  own services. Android profiles expose sharing, address display/copy and lease
  reset controls.
- **Minimal, live peer routes.** The server pushes complete snapshots of online
  shared peers; CLI clients install only the corresponding `/32` host routes and
  remove them as peers leave. Existing externally owned routes are preserved.

## Improved

- **Supervised resource lifecycle.** Engine, transport, flows, TUN pumps, peer
  sessions and mobile shutdown now have explicit ownership, synchronous idempotent
  Close/Stop, worker joining and joined cleanup errors.
- **More reliable reconnect and platform behavior.** Established transport and
  peer-subscription interruptions create fresh sessions; IPv6-only TUN startup,
  IPv4-server downgrade and exact platform-scoped DNS restoration are covered.
- **Scenario-driven CI.** Every pull request runs 41 Docker scenarios across
  protocol/network, failure/reconnect, lifecycle/cleanup and peer-tunneling groups,
  with timeout classification, redacted diagnostics and downloadable artifacts.

## Full changes

- [#35](https://github.com/wencaiwulue/sship/pull/35) — supervised client resource lifecycle
- [#36](https://github.com/wencaiwulue/sship/pull/36) — automatic reverse peer tunneling and registration
- [#37](https://github.com/wencaiwulue/sship/pull/37) — snapshot-driven exact peer host routes
- [#38](https://github.com/wencaiwulue/sship/pull/38) — full Docker e2e scenario matrix
