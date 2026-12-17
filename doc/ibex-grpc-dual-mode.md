# Nightingale 9.4.0 + Categraf 0.5.26：IBEX / gRPC 双模式改造

## 交付目标

- 保留原有 IBEX TCP + MessagePack + `net/rpc` 路径。
- 默认使用旧 IBEX：Nightingale `[Ibex].UseGRPC=false`，Categraf `[ibex].use_grpc=false`。
- 两端都开启开关后，Categraf 使用 gRPC/HTTP2 双向流替代远程 IBEX TCP RPC。
- gRPC 模式保留原 IBEX 任务业务：`Server.Report`、`Server.GetTaskMeta` 仍由原 IBEX 服务处理。
- 增加 N9E → Categraf 主动配置推送、客户端落盘、热加载/停用、ACK、重连全量同步。

## 重要协议说明

当前改造的 gRPC transport 使用标准 gRPC over HTTP/2，但应用消息采用双方约定的 `n9e-json` 自定义 JSON codec，不是生成的 Protobuf stubs。这样可以先避免两个仓库都引入 `.proto` 生成流程；N9E 与 Categraf 的 wire structs、JSON tags 和 codec 名必须保持一致。将来如果需要非 Go Agent，可再把 wire contract 迁移为 protobuf。

`Connect` 是真正的 gRPC 双向流：心跳、任务状态、配置 ACK 和服务器配置推送共用一条流。`GetTaskMeta` 为 unary gRPC 方法，继续桥接原 IBEX 的同名方法。

## 一、配置开关

### Nightingale 9.4.0

在 `etc/config.toml` 的 `[Ibex]` 段：

```toml
[Ibex]
Enable = true
UseGRPC = true
RPCListen = "0.0.0.0:20090"
# 默认空值时，gRPC 使用 RPCListen 的端口。
# GRPCListen = "0.0.0.0:20090"
# 内部旧 IBEX RPC bridge 仅允许 loopback；不要开放防火墙。
# GRPCBridgeListen = "127.0.0.1:20091"
# 生产环境建议开启 TLS。
GRPCUseTLS = true
GRPCCert = "/etc/n9e/grpc-server.crt"
GRPCKey = "/etc/n9e/grpc-server.key"
```

- `UseGRPC=false`：原有 `ibex.ServerStart(...)` 的 RPCListen 与旧协议路径保持不变。
- `UseGRPC=true`：公网/Agent 连接的 `RPCListen` 端口由 gRPC 接管；原 IBEX TCP RPC 服务仍然启动，但改为监听 `GRPCBridgeListen`（默认 `127.0.0.1:20091`），只供同机 gRPC bridge 调用。
- `GRPCListen` 为空时复用 `RPCListen`，避免默认需要新增防火墙端口。
- `GRPCBridgeListen` 必须是 loopback 地址，且端口不能与 gRPC 端口相同。
- `[Ibex].Enable` 必须为 `true`。

如果通过 Edge 或 Alert 进程接入 Categraf，也需在该节点设置相同的 `[Ibex].UseGRPC=true`，并保证其 `[CenterApi].Addrs` 能访问 Center。Edge/Alert 的 gRPC 节点通过 Center 的 token 校验配置 API 获取主机配置快照；原任务 Report/GetTaskMeta 仍桥接本机原 IBEX 服务。

### Categraf v0.5.26

在 `conf/config.toml`：

```toml
[ibex]
enable = true
servers = ["n9e-agent.example.com:20090"]
interval = "1000ms"
use_grpc = true
grpc_token = "为当前主机签发的独立 Agent Token"
grpc_use_tls = true
grpc_ca_file = "/etc/categraf/n9e-grpc-ca.crt"
# 证书 SAN 与连接域名不同时再配置：
# grpc_server_name = "n9e-agent.example.com"
```

每台主机都必须使用自己在 N9E 生成的 Token，不要在多台主机之间共用。管理员可调用 `POST /api/n9e/categraf/agent-token`，请求体为 `{"ident":"主机 ident"}`，返回值中的 `token` 只展示一次，复制到该主机的 `grpc_token`。`servers` 填写对 Categraf 可访问的 N9E Center/Edge/Alert gRPC 地址，不要填写内部 `GRPCBridgeListen`。

**切换时必须协调两端开关**：先部署/启动 N9E gRPC listener，再把 Categraf `use_grpc=true`；回退时先将 Categraf 改回 `false`，再将 N9E 改回 `false`。gRPC listener 替换原公网 IBEX listener 后，旧客户端不能继续用旧 MessagePack 协议连接该端口。

## 二、配置下发行为

1. 管理员在 N9E 创建、编辑、禁用或删除采集配置。
2. N9E 写数据库后向 Redis Pub/Sub 发布配置变更事件。
3. 当前已连接的 gRPC stream 收到通知，服务端按 Agent ident 和业务组计算完整配置快照并主动发送。
4. 每 30 秒额外执行一次快照 reconciliation，以覆盖设备业务组变化等非配置 CRUD 事件。
5. Categraf 校验格式、SHA-256 checksum，先原子写入本地文件和 manifest，再更新运行中的插件，并回传 `config_ack`。
6. 断线重连后服务端始终发送完整快照；即使版本为空或无任何配置，也会发送空快照，以撤销客户端旧的远端配置。
7. 客户端保留上一次成功落盘的远端配置，N9E 短时不可用时可在重启后恢复。

远端文件位于 `conf/input.<plugin>/n9e-remote-<checksum>.toml|yaml|json`，状态清单位于 `conf/.n9e-remote/manifest.json`。只有带 `n9e-remote-` 前缀的文件由远端同步器清理；普通本地配置文件不删除。N9E 管理的插件会被 LocalProvider 跳过，防止本地和远端配置重复启动。插件被 N9E 禁用或配置快照中不再出现时，会写入 disabled/managed 标记，避免 Categraf 重启后旧本地文件使其重新启用。

## 三、消息和任务兼容

- gRPC 双向流 `Connect`：传输 hello、heartbeat、任务状态、配置快照、配置 ACK。
- gRPC unary `GetTaskMeta`：获取执行任务所需的 script/args/account/stdin。
- gRPC 服务将 `Server.Report`、`Server.GetTaskMeta` 桥接到本机 loopback 的原 IBEX TCP + MessagePack 服务，因此原有任务数据库、任务调度、任务 HTTP API、任务处理业务不复制、不重写。
- `UseGRPC=false` 时 Categraf 原 `client.Call("Server.Report", ...)`、原连接探测和原 `Meta()` 路径继续使用；Nightingale 原 `ibex.ServerStart(...)` 参数和 RPCListen 保持原值。

## 四、涉及文件

### Nightingale

- `conf/conf.go`、`etc/config.toml`：增加 `UseGRPC`、gRPC listener、TLS 配置。
- `center/ibexgrpc/`：gRPC wire、服务端、连接 session、legacy bridge、配置 snapshot/ACK、Redis Pub/Sub。
- `center/center.go`、`cmd/edge/edge.go`、`alert/alert.go`：按开关启动旧 IBEX bridge 与 gRPC listener；默认分支保留旧行为。
- `center/router/router_categraf_remote_config.go`、`models/categraf_remote_config.go`：配置 CRUD 通知和包含 disabled tombstone 的快照。
- `go.mod`：新增 gRPC 依赖。

### Categraf

- `config/config.go`、`conf/config.toml`：新增 `use_grpc`、token、TLS 参数。
- `ibex/grpcclient/`：gRPC 客户端、双向 stream、wire 消息。
- `ibex/heartbeat.go`：开关分支；默认旧 heartbeat 路径不变，gRPC 模式复用任务上报/分配语义。
- `ibex/client/cli.go`：gRPC 模式用 unary `GetTaskMeta`；默认仍走旧 RPC。
- `inputs/grpc_remote_provider.go`、`inputs/remote_config_store.go`：快照校验、原子持久化、manifest、禁用、热更新。
- `inputs/local_provider.go`、`inputs/provider_manager.go`、`agent/metrics_agent.go`：防止 local/http/grpc 重复加载，并保证先恢复远端托管状态。

## 五、编译和验证

本交付环境只有 Go 1.23.2，而两个原仓库的 `go.mod` 分别要求 Go 1.25.0 和 Go 1.26.11，因此这里无法完成目标版本编译/测试；已运行 `gofmt`。这不代表目标环境构建通过。

使用各项目要求的 Go 版本，在 Nightingale 根目录执行：

```powershell
go mod tidy
go test ./center/ibexgrpc ./center/router ./models
go build -o n9e-center.exe ./cmd/center
go build -o n9e-edge.exe ./cmd/edge
go build -o n9e-alert.exe ./cmd/alert
```

在 Categraf 根目录执行：

```powershell
go test ./inputs ./ibex/...
go build -o categraf.exe .
```

请特别在测试环境验证以下场景：

1. 两端开关为 false，旧 IBEX 客户端能正常 Ping、Report、GetTaskMeta。
2. 两端开关为 true，Categraf 能完成 gRPC TLS/Token 认证和初始全量快照。
3. N9E 新增/修改配置后，已连接 Agent 收到主动推送，无需等待 1 秒心跳或 HTTP 120 秒轮询。
4. N9E 禁用插件后，Agent 写入 tombstone、停止插件，重启后不会从旧本地文件恢复。
5. 删除配置、主机被移出业务组、断线重连、服务端重启时，完整快照能正确清理或恢复。
6. 配置应用失败时客户端发送失败 ACK，服务端后续 reconciliation 重发。
7. Center、Edge、Alert 分别部署时，Agent 能从所配置的节点连接，Edge/Alert 能访问 Center API。

## 六、重要注意事项

- gRPC 明文模式会在网络上传输 Agent Token；生产环境应配置 `GRPCUseTLS=true` 和 Categraf `grpc_use_tls=true`，并验证证书 SAN/CA。
- 新版 Categraf 的 Token 存储在 `conf/config.toml` 中，应限制该文件 ACL，仅允许 Categraf 服务账号和管理员读取。
- 旧 IBEX bridge 默认绑定 `127.0.0.1:20091`，不要在防火墙或负载均衡器中暴露此端口。
- 目前 gRPC 自定义 codec 为 JSON（`n9e-json`）而非 protobuf；两端版本必须配套升级。未来多语言 Agent 建议迁移 `.proto`。
- 配置 ACK 当前由 gRPC 服务端记录日志并控制重发；尚未扩展为 N9E 管理 UI 的逐主机持久化 ACK 状态字段。
- 当使用多个 `servers` 时，列表中的节点都必须使用同一通信模式和兼容的 wire 版本。
