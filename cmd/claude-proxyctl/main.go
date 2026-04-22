package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = 46321
)

type App struct {
	home          string
	localAppData  string
	configPath    string
	userSettings  string
	userManaged   string
	systemManaged string
	logDir        string
	bridgeLabel   string
	watcherLabel  string
}

type Config struct {
	ManagedBy         string `json:"managed_by,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
	UpstreamProxy     string `json:"upstream_proxy"`
	UpstreamScheme    string `json:"upstream_scheme,omitempty"`
	DesktopBridgeHost string `json:"desktop_bridge_host"`
	DesktopBridgePort int    `json:"desktop_bridge_port"`
	DesktopAppPath    string `json:"desktop_app_path,omitempty"`
}

type DetectInfo struct {
	Platform              string            `json:"platform"`
	Architecture          string            `json:"architecture"`
	ClaudeCodeBin         string            `json:"claude_code_bin,omitempty"`
	DesktopAppPath        string            `json:"desktop_app_path,omitempty"`
	ProxyCandidates       map[string]any    `json:"proxy_candidates"`
	SelectedProxy         string            `json:"selected_proxy,omitempty"`
	SystemManagedWritable bool              `json:"system_managed_writable"`
	InstallPaths          map[string]string `json:"install_paths"`
}

type processInfo struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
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
	URL        *url.URL
	BridgeURL  string
	BridgeHost string
	BridgePort int
}

type shellInstallSettings struct {
	InstallRoot string
	BinaryPath  string
}

func main() {
	app, err := newApp()
	if err != nil {
		fatal(err)
	}

	if len(os.Args) < 2 {
		fatal(errors.New("usage: claude-proxyctl <detect|apply|status|verify|stop|bridge-service|watcher-service>"))
	}

	cmd := os.Args[1]
	switch cmd {
	case "detect":
		fatal(app.runDetect())
	case "apply":
		fatal(app.runApply(os.Args[2:]))
	case "status":
		fatal(app.runStatus(false))
	case "verify":
		fatal(app.runStatus(true))
	case "stop":
		fatal(app.runStop(os.Args[2:]))
	case "bridge-service":
		fatal(app.runBridgeService())
	case "watcher-service":
		fatal(app.runWatcherService())
	default:
		fatal(fmt.Errorf("unknown command: %s", cmd))
	}
}

func newApp() (*App, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		localAppData = filepath.Join(home, ".local", "share")
	}

	var systemManaged string
	var logDir string
	if runtime.GOOS == "windows" {
		programData := os.Getenv("ProgramData")
		if programData == "" {
			programData = filepath.Join(home, "AppData", "Local")
		}
		systemManaged = filepath.Join(programData, "ClaudeCode", "managed-settings.json")
		logDir = filepath.Join(localAppData, "claude-proxyctl", "logs")
	} else {
		systemManaged = filepath.Join(string(filepath.Separator), "Library", "Application Support", "ClaudeCode", "managed-settings.json")
		logDir = filepath.Join(home, "Library", "Logs", "Claude")
	}

	return &App{
		home:          home,
		localAppData:  localAppData,
		configPath:    filepath.Join(home, ".claude", "proxy-config.json"),
		userSettings:  filepath.Join(home, ".claude", "settings.json"),
		userManaged:   filepath.Join(home, ".claude", "managed-settings.json"),
		systemManaged: systemManaged,
		logDir:        logDir,
		bridgeLabel:   "com.anthropic.claudefordesktop.proxy-bridge",
		watcherLabel:  "com.anthropic.claudefordesktop.proxy-watcher",
	}, nil
}

func (a *App) installSettings() shellInstallSettings {
	if runtime.GOOS == "windows" {
		root := filepath.Join(a.localAppData, "Programs", "claude-proxyctl")
		return shellInstallSettings{
			InstallRoot: root,
			BinaryPath:  filepath.Join(root, "claude-proxyctl.exe"),
		}
	}
	root := filepath.Join(a.home, ".local", "bin")
	return shellInstallSettings{
		InstallRoot: filepath.Join(a.home, ".local", "share", "claude-proxyctl"),
		BinaryPath:  filepath.Join(root, "claude-proxyctl"),
	}
}

func (a *App) runDetect() error {
	selected, _ := a.detectUpstreamProxy("")
	appPath := a.detectDesktopApp("")
	info := DetectInfo{
		Platform:              runtime.GOOS,
		Architecture:          runtime.GOARCH,
		ClaudeCodeBin:         findCommand("claude"),
		DesktopAppPath:        appPath,
		SelectedProxy:         selected,
		SystemManagedWritable: dirWritable(filepath.Dir(a.systemManaged)),
		InstallPaths: map[string]string{
			"config": a.configPath,
			"log_dir": a.logDir,
		},
		ProxyCandidates: map[string]any{
			"env_vars":        a.detectProxyEnvVars(),
			"proxy_env_file":  a.parseProxyEnvFile(),
			"proxy_config_json": readConfigProxy(a.configPath),
			"system_proxy":    a.detectProxyFromSystem(),
		},
	}
	if binary := a.installSettings().BinaryPath; binary != "" {
		info.InstallPaths["binary"] = binary
	}
	return printJSON(info)
}

func (a *App) runApply(args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	var proxy string
	var bridgeHost string
	var bridgePort int
	var desktopApp string
	var noRestart bool
	fs.StringVar(&proxy, "proxy", "", "upstream proxy URL")
	fs.StringVar(&bridgeHost, "bridge-host", defaultHost, "local bridge host")
	fs.IntVar(&bridgePort, "bridge-port", defaultPort, "local bridge port")
	fs.StringVar(&desktopApp, "desktop-app", "", "override Claude Desktop app path")
	fs.BoolVar(&noRestart, "no-restart", false, "skip restarting Claude Desktop")
	if err := fs.Parse(args); err != nil {
		return err
	}

	resolvedProxy, err := a.detectUpstreamProxy(proxy)
	if err != nil {
		return err
	}
	upstream, err := parseUpstream(resolvedProxy, bridgeHost, bridgePort)
	if err != nil {
		return err
	}

	cfg := Config{
		ManagedBy:         "claude-proxyctl-go",
		UpdatedAt:         time.Now().UTC().Format(time.RFC3339),
		UpstreamProxy:     upstream.Raw,
		UpstreamScheme:    upstream.Scheme,
		DesktopBridgeHost: bridgeHost,
		DesktopBridgePort: bridgePort,
		DesktopAppPath:    a.detectDesktopApp(desktopApp),
	}

	if err := ensureDir(filepath.Dir(a.configPath)); err != nil {
		return err
	}
	if err := ensureDir(a.logDir); err != nil {
		return err
	}

	if err := writeJSONFile(a.configPath, cfg, 0o600); err != nil {
		return err
	}

	if err := a.mergeEnvJSON(a.userSettings, upstream.BridgeURL); err != nil {
		return err
	}
	if err := a.mergeEnvJSON(a.userManaged, upstream.BridgeURL); err != nil {
		return err
	}
	if dirWritable(filepath.Dir(a.systemManaged)) {
		if err := a.mergeEnvJSON(a.systemManaged, upstream.BridgeURL); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(os.Stderr, "warning: cannot write %s without elevated privileges\n", a.systemManaged)
	}

	if err := a.installCompatWrappers(); err != nil {
		return err
	}
	if err := a.installPlatformServices(); err != nil {
		return err
	}

	if !noRestart && cfg.DesktopAppPath != "" {
		if err := a.stopExistingClaude(cfg.DesktopAppPath); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		if err := a.launchClaude(cfg.DesktopAppPath, upstream.BridgeURL); err != nil {
			return err
		}
	}

	fmt.Printf("applied Claude proxy via local bridge %s\n", upstream.BridgeURL)
	fmt.Printf("upstream proxy: %s\n", upstream.Redacted)
	return nil
}

func (a *App) runStatus(withProbe bool) error {
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	upstream, err := parseUpstream(cfg.UpstreamProxy, cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	if err != nil {
		return err
	}
	fmt.Println("[Config]")
	fmt.Printf("proxy-config.json          %s\n", a.configPath)
	fmt.Printf("managed_by                %s\n", cfg.ManagedBy)
	fmt.Printf("upstream_proxy            %s\n", upstream.Redacted)
	fmt.Printf("effective_local_proxy     %s\n", upstream.BridgeURL)
	fmt.Printf("desktop_app_path          %s\n", valueOrMissing(cfg.DesktopAppPath))

	fmt.Println("\n[Environment]")
	fmt.Printf("platform                  %s\n", runtime.GOOS)
	fmt.Printf("architecture              %s\n", runtime.GOARCH)
	fmt.Printf("claude_code_bin           %s\n", valueOrMissing(findCommand("claude")))
	fmt.Printf("desktop_installed         %s\n", yesNo(cfg.DesktopAppPath != ""))

	fmt.Println("\n[Claude Code]")
	a.printSettingsStatus("user settings", a.userSettings)
	a.printSettingsStatus("user managed", a.userManaged)
	a.printSettingsStatus("system managed", a.systemManaged)

	fmt.Println("\n[Services]")
	for name, loaded := range a.serviceStatus() {
		fmt.Printf("%-24s %s\n", name, loaded)
	}

	fmt.Println("\n[Processes]")
	processLines, _ := a.collectRelevantProcesses(cfg.DesktopAppPath)
	if len(processLines) == 0 {
		fmt.Println("<none>")
	} else {
		for _, line := range processLines {
			fmt.Println(line)
		}
	}

	fmt.Println("\n[Sockets]")
	socketLines, _ := a.collectSockets(cfg)
	if len(socketLines) == 0 {
		fmt.Println("<none>")
	} else {
		for _, line := range socketLines {
			fmt.Println(line)
		}
	}

	fmt.Println("\n[Recent Logs]")
	for _, path := range []string{
		filepath.Join(a.logDir, "bridge-service.err.log"),
		filepath.Join(a.logDir, "watcher-service.err.log"),
		filepath.Join(a.logDir, "claude.ai-web.log"),
	} {
		if fileExists(path) {
			fmt.Printf("-- %s --\n", filepath.Base(path))
			for _, line := range tailFile(path, 20) {
				fmt.Println(line)
			}
		}
	}

	if withProbe {
		fmt.Println("\n[Bridge Probe]")
		status, probeErr := probeHTTP(upstream.BridgeURL, "https://claude.ai")
		if probeErr != nil {
			fmt.Println(probeErr.Error())
		}
		if status != "" {
			fmt.Println(status)
		}
	}
	return nil
}

func (a *App) runStop(args []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	var noRestart bool
	fs.BoolVar(&noRestart, "no-restart", false, "skip restarting Claude Desktop")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _ := a.loadConfig()
	_ = a.removePlatformServices()
	for _, path := range []string{a.userSettings, a.userManaged} {
		if err := clearEnvKeys(path); err != nil {
			return err
		}
	}
	if dirWritable(filepath.Dir(a.systemManaged)) {
		_ = clearEnvKeys(a.systemManaged)
	}
	if !noRestart && cfg.DesktopAppPath != "" {
		if err := a.stopExistingClaude(cfg.DesktopAppPath); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		if err := a.launchClaude(cfg.DesktopAppPath, ""); err != nil {
			return err
		}
	}
	fmt.Println("disabled Claude proxy services and cleared user-level proxy env")
	return nil
}

func (a *App) runBridgeService() error {
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	upstream, err := parseUpstream(cfg.UpstreamProxy, cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	if err != nil {
		return err
	}
	logLine(filepath.Join(a.logDir, "bridge-service.err.log"),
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
		go handleProxyConn(conn, upstream, filepath.Join(a.logDir, "bridge-service.err.log"))
	}
}

func (a *App) runWatcherService() error {
	for {
		cfg, err := a.loadConfig()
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
		processes, err := a.listDesktopProcesses(cfg.DesktopAppPath)
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		if len(processes) == 0 {
			logLine(filepath.Join(a.logDir, "watcher-service.err.log"), fmt.Sprintf("%s INFO launching Claude with proxy flags", time.Now().UTC().Format(time.RFC3339)))
			_ = a.launchClaude(cfg.DesktopAppPath, proxyURL)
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
			logLine(filepath.Join(a.logDir, "watcher-service.err.log"), fmt.Sprintf("%s INFO relaunching Claude with proxy flags", time.Now().UTC().Format(time.RFC3339)))
			for _, p := range unproxied {
				_ = killPID(p.PID)
			}
			time.Sleep(2 * time.Second)
			_ = a.launchClaude(cfg.DesktopAppPath, proxyURL)
		}
		time.Sleep(3 * time.Second)
	}
}

func (a *App) loadConfig() (Config, error) {
	var cfg Config
	if err := readJSONFile(a.configPath, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (a *App) detectDesktopApp(override string) string {
	if override != "" && fileExists(override) {
		return override
	}
	if cfg := readConfigProxyPath(a.configPath, "desktop_app_path"); cfg != "" && fileExists(cfg) {
		return cfg
	}
	var candidates []string
	if runtime.GOOS == "windows" {
		local := os.Getenv("LOCALAPPDATA")
		programFiles := os.Getenv("ProgramFiles")
		programFilesX86 := os.Getenv("ProgramFiles(x86)")
		candidates = []string{
			filepath.Join(local, "Programs", "Claude", "Claude.exe"),
			filepath.Join(local, "AnthropicClaude", "Claude.exe"),
			filepath.Join(programFiles, "Claude", "Claude.exe"),
			filepath.Join(programFilesX86, "Claude", "Claude.exe"),
		}
	} else {
		candidates = []string{
			filepath.Join(string(filepath.Separator), "Applications", "Claude.app"),
			filepath.Join(a.home, "Applications", "Claude.app"),
		}
	}
	for _, candidate := range candidates {
		if fileExists(candidate) {
			return candidate
		}
	}
	return ""
}

func desktopBinaryPath(appPath string) string {
	if runtime.GOOS == "windows" {
		return appPath
	}
	return filepath.Join(appPath, "Contents", "MacOS", "Claude")
}

func (a *App) detectUpstreamProxy(cli string) (string, error) {
	if cli != "" {
		return cli, nil
	}
	for _, key := range []string{"CLAUDE_PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := os.Getenv(key); value != "" {
			return value, nil
		}
	}
	if value := a.parseProxyEnvFile(); value != "" {
		return value, nil
	}
	if value := readConfigProxy(a.configPath); value != "" {
		return value, nil
	}
	if value := a.detectProxyFromSystem(); value != "" {
		return value, nil
	}
	return "", errors.New("could not detect upstream proxy; pass one explicitly with --proxy")
}

func (a *App) detectProxyEnvVars() map[string]string {
	out := map[string]string{}
	for _, key := range []string{"CLAUDE_PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := os.Getenv(key); value != "" {
			out[key] = value
		}
	}
	return out
}

func (a *App) parseProxyEnvFile() string {
	var path string
	if runtime.GOOS == "windows" {
		path = filepath.Join(a.home, ".config", "claude", "proxy.env")
	} else {
		path = filepath.Join(a.home, ".config", "claude", "proxy.env")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	match := regexp.MustCompile(`(?m)^\s*CLAUDE_PROXY_URL\s*=\s*['"]?([^'"\r\n]+)`).FindSubmatch(data)
	if len(match) > 1 {
		return string(match[1])
	}
	return ""
}

func (a *App) detectProxyFromSystem() string {
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command", "(Get-ItemProperty -Path 'HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings').ProxyServer").Output()
		if err != nil {
			return ""
		}
		value := strings.TrimSpace(string(out))
		if value == "" {
			return ""
		}
		if strings.Contains(value, "=") {
			parts := strings.Split(value, ";")
			for _, part := range parts {
				if strings.HasPrefix(strings.ToLower(part), "http=") {
					return "http://" + strings.TrimPrefix(part, "http=")
				}
			}
		}
		return "http://" + value
	}
	out, err := exec.Command("scutil", "--proxy").Output()
	if err != nil {
		return ""
	}
	text := string(out)
	host := findProxyField(text, "HTTPProxy")
	port := findProxyField(text, "HTTPPort")
	if host != "" && port != "" {
		return "http://" + host + ":" + port
	}
	host = findProxyField(text, "HTTPSProxy")
	port = findProxyField(text, "HTTPSPort")
	if host != "" && port != "" {
		return "http://" + host + ":" + port
	}
	return ""
}

func (a *App) mergeEnvJSON(path, proxyURL string) error {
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
	if runtime.GOOS == "windows" {
		mode = 0o644
	}
	return writeJSONFile(path, payload, mode)
}

func (a *App) installCompatWrappers() error {
	if runtime.GOOS == "windows" {
		dir := filepath.Join(a.home, ".claude")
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
	dir := filepath.Join(a.home, ".claude")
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

func (a *App) installPlatformServices() error {
	if runtime.GOOS == "windows" {
		return a.installWindowsTasks()
	}
	return a.installDarwinAgents()
}

func (a *App) removePlatformServices() error {
	if runtime.GOOS == "windows" {
		return a.removeWindowsTasks()
	}
	return a.removeDarwinAgents()
}

func (a *App) installDarwinAgents() error {
	install := a.installSettings()
	agentsDir := filepath.Join(a.home, "Library", "LaunchAgents")
	if err := ensureDir(agentsDir); err != nil {
		return err
	}
	bridgePath := filepath.Join(agentsDir, a.bridgeLabel+".plist")
	watcherPath := filepath.Join(agentsDir, a.watcherLabel+".plist")
	for _, item := range []struct {
		path    string
		label   string
		command string
	}{
		{bridgePath, a.bridgeLabel, "bridge-service"},
		{watcherPath, a.watcherLabel, "watcher-service"},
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
			filepath.Join(a.logDir, item.command+".out.log"),
			filepath.Join(a.logDir, item.command+".err.log"))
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

func (a *App) removeDarwinAgents() error {
	for _, path := range []string{
		filepath.Join(a.home, "Library", "LaunchAgents", a.bridgeLabel+".plist"),
		filepath.Join(a.home, "Library", "LaunchAgents", a.watcherLabel+".plist"),
	} {
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), path).Run()
	}
	return nil
}

func (a *App) installWindowsTasks() error {
	install := a.installSettings()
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

func (a *App) removeWindowsTasks() error {
	for _, name := range []string{"ClaudeProxyCtl Bridge", "ClaudeProxyCtl Watcher"} {
		_ = exec.Command("schtasks", "/Delete", "/TN", name, "/F").Run()
	}
	return nil
}

func (a *App) serviceStatus() map[string]string {
	if runtime.GOOS == "windows" {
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
		{a.bridgeLabel, "proxy-bridge"},
		{a.watcherLabel, "proxy-watcher"},
	} {
		if err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), pair.label)).Run(); err != nil {
			out[pair.name] = "not loaded"
		} else {
			out[pair.name] = "loaded"
		}
	}
	return out
}

func (a *App) collectRelevantProcesses(appPath string) ([]string, error) {
	if runtime.GOOS == "windows" {
		processes, err := a.listDesktopProcesses(appPath)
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

func (a *App) collectSockets(cfg Config) ([]string, error) {
	needleLocal := fmt.Sprintf("%s.%d", cfg.DesktopBridgeHost, cfg.DesktopBridgePort)
	up, _ := url.Parse(cfg.UpstreamProxy)
	needleRemote := ""
	if up != nil && up.Hostname() != "" && up.Port() != "" {
		needleRemote = fmt.Sprintf("%s.%s", up.Hostname(), up.Port())
	}
	cmd := exec.Command("netstat")
	if runtime.GOOS != "windows" {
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

func (a *App) listDesktopProcesses(appPath string) ([]processInfo, error) {
	binary := desktopBinaryPath(appPath)
	if runtime.GOOS == "windows" {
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

func (a *App) stopExistingClaude(appPath string) error {
	processes, err := a.listDesktopProcesses(appPath)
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

func (a *App) launchClaude(appPath string, proxyURL string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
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

func (a *App) printSettingsStatus(label, path string) {
	fmt.Printf("%-25s %s\n", label, existingOrMissing(path))
	var payload map[string]any
	_ = readJSONFile(path, &payload)
	value := "<missing>"
	if env, ok := payload["env"].(map[string]any); ok {
		if v, ok := env["HTTP_PROXY"].(string); ok && v != "" {
			value = redactURL(v)
		}
	}
	fmt.Printf("%-25s %s\n", label+" HTTP_PROXY", value)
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
		URL:        u,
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

func printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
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
	if runtime.GOOS != "windows" && mode != 0 {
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
	if runtime.GOOS == "windows" {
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

func dirWritable(path string) bool {
	if path == "" {
		return false
	}
	test := filepath.Join(path, ".claude-proxyctl-write-test")
	if err := os.WriteFile(test, []byte("ok"), 0o644); err != nil {
		return false
	}
	_ = os.Remove(test)
	return true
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

func findCommand(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func readConfigProxy(path string) string {
	return readConfigProxyPath(path, "upstream_proxy")
}

func readConfigProxyPath(path, field string) string {
	var payload map[string]any
	if err := readJSONFile(path, &payload); err != nil {
		return ""
	}
	if value, ok := payload[field].(string); ok {
		return value
	}
	return ""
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

func findProxyField(text, key string) string {
	re := regexp.MustCompile(regexp.QuoteMeta(key) + `\s*:\s*([^\s]+)`)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		return m[1]
	}
	return ""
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
	if runtime.GOOS == "windows" {
		return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F").Run()
	}
	return exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
}

func fatal(err error) {
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, err.Error())
	os.Exit(1)
}
