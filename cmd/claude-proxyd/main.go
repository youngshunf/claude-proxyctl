package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/youngshunf/claude-proxyctl/internal/core"
	"github.com/youngshunf/claude-proxyctl/internal/daemonruntime"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type response struct {
	OK        bool        `json:"ok"`
	Message   string      `json:"message,omitempty"`
	Data      interface{} `json:"data,omitempty"`
	Timestamp string      `json:"timestamp"`
}

type applyRequest struct {
	Proxy      string `json:"proxy,omitempty"`
	BridgeHost string `json:"bridge_host,omitempty"`
	BridgePort int    `json:"bridge_port,omitempty"`
	DesktopApp string `json:"desktop_app,omitempty"`
	NoRestart  bool   `json:"no_restart,omitempty"`
}

type daemon struct {
	ctlPath string
	app     *core.App
}

func main() {
	fs := flag.NewFlagSet("claude-proxyd", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:46322", "listen address")
	if err := fs.Parse(os.Args[1:]); err != nil {
		fatal(err)
	}

	ctlPath, err := resolveCtlPath()
	if err != nil {
		fatal(err)
	}
	app, err := core.NewApp()
	if err != nil {
		fatal(err)
	}
	d := &daemon{ctlPath: ctlPath, app: app}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", d.handleHealth)
	mux.HandleFunc("/v1/detect", d.handleDetect)
	mux.HandleFunc("/v1/config", d.handleConfig)
	mux.HandleFunc("/v1/runtime", d.handleRuntime)
	mux.HandleFunc("/v1/verify/latest", d.handleVerifyLatest)
	mux.HandleFunc("/v1/runtime/start", d.handleStart)
	mux.HandleFunc("/v1/runtime/stop", d.handleStop)
	mux.HandleFunc("/v1/runtime/restart", d.handleRestart)
	mux.HandleFunc("/v1/runtime/reapply", d.handleReapply)
	mux.HandleFunc("/v1/config/apply", d.handleApply)

	server := &http.Server{
		Addr:              *listen,
		Handler:           loggingMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	fmt.Printf("claude-proxyd listening on http://%s\n", *listen)
	fatal(server.ListenAndServe())
}

func resolveCtlPath() (string, error) {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		name := "claude-proxyctl"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath("claude-proxyctl"); err == nil {
		return path, nil
	}
	return "", errors.New("could not find claude-proxyctl binary for daemon backend")
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}

func (d *daemon) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{
		OK:        true,
		Message:   "daemon healthy",
		Timestamp: nowUTC(),
		Data: map[string]string{
			"ctl_path": d.ctlPath,
			"config_path": d.app.ConfigPath,
		},
	})
}

func (d *daemon) handleDetect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	payload, err := d.app.BuildDetectInfo()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "detect complete", Timestamp: nowUTC(), Data: payload})
}

func (d *daemon) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	cfg, err := d.app.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusNotFound, response{OK: false, Message: "config not found", Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "config loaded", Timestamp: nowUTC(), Data: cfg})
}

func (d *daemon) handleRuntime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	status, err := daemonruntime.Status(d.app, false)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{
		OK:        true,
		Message:   "runtime status collected",
		Timestamp: nowUTC(),
		Data: map[string]string{
			"raw": status,
		},
	})
}

func (d *daemon) handleVerifyLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	verify, err := daemonruntime.Status(d.app, true)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{
		OK:        true,
		Message:   "verification complete",
		Timestamp: nowUTC(),
		Data: map[string]string{
			"raw": verify,
		},
	})
}

func (d *daemon) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	if err := daemonruntime.Apply(d.app, daemonruntime.ApplyOptions{}, nil, os.Stderr); err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "runtime started", Timestamp: nowUTC()})
}

func (d *daemon) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	if err := daemonruntime.Stop(d.app, daemonruntime.StopOptions{}, nil); err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "runtime stopped", Timestamp: nowUTC()})
}

func (d *daemon) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	if err := daemonruntime.Apply(d.app, daemonruntime.ApplyOptions{}, nil, os.Stderr); err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "runtime restarted", Timestamp: nowUTC()})
}

func (d *daemon) handleReapply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	if err := daemonruntime.Apply(d.app, daemonruntime.ApplyOptions{}, nil, os.Stderr); err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "runtime reapplied", Timestamp: nowUTC()})
}

func (d *daemon) handleApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Message: "method not allowed", Timestamp: nowUTC()})
		return
	}
	var req applyRequest
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	err := daemonruntime.Apply(d.app, daemonruntime.ApplyOptions{
		Proxy:      req.Proxy,
		BridgeHost: req.BridgeHost,
		BridgePort: req.BridgePort,
		DesktopApp: req.DesktopApp,
		NoRestart:  req.NoRestart,
	}, nil, os.Stderr)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, response{OK: false, Message: err.Error(), Timestamp: nowUTC()})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Message: "config applied", Timestamp: nowUTC()})
}

func (d *daemon) handleRunWithArgs(w http.ResponseWriter, message string, args []string) {
	stdout, stderr, err := d.runCtl(args...)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, response{
			OK:        false,
			Message:   strings.TrimSpace(stderr),
			Timestamp: nowUTC(),
			Data: map[string]string{
				"stdout": stdout,
				"stderr": stderr,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, response{
		OK:        true,
		Message:   message,
		Timestamp: nowUTC(),
		Data: map[string]string{
			"stdout": stdout,
			"stderr": stderr,
		},
	})
}

func (d *daemon) runCtl(args ...string) (string, string, error) {
	cmd := exec.Command(d.ctlPath, args...)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func decodeJSONBody(body io.ReadCloser, target interface{}) error {
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, target)
}

func writeJSON(w http.ResponseWriter, status int, payload response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func fatal(err error) {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return
	}
	fmt.Fprintln(os.Stderr, err.Error())
	os.Exit(1)
}
