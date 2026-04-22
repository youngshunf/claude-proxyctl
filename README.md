# claude-proxyctl

`claude-proxyctl` 是一个面向 macOS / Windows 的 Claude 代理安装器和 CLI，用来把 `Claude Code` 和 `Claude Desktop` 的流量统一收敛到同一个代理出口。

英文文档见 [README.en.md](./README.en.md)。

## 功能

- 检测本机环境
- 通过预编译 Go 二进制安装用户级 CLI：`claude-proxyctl`
- 配置 Claude Code 使用本地 loopback bridge
- 配置 Claude Desktop 使用后台 watcher + 本地 bridge，不修改 `Claude.app`
- 检查进程、LaunchAgent、socket 和流量链路
- 支持 `http://`、`socks5://`、`socks5h://` 上游代理

## 一键安装

macOS / Linux shell 环境下安装 CLI：

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh
```

安装并立即应用 HTTP 代理：

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy http://user:pass@host:port
```

安装并立即应用 SOCKS5 代理：

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy socks5://user:pass@host:port
```

Windows PowerShell 安装：

```powershell
iwr -UseBasicParsing https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.ps1 | iex
```

Windows PowerShell 安装并立即应用代理：

```powershell
iwr -UseBasicParsing https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.ps1 | iex; claude-proxyctl apply --proxy http://user:pass@host:port
```

## 安装后文件位置

- macOS CLI：`~/.local/bin/claude-proxyctl`
- Windows CLI：`%LOCALAPPDATA%\Programs\claude-proxyctl\claude-proxyctl.exe`
- 代理配置：`~/.claude/proxy-config.json`（Windows 也是用户目录下的 `.claude`）
- 仓库内预编译产物：`dist/`

## 配置文件

默认配置文件路径：

```bash
~/.claude/proxy-config.json
```

HTTP 代理示例：

```json
{
  "upstream_proxy": "http://user:pass@host:port",
  "desktop_bridge_host": "127.0.0.1",
  "desktop_bridge_port": 46321,
  "desktop_app_path": "/Applications/Claude.app"
}
```

SOCKS5 代理示例：

```json
{
  "upstream_proxy": "socks5://user:pass@host:port",
  "desktop_bridge_host": "127.0.0.1",
  "desktop_bridge_port": 46321,
  "desktop_app_path": "/Applications/Claude.app"
}
```

如果你已经写好了配置文件，可以直接执行：

```bash
claude-proxyctl apply
```

如果想显式覆盖配置文件里的代理：

```bash
claude-proxyctl apply --proxy http://user:pass@host:port
claude-proxyctl apply --proxy socks5://user:pass@host:port
```

## 常用命令

```bash
claude-proxyctl detect
claude-proxyctl apply
claude-proxyctl apply --proxy http://user:pass@host:port
claude-proxyctl apply --proxy socks5://user:pass@host:port
claude-proxyctl status
claude-proxyctl verify
claude-proxyctl stop
```

## 兼容脚本

安装后会自动生成两个兼容脚本：

- `~/.claude/set-claude-proxy.sh`
- `~/.claude/show-claude-proxy.sh`

它们最终都会转发到 `claude-proxyctl`。

## 说明

- 当前支持目标是 macOS。
- 当前支持目标是 macOS 和 Windows。
- Claude Desktop 不会被直接 patch；代理是通过本地 bridge + watcher 实现的。
- Claude Code 的系统级配置文件 `/Library/Application Support/ClaudeCode/managed-settings.json` 仍然需要提权写入；即使没有这层权限，用户级配置也会照常生效。
- Windows 下系统级 Claude Code 配置会尝试写入 `%ProgramData%\ClaudeCode\managed-settings.json`，如果没有权限则只写用户级配置。
- 安装器不再依赖 Python；它直接下载仓库 `dist/` 里的预编译 Go 二进制。
