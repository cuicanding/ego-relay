# ego-relay

让 Linux 上的 agent 通过自建 relay，驱动远程 Windows/macOS 主机上的 ego(lite) 浏览器。

仓库：<https://github.com/cuicanding/ego-relay>

relay 不解析 ego 的私有本地协议。connector 在远端执行官方
`ego-browser.exe nodejs`，把 stdin 脚本送进去，把 stdout/stderr/exit code
流式传回。这样沿用官方 TaskSpace / Page / snapshot / hand-off API，也不会因为
ego 版本升级而失效。

## 能力

- **远程 agent 命令**：`ego-browser <args>` 的脚本/stdout/stderr/退出码透传。
- **文件桥**：`file-root`、`put`、`get`，用于上传文件、下载浏览器截图和下载结果。
- **实时接管**：管理界面按 browser 打开实时画面，人工点击、键盘输入、滚动和导航；
  停止时交回 TaskSpace 控制权。
- **多 agent / 多 browser**：线路可以动态切换，不同 browser 可并行。
- **官方能力自动跟进**：脚本在远端官方 harness 中执行，新增页面 API 无需改 relay。

## 架构

```text
Linux agent
  └─ ego-browser (shim)
       └─ ws(s)://<relay>/ws/agent ──► ego-relay ◄── ws(s)://<relay>/ws/connector
                                                     ▲
                                                     │ outbound only
                                     remote Windows/macOS host
                                       ├─ ego(lite)
                                       └─ official ego-browser
                                            └─ ego-relay connector
admin browser
  └─ ws(s)://<relay>/ws/viewer ──► ego-relay ◄── live frames / human input
```

一条 browser 同一时间只执行一个任务；agent 任务、文件操作和实时接管的画面
都走同一条 connector WebSocket。browser 离线或忙时任务立即报错，不进入隐式队列。

## 快速开始

### 1. 构建

依赖已 vendored（gorilla/websocket，BSD-2-Clause，LICENSE 在 vendor 内）。

```bash
go build -mod=vendor -o bin/ego-relay ./cmd/ego-relay
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
  go build -mod=vendor -o windows/ego-relay.exe ./cmd/ego-relay
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
  go build -mod=vendor -o macos/ego-relay-darwin-arm64 ./cmd/ego-relay
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 \
  go build -mod=vendor -o macos/ego-relay-darwin-amd64 ./cmd/ego-relay
```

### 2. relay

准备 `config.json`（可从 `config.example.json` 复制）：

```json
{
  "listen": "127.0.0.1:8801",
  "data_dir": "/var/lib/ego-relay",
  "public_url": "https://relay.example.com",
  "job_timeout_seconds": 900
}
```

```bash
./bin/ego-relay serve --config /path/to/config.json
```

首次启动会生成：

- `data/state.json`：agent/browser 路由与 token 哈希
- `data/bootstrap-secrets.json`：管理口令和初始 token，权限 `0600`

建议用 Caddy/Nginx 反向代理到 TLS 入口。`deploy/` 有 systemd 和 Caddy 示例。

### 3. Linux agent shim

```bash
ln -s /path/to/ego-relay ~/.local/bin/ego-browser
```

`~/.config/ego-relay/agent.json`：

```json
{
  "relay_url": "https://relay.example.com",
  "token": "<agent token>",
  "timeout_seconds": 900
}
```

也可以使用环境变量 `EGO_RELAY_AGENT_CONFIG`、`EGO_RELAY_URL`、`EGO_RELAY_TOKEN`。
DSH 用户可安装官方 `ego-browser` skill，shim 对 agent 透明。

### 4. 远端 connector

在 Windows 普通 PowerShell（不要管理员）里：

```powershell
powershell -ExecutionPolicy Bypass -File .\install.ps1
```

connector 以当前普通用户身份，通过计划任务 `ego-relay-connector` 在登录时启动，
只主动出站到 relay。私用安装包可带 `connector.json`；公开构建只带
`connector.example.json`，先复制为 `connector.json` 并填入管理界面签发的 browser
token，再运行 `install.ps1`（脚本会注册但不启动任务，填好后
`Start-ScheduledTask -TaskName ego-relay-connector`）。升级时保留已有的
`connector.json`，只替换可执行文件。

在 macOS 普通 Terminal（不要 `sudo`）里：

```bash
cd /path/to/unzipped/ego-relay-macos
chmod +x install.sh uninstall.sh
./install.sh
```

脚本安装到 `~/Library/Application Support/ego-relay/`，创建
`~/Library/LaunchAgents/com.ego-relay.connector.plist`，在用户登录时启动
connector。公开包不带 `connector.json`，先复制 `connector.example.json` 并填入
`relay_url` 和 browser token；填好后再运行一次 `./install.sh`。升级时保留已有配置。
macOS 先确认 ego(lite) 已运行且 `command -v ego-browser` 能找到命令。

`connector.json` 常用字段：

```json
{
  "relay_url": "https://relay.example.com",
  "token": "<browser token>",
  "ego_browser": "",
  "file_root": "",
  "max_file_bytes": 536870912,
  "log_file": "connector.log"
}
```

- `relay_url` 是远端主机能访问到的 relay 公网 TLS 地址（如
  `https://<relay-host>:8009`），不要填 `127.0.0.1`。
- `ego_browser` 留空时优先 PATH，再尝试常见安装路径；找不到时填完整路径。
- `file_root` 留空时 Windows 使用 `%LOCALAPPDATA%\ego-relay\files`，macOS 使用
  `~/Library/Caches/ego-relay/files`，Linux 使用用户 cache 目录。
- `max_file_bytes` 默认 512 MiB，单文件超过会在 connector 侧被拒绝。
- connector 必须在普通交互会话运行；提权会话可能触发 ego-browser exit code 9。

## 文件桥

远端文件被限制在 connector 的 `file_root` 内。脚本里请使用文件桥返回的
**forward-slash** 路径（Windows 同样接受 `C:/Users/.../files/shot.png` 这种写进 JS 的路径）。

```bash
# 远端文件根目录（已转成 forward slash，可直接嵌进 JS 字符串）
ROOT="$(ego-browser file-root)"

# 上传本地文件：默认保留 basename，也可以指定远端相对名
REMOTE="$(ego-browser put ./report.pdf)"
REMOTE2="$(ego-browser put ./photo.png shot/photo.png)"

# 下载远端文件（支持相对 file_root 的名字或 file_root 内的绝对路径）
ego-browser get "$REMOTE" ./report-copy.pdf
ego-browser get "$REMOTE" - > report-copy.pdf   # 写到 stdout

# 在远端脚本里生成截图/下载结果，再取回来
SHOT="${ROOT}/shot.png"
ego-browser nodejs <<JS
const task = await createTaskSpace("screenshot-demo");
const page = task.page("p1");
await page.goto("https://example.com/");
await page.screenshot({ path: "${SHOT}" });
JS
ego-browser get "${SHOT}" ./shot.png
```

文件按 256 KiB 分块在 connector WebSocket 上传输，不会整文件读入内存。路径穿越
（`..`、file_root 外的绝对路径）会被拒绝；检查不解析符号链接，且不是对抗已持有
agent token 的强沙箱。当前没有断点续传。

## 实时接管 / hand-off

1. Agent 在脚本里调用 `await task.handOff()`，结束当前回合。
2. 人在管理界面点浏览器卡片上的“实时接管”，可填 Space 名称/ID；留空时自动选择
   最近一个 `agentDelegatedToUser` 的 Space。
3. 页面以 PNG 画面流送到浏览器，支持点击、滚轮、地址栏跳转、刷新、文本输入和几个
   常用按键（Enter/Tab/Esc/Backspace）。
4. 点“停止并交回”后，实时脚本调用 `task.handOff()`，页面保留在 Space 里；agent
   下一次用 `takeOverTaskSpace("<space>")` 接手。

注意：

- 这是 **页面视口级** 接管，不是 Windows 远程桌面。浏览器级弹窗、权限提示、文件选择器
  和系统对话框看不到也点不到，这些还需要 RDP/本机操作。
- 实时接管占用该 browser 的唯一任务槽；agent 正在运行时按钮会显示忙，需先 handOff。
- 需要 connector 0.2.0+（`capabilities` 包含 `live`）；旧 connector 仍可执行普通脚本，
  但文件桥和实时接管会被拒绝并提示升级。
- 画面是周期 PNG 截图（约 4 fps 上限），不是视频编码；高分辨率页面带宽占用会更高。
- 官方 `ego-browser nodejs` 会把脚本 stdout 缓冲到进程结束；实时脚本因此把 NDJSON
  事件写到 sidecar 文件，connector 轮询该文件并转发给 viewer，避免画面等到脚本退出。
- 官方 CLI 退出时还会向 stdout 打印一行 TaskSpace 状态摘要（不是 JSON）；viewer
  会忽略非 JSON 行，不影响实时事件流。
- 管理端断开或任务超时时，connector 会先给实时脚本写一条 `stop`，尽量完成
  `handOff`；如果连接突然断开或进程被强杀，Space 可能停在 agent 控制态。

## 管理界面

- 查看 agent / browser 在线状态、当前任务、connector 能力
- 每个 agent 选择连接哪台 browser；切换只影响下一次运行
- 新增 agent / browser，签发一次性 token
- 查看最近 100 条任务的时间和状态（不保存脚本内容）
- 每台 browser 的“实时接管”

## 安全边界

- 持有 agent token 等价于持有远端浏览器用户的代码执行能力（脚本在 Node 里执行）。
  只把 token 给可信 agent。
- 文件桥只能访问 connector 的 `file_root`；但这不改变 agent token 本身的 RCE 权限。
- 实时接管只对已登录管理界面的用户开放，WebSocket 校验管理会话、同源 Origin 和 CSP。
- relay 只监听回环地址，公网只暴露 Caddy 的 TLS 端口。
- 管理口令等同全部 agent/browser 的控制权；公网部署建议再加 VPN、来源白名单或
  反向代理认证，至少保证入口只有 TLS。
- 不要把 `data/`、`windows/connector.json`、`macos/connector.json`、
  `~/.config/ego-relay/agent.json` 提交到公开仓库。

## 测试

```bash
go test -mod=vendor ./...
./scripts/local-e2e.sh
./scripts/multi-route-e2e.sh
./scripts/windows-wine-e2e.sh
./scripts/macos-install-test.sh
./scripts/live-e2e.sh        # 需要 python3 的 websocket-client
```

- `local-e2e.sh`：stdout/stderr、退出码、超时、文件分块 put/get、路径穿越拒绝
- `multi-route-e2e.sh`：两个 agent、两个 browser、动态路由
- `windows-wine-e2e.sh`：交叉编译的 Windows connector 在 Wine 下真实连接 relay，
  验证文件桥和退出码
- `macos-install-test.sh`：用假的 `uname`/`id`/`launchctl` 验证 macOS 安装脚本的
  配置占位检查、LaunchAgent plist、升级保留配置和卸载清理
- `live-e2e.sh`：mock connector 验证 viewer WebSocket、画面帧和人工输入命令

GitHub Actions（`.github/workflows/test.yml`）在 Ubuntu 上运行 Go 测试、本地
E2E、多路由 E2E、macOS 安装脚本测试和 viewer E2E，在 macOS runner 上运行 Go
测试、构建 arm64/amd64 connector 并执行原生 `version`；Wine 测试目前只在本机跑。

真实 Windows 上的验证（2026-12-25）包括：agent 启动远端 ego(lite)、创建/关闭
TaskSpace、读取真实登录态的 Google 页面；用临时 0.2.0 connector 验证了 1.2 MB
文件 put/get 往返、截图经文件桥回传，以及实时画面、点击/文本输入和 hand-off。
当天生产常驻 connector 升级到 0.2.0 后又复测：1.2 MB 文件 put/get 往返
（SHA-256 一致），以及实时画面、点击、文本输入、停止交回，全部通过。

## 运维

```bash
systemctl --user status ego-relay.service
journalctl --user -u ego-relay.service -f
systemctl --user restart ego-relay.service
```

当前本机部署：

- relay：`127.0.0.1:8801`，`systemd --user` 单元 `ego-relay.service`
- 公网入口：Caddy `https://<relay-host>:8009`
- 数据：`data/state.json`、`data/bootstrap-secrets.json`
- Linux shim：`~/.local/bin/ego-browser` → `bin/ego-relay`
- Linux 配置：`~/.config/ego-relay/agent.json`
- 官方 DSH skill：`~/.dsh/skills/ego-browser/SKILL.md`
- Windows 包：`dist/ego-relay-windows-amd64.zip`（私用，含 `connector.json`，勿公开）
- Windows 公开包：`dist/ego-relay-windows-amd64-public.zip`（不含 token）
- macOS 包：`dist/ego-relay-macos.zip`（私用，含 `connector.json`，勿公开）
- macOS 公开包：`dist/ego-relay-macos-public.zip`（不含 token，含 arm64/amd64 二进制）

管理口令在 `data/bootstrap-secrets.json` 的 `admin_token`；不要打印或提交。

## 已知限制

- token 吊销/轮换目前还需要直接编辑 `data/state.json` 或重新生成数据目录。
- 没有持久化 agent 在线连接；shim 按次连接，UI 的“离线”只表示当前没有任务连接。
- 每个 browser 串行执行，没有队列、优先级或管理界面取消按钮。
- 实时接管不覆盖浏览器 chrome / 原生日志框 / 文件选择器。
- 文件桥不支持断点续传、目录递归传输或大文件的进度条。
- 管理界面会话保存在内存，relay 重启后需要重新登录。
- 自动更新、多语言客户端尚未添加。

## License

MIT，见 [LICENSE](LICENSE)。vendor 中的 gorilla/websocket 使用其自带的
BSD-2-Clause license。
