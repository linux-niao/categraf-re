# Categraf 客户端配置说明

配置文件：`conf/config.toml`。

## `[ibex]`：IBEX / gRPC

```toml
[ibex]
enable = true
interval = "1000ms"
servers = ["n9e-control.example.com:20090"]
use_grpc = false
# enrollment_token = "从 N9E 注册凭证页面获取"
# grpc_token = "兼容旧版逐主机 Token；自动 Enrollment 场景通常不需要"
# grpc_use_tls = true
# grpc_ca_file = "/etc/categraf/n9e-ca.crt"
# grpc_server_name = "n9e-control.example.com"
```

| 配置项 | 默认/示例 | 说明 |
|---|---|---|
| `enable` | `true` | 启用 IBEX Agent；既有配置。 |
| `servers` | N9E gRPC/IBEX 地址 | 既有服务器地址列表；应填写 Agent 可访问的服务地址，不填写内部 Bridge 地址。 |
| `interval` | `1000ms` | 既有 IBEX 间隔。 |
| `use_grpc` | `false` | 新增模式开关；`false` 使用旧 IBEX，`true` 使用 gRPC 双向流。 |
| `enrollment_token` | 未配置 | 新增批次注册凭据；首次注册/授权恢复时使用。请勿提交真实 Token。 |
| `grpc_token` | 未配置 | 旧版逐主机 Token 兼容字段；自动 Enrollment 模式通常不需要人工配置。 |
| `grpc_use_tls` | `false` | 新增 TLS 开关；生产环境建议开启。 |
| `grpc_ca_file` | 未配置 | 新增私有 CA 证书路径。 |
| `grpc_server_name` | 未配置 | 新增 TLS ServerName 覆盖项。 |

## `[heartbeat]`：Agent Registry

```toml
[heartbeat]
enable = true
url = "https://n9e.example.com/v1/n9e/heartbeat"
agent_url = "https://n9e.example.com/v1/n9e/agent/heartbeat"
allow_insecure_agent_auth = false
interval = 10
```

| 配置项 | 默认/示例 | 说明 |
|---|---|---|
| `agent_url` | 空 | 可选显式 Agent Registry 注册/心跳 URL；按当前客户端默认逻辑可留空。 |
| `allow_insecure_agent_auth` | `false` | 仅隔离测试允许 HTTP；生产必须使用 HTTPS 并保持 `false`。 |

`url`、`enable`、`interval` 是原有 Heartbeat 配置。

## Remote Write 保持独立

```toml
[[writers]]
url = "http://N9E_PUSHGW:17000/prometheus/v1/write"
agent_auth = true
```

此处仅示例原有数据上报配置。启用 gRPC 控制面不要求修改 Remote Write URL。

## 敏感信息

- 不要将真实 Enrollment Token、Agent Credential、内部服务密钥或私钥提交到 Git。
- 限制 `conf/config.toml` 与 `conf/.n9e-agent/identity.json` 的文件权限。
- 生产环境使用 TLS，并校验证书 CA 与 SAN。
