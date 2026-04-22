package daemonruntime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/youngshunf/claude-proxyctl/internal/core"
)

type ApplyOptions struct {
	Proxy      string
	BridgeHost string
	BridgePort int
	DesktopApp string
	NoRestart  bool
}

type StopOptions struct {
	NoRestart bool
}

type upstreamInfo struct {
	Scheme     string
	Host       string
	Port       int
	Username   string
	Password   string
	HTTPAuth   string
	Raw        string
	Redacted   string
	BridgeURL  string
	BridgeHost string
	BridgePort int
}

func Apply(app *core.App, opts ApplyOptions, stdout, stderr io.Writer) error {
	resolvedProxy, err := app.DetectUpstreamProxy(opts.Proxy)
	if err != nil {
		return err
	}
	bridgeHost := opts.BridgeHost
	if bridgeHost == "" {
		bridgeHost = "127.0.0.1"
	}
	bridgePort := opts.BridgePort
	if bridgePort == 0 {
		bridgePort = 46321
	}
	upstream, err := parseUpstream(resolvedProxy, bridgeHost, bridgePort)
	if err != nil {
		return err
	}

	cfg := core.Config{
		ManagedBy:         "claude-proxyctl-go",
		UpdatedAt:         time.Now().UTC().Format(time.RFC3339),
		UpstreamProxy:     upstream.Raw,
		UpstreamScheme:    upstream.Scheme,
		DesktopBridgeHost: bridgeHost,
		DesktopBridgePort: bridgePort,
		DesktopAppPath:    app.DetectDesktopApp(opts.DesktopApp),
	}

	if err := ensureDir(filepath.Dir(app.ConfigPath)); err != nil {
		return err
	}
	if err := ensureDir(app.LogDir); err != nil {
		return err
	}
	if err := writeJSONFile(app.ConfigPath, cfg, 0o600); err != nil {
		return err
	}

	if err := mergeEnvJSON(app.UserSettings, upstream.BridgeURL); err != nil {
		return err
	}
	if err := mergeEnvJSON(app.UserManaged, upstream.BridgeURL); err != nil {
		return err
	}
	if core.DirWritable(filepath.Dir(app.SystemManaged)) {
		if err := mergeEnvJSON(app.SystemManaged, upstream.BridgeURL); err != nil {
			return err
		}
	} else if stderr != nil {
		fmt.Fprintf(stderr, "warning: cannot write %s without elevated privileges\n", app.SystemManaged)
	}

	if err := installCompatWrappers(app); err != nil {
		return err
	}
	if err := installPlatformServices(app); err != nil {
		return err
	}

	if !opts.NoRestart && cfg.DesktopAppPath != "" {
		if err := stopExistingClaude(cfg.DesktopAppPath); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		if err := launchClaude(cfg.DesktopAppPath, upstream.BridgeURL); err != nil {
			return err
		}
	}

	if stdout != nil {
		fmt.Fprintf(stdout, "applied Claude proxy via local bridge %s\n", upstream.BridgeURL)
		fmt.Fprintf(stdout, "upstream proxy: %s\n", upstream.Redacted)
	}
	return nil
}

func Stop(app *core.App, opts StopOptions, stdout io.Writer) error {
	cfg, _ := app.LoadConfig()
	_ = removePlatformServices(app)
	for _, path := range []string{app.UserSettings, app.UserManaged} {
		if err := clearEnvKeys(path); err != nil {
			return err
		}
	}
	if core.DirWritable(filepath.Dir(app.SystemManaged)) {
		_ = clearEnvKeys(app.SystemManaged)
	}
	if !opts.NoRestart && cfg.DesktopAppPath != "" {
		if err := stopExistingClaude(cfg.DesktopAppPath); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		if err := launchClaude(cfg.DesktopAppPath, ""); err != nil {
			return err
		}
	}
	if stdout != nil {
		fmt.Fprintln(stdout, "disabled Claude proxy services and cleared user-level proxy env")
	}
	return nil
}

func Status(app *core.App, withProbe bool) (string, error) {
	cfg, err := app.LoadConfig()
	if err != nil {
		return "", err
	}
	upstream, err := parseUpstream(cfg.UpstreamProxy, cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintln(&b, "[Config]")
	fmt.Fprintf(&b, "proxy-config.json          %s\n", app.ConfigPath)
	fmt.Fprintf(&b, "managed_by                %s\n", cfg.ManagedBy)
	fmt.Fprintf(&b, "upstream_proxy            %s\n", upstream.Redacted)
	fmt.Fprintf(&b, "effective_local_proxy     %s\n", upstream.BridgeURL)
	fmt.Fprintf(&b, "desktop_app_path          %s\n", valueOrMissing(cfg.DesktopAppPath))

	fmt.Fprintln(&b, "\n[Environment]")
	fmt.Fprintf(&b, "platform                  %s\n", goruntime.GOOS)
	fmt.Fprintf(&b, "architecture              %s\n", goruntime.GOARCH)
	fmt.Fprintf(&b, "claude_code_bin           %s\n", valueOrMissing(core.FindCommand("claude")))
	fmt.Fprintf(&b, "desktop_installed         %s\n", yesNo(cfg.DesktopAppPath != ""))

	fmt.Fprintln(&b, "\n[Claude Code]")
	printSettingsStatus(&b, "user settings", app.UserSettings)
	printSettingsStatus(&b, "user managed", app.UserManaged)
	printSettingsStatus(&b, "system managed", app.SystemManaged)

	fmt.Fprintln(&b, "\n[Services]")
	for name, loaded := range serviceStatus(app) {
		fmt.Fprintf(&b, "%-24s %s\n", name, loaded)
	}

	fmt.Fprintln(&b, "\n[Processes]")
	processLines, _ := collectRelevantProcesses(app, cfg.DesktopAppPath)
	if len(processLines) == 0 {
		fmt.Fprintln(&b, "<none>")
	} else {
		for _, line := range processLines {
			fmt.Fprintln(&b, line)
		}
	}

	fmt.Fprintln(&b, "\n[Sockets]")
	socketLines, _ := collectSockets(cfg)
	if len(socketLines) == 0 {
		fmt.Fprintln(&b, "<none>")
	} else {
		for _, line := range socketLines {
			fmt.Fprintln(&b, line)
		}
	}

	fmt.Fprintln(&b, "\n[Recent Logs]")
	for _, path := range []string{
		filepath.Join(app.LogDir, "bridge-service.err.log"),
		filepath.Join(app.LogDir, "watcher-service.err.log"),
		filepath.Join(app.LogDir, "claude.ai-web.log"),
	} {
		if fileExists(path) {
			fmt.Fprintf(&b, "-- %s --\n", filepath.Base(path))
			for _, line := range tailFile(path, 20) {
				fmt.Fprintln(&b, line)
			}
		}
	}

	if withProbe {
		fmt.Fprintln(&b, "\n[Bridge Probe]")
		status, probeErr := probeHTTP(upstream.BridgeURL, "https://claude.ai")
		if probeErr != nil {
			fmt.Fprintln(&b, probeErr.Error())
		}
		if status != "" {
			fmt.Fprintln(&b, status)
		}
	}

	return strings.TrimRight(b.String(), "\n"), nil
}

func RunBridgeService(app *core.App) error {
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	upstream, err := parseUpstream(cfg.UpstreamProxy, cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	if err != nil {
		return err
	}
	logLine(filepath.Join(app.LogDir, "bridge-service.err.log"),
		fmt.Sprintf("%s INFO bridge listening on %s:%d -> %s://%s:%d", time.Now().UTC().Format(time.RFC3339), upstream.BridgeHost, upstream.BridgePort, upstream.Scheme, upstream.Host, upstream.Port))
	ln, err := net.Listen("tcp", net.JoinHostPort(upstream.BridgeHost, strconv.Itoa(upstream.BridgePort)))
	if err != nil {
		return err
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			continue
		}
		go handleProxyConn(conn, upstream, filepath.Join(app.LogDir, "bridge-service.err.log"))
	}
}

func RunWatcherService(app *core.App) error {
	for {
		cfg, err := app.LoadConfig()
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		if cfg.DesktopAppPath == "" {
			time.Sleep(3 * time.Second)
			continue
		}
		proxyURL := fmt.Sprintf("http://%s:%d", cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
		proxyFlag := "--proxy-server=" + proxyURL
		bypassFlag := "--proxy-bypass-list="
		processes, err := listDesktopProcesses(cfg.DesktopAppPath)
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		if len(processes) == 0 {
			logLine(filepath.Join(app.LogDir, "watcher-service.err.log"), fmt.Sprintf("%s INFO launching Claude with proxy flags", time.Now().UTC().Format(time.RFC3339)))
			_ = launchClaude(cfg.DesktopAppPath, proxyURL)
			time.Sleep(5 * time.Second)
			continue
		}
		var proxied []processInfo
		var unproxied []processInfo
		for _, p := range processes {
			if strings.Contains(p.Command, proxyFlag) && strings.Contains(p.Command, bypassFlag) {
				proxied = append(proxied, p)
			} else {
				unproxied = append(unproxied, p)
			}
		}
		if len(proxied) > 1 {
			for _, p := range proxied[:len(proxied)-1] {
				_ = killPID(p.PID)
			}
			time.Sleep(2 * time.Second)
			continue
		}
		if len(unproxied) > 0 {
			logLine(filepath.Join(app.LogDir, "watcher-service.err.log"), fmt.Sprintf("%s INFO relaunching Claude with proxy flags", time.Now().UTC().Format(time.RFC3339)))
			for _, p := range unproxied {
				_ = killPID(p.PID)
			}
			time.Sleep(2 * time.Second)
			_ = launchClaude(cfg.DesktopAppPath, proxyURL)
		}
		time.Sleep(3 * time.Second)
	}
}

type processInfo struct {
	PID     int
	Command string
}

func mergeEnvJSON(path, proxyURL string) error {
	var payload map[string]any
	if fileExists(path) {
		if err := readJSONFile(path, &payload); err != nil {
			payload = map[string]any{}
		}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	env, _ := payload["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env[key] = proxyURL
	}
	env["NO_PROXY"] = ""
	env["no_proxy"] = ""
	payload["env"] = env
	mode := os.FileMode(0o600)
	if goruntime.GOOS == "windows" {
		mode = 0o644
	}
	return writeJSONFile(path, payload, mode)
}

func installCompatWrappers(app *core.App) error {
	if goruntime.GOOS == "windows" {
		dir := filepath.Join(app.Home, ".claude")
		if err := ensureDir(dir); err != nil {
			return err
		}
		files := map[string]string{
			filepath.Join(dir, "set-claude-proxy.cmd"):  "@echo off\r\n\"%USERPROFILE%\\AppData\\Local\\Programs\\claude-proxyctl\\claude-proxyctl.exe\" apply %*\r\n",
			filepath.Join(dir, "show-claude-proxy.cmd"): "@echo off\r\n\"%USERPROFILE%\\AppData\\Local\\Programs\\claude-proxyctl\\claude-proxyctl.exe\" verify %*\r\n",
		}
		for path, content := range files {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	dir := filepath.Join(app.Home, ".claude")
	if err := ensureDir(dir); err != nil {
		return err
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "set-claude-proxy.sh"):  "#!/bin/sh\nset -eu\nexec \"$HOME/.local/bin/claude-proxyctl\" apply \"$@\"\n",
		filepath.Join(dir, "show-claude-proxy.sh"): "#!/bin/sh\nset -eu\nexec \"$HOME/.local/bin/claude-proxyctl\" verify \"$@\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func installPlatformServices(app *core.App) error {
	if goruntime.GOOS == "windows" {
		return installWindowsTasks(app)
	}
	return installDarwinAgents(app)
}

func removePlatformServices(app *core.App) error {
	if goruntime.GOOS == "windows" {
		return removeWindowsTasks()
	}
	return removeDarwinAgents(app)
}

func installDarwinAgents(app *core.App) error {
	install := installSettings(app)
	agentsDir := filepath.Join(app.Home, "Library", "LaunchAgents")
	if err := ensureDir(agentsDir); err != nil {
		return err
	}
	bridgePath := filepath.Join(agentsDir, app.BridgeLabel+".plist")
	watcherPath := filepath.Join(agentsDir, app.WatcherLabel+".plist")
	for _, item := range []struct {
		path    string
		label   string
		command string
	}{
		{bridgePath, app.BridgeLabel, "bridge-service"},
		{watcherPath, app.WatcherLabel, "watcher-service"},
	} {
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, item.label, install.BinaryPath, item.command,
			filepath.Join(app.LogDir, item.command+".out.log"),
			filepath.Join(app.LogDir, item.command+".err.log"))
		if err := os.WriteFile(item.path, []byte(plist), 0o644); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), item.path).Run()
		if err := exec.Command("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), item.path).Run(); err != nil {
			return err
		}
		if err := exec.Command("launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/%s", os.Getuid(), item.label)).Run(); err != nil {
			return err
		}
	}
	return nil
}

func removeDarwinAgents(app *core.App) error {
	for _, path := range []string{
		filepath.Join(app.Home, "Library", "LaunchAgents", app.BridgeLabel+".plist"),
		filepath.Join(app.Home, "Library", "LaunchAgents", app.WatcherLabel+".plist"),
	} {
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), path).Run()
	}
	return nil
}

func installWindowsTasks(app *core.App) error {
	install := installSettings(app)
	for _, task := range []struct {
		name string
		cmd  string
	}{
		{"ClaudeProxyCtl Bridge", fmt.Sprintf(`"%s" bridge-service`, install.BinaryPath)},
		{"ClaudeProxyCtl Watcher", fmt.Sprintf(`"%s" watcher-service`, install.BinaryPath)},
	} {
		_ = exec.Command("schtasks", "/Delete", "/TN", task.name, "/F").Run()
		if err := exec.Command("schtasks", "/Create", "/F", "/SC", "ONLOGON", "/TN", task.name, "/TR", task.cmd).Run(); err != nil {
			return err
		}
		_ = exec.Command("schtasks", "/Run", "/TN", task.name).Run()
	}
	return nil
}

func removeWindowsTasks() error {
	for _, name := range []string{"ClaudeProxyCtl Bridge", "ClaudeProxyCtl Watcher"} {
		_ = exec.Command("schtasks", "/Delete", "/TN", name, "/F").Run()
	}
	return nil
}

func serviceStatus(app *core.App) map[string]string {
	if goruntime.GOOS == "windows" {
		out := map[string]string{}
		for _, name := range []string{"ClaudeProxyCtl Bridge", "ClaudeProxyCtl Watcher"} {
			cmd := exec.Command("schtasks", "/Query", "/TN", name)
			if err := cmd.Run(); err != nil {
				out[name] = "not registered"
			} else {
				out[name] = "registered"
			}
		}
		return out
	}
	out := map[string]string{}
	for _, pair := range []struct {
		label string
		name  string
	}{
		{app.BridgeLabel, "proxy-bridge"},
		{app.WatcherLabel, "proxy-watcher"},
	} {
		if err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), pair.label)).Run(); err != nil {
			out[pair.name] = "not loaded"
		} else {
			out[pair.name] = "loaded"
		}
	}
	return out
}

func collectRelevantProcesses(app *core.App, appPath string) ([]string, error) {
	if goruntime.GOOS == "windows" {
		processes, err := listDesktopProcesses(appPath)
		if err != nil {
			return nil, err
		}
		var lines []string
		for _, p := range processes {
			lines = append(lines, fmt.Sprintf("%d %s", p.PID, p.Command))
		}
		for _, pattern := range []string{"claude-proxyctl.exe bridge-service", "claude-proxyctl.exe watcher-service"} {
			out, _ := exec.Command("powershell", "-NoProfile", "-Command",
				fmt.Sprintf(`Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like "*%s*" } | Select-Object ProcessId,CommandLine | ConvertTo-Json -Compress`, escapePSLike(pattern))).Output()
			lines = append(lines, compactJSONLines(out)...)
		}
		return lines, nil
	}
	out, err := exec.Command("ps", "-Ao", "pid,ppid,etime,command").Output()
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "claude-proxyctl bridge-service") ||
			strings.Contains(line, "claude-proxyctl watcher-service") ||
			strings.Contains(line, "Claude.app/Contents/MacOS/Claude") {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func collectSockets(cfg core.Config) ([]string, error) {
	needleLocal := fmt.Sprintf("%s.%d", cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	up, _ := url.Parse(cfg.UpstreamProxy)
	needleRemote := ""
	if up != nil && up.Hostname() != "" && up.Port() != "" {
		needleRemote = fmt.Sprintf("%s.%s", up.Hostname(), up.Port())
	}
	cmd := exec.Command("netstat")
	if goruntime.GOOS != "windows" {
		cmd = exec.Command("netstat", "-anv", "-p", "tcp")
	} else {
		cmd = exec.Command("netstat", "-ano")
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, needleLocal) || (needleRemote != "" && strings.Contains(line, needleRemote)) {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func listDesktopProcesses(appPath string) ([]processInfo, error) {
	binary := desktopBinaryPath(appPath)
	if goruntime.GOOS == "windows" {
		script := fmt.Sprintf(`$items = Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq '%s' } | Select-Object @{Name='pid';Expression={$_.ProcessId}}, @{Name='command';Expression={$_.CommandLine}}; $items | ConvertTo-Json -Compress`, escapePSSingle(binary))
		out, err := exec.Command("powershell", "-NoProfile", "-Command", script).Output()
		if err != nil {
			return nil, nil
		}
		return parseProcessJSON(out)
	}
	out, err := exec.Command("ps", "-Ao", "pid=,command=").Output()
	if err != nil {
		return nil, err
	}
	var results []processInfo
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) < 2 {
			continue
		}
		command := strings.TrimSpace(parts[1])
		if command == binary || strings.HasPrefix(command, binary+" ") {
			pid, _ := strconv.Atoi(parts[0])
			results = append(results, processInfo{PID: pid, Command: command})
		}
	}
	return results, nil
}

func stopExistingClaude(appPath string) error {
	processes, err := listDesktopProcesses(appPath)
	if err != nil {
		return err
	}
	for _, p := range processes {
		if err := killPID(p.PID); err != nil {
			return err
		}
	}
	return nil
}

func desktopBinaryPath(appPath string) string {
	if goruntime.GOOS == "windows" {
		return appPath
	}
	return filepath.Join(appPath, "Contents", "MacOS", "Claude")
}

func launchClaude(appPath string, proxyURL string) error {
	var cmd *exec.Cmd
	if goruntime.GOOS == "windows" {
		args := []string{}
		if proxyURL != "" {
			args = append(args, "--proxy-server="+proxyURL, "--proxy-bypass-list=")
		}
		cmd = exec.Command(appPath, args...)
	} else {
		if proxyURL != "" {
			cmd = exec.Command("open", "-na", appPath, "--args", "--proxy-server="+proxyURL, "--proxy-bypass-list=")
		} else {
			cmd = exec.Command("open", "-na", appPath)
		}
	}
	return cmd.Start()
}

func installSettings(app *core.App) installInfo {
	if goruntime.GOOS == "windows" {
		root := filepath.Join(app.LocalAppData, "Programs", "claude-proxyctl")
		return installInfo{BinaryPath: filepath.Join(root, "claude-proxyctl.exe")}
	}
	return installInfo{BinaryPath: filepath.Join(app.Home, ".local", "bin", "claude-proxyctl")}
}

type installInfo struct {
	BinaryPath string
}

func printSettingsStatus(w io.Writer, label, path string) {
	fmt.Fprintf(w, "%-25s %s\n", label, existingOrMissing(path))
	var payload map[string]any
	_ = readJSONFile(path, &payload)
	value := "<missing>"
	if env, ok := payload["env"].(map[string]any); ok {
		if v, ok := env["HTTP_PROXY"].(string); ok && v != "" {
			value = redactURL(v)
		}
	}
	fmt.Fprintf(w, "%-25s %s\n", label+" HTTP_PROXY", value)
}

func parseUpstream(raw, bridgeHost string, bridgePort int) (upstreamInfo, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return upstreamInfo{}, err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "socks5" && scheme != "socks5h" {
		return upstreamInfo{}, errors.New("unsupported proxy scheme; supported: http, socks5, socks5h")
	}
	portText := u.Port()
	if u.Hostname() == "" || portText == "" {
		return upstreamInfo{}, errors.New("proxy URL must include hostname and port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return upstreamInfo{}, err
	}
	info := upstreamInfo{
		Scheme:     scheme,
		Host:       u.Hostname(),
		Port:       port,
		Username:   "",
		Password:   "",
		Raw:        raw,
		Redacted:   redactURL(raw),
		BridgeHost: bridgeHost,
		BridgePort: bridgePort,
		BridgeURL:  fmt.Sprintf("http://%s:%d", bridgeHost, bridgePort),
	}
	if u.User != nil {
		info.Username = u.User.Username()
		info.Password, _ = u.User.Password()
		token := info.Username + ":" + info.Password
		info.HTTPAuth = base64.StdEncoding.EncodeToString([]byte(token))
	}
	return info, nil
}

func handleProxyConn(client net.Conn, upstream upstreamInfo, logPath string) {
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(60 * time.Second)); err != nil {
		return
	}
	reader := bufio.NewReader(client)
	request, err := readHeaders(reader)
	if err != nil || len(request) == 0 {
		return
	}
	firstLine := strings.SplitN(string(bytes.SplitN(request, []byte("\r\n"), 2)[0]), "\r\n", 2)[0]
	method := strings.ToUpper(strings.Fields(firstLine)[0])
	var upstreamConn net.Conn
	if upstream.Scheme == "http" {
		upstreamConn, err = net.DialTimeout("tcp", net.JoinHostPort(upstream.Host, strconv.Itoa(upstream.Port)), 30*time.Second)
		if err != nil {
			logLine(logPath, err.Error())
			return
		}
		defer upstreamConn.Close()
		if err := upstreamConn.SetDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return
		}
		payload := injectHTTPProxyAuth(request, upstream.HTTPAuth)
		if _, err := upstreamConn.Write(payload); err != nil {
			return
		}
		if method == "CONNECT" {
			resp, err := readHeaders(bufio.NewReader(upstreamConn))
			if err != nil || len(resp) == 0 {
				logLine(logPath, "upstream closed CONNECT response")
				return
			}
			if _, err := client.Write(resp); err != nil {
				return
			}
			if !bytes.HasPrefix(resp, []byte("HTTP/1.1 200")) && !bytes.HasPrefix(resp, []byte("HTTP/1.0 200")) {
				return
			}
		}
		relay(client, upstreamConn)
		return
	}

	if method == "CONNECT" {
		host, port, err := parseConnectTarget(firstLine)
		if err != nil {
			return
		}
		upstreamConn, err = dialSocks5(upstream, host, port)
		if err != nil {
			logLine(logPath, err.Error())
			return
		}
		defer upstreamConn.Close()
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		relay(client, upstreamConn)
		return
	}

	host, port, payload, err := normalizePlainHTTPRequest(request)
	if err != nil {
		return
	}
	upstreamConn, err = dialSocks5(upstream, host, port)
	if err != nil {
		logLine(logPath, err.Error())
		return
	}
	defer upstreamConn.Close()
	if _, err := upstreamConn.Write(payload); err != nil {
		return
	}
	relay(client, upstreamConn)
}

func readHeaders(reader *bufio.Reader) ([]byte, error) {
	var buf bytes.Buffer
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			buf.Write(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf.Bytes(), nil
			}
			return nil, err
		}
		if bytes.Contains(buf.Bytes(), []byte("\r\n\r\n")) {
			return buf.Bytes(), nil
		}
		if buf.Len() > 1024*1024 {
			return nil, errors.New("request headers too large")
		}
	}
}

func injectHTTPProxyAuth(request []byte, auth string) []byte {
	if auth == "" || bytes.Contains(bytes.ToLower(request), []byte("\r\nproxy-authorization:")) {
		return request
	}
	head, tail, found := bytes.Cut(request, []byte("\r\n\r\n"))
	if !found {
		return request
	}
	return append(append(head, []byte("\r\nProxy-Authorization: Basic "+auth+"\r\n\r\n")...), tail...)
}

func parseConnectTarget(firstLine string) (string, int, error) {
	parts := strings.Fields(firstLine)
	if len(parts) < 2 {
		return "", 0, errors.New("invalid CONNECT line")
	}
	host, portText, ok := strings.Cut(parts[1], ":")
	if !ok {
		return "", 0, errors.New("invalid CONNECT target")
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return "", 0, err
	}
	return host, port, nil
}

func normalizePlainHTTPRequest(request []byte) (string, int, []byte, error) {
	head, body, found := bytes.Cut(request, []byte("\r\n\r\n"))
	if !found {
		return "", 0, nil, errors.New("malformed http request")
	}
	lines := bytes.Split(head, []byte("\r\n"))
	if len(lines) == 0 {
		return "", 0, nil, errors.New("empty request")
	}
	parts := strings.Fields(string(lines[0]))
	if len(parts) < 3 {
		return "", 0, nil, errors.New("invalid request line")
	}
	method, target, version := parts[0], parts[1], parts[2]
	headers := [][]byte{}
	for _, line := range lines[1:] {
		lower := strings.ToLower(string(line))
		if strings.HasPrefix(lower, "proxy-authorization:") || strings.HasPrefix(lower, "proxy-connection:") {
			continue
		}
		headers = append(headers, line)
	}
	parsed, err := url.Parse(target)
	if err == nil && parsed.Scheme != "" && parsed.Hostname() != "" {
		port := parsed.Port()
		if port == "" {
			if parsed.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		path := parsed.RequestURI()
		lines[0] = []byte(method + " " + path + " " + version)
		payload := bytes.Join(append([][]byte{lines[0]}, headers...), []byte("\r\n"))
		return parsed.Hostname(), mustAtoi(port), append(payload, append([]byte("\r\n\r\n"), body...)...), nil
	}
	hostHeader := ""
	for _, line := range headers {
		if strings.HasPrefix(strings.ToLower(string(line)), "host:") {
			hostHeader = strings.TrimSpace(strings.SplitN(string(line), ":", 2)[1])
			break
		}
	}
	if hostHeader == "" {
		return "", 0, nil, errors.New("missing Host header")
	}
	host := hostHeader
	port := 80
	if strings.Contains(hostHeader, ":") {
		var portText string
		host, portText, _ = strings.Cut(hostHeader, ":")
		port = mustAtoi(portText)
	}
	payload := bytes.Join(append([][]byte{lines[0]}, headers...), []byte("\r\n"))
	return host, port, append(payload, append([]byte("\r\n\r\n"), body...)...), nil
}

func dialSocks5(up upstreamInfo, host string, port int) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(up.Host, strconv.Itoa(up.Port)), 30*time.Second)
	if err != nil {
		return nil, err
	}
	methods := []byte{0x00}
	if up.Username != "" {
		methods = append(methods, 0x02)
	}
	if _, err := conn.Write(append([]byte{0x05, byte(len(methods))}, methods...)); err != nil {
		conn.Close()
		return nil, err
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		conn.Close()
		return nil, err
	}
	if reply[0] != 0x05 {
		conn.Close()
		return nil, errors.New("invalid socks5 greeting")
	}
	if reply[1] == 0x02 {
		user := []byte(up.Username)
		pass := []byte(up.Password)
		payload := append([]byte{0x01, byte(len(user))}, user...)
		payload = append(payload, byte(len(pass)))
		payload = append(payload, pass...)
		if _, err := conn.Write(payload); err != nil {
			conn.Close()
			return nil, err
		}
		if _, err := io.ReadFull(conn, reply); err != nil {
			conn.Close()
			return nil, err
		}
		if reply[1] != 0x00 {
			conn.Close()
			return nil, errors.New("socks5 authentication failed")
		}
	} else if reply[1] != 0x00 {
		conn.Close()
		return nil, errors.New("upstream socks5 proxy rejected auth methods")
	}
	dest := encodeSocksTarget(host, port)
	request := append([]byte{0x05, 0x01, 0x00}, dest...)
	if _, err := conn.Write(request); err != nil {
		conn.Close()
		return nil, err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		conn.Close()
		return nil, err
	}
	if head[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("socks5 CONNECT failed with code %d", head[1])
	}
	switch head[3] {
	case 0x01:
		_, err = io.CopyN(io.Discard, conn, 4+2)
	case 0x03:
		var ln [1]byte
		if _, err = io.ReadFull(conn, ln[:]); err == nil {
			_, err = io.CopyN(io.Discard, conn, int64(ln[0])+2)
		}
	case 0x04:
		_, err = io.CopyN(io.Discard, conn, 16+2)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func encodeSocksTarget(host string, port int) []byte {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return append([]byte{0x01}, append(v4, byte(port>>8), byte(port))...)
		}
		return append([]byte{0x04}, append(ip.To16(), byte(port>>8), byte(port))...)
	}
	name := []byte(host)
	return append([]byte{0x03, byte(len(name))}, append(name, byte(port>>8), byte(port))...)
}

func relay(aConn, bConn net.Conn) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = io.Copy(aConn, bConn)
		cancel()
	}()
	go func() {
		_, _ = io.Copy(bConn, aConn)
		cancel()
	}()
	<-ctx.Done()
}

func probeHTTP(proxyURL, target string) (string, error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return "", err
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxy),
		},
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	return fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}

func writeJSONFile(path string, payload any, mode os.FileMode) error {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, mode); err != nil {
		return err
	}
	if goruntime.GOOS != "windows" && mode != 0 {
		_ = os.Chmod(path, mode)
	}
	return nil
}

func readJSONFile(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func clearEnvKeys(path string) error {
	if !fileExists(path) {
		return nil
	}
	var payload map[string]any
	if err := readJSONFile(path, &payload); err != nil {
		return err
	}
	env, _ := payload["env"].(map[string]any)
	if env == nil {
		return nil
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy", "NO_PROXY", "no_proxy"} {
		delete(env, key)
	}
	payload["env"] = env
	mode := os.FileMode(0o600)
	if goruntime.GOOS == "windows" {
		mode = 0o644
	}
	return writeJSONFile(path, payload, mode)
}

func tailFile(path string, lines int) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) <= lines {
		return all
	}
	return all[len(all)-lines:]
}

func logLine(path, message string) {
	_ = ensureDir(filepath.Dir(path))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(message + "\n")
}

func ensureDir(path string) error {
	if path == "" {
		return nil
	}
	return os.MkdirAll(path, 0o755)
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func valueOrMissing(value string) string {
	if value == "" {
		return "<missing>"
	}
	return value
}

func existingOrMissing(path string) string {
	if fileExists(path) {
		return path
	}
	return "missing"
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.User == nil {
		return fmt.Sprintf("%s://%s", u.Scheme, u.Host)
	}
	username := u.User.Username()
	return fmt.Sprintf("%s://%s:***@%s", u.Scheme, username, u.Host)
}

func mustAtoi(v string) int {
	n, _ := strconv.Atoi(v)
	return n
}

func parseProcessJSON(data []byte) ([]processInfo, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var one processInfo
	if err := json.Unmarshal(data, &one); err == nil && one.PID != 0 {
		return []processInfo{one}, nil
	}
	var many []processInfo
	if err := json.Unmarshal(data, &many); err != nil {
		return nil, err
	}
	return many, nil
}

func compactJSONLines(data []byte) []string {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var lines []string
	var one map[string]any
	if err := json.Unmarshal(data, &one); err == nil && len(one) > 0 {
		b, _ := json.Marshal(one)
		return []string{string(b)}
	}
	var many []map[string]any
	if err := json.Unmarshal(data, &many); err == nil {
		for _, item := range many {
			b, _ := json.Marshal(item)
			lines = append(lines, string(b))
		}
	}
	return lines
}

func escapePSSingle(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}

func escapePSLike(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "`", "``"), "'", "''")
}

func killPID(pid int) error {
	if goruntime.GOOS == "windows" {
		return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F").Run()
	}
	return exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
}
