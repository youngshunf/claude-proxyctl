# claude-proxyctl

`claude-proxyctl` is a macOS / Windows installer and CLI that forces both `Claude Code` and `Claude Desktop` through a single managed proxy path.

## Features

- Detects the local environment
- Installs a user-level CLI from prebuilt Go binaries
- Configures Claude Code to use a local loopback bridge
- Configures Claude Desktop through a watcher plus a local bridge without patching `Claude.app`
- Verifies processes, LaunchAgents, sockets, and effective traffic flow
- Supports `http://`, `socks5://`, and `socks5h://` upstream proxies

## One-line install

Install the CLI from a shell environment:

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh
```

Install and immediately apply an HTTP proxy:

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy http://user:pass@host:port
```

Install and immediately apply a SOCKS5 proxy:

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy socks5://user:pass@host:port
```

Install from Windows PowerShell:

```powershell
iwr -UseBasicParsing https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.ps1 | iex
```

Install from Windows PowerShell and immediately apply a proxy:

```powershell
iwr -UseBasicParsing https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.ps1 | iex; claude-proxyctl apply --proxy http://user:pass@host:port
```

## Installed paths

- macOS CLI: `~/.local/bin/claude-proxyctl`
- Windows CLI: `%LOCALAPPDATA%\Programs\claude-proxyctl\claude-proxyctl.exe`
- Config: `~/.claude/proxy-config.json`
- Prebuilt binaries in the repository: `dist/`

## Configuration file

Default path:

```bash
~/.claude/proxy-config.json
```

HTTP example:

```json
{
  "upstream_proxy": "http://user:pass@host:port",
  "desktop_bridge_host": "127.0.0.1",
  "desktop_bridge_port": 46321,
  "desktop_app_path": "/Applications/Claude.app"
}
```

SOCKS5 example:

```json
{
  "upstream_proxy": "socks5://user:pass@host:port",
  "desktop_bridge_host": "127.0.0.1",
  "desktop_bridge_port": 46321,
  "desktop_app_path": "/Applications/Claude.app"
}
```

If the config file is already populated:

```bash
claude-proxyctl apply
```

To explicitly override the configured upstream proxy:

```bash
claude-proxyctl apply --proxy http://user:pass@host:port
claude-proxyctl apply --proxy socks5://user:pass@host:port
```

## Common commands

```bash
claude-proxyctl detect
claude-proxyctl apply
claude-proxyctl apply --proxy http://user:pass@host:port
claude-proxyctl apply --proxy socks5://user:pass@host:port
claude-proxyctl status
claude-proxyctl verify
claude-proxyctl stop
```

## Compatibility wrappers

The installer also creates:

- `~/.claude/set-claude-proxy.sh`
- `~/.claude/show-claude-proxy.sh`

Both wrappers forward to `claude-proxyctl`.

## Notes

- Current support target is macOS and Windows.
- Claude Desktop is not patched in place; proxying is implemented through a local bridge and watcher process.
- System-level Claude Code settings at `/Library/Application Support/ClaudeCode/managed-settings.json` still require elevated write access. User-level settings remain functional without it.
- On Windows, system-level Claude Code settings are attempted at `%ProgramData%\ClaudeCode\managed-settings.json`; if that is not writable, the user-level settings still apply.
- The installer no longer depends on Python. It downloads the correct prebuilt Go binary from the repository `dist/` directory.
