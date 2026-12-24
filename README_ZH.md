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

## 内容

1. [快速开始](./README_ZH.md#快速开始)
2. [配置文件](./README_ZH.md#配置文件)
3. [功能](./README_ZH.md#功能)
4. [以 systemd 服务运行](./README_ZH.md#以-systemd-服务运行)
5. [Android](./README_ZH.md#android)
6. [安全性](./README_ZH.md#安全性)
7. [开发与测试](./README_ZH.md#开发与测试)
8. [架构](./README_ZH.md#架构)
9. [Roadmap](./README_ZH.md#roadmap)

## 快速开始

### 安装 server（在 ssh server 上）

SSH 登录到 ssh server 上

#### 下载 sship 二进制

从最新
[发布页](https://github.com/wencaiwulue/sship/releases/latest)
下载对应平台的压缩包，例如 linux/amd64：

```shell
VERSION=<最新 release tag>
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${VERSION}/sship_${VERSION}_linux_amd64.zip && unzip -d sship sship.zip && mv ./sship/bin/sship /usr/local/bin
```

#### 运行 server

```shell
nohup sship server &
```

或者使用配置文件（推荐，见[配置文件](./README_ZH.md#配置文件)）：

```shell
nohup sship server --config /etc/sship/server.yaml &
```

server 只监听环回地址（默认 `127.0.0.1:56788`），经由 sshd 的
`direct-tcpip` 转发访问，因此安全边界就是 SSH 认证 —— 不会额外暴露端口。

**自动安装服务端（CLI 默认开启）。** 当远端环回端口没有服务监听时，CLI 会
静默地通过 SSH 安装并启动服务端：探测远端 OS/架构、下载与客户端同版本的
release、校验随包 checksum、安装到 `~/.local/bin`（无需 root）并后台启动。
可用 `--install-server=false`（YAML：`install-server: false`）关闭。
Android App 则通过每个配置的 **"Install the server on the remote host if absent"** 开关控制
（默认关闭）。

### 安装 client（在本地电脑上）

从 Github 下载
[下载](https://github.com/wencaiwulue/sship/releases/latest)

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

`Version` 是完整构建版本：release tag 加上该 release 的 UTC 构建时间
（`vX.Y.Z+YYYYMMDDhhmm`）。同一个 release 的所有产物（CLI 压缩包与
Android APK）携带相同的完整版本。`Release` 是单独的 tag，
`--install-server` 用它选择要安装的 server 版本。

### 检查兼容性并升级客户端

**兼容性以 `X.Y` 为准。** 客户端与服务端的主、次版本号相同即兼容，修订号和
构建时间可以不同。`v1.3.0` 与 `v1.3.9` 兼容，`v1.3.0` 与 `v1.4.0` 不兼容。
每次连接时客户端都会与所连的服务端比较版本，不兼容时记录一条警告日志；
该检查不会阻断连接，也不会下载或安装任何东西。没有正式版本号的构建（例如
开发构建）无法比较，因此会跳过比较并报告服务端版本未知，而不会记录警告。

要显式查看结论，传入与 `sship client` 相同的 SSH 参数：

```shell
➜  sship version --check --ssh-addr root@203.0.113.10:22 --ssh-keyfile ~/.ssh/id_rsa
Client: v1.3.0+202612071530
Server: v1.3.2+202612051000
Compatible
```

服务端不兼容时会给出双方的 `X.Y` 版本：

```text
Incompatible: major/minor versions differ (1.3 vs 1.2)
Upgrade the client and server to compatible versions.
```

`--check` 只是通过 SSH 在服务端执行 `sship version`：不建立隧道，也不会
安装、修改或重启服务端。退出码为 `0` 表示兼容，`1` 表示明确不兼容，`2` 表示
无法判断（SSH 连接失败，或任一端没有正式版本，例如开发构建）。

升级客户端请在本地电脑上执行 `sship upgrade`：

```shell
➜  sship upgrade --dry-run
Current: v1.3.0+202612071530
Target: v1.3.1+202612081000
Asset: sship_v1.3.1_linux_amd64.zip

➜  sship upgrade
Upgraded v1.3.0+202612071530 to v1.3.1+202612081000
```

- 目标默认是最新的官方稳定版，也可以用 `--version vX.Y.Z` 指定；预发布版
  永远不会被选中。
- `--dry-run` 只打印升级计划，不下载任何文件。
- 下载压缩包期间，终端会在一行内显示进度，例如
  `Downloading v1.3.1: 42% (3.1 MB / 7.4 MB)`。输出被重定向到文件或被脚本读取时，
  下载期间不打印任何内容。
- `upgrade` 读取该 release 的 `release-metadata.json`，下载对应
  操作系统/架构的压缩包，只有当其 SHA-256 与元数据一致时才会安装。缺少
  版本号、或缺少所需产物哈希的元数据被视为不完整，会被拒绝。
- 目标版本不比当前版本新时什么也不做，因此 `upgrade` 永远不会降级。安装
  失败时会恢复原来的可执行文件并报告错误。升级后需重启 `sship` 才会运行
  新版本。
- 升级只替换本地可执行文件：**`sship upgrade` 不会修改远端服务端。** 要升级
  服务端，请在服务端主机上执行 `sship upgrade`，然后重启 `sship server`。
  次版本升级（`X.Y` 中的 `Y` 变化）后，两端都需要升级。

## 配置文件

client 与 server 都支持通过 `--config` 传入 YAML 配置文件。
优先级：内置默认值 < YAML 文件 < 显式命令行参数（未显式传入的 flag
不会覆盖文件值）。

`examples/client.yaml`：

```yaml
ssh:
  addr: 203.0.113.10:22
  username: root
  keyfile: ~/.ssh/id_rsa    # password / gssapi-* 亦可

mode: global                # global | pac
pac: /etc/sship/proxy.pac  # 本地路径或 https URL，mode=pac 时必填
stack: dual                 # ipv4 | ipv6 | dual
peer-sharing: true          # 注册本客户端，允许同 server 客户端反向访问
extra-cidr:
  - 192.168.0.0/24
port: 56788                 # server 环回监听端口，与 server 约定
log-level: info
```

`examples/server.yaml`：

```yaml
listen-addr: 127.0.0.1:56788  # 只监听环回，经由 sshd 认证的转发连接可达
peer-address-pool: 198.19.0.0/16 # 客户端虚拟 IPv4 地址池
log-level: info
```

注意：

- **客户端**配置文件中凭据为明文 —— 请将其权限设为 `600`，并优先使用
  `keyfile` 或 ssh 的 `config-alias` 而非密码。**服务端**配置不含任何机密 ——
  保持 root 所有、其他用户可读（`0644`）即可；systemd unit 以 `DynamicUser`
  运行 server，读不了 `0600` 的文件。
- 绝大多数配置键同样可以以命令行参数传入
  （`--ssh-addr`、`--mode`、`--pac`、`--stack`、`--extra-cidr`、`--port` 等）。
  例外：`log-level` 与 `ssh.jump` 仅支持配置文件 —— 没有
  `--log-level` / `--ssh-jump` 这样的 flag。

### 单一端口参数

`--tcp-port`/`--udp-port` 已移除：TCP 与 UDP 数据合并走同一条多路复用通道，
只需 `--port`（默认 `56788`），即 server 的环回监听端口，两端必须一致。
v1.1.0 起隧道协议也发生变化（yamux + 协议字节 + 显式 UDP 分帧），因此
**客户端与服务端必须同版本**；旧版客户端配旧版服务端仍可用，但不能与新版混用。
"同版本"指 `X.Y` 相同：任意 `v1.3.z` 客户端都可与任意 `v1.3.z` 服务端配合
使用。可用 `sship version --check` 比较客户端与其服务端（见
[检查兼容性并升级客户端](#检查兼容性并升级客户端)）。

### CLI 故障行为

`--mode bogus` 等无效 mode 会报错，客户端不会悄悄回退到 global 模式。隧道断开时，CLI
记录 `tunnel closed` 并重连。如果重连因为临时性故障失败，例如电脑唤醒后网络尚未恢复，CLI 会一直
重试：等待时间从 1 秒开始逐次加倍，最长 16 秒；连接建立后再次断开时，等待时间重新从 1 秒开始。
无法自行恢复的错误，例如登录被拒绝、地址错误或服务器没有运行，会让客户端立即退出并报告原因。
按 Ctrl-C 可以停止重试。

### 连通性自检

连接期间，客户端每 60 秒通过服务器解析一次 `example.com`。它只通过隧道访问服务器自己的 DNS
服务器，不联系其他任何地址。连续 3 次失败时，客户端自动重连一次；重连后仍然无法解析，应用会显示
英文提示 “Connected to the server, but name resolution through the tunnel fails”（意思是：已连接到服务器，
但无法通过隧道解析域名），命令行则每 5 分钟在日志里输出一次同样的警告。解析恢复后提示
自动消失。隧道断开或卡住仍由隧道心跳检测，并按原有方式重连。

## 功能

### 连接到远程 SSH server 的网络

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

不要关闭这个终端，保持它一直运行，新开一个终端，尝试 ```curl www.google.com -L```

```shell
➜  ~ curl www.google.com -L
<!doctype html><html itemscope="" itemtype="http://schema.org/WebPage" lang="en-SG"><head><meta content="text/html; charset=UTF-8" http-equiv="Content-Type"><meta content="/images/branding/googleg/1x/googleg_standard_color_128dp.png" itemprop="image"><title>Google</title><script nonce="KGbHmdii_0HKvWBmaQ_OAQ">...
```

同样可以使用配置文件：

```shell
➜  ~ sship client --config /etc/sship/client.yaml
```

### PAC 分流

不把所有流量都送进 VPN，而是由 PAC 文件按目标逐条决定：DIRECT
（本机直连）还是 PROXY（走隧道）：

```shell
➜  ~ sship client --config /etc/sship/client.yaml --mode pac --pac /etc/sship/proxy.pac
```

`--pac` 接受本地文件路径或 http(s) URL。示例见
[examples/proxy.pac](/examples/proxy.pac)。

**内置规则：** `--mode pac` 不给 `--pac` 时使用内置 PAC —— 回环、RFC1918 私有网段、
链路本地、CGNAT、ULA 走直连，其余走隧道。内置规则来自 MIT 许可的
[ToyoDAdoubi/doubi](https://github.com/ToyoDAdoubi/doubi) `proxy.pac`（按 IP 网段判定，
与下面的注意点一致）。显式 `--pac` 永远优先。

**注意 —— 按 IP 而非域名：** 分流判定输入是目标 *IP*（DNS 经由隧道解析），
因此 PAC 规则应按 IP 书写（`isInNet` 等）。域名规则（对 `host` 做
`shExpMatch`）仅在客户端本地完成解析时才会命中。PAC 启动时加载或解析失败
会直接报错退出（不静默回退全局模式）；运行中单次判定失败时该连接走隧道
并记 warning。

### 客户端间自动共享 localhost 服务

客户端间共享**默认开启**（`peer-sharing: true`）。正常 VPN 连接启动后，每个
参与共享的客户端自动注册一次，并获得一个唯一的虚拟 IPv4 地址。server 默认地址池为
`198.19.0.0/16`，可通过服务端 `peer-address-pool` 修改。CLI 会打印分配到的地址；
Android 在 **Local peer address** 中显示地址并提供复制操作。

连接到同一 sship server 的其他客户端可通过 `<对端虚拟IP>:<端口>` 访问该客户端
环回接口上的任意 TCP/UDP 服务。端口不做映射或改写：监听 `127.0.0.1:8080` 的服务，
通过对端地址的 `8080` 端口访问。注册完成后新启动的服务立即可用，不需要逐服务或
逐端口再次注册。只暴露该客户端自己的 `127.0.0.1` 服务，**不能**借此访问其 LAN
中的其他主机，也不会新增公网监听端口。

peer 地址按租约管理，方式类似 DHCP。客户端会请求上次使用的地址，通常可以拿回。如果该地址已被其他
peer 占用或不在地址池内，服务器会分配另一个空闲地址，客户端随之改用新地址。客户端在服务器尚未释放
其旧会话时重连，服务器会先探测旧会话是否仍然回应；旧会话不回应时，地址会在几秒内交给新会话，而不会
把客户端当作重复客户端拒绝。如果旧会话仍然回应，重连的客户端会以 `duplicate_client` 被拒绝，
可以使用重置 peer 地址操作重新申请。

每份租约有效期为 5 分钟，客户端在有效期过半时续租。如果直到有效期结束服务器都没有确认续租，应用会
提示 peer 地址租约已过期（错误码 `lease_expired`）并停止使用该地址，VPN 连接本身不受影响。手动断开重连或重置 peer 地址即可恢复。

**信任模型：** 连接到同一 server 的客户端彼此互信。任何此类客户端都能访问已开启
共享客户端的所有 TCP/UDP 环回端口；不提供用户级 ACL 或逐服务授权。可设置
`--peer-sharing=false`（YAML：`peer-sharing: false`），或关闭 Android profile 中的
**Let other devices reach this device through its local address**
开关来禁止反向访问本机。关闭共享的
客户端仍可访问其他已共享的客户端。

每个 CLI 客户端（包括 `peer-sharing: false` 的仅出站客户端）都会通过已有
SSH/yamux session 建立一条**出站**控制订阅。server 在订阅建立时以及每次共享客户端
注册或注销后，推送当前所有在线共享客户端的完整快照。无需轮询、入站监听或整池路由。
关闭共享的客户端不申请地址、不启动反向流监听，但仍接收相同快照并可访问其他共享客户端。

CLI 只应用完整且通过校验的快照：为每个在线对端安装一条精确的 `/32` host route，
排除自己的地址，并在后续快照不再包含某对端时删除其路由。CLI 绝不安装
`198.19.0.0/16` 或其他整池路由，也无需配置 `--extra-cidr`。客户端的
`peer-address-pool` YAML 键和 `--peer-address-pool` 参数已删除；只有 server 保留该配置，
用于分配地址。因此 server 使用自定义池时，客户端（包括仅出站客户端）无需重复配置地址池。

订阅数据非法或中断时，客户端丢弃未完成的数据并清除由该订阅安装的路由；重连后通过新的
完整快照恢复。如果 host route 添加或删除失败，对端路由保持 **degraded** 状态，直到最新
快照可以完整应用。路由管理器按 1 至 30 秒的指数退避持续重试，直到收敛或收到更新的
快照；此过程不会重连或中断普通 VPN。每次失败都会记录尚未同步的具体地址和错误。其他程序预先安装的
路由会显示为 degraded，绝不会被覆盖或接管，对端下线及客户端 Close 时也不会删除它。客户端关闭时取消
重试并删除自己拥有的全部 host route。

Android 保持现有 `0.0.0.0/0` 全隧道路由（启用 IPv6 时还包括 `::/0`），接收并处理相同的
完整快照，但不增删单独的对端 host route。profile 的共享开关仍只控制是否暴露本机环回服务。

客户端按 SSH server 保存稳定身份和首选地址，在重连或 server 重启后请求原地址。
如果该地址已被其他 peer 占用或不在当前地址池内，服务器会改为分配另一个空闲地址。
地址池本身仍在服务器启动时校验。CLI 使用
`--reset-peer-lease` 重置当前 server 对应的客户端身份并申请新地址；Android 使用
**Reset address** 清除该 profile 的首选地址并重新连接申请。server 自身不持久化租约。

本版本的对端地址仅支持 IPv4。访问方客户端必须使用 `stack: ipv4` 或 `stack: dual`；
IPv6-only 模式不能访问对端服务。内置 PAC 默认让默认地址池走隧道。CLI 和 Android 的自定义
PAC 都必须让 server 配置的对端地址池返回 `PROXY`（例如针对
`198.19.0.0/255.255.0.0` 使用 `isInNet` 规则）；若该地址池命中 `DIRECT`，即使 CLI 的精确
`/32` 路由存在，流量仍会绕过隧道，导致对端访问失败。

### 打开本地浏览器，然后电脑上所有的流量都是通过 SSH server 访问的

### 支持多种协议

- TCP
- UDP

### 跨平台

- macOS
- Linux
- Windows
- Android（arm64 二进制可用于 [Termux](https://termux.dev)；sship Android
  App 使用 VpnService，无需 root）

## 以 systemd 服务运行

服务模板位于 [deploy/](/deploy)：`sship-server.service`（完全无特权，
`DynamicUser=yes`）与 `sship-client.service`（TUN 设备需要
`CAP_NET_ADMIN`，其余做了加固）。

```shell
# 在 server 上
sudo cp deploy/sship-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-server

# 在 client 上
sudo cp deploy/sship-client.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sship-client
```

模板假定二进制位于 `/usr/local/bin/sship`，配置位于
`/etc/sship/*.yaml`（从 [examples/](/examples) 复制）。两个 unit 均为
`Restart=on-failure`，client 在非零码退出前会清理 TUN/路由/DNS，重启是安全的。

Linux 上 client 会改写 `/etc/resolv.conf`，把 DNS 指向隧道 —— 这是有意为之。
改写采用原子方式（在 `/etc` 下写临时文件再 rename），因此 client unit 放行的
是整个 `/etc` 目录（`ReadWritePaths=/etc`），而不是单个文件；在
`ProtectSystem=strict` + `ProtectHome` 加固下其余路径仍然只读。server 配置由
`DynamicUser` 读取，因此 `/etc/sship/server.yaml` 需保持 root 所有、其他用户
可读（`0644`）。

## Android

Android App 支持运行 Android 8.0（API 26）或更高版本的 arm64 设备。
它通过 Android 的 `VpnService` API 创建 TUN 接口并接管路由，因此**无需
root**。首次连接前 Android 会显示 VPN 授权对话框；隧道运行期间会常驻前台
服务通知。

App 有四个页面：**Connect**、**Profiles**、**Logs** 和 **Settings**，通过底部的
导航栏切换。界面文字跟随设备的系统语言（中文或英文）。**Connect** 显示当前
配置、连接状态、一个主按钮、需要用户处理的问题，以及带有 **Copy** 和 **Reset**
的本机地址。**Profiles** 列出所有服务器配置；点击一个配置会进入独立的编辑页面，
分为 **Server**、**Connection** 和 **Advanced** 三组。**Logs** 显示引擎日志。
**Settings** 包含应用更新、已保存的日志文件、Always-on VPN 入口和版本号。

**按应用排除**：配置编辑器的 **Excluded apps** 选择器可以勾选已安装应用，
被排除的应用流量完全不经过 VPN（通过 `addDisallowedApplication`）。用于支付宝等
会检测 VPN 接口并弹出风险提示的金融类应用 —— 排除后它们恢复正常，不需要任何
PAC/IP 规则。

**每个配置的 IP 版本选择**：配置编辑器里有版本选择 —— `dual`（默认）、
`ipv4 only`、`ipv6 only`。如果网络的 IPv6 路径有问题（例如谷歌/必应这类双栈站点
打不开而纯 IPv4 站点正常），把该配置切到 **ipv4 only** 即可让 IPv4 走 VPN、
其余流量不受影响。

### 安装与连接

1. 从[发布页](https://github.com/wencaiwulue/sship/releases)下载
   `sship-app_<tag>.apk`，在 Android 提示时允许浏览器或文件管理器安装未知
   来源应用，然后安装 APK。发布页只上传已签名的 APK。
2. 打开 **Profiles** 并点击 **New profile**。编辑器是独立的页面：在 **Server**
   组以 `host:port` 格式填写 SSH 服务器地址、
   用户名和 sship 服务器端口（默认 `56788`），并填写密码或点击
   **Import key file** 导入私钥。导入的私钥会复制到 App 私有存储。其余选项在
   **Connection** 和 **Advanced** 组中。点击 **Save** 保存该配置。
3. 新建的配置即为当前配置。打开 **Connect** 并点击 **Connect**。在 Android 弹出的
   **VPN 连接请求**授权对话框中确认。状态变为 Connected 后，常驻通知中可点击
   **Disconnect** 断开连接。

配置的 **pac** 模式支持导入 PAC 文件（复制到 App 私有存储）或 HTTPS URL。请使用基于 IP 的规则：
`DIRECT` 连接绕过隧道（包括访问局域网），`PROXY` 连接经 SSH 服务器出口。
**Logs** 页面显示 SSH 拨号、隧道建立、转发及重连失败等引擎日志。
首次连接最多尝试 **五次（含首次）**。主动发起连接时立即开始；运行中
断线后的重试采用 1 至 16 秒的指数退避。认证失败、拒绝或撤销 VPN 授权、连接
被拒绝，以及永久配置错误（SSH/mode/PAC/密钥设置无效、主机名无法解析、远端
DNS 仅有环回地址）会立即停止。其他临时故障会让首次连接在第五次失败后显示
Failed，等待手动重试。在 Android 上，重连会一直重试，直到成功或用户点击
**Disconnect**；只有首次连接会在五次尝试后放弃。

**日志文件。** 应用还会把日志持续写入自己的私有目录，因此几个小时之前的记录仍然可以导出。最多保留 3 个
文件，每个不超过 2 MB。在 **Settings** 页面的 **Saved log files** 组中，点击 **Saved log files**
一行可以通过系统分享面板把它们全部发出去，点击单个文件则只分享该文件；每个文件还有 **Delete** 操作。日志不包含
密码和密钥内容，但包含服务器地址、SSH 主机密钥指纹和分配到的 peer 地址。卸载应用时这些文件会被删除。

SSH 密码和导入的私钥保存在 App 私有存储中，而不是硬件支持的密钥库。能够
在已解锁或已被入侵的设备上读取这些数据的人，可以恢复凭据；这与 CLI 明文
`0600` YAML 文件的静态凭据暴露属于同一类别，不能抵御设备失陷。整个 App 均
禁用 Android 云备份和设备间迁移（`android:allowBackup="false"`），因此配置、
密码、PAC 文件和私钥绝不会通过这些机制被复制。

真机发布验证请按
[Android 冒烟检查清单](docs/android-smoke-checklist.md)执行。

### 手动更新 App

在 **Settings** 页面点击 **Check for updates**。App 会把自身版本与最新的
官方稳定版比较，并在同一行显示结果。有新版本时，该行的按钮变为
**Download and install**。下载期间，这一行显示进度（例如 "Downloading… 42%"）
和一条进度条；下载完成后按钮变为 **Install update**。检查或下载失败时，
可以点击 **Retry** 重试。

更新包在交给 Android 之前会先校验：APK 下载到 App 私有缓存，其 SHA-256
必须与 release 的 `release-metadata.json` 一致，签名证书也必须与已安装的
App 一致。任何一项不符的文件都会被删除，绝不会交给安装器。由于签名必须
一致，通过官方签名 release 之外的来源安装的 App 无法以这种方式自更新。

安装仍然经由 Android 系统安装器：App 会提示安装会中断 VPN 连接，随后由
Android 请求你确认。首次使用时，Android 要求你在设置中允许 **sship** 安装
未知来源应用；允许后回到 App 点击 **Install update**。如果取消，或安装器
无法启动，当前 App 保持不变，已下载的文件会被删除。

**App 更新只替换 App 本身，绝不会升级远端服务端。** App 的版本号是
release tag 加构建时间（`<tag>+<UTC 构建时间>`），例如
`v1.3.0+202612071530`；服务端自动安装与之前一样只使用其中的 tag
（`v1.3.0`）。

### 构建并签名 release APK

贡献者需要 Go 1.26、Java 17、Gradle 8.12，以及带 NDK 的 Android SDK。
`go.mod` 的 tool 指令固定了 gomobile 与 gobind 版本。先将固定版本的 gobind
放入 `PATH`，再构建 AAR 以及 debug、release APK：

```shell
mkdir -p "$(go env GOPATH)/bin"
go build -o "$(go env GOPATH)/bin/gobind" golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"
make android
```

要在本地生成可安装的 release APK，请将密钥库放在
`android/release.keystore`，并创建 `android/keystore.properties`：

```properties
storeFile=release.keystore
storePassword=<密钥库密码>
keyAlias=<密钥别名>
keyPassword=<密钥密码>
```

两个签名文件均已被 gitignore。存在该配置时，`make android` 会生成已签名的
`android/app/build/outputs/apk/release/app-release.apk`。没有该配置时，输出为
`app-release-unsigned.apk`，它只用于构建检查，**无法安装**。

CI 签名需要配置以下四个仓库 secrets：`ANDROID_KEYSTORE`（base64 编码的
密钥库）、`ANDROID_KEYSTORE_PASSWORD`、`ANDROID_KEY_ALIAS` 和
`ANDROID_KEY_PASSWORD`。存在密钥库 secret 时，Android workflow 会签名。
发布上传 workflow 将已签名的 APK 命名为 `sship-app_<tag>.apk`；未配置签名
secrets 时，它会记录提示并跳过上传，不会发布无法安装的未签名产物。由于
`release-metadata.json` 必须包含该 APK 和全部 CLI 压缩包，这样的 release 不会
有 `release-metadata.json`，更新端会将其报告为不可用。

## 安全性

### SSH 主机密钥校验

CLI 默认根据 `~/.ssh/known_hosts` 校验服务器主机密钥；可通过
`--known-hosts-path`（YAML：`known-hosts-path`）指定其他文件。如果主机已在
文件中，密钥发生变化会直接报错并拒绝连接。如果主机不在文件中，v1.2 为保持
兼容会接受连接，但记录包含 SHA256 指纹的警告。要固定未知主机的密钥，请先通过
可信渠道核对指纹，再用 `ssh-keyscan` 添加记录（例如：
`ssh-keyscan -p 22 example.com >> ~/.ssh/known_hosts`）。

`--insecure-skip-host-key-check`（YAML：
`insecure-skip-host-key-check: true`）可恢复旧版本接受任意主机密钥的行为。
这会失去对服务器冒充和中间人攻击的防护，仅在明确理解风险时使用。

Android App 使用按 profile 保存的 TOFU（首次使用信任）：首次成功连接后，会把
服务器的 SHA256 指纹存入 profile，后续连接必须提供相同密钥。密钥变化时会报
“host key changed” 错误。如果确实更换了服务器密钥，请打开
**Profiles → Edit**，点击 **Clear**，保存后重新连接以信任新密钥。
与所有 TOFU 机制一样，首次连接应在可信网络中进行，或独立核对显示的指纹。

### IPv6 能力探测（隐私说明）

每次连接时，引擎会通过 SSH 连接从服务器向两家公共 DNS 服务
（`[2001:4860:4860::8888]:443` Google、`[2606:4700:4700::1111]:443`
Cloudflare）各发起一次短暂的 TCP 连接，用于探测服务器的 IPv6 能力
（这就是双栈会话在服务器没有 IPv6 时能自动降级为 IPv4-only 的机制）。
这意味着每次连接时服务器的 IP 对这两家公共服务可见；不会向它们发送任何用户流量。

## 开发与测试

```shell
go test ./...    # 单元测试
make test-e2e    # A 档 e2e：docker-compose（sshd + httpbin），无需 root
```

Docker 场景测试分为四个可独立运行的组。先构建一次带故障注入的二进制，
再依次运行各组；这些组使用固定 Compose 子网，不能并发共享这些网络。

```shell
make build-e2e
./e2e/run-scenarios.sh protocol-network
./e2e/run-scenarios.sh failure-reconnect
./e2e/run-scenarios.sh lifecycle-cleanup
./e2e/run-scenarios.sh peer-tunneling
```

每个场景都会在 `e2e/artifacts/<group>/<scenario>/` 下写入脱敏日志、清理证据、
诊断信息和 `result.json`。成功时状态为 `PASS`；断言、清理、产物处理或其他
意外错误为 `FAIL`；有界 Docker/镜像仓库初始化以状态码 90 退出时为 `INFRA`；
场景超时包装器以状态码 124 退出时为 `TIMEOUT`。每个场景默认限时 120 秒，
可用 `E2E_SCENARIO_TIMEOUT` 覆盖。单个场景失败后仍会继续执行后续场景，
但只要存在非 `PASS` 结果，整组最终就以非零状态退出。

GitHub Actions 将同样四组作为独立的 `e2e-scenarios` 检查运行。每个检查的
job 上限为 20 分钟，每组另有 900 秒超时包装器；到期后依次向进程组发送
SIGQUIT、SIGTERM、SIGKILL，以便在终止前输出诊断信息。workflow 通过
`set -o pipefail` 保留经 `tee` 传递的实际退出状态，并且无论成功或失败，
都为每组上传保留七天的产物，其中包括 `build.log`、`group.log` 和各场景结果。
这些 Docker 检查不会构建或验证 Android App：`.github/workflows/android.yml`
仍是独立的 Android CI 门禁，真机验证方法见上文。

B 档冒烟测试（`make smoke-test`）会运行真实 client，创建 TUN 设备并把真实
流量送进隧道。需要 `sudo` 和一台真实的 SSH server：

```shell
SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_PASSWORD=xxx make smoke-test
# 或者：SSHIP_SSH_ADDR=user@host:22 SSHIP_SSH_KEYFILE=~/.ssh/id_rsa make smoke-test
```

注意：该测试断言隧道建立后公网出口 IP 发生变化。当测试机与 SSH server
共用同一公网出口 IP 时（例如都在同一个 NAT/办公网出口后面），该断言可能
误报失败 —— 隧道实际是通的，只是 IP 没变。

`make smoke-linux` 是自动化的 Linux 版本：在特权 docker 容器内（分配真实内核
TUN 设备 `/dev/net/tun`）运行同样的真实 client 测试，因此 Linux 的
TUN/路由/resolv.conf 代码路径可以在 CI 中验证，无需物理 Linux 机器。双客户端阶段还会验证
自动对端注册、注册后动态启动的 TCP/UDP 环回服务、重启后的地址恢复，以及 20 次离线/上线循环。
每次状态变化都检查对端 `/32` 的精确出现或消失、禁止整池路由，并验证路由不会累积。
关闭共享后保留出站访问能力并拒绝入站访问；最后检查对端路由、SSH 会话以及测试服务进程和
监听器均已清理。上面的 `make smoke-test` 仍然是对接真实外部 SSH server 的验证方式。

## 架构

架构可以从这里找到 [这里](/docs/zh/Architecture.md).

## Roadmap

- 每个 release 都提供 Android（arm64）二进制和无需 root 的 VpnService App
  （[issue #15](https://github.com/wencaiwulue/sship/issues/15)）；用法见上文
  [Android](#android)。
- yamux 之上的传输层进一步优化：流池化、流优先级。
