# Local Monitor

一个极轻量的 macOS 本地服务监控面板。Go 后端自动发现本机正在监听的开发服务，展示进程状态、CPU、内存、运行时间，自动关联 Git 仓库信息，支持在线查看项目日志。前端是纯静态 HTML。

## 功能

- **自动发现**：通过 `lsof` 自动扫描本机所有 TCP 监听端口，无需手动配置
- **进程监控**：展示 PID、PPID、CPU 占用、内存占用、运行时长
- **HTTP 探测**：对识别为 HTTP 的服务（Node/Python/Go/Java/Vite 等）自动发起请求，记录响应时间，自动跳过 SSH/MySQL/Redis/Proxy 等非 HTTP 端口
- **服务分类**：按 Git 托管平台（GitHub/GitLab/Gitee）、语言栈（Python/Node/Java/Go）、Proxy、Docker 等自动归类
- **Git 关联**：自动检测工作目录所属 Git 仓库，解析 remote 地址并生成可点击的仓库链接；子进程自动继承父进程的 Git 信息
- **父子进程关联**：自动识别 PPID 链路，子服务继承父服务的项目信息，方便查看由 npm/yarn/pnpm 等启动的子进程
- **日志查看**：自动扫描项目目录下的 `logs/`、`log/` 或根目录下的 `*.log` 文件，支持在线查看最后 N 行日志
- **智能过滤**：自动过滤 Chrome、VS Code、macOS 系统进程、adb 等非开发服务
- **按需扫描**：仅在访问 Dashboard 时触发扫描，无后台轮询，零空闲开销

## 环境要求

- Go 1.23+
- macOS（通过 `lsof` 发现端口；Linux 代码框架已预留）

## 目录结构

```
local-monitor/
├── main.go          # 后端全部逻辑
├── web/
│   └── index.html   # 纯静态前端面板
└── go.mod
```

## 运行

```bash
go build -o monitor main.go
./monitor
```

浏览器打开 http://127.0.0.1:9527

## 跨平台编译

### macOS ARM64 (Apple Silicon)

```bash
GOOS=darwin GOARCH=arm64 go build -o monitor main.go
```

### macOS AMD64 (Intel)

```bash
GOOS=darwin GOARCH=amd64 go build -o monitor main.go
```

## API

### 获取服务列表

```bash
curl http://127.0.0.1:9527/api/status
```

返回所有发现服务的进程信息、Git 信息、HTTP 探测结果、CPU/内存/运行时长等。

### 查看进程日志

```bash
# 查看 PID 为 12345 的进程日志，默认最后 100 行
curl http://127.0.0.1:9527/api/logs/12345

# 指定行数（最大 500 行）
curl "http://127.0.0.1:9527/api/logs/12345?lines=200"
```

自动扫描以下路径的日志文件：
- `{cwd}/logs/{process_name}.log`
- `{cwd}/logs/app.log`
- `{cwd}/logs/server.log`
- `{cwd}/log/app.log`
- `{cwd}/log/server.log`
- `{cwd}/app.log`
- `{cwd}/server.log`

## 开机自启 (macOS LaunchAgent)

创建 `~/Library/LaunchAgents/com.local.monitor.plist`，将 `/ABSOLUTE/PATH/local-monitor` 替换为实际项目绝对路径：

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.local.monitor</string>
    <key>ProgramArguments</key>
    <array>
        <string>/ABSOLUTE/PATH/local-monitor/monitor</string>
    </array>
    <key>WorkingDirectory</key>
    <string>/ABSOLUTE/PATH/local-monitor</string>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>/tmp/local-monitor.log</string>
    <key>StandardErrorPath</key>
    <string>/tmp/local-monitor.err</string>
</dict>
</plist>
```

然后加载：

```bash
launchctl load ~/Library/LaunchAgents/com.local.monitor.plist
```

卸载：

```bash
launchctl unload ~/Library/LaunchAgents/com.local.monitor.plist
```

运行日志输出到 `/tmp/local-monitor.log` 和 `/tmp/local-monitor.err`。