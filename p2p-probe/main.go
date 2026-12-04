package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"yuancheng/v1/shared"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

type LocalIdentity struct {
	DeviceID     string `json:"deviceId"`
	DeviceSecret string `json:"deviceSecret"`
	DeviceName   string `json:"deviceName"`
}

func loadOrCreateIdentity(path, customID, customName string) (*LocalIdentity, error) {
	if data, err := os.ReadFile(path); err == nil {
		var id LocalIdentity
		if json.Unmarshal(data, &id) == nil && id.DeviceID != "" && id.DeviceSecret != "" {
			if customName != "" {
				id.DeviceName = customName
			}
			return &id, nil
		}
	}
	idBytes := make([]byte, 8)
	secBytes := make([]byte, 24)
	_, _ = rand.Read(idBytes)
	_, _ = rand.Read(secBytes)
	host, _ := os.Hostname()
	if customName == "" {
		customName = host
	}
	devID := customID
	if devID == "" {
		devID = "dev-" + hex.EncodeToString(idBytes)
	}
	id := &LocalIdentity{
		DeviceID:     devID,
		DeviceSecret: hex.EncodeToString(secBytes),
		DeviceName:   customName,
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	raw, _ := json.MarshalIndent(id, "", "  ")
	_ = os.WriteFile(path, raw, 0o600)
	return id, nil
}

func detectNetworkCapabilities() (netType string, ipv4 bool, ipv6 bool) {
	netType = "ethernet"
	ifaces, err := net.Interfaces()
	if err != nil {
		return "unknown", false, false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(iface.Name)
		if strings.Contains(lower, "wi-fi") || strings.Contains(lower, "wlan") {
			netType = "wifi"
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ipNet.IP.To4() != nil {
				ipv4 = true
			} else if ipNet.IP.To16() != nil && !ipNet.IP.IsLinkLocalUnicast() {
				ipv6 = true
			}
		}
	}
	return netType, ipv4, ipv6
}

func login(serverHTTP, username, password string) (token string, stunAddr string, err error) {
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	resp, err := http.Post(strings.TrimRight(serverHTTP, "/")+"/api/login", "application/json", bytes.NewReader(body))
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
		return "", "", fmt.Errorf("login failed (%d): %s", resp.StatusCode, res.Error)
	}
	return res.Token, res.StunAddr, nil
}

func toWSURL(httpURL string) string {
	u := strings.TrimRight(httpURL, "/")
	if strings.HasPrefix(u, "https://") {
		return "wss://" + strings.TrimPrefix(u, "https://") + "/ws"
	}
	return "ws://" + strings.TrimPrefix(u, "http://") + "/ws"
}

func classifyCandidate(c webrtc.ICECandidate) shared.CandidateInfo {
	ipVer := "ipv4"
	if ip := net.ParseIP(c.Address); ip != nil && ip.To4() == nil {
		ipVer = "ipv6"
	}
	return shared.CandidateInfo{
		Component:   fmt.Sprintf("%d", c.Component),
		Protocol:    c.Protocol.String(),
		Address:     c.Address,
		Port:        int(c.Port),
		Type:        c.Typ.String(),
		IPVersion:   ipVer,
		RelatedAddr: c.RelatedAddress,
		RelatedPort: int(c.RelatedPort),
	}
}

func buildPeerConnection(stunURL string) (*webrtc.PeerConnection, error) {
	// Strictly STUN only — NO TURN servers permitted
	cfg := webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{
			{URLs: []string{stunURL}},
		},
		ICETransportPolicy: webrtc.ICETransportPolicyAll,
	}
	return webrtc.NewPeerConnection(cfg)
}

func collectDiagnostics(pc *webrtc.PeerConnection, report *shared.DiagnosticReport) {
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
		lc := candMap[pair.LocalCandidateID]
		rc := candMap[pair.RemoteCandidateID]
		ipVerL := "ipv4"
		if ip := net.ParseIP(lc.IP); ip != nil && ip.To4() == nil {
			ipVerL = "ipv6"
		}
		ipVerR := "ipv4"
		if ip := net.ParseIP(rc.IP); ip != nil && ip.To4() == nil {
			ipVerR = "ipv6"
		}
		res := shared.CandidatePairResult{
			Local: shared.CandidateInfo{
				Protocol:  lc.Protocol,
				Address:   lc.IP,
				Port:      int(lc.Port),
				Type:      lc.CandidateType.String(),
				IPVersion: ipVerL,
			},
			Remote: shared.CandidateInfo{
				Protocol:  rc.Protocol,
				Address:   rc.IP,
				Port:      int(rc.Port),
				Type:      rc.CandidateType.String(),
				IPVersion: ipVerR,
			},
			State:           string(pair.State),
			Nominated:       pair.Nominated,
			BytesSent:       pair.BytesSent,
			BytesReceived:   pair.BytesReceived,
			PacketsSent:     uint64(pair.PacketsSent),
			PacketsReceived: uint64(pair.PacketsReceived),
			CurrentRTTMs:    pair.CurrentRoundTripTime * 1000.0,
		}
		report.CandidatePairs = append(report.CandidatePairs, res)
		if pair.Nominated && pair.State == webrtc.StatsICECandidatePairStateSucceeded {
			cp := res
			report.SelectedPair = &cp
		}
	}
	if report.SelectedPair != nil {
		report.UdpSendRecvSummary = fmt.Sprintf(
			"Selected %s(%s:%d) <-> %s(%s:%d) | sent=%d pkts (%d B), recv=%d pkts (%d B), RTT=%.2fms",
			report.SelectedPair.Local.Type, report.SelectedPair.Local.Address, report.SelectedPair.Local.Port,
			report.SelectedPair.Remote.Type, report.SelectedPair.Remote.Address, report.SelectedPair.Remote.Port,
			report.SelectedPair.PacketsSent, report.SelectedPair.BytesSent,
			report.SelectedPair.PacketsReceived, report.SelectedPair.BytesReceived,
			report.SelectedPair.CurrentRTTMs,
		)
	}
}

func main() {
	serverURL := flag.String("server", "http://127.0.0.1:8443", "Signaling server HTTP/HTTPS URL")
	username := flag.String("user", "owner", "Account username")
	password := flag.String("password", "YuanCheng2026!", "Account password")
	mode := flag.String("mode", "responder", "responder or initiator")
	targetID := flag.String("target", "", "Target device ID (for initiator mode)")
	idFile := flag.String("id-file", "./device_identity.json", "Path to device identity JSON")
	deviceIDFlag := flag.String("device-id", "", "Optional fixed device ID")
	deviceNameFlag := flag.String("name", "", "Optional device display name")
	stunOverride := flag.String("stun", "", "Optional override STUN URL")
	flag.Parse()

	tracker := shared.NewStateTracker(shared.StateOffline)
	identity, err := loadOrCreateIdentity(*idFile, *deviceIDFlag, *deviceNameFlag)
	if err != nil {
		log.Fatalf("identity: %v", err)
	}

	tracker.Transition(shared.StateAuthenticating, "", "Logging into signaling server")
	token, stunURL, err := login(*serverURL, *username, *password)
	if err != nil {
		tracker.Transition(shared.StateFailed, shared.ErrAuthFailed, err.Error())
		log.Fatalf("auth failed: %v", err)
	}
	if *stunOverride != "" {
		stunURL = *stunOverride
	}

	tracker.Transition(shared.StateSignaling, "", "Connecting WebSocket signaling")
	wsConn, _, err := websocket.DefaultDialer.Dial(toWSURL(*serverURL), nil)
	if err != nil {
		tracker.Transition(shared.StateFailed, shared.ErrSignalingFailed, err.Error())
		log.Fatalf("ws dial failed: %v", err)
	}
	defer wsConn.Close()

	var wsMu sync.Mutex
	sendWS := func(m shared.SignalingMessage) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		return wsConn.WriteJSON(m)
	}

	netType, hasV4, hasV6 := detectNetworkCapabilities()
	devInfo := &shared.DeviceInfo{
		DeviceID:      identity.DeviceID,
		DeviceName:    identity.DeviceName,
		DeviceType:    "windows",
		OS:            runtime.GOOS + "/" + runtime.GOARCH,
		NetworkType:   netType,
		IPv4Available: hasV4,
		IPv6Available: hasV6,
	}

	if err := sendWS(shared.SignalingMessage{
		Type:         "auth",
		Token:        token,
		DeviceSecret: identity.DeviceSecret,
		Device:       devInfo,
	}); err != nil {
		log.Fatalf("send auth: %v", err)
	}

	// Heartbeat goroutine
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			nt, v4, v6 := detectNetworkCapabilities()
			_ = sendWS(shared.SignalingMessage{
				Type: "heartbeat",
				Device: &shared.DeviceInfo{
					DeviceID:      identity.DeviceID,
					NetworkType:   nt,
					IPv4Available: v4,
					IPv6Available: v6,
				},
			})
		}
	}()

	var currentPC *webrtc.PeerConnection
	var pcMu sync.Mutex
	var remoteCandQueue []webrtc.ICECandidateInit
	var remoteDescSet bool

	startPeerSession := func(sessionID, peerID string, isInitiator bool) {
		pcMu.Lock()
		if currentPC != nil {
			_ = currentPC.Close()
		}
		remoteCandQueue = nil
		remoteDescSet = false

		tracker.Transition(shared.StateStunDiscovery, "", "Using STUN "+stunURL)
		rep := &shared.DiagnosticReport{
			SessionID:          sessionID,
			SourceDeviceID:     identity.DeviceID,
			TargetDeviceID:     peerID,
			DeviceAOnline:      true,
			DeviceBOnline:      true,
			SignalingConnected: true,
			StunResult:         "configured:" + stunURL,
			MediaViaServer:     false,
		}

		pc, err := buildPeerConnection(stunURL)
		if err != nil {
			pcMu.Unlock()
			tracker.Transition(shared.StateFailed, shared.ErrMediaNegFailed, err.Error())
			return
		}
		currentPC = pc
		pcMu.Unlock()

		tracker.Transition(shared.StateIceGathering, "", "Gathering host & srflx candidates")

		pc.OnICECandidate(func(c *webrtc.ICECandidate) {
			if c == nil {
				return
			}
			ci := classifyCandidate(*c)
			pcMu.Lock()
			if ci.IPVersion == "ipv4" {
				rep.IPv4Candidates = append(rep.IPv4Candidates, ci)
			} else {
				rep.IPv6Candidates = append(rep.IPv6Candidates, ci)
			}
			if ci.Type == "host" {
				rep.HostCandidates = append(rep.HostCandidates, ci)
			} else if ci.Type == "srflx" {
				rep.SrflxCandidates = append(rep.SrflxCandidates, ci)
				rep.StunResult = fmt.Sprintf("ok (%s:%d)", ci.Address, ci.Port)
			}
			pcMu.Unlock()

			initJSON, _ := json.Marshal(c.ToJSON())
			_ = sendWS(shared.SignalingMessage{
				Type:           "ice_candidate",
				SessionID:      sessionID,
				TargetDeviceID: peerID,
				Candidate:      string(initJSON),
			})
		})

		pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
			log.Printf("[ICE] State -> %s", state.String())
			rep.IceFinalState = state.String()
			switch state {
			case webrtc.ICEConnectionStateChecking:
				tracker.Transition(shared.StateIceChecking, "", "Running ICE connectivity checks")
			case webrtc.ICEConnectionStateConnected, webrtc.ICEConnectionStateCompleted:
				collectDiagnostics(pc, rep)
				if rep.SelectedPair != nil && (rep.SelectedPair.Local.Type == "relay" || rep.SelectedPair.Remote.Type == "relay") {
					now := time.Now().UTC()
					rep.FailureTime = &now
					rep.ErrorCode = shared.ErrNatTraversalFailed
					rep.ObservedEvidence = append(rep.ObservedEvidence, "Selected candidate pair used relay; relay is strictly forbidden.")
					tracker.Transition(shared.StateFailed, shared.ErrNatTraversalFailed, "Relay forbidden")
					_ = pc.Close()
					return
				}
				tracker.Transition(shared.StateP2PConnected, "", rep.UdpSendRecvSummary)
			case webrtc.ICEConnectionStateFailed:
				collectDiagnostics(pc, rep)
				now := time.Now().UTC()
				rep.FailureTime = &now
				if len(rep.SrflxCandidates) == 0 {
					rep.ErrorCode = shared.ErrStunUnavailable
					rep.ObservedEvidence = append(rep.ObservedEvidence, "No srflx candidates gathered from STUN "+stunURL)
					rep.PossibleCauses = []string{"STUN UDP port blocked or unreachable"}
				} else {
					rep.ErrorCode = shared.ErrIceCheckFailed
					rep.ObservedEvidence = append(rep.ObservedEvidence, fmt.Sprintf("Gathered %d host and %d srflx candidates, but 0 candidate pairs succeeded.", len(rep.HostCandidates), len(rep.SrflxCandidates)))
					rep.PossibleCauses = []string{"Symmetric NAT port allocation or peer UDP firewall"}
				}
				_, rep.SuggestedAction = shared.FailureSuggestion(rep.ErrorCode)
				tracker.Transition(shared.StateFailed, rep.ErrorCode, "ICE connectivity checks failed")
				rep.StateTimeline = tracker.History
				_ = sendWS(shared.SignalingMessage{Type: "diagnostic_report", Diagnostic: rep})
				out, _ := json.MarshalIndent(rep, "", "  ")
				log.Printf("[Diagnostic Report]\n%s", string(out))
			case webrtc.ICEConnectionStateDisconnected:
				tracker.Transition(shared.StateDisconnected, "", "ICE disconnected")
			}
		})

		pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			log.Printf("[DTLS/Peer] State -> %s", state.String())
			rep.DtlsHandshakeState = state.String()
			if state == webrtc.PeerConnectionStateFailed {
				now := time.Now().UTC()
				rep.FailureTime = &now
				rep.ErrorCode = shared.ErrDtlsFailed
				rep.ObservedEvidence = append(rep.ObservedEvidence, "DTLS/PeerConnection entered failed state")
				_, rep.SuggestedAction = shared.FailureSuggestion(shared.ErrDtlsFailed)
				tracker.Transition(shared.StateFailed, shared.ErrDtlsFailed, "DTLS handshake failed")
			}
		})

		setupDataChannel := func(dc *webrtc.DataChannel) {
			dc.OnOpen(func() {
				tracker.Transition(shared.StateStreaming, "", "P2P DataChannel open (zero server relay)")
				log.Printf("[P2P] DataChannel OPEN! Direct P2P verified.")
				if isInitiator {
					go func() {
						for i := 1; i <= 5; i++ {
							payload := fmt.Sprintf("P2P_PROBE_PKT_%d_%d", i, time.Now().UnixMilli())
							_ = dc.SendText(payload)
							time.Sleep(300 * time.Millisecond)
						}
					}()
				}
			})
			dc.OnMessage(func(msg webrtc.DataChannelMessage) {
				text := string(msg.Data)
				log.Printf("[P2P DataChannel Recv] %s", text)
				if !isInitiator && strings.HasPrefix(text, "P2P_PROBE_PKT_") {
					_ = dc.SendText("ECHO_" + text)
				}
				if isInitiator && strings.HasPrefix(text, "ECHO_P2P_PROBE_PKT_5_") {
					collectDiagnostics(pc, rep)
					rep.StateTimeline = tracker.History
					_ = sendWS(shared.SignalingMessage{Type: "diagnostic_report", Diagnostic: rep})
					out, _ := json.MarshalIndent(rep, "", "  ")
					log.Printf("[P0 VERIFIED REPORT]\n%s", string(out))
				}
			})
		}

		if isInitiator {
			dc, err := pc.CreateDataChannel("p2p-probe", nil)
			if err != nil {
				log.Fatalf("create dc: %v", err)
			}
			setupDataChannel(dc)

			offer, err := pc.CreateOffer(nil)
			if err != nil {
				log.Fatalf("create offer: %v", err)
			}
			if err := pc.SetLocalDescription(offer); err != nil {
				log.Fatalf("set local offer: %v", err)
			}
			_ = sendWS(shared.SignalingMessage{
				Type:           "sdp_offer",
				SessionID:      sessionID,
				TargetDeviceID: peerID,
				SDP:            offer.SDP,
				SDPType:        offer.Type.String(),
			})
		} else {
			pc.OnDataChannel(setupDataChannel)
		}
	}

	// Main signaling read loop
	for {
		_, raw, err := wsConn.ReadMessage()
		if err != nil {
			log.Fatalf("ws read: %v", err)
		}
		var msg shared.SignalingMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case "auth_ok":
			tracker.Transition(shared.StateOnline, "", "Authenticated & online")
			log.Printf("[Online] DeviceID=%s Name=%s (devices=%d)", identity.DeviceID, identity.DeviceName, len(msg.Devices))
			if *mode == "initiator" {
				if *targetID == "" {
					log.Fatalf("initiator mode requires -target <deviceId>")
				}
				sid := fmt.Sprintf("sess-%d", time.Now().UnixNano())
				startPeerSession(sid, *targetID, true)
			}

		case "auth_error", "connect_error":
			tracker.Transition(shared.StateFailed, msg.ErrorCode, msg.Error)
			log.Fatalf("[%s] %s: %s", msg.Type, msg.ErrorCode, msg.Error)

		case "sdp_offer":
			if *mode == "responder" {
				startPeerSession(msg.SessionID, msg.FromDeviceID, false)
				pcMu.Lock()
				pc := currentPC
				pcMu.Unlock()
				if pc != nil {
					_ = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: msg.SDP})
					pcMu.Lock()
					remoteDescSet = true
					for _, c := range remoteCandQueue {
						_ = pc.AddICECandidate(c)
					}
					remoteCandQueue = nil
					pcMu.Unlock()

					ans, err := pc.CreateAnswer(nil)
					if err == nil {
						_ = pc.SetLocalDescription(ans)
						_ = sendWS(shared.SignalingMessage{
							Type:           "sdp_answer",
							SessionID:      msg.SessionID,
							TargetDeviceID: msg.FromDeviceID,
							SDP:            ans.SDP,
							SDPType:        ans.Type.String(),
						})
					}
				}
			}

		case "sdp_answer":
			pcMu.Lock()
			pc := currentPC
			pcMu.Unlock()
			if pc != nil {
				_ = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: msg.SDP})
				pcMu.Lock()
				remoteDescSet = true
				for _, c := range remoteCandQueue {
					_ = pc.AddICECandidate(c)
				}
				remoteCandQueue = nil
				pcMu.Unlock()
			}

		case "ice_candidate":
			var ci webrtc.ICECandidateInit
			if json.Unmarshal([]byte(msg.Candidate), &ci) == nil {
				pcMu.Lock()
				if currentPC != nil && remoteDescSet {
					_ = currentPC.AddICECandidate(ci)
				} else {
					remoteCandQueue = append(remoteCandQueue, ci)
				}
				pcMu.Unlock()
			}
		}
	}
}
