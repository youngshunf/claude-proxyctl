# Claude Proxy Desktop（Wails）实施设计

## 目标

构建一个 `claude-proxyctl` 的桌面控制端，让用户可以：

- 配置上游代理
- 启动和停止 Claude 代理
- 监控代理健康状态
- 查看 Claude 相关流量
- 验证 Claude 流量是否真的走了指定上游，而不是系统代理或直连

桌面端本身不应承担代理核心能力。代理核心必须继续作为后台服务存在。GUI 只负责控制和观测。

## 产品方向

### 推荐架构

采用三层结构：

1. `claude-proxyd`
   一个长期运行的 Go daemon，负责配置、bridge、watcher、验证、流量指标和 Claude 集成。

2. `claude-proxyctl`
   一个 CLI 客户端，通过本地 API 与 daemon 通信。

3. `claude-proxy-desktop`
   一个 Wails 桌面端，通过同一套本地 API 与 daemon 通信。

这是最合理的形态，因为它把“长期运行的代理引擎”和“桌面 UI 生命周期”解耦。即使 GUI 关闭或崩溃，代理也应继续运行。CLI 和 GUI 共用同一后端，也能避免逻辑分叉。

### Phase 1 非目标

- 抓包级流量分析
- TLS 中间人拦截
- 请求体内容解析
- 云同步
- 多用户配置管理
- 代理供应商自动发现

## 用户体验

### 主要流程

1. 首次配置
   用户打开桌面端，看到环境状态，输入上游代理地址，测试连通性，保存配置，然后点击启动。

2. 日常使用
   用户打开应用后，能立刻看到代理是否运行、Claude Desktop 是否被接管、Claude Code 配置是否正确、当前流量是否确实走了指定上游。

3. 异常处理
   如果 Claude 连接失败或者流量回退，界面需要显示红色状态，明确指出是哪个子系统失败，并提供 Restart、Reapply、Verify、View Logs 这类一键操作。

### 桌面端页面

第一版建议只做 6 个页面或标签：

- 概览
- 配置
- 运行时
- 流量
- 验证
- 日志

## 系统架构

### 运行拓扑

在 macOS 和 Windows 上，运行形态应当是：

1. GUI 或 CLI 把配置写入 daemon
2. daemon 持久化配置
3. daemon 启动本地 bridge
4. daemon 启动平台相关 watcher
5. Claude Code 被配置为指向本地 bridge
6. Claude Desktop 被带着本地代理参数启动或重启
7. daemon 持续输出状态、指标和事件
8. GUI 订阅事件流做实时刷新

### 核心原则

状态切换必须由 daemon 统一管理。GUI 不应该直接改 LaunchAgent、计划任务、配置文件或 Claude 的启动参数。GUI 只发命令给 daemon。

## 仓库结构建议

目标目录结构建议如下：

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

### 包职责划分

- `internal/app/config`
  负责配置加载、校验、迁移、持久化

- `internal/app/runtime`
  负责 bridge、watcher、verify 生命周期管理

- `internal/app/metrics`
  负责连接统计、字节计数、错误统计、近期事件

- `internal/app/api`
  负责本地控制 API，供 CLI 和 GUI 共用

- `internal/app/platform`
  负责平台相关服务注册、进程探测、自启动集成

- `internal/proxy/bridge`
  负责本地监听、CONNECT 处理、普通 HTTP 转发、字节计数

- `internal/proxy/upstream`
  负责 HTTP 和 SOCKS5 上游抽象

- `internal/claude/code`
  负责 Claude Code 用户级和系统级配置集成

- `internal/claude/desktop`
  负责 Desktop 进程发现、启动参数、watcher 行为和 attach 状态

- `web/`
  负责 Wails 前端

## 配置模型

### 存储配置

daemon 使用的配置模型应升级为更完整的结构：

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

### 敏感信息处理

Phase 1 为了速度，可以先允许凭证明文存配置，但必须预留凭证提供者接口。后续应能无缝迁移到：

- macOS Keychain
- Windows Credential Manager

而不改 UI 和 API 形态。

## Daemon API 设计

### 传输方式

Phase 1 建议使用本地 HTTP + Server-Sent Events。

- macOS
  `http://127.0.0.1:<control-port>`

- Windows
  同样先用本地 HTTP，除非后续遇到防火墙或权限问题

SSE 足够支持状态、日志和事件实时推送。WebSocket 可以后续再加。

### API 列表

#### 读取类接口

- `GET /v1/health`
- `GET /v1/config`
- `GET /v1/runtime`
- `GET /v1/traffic/summary`
- `GET /v1/traffic/connections`
- `GET /v1/logs?source=bridge|watcher|verify|daemon`
- `GET /v1/verify/latest`
- `GET /v1/events`

#### 写操作接口

- `PUT /v1/config`
- `POST /v1/runtime/start`
- `POST /v1/runtime/stop`
- `POST /v1/runtime/restart`
- `POST /v1/runtime/reapply`
- `POST /v1/verify/run`
- `POST /v1/desktop/relaunch`

### 返回格式

所有接口统一包含：

- `ok`
- `message`
- `data`
- `timestamp`

示例：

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

## 运行时状态模型

### 顶层状态机

daemon 应至少暴露一个顶层状态：

- `stopped`
- `starting`
- `running`
- `degraded`
- `stopping`
- `error`

### 子系统状态

每个子系统要单独暴露：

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

## 流量和监控

### Phase 1 指标

第一阶段不做抓包，只做连接级监控。

每条连接记录：

- connection id
- source subsystem
- client address
- upstream host / port
- target host / port（如果能识别）
- start time
- last activity time
- bytes in
- bytes out
- status
- error text

聚合指标：

- active connections
- total connections
- bytes in
- bytes out
- failed connects
- reconnect count
- verification failures

### GUI 必须回答的问题

界面必须让用户一眼看出：

- daemon 是否运行
- bridge 是否在监听
- Claude Desktop 是否接入了我们的 bridge
- Claude Code 是否被正确改到本地 bridge
- bridge 是否连到了指定的上游代理
- 有没有系统代理回退
- 有没有 Claude 直连

## 验证策略

### Strict Mode

严格模式建议默认开启。

开启后：

- 不把系统代理作为候选上游
- 没有显式上游配置时直接报错
- Claude Code env 必须始终指向本地 bridge
- `NO_PROXY` 一律清空
- Claude Desktop 必须强制 `--proxy-bypass-list=`
- 验证失败时运行时状态标记为 `degraded` 或 `error`

### 验证检查项

daemon 需要输出结构化验证结果，至少包括：

1. 配置是否存在
2. bridge 是否监听
3. Claude Code 是否已配置到本地 bridge
4. Claude Desktop 是否带本地 bridge 参数启动
5. Claude Desktop network process 是否连接本地 bridge
6. bridge 是否连接到了配置的上游
7. 是否存在系统代理回退
8. 是否存在 Claude 直连

每一项都应返回：

- `pass`
- `fail`
- `warn`

并带上证据文本和时间戳。

## Wails 前端设计

### 技术栈

推荐：

- Wails v2
- React + TypeScript
- 轻量状态管理
  `zustand` 足够
- 图表非必须
  第一版先用数字卡片和表格

### 前端页面

- `/`
  概览
- `/config`
  代理和平台配置
- `/runtime`
  启停、重启、重新应用
- `/traffic`
  连接表和流量统计
- `/verify`
  验证结果与证据
- `/logs`
  日志查看

### 前端组件

- `StatusCard`
- `SubsystemBadge`
- `ProxyConfigForm`
- `TrafficSummaryBar`
- `ConnectionTable`
- `VerificationChecklist`
- `LogViewer`
- `ActionBar`

### 前端状态管理

建议统一维护：

- config snapshot
- runtime snapshot
- traffic summary
- traffic connection list
- latest verification result
- live event queue

## Wails 集成边界

### 推荐集成方式

Wails 桌面端不应该把 daemon 运行时直接嵌进 UI 进程。

推荐启动模型：

1. GUI 启动
2. GUI 检查本地 daemon 是否存在
3. 如果不存在，GUI 自动拉起 daemon
4. GUI 只作为 API 客户端工作

这样最符合“UI 是控制层，daemon 是运行层”的目标。

### 替代方案

也可以把 daemon 逻辑直接嵌到 Wails 进程里，再用 goroutine 管 bridge 和 watcher。这样开发更快，但长期稳定性差，CLI 复用也更差。

结论：
推荐坚持独立 daemon。

## 平台设计

### macOS

- 自启动：
  LaunchAgents
- Desktop 接管：
  `open -na /Applications/Claude.app --args ...`
- 进程探测：
  `ps`、`lsof`、`netstat`、`launchctl`

### Windows

- 自启动：
  先用 Scheduled Tasks，后续如果需要再演进成 Windows Service
- Desktop 接管：
  直接启动可执行文件并传参
- 进程探测：
  PowerShell、CIM、`tasklist`、`netstat -ano`

## 安全和稳定性

### 必须具备的保护

- 本地控制 API 只监听 localhost
- 覆盖配置前必须是显式用户操作
- 所有日志和 UI 中必须脱敏密码
- 保存后不要再明文展示代理密码
- 日志做轮转
- 限制连接历史数量

### 错误处理

每个写操作都要返回：

- 用户可读消息
- 机器可读状态
- remediation hint

典型错误：

- bridge 端口被占用
- desktop 路径不存在
- 上游认证失败
- watcher 无法重启 Claude Desktop

## 分阶段实施

### Phase 1：后端重构

交付物：

- 从当前 Go CLI 中抽出可复用 internal 包
- 引入 `claude-proxyd`
- CLI 改成 daemon client
- 引入状态、指标和事件模型

成功标准：

- CLI 能启动和停止 daemon
- bridge / watcher 行为保持可用
- `status` 输出改为来自 daemon API，而不是 CLI 本地直接拼装

### Phase 2：桌面端 MVP

交付物：

- Wails app 骨架
- 概览、配置、运行时、日志页面
- 本地 API 客户端
- start / stop / reapply / verify 操作

成功标准：

- 用户能在 GUI 中填写和保存上游代理
- 用户能在 GUI 中启动和停止代理
- 用户能看到子系统健康状态和日志

### Phase 3：流量和验证

交付物：

- 连接模型
- 字节统计
- 验证检查表
- degraded 状态展示

成功标准：

- GUI 可以明确显示 Claude 是否真的走了指定上游
- 验证失败时有明确可执行的提示

### Phase 4：Windows 加固

交付物：

- Windows watcher 启停稳定
- 计划任务集成完善
- 路径发现更稳
- Windows 验证清单

成功标准：

- 在真实 Windows 机器上可以 install / start / verify

## 第一批建议创建的文件

第一阶段建议优先创建：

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

## 仍需锁定的决策

这些点最好在正式编码前固定：

- daemon transport
  localhost HTTP only 还是 HTTP + SSE
  推荐：HTTP + SSE

- frontend stack
  Wails 内部用 React 还是 Svelte
  推荐：React

- credential storage
  第一版先明文配置还是直接上系统凭证存储
  推荐：先明文配置，但接口边界先抽出来

- process model
  GUI 自动拉起 daemon 还是手动独立启动
  推荐：GUI 自动拉起 daemon

## 最终建议

把桌面端做成 Wails 控制面板，把代理能力继续放在独立 Go daemon 中。不要让 Wails 进程直接承载长期运行的代理引擎。

实现顺序建议：

1. 先抽出 daemon 和本地 API
2. 再做 Wails GUI
3. 最后补流量图表和更细的验证视图

这个顺序最稳，也最符合后续 CLI / GUI 共存、后台稳定运行、跨平台扩展的要求。
