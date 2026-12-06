# 基于出站 SSH/yamux 的客户端反向穿透设计

日期：2026-12-05  
仓库：github.com/wencaiwulue/sship  
分支：design/reverse-service-tunnel  
状态：设计已确认，待用户审阅书面 spec

## 已确认的决策

- 每个开启 peer-sharing 的客户端在连接时**自动注册一次**，获得唯一虚拟内网 IP。
- 客户端之后启动的任何 `127.0.0.1:port` TCP/UDP 服务均无需再次注册。
- 其他客户端通过 `对端虚拟IP:相同端口` 访问这些服务。
- 复用 B/目标客户端主动建立的出站 SSH/yamux 连接，由 server 在已有 session 上调用 `Open` 建立反向 stream；不需要公网 IP、端口映射、UPnP 或新监听端口。
- 同一 server 下已连接客户端采用互信模型，不提供用户级 ACL。
- CLI 和 Android 都覆盖；首版使用 IPv4 虚拟地址，访问方需使用 `ipv4` 或 `dual`。
- 地址分配借鉴 DHCP 的首次分配和续租概念，但不实现完整 DHCP 协议。
- 首版只访问客户端本机 localhost，不允许通过反向流访问其 LAN 内其他主机。
- 使用现有 gVisor 正向数据面；反向流到达目标客户端后由 Go 直接拨号 localhost，不再次注入目标客户端的 gVisor。

## 背景

当前客户端通过 SSH direct-tcpip 建立到 sship server 的 yamux session。正向路径为：

```text
Client → SSH/yamux → sship server → net.Dial(目标地址)
```

当前 server 仅接受客户端正向 stream 并向外拨号，没有客户端注册、虚拟地址映射或反向 stream。yamux 两端均支持 `Open`/`Accept`，因此已有出站连接可以承载反向流，NAT 只需允许该出站连接持续存在。

本设计利用这一能力提供自动化的服务级内网穿透，同时保持现有 VPN 正向出口行为不变。

## 目标

1. 客户端连接后自动申请或恢复唯一虚拟内网 IP。
2. 客户端在注册完成后新启动的本地服务无需额外配置即可被其他客户端访问。
3. 对任意 TCP/UDP localhost 端口按需提供反向连接。
4. 断线时自动注销并回收相关资源；重连时优先恢复原虚拟地址。
5. CLI 与 Android 提供一致的自动化体验。
6. 遵守 `AGENTS.md` 的资源所有权、同步关闭、worker join、panic 和测试约定。

## 非目标

- 不提供完整 DHCP 服务、租约数据库或 server 端持久化。
- 不做端口扫描、服务发现或自动识别服务类型。
- 不允许通过 ReverseHost 访问客户端 LAN 中的非 localhost 地址。
- 不提供用户级 ACL、服务令牌或基于 hostname 的认证。
- 不实现任意 IP 报文的全 peer 路由；客户端间通信仍以 TCP/UDP flow stream 为单位。
- 首版不提供 IPv6 虚拟地址池；IPv6-only 客户端不能作为访问方使用本功能，反向目标也不包含 `::1`。
- 不改变现有 TUN 地址、SSH/yamux 线上 TCP/UDP 数据帧、正常 half-close 或 UDP idle 策略。

## 总体架构

```text
Server
├── PeerSession actor       每个客户端的 yamux session、收发流与关闭
├── PeerRegistry actor      注册、虚拟地址租约、session 查找与注销
└── Relay actor             每条客户端间 TCP/UDP flow 的转发

Client
├── PeerRegistration        自动申请/续租虚拟 IP，展示分配结果
├── ReverseHost actor       接受反向 stream，仅拨号 127.0.0.1:port
└── LeaseStore              CLI/Android 本地保存 clientID 与 preferred address
```

### PeerSession

- 每个已接受 SSH/yamux 连接对应一个 PeerSession actor。
- 接收并区分普通正向数据流和 `ProtoControl` 注册流。
- 普通正向流保持现有 server egress；命中虚拟地址池的流必须查询 Registry。
- PeerSession 关闭时通知 Registry 注销该 session 并关闭相关 relay。

### PeerRegistry

- 是唯一可以修改 `virtualAddress → PeerSession` 映射的组件。
- 负责地址池校验、首次分配、preferred address 恢复、重复活动 clientID 检测和注销。
- 池内没有有效租约的目标必须拒绝，不能退化为 server 普通拨号。
- Registry 的致命 panic 终止 server 服务并触发统一清理。

### Relay

- 每条客户端间 flow 对应一个 Relay actor。
- 拥有发起方 stream、目标方反向 stream、目标地址改写和双向 copier。
- 同步关闭两端 stream 并等待全部 copier 退出。

### ReverseHost

- 在客户端 Engine 进入 Running 后准备接受 server 反向 stream。
- 只接受 TCP/UDP，且目标必须为 `127.0.0.1`、端口为 1–65535。
- 直接拨号本机服务；不再次注入客户端 gVisor。
- 拒绝任何 LAN、非 loopback 或未按协议改写的目标。

## 控制协议

### Stream 类型

新增 `ProtoControl = 0x03`，仅允许客户端向 server 发起。反向数据流继续使用现有 `ProtoTCP`/`ProtoUDP`。

控制消息格式：

```text
[length:2 字节大端][JSON payload]
```

单条控制消息最大 4 KiB。未知版本、超长、截断或非法 JSON 均按协议错误处理。

### 注册请求

```json
{
  "version": 1,
  "client_id": "稳定 UUID",
  "display_name": "MacBook-Pro",
  "preferred_address": "198.18.0.2"
}
```

字段约束：

- `version` 必须为 1。
- `client_id` 为 1–64 字符的稳定标识。Android 使用 profile 的稳定 ID；CLI 首次生成 UUID 并保存。
- `display_name` 仅用于 UI 和日志，不参与认证、唯一性或路由。CLI 默认使用 `os.Hostname()`，Android 默认使用 profile 名称。
- `preferred_address` 首次为空；后续保存并携带上次分配的地址。

### 注册响应

成功：

```json
{
  "version": 1,
  "virtual_address": "198.18.0.2",
  "peer_address_pool": "198.18.0.0/16"
}
```

失败：

```json
{
  "version": 1,
  "error": {
    "code": "address_conflict",
    "message": "preferred address is already in use"
  }
}
```

Server 可返回的错误码固定为：

- `invalid_request`
- `duplicate_client`
- `address_conflict`
- `address_out_of_pool`
- `pool_exhausted`

`registration_timeout` 是客户端本地生成的错误码，不由 server 在超时后返回。注册响应超时为 10 秒。注册失败后，普通 VPN 连接可以继续，但 peer-sharing 状态必须显示失败且不能接收反向流。

### 注册 stream 生命周期

- 每个客户端 session 同时最多存在一个活动注册 stream。
- 注册 stream 随 session 保持打开，不使用额外应用层心跳；yamux keepalive 继续使用 15 秒间隔。
- 注册 stream 或 session 关闭时，Registry 注销该客户端。
- 首版不提供运行中增量配置；clientID、共享开关或 preferred address 变更通过重连完成。

## 虚拟地址与租约

### 地址池

Server 新增配置：

```yaml
peer-address-pool: 198.18.0.0/16
```

- 默认池为 `198.18.0.0/16`，该保留网段常用于虚拟网络，当前内置 PAC 不会将其作为本地直连。
- 默认分配范围为 `198.18.0.2` 至 `198.18.255.254`，`.1` 保留。
- 地址池可配置，server 注册响应中的地址池是已注册客户端的权威值。
- CLI 另有客户端 `peer-address-pool`（默认 `198.18.0.0/16`）作为初始 TUN 路由提示；注册成功后按 server 返回值安装/替换路由。仅出站客户端没有注册响应，若 server 使用自定义池，必须配置相同的客户端池。Android 保持现有 `0.0.0.0/0` 全隧道路由，不使用此 CLI 提示。
- 每个客户端一个虚拟 IP；端口不做映射。

### 首次分配与恢复

- 首次请求没有 preferred address，Registry 分配第一个空闲地址。
- 客户端保存 `clientID + virtualAddress + server 身份键`。
- 重连或 server 重启后，客户端请求原地址。
- 地址位于当前池且空闲时恢复；池外返回 `address_out_of_pool`，冲突返回 `address_conflict`。
- 冲突时不静默更换地址，由用户主动重新分配。
- Server 不持久化租约；客户端保存的 preferred address 使 server 重启后仍能恢复。

### CLI LeaseStore

- 路径：`~/.local/state/sship/peer-lease.json`。
- 以 SSH 地址、用户名和 clientID 为隔离键。
- 使用同目录临时文件加 rename 原子更新；目录权限 `0700`，文件权限 `0600`。
- 文件不包含 SSH 密码、私钥或其他凭据。
- `--reset-peer-lease` 删除当前 server/clientID 对应记录，再按无 preferred address 重新申请。

### Android LeaseStore

- 使用 profile 稳定 ID 作为 clientID。
- preferred address 保存在 profile 中，并纳入现有原子 profile 保存流程。
- 提供“重新分配内网地址”操作，清除 preferred address 后重连。
- 沿用应用禁止云备份和设备迁移的现有限制。

## 客户端间数据流

以发起方 A 访问目标客户端 B 的 `127.0.0.1:8080` 为例，B 的虚拟地址为 `198.18.0.2`：

1. A 的应用访问 `198.18.0.2:8080`。
2. A 的 gVisor 将 flow 交给现有正向 tunnel dialer。
3. Server 读取 TCP/UDP 代理头并识别池内目标。
4. Registry 返回 B 的活动 PeerSession。
5. Relay 在 5 秒内调用 B session 的 `Open`。
6. Server 向反向 stream 写入目标为 `127.0.0.1:8080` 的现有代理头。
7. B 的 ReverseHost 校验协议、目标和端口，直接拨号本机服务。
8. Relay 双向转发两条 stream。

TCP 保留 half-close 和延迟响应；UDP 保留 2 字节长度分帧与 60 秒 idle。没有针对正常响应的总时长限制。

## 生命周期与关闭

### 启动顺序

1. Engine 完成 Prepare/Start 并进入 Running。
2. ReverseHost 就绪，开始接受反向流。
3. PeerRegistration 打开控制 stream 并发送注册请求。
4. Server 分配或恢复地址并返回响应。
5. CLI/Android 展示虚拟地址，允许接受反向流。

若 ReverseHost 未就绪或注册失败，客户端不得报告 peer-sharing 可用。

### 断线与注销

- 注册 stream 或目标 session 关闭时，Registry 原子注销客户端。
- 注销关闭与该客户端相关的活动 relay。
- 发起方断线只关闭自己的 relay，不影响其他客户端的注册。
- B 重连后创建全新 session，并通过 preferred address 请求原租约。
- 客户端 peer-sharing 关闭时不注册、不接受反向流，但仍可访问其他已共享客户端。

### 同步关闭

- Relay.Close 关闭两条 stream、取消未完成的 Open/dial 并等待 copier 退出。
- PeerSession.Close 关闭 yamux session、注册 stream、反向流和 accept worker。
- Server 关闭时先停止新注册和新 relay，再关闭 Registry、PeerSession 与 Relay，最后等待全部自有 worker。
- 所有清理步骤继续执行，清理错误使用 `errors.Join`，保留原始 terminal cause。

## 错误处理

| 场景 | 行为 |
|---|---|
| 首次地址分配 | 返回第一个空闲地址并保存到客户端 |
| 重复活动 clientID | `duplicate_client`，拒绝注册，不覆盖原 session |
| preferred 地址冲突 | `address_conflict`，保持未注册，提示用户重新分配 |
| preferred 地址池外 | `address_out_of_pool` |
| 地址池耗尽 | `pool_exhausted` |
| 注册响应超时 10 秒 | `registration_timeout`，peer-sharing 显示失败 |
| 控制消息非法/超限 | 关闭该注册 stream，注销其已有租约并记录原因 |
| 目标客户端离线 | 重置/关闭发起方 flow，不执行普通 server egress |
| 反向 Open 超过 5 秒 | 关闭发起方 stream，记录目标客户端和错误 |
| 本机服务拨号超过 5 秒 | 关闭反向 stream，由 Relay 关闭对应发起方 flow |
| ReverseHost 收到非 loopback 目标 | 拒绝并记录安全错误 |
| worker/actor panic | 转为所属监督者的致命事件，执行统一关闭 |

## 安全模型

- 首版明确采用同 server 客户端互信；任何已连接客户端均可访问已开启 peer-sharing 客户端的 localhost TCP/UDP 端口。
- `client_id` 和 `display_name` 不是认证凭据；server 不将其当作 SSH 用户身份。
- ReverseHost 的 `127.0.0.1` 强制校验防止反向流被用于访问客户端 LAN。
- 不新增公网监听端口；所有反向数据仍经现有 SSH/yamux 通道。
- Server 可以看到客户端间转发明文，与现有 VPN 出口一致。
- 自定义 PAC 若将虚拟池设为 DIRECT，需要用户修正；内置 PAC 默认代理该池。

## CLI 与 Android UX

### CLI

新增客户端配置：

```yaml
peer-sharing: true
peer-address-pool: 198.18.0.0/16
```

- 默认值为 true；false 时不注册、不接受反向流。
- 成功注册后打印 `本机虚拟内网地址: <address>`。
- 用户通过 `<对端地址>:<port>` 访问任意对端 localhost 服务。
- `--reset-peer-lease` 清除本地租约并重新申请。

### Android

- Profile 新增“允许同服务器客户端访问本机服务”开关，默认开启。
- 连接成功后显示“本机内网地址”、复制按钮和“重新分配内网地址”操作。
- peer-sharing 注册失败时显示具体原因，不影响普通 VPN 状态展示。
- 关闭开关后不接受反向流，但仍可访问其他已共享客户端。
- 无需添加服务或端口列表。

## 测试设计

### 协议与 Registry

- 注册请求/响应的版本、长度、截断、畸形 JSON 和字段校验。
- 首次分配、顺序分配、preferred 恢复、池外地址、冲突、重复 clientID 和池耗尽。
- 地址池配置变化后的拒绝和显式重新分配。
- 注册 stream/session 关闭后的注销与活动 relay 回收。
- 非唯一 display name/hostname 不影响 clientID 和租约。

### 自动化核心回归

- 客户端完成注册后，再启动一个新的本地 TCP 服务；不发送新注册即可被另一客户端访问。
- 对第二个 UDP 服务重复该验证，证明不存在逐服务注册依赖。

### 真实 yamux 集成

- 两个真实 session 互访多个 TCP/UDP 端口。
- 验证 TCP half-close、延迟响应、UDP 分帧、反向目标改写和本机拨号。
- 未注册池地址、离线客户端和 peer-sharing 关闭均拒绝且不执行普通 egress。

### 生命周期与 panic

- 发起方/目标方分别断线。
- 注册超时、反向 Open 失败、本机拨号失败。
- Relay/PeerSession/Registry 关闭时资源和 goroutine 全部退出。
- 在获取 stream、session、映射和 copier 后注入 panic，验证统一关闭与 terminal error。

### CLI、Android 与文档

- CLI 配置默认值、peer-sharing=false、LeaseStore 原子读写和 reset。
- Android 开关、profile 租约持久化、复制地址、冲突恢复和进程重建。
- 内置 PAC 与自定义 PAC 的虚拟池路由说明。
- README 中英文明确信任模型、localhost 暴露范围和 IPv4 访问要求。

## 验收命令

按 `AGENTS.md` 执行并如实记录结果：

```bash
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
make android
```

- `make smoke-linux` 需扩展为双客户端真实 TUN 测试，覆盖动态启动服务、TCP、UDP、重连地址恢复和 peer-sharing 关闭。
- Android 需执行单元测试、lint、gomobile binding 和 debug/release APK 构建。
- 任一外部前置条件不可用时必须记录为未验证，不得视为通过。
