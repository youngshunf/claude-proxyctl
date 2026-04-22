# claude-proxyctl

Portable macOS installer and CLI for forcing both Claude Code and Claude Desktop through one managed outbound proxy.

## What it does

- Detects the local environment
- Ensures a Python runtime exists, auto-installing one with Homebrew when needed
- Installs a user-level CLI command: `claude-proxyctl`
- Configures Claude Code to use a local loopback bridge
- Configures Claude Desktop through LaunchAgents without patching `Claude.app`
- Verifies real traffic flow with process and socket inspection

## One-line install

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh
```

Install and immediately apply a proxy:

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy http://user:pass@host:port
```

SOCKS5 is also supported:

```bash
curl -fsSL https://raw.githubusercontent.com/youngshunf/claude-proxyctl/main/install.sh | sh -s -- --proxy socks5://user:pass@host:port
```

## Installed paths

- CLI: `~/.local/bin/claude-proxyctl`
- Runtime: `~/.local/share/claude-proxyctl/claude-proxyctl.py`
- Config: `~/.claude/proxy-config.json`

## Commands

```bash
claude-proxyctl detect
claude-proxyctl apply --proxy http://user:pass@host:port
claude-proxyctl apply --proxy socks5://user:pass@host:port
claude-proxyctl status
claude-proxyctl verify
claude-proxyctl stop
```

## Notes

- Current support target is macOS.
- System-level Claude Code managed settings under `/Library/Application Support/ClaudeCode/managed-settings.json` still require elevated write access. User-level settings are always configured.
- The CLI installs compatibility wrappers at `~/.claude/set-claude-proxy.sh` and `~/.claude/show-claude-proxy.sh`.
