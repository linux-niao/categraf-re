# Categraf 增强版

基于 [Categraf](https://github.com/n9e/categraf) 0.5.26 进行二次开发(大部分用GPT)，增加机器身份识别、Agent Credential、gRPC 双向流以及 N9E 远程配置主动接收能力。

> 本仓库与 N9E、FE 分开维护。上游原版变更与本项目自定义修改分别见 [CHANGELOG-UPSTREAM.md](CHANGELOG-UPSTREAM.md) 和 [CHANGELOG.md](CHANGELOG.md)。

## 核心能力

### Machine Identity

- 支持 Linux、Windows、macOS 机器 UUID 获取。
- 规范化机器 UUID 并生成 Machine Fingerprint。
- 生成稳定 Agent ID，并将身份数据保存在 `conf/.n9e-agent/identity.json`。
- 支持同一机器重装后的身份恢复及指纹冲突检测。

### Agent Registration & Credential

- 使用 Enrollment Token 完成首次注册。
- 服务端签发独立 Agent Credential，客户端持久化凭据。
- 区分临时服务端故障和明确的凭据拒绝，避免短暂故障导致本地凭据被误清理。

### gRPC Bidirectional Streaming

- 增加 gRPC 双向流客户端。
- 默认保留原 IBEX 通信模式；通过 `use_grpc` 显式启用 gRPC。
- 支持接收 Agent 控制消息、任务信息、配置快照及配置 ACK。
- 支持断线重连和重连后的全量配置同步。

### Remote Configuration Push

- 接收 N9E 服务端主动推送的采集配置。
- 校验配置格式和 SHA-256 Checksum。
- 配置文件原子落盘，维护本地 Manifest。
- 更新运行中的插件，并对配置应用结果发送 ACK。
- 支持禁用/删除配置的状态同步，避免旧远端配置在重启后重新启用。

## 配置入口

- 主配置：`conf/config.toml`
- IBEX/gRPC：`[ibex]`
- Heartbeat / Enrollment：`[heartbeat]`
- 配置字段详见 [docs/configuration.md](docs/configuration.md)。

## Remote Write 兼容

gRPC 控制面不替代指标数据上报。原有 `[[writers]]` URL 保持原样，例如：

```toml
[[writers]]
url = "http://N9E_PUSHGW:17000/prometheus/v1/write"
agent_auth = true
```

请将示例地址替换为现有部署的 PushGW 地址；无需因为启用 gRPC 而修改原 Remote Write 路由。

## 本地身份与远端配置目录

```text
conf/.n9e-agent/identity.json
conf/.n9e-remote/manifest.json
conf/input.<plugin>/n9e-remote-<checksum>.<ext>
```

## Documentation

- [客户端配置说明](docs/configuration.md)
- [gRPC 双向流与配置主动下发](docs/grpc-and-config-push.md)
- [机器身份与凭据](docs/machine-identity.md)

## Upstream

https://github.com/n9e/categraf
