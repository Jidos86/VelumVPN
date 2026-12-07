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

// Each guest has its own QUIC session. The hub learns Ethernet addresses and
// forwards broadcasts, multicast, and traffic to destinations not yet learned.
type lanHub struct {
	ctx     context.Context
	tap     io.ReadWriter
	mu      sync.Mutex
	writeMu sync.Mutex
	peers   map[netip.Addr]*hubPort
	macs    map[[6]byte]*hubPort
}

type hubPort struct {
	hub    *lanHub
	conn   *quic.Conn
	frames chan []byte
	ready  bool
	name   string
	online bool
}

func (p *hubPort) report(presence roomPresence) {
	p.hub.mu.Lock()
	defer p.hub.mu.Unlock()
	p.name = presence.PeerName
	p.online = presence.PeerOnline
}

func (p *hubPort) roster() [][]byte {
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
	const membersPerPart = 10
	parts := make([][]byte, 1, (maxRoomSlots+membersPerPart-1)/membersPerPart)
	for index, ip := range ips {
		if index > 0 && index%membersPerPart == 0 {
			parts = append(parts, nil)
		}
		name := h.peers[ip].name
		if len(name) > 64 {
			name = name[:64]
			for !utf8.ValidString(name) {
				name = name[:len(name)-1]
			}
		}
		octets := ip.As4()
		part := len(parts) - 1
		parts[part] = append(parts[part], octets[:]...)
		parts[part] = append(parts[part], byte(len(name)))
		parts[part] = append(parts[part], name...)
	}
	return parts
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
	port := h.peers[ip]
	for mac, learned := range h.macs {
		if learned == port {
			delete(h.macs, mac)
		}
	}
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

// forward queues guest copies and tells the caller whether to deliver to the host TAP.
func (h *lanHub) forward(source *hubPort, frame []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.macs == nil {
		h.macs = make(map[[6]byte]*hubPort)
	}
	destination := [6]byte(frame[:6])
	sender := [6]byte(frame[6:12])
	if sender[0]&1 == 0 {
		if _, known := h.macs[sender]; known || len(h.macs) < 1024 {
			h.macs[sender] = source
		}
	}
	queue := func(port *hubPort) {
		if port == source || !port.ready {
			return
		}
		select {
		case port.frames <- frame:
		default: // A slow guest must not stall the other room participants.
		}
	}
	if destination[0]&1 == 0 {
		if port, known := h.macs[destination]; known {
			if port == nil {
				return source != nil
			}
			queue(port)
			return false
		}
	}
	for _, port := range h.peers {
		queue(port)
	}
	return source != nil
}

func (h *lanHub) readHost() error {
	frame := make([]byte, maxFrame)
	for {
		n, err := h.tap.Read(frame)
		if err != nil {
			return err
		}
		if n >= 14 {
			h.forward(nil, append([]byte(nil), frame[:n]...))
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
	if p.hub.forward(p, append([]byte(nil), frame...)) {
		p.hub.writeMu.Lock()
		err := writeAll(p.hub.tap, frame)
		p.hub.writeMu.Unlock()
		if err != nil {
			return 0, err
		}
	}
	return len(frame), nil
}
