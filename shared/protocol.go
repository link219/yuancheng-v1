package shared

import (
	"fmt"
	"time"
)

// ConnectionState represents the 11 mandatory connection lifecycle states.
type ConnectionState string

const (
	StateOffline        ConnectionState = "OFFLINE"
	StateOnline         ConnectionState = "ONLINE"
	StateAuthenticating ConnectionState = "AUTHENTICATING"
	StateSignaling      ConnectionState = "SIGNALING"
	StateStunDiscovery  ConnectionState = "STUN_DISCOVERY"
	StateIceGathering   ConnectionState = "ICE_GATHERING"
	StateIceChecking    ConnectionState = "ICE_CHECKING"
	StateP2PConnected   ConnectionState = "P2P_CONNECTED"
	StateStreaming      ConnectionState = "STREAMING"
	StateDisconnected   ConnectionState = "DISCONNECTED"
	StateFailed         ConnectionState = "FAILED"
)

// FailureCode classifies connection failures A through L.
type FailureCode string

const (
	ErrTargetOffline       FailureCode = "A" // 目标设备离线
	ErrAuthFailed          FailureCode = "B" // 账号或设备认证失败
	ErrSignalingFailed     FailureCode = "C" // 信令服务器连接失败
	ErrStunUnavailable     FailureCode = "D" // STUN 服务器不可用
	ErrUdpBlocked          FailureCode = "E" // UDP 被网络或防火墙阻断
	ErrNatTraversalFailed  FailureCode = "F" // NAT 穿透失败
	ErrRouteUnreachable    FailureCode = "G" // IPv4 / IPv6 路由不可达
	ErrIceCheckFailed      FailureCode = "H" // ICE 检查失败
	ErrDtlsFailed          FailureCode = "I" // DTLS 身份验证失败
	ErrMediaNegFailed      FailureCode = "J" // 媒体协商失败
	ErrCapturePermission   FailureCode = "K" // 设备端屏幕采集权限不足
	ErrEncoderInitFailed   FailureCode = "L" // 硬件编码器初始化失败
)

// StateTransition records entry, exit, duration, and any failure code for a state.
type StateTransition struct {
	State      ConnectionState `json:"state"`
	EnteredAt  time.Time       `json:"enteredAt"`
	ExitedAt   *time.Time      `json:"exitedAt,omitempty"`
	DurationMs int64           `json:"durationMs"`
	ErrorCode  FailureCode     `json:"errorCode,omitempty"`
	Detail     string          `json:"detail,omitempty"`
}

// StateTracker tracks the strict 11-state machine with timestamps.
type StateTracker struct {
	Current ConnectionState   `json:"current"`
	History []StateTransition `json:"history"`
}

func NewStateTracker(initial ConnectionState) *StateTracker {
	now := time.Now().UTC()
	return &StateTracker{
		Current: initial,
		History: []StateTransition{
			{State: initial, EnteredAt: now},
		},
	}
}

func (st *StateTracker) Transition(next ConnectionState, errCode FailureCode, detail string) {
	now := time.Now().UTC()
	if len(st.History) > 0 {
		last := &st.History[len(st.History)-1]
		if last.ExitedAt == nil {
			last.ExitedAt = &now
			last.DurationMs = now.Sub(last.EnteredAt).Milliseconds()
		}
	}
	st.Current = next
	st.History = append(st.History, StateTransition{
		State:     next,
		EnteredAt: now,
		ErrorCode: errCode,
		Detail:    detail,
	})
}

// CandidateInfo captures observed ICE candidate details.
type CandidateInfo struct {
	Component   string `json:"component"`
	Protocol    string `json:"protocol"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Type        string `json:"type"` // host, srflx, prflx, relay
	IPVersion   string `json:"ipVersion"` // ipv4, ipv6
	RelatedAddr string `json:"relatedAddr,omitempty"`
	RelatedPort int    `json:"relatedPort,omitempty"`
}

// CandidatePairResult captures ICE connectivity check evidence.
type CandidatePairResult struct {
	Local           CandidateInfo `json:"local"`
	Remote          CandidateInfo `json:"remote"`
	State           string        `json:"state"` // succeeded, failed, in-progress, waiting
	Nominated       bool          `json:"nominated"`
	BytesSent       uint64        `json:"bytesSent"`
	BytesReceived   uint64        `json:"bytesReceived"`
	PacketsSent     uint64        `json:"packetsSent"`
	PacketsReceived uint64        `json:"packetsReceived"`
	CurrentRTTMs    float64       `json:"currentRttMs"`
}

// DiagnosticReport is generated on every connection attempt/failure.
type DiagnosticReport struct {
	SessionID          string                `json:"sessionId"`
	SourceDeviceID     string                `json:"sourceDeviceId"`
	TargetDeviceID     string                `json:"targetDeviceId"`
	DeviceAOnline      bool                  `json:"deviceAOnline"`
	DeviceBOnline      bool                  `json:"deviceBOnline"`
	SignalingConnected bool                  `json:"signalingConnected"`
	StunResult         string                `json:"stunResult"`
	IPv4Candidates     []CandidateInfo       `json:"ipv4Candidates"`
	IPv6Candidates     []CandidateInfo       `json:"ipv6Candidates"`
	HostCandidates     []CandidateInfo       `json:"hostCandidates"`
	SrflxCandidates    []CandidateInfo       `json:"srflxCandidates"`
	CandidatePairs     []CandidatePairResult `json:"candidatePairs"`
	SelectedPair       *CandidatePairResult  `json:"selectedPair,omitempty"`
	UdpSendRecvSummary string                `json:"udpSendRecvSummary"`
	NatObservedBehavior string               `json:"natObservedBehavior"`
	IceFinalState      string                `json:"iceFinalState"`
	DtlsHandshakeState string                `json:"dtlsHandshakeState"`
	MediaViaServer     bool                  `json:"mediaViaServer"` // Must always be false
	FailureTime        *time.Time            `json:"failureTime,omitempty"`
	ErrorCode          FailureCode           `json:"errorCode,omitempty"`
	ObservedEvidence   []string              `json:"observedEvidence"`
	PossibleCauses     []string              `json:"possibleCauses,omitempty"`
	SuggestedAction    string                `json:"suggestedAction,omitempty"`
	StateTimeline      []StateTransition     `json:"stateTimeline"`
}

func FailureSuggestion(code FailureCode) (label string, suggestion string) {
	switch code {
	case ErrTargetOffline:
		return "目标设备离线", "请确认被控电脑已开机、客户端已运行并处于在线状态。"
	case ErrAuthFailed:
		return "账号或设备认证失败", "请检查个人账号密码及设备授权密钥是否已撤销或过期。"
	case ErrSignalingFailed:
		return "信令服务器连接失败", "请检查信令服务器地址、TLS 证书与端口连通性。"
	case ErrStunUnavailable:
		return "STUN 服务器不可用", "请检查服务端 UDP STUN 端口是否已在云防火墙放行。"
	case ErrUdpBlocked:
		return "UDP 被网络或防火墙阻断", "请检查本地/企业防火墙是否禁用了 UDP 出入站。"
	case ErrNatTraversalFailed:
		return "NAT 穿透失败", "双方均处于严格受限 NAT 后且无直连路径；本系统禁用中继，请尝试切换网络（如开启 IPv6 或更换手机/宽带网络）。"
	case ErrRouteUnreachable:
		return "IPv4 / IPv6 路由不可达", "请检查双端是否具备可达的同协议栈网络路由。"
	case ErrIceCheckFailed:
		return "ICE 连通性检查失败", "所有候选地址对连通性探测均未成功，请查看 CandidatePair 明细。"
	case ErrDtlsFailed:
		return "DTLS 身份验证失败", "端到端 DTLS 证书指纹校验未通过，已中止连接。"
	case ErrMediaNegFailed:
		return "媒体协商失败", "SDP Offer/Answer 编解码协商失败。"
	case ErrCapturePermission:
		return "屏幕采集权限不足", "请授予系统屏幕录制/桌面捕获权限。"
	case ErrEncoderInitFailed:
		return "硬件编码器初始化失败", "请检查显卡驱动或切换为软件编码备用模式。"
	default:
		return fmt.Sprintf("未知错误(%s)", code), "请查看完整诊断证据。"
	}
}

// DeviceInfo represents an authorized device bound to the single owner account.
type DeviceInfo struct {
	DeviceID      string    `json:"deviceId"`
	DeviceName    string    `json:"deviceName"`
	DeviceType    string    `json:"deviceType"` // windows, android
	OS            string    `json:"os"`
	Authorized    bool      `json:"authorized"`
	Online        bool      `json:"online"`
	LastSeenAt    time.Time `json:"lastSeenAt"`
	NetworkType   string    `json:"networkType"` // wifi, ethernet, cellular, unknown
	IPv4Available bool      `json:"ipv4Available"`
	IPv6Available bool      `json:"ipv6Available"`
	PublicIP      string    `json:"publicIp,omitempty"` // Exposed ONLY to authorized devices
}

// SignalingMessage is exchanged over TLS WebSocket between devices and SignalingService.
type SignalingMessage struct {
	Type           string            `json:"type"`
	SessionID      string            `json:"sessionId,omitempty"`
	FromDeviceID   string            `json:"fromDeviceId,omitempty"`
	TargetDeviceID string            `json:"targetDeviceId,omitempty"`
	Token          string            `json:"token,omitempty"`
	DeviceSecret   string            `json:"deviceSecret,omitempty"`
	Device         *DeviceInfo       `json:"device,omitempty"`
	Devices        []DeviceInfo      `json:"devices,omitempty"`
	SDP            string            `json:"sdp,omitempty"`
	SDPType        string            `json:"sdpType,omitempty"`
	Candidate      string            `json:"candidate,omitempty"`
	State          ConnectionState   `json:"state,omitempty"`
	ErrorCode      FailureCode       `json:"errorCode,omitempty"`
	Error          string            `json:"error,omitempty"`
	Diagnostic     *DiagnosticReport `json:"diagnostic,omitempty"`
	Timestamp      int64             `json:"timestamp,omitempty"`
}
