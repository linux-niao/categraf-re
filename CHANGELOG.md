# Custom Changelog

本文件只记录本项目相对 Categraf 上游的定制变更。上游版本记录请查看 [CHANGELOG-UPSTREAM.md](CHANGELOG-UPSTREAM.md)。

## gRPC 双向流与配置主动下发

### 新增能力

- 增加 gRPC/HTTP2 双向流客户端，支持主动连接 N9E。
- 增加 `use_grpc` 模式开关，默认保留原 IBEX TCP + MessagePack + `net/rpc` 路径。
- 支持通过双向流接收服务端主动推送的配置快照。
- 支持配置格式及 SHA-256 Checksum 校验。
- 支持配置文件原子落盘、Manifest 持久化、运行时插件更新及 ACK。
- 支持断线重连后的全量配置同步。
- 支持空快照、禁用/删除状态同步，避免旧配置在客户端重启后重新启用。
- 任务 `Report` / `GetTaskMeta` 在 gRPC 模式下与原有 IBEX 任务语义兼容。

### 新增/扩展客户端配置项

配置文件：`conf/config.toml`

| 配置节 | 配置项 | 默认/示例 | 说明 |
|---|---|---|---|
| `[ibex]` | `use_grpc` | `false` | 启用 gRPC 双向流；默认旧 IBEX。 |
| `[ibex]` | `enrollment_token` | 空/未配置 | 批次 Enrollment Token，用于首次注册或授权恢复；注册成功后由服务端签发 Agent Credential。 |
| `[ibex]` | `grpc_token` | 空/未配置 | 兼容旧版逐主机手工 Token 的配置；采用自动 Enrollment 的流程时通常不需要手工填写。 |
| `[ibex]` | `grpc_use_tls` | `false` | gRPC 客户端是否启用 TLS；生产环境建议开启。 |
| `[ibex]` | `grpc_ca_file` | 空 | 私有 CA 证书文件路径。 |
| `[ibex]` | `grpc_server_name` | 空 | 可选 TLS ServerName 覆盖，仅在证书 SAN 与连接主机名不一致时配置。 |
| `[heartbeat]` | `agent_url` | 空 | 可选显式 Agent Registry Enrollment/Heartbeat URL；留空时按客户端默认逻辑处理。 |
| `[heartbeat]` | `allow_insecure_agent_auth` | `false` | 仅隔离测试环境允许非 HTTPS Agent 认证；生产环境必须保持 `false` 并使用 HTTPS。 |

以下为既有配置或复用配置，不应误标为新增：`[ibex].enable`、`[ibex].servers`、`[ibex].interval`、`[heartbeat].enable`、`[heartbeat].url` 和 `[[writers]].url`。

### 本地文件与运行时行为

- Agent 身份与 Credential：`conf/.n9e-agent/identity.json`。
- 远端配置状态：`conf/.n9e-remote/manifest.json`。
- 远端配置文件：`conf/input.<plugin>/n9e-remote-<checksum>.<ext>`。
- 仅清理远端管理前缀文件，不删除普通本地配置文件。
- N9E 管理的插件避免被 LocalProvider 重复加载。

## Machine Identity 与 Credential

- 增加跨平台机器 UUID 读取和规范化。
- 使用版本化 SHA-256 派生 Machine Fingerprint 和 Agent ID。
- 本地持久化 Agent 身份信息。
- 机器指纹不变时保留 Agent ID 和 Credential。
- 机器指纹变化时重新建立身份，并由服务端执行身份冲突校验/恢复策略。
- 明确区分 Enrollment Token、Agent Credential 和 Machine Fingerprint 的用途。

## Enrollment 与错误处理

- Heartbeat/Enrollment 携带 Machine Fingerprint 和 Identity Source。
- 支持重装后向服务端申请恢复身份及重新签发凭据。
- 临时数据库错误与明确 Credential 拒绝分开处理。
- 不因临时服务端异常自动清除本地 Credential。

## 版本记录说明

本项目历史迭代编号 R8～R15 为内部开发编号，不是 Categraf 官方版本号。请以 Git 提交历史和实际 Tag 为准。
