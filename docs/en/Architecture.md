# SSHIP Architecture

SSHIP is a VPN built on an SSH tunnel plus the gVisor user-space network stack.
The client terminates TCP/UDP in user space, the server is the egress; the
transport between them is a single multiplexed channel riding the SSH
connection.

## Package layout

```
sship/
├── cmd/sship/              # CLI entrypoint
│   ├── main.go
│   └── cmds/                # client/server/version commands: flag binding only
├── pkg/
│   ├── config/              # YAML config loading, precedence merge, validation
│   ├── ssh/                 # dialing, authentication, jump hosts, remote exec
│   ├── tun/                 # TUN device creation, routes, wintun (Windows)
│   ├── netstack/            # gVisor stack, TCP/UDP forwarding, yamux transport
│   ├── peer/                # peer control protocol, registration, ReverseHost
│   ├── client/              # client orchestration: wires ssh + tun + netstack
│   ├── server/              # server orchestration: yamux accept, egress dial
│   ├── dns/                 # per-platform DNS handling + resolv.conf parser
│   └── mode/                # split routing (global / pac)
├── internal/lifecycle/      # supervised actors, child cleanup, completion
├── deploy/                  # systemd unit templates
├── examples/                # client.yaml, server.yaml, proxy.pac
└── e2e/                     # docker-compose (sshd + httpbin) + e2e tests
```

## Data flow

### Global mode (base path)

The client opens one data channel to the sship server process via sshd:

```
After the SSH connection is established, the client does
ssh.Client.Dial("tcp", "127.0.0.1:56788")
  — a single direct-tcpip channel, landing on the server's loopback listener
    ├─ the client runs yamux.Client on top of that connection
    └─ the server runs yamux.Server after accepting it
  (a stock sshd does not support custom channel types, hence going through
    direct-tcpip to the loopback listener;
    deployment still needs only one sshd account; the server listens on
    127.0.0.1 only, so the security boundary = sshd authentication)

Every new TCP flow:
  gVisor netstack (on the client, terminating TCP/UDP) gets the new connection
  → opens a yamux stream (frame sent, zero network round trips)
  → first byte is the protocol identifier (0x01=TCP / 0x02=UDP)
    + proxy info (target host:port)
  → bidirectional pipe
  → the server accepts the stream → dispatches on the protocol byte
    → ReadProxyInfo → dials the target directly

UDP:
  its own yamux stream (protocol byte 0x02), datagrams carry a 2-byte length
  prefix (explicit framing)
  this fixes the old bug: UDP data on a TCP stream without framing could merge
  adjacent packets
```

A yamux stream implements `net.Conn`; the server's "parse proxy info +
bidirectional pipe" logic is unchanged — only the accept source moved from two
`net.Listener`s to one `yamux.Session`.

### Automatic peer sharing, snapshots, and host routes

Peer sharing adds client-to-client TCP/UDP flows without another public listener
or per-service registration. Every client opens one outbound `ProtoControl`
stream over its existing SSH/yamux session. With sharing enabled, the server
assigns one IPv4 address from its `peer-address-pool`; PeerRegistration and
LeaseStore retain the client identity and preferred address for reconnection.
With sharing disabled, the request asks for no address and starts no
ReverseHost, but the same outbound-only subscription still receives peer
snapshots and can access sharing clients. The normal TUN address and ordinary
forward protocol framing are unchanged.

```text
Server
├── PeerRegistry actor     sole owner of virtual IP -> session leases/revisions
├── SnapshotWriter actor   one per subscriber; bounded, coalescing writes
├── PeerSession actor      one accepted SSH/yamux transport per client
└── Relay actor            one client-to-client TCP/UDP flow

Client
├── PeerRegistration       share-aware registration and lease recovery
├── PeerSubscription       validates/reassembles complete snapshots
├── PeerRouteManager actor peer.Client-owned /32 reconciliation and retry
├── LeaseStore             local client identity and preferred address
└── ReverseHost actor      sharing clients only; dials 127.0.0.1:port
```

PeerRegistry validates, allocates, restores, and revokes leases and is the only
component that modifies the address-to-session mapping. A new subscription gets
the current complete address snapshot. Every sharing-client registration or
unregistration increments the revision and broadcasts a fresh **full snapshot**
of all online sharing addresses; outbound-only subscribers neither appear in nor
change that set. Snapshots are chunked and applied only after the final valid
chunk arrives, never partially.

Each subscriber has an independent SnapshotWriter. Registry offers snapshots
without performing network I/O. A writer serializes all chunks of one snapshot,
keeps at most the snapshot being written plus the latest pending snapshot, and
coalesces intermediate changes. A slow or failed writer therefore affects only
its own subscription, not Registry, PeerSession, or other clients.

On the CLI, PeerRouteManager owns exactly the host routes it successfully
installed. For each complete snapshot it excludes the client's own address,
adds missing `/32` routes before deleting stale ones, leaves already-current
routes untouched, and deletes only routes in its owned set. An offline peer is
therefore removed on the next snapshot and repeated churn cannot accumulate
routes. The client-side `peer-address-pool` YAML/CLI setting and all whole-pool
routes are gone; the server setting is used only for allocation. Android keeps
its `0.0.0.0/0` full-tunnel route (plus `::/0` for IPv6), reads and validates the
same snapshots, and intentionally has no PeerRouteManager.

A route add/delete failure leaves peer routing degraded; Reconcile returns the
affected addresses and errors to its caller, and every attempt (including
backoff retries) logs those exact unsynced addresses and errors. Failed additions
do not become owned; failed deletions remain owned. A pre-existing foreign route
returns installed=false, is surfaced as an existing-route degradation, and is
never overwritten, adopted, or deleted during peer removal or Close. The manager retries the latest desired
snapshot with exponential backoff from 1
to 30 seconds. A newer snapshot replaces stale retry state, and these retries do
not reconnect or interrupt the ordinary VPN. Malformed chunks, EOF, or a broken
subscription discard partial data and clear routes derived from that stream, then
terminate Engine with `ErrPeerSubscription`; the normal CLI/Android outer reconnect
creates a fresh registration and rebuilds state from its initial complete snapshot.
Intentional Close and initial registration rejection remain nonfatal.
peer.Client.Close joins its workers before PeerRouteManager.Close cancels
retries, deletes all owned routes, and synchronously joins the route actor.

PeerSession separates control streams from ordinary flows and unregisters a
sharing lease when the session closes. Registry also supervises every
SnapshotWriter: a write error or panic asynchronously revokes that exact entry,
closes its control stream, releases its lease, and broadcasts the resulting full
snapshot without a synchronous callback or self-join. For a pool destination, it asks Registry
for the target session; an absent lease is rejected and never falls back to
ordinary server egress. For each peer flow, Relay opens a reverse stream on the
target's existing outbound yamux session, rewrites the destination to the same
port on `127.0.0.1`, and pipes both directions. On the target, ReverseHost
accepts only TCP/UDP and a valid `127.0.0.1` destination, then dials the loopback
service directly without reinjecting packets into its gVisor stack. Thus services
started after registration need no further registration, ports stay unchanged,
and LAN or non-loopback destinations are rejected.

All clients connected to one server share the same trust domain; there is no
user-level ACL. Closing a registration/session revokes its lease and associated
relays. SnapshotWriter interrupts blocked I/O, closes its control stream, and
joins its writer; Relay and ReverseHost close their streams and join their copy
workers. Normal TCP half-close and UDP framing/idle behavior are preserved.

### PAC mode

The client's gVisor stack knows the destination address as soon as a new
connection is established (that is the proxy info sent to the server), which is
the natural decision point for split routing — the tunnel protocol does not
change at all:

```
new connection → take the target host:port
  ├─ PAC(host) == DIRECT → the client dials the target locally,
  │                        pipes locally (no SSH involved)
  └─ PAC(host) == PROXY  → the yamux tunnel path (same as global mode)
```

UDP follows the same host rule; DIRECT UDP is sent directly from the client.

PAC decision inputs are the destination **IP** addresses (DNS is resolved via
the tunnel), so PAC rules should be written against IPs — domain-based rules
only match when the client resolves the name locally. See
[examples/proxy.pac](/examples/proxy.pac).

If the PAC cannot be parsed at startup the client exits with an error (no
silent fallback to global mode); a single failed `Decide` at runtime sends that
connection through the tunnel and logs a warning.

### Supervised lifecycle cleanup

Prepare/Start workers are supervised by one Engine actor. Close stops new
flows, cancels dials, closes stack and transport, joins flows, restores the
NetworkGuard, closes TUN, then joins TUN/stack workers. Done and Connect return
only after that sequence finishes. Normal TCP half-close is unchanged.
