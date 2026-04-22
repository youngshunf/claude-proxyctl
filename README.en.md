# claude-proxyctl

`claude-proxyctl` is a macOS installer and CLI that forces both `Claude Code` and `Claude Desktop` through a single managed proxy path.

## Features

- Detects the local environment
- Ensures a Python runtime exists
- Automatically installs Homebrew and Python if Python is missing
- Installs a user-level CLI command: `claude-proxyctl`
- Configures Claude Code to use a local loopback bridge
- Configures Claude Desktop through LaunchAgents without patching `Claude.app`
- Verifies processes, LaunchAgents, sockets, and effective traffic flow
- Supports `http://`, `socks5://`, and `socks5h://` upstream proxies

## One-line install

Install the CLI only:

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

## Installed paths

- CLI: `~/.local/bin/claude-proxyctl`
- Runtime: `~/.local/share/claude-proxyctl/claude-proxyctl.py`
- Config: `~/.claude/proxy-config.json`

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

- Current support target is macOS.
- Claude Desktop is not patched in place; proxying is implemented through a local bridge and LaunchAgent watcher.
- System-level Claude Code settings at `/Library/Application Support/ClaudeCode/managed-settings.json` still require elevated write access. User-level settings remain functional without it.
- If the machine has no Python runtime at all, the installer will attempt to install Homebrew and then Python automatically.
