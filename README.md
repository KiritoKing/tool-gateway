# Tool Gateway

每个平台配置一个插件。在执行主机上安装工具、维护登录，给每个 Agent 分配独立的服务账号。Agent 只连一个 Streamable HTTP 地址 `/mcp`。管理操作全部留在 CLI。单个 Go 程序可直接运行，无需 Docker、数据库或常驻管理网页。

## 先用 AI HOT 跑通

从源码构建需要 Go 1.26.3。已解压预编译包的用户可以直接进入含有 `gateway` 和 `examples` 的目录，跳过构建。以下命令使用同一个 shell，随机值仅用于本次本地演示。

```sh
go build -trimpath -o gateway .
```

```sh
export GATEWAY_READER="$(openssl rand -hex 32)"
./gateway validate --config examples/quickstart.yaml
./gateway --config examples/quickstart.yaml doctor
./gateway --config examples/quickstart.yaml auth status aihot
./gateway serve --config examples/quickstart.yaml &
gateway_pid=$!
```

看到监听日志后，用已安装的 MCPorter 发现工具、读取一条周报并停止演示。

```sh
mcporter --config examples/mcporter.json list gateway --schema
mcporter --config examples/mcporter.json call gateway.aihot_weeklies limit=1 --output text
kill "$gateway_pid"
unset GATEWAY_READER
```

默认仅监听 `127.0.0.1:8787`。其他 MCP 客户端使用 `http://127.0.0.1:8787/mcp`，通过客户端的安全配置传入 `Authorization: Bearer <服务账号值>`。每个客户端只需要自己的账号。使用支持自定义请求头的客户端。MCPorter 的配置示例引用环境变量，具体工具说明可以按需加载。Skill 可独立提供工作流程，网关不加载 Skill。

## 选择运行位置

| 示例 | 所在主机 | 用途 | 启动时必需的服务账号环境变量 |
|---|---|---|---|
| `quickstart.yaml` | 任意 | 仅 AI HOT | `GATEWAY_READER` |
| `gateway.yaml` | 桌面或已有本地工具的主机 | 四个插件，Obsidian 使用本机命令，小红书使用本机 HTTP MCP | `GATEWAY_READER`、`GATEWAY_OPS` |
| `desktop.yaml` | 已登录的工作电脑 | 仅把两个桌面工具提供给中心 | `DESKTOP_RELAY` |
| `lxc.yaml` | 无 GUI 的中心节点 | 本地 AI HOT、Sentry 及桌面工具 | `GATEWAY_READER`、`GATEWAY_OPS` |

需要跨机时，工作电脑上运行 `./gateway serve --config examples/desktop.yaml`。预先启动 Obsidian 和兼容示例的小红书 Playwright MCP。两者依赖的浏览器和应用登录态保留在这台电脑。桌面端和中心端通过各自的密钥管理方式注入同一个高熵 `DESKTOP_RELAY`。中心账号必须使用其他独立随机值。不要把上游账号、浏览器调试端口或 Cookie 暴露给 Agent。

中心节点通过已有的私网 SSH 访问桌面。先核对主机身份并配置限目的地的端口转发权限。把下面的 `desktop` 换成已配置并验证的主机名。隧道和网关分别由进程管理器维护。

```sh
ssh -NT -o BatchMode=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -L 127.0.0.1:18788:127.0.0.1:8788 desktop
```

在中心节点另一个终端运行以下命令。

```sh
./gateway validate --config examples/lxc.yaml
./gateway --config examples/lxc.yaml auth status xhs
./gateway --config examples/lxc.yaml auth status obsidian
./gateway serve --config examples/lxc.yaml
```

若电脑上仅有小红书，中心可直接转发桌面的 `127.0.0.1:13334` 到中心的同一回环端口，改用 `plugins/xhs.yaml`，省去桌面网关。保持端口一致以满足该上游对 Host 的校验。已有受保护的远程 MCP 可直接配置 `mcp.url`。

`examples/gateway.service` 是 LXC 中使用 systemd 的模板。假设已准备好专用系统用户、`/opt/tool-gateway/gateway`、`/etc/tool-gateway/lxc.yaml` 和同级 `plugins/`，由运维侧安全注入服务环境。环境文件应限制为仅管理员可读。示例保持回环监听。要给 tailnet 中其他设备使用，可将监听地址改成网关自己的 Tailscale IP 并限定网络 ACL，或在回环地址前放置私网 HTTPS 入口。不要把未经保护的 HTTP 暴露到公网。本版未实现 ChatGPT 云端的 OAuth 接入，也未验证该客户端能访问你的私网。

## 维护 CLI

本版采用 Cobra，兼容第一版的 `list`、`login`、`status`、`import-openapi` 和原有单横线长参数。服务端配置兼容第一版。升级时保留环境变量和各平台登录位置，先验证配置再重启。旧程序无法读取新增的 `disabled` 字段，回退时请恢复升级前配置。依赖取舍见 [基建选型](REUSE.md)。

```sh
./gateway version
./gateway completion zsh
./gateway --config examples/gateway.yaml plugin list
./gateway plugin inspect xhs --config examples/gateway.yaml --json
./gateway --config examples/gateway.yaml tool list --plugin obsidian
./gateway --config examples/gateway.yaml tool inspect obsidian_count
./gateway --config examples/gateway.yaml account list --json
./gateway --config examples/gateway.yaml auth login xhs
```

`validate` 只检查声明，`doctor` 还检查本机所需命令和凭据是否就绪。`auth status [NAME]` 才会连接上游或执行探针。列表、检查、诊断与编辑命令支持 `--json`，`--verbose` 诊断输出到标准错误。没有上游凭据时 `doctor` 可以返回非零，相关工具会离线。缺少**网关服务账号**凭据时 `serve` 拒绝启动。

### 试用配置管理

以下操作使用临时配置副本。变更命令默认校验候选并概述动作，加 `--apply` 才写入本地 YAML。`plugin add` 的路径相对于主配置文件。`account create` 只登记环境变量名，权限初始为空。请通过安全渠道在服务环境中提供账号值。

```sh
lab="$(mktemp -d)"
cp -R examples/plugins "$lab/"
cp examples/quickstart.yaml "$lab/gateway.yaml"
cfg="$lab/gateway.yaml"
./gateway --config "$cfg" plugin add plugins/obsidian.yaml
./gateway --config "$cfg" plugin add plugins/obsidian.yaml --apply
./gateway --config "$cfg" account create notes --token-env GATEWAY_NOTES --apply
./gateway --config "$cfg" account grant notes obsidian_count --apply
./gateway --config "$cfg" plugin disable obsidian --apply
./gateway --config "$cfg" plugin enable obsidian --apply
./gateway --config "$cfg" account revoke notes obsidian_count --apply
./gateway --config "$cfg" plugin remove obsidian --apply
./gateway --config "$cfg" validate --json
```

停用保留工具定义和原授权，不连接上游，也不运行登录命令。移除前先撤销引用该插件的授权。移除只改主文件，插件文件保留。主配置至少保留一个账号和一个插件。编辑时不支持 YAML 别名、合并键或写穿符号链接。请先备份配置，保存时 YAML 排版可能变化。修改后要让正在运行的服务重新加载，增加账号环境变量则需重启服务。

### 从现有 MCP 生成插件

```sh
./gateway import mcp http://127.0.0.1:13334/mcp --name xhs --tool check_login_status=status
```

命令连接指定端点确认白名单，向标准输出写入 YAML，供审核后保存。多项映射重复传 `--tool`。需要认证时用 `--auth-env 环境变量名`，Sentry 个人令牌另加 `--auth-scheme Sentry-Bearer`。使用 `--json` 时只打印映射摘要。候选文件不含账号授权，也不会自动添加探针。

## 维护与迁移

- `validate` 静态校验插件、工具名、参数和 ACL。`list` 查看声明清单。实际发现以服务账号在 `/mcp` 上的 `tools/list` 为准。
- `auth status NAME` 以当前 CLI 环境重新连接插件，运行指定探针，仅报告结果。未配置探针的远端显示 `discovered`，只代表发现成功。未配置探针的纯本地插件报告 `no probe`。探针由管理员明确选择，只用无副作用的工具。它不代表后台服务正在运行。
- `auth login NAME` 显示登录说明。插件可选声明固定的 `login_argv` 命令，必须由维护者显式加 `--run` 才会在当前终端执行。登录后用 `auth status` 复查。小红书由电脑上的浏览器完成登录，调用方无需复制会话。个人 Sentry 令牌更新后需要重启中心服务。没有自动 OAuth 刷新或凭据同步服务。
- 上述命令都可以加 `--config PATH`，默认读取当前目录的 `gateway.yaml`。用绝对路径或在正确工作目录运行。新增插件时在 `plugins` 中加入相对路径，再按账号加入完整工具名。未知授权、重名、无效配置会被拒绝。工具发现和直接调用都执行同一授权。
- `kill -HUP <网关进程号>` 重新读取 YAML 并重新发现上游，替换前等待在途调用结束。错误配置保留上一次有效配置。未连接的 MCP、缺失的 CLI 与未配置凭据的 GET 会暂时从清单中剔除。恢复后重新加载，客户端重新发现。若配置的某个上游工具消失，该插件的整组 MCP 映射暂时下线。端口与进程环境变量变更需要重启。上游断线后没有自动重放调用。
- 换机器时复制程序和已审核的 YAML，分别从受管位置注入服务账号及上游密钥。普通客户端只迁移网关 URL 与各自账号引用。若执行主机也迁移，需恢复 CLI 依赖和上游授权，不能保证浏览器会话跨机可用。

## 一个插件如何描述一个平台

以 `examples/plugins/` 为准。`name` 决定前缀，`mcp.tools` 把上游原名映射成本地别名。`tools` 可同时声明多个带封闭对象 JSON Schema 的 `argv` 或 `get` 工具。`health.tool` 指向插件内的短名，`args` 提供参数，`match` 对文本结果做正则匹配。发给 MCP 的最终名称为 `平台_别名`。

- `obsidian.yaml` 默认仅授权计数。`read` 和 `append` 固定在已有的 `Gateway Inbox.md`，示例账号均无这两项权限。授权前在命令名后插入固定的 `vault=名称` 参数，核实文件与同步策略。跨机需要同时调整桌面授权、中心映射和中心授权。CLI 需要运行中的桌面应用。避免在无 GUI 的 LXC 上直接启动它。
- `xhs.yaml` 只映射 `check_login_status`。返回可能含用户信息，只给可信账号。无发布权限。
- `sentry.yaml` 使用 [Sentry 官方 HTTP MCP](https://github.com/getsentry/sentry-mcp) 和 `Sentry-Bearer`。`SENTRY_ACCESS_TOKEN` 由中心管理。示例独立的 operations 账号可用 `find_organizations`。若给 URL 增加组织约束，请检查可发现的工具。不要混用 MCP OAuth 的 `Bearer` 和上游个人令牌。
- `aihot.yaml` 源自 [AI HOT 的接口定义](https://aihot.news/openapi-v1.json)，缩短描述并增加探针。可重新生成到独立文件审阅。导入只解析本地文件，不访问外部引用，不自动启用插件或授予权限。

```sh
curl --compressed -fsS https://aihot.news/openapi-v1.json -o openapi-v1.json
./gateway import openapi openapi-v1.json --name aihot --operation weeklies > candidate.yaml
diff -u candidate.yaml examples/plugins/aihot.yaml
```

OpenAPI 导入范围为 OpenAPI 3 的单个公开 GET、一个固定服务器、固定路径、简单标量查询参数和 JSON 响应。可选头部跳过。鉴权、复杂序列化与写操作需单独设计。手写 `get` 可通过 `auth_env` 使用 Bearer。CLI 逐项填充 `{参数名}`，要求全部参数必填，直接启动可执行文件，不拼 shell。CLI 默认只继承基本系统环境。配置和上游均属于受信代码，不能让模型自行提交或修改插件。ACL 控制工具粒度，不能自动隔离同一工具内的组织、笔记或浏览器身份。按资源隔离时应使用独立上游授权与受限工具定义。

## 验证

```sh
go mod verify
go vet ./...
go test -race -cover ./...
```

离线用合成数据验证授权、代理、导入、错误与重载。以下两项另需本机的 MCPorter、已打开的 Obsidian 和已登录的小红书服务。第一项还需要 AI HOT 网络访问。第二项用临时内存密钥在回环地址上建立真实 SSH 转发，只允许到测试桌面进程，结束后退出。两者均不向 Sentry 传真实令牌。

```sh
python3 checks/smoke.py ./gateway
uv run --no-project --with asyncssh==2.24.2 python checks/tunnel.py ./gateway
```

## 自动发布

[下载最新版本](https://github.com/KiritoKing/tool-gateway/releases/latest) · [查看流水线](https://github.com/KiritoKing/tool-gateway/actions/workflows/ci.yml)

在 PR 中递增根目录的 `VERSION`，使用不带 v 的稳定版本号，例如 `0.2.1`。CLI 从这个文件嵌入版本。PR 和 main 推送都会校验版本、依赖，运行 vet 和竞态测试，打包 Linux amd64、macOS arm64，并在 Linux 上解包验证。版本不变时只运行检查。合并递增版本的 PR 后，流水线自动在通过检查的 main 提交上创建标签和 GitHub Release，复用检查阶段的两个压缩包和 SHA256SUMS。无须手工打标签或上传文件。发布不会修改已安装的实例。

在干净的 checkout 中运行 `bash scripts/test-version.sh` 和 `bash scripts/package.sh dist` 可本地演练。目标目录必须尚不存在。在下载目录运行 `shasum -a 256 -c SHA256SUMS` 校验压缩包，解包后在包内再次执行同一命令校验二进制。遇到发布失败先核对该版本的标签和草稿，禁止将已有标签移到其他提交。
