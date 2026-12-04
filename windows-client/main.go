//go:build windows

package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"yuancheng/v1/shared"
	"yuancheng/v1/windows-client/internal/capture"
	"yuancheng/v1/windows-client/internal/p2p"
	"yuancheng/v1/windows-client/internal/transfer"
	"yuancheng/v1/windows-client/internal/win32"

	"github.com/gorilla/websocket"
)

//go:embed ui/*
var uiFS embed.FS

//go:embed app.ico
var appIconBytes []byte

func main() {
	defaultCfgDir := os.Getenv("APPDATA")
	if defaultCfgDir == "" {
		defaultCfgDir = os.TempDir()
	}
	defaultCfgDir = filepath.Join(defaultCfgDir, "YuanChengV1")
	defaultCfgPath := filepath.Join(defaultCfgDir, "client_config.json")

	serverURL := flag.String("server", "http://8.130.208.84:8443", "Signaling server URL")
	username := flag.String("user", "", "Account username")
	password := flag.String("password", "", "Account password")
	deviceID := flag.String("device-id", "", "Optional fixed device ID")
	deviceName := flag.String("name", "", "Optional device display name")
	cfgPath := flag.String("config", defaultCfgPath, "Path to saved client config")
	autostart := flag.Bool("autostart", false, "Register Windows HKCU Run autostart")
	noUI := flag.Bool("no-ui", false, "Run headless without opening local UI window")
	flag.Parse()

	_ = os.MkdirAll(filepath.Dir(*cfgPath), 0755)
	if logFile, err := os.OpenFile(filepath.Join(filepath.Dir(*cfgPath), "client.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600); err == nil {
		log.SetOutput(logFile)
	}
	if *cfgPath == defaultCfgPath {
		if _, err := os.Stat(defaultCfgPath); os.IsNotExist(err) {
			if exe, err := os.Executable(); err == nil {
				legacy := filepath.Join(filepath.Dir(exe), "client_config.json")
				if raw, err := os.ReadFile(legacy); err == nil {
					_ = os.WriteFile(defaultCfgPath, raw, 0600)
				}
			}
		}
	}

	uiURLFile := filepath.Join(os.TempDir(), "yuancheng-v1-ui.url")
	if !win32.AcquireSingleInstance(`Local\YuanChengV1WindowsClient`) {
		log.Println("[System] Another windows-client instance is already running; reopening UI.")
		if !*noUI {
			if raw, err := os.ReadFile(uiURLFile); err == nil {
				existingURL := strings.TrimSpace(string(raw))
				if existingURL != "" {
					client := &http.Client{Timeout: 1500 * time.Millisecond}
					if resp, err := client.Get(existingURL); err == nil {
						_ = resp.Body.Close()
						openAppWindow(existingURL)
					}
				}
			}
		}
		return
	}

	autostartDisabledMarker := filepath.Join(filepath.Dir(*cfgPath), ".autostart_disabled")
	if exe, err := os.Executable(); err == nil {
		if *autostart {
			_ = os.Remove(autostartDisabledMarker)
			_ = win32.SetAutoStart("YuanChengV1", exe, true)
		} else if _, statErr := os.Stat(autostartDisabledMarker); os.IsNotExist(statErr) {
			if err := win32.SetAutoStart("YuanChengV1", exe, true); err == nil {
				log.Printf("[Autostart] Registered: %s", exe)
			}
		}
	}

	ffmpegBin, err := capture.FindFFmpeg()
	if err != nil {
		log.Fatalf("FFmpeg required on Windows host: %v", err)
	}
	encoder := capture.DetectBestEncoder(ffmpegBin)
	w, h := win32.GetScreenSize()
	log.Printf("[System] Screen=%dx%d | FFmpeg=%s | Encoder=%s", w, h, ffmpegBin, encoder)

	cfg, err := p2p.LoadOrInitConfig(*cfgPath, *serverURL, *username, *password, *deviceID, *deviceName)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	agent := p2p.NewAgent(*cfg, *cfgPath, ffmpegBin, encoder)

	// Local-only UI server (127.0.0.1)
	var uiMu sync.Mutex
	var uiClients = make(map[*websocket.Conn]struct{})
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

	broadcastUIJSON := func(v any) {
		raw, _ := json.Marshal(v)
		uiMu.Lock()
		for c := range uiClients {
			_ = c.WriteMessage(websocket.TextMessage, raw)
		}
		uiMu.Unlock()
	}

	broadcastUIVideo := func(frame []byte) {
		uiMu.Lock()
		for c := range uiClients {
			_ = c.WriteMessage(websocket.BinaryMessage, frame)
		}
		uiMu.Unlock()
	}

	var latestDevices []shared.DeviceInfo
	agent.OnDevices = func(devs []shared.DeviceInfo) {
		latestDevices = devs
		type uiDev struct {
			shared.DeviceInfo
			IsSelf bool `json:"isSelf"`
		}
		var out []uiDev
		for _, d := range devs {
			out = append(out, uiDev{DeviceInfo: d, IsSelf: d.DeviceID == cfg.DeviceID})
		}
		broadcastUIJSON(map[string]any{"type": "devices", "devices": out})
	}
	agent.OnState = func(tr shared.StateTracker) {
		broadcastUIJSON(map[string]any{"type": "state", "tracker": tr})
	}
	agent.OnTelemetry = func(tel p2p.Telemetry) {
		broadcastUIJSON(map[string]any{"type": "telemetry", "telemetry": tel})
	}
	agent.OnDiagnostic = func(rep shared.DiagnosticReport) {
		broadcastUIJSON(map[string]any{"type": "diagnostic", "diagnostic": rep})
	}
	agent.OnVideoFrame = broadcastUIVideo
	agent.Transfer.OnProgress = func(ev transfer.ProgressEvent) {
		broadcastUIJSON(map[string]any{"type": "transfer_progress", "progress": ev})
	}
	agent.Transfer.OnDirList = func(path string, entries []transfer.DirEntry, errStr string) {
		broadcastUIJSON(map[string]any{"type": "transfer_ls", "path": path, "entries": entries, "error": errStr})
	}

	subUI, _ := fs.Sub(uiFS, "ui")
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(subUI)))
	mux.HandleFunc("/api/local-upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		relPath := r.URL.Query().Get("relPath")
		if relPath == "" {
			relPath = "upload.bin"
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := agent.Transfer.SendMemoryFile(relPath, "", data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/local-ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		uiMu.Lock()
		uiClients[conn] = struct{}{}
		uiMu.Unlock()
		defer func() {
			uiMu.Lock()
			delete(uiClients, conn)
			uiMu.Unlock()
			_ = conn.Close()
		}()

		if agent.OnDevices != nil && latestDevices != nil {
			agent.OnDevices(latestDevices)
		}
		_ = conn.WriteJSON(map[string]any{"type": "state", "tracker": agent.CurrentTracker()})
		_ = conn.WriteJSON(map[string]any{"type": "account", "username": agent.Config.Username})

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var cmd struct {
				Type           string          `json:"type"`
				TargetDeviceID string          `json:"targetDeviceId"`
				Mode           string          `json:"mode"`
				Username       string          `json:"username"`
				Password       string          `json:"password"`
				Path           string          `json:"path"`
				IsDir          bool            `json:"isDir"`
				Payload        json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(raw, &cmd) != nil {
				continue
			}
			switch cmd.Type {
			case "auth":
				err := agent.SetAccount(cmd.Username, cmd.Password, cmd.Mode == "register")
				if err != nil {
					_ = conn.WriteJSON(map[string]any{"type": "auth_result", "ok": false, "error": err.Error()})
				} else {
					_ = conn.WriteJSON(map[string]any{"type": "auth_result", "ok": true, "username": agent.Config.Username})
				}
			case "logout":
				agent.Logout()
				_ = conn.WriteJSON(map[string]any{"type": "account", "username": ""})
			case "connect":
				go func(tid string) {
					if err := agent.ConnectToPeer(tid); err != nil {
						log.Printf("[Connect] error: %v", err)
					}
				}(cmd.TargetDeviceID)
			case "disconnect":
				agent.DisconnectSession()
			case "control":
				_ = agent.SendControlJSON(cmd.Payload)
			case "transfer_ls":
				_ = agent.Transfer.RequestListDir(cmd.Path)
			case "transfer_pull":
				_ = agent.Transfer.RequestPull(cmd.Path, cmd.IsDir)
			}
		}
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatalf("listen local ui: %v", err)
	}
	uiURL := fmt.Sprintf("http://%s", ln.Addr().String())
	_ = os.WriteFile(uiURLFile, []byte(uiURL), 0600)
	go func() {
		_ = http.Serve(ln, mux)
	}()

	agent.Start()
	log.Printf("[Client] Local Control UI ready at %s", uiURL)

	win32.StartTray(
		"YuanCheng V1 远控客户端",
		appIconBytes,
		func() { openAppWindow(uiURL) },
		func() bool {
			exe, err := os.Executable()
			if err != nil {
				return false
			}
			next := !win32.IsAutoStartEnabled("YuanChengV1")
			if next {
				_ = os.Remove(autostartDisabledMarker)
			} else {
				_ = os.WriteFile(autostartDisabledMarker, []byte("0"), 0600)
			}
			_ = win32.SetAutoStart("YuanChengV1", exe, next)
			return next
		},
		func() bool { return win32.IsAutoStartEnabled("YuanChengV1") },
		func() {
			agent.Stop()
			_ = os.Remove(uiURLFile)
			cleanupResidualProcesses()
			os.Exit(0)
		},
	)

	if !*noUI {
		openAppWindow(uiURL)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	agent.Stop()
	_ = os.Remove(uiURLFile)
	cleanupResidualProcesses()
}

func cleanupResidualProcesses() {
	ps := `Get-CimInstance Win32_Process | Where-Object { ($_.Name -eq 'msedge.exe' -or $_.Name -eq 'chrome.exe') -and $_.CommandLine -like '*YuanChengV1*ui-profile*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
}

func openAppWindow(url string) {
	candidates := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	profileDir := filepath.Join(base, "YuanChengV1", "ui-profile")
	for _, exe := range candidates {
		if _, err := os.Stat(exe); err == nil {
			_ = exec.Command(
				exe,
				"--app="+url,
				"--window-size=960,600",
				"--new-window",
				"--no-first-run",
				"--no-default-browser-check",
				"--disable-background-mode",
				"--user-data-dir="+profileDir,
			).Start()
			return
		}
	}
	_ = exec.Command("cmd", "/c", "start", url).Start()
}
