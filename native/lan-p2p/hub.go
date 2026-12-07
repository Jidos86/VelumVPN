package main

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"sort"
	"sync"
	"unicode/utf8"

	"github.com/quic-go/quic-go"
)

// Each guest has its own QUIC session. The hub shares one host TAP and floods
// Ethernet frames to the other ports so broadcast and ARP work across the room.
type lanHub struct {
	ctx context.Context
	tap io.ReadWriter
	mu sync.Mutex
	writeMu sync.Mutex
	peers map[netip.Addr]*hubPort
}

type hubPort struct {
	hub *lanHub
	conn *quic.Conn
	frames chan []byte
	ready bool
	name string
	online bool
}

func (p *hubPort) report(presence roomPresence) {
	p.hub.mu.Lock()
	defer p.hub.mu.Unlock()
	p.name = presence.PeerName
	p.online = presence.PeerOnline
}

func (p *hubPort) roster() []byte {
	h := p.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	ips := make([]netip.Addr, 0, len(h.peers))
	for ip, peer := range h.peers {
		if peer != p && peer.ready && peer.online && peer.name != "" {
			ips = append(ips, ip)
		}
	}
	sort.Slice(ips, func(i, j int) bool { return ips[i].Less(ips[j]) })
	wire := make([]byte, 0, len(ips)*69)
	for _, ip := range ips {
		name := h.peers[ip].name
		if len(name) > 64 {
			name = name[:64]
			for !utf8.ValidString(name) {
				name = name[:len(name)-1]
			}
		}
		octets := ip.As4()
		wire = append(wire, octets[:]...)
		wire = append(wire, byte(len(name)))
		wire = append(wire, name...)
	}
	return wire
}

func (h *lanHub) reserve(first netip.Addr, count int, conn *quic.Conn) (netip.Addr, *hubPort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ip, i := first, 0; i < count; ip, i = ip.Next(), i+1 {
		if h.peers[ip] == nil {
			port := &hubPort{hub: h, conn: conn, frames: make(chan []byte, 64)}
			h.peers[ip] = port
			return ip, port
		}
	}
	return netip.Addr{}, nil
}

func (h *lanHub) remove(ip netip.Addr) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.peers, ip)
}

func (h *lanHub) kick(ip netip.Addr) {
	h.mu.Lock()
	port := h.peers[ip]
	h.mu.Unlock()
	if port != nil {
		_ = port.conn.CloseWithError(2, "Host disconnected the guest")
	}
}

func (h *lanHub) flood(source *hubPort, frame []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, port := range h.peers {
		if port == source || !port.ready {
			continue
		}
		select {
		case port.frames <- frame:
		default: // A slow guest must not stall the other room participants.
		}
	}
}

func (h *lanHub) readHost() error {
	frame := make([]byte, maxFrame)
	for {
		n, err := h.tap.Read(frame)
		if err != nil {
			return err
		}
		if n >= 14 {
			h.flood(nil, append([]byte(nil), frame[:n]...))
		}
	}
}

func (p *hubPort) Read(buffer []byte) (int, error) {
	select {
	case frame := <-p.frames:
		if len(frame) > len(buffer) {
			return 0, io.ErrShortBuffer
		}
		return copy(buffer, frame), nil
	case <-p.conn.Context().Done():
		return 0, io.EOF
	case <-p.hub.ctx.Done():
		return 0, p.hub.ctx.Err()
	}
}

func (p *hubPort) Write(frame []byte) (int, error) {
	if len(frame) < 14 {
		return 0, errors.New("invalid room Ethernet frame")
	}
	p.hub.writeMu.Lock()
	err := writeAll(p.hub.tap, frame)
	p.hub.writeMu.Unlock()
	if err != nil {
		return 0, err
	}
	p.hub.flood(p, append([]byte(nil), frame...))
	return len(frame), nil
}
