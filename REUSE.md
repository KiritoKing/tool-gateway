# v0.2.0 基建选型

目标是让网关维护者集中管理业务插件、授权和执行位置。评估每个依赖时，先看它能接管哪项职责，再看它引入多少新的配置入口和运行条件。

| 职责 | 采用的实现 | 仍由网关负责 |
|---|---|---|
| 命令组织 | [Cobra 1.10.2](https://github.com/spf13/cobra/releases/tag/v1.10.2) 的命令树、参数约束、帮助、版本与补全，配合 [全局选项](https://cobra.dev/docs/how-to-guides/working-with-flags/) | 旧单横线长选项兼容，命令到领域操作的绑定，脱敏的 JSON 视图 |
| 配置编解码 | 统一为 OpenAPI 依赖图中已有的 [go.yaml.in/yaml/v4](https://pkg.go.dev/go.yaml.in/yaml/v4)，使用严格字段检查、重复键检查、单文档读取和 Node 编辑 | 跨文件工具重名、账号授权引用、停用和启用规则 |
| 保存配置 | [renameio v2](https://pkg.go.dev/github.com/google/renameio/v2) 原子替换，操作系统文件锁 | 预览、候选配置复验、旧文件变化检测、拒绝符号链接写入 |
| MCP 身份校验 | [Go SDK auth](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk@v1.8.0/auth) 解析 Bearer、调用验证器、通过请求上下文传递身份 | 静态服务账号的摘要比较、拒绝重复头、每个账号独立的工具集 |
| MCP 传输与发现 | [Go SDK mcp](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk@v1.8.0/mcp) 处理 Streamable HTTP、初始化、列表、调用与响应 | 本地别名、上游工具白名单、重复游标保护，导入阶段只发现 |
| 其他接入 | [kin-openapi](https://github.com/getkin/kin-openapi)、[JSON Schema](https://pkg.go.dev/github.com/google/jsonschema-go/jsonschema)、Go 标准库 HTTP 和 os/exec | 固定 GET、标量查询参数、固定可执行文件与 argv 绑定 |
| 日志与运行 | [log/slog](https://pkg.go.dev/log/slog) 输出 CLI 调试信息，保留原启动日志、SIGHUP、systemd、OpenSSH 与 MCPorter | 配置替换时机、执行主机和探针 |

## 暂缓引入的依赖

- [Koanf](https://github.com/knadh/koanf) 适合组合多种配置来源。目前主文件引用明确的插件文件，环境变量只提供凭据。引入合并顺序会增加排查 ACL 来源的成本。需要多环境叠加配置时再评估。
- [validator](https://github.com/go-playground/validator) 支持字段约束和自定义跨字段规则。当前工具参数由 JSON Schema 验证，配置中的主要逻辑要查已编译工具清单及其他账号。再维护一套标签无法替代这些检查。
- 单一 HTTP 路径、静态服务账号和精确工具名足以覆盖现有四个样例。角色继承、多租户或按资源授权应另做设计。静态 Bearer 不提供 OAuth 颁发、续期或第三方云端连通性。

## 维护边界

- `--apply` 仅用于可信的本地普通文件。原子替换避免进程读到半份配置。它不会为外部编辑器提供事务、跨机锁、备份或断电持久性。新文件的属主及扩展属性可能变化。由配置管理系统生成的文件应回到其源头修改。
- 本次支持 Linux 和 macOS。SSH 隧道、浏览器登录与桌面运行环境继续交给执行主机维护。跨机进程仍须明确安排重载。
- OpenAPI 导入使用本地文件。MCP 导入连接管理员指定的端点并执行工具发现，只有 `--tool` 指定的名称进入候选文件。两者都不修改账号权限。
- 旧单横线长参数只做有限转换。迁移脚本优先使用 `--config` 等双横线长选项，减少兼容层的维护负担。

## 本地对照

在 Go 1.26.3 下将本次功能与首版源码按相同参数构建。Linux amd64 静态程序由 11,309,218 字节增到 14,614,690 字节，增加 3.15 MiB，约 29%。这是整个版本的变化，包含新增管理命令，不能全部归因于 Cobra。

用 Go 的依赖清单排除标准库及测试后，当前 Mac 构建从 58 个外部包增到 60 个。新增 cobra、pflag、renameio，移除 gopkg.in/yaml.v3。仍为单进程，无新增外部常驻服务。可在两个源码版本下分别运行以下命令复核。

```sh
go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' . | sort
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o gateway .
wc -c gateway
```
