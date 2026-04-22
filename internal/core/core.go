package core

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type App struct {
	Home          string
	LocalAppData  string
	ConfigPath    string
	UserSettings  string
	UserManaged   string
	SystemManaged string
	LogDir        string
	BridgeLabel   string
	WatcherLabel  string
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

type shellInstallSettings struct {
	InstallRoot string
	BinaryPath  string
}

func NewApp() (*App, error) {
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
		Home:          home,
		LocalAppData:  localAppData,
		ConfigPath:    filepath.Join(home, ".claude", "proxy-config.json"),
		UserSettings:  filepath.Join(home, ".claude", "settings.json"),
		UserManaged:   filepath.Join(home, ".claude", "managed-settings.json"),
		SystemManaged: systemManaged,
		LogDir:        logDir,
		BridgeLabel:   "com.anthropic.claudefordesktop.proxy-bridge",
		WatcherLabel:  "com.anthropic.claudefordesktop.proxy-watcher",
	}, nil
}

func (a *App) LoadConfig() (Config, error) {
	var cfg Config
	if err := ReadJSONFile(a.ConfigPath, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (a *App) BuildDetectInfo() (DetectInfo, error) {
	selected, _ := a.DetectUpstreamProxy("")
	info := DetectInfo{
		Platform:              runtime.GOOS,
		Architecture:          runtime.GOARCH,
		ClaudeCodeBin:         FindCommand("claude"),
		DesktopAppPath:        a.DetectDesktopApp(""),
		SelectedProxy:         selected,
		SystemManagedWritable: DirWritable(filepath.Dir(a.SystemManaged)),
		InstallPaths: map[string]string{
			"binary": a.installSettings().BinaryPath,
			"config": a.ConfigPath,
			"log_dir": a.LogDir,
		},
		ProxyCandidates: map[string]any{
			"env_vars":          a.DetectProxyEnvVars(),
			"proxy_env_file":    a.ParseProxyEnvFile(),
			"proxy_config_json": ReadConfigProxy(a.ConfigPath),
			"system_proxy":      a.DetectProxyFromSystem(),
		},
	}
	return info, nil
}

func (a *App) DetectDesktopApp(override string) string {
	if override != "" && FileExists(override) {
		return override
	}
	if cfg := ReadConfigProxyPath(a.ConfigPath, "desktop_app_path"); cfg != "" && FileExists(cfg) {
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
			filepath.Join(a.Home, "Applications", "Claude.app"),
		}
	}
	for _, candidate := range candidates {
		if FileExists(candidate) {
			return candidate
		}
	}
	return ""
}

func (a *App) DetectUpstreamProxy(cli string) (string, error) {
	if cli != "" {
		return cli, nil
	}
	for _, key := range []string{"CLAUDE_PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := os.Getenv(key); value != "" {
			return value, nil
		}
	}
	if value := a.ParseProxyEnvFile(); value != "" {
		return value, nil
	}
	if value := ReadConfigProxy(a.ConfigPath); value != "" {
		return value, nil
	}
	return "", errors.New("no explicit upstream proxy configured; pass --proxy or write ~/.claude/proxy-config.json")
}

func (a *App) DetectProxyEnvVars() map[string]string {
	out := map[string]string{}
	for _, key := range []string{"CLAUDE_PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := os.Getenv(key); value != "" {
			out[key] = value
		}
	}
	return out
}

func (a *App) ParseProxyEnvFile() string {
	path := filepath.Join(a.Home, ".config", "claude", "proxy.env")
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

func (a *App) DetectProxyFromSystem() string {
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

func (a *App) installSettings() shellInstallSettings {
	if runtime.GOOS == "windows" {
		root := filepath.Join(a.LocalAppData, "Programs", "claude-proxyctl")
		return shellInstallSettings{
			InstallRoot: root,
			BinaryPath:  filepath.Join(root, "claude-proxyctl.exe"),
		}
	}
	root := filepath.Join(a.Home, ".local", "bin")
	return shellInstallSettings{
		InstallRoot: filepath.Join(a.Home, ".local", "share", "claude-proxyctl"),
		BinaryPath:  filepath.Join(root, "claude-proxyctl"),
	}
}

func ReadJSONFile(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func ReadConfigProxy(path string) string {
	return ReadConfigProxyPath(path, "upstream_proxy")
}

func ReadConfigProxyPath(path, field string) string {
	var payload map[string]any
	if err := ReadJSONFile(path, &payload); err != nil {
		return ""
	}
	if value, ok := payload[field].(string); ok {
		return value
	}
	return ""
}

func FileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func DirWritable(path string) bool {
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

func FindCommand(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func findProxyField(text, key string) string {
	re := regexp.MustCompile(regexp.QuoteMeta(key) + `\s*:\s*([^\s]+)`)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}
