# SSHIP 架构

SSHIP 是基于 SSH 隧道 + gVisor 用户态网络栈的 VPN。
客户端在用户态终结 TCP/UDP，服务端作为出口；两者之间的传输是承载在 SSH
连接之上的单条多路复用通道。

## 包结构

```
sship/
├── cmd/sship/              # CLI 入口
│   ├── main.go
│   └── cmds/                # client/server/version 命令，仅 flag 绑定
├── pkg/
│   ├── config/              # YAML 配置加载、优先级合并、校验
│   ├── ssh/                 # 拨号、认证、跳板、远程执行
│   ├── tun/                 # TUN 创建、路由、wintun（Windows）
│   ├── netstack/            # gVisor 栈、TCP/UDP 转发、yamux 传输
│   ├── peer/                # 对端控制协议、自动注册、ReverseHost
│   ├── client/              # 客户端编排：组装 ssh + tun + netstack
│   ├── server/              # 服务端编排：yamux accept、出口拨号
│   ├── dns/                 # 三平台 DNS 处理 + resolv.conf 解析器
│   └── mode/                # 分流（global / pac）
├── internal/lifecycle/      # 受监督 actor、子资源清理与完成同步
├── deploy/                  # systemd 模板
├── examples/                # client.yaml、server.yaml、proxy.pac
└── e2e/                     # docker-compose（sshd + httpbin）+ e2e 测试
```

## 数据流

### 全局模式（基础路径）

客户端通过 sshd 打通一条到 sship server 进程的数据通道：

```
SSH 连上后，客户端 ssh.Client.Dial("tcp", "127.0.0.1:56788")
  —— 一条 direct-tcpip channel，落地到 server 的环回监听端口
    ├─ 客户端在该连接之上跑 yamux.Client
    └─ 服务端 accept 该连接后跑 yamux.Server
  （普通 sshd 不支持自定义 channel 类型，故经由 direct-tcpip 到环回监听；
    部署仍只需一个 sshd 账号；server 只监听 127.0.0.1，
    安全边界 = sshd 认证）

每条新 TCP 流：
  gVisor netstack（客户端，终结 TCP/UDP）收到新连接
  → 开 yamux stream（发帧，零网络往返）
  → 首字节协议标识（0x01=TCP / 0x02=UDP）+ 代理信息（目标 host:port）
  → 双向 pipe
  → 服务端 accept stream → 按协议字节分发 → ReadProxyInfo → 直拨目标

UDP：
  独立 yamux stream（协议字节 0x02），报文带 2 字节长度前缀（显式分帧）
  修复旧 bug：此前 UDP 数据在 TCP 流上无分帧，相邻报文可能粘连
```

yamux stream 实现 `net.Conn`，服务端"解析代理信息 + 双向 pipe"的逻辑不变，
只是 accept 来源从两个 `net.Listener` 换成一个 `yamux.Session`。

### 自动对端共享、快照与 Host Route

对端共享新增了客户端之间的 TCP/UDP 流，不需要额外的公网监听或逐服务注册。每个客户端都通过
已有出站 SSH/yamux session 打开一条出站 `ProtoControl` 流。开启共享时，server 从其
`peer-address-pool` 分配一个 IPv4 地址，PeerRegistration 与 LeaseStore 保存客户端身份和
首选地址供重连恢复。关闭共享时不申请地址、不启动 ReverseHost，但同一仅出站订阅仍接收
对端快照并可访问其他共享客户端。原有 TUN 地址与普通正向协议分帧保持不变。

```text
Server
├── PeerRegistry actor     独占维护 虚拟IP -> session 租约映射及 revision
├── SnapshotWriter actor   每个订阅者一个；有界合并、串行写入
├── PeerSession actor      每个已接受的客户端 SSH/yamux 传输对应一个
└── Relay actor            每条客户端间 TCP/UDP 流对应一个

Client
├── PeerRegistration       按 share 标志注册并恢复租约
├── PeerSubscription       校验并重组完整快照
├── PeerRouteManager actor 由 peer.Client 持有：/32 协调与重试
├── LeaseStore             本地客户端身份与首选地址
└── ReverseHost actor      仅共享客户端启动；仅拨号 127.0.0.1:port
```

PeerRegistry 负责租约校验、分配、恢复与注销，是唯一可修改地址到 session 映射的组件。
新订阅立即收到当前完整地址快照；每次共享客户端注册或注销都会递增 revision，并广播当前
所有在线共享地址的最新**完整快照**。仅出站订阅者不出现在该集合中，其上下线也不改变集合。
快照可分片传输，客户端只在最后一片通过校验后一次性应用，绝不应用部分快照。

每个订阅者都有独立的 SnapshotWriter。Registry 只提交快照，不执行网络 I/O。writer 串行写完
一份快照的全部分片，最多保留“正在写入的一份 + 最新待发的一份”，并合并中间变化。因此慢
writer 或写入失败只影响自己的订阅，不阻塞 Registry、PeerSession 或其他客户端。

CLI 的 PeerRouteManager 只拥有自己成功安装的 host route。对每份完整快照，它排除本机地址，
先添加缺少的 `/32`，再删除过期路由；已正确的路由不重复添加，且只删除 owned 集合中的路由。
对端离线后，下一份快照会删除其路由，频繁上下线不会累积记录。客户端的 `peer-address-pool`
YAML/CLI 配置及所有整池路由均已删除；server 配置仅用于分配地址。Android 保持
`0.0.0.0/0` 全隧道路由（IPv6 另有 `::/0`），读取并校验相同快照，但明确不使用
PeerRouteManager。

路由添加或删除失败会使对端路由保持 degraded；Reconcile 向调用方返回受影响地址及错误，且每次尝试
（包括退避重试）都会记录尚未同步的具体地址和错误。添加失败不进入 owned；删除失败仍保留 owned。
其他程序预先安装的路由返回 installed=false，并产生 existing-route degraded 诊断；该路由绝不会被覆盖、接管，
也不会在对端下线或 Close 时被删除。manager 按 1 至 30 秒指数退避重试最新目标快照，
新快照替代旧重试状态，
且重试不会重连或中断普通 VPN。分片非法、EOF 或订阅中断会丢弃部分数据并清除来自该订阅的
路由，再以 `ErrPeerSubscription` 终止 Engine；CLI/Android 现有外层重连会建立新注册并通过初始完整快照
重建状态。主动 Close 和首次注册拒绝保持非 fatal。peer.Client.Close 先等待其工作协程退出，再由
PeerRouteManager.Close 取消重试、删除全部 owned 路由，并同步等待路由 actor 退出。

PeerSession 区分控制流与普通流，并在 session 关闭时注销共享租约。对于地址池内目标，它向
Registry 查询目标 session；租约不存在时直接拒绝，绝不退化为 server 普通出口拨号。每条
对端流由 Relay 在目标客户端已有的出站 yamux session 上打开反向 stream，将目标改写为相同
端口的 `127.0.0.1`，再双向转发。目标客户端的 ReverseHost 只接受 TCP/UDP 和合法的
`127.0.0.1` 目标，随后直接拨号环回服务，不把报文重新注入自己的 gVisor 栈。因此注册后
新启动的服务无需再次注册，端口保持不变，LAN 或非环回目标均被拒绝。

连接到同一 server 的所有客户端属于同一信任域，不提供用户级 ACL。注册流或 session 关闭会
撤销租约并关闭相关 Relay。Registry 还监督每个 SnapshotWriter：写入错误或 panic 会通过异步精确 entry
事件撤销注册、关闭控制流、释放租约并广播新的完整快照，不会同步回调或自我等待。SnapshotWriter 会解除阻塞 I/O、关闭控制流并等待 writer 退出；
Relay 与 ReverseHost 关闭时关闭其 stream 并等待复制协程退出。正常 TCP 半关闭及 UDP 分帧、
空闲超时行为保持不变。

### PAC 模式

客户端 gVisor 在每条新连接建立时即拿到目标地址（即发给服务端的代理信息），
这是分流的天然决策点，隧道协议无需改动：

```
新连接 → 取目标 host:port
  ├─ PAC(host) == DIRECT → 客户端本机直拨目标，本地 pipe（不走 SSH）
  └─ PAC(host) == PROXY  → 走 yamux 隧道路径（同全局模式）
```

UDP 按同样 host 规则决策，DIRECT 的 UDP 由客户端本机直发。

PAC 判定输入是目标 **IP**（DNS 经由隧道解析），因此 PAC 规则应按 IP 书写 ——
域名规则仅在客户端本地完成解析时才会命中。参见
[examples/proxy.pac](/examples/proxy.pac)。

PAC 启动时解析失败 → 报错退出（不静默回退全局）；运行中单次判定失败 →
该连接走隧道并记 warning。

### 受监督的生命周期清理

Prepare/Start 工作协程由同一个 Engine actor 监督。Close 停止接收新流、取消拨号、
关闭网络栈和传输层、等待所有流退出、恢复 NetworkGuard、关闭 TUN，随后等待
TUN/网络栈工作协程退出。Done 和 Connect 只在该序列完成后返回。正常 TCP 半关闭
行为保持不变。
