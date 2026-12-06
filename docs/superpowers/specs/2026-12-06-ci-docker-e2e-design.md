# GitHub CI Docker 场景化 E2E 设计

日期：2026-12-06  
仓库：github.com/wencaiwulue/sship  
分支：ci/e2e-scenarios  
状态：设计已确认，待用户审阅书面 spec

## 已确认的决策

- **每个 PR 都运行全部场景**，不是 PR 核心场景加夜间全量，也不只在 nightly 运行。
- 使用按类别分组的 matrix：`protocol-network`、`failure-reconnect`、`lifecycle-cleanup`、`peer-tunneling`。
- 组内顺序执行，组间并行；使用 `fail-fast: false`，一组失败不取消其他组。
- 复用现有 Docker Compose、sshd、client、server、TUN 和双客户端环境。
- 场景失败、基础设施失败和超时必须明确区分，并上传完整诊断 artifacts。
- 不使用自动整场景重跑掩盖偶发失败。
- Android 不属于 Docker 验证，仍由独立 Android 工作流、模拟器或真实设备负责。

## 背景

当前 `.github/workflows/test.yml` 已包含：

- Go 单元测试、vet 和 golangci-lint；
- `make test-e2e`，运行真实 sshd 与 TCP/UDP 隧道测试；
- `make smoke-linux`，在 privileged 容器中运行真实 Linux TUN 和双客户端 peer smoke。

现有覆盖仍偏固定脚本，难以系统模拟网络损伤、分阶段启动失败、控制/数据流中断、资源清理和 peer 频繁变化。本设计建立可扩展的场景框架，并让所有场景在每个 PR 上执行。

## 目标

1. 用真实 SSH、TUN、路由、DNS 和客户端流量验证产品，而不是仅使用 mock。
2. 将协议、故障、生命周期和 peer 场景组织为可独立定位的四组。
3. 每组有明确超时、结果、日志和清理，不因单个场景卡死而无限等待。
4. 失败时能够取得容器、网络、路由、进程和 goroutine 证据。
- 镜像或网络故障不能被误报为产品断言失败。
5. 不在 GitHub runner 主机修改网络，不向 PR 暴露 secrets。
6. 保持现有测试门禁和已验证的双客户端行为。

## 非目标

- 不使用 Docker 模拟 Android `VpnService`，也不把 Docker 结果当作 Android 验证。
- 不在 Linux 容器中宣称验证 macOS/Windows 的真实路由行为；这些平台仍需原生 runner 或其他验证。
- 不通过自动重跑把 flaky 场景变成通过。
- 不要求所有场景共享一个长时间存活的容器；每个场景必须能够独立清理和诊断。
- 不添加用户级 ACL、服务发现或其他产品功能来配合测试框架。

## 场景划分

### `protocol-network`

- Global/PAC 下的 TCP 和 UDP。
- IPv4-only、IPv6-only 和 dual-stack。
- TCP half-close、延迟响应和大流量。
- UDP idle、连续数据报和零长度 keepalive。
- 自定义 DNS、PAC 文件/URL、自定义 peer 地址池及 PAC 路由。

### `failure-reconnect`

- 错误凭据、host key 改变、server 缺失和自动安装。
- sshd/server 停止与重启、网络断开与恢复。
- 使用 `tc netem` 注入延迟、丢包和抖动。
- 仅控制 stream、仅数据 stream、仅目标 peer 中断。
- 永久错误不 retry；瞬时错误遵循现有重连次数和退避策略。

### `lifecycle-cleanup`

- 各启动阶段的失败和回滚。
- SIGTERM、SIGKILL、重复及并发启动/停止。
- Server 关闭时仍有活动 TCP/UDP flow。
- TUN、路由、DNS、进程、连接和 worker 清理。
- 路由操作失败、worker panic、订阅中断与恢复。
- 外部已有路由不能被覆盖或删除。

### `peer-tunneling`

- 动态启动 TCP/UDP 服务后互访，无需逐服务注册。
- 至少 20 次上下线、租约恢复、地址冲突和重复 clientID。
- 仅访问模式、自定义池、订阅中断、慢 writer 和 writer 失败。
- 池耗尽、非法快照、未注册地址无 fallback。
- 精确 `/32` host route 和外部路由保护。

## 场景目录与运行入口

```text
e2e/
├── scenarios/
│   ├── protocol-network.sh
│   ├── failure-reconnect.sh
│   ├── lifecycle-cleanup.sh
│   └── peer-tunneling.sh
├── run-scenarios.sh
└── 复用现有 Compose/sshd/client/server 环境
```

`run-scenarios.sh <group>` 负责：

- 按固定顺序运行组内场景；
- 为每个场景创建独立结果目录；
- 记录状态、耗时和日志路径；
- 场景失败时采集诊断并继续执行统一清理；
- 单场景失败后继续运行组内剩余场景，以获得完整故障面；
- 全部场景完成后，组内任一失败最终返回非零。

本地与 CI 使用相同入口：

```bash
make build-e2e
./e2e/run-scenarios.sh protocol-network
./e2e/run-scenarios.sh failure-reconnect
./e2e/run-scenarios.sh lifecycle-cleanup
./e2e/run-scenarios.sh peer-tunneling
```

## 测试二进制与故障注入

- `make build-e2e` 使用 `go build -tags=e2e` 构建测试专用二进制。
- `SSHIP_E2E_*` 环境变量只在 `e2e` tag 编译的代码中生效。
- 普通构建和 release 不包含这些故障注入入口。
- 故障注入用于启动阶段、路由操作、worker panic、控制流和网络异常；不能改变正常测试数据的协议含义。
- 测试使用已知测试凭据，但 artifacts 仍必须剔除密码、私钥和其他敏感内容。

## GitHub Matrix

工作流新增四组并行 job：

```yaml
strategy:
  fail-fast: false
  matrix:
    group:
      - protocol-network
      - failure-reconnect
      - lifecycle-cleanup
      - peer-tunneling
```

规则：

- 每个 PR 都运行全部四组，不允许只运行变动较少的组。
- `fail-fast: false`，一组失败不取消其他组。
- 每个场景默认最多 120 秒；组入口使用最多 15 分钟的硬超时；job 使用 `timeout-minutes: 20`。
- 使用条件轮询等待端口、路由、日志和进程状态，不依赖固定长 sleep。
- 所有场景使用 `trap` 执行 `docker compose down -v --remove-orphans`。
- `permissions: contents: read`，不向 PR 暴露 secrets。
- 使用 PR 级 concurrency；同一 PR 新提交可取消旧运行。
- 现有 `test` job 继续执行 unit/vet/lint 和 `make test-e2e`。
- 原独立 `smoke-linux` job 并入 `peer-tunneling` 组，避免重复执行相同双客户端 smoke。
- 若仓库分支保护要求逐项检查，合并前需把四个 matrix 检查加入 required checks。

## 镜像与基础设施可靠性

- Alpine 和 go-httpbin 使用具体版本及实际 digest。实施时通过 `docker buildx imagetools inspect` 查询并记录当前 digest，不使用 `latest` 作为可重复性依据。
- 自定义镜像使用 buildx 和 GitHub Actions cache。
- 外部镜像拉取使用有限次数、有限等待的重试。
- Docker Hub、镜像拉取、DNS 或 runner 网络故障标记为 `INFRA`，不能计作产品断言通过。
- 基础设施失败仍使 job 失败，以便显式处理，而不是静默跳过。

## 超时与清理

- 场景超时后立即采集日志，再终止该场景的进程和容器。
- 对仍存活的测试 Go 进程先发送 `SIGQUIT` 采集 goroutine dump，再终止。
- 清理包括容器、Compose 网络、TUN 设备、测试进程、服务端口和测试创建的路由。
- 清理失败也进入诊断结果，不能覆盖原始失败原因。
- 所有命令都有退出状态检查；路由/网络查询失败不能被 shell 管道转换成空结果后误判为清理成功。

## 失败诊断与 Artifacts

每个场景生成：

```text
e2e/artifacts/<group>/<scenario>/
├── scenario.log
├── client-a.log
├── client-b.log
├── server.log
├── docker.log
├── network.txt
├── routes.txt
├── processes.txt
└── result.json
```

`result.json` 至少包含：

- 场景名；
- `PASS`、`FAIL`、`INFRA` 或 `TIMEOUT`；
- 耗时（毫秒）；
- 主日志路径；
- 失败原因（若有）。

失败时采集：

- `docker compose ps`、完整容器日志和网络 inspect；
- 客户端/server 日志、路由表、DNS 配置、`ss -lntup` 和进程列表；
- 存活测试进程的 goroutine dump；
- 经脱敏处理的场景配置。

使用 `actions/upload-artifact@v4`，在 `always()` 时上传，每组一个 artifact，保留 7 天。job 汇总输出所有失败场景及状态。

## 失败与 Flaky 处理

- 不自动重跑整个失败场景来隐藏偶发问题。
- 同一实现连续失败必须作为产品或测试缺陷处理。
- `FAIL`、`INFRA`、`TIMEOUT` 都使对应 matrix job 失败。
- 如果测试框架自身错误，修复框架而不是降低产品断言。
- 路由、进程、端口和网络的缺失断言必须在查询失败时 fail closed。

## 实施顺序

1. 场景 runner、结果格式、超时、清理和 artifact 框架。
2. `protocol-network` 场景。
3. `failure-reconnect` 场景。
4. `lifecycle-cleanup` 场景。
5. `peer-tunneling` 场景。
6. 四组 matrix 接入，并通过真实 PR 验证。

## 验收标准

- 每个 PR 运行全部四组，没有因分组或路径过滤而遗漏。
- 所有场景通过，任一失败都会阻塞合并。
- 失败时上传完整日志、网络、路由、进程和 goroutine 诊断。
- `FAIL`、`INFRA` 和 `TIMEOUT` 能明确区分。
- 场景结束后没有残留容器、网络、进程、端口或路由。
- 不向 PR 暴露 secrets，不修改 runner 主机网络。
- 工作流通过 `actionlint`，并在真实 PR 上验证 matrix、artifacts 和清理。
- 现有 Go、Docker e2e、Linux TUN 和双客户端 peer 测试保持通过。
- Android 仍由独立工作流负责，不把 Docker 结果冒充 Android 验证。
