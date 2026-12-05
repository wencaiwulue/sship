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

### Automatic peer sharing (reverse flows)

Peer sharing adds client-to-client TCP/UDP flows without another public listener
or per-service registration. Each sharing client opens one `ProtoControl`
registration stream over its existing outbound SSH/yamux session. The server
assigns one IPv4 address per client from `peer-address-pool`; the client's
PeerRegistration and LeaseStore retain its identity and preferred address for
reconnection. The normal TUN address and ordinary forward protocol framing are
unchanged.

The CLI adds its client-side `peer-address-pool` (default `198.18.0.0/16`) to
the initial TUN routes. Successful registration installs/replaces the route
with the authoritative pool in the server response. Outbound-only clients do
not receive that response, so a custom server pool must also be configured on
those clients. Android retains its existing `0.0.0.0/0` full-tunnel route.

```text
Server
├── PeerRegistry actor   sole owner of virtual IP -> session leases
├── PeerSession actor    one accepted SSH/yamux transport per client
└── Relay actor          one client-to-client TCP/UDP flow

Sharing client
├── PeerRegistration     one registration and preferred-address recovery
├── LeaseStore           local client identity and preferred address
└── ReverseHost actor    accepts reverse streams; dials only 127.0.0.1:port
```

PeerRegistry validates, allocates, restores, and revokes leases and is the only
component that modifies the address-to-session mapping. PeerSession separates
registration streams from ordinary flows and unregisters its lease when the
session closes. For a pool destination, it asks Registry for the target session;
an absent lease is rejected and never falls back to ordinary server egress.

For each peer flow, Relay opens a reverse stream on the target's existing
outbound yamux session, rewrites the destination to the same port on
`127.0.0.1`, and pipes both directions. On the target, ReverseHost accepts only
TCP/UDP and a valid `127.0.0.1` destination, then dials the loopback service
directly without reinjecting packets into its gVisor stack. Thus services started
after registration need no further registration, ports stay unchanged, and LAN
or non-loopback destinations are rejected.

All clients connected to one server share the same trust domain; there is no
user-level ACL. Closing a registration/session revokes its lease and associated
relays. Relay and ReverseHost shutdown closes their streams and joins their copy
workers; normal TCP half-close and UDP framing/idle behavior are preserved.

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
