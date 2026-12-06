# 在线 Peer 快照与最小 Host Route 同步设计

日期：2026-12-06  
仓库：github.com/wencaiwulue/sship  
分支：design/peer-host-routes  
状态：设计已确认，待用户审阅书面 spec

## 已确认的决策

- 路由范围最小化：客户端只维护当前在线、已共享 peer 的 `/32` host route，不再安装整个地址池。
- 支持频繁上下线：每次共享 peer 注册或注销后，server 向所有其他订阅者推送最新完整地址集合。
- 使用“每次完整快照”，不采用增量事件或定时轮询。
- 新订阅者先获得当前完整快照，再接收后续变化。
- `peer-sharing=false` 的客户端保留“仅访问”能力：不申请地址、不启动 ReverseHost，但建立只读订阅。
- 删除尚未发布的客户端 `peer-address-pool` YAML/CLI 配置，server 快照是唯一路由来源。
- Android 保持现有 `0.0.0.0/0` 全隧道路由，不使用动态 host-route 增删。
- 保留现有 clientID、虚拟地址租约、反向 stream、Relay 和生命周期模型。

## 背景

反向穿透的首版实现为 CLI 添加整个 `198.18.0.0/16` 的 TUN 路由，确保所有潜在 peer 地址都能进入 gVisor。该方式简单，但路由范围大于实际在线 peer，且自定义池需要 outbound-only 客户端额外配置。

Server 的 PeerRegistry 已经知道所有注册客户端及其地址，因此可以直接向客户端同步当前在线集合。客户端据此只安装实际 peer 的 host route，并在注销时删除。

## 目标

1. 任意时刻，客户端路由中只包含当前快照内的 peer `/32`。
2. Peer 上线后自动添加路由，下线后及时删除，不积累失效记录。
3. 新连接和重连使用完整快照恢复一致状态。
4. 慢客户端不能阻塞 Registry 或其他 peer 的注册/注销。
5. 路由添加、删除、重试和关闭均具有明确所有权、错误处理和 worker join。
6. 仅访问客户端可以访问其他 peer，但不暴露本机服务。
7. 保持现有反向穿透数据面、TCP half-close、UDP 分帧和安全边界。

## 非目标

- 不实现增量路由事件、DHCP 服务或 server 端租约数据库。
- 不做端口扫描、服务发现或按服务单独分配地址。
- 不改变 Android 的全隧道路由。
- 不通过路由删除代替 server 访问控制；池内未注册地址仍由 server 拒绝。
- 不允许 ReverseHost 访问非 `127.0.0.1` 的 LAN 地址。
- 不为旧版不支持 peer 协议的 server 增加兼容路由；普通 VPN 继续可用，peer 功能明确显示不可用。

## 总体架构

```text
Server
├── PeerSession actor          现有 yamux session 与流分发
├── PeerRegistry actor         注册、租约、订阅者、快照 revision
│   └── SnapshotWriter actor   每个订阅者一个，串行写入并合并最新快照
└── Relay actor                现有客户端间 TCP/UDP 转发

Client
├── PeerRegistration           自动申请/续租虚拟 IP（share=true）
├── PeerSubscription reader    接收、分片组装并校验完整快照
├── PeerRouteManager actor     计算和应用 /32 增删、重试与关闭
├── ReverseHost actor          仅 share=true 时启动
└── LeaseStore                 仅保存 clientID 与 preferred address
```

### 共享与仅访问客户端

`peer-sharing` 默认仍为 true：

- `share=true`：申请/恢复虚拟地址，启动 ReverseHost，并订阅快照。
- `share=false`：不申请地址、不启动 ReverseHost，只订阅快照并安装其他 peer 的 host route。
- 所有控制连接都使用稳定 clientID；同一 clientID 的活动重复连接返回 `duplicate_client`，与是否共享无关。
- 仅访问客户端仍可使用其他已共享客户端的地址访问其 localhost 服务。

## 控制协议

### 注册请求

在现有 `RegisterRequest` 中增加 `share`：

```json
{
  "version": 1,
  "client_id": "稳定 UUID",
  "display_name": "MacBook-Pro",
  "preferred_address": "198.18.0.2",
  "share": true
}
```

- `share=true` 时执行现有地址分配/恢复和注册。
- `share=false` 时不分配地址，`preferred_address` 必须为空，注册响应中的 `virtual_address` 为空；非空时返回 `invalid_request`。
- 其他版本、clientID、display name 和 preferred address 校验保持现有规则。
- 每个客户端 session 最多一个活动控制 stream；第二个控制 stream 使用 `invalid_request` 拒绝。

### 快照帧

新增 `PeerSnapshot`：

```json
{
  "version": 1,
  "revision": 42,
  "addresses": ["198.18.0.2", "198.18.0.3"],
  "complete": false
}
```

规则：

- 每片最多 128 个地址，沿用现有 4096 字节控制消息上限。
- 同一份快照的所有片使用相同 revision，并按顺序发送。
- 最后一片 `complete=true`。
- 空快照只发送一帧：`addresses=[]`、`complete=true`。
- 客户端只有在收到 `complete=true` 且全片校验通过后才应用整份快照。
- 版本错误、片间 revision 变化、重复地址、非法 IP、未知字段、超长或截断帧均关闭订阅并清除已有 peer host route。
- 地址池配置和地址租约仍由 server 管理；快照不包含客户端需要配置的池路由。

### Revision

- Registry 在每次共享 peer 注册或注销时递增全局 revision。
- 仅访问订阅者的加入/退出不改变共享地址集合，因此不递增 revision。
- 同一份快照各片 revision 相同。
- 不同完整快照允许 revision 跳号，因为 writer 可以合并中间状态；客户端不依赖连续 revision。
- 新订阅或 server 重启后从该连接的初始快照重新开始，不沿用旧连接的 revision。

## Server 快照分发

### 快照生成

- 快照包含当前所有已注册共享客户端的虚拟地址，不包含仅访问订阅者。
- 新订阅者建立控制 stream 后立即收到当前完整快照。
- 每次共享注册/注销后，所有其他活动订阅者收到最新完整快照。
- 被注销或断开的订阅者不再接收后续快照。
- Server 对未注册池内地址的拒绝行为保持不变。

### 每个订阅者的 SnapshotWriter

每个订阅者都有一个独立 writer actor，Registry 不直接执行阻塞网络写入：

- Writer 串行写入一份快照的所有分片，不与另一份快照交错。
- 若写入期间出现多个新快照，只保留最新待发送快照。
- 队列最多保留“正在发送的一份 + 最新待发送的一份”，不允许无界增长。
- 完成当前快照后再发送最新待发送快照；客户端可能先看到中间状态，但最终一定收敛到最新状态。
- 慢客户端只阻塞自己的 writer，不阻塞 Registry、PeerSession 或其他订阅者。
- Writer 的错误或 panic 由 Registry 的独立 watcher 监督，通过精确 entry 事件异步注销该订阅、关闭控制流、释放租约并向其他订阅者广播新快照，不在 writer 回调中重入 Registry。

### Writer 关闭

- 关闭订阅时先使本地 Read/Write deadline 立即失效，再关闭 stream，以解除 yamux 半关闭不能解除的阻塞。
- 等待 writer 和读取 worker 全部退出后才完成关闭。
- 不需要对端发送 FIN，也不因单个订阅者关闭而关闭整个 yamux session。
- 所有清理错误使用 `errors.Join` 保留。

## 客户端快照处理

`PeerSubscription reader` 为每份快照维护一个临时集合：

1. 校验版本、revision、地址格式、重复项和帧边界。
2. 将合法地址加入临时集合。
3. 收到 `complete=true` 后一次性提交给 PeerRouteManager。
4. 提交前发生任何错误时丢弃临时集合，关闭订阅并清除已有 peer 路由。
5. 快照成功提交后，临时集合不再占用内存。

PeerRouteManager 的更新在客户端 actor 中串行执行，不与 Close 或其他快照并发修改路由集合。

## Host Route 计算

PeerRouteManager 保存 `owned` 集合，表示由自己实际安装并负责删除的 host route。

对每份完整快照：

1. 排除自己的已注册地址；仅访问客户端没有自身地址可排除。
2. 计算 `toAdd = snapshot - owned`、`toDelete = owned - snapshot`。
3. 先添加缺少的 `/32` 路由，再删除失效的 `/32` 路由。
4. 已存在且仍需要的 peer 路由不重复添加。
5. 只删除 owned 中的路由，绝不删除用户或其他程序安装的相同路由记录。
6. 空快照删除全部 owned host route。

新增平台无关接口：

```go
AddPeerHostRoute(deviceName string, address net.IP) (installed bool, err error)
DeletePeerHostRoute(deviceName string, address net.IP) error
```

- 添加操作必须显式报告所有权：owned 中已有地址直接跳过；平台发现既有路由时返回 `installed=false, err=nil`，RouteManager 将其标记为 degraded，但绝不接管、覆盖或删除该外部路由。
- 删除不存在的 owned 地址返回 nil；只有实际删除失败才返回错误。
- Linux 使用非破坏性的 `ip route add`/`ip route del`；Darwin/BSD 使用 `route add`/`route delete`；Windows 使用对应的 host-route 创建/删除 API。所有平台的 existing-route 结果均返回 `installed=false` 且无平台错误。
- 所有实现使用 `/32` 掩码，不生成池路由。

## 路由失败与恢复

- 添加失败时记录错误，不把地址加入 owned；`installed=false` 同样记录 unsynced 地址及 existing-route 诊断，但不把地址加入 owned。
- 删除失败时保留 owned，以便后续重试。
- 任一操作失败将 peer 路由状态标记为 degraded，并记录具体地址和错误。
- Actor 使用 1s、2s、4s、8s、16s、30s 的指数退避，30s 封顶，持续重试最近一份失败快照，直到成功、收到新快照或 Close。
- 新快照替代旧的重试状态，防止过期更新重新出现。
- 路由失败不触发普通 VPN 重连，也不修改 server 注册状态。
- 不把部分成功报告为完整成功；CLI 日志必须指出尚未同步的地址。

## 订阅中断、重连和关闭

### 中断

- 订阅 stream 意外 EOF、分片非法或校验失败时，清除该客户端所有 owned peer host route，并返回可通过 `errors.Is(err, ErrPeerSubscription)` 识别的终止错误。
- 当前未完成的快照立即作废。Engine 以该错误关闭本次 session，由 CLI/Android 现有外层重连策略建立新 session；新订阅收到完整快照后重建路由。主动 Close 和首次注册拒绝不返回此错误。

### 重连

- 客户端不沿用旧连接的 revision 或临时分片。
- preferred address 仍按现有租约规则恢复。
- 若地址冲突，注册失败并提示重新分配，但普通 VPN 行为不受影响。
- 重连期间旧路由不得残留为可访问状态。

### Close

- PeerSubscription.Close 停止读取、取消当前快照并关闭 stream。
- PeerRouteManager.Close 取消重试、删除全部 owned host route、等待 actor 退出，并聚合删除错误。
- Engine 在 transport/session 关闭后调用 peer client 的同步 Close，确保 Accept/Open/读写均被解除并 join。
- 所有 owned 资源、writer、reader、relay 和 copier 必须退出后 Done 才关闭。
- 清理失败不能改写原始 terminal cause，使用 `errors.Join` 聚合。

## 安全模型

- 同一 server 的已连接客户端继续互信；不提供用户级 ACL 或服务令牌。
- 快照只包含当前共享的在线 peer，不包含离线或仅访问客户端地址。
- ReverseHost 仍只接受 TCP/UDP 的 `127.0.0.1:port`，不提供 LAN 访问。
- Server 对未注册池地址的拒绝是最终安全边界；客户端路由添加/删除本身不是访问控制。
- 自定义 PAC 必须对 server 地址池返回 `PROXY`，内置 PAC 默认代理默认池。
- Server 继续能够看到客户端间转发明文。

## CLI 与 Android

### CLI

- 删除 `ClientConfig.PeerAddressPool` 和 `--peer-address-pool`。
- 删除 TUN 初始化时的整池路由及注册成功后的 `withPeerPoolRoute`。
- 保留 `peer-sharing: true` 默认配置、租约文件和 `--reset-peer-lease`。
- 成功注册后打印本机虚拟内网地址。
- 路由 degraded 时打印具体未同步地址和错误。

### Android

- 保留 profile 的 peer-sharing 开关、preferred address、复制地址和 reset。
- 保持 `0.0.0.0/0` 全隧道路由，不调用 host-route API。
- 控制 stream 仍读取并丢弃合法快照，防止 server writer 因无人读取而阻塞。
- 普通路由添加/删除失败只影响 peer 状态，不触发普通 VPN 重连；成功注册后的订阅 EOF/非法数据通过 Engine 终止并由外层重连恢复，首次注册拒绝仍不终止普通 VPN。

## 测试设计

### 协议

- 0、1、128、129、1024 个地址的分片与完整重组。
- 空快照、最后一片、非法地址、重复地址、混合 revision、未知版本、未知字段、超长和截断。
- Writer 合并后的 revision 跳号能被客户端正确接受。

### Server 分发

- 新共享订阅者收到当前完整集合。
- 新仅访问订阅者收到当前集合但不分配地址、不启动 ReverseHost。
- 注册/注销向所有其他订阅者广播最新完整集合。
- 重复 clientID、重复控制 stream、非法 share 请求不产生部分状态。
- 慢客户端不阻塞 Registry 或其他 peer。
- 连续变化只保留最新待发送快照，队列有界。
- Writer/reader 关闭后所有 stream 和 goroutine 退出。

### 客户端路由

- 只添加新增 `/32`，不重复添加已有路由。
- 只删除自己拥有的失效 `/32`，不触碰用户路由。
- 排除自身地址，空快照清空 owned。
- 添加失败不标记 owned；删除失败进入有界退避重试。
- 新快照取消旧重试；订阅中断清空；重连完整恢复。
- Close 聚合删除错误并等待 worker。

### 真实端到端

- 两个真实客户端不配置客户端地址池，动态启动 TCP/UDP 服务并互访。
- Peer 连续上下线至少 20 次：每次上线可访问，每次下线 host route 消失，无残留累积。
- 仅访问客户端可以访问其他 peer，但没有虚拟地址且拒绝反向流。
- 自定义池、内置 PAC、自定义 PAC、租约恢复、reset 和 server 重启均有覆盖。
- 最终检查进程、host route、SSH session、HTTP/UDP listener 和测试服务全部清理。

## 验收命令

按 `AGENTS.md` 执行并如实记录：

```bash
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
make android
```

- Linux smoke 扩展为频繁上下线和 host-route 精确检查。
- Android 执行单测、lint、gomobile binding 和 debug/release APK 构建。
- 任一前置条件不可用时明确记录为未验证，不得视为通过。
