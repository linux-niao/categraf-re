# N9E HTTP Provider 本地配置持久化

本改造针对 Categraf v0.5.26 的 `inputs.HTTPProvider`，让 N9E 返回的完整配置快照落盘，并在配置变化时覆盖更新。

## 配置启用

`conf/config.toml` 中启用 HTTP Provider，例如：

```toml
[global]
providers = ["local", "http"]

[http_provider]
remote_url = "https://n9e.example.com/v1/n9e/categraf/configs"
timeout = 5
reload_interval = 120
headers = ["X-N9E-Agent-Token", "<当前主机的Token>"]
```

如果当前配置已经有 `[global]` 或 `[http_provider]` 段，只修改对应字段，不要重复创建 TOML 段。

## 文件落盘规则

远端配置写入 Categraf 正常插件目录：

```text
conf/
├── .n9e-remote/
│   └── manifest.json
└── input.mysql/
    ├── mysql.toml                 # 原有本地文件，保留
    └── n9e-remote-<checksum>.toml  # N9E 下发的远端配置
```

远端配置文件使用校验和的 SHA-256 摘要生成文件名，支持 TOML、YAML、JSON。写入采用临时文件加 rename；整个配置快照写成功后才更新 manifest。旧版本远端文件会在新 manifest 提交后清理。

## 本地与远端优先级

一个插件一旦由 N9E 管理，远端配置就是该插件的权威配置。LocalProvider 会跳过这个插件的整个 `input.<plugin>` 目录，避免同一个插件同时被 local/http 两个 Provider 加载而重复采集。普通本地文件不会被改写或删除，但在远端托管期间不会启动。

HTTP Provider 仍然直接从内存中的远端配置创建输入；落盘文件用于持久化、审计和重启恢复。

## 禁用或删除

服务端返回的是该主机当前完整有效配置集合。N9E 禁用/删除配置后，版本变化，下一次成功轮询会将其从完整快照中移除：

- 删除对应的 `n9e-remote-*` 文件；
- 更新 `.n9e-remote/manifest.json`；
- 如果某插件已没有任何远端配置，将它记录到 `disabled_inputs`；
- 停止运行中的远端输入；
- 后续重启时 LocalProvider 仍跳过该插件，避免遗留本地配置重新启用它。

如果只是禁用某插件的其中一条远端配置，而该插件还有其他有效远端配置，只删除该条配置文件，不会停掉其他配置。

## 断网与重启

Categraf 启动时先读取 manifest 和本地远端配置文件，然后再请求 N9E。即使 N9E 暂时不可用，也会继续使用最后一次成功落盘的远端配置。远端配置更新必须在磁盘持久化成功后才切换内存版本和运行状态。

## 运维注意

- 不要手动修改 `n9e-remote-*` 文件或 `.n9e-remote/manifest.json`。
- 不要把普通本地文件命名为 `n9e-remote-*`，该前缀由远端 Provider 保留。
- 某插件被 N9E 接管后，原有本地配置文件会保留但不加载；N9E 禁用后仍保持禁用状态。如果需要将该插件重新交还给纯本地配置管理，需要在确认远端托管关系结束后清理 manifest 中该插件的 `managed_inputs`/`disabled_inputs` 记录，再重启 Categraf。
- N9E 下发内容必须是当前 Categraf 插件支持的配置格式及配置字段。
