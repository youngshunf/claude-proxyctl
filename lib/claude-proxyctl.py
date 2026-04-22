#!/usr/bin/env python3
import argparse
import base64
import json
import os
import re
import selectors
import shutil
import socket
import socketserver
import subprocess
import sys
import time
from pathlib import Path
from typing import Optional, Tuple
from urllib.parse import urlsplit


HOME = Path.home()
INSTALL_ROOT = HOME / ".local/share/claude-proxyctl"
BOOTSTRAP_PATH = HOME / ".local/bin/claude-proxyctl"
SCRIPT_PATH = INSTALL_ROOT / "claude-proxyctl.py"
CLAUDE_DIR = HOME / ".claude"
CONFIG_PATH = CLAUDE_DIR / "proxy-config.json"
USER_SETTINGS = CLAUDE_DIR / "settings.json"
USER_MANAGED = CLAUDE_DIR / "managed-settings.json"
SYSTEM_MANAGED = Path("/Library/Application Support/ClaudeCode/managed-settings.json")
LAUNCH_AGENTS_DIR = HOME / "Library/LaunchAgents"
LOG_DIR = HOME / "Library/Logs/Claude"
BRIDGE_PLIST = LAUNCH_AGENTS_DIR / "com.anthropic.claudefordesktop.proxy-bridge.plist"
WATCHER_PLIST = LAUNCH_AGENTS_DIR / "com.anthropic.claudefordesktop.proxy-watcher.plist"
BRIDGE_LABEL = "com.anthropic.claudefordesktop.proxy-bridge"
WATCHER_LABEL = "com.anthropic.claudefordesktop.proxy-watcher"
DEFAULT_HOST = "127.0.0.1"
DEFAULT_PORT = 46321
SUPPORTED_UPSTREAM_SCHEMES = {"http", "socks5", "socks5h"}


def now_iso() -> str:
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def ensure_macos() -> None:
    if sys.platform != "darwin":
        raise SystemExit("claude-proxyctl currently supports macOS only")


def read_json(path: Path) -> dict:
    if not path.exists():
        return {}
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except json.JSONDecodeError:
        return {}


def write_json(path: Path, data: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def redact_proxy(url: Optional[str]) -> str:
    if not url:
        return "<missing>"
    parts = urlsplit(url)
    userinfo = ""
    if parts.username:
        userinfo = parts.username
        if parts.password is not None:
            userinfo += ":***"
        userinfo += "@"
    host = parts.hostname or ""
    port = f":{parts.port}" if parts.port else ""
    return f"{parts.scheme}://{userinfo}{host}{port}"


def parse_proxy_env_file(path: Path) -> Optional[str]:
    if not path.exists():
        return None
    text = path.read_text(encoding="utf-8", errors="ignore")
    match = re.search(r"^\s*CLAUDE_PROXY_URL\s*=\s*['\"]?([^'\"\n]+)", text, re.MULTILINE)
    if match:
        return match.group(1).strip()
    return None


def detect_proxy_from_scutil() -> Optional[str]:
    try:
        output = subprocess.run(
            ["scutil", "--proxy"],
            check=True,
            capture_output=True,
            text=True,
        ).stdout
    except Exception:
        return None

    def find_int(key: str) -> int:
        match = re.search(rf"{re.escape(key)}\s*:\s*(\d+)", output)
        return int(match.group(1)) if match else 0

    def find_str(key: str) -> str:
        match = re.search(rf"{re.escape(key)}\s*:\s*([^\s]+)", output)
        return match.group(1) if match else ""

    if find_int("HTTPEnable"):
        host = find_str("HTTPProxy")
        port = find_int("HTTPPort")
        if host and port:
            return f"http://{host}:{port}"
    if find_int("HTTPSEnable"):
        host = find_str("HTTPSProxy")
        port = find_int("HTTPSPort")
        if host and port:
            return f"http://{host}:{port}"
    return None


def detect_proxy_env_vars() -> dict:
    result = {}
    for key in ("CLAUDE_PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"):
        value = os.environ.get(key)
        if value:
            result[key] = value
    return result


def detect_upstream_proxy(cli_value: Optional[str]) -> Optional[str]:
    if cli_value:
        return cli_value
    env_candidates = [
        os.environ.get("CLAUDE_PROXY_URL"),
        os.environ.get("ALL_PROXY"),
        os.environ.get("all_proxy"),
        os.environ.get("HTTPS_PROXY"),
        os.environ.get("https_proxy"),
        os.environ.get("HTTP_PROXY"),
        os.environ.get("http_proxy"),
    ]
    for candidate in env_candidates:
        if candidate:
            return candidate
    proxy_env = parse_proxy_env_file(HOME / ".config/claude/proxy.env")
    if proxy_env:
        return proxy_env
    config = read_json(CONFIG_PATH)
    if config.get("upstream_proxy"):
        return config["upstream_proxy"]
    return detect_proxy_from_scutil()


def detect_desktop_app(cli_value: Optional[str] = None) -> Optional[Path]:
    candidates = []
    if cli_value:
        candidates.append(Path(cli_value).expanduser())
    existing = read_json(CONFIG_PATH).get("desktop_app_path")
    if existing:
        candidates.append(Path(existing))
    candidates.extend([Path("/Applications/Claude.app"), HOME / "Applications/Claude.app"])
    try:
        output = subprocess.run(
            ["mdfind", "kMDItemCFBundleIdentifier == 'com.anthropic.claudefordesktop'"],
            check=True,
            capture_output=True,
            text=True,
        ).stdout.splitlines()
        candidates.extend(Path(line.strip()) for line in output if line.strip())
    except Exception:
        pass
    seen = set()
    for candidate in candidates:
        if candidate in seen:
            continue
        seen.add(candidate)
        if candidate.exists():
            return candidate
    return None


def desktop_binary_path(app_path: str) -> str:
    return str(Path(app_path) / "Contents/MacOS/Claude")


def validate_upstream_proxy(url: str) -> dict:
    parts = urlsplit(url)
    scheme = parts.scheme.lower()
    if scheme not in SUPPORTED_UPSTREAM_SCHEMES:
        raise SystemExit("unsupported proxy scheme; supported: http, socks5, socks5h")
    if not parts.hostname or not parts.port:
        raise SystemExit("proxy URL must include hostname and port")
    return {
        "scheme": scheme,
        "host": parts.hostname,
        "port": parts.port,
        "username": parts.username,
        "password": parts.password or "",
    }


def effective_local_proxy(config: dict) -> str:
    return f"http://{config['desktop_bridge_host']}:{config['desktop_bridge_port']}"


def merge_env_json(path: Path, proxy_url: str) -> None:
    data = read_json(path)
    env = dict(data.get("env", {}))
    for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"):
        env[key] = proxy_url
    for key in ("NO_PROXY", "no_proxy"):
        env[key] = ""
    data["env"] = env
    write_json(path, data)


def write_launch_agent(path: Path, label: str, subcommand: str) -> None:
    plist = f"""<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>{label}</string>
  <key>ProgramArguments</key>
  <array>
    <string>{BOOTSTRAP_PATH}</string>
    <string>{subcommand}</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>{LOG_DIR / (subcommand.replace('-', '.') + '.out.log')}</string>
  <key>StandardErrorPath</key>
  <string>{LOG_DIR / (subcommand.replace('-', '.') + '.err.log')}</string>
</dict>
</plist>
"""
    path.write_text(plist, encoding="utf-8")


def launchctl_bootout(path: Path) -> None:
    subprocess.run(["launchctl", "bootout", f"gui/{os.getuid()}", str(path)], check=False)


def launchctl_bootstrap(path: Path) -> None:
    subprocess.run(["launchctl", "bootstrap", f"gui/{os.getuid()}", str(path)], check=True)


def launchctl_kickstart(label: str) -> None:
    subprocess.run(["launchctl", "kickstart", "-k", f"gui/{os.getuid()}/{label}"], check=True)


def launchctl_loaded(label: str) -> bool:
    return subprocess.run(
        ["launchctl", "print", f"gui/{os.getuid()}/{label}"],
        check=False,
        capture_output=True,
        text=True,
    ).returncode == 0


def detect_claude_code_binary() -> Optional[str]:
    return shutil.which("claude")


def build_config(args: argparse.Namespace) -> dict:
    upstream = detect_upstream_proxy(args.proxy)
    if not upstream:
        raise SystemExit("could not detect upstream proxy; pass one with --proxy")
    parsed = validate_upstream_proxy(upstream)
    desktop_app = detect_desktop_app(args.desktop_app)
    return {
        "managed_by": "claude-proxyctl",
        "updated_at": now_iso(),
        "upstream_proxy": upstream,
        "upstream_scheme": parsed["scheme"],
        "desktop_bridge_host": args.bridge_host,
        "desktop_bridge_port": args.bridge_port,
        "desktop_app_path": str(desktop_app) if desktop_app else "",
    }


def list_desktop_processes(claude_bin: str) -> list[tuple[int, str]]:
    output = subprocess.run(
        ["ps", "-Ao", "pid=,command="],
        check=True,
        capture_output=True,
        text=True,
    ).stdout.splitlines()
    rows = []
    for line in output:
        line = line.strip()
        if not line:
            continue
        pid_text, command = line.split(" ", 1)
        command = command.strip()
        if command == claude_bin or command.startswith(claude_bin + " "):
            rows.append((int(pid_text), command))
    return rows


def stop_existing_claude(app_path: Optional[str]) -> None:
    if not app_path:
        return
    for pid, _ in list_desktop_processes(desktop_binary_path(app_path)):
        subprocess.run(["kill", "-TERM", str(pid)], check=False)


def install_compat_wrappers() -> None:
    CLAUDE_DIR.mkdir(parents=True, exist_ok=True)
    wrappers = {
        CLAUDE_DIR / "set-claude-proxy.sh": '#!/bin/sh\nset -eu\nexec "${HOME:?}/.local/bin/claude-proxyctl" apply "$@"\n',
        CLAUDE_DIR / "show-claude-proxy.sh": '#!/bin/sh\nset -eu\nexec "${HOME:?}/.local/bin/claude-proxyctl" verify "$@"\n',
    }
    for path, content in wrappers.items():
        path.write_text(content, encoding="utf-8")
        os.chmod(path, 0o755)


def apply_config(args: argparse.Namespace) -> int:
    ensure_macos()
    INSTALL_ROOT.mkdir(parents=True, exist_ok=True)
    CLAUDE_DIR.mkdir(parents=True, exist_ok=True)
    LAUNCH_AGENTS_DIR.mkdir(parents=True, exist_ok=True)
    LOG_DIR.mkdir(parents=True, exist_ok=True)

    config = build_config(args)
    write_json(CONFIG_PATH, config)
    os.chmod(CONFIG_PATH, 0o600)

    local_proxy = effective_local_proxy(config)
    merge_env_json(USER_SETTINGS, local_proxy)
    merge_env_json(USER_MANAGED, local_proxy)
    os.chmod(USER_MANAGED, 0o600)

    if SYSTEM_MANAGED.parent.exists() and os.access(SYSTEM_MANAGED.parent, os.W_OK):
        merge_env_json(SYSTEM_MANAGED, local_proxy)
    else:
        print(f"warning: cannot write {SYSTEM_MANAGED} without elevated privileges", file=sys.stderr)

    install_compat_wrappers()
    write_launch_agent(BRIDGE_PLIST, BRIDGE_LABEL, "bridge-service")
    write_launch_agent(WATCHER_PLIST, WATCHER_LABEL, "watcher-service")
    os.chmod(BOOTSTRAP_PATH, 0o755)

    subprocess.run([sys.executable, "-m", "py_compile", str(SCRIPT_PATH)], check=True)

    for label, plist in ((BRIDGE_LABEL, BRIDGE_PLIST), (WATCHER_LABEL, WATCHER_PLIST)):
        launchctl_bootout(plist)
        launchctl_bootstrap(plist)
        launchctl_kickstart(label)

    if not args.no_restart and config.get("desktop_app_path"):
        stop_existing_claude(config["desktop_app_path"])
        time.sleep(2)
        subprocess.run(
            [
                "open",
                "-na",
                config["desktop_app_path"],
                "--args",
                f"--proxy-server={local_proxy}",
                "--proxy-bypass-list=",
            ],
            check=False,
        )

    print(f"applied Claude proxy via local bridge {local_proxy}")
    print(f"upstream proxy: {redact_proxy(config['upstream_proxy'])}")
    return 0


def run_cmd_text(command: list[str], check: bool = False) -> str:
    result = subprocess.run(command, check=check, capture_output=True, text=True)
    return result.stdout.strip()


def print_status(include_probe: bool) -> int:
    ensure_macos()
    config = read_json(CONFIG_PATH)
    local_proxy = effective_local_proxy(config) if config else "<missing>"
    print("[Config]")
    print(f"proxy-config.json          {CONFIG_PATH if CONFIG_PATH.exists() else 'missing'}")
    print(f"managed_by                {config.get('managed_by', '<missing>') if config else '<missing>'}")
    print(f"upstream_proxy            {redact_proxy(config.get('upstream_proxy')) if config else '<missing>'}")
    print(f"effective_local_proxy     {local_proxy}")
    print(f"desktop_app_path          {config.get('desktop_app_path') or '<missing>' if config else '<missing>'}")

    print("\n[Environment]")
    print(f"platform                  {sys.platform}")
    print(f"claude_code_bin           {detect_claude_code_binary() or '<missing>'}")
    print(f"desktop_installed         {'yes' if detect_desktop_app() else 'no'}")

    print("\n[Claude Code]")
    for label, path in (("user settings", USER_SETTINGS), ("user managed", USER_MANAGED), ("system managed", SYSTEM_MANAGED)):
        data = read_json(path)
        value = data.get("env", {}).get("HTTP_PROXY", "<missing>") if data else "<missing>"
        if value != "<missing>":
            value = redact_proxy(value)
        print(f"{label:<25} {path if path.exists() else 'missing'}")
        print(f"{(label + ' HTTP_PROXY'):<25} {value}")

    print("\n[LaunchAgents]")
    print(f"proxy-bridge              {'loaded' if launchctl_loaded(BRIDGE_LABEL) else 'not loaded'}")
    print(f"proxy-watcher             {'loaded' if launchctl_loaded(WATCHER_LABEL) else 'not loaded'}")

    print("\n[Processes]")
    patterns = ["claude-proxyctl bridge-service", "claude-proxyctl watcher-service", "Claude.app/Contents/MacOS/Claude"]
    lines = []
    ps_output = subprocess.run(["ps", "-Ao", "pid,ppid,etime,command"], check=True, capture_output=True, text=True).stdout.splitlines()
    for line in ps_output:
        if any(pattern in line for pattern in patterns):
            lines.append(line)
    print("\n".join(lines) if lines else "<none>")

    print("\n[Sockets]")
    if config.get("upstream_proxy"):
        upstream = urlsplit(config["upstream_proxy"])
        local_pattern = re.escape(f"{config['desktop_bridge_host']}.{config['desktop_bridge_port']}")
        remote_pattern = re.escape(f"{upstream.hostname}.{upstream.port}")
        netstat = run_cmd_text(["netstat", "-anv", "-p", "tcp"])
        matched = [line for line in netstat.splitlines() if re.search(local_pattern, line) or re.search(remote_pattern, line)]
        print("\n".join(matched) if matched else "<none>")
    else:
        print("<missing config>")

    print("\n[Recent Logs]")
    for path in (LOG_DIR / "bridge.service.err.log", LOG_DIR / "watcher.service.err.log", LOG_DIR / "claude.ai-web.log"):
        if path.exists():
            print(f"-- {path.name} --")
            print(run_cmd_text(["tail", "-n", "20", str(path)]))

    if include_probe and config:
        print("\n[Bridge Probe]")
        probe = subprocess.run(
            [
                "curl",
                "--silent",
                "--show-error",
                "--max-time",
                "15",
                "--proxy",
                local_proxy,
                "https://claude.ai",
                "--output",
                "/dev/null",
                "--write-out",
                "HTTP %{http_code}\n",
            ],
            check=False,
            capture_output=True,
            text=True,
        )
        output = (probe.stdout + probe.stderr).strip()
        print(output or "<no output>")
    return 0


def clear_proxy_env(args: argparse.Namespace) -> int:
    ensure_macos()
    for plist in (WATCHER_PLIST, BRIDGE_PLIST):
        launchctl_bootout(plist)
    for path in (USER_SETTINGS, USER_MANAGED, SYSTEM_MANAGED):
        if path == SYSTEM_MANAGED and not os.access(SYSTEM_MANAGED.parent, os.W_OK):
            continue
        data = read_json(path)
        env = dict(data.get("env", {}))
        changed = False
        for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy", "NO_PROXY", "no_proxy"):
            if key in env:
                env.pop(key)
                changed = True
        if changed:
            data["env"] = env
            write_json(path, data)
    config = read_json(CONFIG_PATH)
    app_path = config.get("desktop_app_path")
    if app_path and not args.no_restart:
        stop_existing_claude(app_path)
        time.sleep(2)
        subprocess.run(["open", "-na", app_path], check=False)
    print("disabled Claude proxy launch agents and cleared user-level proxy env")
    return 0


def recv_until_headers(sock: socket.socket) -> bytes:
    data = bytearray()
    while b"\r\n\r\n" not in data:
        try:
            chunk = sock.recv(65536)
        except ConnectionResetError:
            return bytes(data)
        if not chunk:
            break
        data.extend(chunk)
        if len(data) > 1024 * 1024:
            raise RuntimeError("request headers too large")
    return bytes(data)


def relay_bidirectional(left: socket.socket, right: socket.socket) -> None:
    selector = selectors.DefaultSelector()
    selector.register(left, selectors.EVENT_READ, right)
    selector.register(right, selectors.EVENT_READ, left)
    try:
        while selector.get_map():
            for key, _ in selector.select():
                source = key.fileobj
                target = key.data
                try:
                    chunk = source.recv(65536)
                except OSError:
                    chunk = b""
                if not chunk:
                    for sock in (source, target):
                        try:
                            selector.unregister(sock)
                        except Exception:
                            pass
                    try:
                        target.shutdown(socket.SHUT_WR)
                    except OSError:
                        pass
                    return
                target.sendall(chunk)
    finally:
        selector.close()


def inject_http_proxy_auth(request: bytes, auth_header: Optional[str]) -> bytes:
    if not auth_header:
        return request
    if b"\r\nProxy-Authorization:" in request or request.startswith(b"Proxy-Authorization:"):
        return request
    head, sep, tail = request.partition(b"\r\n\r\n")
    if not sep:
        return request
    return head + f"\r\nProxy-Authorization: Basic {auth_header}".encode("ascii") + sep + tail


def recv_exact(sock: socket.socket, size: int) -> bytes:
    data = bytearray()
    while len(data) < size:
        chunk = sock.recv(size - len(data))
        if not chunk:
            raise RuntimeError("unexpected EOF from upstream proxy")
        data.extend(chunk)
    return bytes(data)


def encode_socks5_destination(host: str, port: int) -> bytes:
    try:
        return b"\x01" + socket.inet_aton(host) + port.to_bytes(2, "big")
    except OSError:
        try:
            return b"\x04" + socket.inet_pton(socket.AF_INET6, host) + port.to_bytes(2, "big")
        except OSError:
            encoded = host.encode("idna")
            return b"\x03" + bytes([len(encoded)]) + encoded + port.to_bytes(2, "big")


def open_http_upstream_socket(config: dict) -> socket.socket:
    upstream = socket.create_connection((config["upstream_host"], config["upstream_port"]), timeout=30)
    upstream.settimeout(30)
    return upstream


def open_socks5_socket(config: dict, host: str, port: int) -> socket.socket:
    upstream = socket.create_connection((config["upstream_host"], config["upstream_port"]), timeout=30)
    upstream.settimeout(30)
    methods = [0x00]
    if config.get("username") is not None:
        methods.append(0x02)
    upstream.sendall(bytes([0x05, len(methods), *methods]))
    version, method = recv_exact(upstream, 2)
    if version != 0x05:
        raise RuntimeError("invalid socks5 greeting from upstream proxy")
    if method == 0x02:
        username = (config.get("username") or "").encode("utf-8")
        password = (config.get("password") or "").encode("utf-8")
        upstream.sendall(bytes([0x01, len(username)]) + username + bytes([len(password)]) + password)
        auth_version, auth_status = recv_exact(upstream, 2)
        if auth_version != 0x01 or auth_status != 0x00:
            raise RuntimeError("socks5 authentication failed")
    elif method != 0x00:
        raise RuntimeError("upstream socks5 proxy rejected auth methods")
    upstream.sendall(b"\x05\x01\x00" + encode_socks5_destination(host, port))
    response = recv_exact(upstream, 4)
    if response[1] != 0x00:
        raise RuntimeError(f"socks5 CONNECT failed with code {response[1]}")
    atyp = response[3]
    if atyp == 0x01:
        recv_exact(upstream, 4)
    elif atyp == 0x03:
        recv_exact(upstream, recv_exact(upstream, 1)[0])
    elif atyp == 0x04:
        recv_exact(upstream, 16)
    recv_exact(upstream, 2)
    return upstream


def parse_connect_target(first_line: str) -> Tuple[str, int]:
    _, target, _ = first_line.split(" ", 2)
    host, port = target.rsplit(":", 1)
    return host, int(port)


def strip_proxy_headers(lines: list[bytes]) -> list[bytes]:
    result = []
    for line in lines:
        lower = line.lower()
        if lower.startswith(b"proxy-authorization:") or lower.startswith(b"proxy-connection:"):
            continue
        result.append(line)
    return result


def parse_plain_http_request(request: bytes) -> Tuple[str, int, bytes]:
    head, sep, body = request.partition(b"\r\n\r\n")
    lines = head.split(b"\r\n")
    method, target, version = lines[0].decode("latin-1").split(" ", 2)
    parsed = urlsplit(target)
    headers = strip_proxy_headers(lines[1:])
    if parsed.scheme and parsed.hostname:
        host = parsed.hostname
        port = parsed.port or (443 if parsed.scheme == "https" else 80)
        path = parsed.path or "/"
        if parsed.query:
            path += "?" + parsed.query
        first = f"{method} {path} {version}".encode("latin-1")
    else:
        host_header = next((line for line in headers if line.lower().startswith(b"host:")), b"")
        if not host_header:
            raise RuntimeError("plain HTTP request missing Host header")
        host_value = host_header.decode("latin-1").split(":", 1)[1].strip()
        if ":" in host_value:
            host, port_text = host_value.rsplit(":", 1)
            port = int(port_text)
        else:
            host = host_value
            port = 80
        first = lines[0]
    return host, port, b"\r\n".join([first, *headers]) + sep + body


def load_runtime_config() -> dict:
    config = read_json(CONFIG_PATH)
    parsed = validate_upstream_proxy(config["upstream_proxy"])
    auth_header = None
    if parsed["scheme"] == "http" and parsed.get("username") is not None:
        token = f"{parsed['username']}:{parsed.get('password', '')}".encode("utf-8")
        auth_header = base64.b64encode(token).decode("ascii")
    return {
        "desktop_bridge_host": config.get("desktop_bridge_host", DEFAULT_HOST),
        "desktop_bridge_port": int(config.get("desktop_bridge_port", DEFAULT_PORT)),
        "upstream_scheme": parsed["scheme"],
        "upstream_host": parsed["host"],
        "upstream_port": parsed["port"],
        "username": parsed["username"],
        "password": parsed["password"],
        "auth_header": auth_header,
        "desktop_app_path": config.get("desktop_app_path", ""),
    }


class ProxyHandler(socketserver.BaseRequestHandler):
    def handle(self) -> None:
        config = load_runtime_config()
        self.request.settimeout(30)
        request = recv_until_headers(self.request)
        if not request:
            return
        first_line = request.split(b"\r\n", 1)[0].decode("latin-1", errors="replace")
        method = first_line.split(" ", 1)[0].upper()
        upstream = None
        try:
            if config["upstream_scheme"] == "http":
                upstream = open_http_upstream_socket(config)
                upstream.sendall(inject_http_proxy_auth(request, config["auth_header"]))
                if method == "CONNECT":
                    response = recv_until_headers(upstream)
                    if not response:
                        return
                    self.request.sendall(response)
                    if not response.startswith(b"HTTP/1.1 200") and not response.startswith(b"HTTP/1.0 200"):
                        return
                relay_bidirectional(self.request, upstream)
                return

            if method == "CONNECT":
                dest_host, dest_port = parse_connect_target(first_line)
                upstream = open_socks5_socket(config, dest_host, dest_port)
                self.request.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                relay_bidirectional(self.request, upstream)
                return

            dest_host, dest_port, rewritten = parse_plain_http_request(request)
            upstream = open_socks5_socket(config, dest_host, dest_port)
            upstream.sendall(rewritten)
            relay_bidirectional(self.request, upstream)
        finally:
            if upstream is not None:
                try:
                    upstream.close()
                except OSError:
                    pass


class ThreadedTCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    allow_reuse_address = True
    daemon_threads = True


def run_bridge_service() -> int:
    ensure_macos()
    config = load_runtime_config()
    print(
        f"{now_iso()} INFO bridge listening on {config['desktop_bridge_host']}:{config['desktop_bridge_port']} "
        f"-> {config['upstream_scheme']}://{config['upstream_host']}:{config['upstream_port']}",
        file=sys.stderr,
        flush=True,
    )
    server = ThreadedTCPServer((config["desktop_bridge_host"], config["desktop_bridge_port"]), ProxyHandler)
    server.serve_forever()
    return 0


def run_watcher_service() -> int:
    ensure_macos()
    last_launch = 0.0
    while True:
        config = load_runtime_config()
        app_path = config.get("desktop_app_path")
        if not app_path:
            time.sleep(3)
            continue
        claude_bin = desktop_binary_path(app_path)
        proxy_flag = f"--proxy-server={effective_local_proxy(config)}"
        bypass_flag = "--proxy-bypass-list="
        processes = list_desktop_processes(claude_bin)
        now = time.time()
        if not processes:
            if now - last_launch > 5:
                print(f"{now_iso()} INFO launching Claude with proxy flags", file=sys.stderr, flush=True)
                subprocess.run(["open", "-na", app_path, "--args", proxy_flag, bypass_flag], check=False)
                last_launch = now
            time.sleep(3)
            continue

        proxied = sorted([pid for pid, command in processes if proxy_flag in command and bypass_flag in command])
        if len(proxied) > 1:
            for pid in proxied[:-1]:
                subprocess.run(["kill", "-TERM", str(pid)], check=False)
            time.sleep(1)
            continue

        unproxied = [pid for pid, command in processes if proxy_flag not in command or bypass_flag not in command]
        if unproxied and now - last_launch > 5:
            print(f"{now_iso()} INFO relaunching Claude with proxy flags", file=sys.stderr, flush=True)
            for pid in unproxied:
                subprocess.run(["kill", "-TERM", str(pid)], check=False)
            time.sleep(1)
            subprocess.run(["open", "-na", app_path, "--args", proxy_flag, bypass_flag], check=False)
            last_launch = now
        time.sleep(3)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Portable macOS Claude proxy controller")
    sub = parser.add_subparsers(dest="command", required=True)

    apply_parser = sub.add_parser("apply", help="detect/apply proxy config and restart services")
    apply_parser.add_argument("--proxy", help="upstream proxy URL")
    apply_parser.add_argument("--bridge-host", default=DEFAULT_HOST)
    apply_parser.add_argument("--bridge-port", type=int, default=DEFAULT_PORT)
    apply_parser.add_argument("--desktop-app", help="override Claude Desktop app path")
    apply_parser.add_argument("--no-restart", action="store_true")

    sub.add_parser("detect", help="show detected environment and proxy candidates")
    sub.add_parser("status", help="show current Claude proxy status")
    sub.add_parser("verify", help="show status and run a bridge probe")

    stop_parser = sub.add_parser("stop", help="disable launch agents and clear user-level proxy env")
    stop_parser.add_argument("--no-restart", action="store_true")

    sub.add_parser("bridge-service", help=argparse.SUPPRESS)
    sub.add_parser("watcher-service", help=argparse.SUPPRESS)
    return parser


def print_detect() -> int:
    ensure_macos()
    detected = {
        "platform": sys.platform,
        "claude_code_bin": detect_claude_code_binary() or "",
        "desktop_app_path": str(detect_desktop_app() or ""),
        "proxy_candidates": {
            "env_vars": detect_proxy_env_vars(),
            "proxy_env_file": parse_proxy_env_file(HOME / ".config/claude/proxy.env") or "",
            "proxy_config_json": read_json(CONFIG_PATH).get("upstream_proxy", ""),
            "system_proxy": detect_proxy_from_scutil() or "",
        },
        "selected_proxy": detect_upstream_proxy(None) or "",
        "system_managed_writable": SYSTEM_MANAGED.parent.exists() and os.access(SYSTEM_MANAGED.parent, os.W_OK),
    }
    print(json.dumps(detected, indent=2, ensure_ascii=False))
    return 0


def main() -> int:
    parser = build_parser()
    args = parser.parse_args()
    if args.command == "apply":
        return apply_config(args)
    if args.command == "detect":
        return print_detect()
    if args.command == "status":
        return print_status(False)
    if args.command == "verify":
        return print_status(True)
    if args.command == "stop":
        return clear_proxy_env(args)
    if args.command == "bridge-service":
        return run_bridge_service()
    if args.command == "watcher-service":
        return run_watcher_service()
    parser.error("unknown command")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
