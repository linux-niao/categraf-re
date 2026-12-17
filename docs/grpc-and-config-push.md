# gRPC 双向流与配置主动下发

## 连接与协议

- Categraf 主动连接 N9E 的 gRPC 服务地址（`[ibex].servers`）。
- `Connect` 双向流承载 hello、heartbeat、任务状态、配置快照和 ACK。
- `GetTaskMeta` 使用 unary gRPC 方法。
- 当前定制协议使用双方约定的 `n9e-json` JSON codec；客户端和服务端版本应配套升级。

## 配置应用流程

1. N9E 计算 Agent 应接收的完整配置快照。
2. 服务端通过现有 gRPC Stream 主动发送快照。
3. Categraf 校验配置格式及 SHA-256 Checksum。
4. Categraf 原子写入远端配置文件和 Manifest。
5. 更新运行中的采集插件，并向服务端返回配置 ACK。
6. 断线重连后接收完整快照；空快照用于撤销旧的远端配置。

## 文件布局

```text
conf/.n9e-agent/identity.json
conf/.n9e-remote/manifest.json
conf/input.<plugin>/n9e-remote-<checksum>.toml
```

远端同步器只管理 `n9e-remote-` 前缀文件，普通本地配置文件不应被覆盖或删除。

## 切换注意

两端开关必须协调：先部署并启动 N9E gRPC Listener，再将 Categraf `use_grpc=true`。回退时先将 Categraf 改回 `false`，再将 N9E 改回 `false`。切换期间确认 Agent 连接端口的协议模式一致。
