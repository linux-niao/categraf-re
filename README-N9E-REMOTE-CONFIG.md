# Categraf v0.5.26: N9E HTTP Provider 配置本地持久化改造

## 改造目标

从 N9E HTTP Provider 拉取的配置需要写入客户端本地配置目录；N9E 端配置被修改、禁用或删除后，客户端下一次成功拉取完整配置快照时同步替换/清理本地远端配置，并停止已撤销的采集实例。

## 修改文件

| 文件 | 说明 |
|---|---|
| `inputs/remote_config_store.go` | 新增远端配置落盘、manifest、重启恢复、禁用标记、旧文件清理 |
| `inputs/remote_config_store_test.go` | 新增落盘、更新、删除、禁用及 LocalProvider 优先级测试 |
| `inputs/http_provider.go` | HTTP Provider 加载本地缓存；版本变化时持久化完整快照；禁用/删除后清理并 deregister |
| `inputs/local_provider.go` | N9E 已接管的插件不再由 LocalProvider 重复加载 |
| `agent/metrics_agent.go` | 启动顺序调整为先启动 HTTP Provider，再启动 Local Provider |
| `doc/n9e-http-provider-persistence.md` | 配置方式、文件布局、优先级及运维说明 |

## Windows 覆盖方式

1. 备份现有 Categraf 源码。
2. 将本补丁包内的文件按目录结构覆盖/复制到 Categraf v0.5.26 源码根目录。
3. 确认以下文件存在：
   - `inputs/remote_config_store.go`
   - `inputs/remote_config_store_test.go`
   - `doc/n9e-http-provider-persistence.md`
4. 在 `conf/config.toml` 中启用 HTTP Provider：

```toml
[global]
providers = ["local", "http"]

[http_provider]
remote_url = "https://N9E_HOST/v1/n9e/categraf/configs"
timeout = 5
reload_interval = 120
headers = ["X-N9E-Agent-Token", "THIS_HOST_TOKEN"]
```

如果原文件已经存在相同 TOML 段，只修改字段，不要重复添加段落。Token 使用 N9E 中为当前主机签发的 Token。

5. 使用与源码 `go.mod` 要求匹配的 Go 版本构建 Categraf。

## 本地文件行为

远端配置写入：`conf/input.<plugin>/n9e-remote-<sha256(checksum)>.<ext>`。

远端配置清单保存在：`conf/.n9e-remote/manifest.json`。

- 新版本快照写入成功后，清理旧的 `n9e-remote-*` 文件。
- 普通本地配置文件不会被覆盖或删除。
- 插件被 N9E 接管期间，LocalProvider 会跳过整个插件目录，避免 local/http 两个 Provider 重复启动同一插件；HTTP Provider 使用远端配置运行。
- 插件最后一条远端配置在 N9E 禁用/删除后，远端配置文件会被删除，并写入 `disabled_inputs` 标记。原有本地文件保留但不会启动，防止重启后又把该插件启用。
- 只禁用一个插件的部分配置时，只删除对应远端文件，其他仍有效的远端配置继续运行。
- 客户端会在启动时先恢复上次成功落盘的配置，再请求 N9E；N9E 暂时不可用时继续使用缓存。

## 验证

- 修改文件均已执行 `gofmt`。
- 持久化辅助逻辑的独立测试通过：5 项。
- 完整 Categraf `go test ./inputs` 未能在制作环境运行：该源码 `go.mod` 声明 `go 1.26.11`，制作环境只有 Go 1.23.2，且工具链下载网络不可用。请在你的开发机使用满足 `go.mod` 的 Go 版本执行测试及完整构建。

测试命令：

```powershell
go test ./inputs

go build -o categraf.exe .
```

请按仓库原有 Makefile/构建脚本决定实际 build target。
