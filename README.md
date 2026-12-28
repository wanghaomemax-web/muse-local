# Muse Local

在自己的 Windows 电脑上管理多个 Muse 账号，自动选择可用账号，提供网页界面和 OpenAI Chat Completions 兼容接口。

本项目使用 [muse-protocol-go](https://github.com/CoolkHz/muse-protocol-go) 作为协议依赖。它属于非官方接入，使用前请确认并遵守 [Muse 服务条款](https://muse.ai/terms?locale=en_US)。账号池、自用或低频调用均不能保证免于限流、账号限制或封禁。

## 启动

双击 `Start-Muse.cmd`。程序启动后会在默认浏览器打开本机控制台。

也可以在 PowerShell 中执行以下命令。

```powershell
.\Start-Muse.ps1
```

服务默认监听 `http://127.0.0.1:8317`，关闭服务窗口或按 `Ctrl+C` 停止。重复启动脚本会打开已运行的控制台。请勿将本机端口转发到公网，也不要分享包含 `#key=` 的控制台链接。

本机服务依赖电脑开机并保持运行。关机或停止服务后，客户端无法调用。重新双击 `Start-Muse.cmd` 可以恢复运行，同一 Windows 用户下保存的账号会重新载入。默认代理需要对应的本机代理程序也在运行。

如果服务由后台进程启动，可以双击 `Stop-Muse.cmd` 停止，或运行 `.\Stop-Muse.ps1`。使用其他端口时传入 `-Port`。停止服务后，上游已提交的任务仍有可能继续执行和计费。

首次启动需要 `bin/muse-local.exe`，或者 Go 1.24 及以上版本来编译。项目目录中的 `.tools/go` 如果存在，会优先被启动和编译脚本使用。已经编译好的程序运行时无需安装 Go。

## 添加账号

在控制台的账号池中逐个添加你有权使用的账号。

- 邮箱验证码登录会先发送验证码，再在本机页面输入验证码。
- 密码登录仅在本次登录期间使用密码，程序不会保存密码。
- Cookie 导入接受包含 `hatch_sess` 的 Cookie 请求头或浏览器 Cookie 导出内容，导入时会校验会话。
- 如果账号要求验证码以外的人工验证、注册设置或授权，请先在 Muse 官方页面完成相应操作。

等待登录时可以点击“取消本次登录”，已添加的其他账号会保留。

密码、验证码和 Cookie 均无需发给聊天助手。请仅在本机控制台中输入。不要将自己的凭据提交给不可信的在线反代服务。

## 账号池

多个可用账号按轮询顺序分配请求。默认全局同时执行一个生成任务，控制台会显示账号启用、冷却、需要重新登录等状态。

本机最多保存 50 个账号。Cookie 导入仅能验证会话是否有效，无法核验邮箱身份，不同 Cookie 可能对应同一上游账号。原生邮箱登录会依据已验证身份更新已有账号。

账号卡片显示 Muse 官网返回的每周免费额度剩余百分比、下次重置时间（北京时间），以及邀请奖励等额外 token 余额。启动后自动读取，每五分钟检查更新，完成聊天或生成后也会安排刷新。可以使用“刷新额度”或“刷新全部额度”手动更新。查询失败时会显示错误并保留上次成功数据及其更新时间。

官网当前只提供周额度百分比，未提供对应的绝对 token 总量。额外余额按官方显示的 token 数量展示，带 K/M/B 缩写时标注“约”。官方把额外余额合并展示，没有提供单独的邀请奖励明细或到期时间，因此页面不推算这些数值。额外余额不与每周额度混在一起显示。

- 登录失效的账号会暂停调度，重新登录后恢复。
- 额度不足或上游限流的账号会进入冷却。冷却结束只代表可以再次尝试，并不代表额度已经恢复。
- 冷却时长优先采用上游返回的等待建议。没有建议时，额度不足默认冷却一小时，限流默认一分钟。
- 只有明确属于认证、额度或限流错误，且未输出内容、未被 SDK 标记为可能已提交时，才会尝试另一个可用账号。
- 其他错误、已开始输出或可能已经提交的任务会直接返回结果或错误。程序不会自动重放这些任务。
- 手动停止本地等待，不能保证上游停止生成或停止扣费。

请使用自己有权访问的账号。账号池用于本机凭据管理和请求分配。遇到平台限制时应遵守提示并停止违规使用。

## 连接其他客户端

在控制台的连接设置中复制本机 API Key。它由程序首次启动时随机生成，重启后保持不变。

| 配置项 | 值 |
| --- | --- |
| Base URL | `http://127.0.0.1:8317/v1` |
| API Key | 从本机控制台复制 |
| 对话模型 | `muse` |
| 图片模型 | `muse-image` |
| API 类型 | OpenAI Chat Completions |

`muse` 表示上游账号当前提供的默认模型。它不保证对应某个指定的 GPT、Claude 或其他模型版本。

目前提供以下接口。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/healthz` | 本机进程健康状态 |
| GET | `/v1/models` | 支持的模型别名 |
| POST | `/v1/chat/completions` | 普通回复和 SSE 流式回复 |
| POST | `/v1/images/generations` | 图片生成 |
| GET | `/media/{filename}` | 带 API Key 下载已生成文件 |
| GET | `/api/library?kind=image` 或 `kind=video` | 按类型查看本机作品 |
| POST | `/api/videos/generations` | 本项目的视频生成扩展，正文为 `{"prompt":"描述"}` |

除健康检查和静态控制台外，管理接口、模型接口和媒体下载均要求 `Authorization: Bearer <API Key>`。浏览器跨站访问默认关闭，原生桌面客户端可以使用 HTTP API。

对话支持文本和通过 `image_url` 传入的 `data:image/...;base64,...` 图片，最多 4 张，单张 10 MiB，总计 24 MiB。不从任意远程 URL 下载参考图片。

多轮对话会把客户端传来的历史消息合并为本次上下文，每次调用使用新的上游会话。工具调用、Responses API 和音频接口尚未接入。视频生成提供本项目扩展接口，未实现 OpenAI 的异步 Videos API。

当前版本不能直接作为 Codex 的模型提供方。Codex 的自定义模型配置使用 Responses 协议，本项目目前只有 Chat Completions，缺少 Responses 事件和工具调用支持。依据为 [Codex 官方配置 schema](https://github.com/openai/codex/blob/main/codex-rs/core/config.schema.json) 中的 WireApi 定义。

网页有三个独立模式。文字对话保留聊天中的文字、图片和视频；图片生成仅显示本机图片作品；视频生成仅显示本机视频作品。两个作品库会按媒体实际类型读取本地文件，重启后仍可查看，最多显示最新 100 个作品。每个模式单独保留尚未发送的输入，不会把生成页的描述放入文字对话历史。

Muse 的云端桌面画面、浏览器接管、键鼠控制尚未接入本项目。聊天里出现“已打开浏览器”等回复，不会在本地网页产生可交互的桌面。可以通过网页上的入口前往 Muse 官网，并使用对应账号查看或接管。

当前接口会明确拒绝 `temperature`、`top_p`、`max_tokens`、`max_completion_tokens` 等无法透传的采样或输出限制参数。连接第三方客户端时请移除这些参数。图片接口的 `size` 和多张数量通过提示词表达，实际尺寸与数量以上游结果为准。上游不提供 token 统计，因此返回的 `usage` 为 `null`。

### 文本请求

```powershell
$key = Read-Host 'Paste the local API key'
$headers = @{ Authorization = "Bearer $key" }
$body = @{
    model = 'muse'
    messages = @(@{ role = 'user'; content = '你好' })
    stream = $false
} | ConvertTo-Json -Depth 8
Invoke-RestMethod -Uri 'http://127.0.0.1:8317/v1/chat/completions' -Method Post -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([System.Text.Encoding]::UTF8.GetBytes($body))
```

### 图片请求

```powershell
$body = @{
    model = 'muse-image'
    prompt = '生成一张山间日出图片'
    n = 1
    response_format = 'b64_json'
} | ConvertTo-Json
Invoke-RestMethod -Uri 'http://127.0.0.1:8317/v1/images/generations' -Method Post -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([System.Text.Encoding]::UTF8.GetBytes($body))
```

## 网络代理和端口

```powershell
.\Start-Muse.ps1 -Proxy 'http://127.0.0.1:7890'
.\Start-Muse.ps1 -Proxy 'socks5://127.0.0.1:7890'
.\Start-Muse.ps1 -Proxy 'direct' -Port 8318
```

启动脚本优先使用显式 `-Proxy`、`MUSE_PROXY` 或 HTTP 代理环境变量。均未设置时，会读取当前 Windows 用户已启用的手动代理，并仅应用于本程序，不修改系统设置。PAC 自动配置脚本不会自动解析。直接运行可执行文件时，仍需使用 `--proxy` 或代理环境变量。程序不会自动加载 `.env` 文件。修改端口或代理后需要重启服务。

登录错误现在会显示经过白名单过滤的失败阶段、错误码和 HTTP 状态，帮助区分网络失败、上游拒绝和会话校验问题。不会在页面或日志中回显密码、验证码、Cookie、令牌或上游响应正文。

可执行文件支持以下参数。

```text
--listen 127.0.0.1:8317
--data-dir data
--proxy http://127.0.0.1:7890
--open
--print-url
--version
```

也支持 `MUSE_LISTEN`、`MUSE_DATA_DIR`、`MUSE_PROXY` 和 `MUSE_API_KEY` 环境变量。自定义 `MUSE_API_KEY` 至少 32 个可打印 ASCII 字符且不能包含空白，否则程序拒绝启动。

## 本机数据

`data/` 已加入 Git 忽略列表，其中可能包含以下数据。

- 本地 API Key 和账号会话文件。Windows 下通过当前 Windows 用户的 DPAPI 保护后保存，复制到其他用户或电脑不能直接解锁。
- 生成的图片或其他媒体文件。这些媒体文件以普通文件保存，并不使用 DPAPI 加密。
- 程序不保存账号密码或验证码。浏览器使用当前标签页的会话存储保存本机 API Key 和聊天记录，清空聊天可以移除当前会话的记录。

本地网页获取到的凭据仍然具有账号访问能力。同一 Windows 用户下的恶意程序、浏览器扩展或被盗的 API Key 仍可能访问本机服务。DPAPI 无法消除这些风险。

非 Windows 系统仅使用 `0600` 文件权限保护凭据内容，如需静态加密请使用操作系统的加密磁盘。当前交付的启动入口针对 Windows。

## 编译和测试

需要迁移到服务器时运行 `Package-Server.ps1`，生成 `dist/Muse-Local-Server.zip`。该包包括 Linux amd64/arm64 可执行文件、源码和 systemd 服务示例，不含本机凭据。具体安装和 SSH 访问步骤见 [服务器部署说明](deploy/服务器部署说明.md)。公网域名访问尚需额外配置。

```powershell
.\Build.ps1
```

或者运行以下命令。

```powershell
go mod download
go test ./...
go vet ./...
go build -trimpath -o bin/muse-local.exe ./cmd/muse-local
```

自动测试使用模拟后端，不需要 Muse 账号，不消耗上游额度。真实登录、账号资格、网络连通性和生成效果必须使用你有权使用的真实账号另行验证。

本次交付已通过 Go 单元测试、`go vet`、7 项前端行为测试和本机 HTTP 冒烟测试。Windows 环境缺少 cgo 编译器，未执行 Go race detector。

依赖固定到上游提交 `573014e7fca56a223b58392ff19cca087e0816d0`，并存放于 `vendor/`。已修复上游对 VM 状态 `UNKNOWN` 的兼容问题，细节见 [VENDOR_PATCHES.md](VENDOR_PATCHES.md)。未改动密码算法或底层加密协议。

聊天等待提示会显示已等待时间。总超时现在也覆盖初次连接建立，避免连接阶段长时间占用账号。

已使用本机保存的账号验证实际网关连接和流式聊天。2026 年 12 月 28 日，网页发送“在吗”后正常显示回复。该结果证明本次文本聊天链路可用，图片生成与其他账号仍需分别验证。

视频生成扩展也已进行一次真实测试，约 17 秒返回 2 秒、1280×720 的 MP4。图片和视频作品库已使用本机已有文件验证类型隔离与预览。
