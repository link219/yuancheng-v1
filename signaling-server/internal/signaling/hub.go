package signaling

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"yuancheng/v1/shared"
	"yuancheng/v1/signaling-server/internal/auth"
	"yuancheng/v1/signaling-server/internal/store"

	"github.com/gorilla/websocket"
)

type OnlineClient struct {
	Username string
	Device   shared.DeviceInfo
	Conn     *websocket.Conn
	SendMu   sync.Mutex
	LastPing time.Time
}

func (c *OnlineClient) SendJSON(msg shared.SignalingMessage) error {
	c.SendMu.Lock()
	defer c.SendMu.Unlock()
	_ = c.Conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.Conn.WriteJSON(msg)
}

type Hub struct {
	store    *store.Store
	authSvc  *auth.Service
	stunAddr string

	mu      sync.RWMutex
	clients map[string]*OnlineClient // deviceID -> OnlineClient

	upgrader websocket.Upgrader
}

func NewHub(st *store.Store, authSvc *auth.Service, stunAddr string) *Hub {
	h := &Hub{
		store:    st,
		authSvc:  authSvc,
		stunAddr: stunAddr,
		clients:  make(map[string]*OnlineClient),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
	go h.reapLoop()
	return h
}

func (h *Hub) reapLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now().UTC()
		var stale []string
		h.mu.RLock()
		for id, c := range h.clients {
			if now.Sub(c.LastPing) > 45*time.Second {
				stale = append(stale, id)
			}
		}
		h.mu.RUnlock()
		for _, id := range stale {
			h.removeClient(id)
		}
	}
}

func (h *Hub) removeClient(deviceID string) {
	h.mu.Lock()
	c, ok := h.clients[deviceID]
	if ok {
		delete(h.clients, deviceID)
	}
	h.mu.Unlock()
	if ok {
		_ = c.Conn.Close()
		log.Printf("[Presence] Device offline: user=%s %s (%s)", c.Username, c.Device.DeviceName, deviceID)
		h.broadcastDevices(c.Username)
	}
}

func (h *Hub) listDevices(username string, includePublicIP bool) ([]shared.DeviceInfo, error) {
	stored, err := h.store.ListDevicesByUser(username)
	if err != nil {
		return nil, err
	}
	h.mu.RLock()
	defer h.mu.RUnlock()

	var out []shared.DeviceInfo
	for _, d := range stored {
		if oc, ok := h.clients[d.DeviceID]; ok && oc.Username == username {
			d = oc.Device
			d.Online = true
		} else {
			d.Online = false
		}
		if !includePublicIP {
			d.PublicIP = ""
		}
		out = append(out, d)
	}
	return out, nil
}

func (h *Hub) broadcastDevices(username string) {
	devices, err := h.listDevices(username, true)
	if err != nil {
		return
	}
	h.mu.RLock()
	snapshot := make([]*OnlineClient, 0, len(h.clients))
	for _, c := range h.clients {
		if c.Username == username {
			snapshot = append(snapshot, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range snapshot {
		_ = c.SendJSON(shared.SignalingMessage{
			Type:    "device_list",
			Devices: devices,
		})
	}
}

func (h *Hub) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/health", h.handleHealth)
	mux.HandleFunc("/api/register", h.handleRegister)
	mux.HandleFunc("/api/login", h.handleLogin)
	mux.HandleFunc("/api/devices", h.handleDevices)
	mux.HandleFunc("/api/devices/authorize", h.handleAuthorizeDevice)
	mux.HandleFunc("/api/devices/revoke", h.handleRevokeDevice)
	mux.HandleFunc("/api/diagnostics", h.handleDiagnostics)
	mux.HandleFunc("/ws", h.handleWS)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Hub) requireBearer(r *http.Request) (*auth.TokenClaims, bool) {
	hdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(hdr, "Bearer ") {
		return nil, false
	}
	claims, err := h.authSvc.VerifyToken(strings.TrimPrefix(hdr, "Bearer "))
	if err != nil {
		return nil, false
	}
	return claims, true
}

func (h *Hub) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"service":  "yuancheng-v1-signaling",
		"stunAddr": h.stunAddr,
		"relay":    false, // Strictly forbidden
		"time":     time.Now().UTC(),
	})
}

func (h *Hub) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	tok, err := h.authSvc.Register(req.Username, req.Password)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "已被注册") {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token":    tok,
		"username": strings.TrimSpace(req.Username),
		"stunAddr": h.stunAddr,
	})
}

func (h *Hub) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	tok, err := h.authSvc.Login(req.Username, req.Password)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "账号或密码错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token":    tok,
		"username": strings.TrimSpace(req.Username),
		"stunAddr": h.stunAddr,
	})
}

func (h *Hub) handleDevices(w http.ResponseWriter, r *http.Request) {
	claims, ok := h.requireBearer(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	devices, err := h.listDevices(claims.Username, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"username": claims.Username, "devices": devices})
}

func (h *Hub) handleAuthorizeDevice(w http.ResponseWriter, r *http.Request) {
	h.setDeviceAuth(w, r, true)
}

func (h *Hub) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	h.setDeviceAuth(w, r, false)
}

func (h *Hub) setDeviceAuth(w http.ResponseWriter, r *http.Request, authorized bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	claims, ok := h.requireBearer(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "deviceId required"})
		return
	}
	if err := h.store.SetDeviceAuthorization(claims.Username, req.DeviceID, authorized); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if !authorized {
		h.removeClient(req.DeviceID)
	} else {
		h.broadcastDevices(claims.Username)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deviceId": req.DeviceID, "authorized": authorized})
}

func (h *Hub) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireBearer(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if r.Method == http.MethodPost {
		var rep shared.DiagnosticReport
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil || rep.SessionID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid diagnostic report"})
			return
		}
		if err := h.store.SaveDiagnostic(rep); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	list, err := h.store.ListDiagnostics(30)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diagnostics": list})
}

func clientRemoteIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (h *Hub) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	remoteIP := clientRemoteIP(r)

	var authedID string
	defer func() {
		if authedID != "" {
			h.removeClient(authedID)
		} else {
			_ = conn.Close()
		}
	}()

	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		// Strictly reject binary media/input frames on signaling server
		if msgType != websocket.TextMessage {
			log.Printf("[Security] Rejected non-text binary frame from %s (server forbids media relay)", remoteIP)
			return
		}

		var msg shared.SignalingMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		if msg.Type == "auth" {
			claims, err := h.authSvc.VerifyToken(msg.Token)
			if err != nil {
				_ = conn.WriteJSON(shared.SignalingMessage{
					Type:      "auth_error",
					ErrorCode: shared.ErrAuthFailed,
					Error:     "账号 Token 无效或已过期",
				})
				return
			}
			if msg.Device == nil || msg.Device.DeviceID == "" || msg.DeviceSecret == "" {
				_ = conn.WriteJSON(shared.SignalingMessage{
					Type:      "auth_error",
					ErrorCode: shared.ErrAuthFailed,
					Error:     "缺少设备 ID 或设备密钥",
				})
				return
			}

			existing, err := h.store.GetDevice(msg.Device.DeviceID)
			if err != nil {
				return
			}
			if existing == nil {
				sd := store.StoredDevice{
					DeviceInfo:    *msg.Device,
					OwnerUsername: claims.Username,
					SecretHash:    auth.HashSecret(msg.DeviceSecret),
				}
				sd.Authorized = true
				sd.Online = true
				sd.LastSeenAt = time.Now().UTC()
				sd.PublicIP = remoteIP
				if err := h.store.UpsertDevice(sd); err != nil {
					return
				}
			} else {
				if existing.OwnerUsername != claims.Username {
					// Re-bind device to new logged-in owner if secret matches, or reject if secret mismatch
					if !auth.VerifySecret(msg.DeviceSecret, existing.SecretHash) {
						_ = conn.WriteJSON(shared.SignalingMessage{
							Type:      "auth_error",
							ErrorCode: shared.ErrAuthFailed,
							Error:     "设备密钥校验失败",
						})
						return
					}
				}
				if !existing.Authorized {
					_ = conn.WriteJSON(shared.SignalingMessage{
						Type:      "auth_error",
						ErrorCode: shared.ErrAuthFailed,
						Error:     "该设备授权已被撤销",
					})
					return
				}
				if !auth.VerifySecret(msg.DeviceSecret, existing.SecretHash) {
					_ = conn.WriteJSON(shared.SignalingMessage{
						Type:      "auth_error",
						ErrorCode: shared.ErrAuthFailed,
						Error:     "设备密钥校验失败",
					})
					return
				}
				sd := store.StoredDevice{
					DeviceInfo:    *msg.Device,
					OwnerUsername: claims.Username,
					SecretHash:    existing.SecretHash,
				}
				sd.Authorized = true
				sd.LastSeenAt = time.Now().UTC()
				sd.PublicIP = remoteIP
				_ = h.store.UpsertDevice(sd)
			}

			dev := *msg.Device
			dev.Authorized = true
			dev.Online = true
			dev.LastSeenAt = time.Now().UTC()
			dev.PublicIP = remoteIP

			h.mu.Lock()
			if old, exists := h.clients[dev.DeviceID]; exists && old.Conn != conn {
				_ = old.Conn.Close()
			}
			oc := &OnlineClient{
				Username: claims.Username,
				Device:   dev,
				Conn:     conn,
				LastPing: time.Now().UTC(),
			}
			h.clients[dev.DeviceID] = oc
			authedID = dev.DeviceID
			h.mu.Unlock()

			devices, _ := h.listDevices(claims.Username, true)
			_ = oc.SendJSON(shared.SignalingMessage{
				Type:    "auth_ok",
				Device:  &dev,
				Devices: devices,
			})
			log.Printf("[Presence] Device online: user=%s %s (%s) ip=%s net=%s", claims.Username, dev.DeviceName, dev.DeviceID, remoteIP, dev.NetworkType)
			h.broadcastDevices(claims.Username)
			continue
		}

		if authedID == "" {
			_ = conn.WriteJSON(shared.SignalingMessage{
				Type:      "error",
				ErrorCode: shared.ErrAuthFailed,
				Error:     "请先完成认证",
			})
			return
		}

		switch msg.Type {
		case "heartbeat":
			h.mu.Lock()
			if oc, ok := h.clients[authedID]; ok {
				oc.LastPing = time.Now().UTC()
				oc.Device.LastSeenAt = oc.LastPing
				if msg.Device != nil {
					oc.Device.NetworkType = msg.Device.NetworkType
					oc.Device.IPv4Available = msg.Device.IPv4Available
					oc.Device.IPv6Available = msg.Device.IPv6Available
					oc.Device.PublicIP = remoteIP
				}
				_ = h.store.UpsertDevice(store.StoredDevice{DeviceInfo: oc.Device, OwnerUsername: oc.Username})
				_ = oc.SendJSON(shared.SignalingMessage{Type: "heartbeat_ack", Timestamp: time.Now().UnixMilli()})
			}
			h.mu.Unlock()

		case "list_devices":
			h.mu.RLock()
			oc := h.clients[authedID]
			h.mu.RUnlock()
			if oc != nil {
				devices, _ := h.listDevices(oc.Username, true)
				_ = oc.SendJSON(shared.SignalingMessage{Type: "device_list", Devices: devices})
			}

		case "diagnostic_report":
			if msg.Diagnostic != nil {
				msg.Diagnostic.MediaViaServer = false
				_ = h.store.SaveDiagnostic(*msg.Diagnostic)
			}

		case "connect_request", "sdp_offer", "sdp_answer", "ice_candidate", "ice_restart", "disconnect_peer":
			if msg.TargetDeviceID == "" {
				continue
			}
			h.mu.RLock()
			target := h.clients[msg.TargetDeviceID]
			sender := h.clients[authedID]
			h.mu.RUnlock()
			if target == nil || sender == nil || target.Username != sender.Username {
				if sender != nil {
					_ = sender.SendJSON(shared.SignalingMessage{
						Type:           "connect_error",
						SessionID:      msg.SessionID,
						TargetDeviceID: msg.TargetDeviceID,
						ErrorCode:      shared.ErrTargetOffline,
						Error:          "目标设备当前不在线或不属于同一账号",
					})
				}
				continue
			}
			msg.FromDeviceID = authedID
			_ = target.SendJSON(msg)
		}
	}
}
