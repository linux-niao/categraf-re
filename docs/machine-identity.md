# Machine Identity 与 Credential

## 三种不同凭据/标识

| 名称 | 用途 | 是否为认证秘密 |
|---|---|---|
| Enrollment Token | 首次注册或授权恢复 | 是，需保密 |
| Agent Credential | Agent 后续身份认证 | 是，需保密 |
| Machine Fingerprint | 机器身份识别及恢复匹配 | 否，不是独立认证因子 |

## 本地持久化

```text
conf/.n9e-agent/identity.json
```

客户端在本地保存 Agent ID、机器指纹来源和 Agent Credential 等身份数据。服务端只保存 Credential Digest，不保存 Credential 明文。

## 克隆与重装

- 同一机器重装后，如果机器 UUID 保持不变，可按服务端策略恢复原身份。
- 系统镜像或虚拟机完整克隆若保留相同 VM UUID，可能产生相同 Fingerprint；应在虚拟化平台为克隆实例生成新的 UUID。
- 不要把一台机器的 `identity.json` 复制到其他机器。
