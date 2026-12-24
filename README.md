# SSHIP

[![GitHub Workflow][1]](https://github.com/wencaiwulue/sship/actions)
[![Go Version][2]](https://github.com/wencaiwulue/sship/blob/master/go.mod)
[![Go Report][3]](https://goreportcard.com/report/github.com/wencaiwulue/sship)
[![GitHub License][4]](https://github.com/wencaiwulue/sship/blob/main/LICENSE)
[![Releases][5]](https://github.com/wencaiwulue/sship/releases)

[1]: https://img.shields.io/github/actions/workflow/status/wencaiwulue/sship/release.yml?logo=github

[2]: https://img.shields.io/github/go-mod/go-version/wencaiwulue/sship?logo=go

[3]: https://goreportcard.com/badge/github.com/wencaiwulue/sship?style=flat

[4]: https://img.shields.io/github/license/wencaiwulue/sship

[5]: https://img.shields.io/github/v/release/wencaiwulue/sship?logo=smartthings

[中文](README_ZH.md) | [English](README.md)

A safety virtual personal network over SSH and Gvisor

## Content

1. [QuickStart](./README.md#quickstart)
2. [Configuration](./README.md#configuration)
3. [Functions](./README.md#functions)
4. [Run as a systemd service](./README.md#run-as-a-systemd-service)
5. [Android](./README.md#android)
6. [Security](./README.md#security)
7. [Development and testing](./README.md#development-and-testing)
8. [Architecture](./README.md#architecture)
9. [Roadmap](./README.md#roadmap)

## QuickStart

### Install server(On ssh server)

SSH login to your ssh server

#### Download sship binary

Grab the latest release from
[releases](https://github.com/wencaiwulue/sship/releases/latest) and download
the archive for the server platform, for example for linux/amd64:

```shell
VERSION=<latest release tag>
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${VERSION}/sship_${VERSION}_linux_amd64.zip && unzip -d sship sship.zip && mv ./sship/bin/sship /usr/local/bin
```

#### Run server

```shell
nohup sship server &
```

Or with a config file (recommended, see [Configuration](./README.md#configuration)):

```shell
nohup sship server --config /etc/sship/server.yaml &
```

The server only listens on the loopback interface (`127.0.0.1:56788` by
default) and is reached through sshd's `direct-tcpip` forwarding, so the
security boundary is your SSH authentication — no extra port is exposed.

**Auto-install the server (CLI default).** When nothing is listening on the
remote loopback port, the CLI silently installs and starts the server over
SSH: it detects the remote OS/arch, downloads the release matching the client
version, verifies the shipped checksums, installs to `~/.local/bin` (no root
needed) and starts the server detached. Opt out with
`--install-server=false` (YAML: `install-server: false`). The Android app
keeps this behind a per-profile **"Install the server on the remote host if absent"** toggle
(off by default).

### Install client(On local computer)

Download from GitHub release
[release](https://github.com/wencaiwulue/sship/releases/latest)

```shell
➜  sship version
SSHVPN: CLI
    Version: v1.3.0+202612071530
    Release: v1.3.0
    Branch: HEAD
    Git commit: 459082458113b828a5d73c718be42631699b44b2
    Built time: 2026-12-07 15:30:00
    Built OS/Arch: linux/amd64
    Built Go version: go1.26
```

`Version` is the full build version: the release tag followed by the UTC
build time of the release (`vX.Y.Z+YYYYMMDDhhmm`). All assets of one release
(the CLI archives and the Android APK) carry the same full version. `Release`
is the tag alone, which `--install-server` uses to pick a server release.

### Check compatibility and upgrade the client

**Compatibility follows `X.Y`.** A client and a server share a protocol when
their major and minor versions match; the patch level and the build time may
differ. `v1.3.0` and `v1.3.9` are compatible, `v1.3.0` and `v1.4.0` are not.
Each connect compares the client with the server it reaches and logs a
warning when they are incompatible. It never blocks the connection and never
downloads or installs anything. A build without a formal version (such as a
development build) cannot be compared, so it skips the comparison and reports
the server as unknown instead of logging a warning.

To ask for the verdict explicitly, pass the same SSH flags as `sship client`:

```shell
➜  sship version --check --ssh-addr root@203.0.113.10:22 --ssh-keyfile ~/.ssh/id_rsa
Client: v1.3.0+202612071530
Server: v1.3.2+202612051000
Compatible
```

An incompatible server is reported with the two `X.Y` versions:

```text
Incompatible: major/minor versions differ (1.3 vs 1.2)
Upgrade the client and server to compatible versions.
```

`--check` only runs `sship version` on the server over SSH: no tunnel is
created and the server is not installed, changed or restarted. Its exit code
is `0` for compatible versions, `1` for a known incompatibility and `2` when
the result is unknown (the SSH connection failed, or either side reports no
formal version, such as a development build).

To upgrade the client, run `sship upgrade` on the local computer:

```shell
➜  sship upgrade --dry-run
Current: v1.3.0+202612071530
Target: v1.3.1+202612081000
Asset: sship_v1.3.1_linux_amd64.zip

➜  sship upgrade
Upgraded v1.3.0+202612071530 to v1.3.1+202612081000
```

- The target is the newest official stable release, or the release given by
  `--version vX.Y.Z`. Pre-releases are never selected.
- `--dry-run` prints the upgrade plan and downloads nothing.
- While the archive downloads, a terminal shows the progress on one line, for
  example `Downloading v1.3.1: 42% (3.1 MB / 7.4 MB)`. When the output is
  redirected to a file or read by a script, nothing is printed during the
  download.
- `upgrade` reads `release-metadata.json` from the release, downloads the
  archive for this OS/architecture and installs it only when its SHA-256
  matches the metadata. Metadata without a version or without the hash of the
  required asset is treated as incomplete and refused.
- A target that is not newer than the running version changes nothing, so
  `upgrade` never downgrades. If the install fails, the previous executable
  is restored and the error is reported. Restart `sship` to run the new version.
- Only the local executable is replaced: **`sship upgrade` never changes the
  remote server.** To upgrade the server, run `sship upgrade` on the server
  host and restart `sship server`. After a minor upgrade (the `Y` in `X.Y`
  changes), upgrade both sides.

## Configuration

Both the client and the server accept a YAML config file via `--config`.
Precedence: built-in defaults < YAML file < explicit command-line flags (flags
you did not pass explicitly do not override the file).

`examples/client.yaml`:

```yaml
ssh:
  addr: 203.0.113.10:22
  username: root
  keyfile: ~/.ssh/id_rsa    # password / gssapi-* 亦可

mode: global                # global | pac
pac: /etc/sship/proxy.pac  # 本地路径或 https URL，mode=pac 时必填
stack: dual                 # ipv4 | ipv6 | dual
peer-sharing: true          # register this client for reverse peer connections
extra-cidr:
  - 192.168.0.0/24
port: 56788                 # server 环回监听端口，与 server 约定
log-level: info
```

`examples/server.yaml`:

```yaml
listen-addr: 127.0.0.1:56788  # 只监听环回，经由 sshd 认证的转发连接可达
peer-address-pool: 198.19.0.0/16 # 客户端虚拟 IPv4 地址池
log-level: info
```

Notes:

- The **client** config contains SSH credentials in plain text — set its mode
  to `600`, and prefer `keyfile` or an ssh `config-alias` over passwords.
  The **server** config contains no secrets — keep it root-owned and world
  readable (`0644`); the systemd unit runs the server under a `DynamicUser`,
  which cannot read a `0600` file.
- Most config keys can equally be passed as CLI flags
  (`--ssh-addr`, `--mode`, `--pac`, `--stack`, `--extra-cidr`, `--port`, ...).
  Exceptions: `log-level` and `ssh.jump` are config-file only — there are no
  `--log-level` or `--ssh-jump` flags.

### A single port flag

`--tcp-port`/`--udp-port` are gone: TCP and UDP data now travel over the same
multiplexed channel, so there is only `--port` (default `56788`), which is the
server's loopback listen port and must match on both ends. The tunnel protocol
also changed with v1.1.0 (yamux + protocol byte + explicit UDP framing), so
**the client and the server must be the same version**; an old client works
with an old server, but not with a new one. "Same" means the same `X.Y`: any
`v1.3.z` client works with any `v1.3.z` server. Use
`sship version --check` to compare a client with its server (see
[Check compatibility and upgrade the client](#check-compatibility-and-upgrade-the-client)).

### CLI failure behavior

Invalid modes such as `--mode bogus` are rejected with an error; the client
does not silently fall back to global mode. If the tunnel dies, the CLI logs
`tunnel closed` and reconnects. When a reconnect fails for a transient reason,
for example because the network is still down after the computer woke from
sleep, the CLI keeps retrying: the wait doubles from 1 second to 16 seconds and
starts over whenever a connection is established again. Errors that cannot heal
by themselves, such as a rejected login, a wrong address or a server that is not
running, end the client at once with that error. Press Ctrl-C to stop retrying.

### Connectivity self-check

While connected, the client resolves `example.com` through the server every
60 seconds. It contacts only the server's own DNS resolver, over the tunnel,
and nothing else. When three checks in a row fail, the client reconnects once.
If name resolution still fails after that, the app shows “Connected to the
server, but name resolution through the tunnel fails” and the CLI logs the
same warning every five minutes. The warning clears by itself when resolution
works again. A tunnel that is closed or stuck is still detected by the tunnel
keepalive and reconnects as before.

## Functions

### Connect to remote ssh server network

```shell
➜  ~ sship client --ssh-addr xxx.xxx.xxx.xxx:22 --ssh-username root --ssh-password xxx
DEBU[0000] [sudo --preserve-env sship client --ssh-addr xxx.xxx.xxx.xxx:22 --ssh-username root --ssh-password xxx]
DEBU[0001] [tun] ifconfig utun9 inet 223.253.0.1/32 223.253.0.1 mtu 1500 up
DEBU[0001] [tun] ifconfig utun9 inet6 ::1 prefixlen 128 alias
DEBU[0001] [tun] route add -net xxx.xxx.xxx.xxx/32 -interface utun9
DEBU[0001] [tun] route add -net xxx.xxx.xxx.xxx/32 -interface utun9
DEBU[0001] [tun] 223.253.0.1: name: utun9, mtu: 1500, addrs: [223.253.0.1/32 fe80::bed0:74ff:fe4c:9790/64 ::1/128]
DEBU[0001] networksetup -getdnsservers Wi-Fi
DEBU[0001] networksetup -setdnsservers Wi-Fi xxx.xxx.xxx.xxx
INFO[0001] you can use VPN now~
...
```

Leave this terminal alone

```shell
➜  ~ curl www.google.com -L
<!doctype html><html itemscope="" itemtype="http://schema.org/WebPage" lang="en-SG"><head><meta content="text/html; charset=UTF-8" http-equiv="Content-Type"><meta content="/images/branding/googleg/1x/googleg_standard_color_128dp.png" itemprop="image"><title>Google</title><script nonce="KGbHmdii_0HKvWBmaQ_OAQ">...
```

The same connection works with a config file:

```shell
➜  ~ sship client --config /etc/sship/client.yaml
```

### PAC split routing

Instead of sending everything through the VPN, a PAC file decides per
destination whether to go DIRECT (local) or PROXY (through the tunnel):

```shell
➜  ~ sship client --config /etc/sship/client.yaml --mode pac --pac /etc/sship/proxy.pac
```

`--pac` accepts a local file path or an http(s) URL. See
[examples/proxy.pac](/examples/proxy.pac) for a starter file.

**Built-in rules:** `--mode pac` without `--pac` uses a bundled PAC that
bypasses local/private networks (loopback, RFC1918, link-local, CGNAT, ULA)
and proxies everything else. The bundled rules are the MIT-licensed
[ToyoDAdoubi/doubi](https://github.com/ToyoDAdoubi/doubi) `proxy.pac`
(IP-range based, matching the caveat below). An explicit `--pac` always wins.

**Caveat — IPs, not domains:** routing decisions see the destination *IP*
(DNS is resolved via the tunnel), so write IP-based rules in your PAC
(`isInNet`, ...). Domain-based rules (`shExpMatch` on `host`) only match when
the client resolves the name locally. A PAC that fails to load or parse at
startup aborts the client (no silent fallback to global mode); a single
failed decision at runtime sends that connection through the tunnel and logs
a warning.

### Automatic peer-to-peer localhost sharing

Peer sharing is **enabled by default** (`peer-sharing: true`). After the normal
VPN connection starts, each participating client automatically registers once
and receives one unique virtual IPv4 address. The default server pool is
`198.19.0.0/16` and can be changed with the server's `peer-address-pool`
setting. The CLI logs the assigned address; Android shows it as **Local peer
address** with a copy action.

Other clients connected to the same sship server can then reach any TCP or UDP
service on that client's loopback interface at `<peer-IP>:<port>`. Ports are not
mapped or rewritten: a service on `127.0.0.1:8080` is accessed as
`<peer-IP>:8080`. Services started after registration work immediately; there is
no per-service or per-port registration. Only that client's own
`127.0.0.1` services are exposed—this feature does **not** provide access to its
LAN, and it opens no public listening port.

Peer addresses are managed like DHCP leases. A client asks for the address it
used last and normally gets it back. If another peer holds that address, or it
is outside the pool, the server allocates a different free address and the
client keeps using the new one. When a client reconnects before the server has
released its previous session, the server checks whether the old session still
answers; if it does not, the address is handed over within a few seconds
instead of rejecting the client as a duplicate. If the old session still
answers, the reconnecting client is rejected with `duplicate_client` and can
use the reset peer address action to register again.

Each lease lasts five minutes and is renewed by the client halfway through. If
the server never confirms a renewal before the lease expires, the app reports
“peer address lease expired” and stops using the address. The VPN connection
itself is not affected. Reconnect, or reset the peer address, to recover.

**Trust model:** clients connected to the same server trust one another. Every
such client can access every TCP/UDP loopback port on a client with sharing
enabled; there is no user-level ACL or per-service authorization. Set
`--peer-sharing=false` (YAML: `peer-sharing: false`), or turn off Android's
**Let other devices reach this device through its local address** profile switch,
to disable inbound sharing. A client with sharing disabled can still access other clients
that share.

Every CLI client, including an outbound-only client with `peer-sharing: false`,
opens one **outbound** control subscription over its existing SSH/yamux session.
The server pushes a complete snapshot of all currently online sharing clients
when the subscription starts and after every sharing-client registration or
removal. No polling, inbound listener, or per-client pool route is involved. A
disabled-sharing client requests no address and starts no reverse-flow listener,
but still receives the same snapshots and can access sharing peers.

The CLI applies only complete, validated snapshots. It installs one exact `/32`
host route for each online peer, excludes its own address, and removes that
peer's route when the next snapshot omits it. It never installs
`198.19.0.0/16` (or another whole-pool route), and `--extra-cidr` is not needed.
The client-side `peer-address-pool` YAML key and `--peer-address-pool` flag have
been removed; only the server's setting remains, for address allocation. Custom
server pools therefore need no duplicate client configuration, including on
outbound-only clients.

A malformed or interrupted subscription discards partial data and removes routes
derived from that stream; reconnecting obtains a fresh full snapshot. If a host
route cannot be added or removed, peer routing remains **degraded** until the
latest snapshot can be applied. The route manager retries with exponential
backoff from 1 to 30 seconds until convergence or a newer snapshot, without
reconnecting or disrupting the ordinary VPN. Every failed attempt logs the exact
unsynced addresses and errors. A pre-existing route installed by another program
is reported as degraded, is never adopted or overwritten, and is not deleted on
peer removal or client Close. Closing the client cancels retries and removes
every host route it owns.

Android keeps its existing `0.0.0.0/0` full-tunnel route (and `::/0` when IPv6 is
enabled), consumes the same full snapshots, and does not add or remove individual
peer host routes. The profile's sharing switch still controls only whether local
loopback services are exposed.

The client saves its stable identity and preferred address per SSH server and
requests the same address after reconnecting or a server restart. If that
address is already held by another peer or is outside the configured pool, the
server assigns a different free address instead. The pool itself is still
validated when the server starts. Use `--reset-peer-lease` on the CLI to reset that server's client
identity and request a fresh address. On Android, **Reset address** clears
the profile's preferred address and reconnects to request a new one. The server
itself does not persist leases.

Peer addresses are IPv4-only in this version. A client accessing a peer must use
`stack: ipv4` or `stack: dual`; IPv6-only mode cannot access peer services. The
built-in PAC proxies the default pool. A custom PAC, on both CLI and Android,
must return `PROXY` for the server's configured peer pool (for example, an
`isInNet` rule for `198.19.0.0/255.255.0.0`); a `DIRECT` rule for that pool
bypasses the tunnel and breaks peer access even though the CLI's exact `/32`
route is present.

### Open local PC browser to visit web via SSH server network

### Multiple Protocol

- TCP
- UDP

### Cross-platform

- macOS
- Linux
- Windows
- Android (arm64 binary for [Termux](https://termux.dev); the sship Android
  app uses VpnService and does not require root)

## Run as a systemd service

Unit templates live in [deploy/](/deploy): `sship-server.service` (unprivileged,
`DynamicUser=yes`) and `sship-client.service` (needs `CAP_NET_ADMIN` for the
TUN device, hardened otherwise).

```shell
# on the server
sudo cp deploy/sship-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-server

# on the client
sudo cp deploy/sship-client.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-client
```

The templates expect the binary at `/usr/local/bin/sship` and the config at
`/etc/sship/*.yaml` (copy from [examples/](/examples)). Both units use
`Restart=on-failure`, and the client cleans up TUN/routes/DNS before exiting
non-zero, so restarts are safe.

On Linux the client rewrites `/etc/resolv.conf` to point DNS through the
tunnel — this is by design. The rewrite is atomic (temp file in `/etc` +
rename), so the client unit grants write access to the whole `/etc` directory
(`ReadWritePaths=/etc`) rather than the single file; everything else stays
read-only under `ProtectSystem=strict` + `ProtectHome`. The server config is
read by a `DynamicUser`, so keep `/etc/sship/server.yaml` root-owned and world
readable (`0644`).

## Android

The Android app supports arm64 devices running Android 8.0 (API 26) or later.
It uses Android's `VpnService` API to create the TUN interface and route traffic,
so **no root access is required**. Android displays a VPN consent dialog before
the first connection and keeps a foreground-service notification visible while
the tunnel is active.

The app has four pages — **Connect**, **Profiles**, **Logs** and **Settings** —
reached from the bar at the bottom. The interface text follows the device's
system language (English or Chinese). **Connect** shows the current profile, the
connection status, one main button, the problems that need the user, and the
local address with **Copy** and **Reset**. **Profiles** lists the server
profiles; each one opens an editor page with three groups, **Server**,
**Connection** and **Advanced**. **Logs** shows the engine messages. **Settings**
holds the app update, the saved log files, the always-on VPN entry and the
version.

**Per-app VPN exclusion:** the profile editor's **Excluded apps** picker lets
you choose installed apps whose traffic bypasses the VPN entirely (via
`VpnService.addDisallowedApplication`). Use it for banking/payment apps like
Alipay that detect the VPN interface and show a security warning — excluding
them makes those apps work normally without any PAC/IP rules.

**IP version per profile:** the profile editor has a stack selector — `dual`
(default), `ipv4 only`, `ipv6 only`. If a network's IPv6 path is broken
(e.g. dual-stack sites like Google/Bing hang while IPv4-only sites work),
switching the profile to **ipv4 only** routes just the IPv4 family through the
VPN and leaves the rest alone.

### Install and connect

1. Download `sship-app_<tag>.apk` from
   [Releases](https://github.com/wencaiwulue/sship/releases), allow installs
   from your browser or file manager when Android prompts, and install the APK.
   Only signed APKs are attached to releases.
2. Open **Profiles** and tap **New profile**. The editor opens as a page of its
   own: under **Server** enter the SSH server address as
   `host:port`, the username, the sship server port (default `56788`), and
   either a password or **Import key file**. Imported private keys are copied
   into app-private storage. **Connection** and **Advanced** hold the remaining
   options. Tap **Save** to keep the profile.
3. The new profile becomes the current one. Open **Connect** and tap
   **Connect**. Approve Android's **VPN connection request** consent dialog. The
   status changes to Connected
   and the persistent notification provides a **Disconnect** action.

A profile in **pac** mode accepts an imported PAC file (copied into app-private
storage) or an HTTPS URL. Use IP-based
rules: `DIRECT` connections bypass the tunnel (including local-network access),
while `PROXY` connections use the SSH server. The **Logs** page shows engine
messages for SSH dialing, tunnel setup, forwarding, and reconnect failures.
A first connection makes at most **five total attempts**. Fresh connects start
immediately; after a runtime drop, retries use exponential backoff from 1 to 16
seconds. Authentication failures, denied/revoked consent, refused connections,
and permanent configuration errors (invalid SSH/mode/PAC/key settings,
unresolvable hostnames, or loopback-only remote DNS) stop immediately. Other
transient failures end a first connection in Failed after the fifth attempt,
for manual retry. On Android a reconnect is retried until it succeeds or the
user taps Disconnect; only the first connection gives up after five attempts.

**Saved log files.** The app also writes its log to files in its private
storage, so events from hours ago can still be exported. Up to three files of
2 MB each are kept. On the **Settings** page, under **Saved log files**, tap
the **Saved log files** row to send all of them through the system share sheet,
or tap a single file to share just that one; each file also has a **Delete**
action. The log never contains passwords or key contents, but
it does contain the server address, the SSH host key fingerprint and the
assigned peer addresses. The files
are removed when the app is uninstalled.

SSH passwords and imported keys are stored in app-private storage, not in a
hardware-backed keystore. Anyone who gains access to that data on an unlocked
or compromised device can recover the credentials; this is the same general
credential-at-rest exposure as the CLI's plaintext `0600` YAML file, not a
defense against device compromise. Android cloud backup and device-to-device
transfer are disabled for the entire app (`android:allowBackup="false"`), so
profiles, passwords, PAC files, and private keys are never copied by those
mechanisms.

For release validation on a real device, follow the
[Android smoke checklist](docs/android-smoke-checklist.md).

### Update the app

On the **Settings** page, tap **Check for updates**. The app compares its
version with the newest official stable release and shows the result on the
same row. When an update is available, the row's button reads **Download and
install**. While the app downloads it, the row shows the progress, for
example "Downloading… 42%", and a progress bar; the button then becomes
**Install update**. A failed check or download can be repeated with **Retry**.

The update is verified before Android sees it: the APK is downloaded into the
app's private cache, its SHA-256 must match the release's
`release-metadata.json`, and its signing certificate must match the installed
app. A file that fails either check is deleted and never offered to the
installer. Because the signature must match, an app installed from any source
other than the official signed release cannot update itself this way.

Installing still goes through the Android system installer: the app warns
that the install interrupts the VPN connection, and Android asks for your
confirmation. The first time, Android requires you to allow **sship** to
install unknown apps in Settings; tap **Install update** afterwards. If you
cancel, or the installer cannot start, the current app is unchanged and the
downloaded file is removed.

**The app update only replaces the app. It never upgrades the remote server.**
The app's version is the release tag plus the build time
(`<tag>+<UTC build time>`), e.g. `v1.3.0+202612071530`; the server
auto-install uses the tag part (`v1.3.0`) as before.

### Build and sign a release APK

Contributors need Go 1.26, Java 17, Gradle 8.12, and an Android SDK with NDK.
The `go.mod` tool directives pin gomobile and gobind. Put the pinned gobind on
`PATH`, then build the AAR plus debug and release APKs:

```shell
mkdir -p "$(go env GOPATH)/bin"
go build -o "$(go env GOPATH)/bin/gobind" golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"
make android
```

To produce an installable release APK locally, place your keystore at
`android/release.keystore` and create `android/keystore.properties`:

```properties
storeFile=release.keystore
storePassword=<keystore password>
keyAlias=<key alias>
keyPassword=<key password>
```

Both signing files are gitignored. With that file present, `make android`
produces the signed
`android/app/build/outputs/apk/release/app-release.apk`. Without it, the output
is `app-release-unsigned.apk`, which is a build-check artifact and **cannot be
installed**.

For CI signing, configure these four repository secrets: `ANDROID_KEYSTORE`
(base64-encoded keystore), `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`,
and `ANDROID_KEY_PASSWORD`. The Android workflow signs when the keystore secret
is present. The release-upload workflow names a signed APK
`sship-app_<tag>.apk`; if signing secrets are absent, it logs a notice and skips
the upload rather than shipping an unsigned, non-installable artifact. Because
`release-metadata.json` must list the APK and every CLI archive, that release
then gets no `release-metadata.json` and the updaters report it as unavailable.

## Security

### SSH host-key verification

The CLI checks the server key against `~/.ssh/known_hosts` by default. Set
`--known-hosts-path` (YAML: `known-hosts-path`) to use another file. If the
host is already listed, a changed key is a fatal error and the connection is
refused. If the host is not listed, v1.2 accepts it for compatibility but logs
a warning containing its SHA256 fingerprint. To pin an unknown host, verify
that fingerprint through a trusted channel, then add the host with
`ssh-keyscan` (for example, `ssh-keyscan -p 22 example.com >> ~/.ssh/known_hosts`).

`--insecure-skip-host-key-check` (YAML:
`insecure-skip-host-key-check: true`) restores the legacy accept-anything
behavior. This disables protection against server impersonation and should only
be used when you understand the risk.

The Android app uses per-profile trust on first use (TOFU): after the first
successful connection it stores the server's SHA256 fingerprint in the profile,
and later connections must present the same key. A changed key fails with a
"host key changed" error. If the server key was replaced intentionally, open
**Profiles → Edit**, tap **Clear**, save, and reconnect to trust
the new key. As with any TOFU system, make the first connection on a trusted
network or verify the displayed fingerprint independently.

### IPv6 capability probe (privacy note)

On every connect the engine probes the server's IPv6 capability by opening a
short TCP connection from the server to two public DNS providers
(`[2001:4860:4860::8888]:443` Google, `[2606:4700:4700::1111]:443`
Cloudflare) through the SSH connection. This is the standard connectivity
check and is what makes dual-stack sessions fall back to IPv4-only when the
server has no IPv6. It means the server's IP is visible to those two public
services on each connect; no user traffic is sent to them.

## Development and testing

```shell
go test ./...    # unit tests
make test-e2e    # tier-A e2e: docker-compose (sshd + httpbin), no root needed
```

The Docker scenario suite is split into four independently runnable groups.
Build the fault-instrumented binary once, then run the groups sequentially:
they use fixed Compose subnets and must not share those networks concurrently.

```shell
make build-e2e
./e2e/run-scenarios.sh protocol-network
./e2e/run-scenarios.sh failure-reconnect
./e2e/run-scenarios.sh lifecycle-cleanup
./e2e/run-scenarios.sh peer-tunneling
```

Each scenario writes sanitized logs, cleanup evidence, diagnostics and
`result.json` under `e2e/artifacts/<group>/<scenario>/`. A result is `PASS` on
success, `FAIL` for an assertion, cleanup, artifact or other unexpected error,
`INFRA` when bounded Docker/registry setup exits with status 90, or `TIMEOUT`
when the scenario wrapper exits with status 124. The default per-scenario
timeout is 120 seconds (`E2E_SCENARIO_TIMEOUT` overrides it). The runner keeps
executing later scenarios, then exits non-zero if any result is not `PASS`.

GitHub Actions runs the same four groups as separate `e2e-scenarios` checks.
Each check has a 20-minute job limit and wraps its group in a 900-second
timeout; on expiry the wrapper sends SIGQUIT, then SIGTERM, then SIGKILL to the
process group so diagnostics can be flushed before termination. The workflow
preserves the wrapped exit status through `tee` and uploads one seven-day
artifact per group on success or failure, including `build.log`, `group.log`
and the per-scenario results. These Docker checks do not build or verify the
Android app: `.github/workflows/android.yml` remains the separate Android CI
gate, with real-device validation described above.

Tier-B smoke test (`make smoke-test`) runs the real client with a TUN device
and routes real traffic through the tunnel. It needs `sudo` and a real SSH
server:

```shell
SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_PASSWORD=xxx make smoke-test
# or: SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_KEYFILE=~/.ssh/id_rsa make smoke-test
```

Caveat: the test asserts that the public egress IP changes once the tunnel is
up. That assertion can false-negative when the test machine and the SSH server
share the same public egress IP (e.g. both behind the same NAT/office exit) —
the tunnel works, but the IP does not change.

`make smoke-linux` is the automated Linux variant: it runs the same kind of
real-client test inside a privileged docker container that gets a real kernel
TUN device (`/dev/net/tun`), so the Linux TUN/route/resolv.conf code paths are
exercised in CI without a physical Linux host. Its two-client phase also checks
automatic peer registration, dynamically started TCP and UDP loopback services,
address reuse after restart, and 20 offline/online cycles. At every churn step it
requires exact peer `/32` presence or removal, forbids the pool route, and checks
that routes do not accumulate. Disabled sharing retains outbound access while
rejecting inbound access; the final phase checks that peer routes, SSH sessions,
and test service processes/listeners are gone. `make smoke-test` above remains
the way to validate against a real external SSH server.

## Architecture

Architecture can be found [here](/docs/en/Architecture.md).

## Roadmap

- Android arm64 binaries and the no-root VpnService-based app ship with
  releases ([issue #15](https://github.com/wencaiwulue/sship/issues/15)); see
  [Android](#android) above.
- Transport optimizations on top of yamux: stream pooling and stream
  priorities.
