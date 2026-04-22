# Claude Proxy Desktop (Wails) Implementation Design

## Goal

Build a desktop control plane for `claude-proxyctl` that lets a user:

- configure the upstream proxy
- start and stop Claude proxying
- monitor proxy health
- inspect Claude-related traffic
- verify that Claude traffic is using the configured upstream instead of system proxy or direct egress

The desktop app must not become the proxy engine itself. The proxy engine remains a background service. The GUI is only a control and observability surface.

## Product Direction

### Recommended architecture

Use a three-part architecture:

1. `claude-proxyd`
   A long-running Go daemon that owns config, bridge, watcher, verification, traffic metrics, and process integration.

2. `claude-proxyctl`
   A CLI client that talks to the daemon over localhost HTTP or Unix domain socket / named pipe transport.

3. `claude-proxy-desktop`
   A Wails desktop app that talks to the same daemon API as the CLI.

This is the preferred shape because it isolates the long-running proxy engine from the desktop UI lifecycle. If the GUI crashes or closes, proxying must continue. CLI and GUI also stay consistent because both use the same control API.

### Non-goals for phase 1

- packet capture
- TLS interception
- per-request body inspection
- cloud sync
- multi-user profile management
- auto-discovery of paid proxy providers

## User Experience

### Primary flows

1. First-run setup
   The user opens the desktop app, sees environment status, enters an upstream proxy URL, tests connectivity, saves config, and clicks Start.

2. Daily use
   The user opens the app and sees whether proxying is active, whether Claude Desktop is attached, whether Claude Code env config is correct, and whether traffic is flowing through the intended upstream.

3. Incident handling
   If Claude fails to connect or traffic falls back, the app shows a red health state, highlights the failing subsystem, and provides one-click actions for Restart, Reapply, Verify, and View Logs.

### Desktop screens

The first version should contain six screens or tabs:

- Overview
- Configuration
- Runtime
- Traffic
- Verification
- Logs

## System Architecture

### Runtime topology

On macOS and Windows the runtime shape should be:

1. GUI or CLI writes config to the daemon
2. daemon persists config
3. daemon starts local bridge
4. daemon starts platform-specific watcher
5. Claude Code is configured to point to local bridge
6. Claude Desktop is launched or relaunched with local proxy flags
7. daemon emits state, metrics, and events
8. GUI subscribes to event stream for live updates

### Core principle

The daemon must own state transitions. The GUI must not directly modify LaunchAgents, scheduled tasks, config files, or Claude process flags. The GUI should invoke daemon commands only.

## Repository Layout

Recommended target layout:

```text
cmd/
  claude-proxyctl/
  claude-proxyd/
  claude-proxy-desktop/
internal/
  app/
    config/
    runtime/
    verify/
    metrics/
    api/
    platform/
      darwin/
      windows/
  proxy/
    bridge/
    upstream/
      httpproxy/
      socks5/
  claude/
    code/
    desktop/
web/
  src/
    app/
    pages/
    components/
    hooks/
    store/
docs/
  plans/
scripts/
dist/
```

### Ownership by package

- `internal/app/config`
  Load, validate, migrate, and persist config.

- `internal/app/runtime`
  Start, stop, and supervise bridge, watcher, and verification jobs.

- `internal/app/metrics`
  Maintain connection stats, byte counters, error counters, and recent events.

- `internal/app/api`
  Local control API exposed to CLI and GUI.

- `internal/app/platform`
  Platform-specific service registration, process inspection, and autostart integration.

- `internal/proxy/bridge`
  Local listener, CONNECT handling, plain HTTP forwarding, and byte counting.

- `internal/proxy/upstream`
  Shared abstraction for HTTP and SOCKS5 upstream transport.

- `internal/claude/code`
  User-level and system-level Claude Code config integration.

- `internal/claude/desktop`
  Desktop process detection, launch args, watcher behavior, and attach state.

- `web/`
  Wails frontend.

## Configuration Model

### Stored config

The daemon config should become a richer structure than the current JSON:

```json
{
  "managed_by": "claude-proxyd",
  "updated_at": "2026-04-22T00:00:00Z",
  "proxy": {
    "url": "socks5://user:pass@host:port",
    "scheme": "socks5",
    "strict_mode": true,
    "connect_timeout_ms": 10000,
    "idle_timeout_ms": 60000
  },
  "bridge": {
    "host": "127.0.0.1",
    "port": 46321
  },
  "desktop": {
    "app_path": "/Applications/Claude.app",
    "auto_launch": true,
    "auto_recover": true
  },
  "code": {
    "write_user_settings": true,
    "write_user_managed_settings": true,
    "write_system_managed_settings": false
  },
  "verify": {
    "block_system_proxy_fallback": true,
    "detect_direct_egress": true
  }
}
```

### Sensitive data

Phase 1 may keep credentials in config for speed, but the design should reserve a credential provider boundary. The daemon should expose an internal interface so credentials can later move to:

- macOS Keychain
- Windows Credential Manager

without changing UI or API contracts.

## Daemon API

### Transport

Use localhost HTTP plus server-sent events for phase 1.

- macOS
  `http://127.0.0.1:<control-port>`

- Windows
  Same default for simplicity unless firewall friction appears

SSE is enough for streaming status and logs. WebSocket is optional and can be deferred.

### API surface

#### Read endpoints

- `GET /v1/health`
- `GET /v1/config`
- `GET /v1/runtime`
- `GET /v1/traffic/summary`
- `GET /v1/traffic/connections`
- `GET /v1/logs?source=bridge|watcher|verify|daemon`
- `GET /v1/verify/latest`
- `GET /v1/events`

#### Mutating endpoints

- `PUT /v1/config`
- `POST /v1/runtime/start`
- `POST /v1/runtime/stop`
- `POST /v1/runtime/restart`
- `POST /v1/runtime/reapply`
- `POST /v1/verify/run`
- `POST /v1/desktop/relaunch`

### Response model

All responses should carry:

- `ok`
- `message`
- `data`
- `timestamp`

Example:

```json
{
  "ok": true,
  "message": "runtime started",
  "data": {
    "state": "running"
  },
  "timestamp": "2026-04-22T12:00:00Z"
}
```

## Runtime State Model

### High-level daemon state

The daemon should expose one top-level state machine:

- `stopped`
- `starting`
- `running`
- `degraded`
- `stopping`
- `error`

### Subsystem states

Each subsystem needs its own state:

- bridge
  `stopped | listening | active | error`

- desktop watcher
  `stopped | watching | recovering | error`

- Claude Code integration
  `unconfigured | configured | drifted | error`

- Claude Desktop integration
  `not_found | not_running | attached | drifted | error`

- verification
  `idle | running | pass | fail`

## Traffic and Monitoring

### Phase 1 metrics

The daemon should track connection-level metrics instead of deep packet content.

Per connection:

- connection id
- source subsystem
- client address
- upstream host and port
- target host and port if known
- start time
- last activity time
- bytes in
- bytes out
- status
- error text

Aggregate metrics:

- active connections
- total connections
- bytes in
- bytes out
- failed connects
- reconnect count
- verification failures

### Required UI signals

The GUI should make these questions obvious:

- is the daemon running
- is the bridge listening
- is Claude Desktop attached to our bridge
- is Claude Code pointed at our bridge
- is the bridge connected to the configured upstream
- are there any signs of direct egress or system proxy fallback

## Verification Strategy

### Strict mode

Strict mode should be on by default.

In strict mode:

- system proxy is never used as a candidate upstream
- missing explicit upstream config is a hard failure
- Claude Code env always points to the local bridge
- `NO_PROXY` is cleared
- Claude Desktop is launched with empty bypass list
- verification failure marks runtime as `degraded` or `error`

### Verification checks

The daemon should expose a structured verification result with these checks:

1. Config present
2. Bridge listening
3. Claude Code configured to local bridge
4. Claude Desktop launched with local bridge flags
5. Claude Desktop network process connected to local bridge
6. Bridge connected to configured upstream
7. No configured fallback to system proxy
8. No direct Claude egress observed outside bridge path

Each check should be:

- `pass`
- `fail`
- `warn`

with evidence text and timestamp.

## Wails Frontend Design

### Stack

Recommended:

- Wails v2
- React + TypeScript
- lightweight state store
  `zustand` is enough
- charting only if truly needed
  otherwise plain tables first

### Frontend routes

- `/`
  Overview
- `/config`
  Proxy and platform settings
- `/runtime`
  Start, stop, restart, and subsystem state
- `/traffic`
  Connection table and counters
- `/verify`
  Verification result and evidence
- `/logs`
  Tailing views

### Frontend component model

- `StatusCard`
- `SubsystemBadge`
- `ProxyConfigForm`
- `TrafficSummaryBar`
- `ConnectionTable`
- `VerificationChecklist`
- `LogViewer`
- `ActionBar`

### Frontend state

Keep state normalized:

- config snapshot
- runtime snapshot
- traffic summary
- traffic connection list
- latest verification result
- live event queue

## Wails App Boundaries

### Preferred integration mode

The Wails desktop app should not embed the daemon runtime directly in the UI process.

Preferred startup model:

1. GUI starts
2. GUI checks for local daemon
3. if missing, GUI starts daemon as child or background process
4. GUI uses API client only

This preserves the clean separation between control plane and runtime engine.

### Alternative

Wails could embed the daemon packages in-process and only split the bridge and watcher into goroutines. That is faster to build but weaker operationally. It also increases coupling and makes CLI reuse harder.

Recommendation:
keep daemon as a separate process.

## Platform Design

### macOS

- autostart:
  LaunchAgents for daemon or its bridge and watcher subprocesses
- desktop attach:
  `open -na /Applications/Claude.app --args ...`
- process inspection:
  `ps`, `lsof`, `netstat`, `launchctl`

### Windows

- autostart:
  Scheduled Tasks first, Windows Service later if needed
- desktop attach:
  start executable directly with args
- process inspection:
  PowerShell, CIM, `tasklist`, `netstat -ano`

## Security and Safety

### Required safeguards

- bind control API to localhost only
- require explicit user action before overwriting config
- redact credentials in all logs and UI
- never display raw proxy passwords after save
- rotate log files
- cap retained connection history

### Error handling

Every mutating action should return:

- user-facing message
- machine-readable status
- remediation hint

Example:

- cannot start bridge because port is occupied
- desktop path missing
- upstream authentication failed
- watcher cannot relaunch Claude Desktop

## Implementation Phases

### Phase 1: Core refactor

Deliverables:

- split current Go CLI into reusable internal packages
- add `claude-proxyd`
- CLI becomes daemon client
- state, metrics, and event model introduced

Success criteria:

- CLI can start and stop daemon
- bridge and watcher still work
- status output comes from daemon API instead of direct local orchestration

### Phase 2: Desktop MVP

Deliverables:

- Wails app skeleton
- Overview, Configuration, Runtime, Logs screens
- local API client
- start, stop, reapply, verify actions

Success criteria:

- user can configure upstream in GUI
- user can start and stop runtime in GUI
- user can see subsystem health and logs

### Phase 3: Traffic and Verification

Deliverables:

- connection model
- byte counters
- verification checklist
- degraded state display

Success criteria:

- GUI clearly shows whether Claude is using the configured upstream
- verification failures are obvious and actionable

### Phase 4: Windows hardening

Deliverables:

- stable watcher start and stop on Windows
- scheduled task integration
- path discovery improvements
- Windows validation checklist

Success criteria:

- install, start, verify works on real Windows machine

## Recommended First File Moves

The first implementation step should create these new files:

```text
cmd/claude-proxyd/main.go
internal/app/api/server.go
internal/app/runtime/manager.go
internal/app/config/store.go
internal/app/metrics/store.go
internal/claude/code/config.go
internal/claude/desktop/desktop.go
internal/proxy/bridge/server.go
web/package.json
web/src/main.tsx
web/src/App.tsx
wails.json
```

## Open Decisions

These are the remaining decisions worth resolving before coding:

- daemon transport:
  localhost HTTP only vs HTTP + SSE
  recommendation: HTTP + SSE

- frontend stack:
  React vs Svelte inside Wails
  recommendation: React because state-heavy control panel patterns are already familiar and component tooling is broader

- credential storage:
  config file first vs OS secret store now
  recommendation: config file first with an interface boundary for later migration

- process model:
  GUI launches daemon vs user launches daemon manually
  recommendation: GUI auto-starts daemon when missing

## Recommendation

Implement the desktop app as a Wails control panel over a separate Go daemon. Do not let the Wails process own the proxy engine directly. Start with daemon extraction and API stabilization before touching frontend polish.

That order gives the cleanest path to:

- consistent CLI and GUI behavior
- durable proxying when UI closes
- stronger verification semantics
- easier Windows support
