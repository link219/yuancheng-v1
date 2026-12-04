package p2p

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yuancheng/v1/shared"
	"yuancheng/v1/windows-client/internal/capture"
	"yuancheng/v1/windows-client/internal/transfer"
	"yuancheng/v1/windows-client/internal/win32"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

type ClientConfig struct {
	ServerURL    string `json:"serverUrl"`
	Username     string `json:"username"`
	Password     string `json:"password,omitempty"`
	DeviceID     string `json:"deviceId"`
	DeviceSecret string `json:"deviceSecret"`
	DeviceName   string `json:"deviceName"`
}

type Telemetry struct {
	Role           string  `json:"role"` // idle, host, controller
	PeerDeviceID   string  `json:"peerDeviceId,omitempty"`
	State          string  `json:"state"`
	ActualFPS      float64 `json:"actualFps"`
	BitrateMbps    float64 `json:"bitrateMbps"`
	RTTMs          float64 `json:"rttMs"`
	PacketsLost    uint32  `json:"packetsLost"`
	JitterMs       float64 `json:"jitterMs"`
	Encoder        string  `json:"encoder"`
	SelectedPath   string  `json:"selectedPath,omitempty"`
	MediaViaServer bool    `json:"mediaViaServer"`
}

type Agent struct {
	Config     ClientConfig
	ConfigPath string
	FFmpegBin  string
	Encoder    string
	Transfer   *transfer.Manager

	OnDevices    func([]shared.DeviceInfo)
	OnState      func(shared.StateTracker)
	OnTelemetry  func(Telemetry)
	OnDiagnostic func(shared.DiagnosticReport)
	OnVideoFrame func([]byte) // Annex-B H.264 frame for local controller display

	wsMu      sync.Mutex
	wsConn    *websocket.Conn
	stunURL   string
	token     string
	tracker   *shared.StateTracker
	trackerMu sync.Mutex

	sessMu          sync.Mutex
	pc              *webrtc.PeerConnection
	dc              *webrtc.DataChannel
	streamer        *capture.H264Streamer
	activeSessionID string
	activePeerID    string
	activeRole      string
	remoteCandQueue []webrtc.ICECandidateInit
	remoteDescSet   bool
	currentReport   *shared.DiagnosticReport

	bytesThisSec atomic.Uint64
	framesThisSec atomic.Uint64
	lastRTTMs    atomic.Uint64
	stopCh       chan struct{}
}

func LoadOrInitConfig(path, server, user, pass, devID, devName string) (*ClientConfig, error) {
	var cfg ClientConfig
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cfg)
	}
	if server != "" {
		cfg.ServerURL = strings.TrimRight(server, "/")
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "http://8.130.208.84:8443"
	}
	if user != "" {
		cfg.Username = user
	}
	if pass != "" {
		cfg.Password = pass
	}
	if devID != "" {
		cfg.DeviceID = devID
	}
	if cfg.DeviceID == "" {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		cfg.DeviceID = "win-" + hex.EncodeToString(b)
	}
	if cfg.DeviceSecret == "" {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		cfg.DeviceSecret = hex.EncodeToString(b)
	}
	if devName != "" {
		cfg.DeviceName = devName
	}
	if cfg.DeviceName == "" {
		h, _ := os.Hostname()
		cfg.DeviceName = h
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.WriteFile(path, raw, 0o600)
	return &cfg, nil
}

func NewAgent(cfg ClientConfig, cfgPath, ffmpegBin, encoder string) *Agent {
	return &Agent{
		Config:     cfg,
		ConfigPath: cfgPath,
		FFmpegBin:  ffmpegBin,
		Encoder:    encoder,
		Transfer:   transfer.NewManager(""),
		tracker:    shared.NewStateTracker(shared.StateOffline),
		stopCh:     make(chan struct{}),
	}
}

func (a *Agent) transition(next shared.ConnectionState, errCode shared.FailureCode, detail string) {
	a.trackerMu.Lock()
	a.tracker.Transition(next, errCode, detail)
	snap := *a.tracker
	a.trackerMu.Unlock()
	if a.OnState != nil {
		a.OnState(snap)
	}
}

func (a *Agent) CurrentTracker() shared.StateTracker {
	a.trackerMu.Lock()
	defer a.trackerMu.Unlock()
	return *a.tracker
}

func (a *Agent) Start() {
	go a.telemetryLoop()
	go a.connectionLoop()
}

func (a *Agent) Stop() {
	close(a.stopCh)
	a.DisconnectSession()
	a.wsMu.Lock()
	if a.wsConn != nil {
		_ = a.wsConn.Close()
	}
	a.wsMu.Unlock()
}

func (a *Agent) SetAccount(username, password string, isRegister bool) error {
	endpoint := "/api/login"
	if isRegister {
		endpoint = "/api/register"
	}
	body, _ := json.Marshal(map[string]string{
		"username": strings.TrimSpace(username),
		"password": password,
	})
	resp, err := http.Post(a.Config.ServerURL+endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var res struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Error    string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode != 200 || res.Token == "" {
		return fmt.Errorf("%s", res.Error)
	}
	a.Config.Username = res.Username
	a.Config.Password = password
	raw, _ := json.MarshalIndent(a.Config, "", "  ")
	_ = os.WriteFile(a.ConfigPath, raw, 0o600)

	a.DisconnectSession()
	a.wsMu.Lock()
	if a.wsConn != nil {
		_ = a.wsConn.Close()
	}
	a.wsMu.Unlock()
	return nil
}

func (a *Agent) Logout() {
	a.Config.Username = ""
	a.Config.Password = ""
	raw, _ := json.MarshalIndent(a.Config, "", "  ")
	_ = os.WriteFile(a.ConfigPath, raw, 0o600)

	a.DisconnectSession()
	a.wsMu.Lock()
	if a.wsConn != nil {
		_ = a.wsConn.Close()
		a.wsConn = nil
	}
	a.wsMu.Unlock()
	a.transition(shared.StateOffline, "", "Logged out")
}

func (a *Agent) telemetryLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			bytesSec := a.bytesThisSec.Swap(0)
			framesSec := a.framesThisSec.Swap(0)
			a.sessMu.Lock()
			role := a.activeRole
			peer := a.activePeerID
			var selectedPath string
			if a.currentReport != nil && a.currentReport.SelectedPair != nil {
				sp := a.currentReport.SelectedPair
				selectedPath = fmt.Sprintf("%s(%s) <-> %s(%s)", sp.Local.Type, sp.Local.Address, sp.Remote.Type, sp.Remote.Address)
			}
			a.sessMu.Unlock()
			if role == "" {
				role = "idle"
			}
			if a.OnTelemetry != nil {
				a.OnTelemetry(Telemetry{
					Role:           role,
					PeerDeviceID:   peer,
					State:          string(a.CurrentTracker().Current),
					ActualFPS:      float64(framesSec),
					BitrateMbps:    float64(bytesSec*8) / 1_000_000.0,
					RTTMs:          float64(a.lastRTTMs.Load()) / 100.0,
					Encoder:        a.Encoder,
					SelectedPath:   selectedPath,
					MediaViaServer: false,
				})
			}
		}
	}
}

func (a *Agent) connectionLoop() {
	for {
		select {
		case <-a.stopCh:
			return
		default:
		}
		if err := a.runSignalingOnce(); err != nil {
			log.Printf("[Signaling] Disconnected: %v; reconnecting in 3s...", err)
			a.transition(shared.StateDisconnected, "", err.Error())
		}
		select {
		case <-a.stopCh:
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (a *Agent) loginHTTP() (string, string, error) {
	body, _ := json.Marshal(map[string]string{
		"username": a.Config.Username,
		"password": a.Config.Password,
	})
	resp, err := http.Post(a.Config.ServerURL+"/api/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var res struct {
		Token    string `json:"token"`
		StunAddr string `json:"stunAddr"`
		Error    string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode != 200 || res.Token == "" {
		return "", "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, res.Error)
	}
	return res.Token, res.StunAddr, nil
}

func toWSURL(httpURL string) string {
	if strings.HasPrefix(httpURL, "https://") {
		return "wss://" + strings.TrimPrefix(httpURL, "https://") + "/ws"
	}
	return "ws://" + strings.TrimPrefix(httpURL, "http://") + "/ws"
}

func detectNetwork() (string, bool, bool, string) {
	netType := "ethernet"
	var ipv4, ipv6 bool
	var sig []string
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		low := strings.ToLower(iface.Name)
		if strings.Contains(low, "wi-fi") || strings.Contains(low, "wlan") {
			netType = "wifi"
		}
		addrs, _ := iface.Addrs()
		for _, ad := range addrs {
			if ipNet, ok := ad.(*net.IPNet); ok {
				if ipNet.IP.To4() != nil {
					ipv4 = true
					sig = append(sig, ipNet.IP.String())
				} else if ipNet.IP.To16() != nil && !ipNet.IP.IsLinkLocalUnicast() {
					ipv6 = true
					sig = append(sig, ipNet.IP.String())
				}
			}
		}
	}
	return netType, ipv4, ipv6, strings.Join(sig, ",")
}

func (a *Agent) sendWS(msg shared.SignalingMessage) error {
	a.wsMu.Lock()
	defer a.wsMu.Unlock()
	if a.wsConn == nil {
		return fmt.Errorf("websocket not connected")
	}
	return a.wsConn.WriteJSON(msg)
}

func (a *Agent) runSignalingOnce() error {
	if a.Config.Username == "" || a.Config.Password == "" {
		return fmt.Errorf("waiting for login credentials")
	}
	a.transition(shared.StateAuthenticating, "", "Logging into signaling server")
	tok, stunAddr, err := a.loginHTTP()
	if err != nil {
		a.transition(shared.StateFailed, shared.ErrAuthFailed, err.Error())
		return err
	}
	a.token = tok
	a.stunURL = stunAddr

	a.transition(shared.StateSignaling, "", "Connecting WebSocket signaling")
	conn, _, err := websocket.DefaultDialer.Dial(toWSURL(a.Config.ServerURL), nil)
	if err != nil {
		a.transition(shared.StateFailed, shared.ErrSignalingFailed, err.Error())
		return err
	}
	a.wsMu.Lock()
	a.wsConn = conn
	a.wsMu.Unlock()
	defer conn.Close()

	nt, v4, v6, lastSig := detectNetwork()
	if err := a.sendWS(shared.SignalingMessage{
		Type:         "auth",
		Token:        tok,
		DeviceSecret: a.Config.DeviceSecret,
		Device: &shared.DeviceInfo{
			DeviceID:      a.Config.DeviceID,
			DeviceName:    a.Config.DeviceName,
			DeviceType:    "windows",
			OS:            runtime.GOOS + "/" + runtime.GOARCH,
			NetworkType:   nt,
			IPv4Available: v4,
			IPv6Available: v6,
		},
	}); err != nil {
		return err
	}

	hbDone := make(chan struct{})
	defer close(hbDone)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-hbDone:
				return
			case <-ticker.C:
				nt2, v42, v62, sig2 := detectNetwork()
				if sig2 != lastSig {
					log.Printf("[Network] IP/Interface changed: %s -> %s", lastSig, sig2)
					lastSig = sig2
				}
				_ = a.sendWS(shared.SignalingMessage{
					Type: "heartbeat",
					Device: &shared.DeviceInfo{
						DeviceID:      a.Config.DeviceID,
						NetworkType:   nt2,
						IPv4Available: v42,
						IPv6Available: v62,
					},
				})
			}
		}
	}()

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var msg shared.SignalingMessage
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "auth_ok":
			a.transition(shared.StateOnline, "", "Authenticated & online")
			if a.OnDevices != nil {
				a.OnDevices(msg.Devices)
			}
		case "auth_error":
			a.transition(shared.StateFailed, shared.ErrAuthFailed, msg.Error)
			return fmt.Errorf("auth error: %s", msg.Error)
		case "device_list":
			if a.OnDevices != nil {
				a.OnDevices(msg.Devices)
			}
		case "connect_error":
			a.transition(shared.StateFailed, msg.ErrorCode, msg.Error)
		case "sdp_offer":
			a.handleIncomingOffer(msg)
		case "sdp_answer":
			a.handleIncomingAnswer(msg)
		case "ice_candidate":
			a.handleIncomingICE(msg)
		case "disconnect_peer":
			a.DisconnectSession()
		}
	}
}

func (a *Agent) ConnectToPeer(targetDeviceID string) error {
	a.DisconnectSession()
	sid := fmt.Sprintf("sess-%d", time.Now().UnixNano())
	pc, rep, err := a.createPeerSession(sid, targetDeviceID, "controller")
	if err != nil {
		return err
	}

	// Receive-only H.264 video transceiver
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		return err
	}

	pc.OnTrack(func(track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		log.Printf("[P2P Video] Receiving track: %s (%s)", track.Codec().MimeType, track.ID())
		a.transition(shared.StateStreaming, "", "Receiving P2P H.264 1080P stream")
		a.readH264Track(track)
	})

	dc, err := pc.CreateDataChannel("control", nil)
	if err != nil {
		return err
	}
	a.bindDataChannel(dc, false)

	ftDC, err := pc.CreateDataChannel("file-transfer", nil)
	if err == nil {
		a.Transfer.BindChannel(ftDC)
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return err
	}
	_ = rep
	return a.sendWS(shared.SignalingMessage{
		Type:           "sdp_offer",
		SessionID:      sid,
		TargetDeviceID: targetDeviceID,
		SDP:            offer.SDP,
		SDPType:        offer.Type.String(),
	})
}

func (a *Agent) handleIncomingOffer(msg shared.SignalingMessage) {
	a.DisconnectSession()
	pc, _, err := a.createPeerSession(msg.SessionID, msg.FromDeviceID, "host")
	if err != nil {
		return
	}

	videoTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000},
		"desktop-video",
		"yuancheng-pc",
	)
	if err != nil {
		log.Printf("[Host] Create H264 track error: %v", err)
		return
	}
	if _, err := pc.AddTrack(videoTrack); err != nil {
		log.Printf("[Host] AddTrack error: %v", err)
		return
	}

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() == "file-transfer" {
			a.Transfer.BindChannel(dc)
			return
		}
		a.bindDataChannel(dc, true)
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: msg.SDP}); err != nil {
		return
	}
	a.flushQueuedCandidates(pc)

	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		return
	}
	if err := pc.SetLocalDescription(ans); err != nil {
		return
	}
	_ = a.sendWS(shared.SignalingMessage{
		Type:           "sdp_answer",
		SessionID:      msg.SessionID,
		TargetDeviceID: msg.FromDeviceID,
		SDP:            ans.SDP,
		SDPType:        ans.Type.String(),
	})

	// Start H.264 1080P 60FPS hardware capture -> WebRTC RTP track
	var writeErrOnce sync.Once
	streamer := capture.NewH264Streamer(a.FFmpegBin, a.Encoder, func(frame []byte, dur time.Duration) {
		a.bytesThisSec.Add(uint64(len(frame)))
		a.framesThisSec.Add(1)
		if dur < 5*time.Millisecond || dur > 200*time.Millisecond {
			dur = time.Second / 60
		}
		if err := videoTrack.WriteSample(media.Sample{Data: frame, Duration: dur}); err != nil {
			writeErrOnce.Do(func() {
				log.Printf("[Host] WriteSample error: %v", err)
			})
		}
	})
	a.sessMu.Lock()
	a.streamer = streamer
	a.sessMu.Unlock()
	sw, sh := win32.GetScreenSize()
	if err := streamer.Start(sw, sh, sw, sh, 60, 14); err != nil {
		a.transition(shared.StateFailed, shared.ErrEncoderInitFailed, err.Error())
		return
	}
	go a.adaptiveBitrateLoop(pc, streamer, sw, sh)
	log.Printf("[Host] Remote session active from %s (no popup)", msg.FromDeviceID)
}

// adaptiveBitrateLoop monitors WebRTC RTCP RTT & packet loss and adjusts encoding tier with hysteresis.
func (a *Agent) adaptiveBitrateLoop(pc *webrtc.PeerConnection, streamer *capture.H264Streamer, sw, sh int) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	currentTier := 2 // 1: 720p@5M, 2: 1080p@12M, 3: 1080p@20M
	goodStreak := 0
	badStreak := 0
	var lastLost int64 = -1

	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			if pc.ConnectionState() == webrtc.PeerConnectionStateClosed || pc.ConnectionState() == webrtc.PeerConnectionStateFailed {
				return
			}
			stats := pc.GetStats()
			var rttMs float64
			var lostDelta int64
			for _, s := range stats {
				if pair, ok := s.(webrtc.ICECandidatePairStats); ok && pair.Nominated {
					rttMs = pair.CurrentRoundTripTime * 1000.0
				}
				if rib, ok := s.(webrtc.RemoteInboundRTPStreamStats); ok && rib.Kind == "video" {
					lost := int64(rib.PacketsLost)
					if lastLost >= 0 && lost > lastLost {
						lostDelta = lost - lastLost
					}
					lastLost = lost
				}
			}

			if lostDelta > 8 || rttMs > 140 {
				badStreak++
				goodStreak = 0
			} else if lostDelta == 0 && rttMs > 0 && rttMs < 65 {
				goodStreak++
				badStreak = 0
			} else {
				goodStreak = 0
				badStreak = 0
			}

			nextTier := currentTier
			if badStreak >= 2 && currentTier > 1 {
				nextTier--
				badStreak = 0
			} else if goodStreak >= 3 && currentTier < 3 {
				nextTier++
				goodStreak = 0
			}

			if nextTier != currentTier {
				currentTier = nextTier
				switch currentTier {
				case 1:
					log.Printf("[ABR] Step down -> 1080P 60FPS 6Mbps (rtt=%.1fms, lost=%d)", rttMs, lostDelta)
					_ = streamer.Start(sw, sh, 1920, 1080, 60, 6)
				case 2:
					log.Printf("[ABR] Balanced -> Native %dx%d 60FPS 14Mbps (rtt=%.1fms, lost=%d)", sw, sh, rttMs, lostDelta)
					_ = streamer.Start(sw, sh, sw, sh, 60, 14)
				case 3:
					log.Printf("[ABR] Step up -> Native %dx%d 60FPS 22Mbps (rtt=%.1fms, lost=%d)", sw, sh, rttMs, lostDelta)
					_ = streamer.Start(sw, sh, sw, sh, 60, 22)
				}
			}
		}
	}
}

func (a *Agent) handleIncomingAnswer(msg shared.SignalingMessage) {
	a.sessMu.Lock()
	pc := a.pc
	a.sessMu.Unlock()
	if pc == nil {
		return
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: msg.SDP}); err == nil {
		a.flushQueuedCandidates(pc)
	}
}

func (a *Agent) handleIncomingICE(msg shared.SignalingMessage) {
	var ci webrtc.ICECandidateInit
	if json.Unmarshal([]byte(msg.Candidate), &ci) != nil {
		return
	}
	a.sessMu.Lock()
	pc := a.pc
	set := a.remoteDescSet
	if pc == nil || !set {
		a.remoteCandQueue = append(a.remoteCandQueue, ci)
		a.sessMu.Unlock()
		return
	}
	a.sessMu.Unlock()
	_ = pc.AddICECandidate(ci)
}

func (a *Agent) flushQueuedCandidates(pc *webrtc.PeerConnection) {
	a.sessMu.Lock()
	a.remoteDescSet = true
	q := a.remoteCandQueue
	a.remoteCandQueue = nil
	a.sessMu.Unlock()
	for _, c := range q {
		_ = pc.AddICECandidate(c)
	}
}

func (a *Agent) createPeerSession(sid, peerID, role string) (*webrtc.PeerConnection, *shared.DiagnosticReport, error) {
	a.transition(shared.StateStunDiscovery, "", "Using STUN "+a.stunURL)
	cfg := webrtc.Configuration{
		ICEServers:         []webrtc.ICEServer{{URLs: []string{a.stunURL}}},
		ICETransportPolicy: webrtc.ICETransportPolicyAll,
	}
	pc, err := webrtc.NewPeerConnection(cfg)
	if err != nil {
		a.transition(shared.StateFailed, shared.ErrMediaNegFailed, err.Error())
		return nil, nil, err
	}
	rep := &shared.DiagnosticReport{
		SessionID:          sid,
		SourceDeviceID:     a.Config.DeviceID,
		TargetDeviceID:     peerID,
		DeviceAOnline:      true,
		DeviceBOnline:      true,
		SignalingConnected: true,
		StunResult:         "configured:" + a.stunURL,
		MediaViaServer:     false,
	}

	a.sessMu.Lock()
	a.pc = pc
	a.activeSessionID = sid
	a.activePeerID = peerID
	a.activeRole = role
	a.currentReport = rep
	a.remoteDescSet = false
	a.remoteCandQueue = nil
	a.sessMu.Unlock()

	a.transition(shared.StateIceGathering, "", "Gathering host & srflx candidates")

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		initJSON, _ := json.Marshal(c.ToJSON())
		_ = a.sendWS(shared.SignalingMessage{
			Type:           "ice_candidate",
			SessionID:      sid,
			TargetDeviceID: peerID,
			Candidate:      string(initJSON),
		})
	})

	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		rep.IceFinalState = state.String()
		switch state {
		case webrtc.ICEConnectionStateChecking:
			a.transition(shared.StateIceChecking, "", "Running ICE connectivity checks")
		case webrtc.ICEConnectionStateConnected, webrtc.ICEConnectionStateCompleted:
			a.updatePairStats(pc, rep)
			if rep.SelectedPair != nil && (rep.SelectedPair.Local.Type == "relay" || rep.SelectedPair.Remote.Type == "relay") {
				a.transition(shared.StateFailed, shared.ErrNatTraversalFailed, "Relay forbidden")
				a.DisconnectSession()
				return
			}
			a.transition(shared.StateP2PConnected, "", rep.UdpSendRecvSummary)
			if role == "host" {
				a.transition(shared.StateStreaming, "", "Streaming 1080P 60FPS H.264 via P2P")
			}
		case webrtc.ICEConnectionStateFailed:
			now := time.Now().UTC()
			rep.FailureTime = &now
			rep.ErrorCode = shared.ErrIceCheckFailed
			_, rep.SuggestedAction = shared.FailureSuggestion(shared.ErrIceCheckFailed)
			a.transition(shared.StateFailed, shared.ErrIceCheckFailed, "ICE connectivity checks failed")
			rep.StateTimeline = a.CurrentTracker().History
			_ = a.sendWS(shared.SignalingMessage{Type: "diagnostic_report", Diagnostic: rep})
			if a.OnDiagnostic != nil {
				a.OnDiagnostic(*rep)
			}
		case webrtc.ICEConnectionStateDisconnected:
			a.transition(shared.StateDisconnected, "", "ICE disconnected")
		}
	})

	return pc, rep, nil
}

func (a *Agent) updatePairStats(pc *webrtc.PeerConnection, rep *shared.DiagnosticReport) {
	stats := pc.GetStats()
	candMap := make(map[string]webrtc.ICECandidateStats)
	for _, s := range stats {
		if cs, ok := s.(webrtc.ICECandidateStats); ok {
			candMap[cs.ID] = cs
		}
	}
	for _, s := range stats {
		pair, ok := s.(webrtc.ICECandidatePairStats)
		if !ok {
			continue
		}
		if pair.Nominated && pair.State == webrtc.StatsICECandidatePairStateSucceeded {
			lc := candMap[pair.LocalCandidateID]
			rc := candMap[pair.RemoteCandidateID]
			a.lastRTTMs.Store(uint64(pair.CurrentRoundTripTime * 100000.0))
			rep.SelectedPair = &shared.CandidatePairResult{
				Local:  shared.CandidateInfo{Protocol: lc.Protocol, Address: lc.IP, Port: int(lc.Port), Type: lc.CandidateType.String()},
				Remote: shared.CandidateInfo{Protocol: rc.Protocol, Address: rc.IP, Port: int(rc.Port), Type: rc.CandidateType.String()},
				State:  string(pair.State), Nominated: true, CurrentRTTMs: pair.CurrentRoundTripTime * 1000.0,
			}
			rep.UdpSendRecvSummary = fmt.Sprintf("P2P %s(%s:%d) <-> %s(%s:%d) RTT=%.1fms",
				lc.CandidateType.String(), lc.IP, lc.Port, rc.CandidateType.String(), rc.IP, rc.Port, pair.CurrentRoundTripTime*1000.0)
			break
		}
	}
}

func (a *Agent) bindDataChannel(dc *webrtc.DataChannel, isHost bool) {
	a.sessMu.Lock()
	a.dc = dc
	a.sessMu.Unlock()
	dc.OnOpen(func() {
		log.Printf("[P2P DataChannel] Control channel open (host=%v)", isHost)
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if !isHost {
			return
		}
		var header struct {
			Type    string `json:"type"`
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			FPS     int    `json:"fps"`
			Bitrate int    `json:"bitrate"`
		}
		if json.Unmarshal(msg.Data, &header) == nil && header.Type == "quality" {
			a.sessMu.Lock()
			st := a.streamer
			a.sessMu.Unlock()
			if st != nil {
				sw, sh := win32.GetScreenSize()
				_ = st.Start(sw, sh, header.Width, header.Height, header.FPS, header.Bitrate)
			}
			return
		}
		win32.HandleInputJSON(msg.Data)
	})
}

func (a *Agent) SendControlJSON(raw []byte) error {
	a.sessMu.Lock()
	dc := a.dc
	a.sessMu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("control datachannel not open")
	}
	return dc.SendText(string(raw))
}

func (a *Agent) readH264Track(track *webrtc.TrackRemote) {
	depacketizer := &codecs.H264Packet{}
	var auBuf bytes.Buffer
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		payload, err := depacketizer.Unmarshal(pkt.Payload)
		if err != nil || len(payload) == 0 {
			continue
		}
		a.bytesThisSec.Add(uint64(len(payload)))
		auBuf.Write(payload)
		if pkt.Marker {
			frame := make([]byte, auBuf.Len())
			copy(frame, auBuf.Bytes())
			auBuf.Reset()
			a.framesThisSec.Add(1)
			if a.OnVideoFrame != nil {
				a.OnVideoFrame(frame)
			}
		}
	}
}

func (a *Agent) DisconnectSession() {
	a.sessMu.Lock()
	st := a.streamer
	pc := a.pc
	peer := a.activePeerID
	sid := a.activeSessionID
	a.streamer = nil
	a.pc = nil
	a.dc = nil
	a.activeRole = ""
	a.activePeerID = ""
	a.activeSessionID = ""
	a.sessMu.Unlock()

	if st != nil {
		st.Stop()
	}
	if pc != nil {
		_ = pc.Close()
	}
	if peer != "" {
		_ = a.sendWS(shared.SignalingMessage{
			Type:           "disconnect_peer",
			SessionID:      sid,
			TargetDeviceID: peer,
		})
	}
	a.transition(shared.StateOnline, "", "Session closed, back online")
}
