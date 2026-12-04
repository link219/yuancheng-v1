package stun

import (
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"sync/atomic"
)

const (
	magicCookie        uint32 = 0x2112A442
	bindingRequest     uint16 = 0x0001
	bindingSuccessResp uint16 = 0x0101
	attrMappedAddr     uint16 = 0x0001
	attrXorMappedAddr  uint16 = 0x0020
	attrSoftware       uint16 = 0x8022
)

// Server implements a lightweight RFC 5389 STUN Binding server for NAT reflexive address discovery.
type Server struct {
	Addr     string
	conn     net.PacketConn
	requests atomic.Uint64
}

func NewServer(addr string) *Server {
	return &Server{Addr: addr}
}

func (s *Server) Start() error {
	pc, err := net.ListenPacket("udp", s.Addr)
	if err != nil {
		return fmt.Errorf("listen stun udp %s: %w", s.Addr, err)
	}
	s.conn = pc
	log.Printf("[STUN] Listening on UDP %s", pc.LocalAddr().String())
	go s.serveLoop()
	return nil
}

func (s *Server) LocalAddr() string {
	if s.conn == nil {
		return s.Addr
	}
	return s.conn.LocalAddr().String()
}

func (s *Server) RequestCount() uint64 {
	return s.requests.Load()
}

func (s *Server) Close() error {
	if s.conn != nil {
		return s.conn.Close()
	}
	return nil
}

func (s *Server) serveLoop() {
	buf := make([]byte, 1500)
	for {
		n, addr, err := s.conn.ReadFrom(buf)
		if err != nil {
			return
		}
		if n < 20 {
			continue
		}
		msgType := binary.BigEndian.Uint16(buf[0:2])
		cookie := binary.BigEndian.Uint32(buf[4:8])
		if msgType != bindingRequest || cookie != magicCookie {
			continue
		}
		udpAddr, ok := addr.(*net.UDPAddr)
		if !ok {
			continue
		}
		s.requests.Add(1)
		txID := buf[8:20]
		resp := buildBindingResponse(txID, udpAddr)
		_, _ = s.conn.WriteTo(resp, addr)
	}
}

func buildBindingResponse(txID []byte, addr *net.UDPAddr) []byte {
	ip4 := addr.IP.To4()
	var attrs []byte

	// XOR-MAPPED-ADDRESS (0x0020)
	attrs = append(attrs, buildXorMappedAttr(ip4, addr.IP, addr.Port, txID)...)
	// MAPPED-ADDRESS (0x0001)
	attrs = append(attrs, buildMappedAttr(ip4, addr.IP, addr.Port)...)
	// SOFTWARE (0x8022)
	sw := []byte("YuanCheng-STUN/1.0")
	attrs = append(attrs, buildPaddingAttr(attrSoftware, sw)...)

	resp := make([]byte, 20+len(attrs))
	binary.BigEndian.PutUint16(resp[0:2], bindingSuccessResp)
	binary.BigEndian.PutUint16(resp[2:4], uint16(len(attrs)))
	binary.BigEndian.PutUint32(resp[4:8], magicCookie)
	copy(resp[8:20], txID)
	copy(resp[20:], attrs)
	return resp
}

func buildXorMappedAttr(ip4 net.IP, ip16 net.IP, port int, txID []byte) []byte {
	xorPort := uint16(port) ^ uint16(magicCookie>>16)
	if ip4 != nil {
		out := make([]byte, 12)
		binary.BigEndian.PutUint16(out[0:2], attrXorMappedAddr)
		binary.BigEndian.PutUint16(out[2:4], 8)
		out[4] = 0
		out[5] = 0x01 // IPv4
		binary.BigEndian.PutUint16(out[6:8], xorPort)
		cookieBytes := make([]byte, 4)
		binary.BigEndian.PutUint32(cookieBytes, magicCookie)
		for i := 0; i < 4; i++ {
			out[8+i] = ip4[i] ^ cookieBytes[i]
		}
		return out
	}
	ip := ip16.To16()
	out := make([]byte, 24)
	binary.BigEndian.PutUint16(out[0:2], attrXorMappedAddr)
	binary.BigEndian.PutUint16(out[2:4], 20)
	out[4] = 0
	out[5] = 0x02 // IPv6
	binary.BigEndian.PutUint16(out[6:8], xorPort)
	mask := make([]byte, 16)
	binary.BigEndian.PutUint32(mask[0:4], magicCookie)
	copy(mask[4:16], txID)
	for i := 0; i < 16; i++ {
		out[8+i] = ip[i] ^ mask[i]
	}
	return out
}

func buildMappedAttr(ip4 net.IP, ip16 net.IP, port int) []byte {
	if ip4 != nil {
		out := make([]byte, 12)
		binary.BigEndian.PutUint16(out[0:2], attrMappedAddr)
		binary.BigEndian.PutUint16(out[2:4], 8)
		out[4] = 0
		out[5] = 0x01
		binary.BigEndian.PutUint16(out[6:8], uint16(port))
		copy(out[8:12], ip4)
		return out
	}
	ip := ip16.To16()
	out := make([]byte, 24)
	binary.BigEndian.PutUint16(out[0:2], attrMappedAddr)
	binary.BigEndian.PutUint16(out[2:4], 20)
	out[4] = 0
	out[5] = 0x02
	binary.BigEndian.PutUint16(out[6:8], uint16(port))
	copy(out[8:24], ip)
	return out
}

func buildPaddingAttr(attrType uint16, val []byte) []byte {
	padded := len(val)
	if padded%4 != 0 {
		padded += 4 - (padded % 4)
	}
	out := make([]byte, 4+padded)
	binary.BigEndian.PutUint16(out[0:2], attrType)
	binary.BigEndian.PutUint16(out[2:4], uint16(len(val)))
	copy(out[4:], val)
	return out
}
