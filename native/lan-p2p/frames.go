package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/quic-go/quic-go"
)

const maxFrame = 2048
const fragmentSize = 1000
const fragmentHeader = 6
const controlMagic uint32 = 0x564c414e // VLAN

const (
	controlPing byte = iota + 1
	controlPong
	controlName
	controlRoster
)

type peerIdentity struct {
	Version    int    `json:"version"`
	Name       string `json:"name"`
	RoomName   string `json:"roomName,omitempty"`
	AssignedIP string `json:"assignedIp,omitempty"`
	Slots      int    `json:"slots,omitempty"`
}

type roomPresence struct {
	RoomName   string   `json:"roomName,omitempty"`
	LocalName  string   `json:"localName"`
	LocalRole  string   `json:"localRole"`
	LocalIP    string   `json:"localIp"`
	PeerName   string   `json:"peerName"`
	PeerRole   string   `json:"peerRole"`
	PeerIP     string   `json:"peerIp"`
	PeerOnline bool     `json:"peerOnline"`
	RTTMs      *float64 `json:"rttMs"`
	Slots      int      `json:"slots"`
}

func quicConfig() *quic.Config {
	return &quic.Config{
		EnableDatagrams:       true,
		MaxIncomingStreams:    3,
		MaxIncomingUniStreams: -1,
		KeepAlivePeriod:       10 * time.Second,
	}
}

func signalGuestReady(ctx context.Context, conn *quic.Conn, host bool) error {
	wait, cancel := context.WithTimeout(ctx, 48*time.Second)
	defer cancel()
	if host {
		stream, err := conn.AcceptStream(wait)
		if err != nil {
			return err
		}
		defer stream.CancelRead(0)
		defer stream.Close()
		if deadline, ok := wait.Deadline(); ok {
			_ = stream.SetReadDeadline(deadline)
		}
		var ready [1]byte
		if _, err := io.ReadFull(stream, ready[:]); err != nil {
			return err
		}
		if ready[0] != 1 {
			return errors.New("guest adapter was not ready")
		}
		return nil
	}
	stream, err := conn.OpenStreamSync(wait)
	if err != nil {
		return err
	}
	defer stream.Close()
	defer stream.CancelRead(0)
	if deadline, ok := wait.Deadline(); ok {
		_ = stream.SetWriteDeadline(deadline)
	}
	return writeAll(stream, []byte{1})
}

func authenticatePeer(ctx context.Context, conn *quic.Conn, invite invitation, host bool) error {
	if !conn.ConnectionState().SupportsDatagrams.Remote {
		return errors.New("peer does not support QUIC datagrams")
	}
	auth, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var stream *quic.Stream
	var err error
	if host {
		stream, err = conn.AcceptStream(auth)
	} else {
		stream, err = conn.OpenStreamSync(auth)
	}
	if err != nil {
		return err
	}
	defer stream.Close()
	defer stream.CancelRead(0)
	return authenticate(stream, invite, host)
}

func exchangePeerIdentity(ctx context.Context, conn *quic.Conn, host bool, identity peerIdentity) (peerIdentity, error) {
	identityCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var stream *quic.Stream
	var err error
	if host {
		stream, err = conn.AcceptStream(identityCtx)
	} else {
		stream, err = conn.OpenStreamSync(identityCtx)
	}
	if err != nil {
		return peerIdentity{}, err
	}
	defer stream.Close()
	defer stream.CancelRead(0)
	if err := stream.SetDeadline(time.Now().Add(6 * time.Second)); err != nil {
		return peerIdentity{}, err
	}
	identity.Version = 3
	local, err := json.Marshal(identity)
	if err != nil {
		return peerIdentity{}, err
	}
	if err := writeAll(stream, append(local, '\n')); err != nil {
		return peerIdentity{}, err
	}
	line, err := bufio.NewReader(io.LimitReader(stream, 1024)).ReadBytes('\n')
	if err != nil {
		return peerIdentity{}, err
	}
	var remote peerIdentity
	if err := json.Unmarshal(line, &remote); err != nil || remote.Version != 3 {
		return peerIdentity{}, errors.New("peer information uses an incompatible protocol")
	}
	remote.Name = sanitizePeerName(remote.Name)
	if remote.Name == "" {
		return peerIdentity{}, errors.New("peer sent an empty device name")
	}
	remote.RoomName = sanitizePeerName(remote.RoomName)
	return remote, nil
}

func sanitizePeerName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	runes := []rune(name)
	if len(runes) > 64 {
		name = string(runes[:64])
	}
	return name
}

func sendFrame(conn *quic.Conn, id uint32, frame []byte) error {
	if len(frame) < 14 || len(frame) > maxFrame {
		return errors.New("invalid Ethernet frame size")
	}
	count := (len(frame) + fragmentSize - 1) / fragmentSize
	for index := range count {
		payload := frame[index*fragmentSize : min((index+1)*fragmentSize, len(frame))]
		packet := make([]byte, fragmentHeader+len(payload))
		binary.BigEndian.PutUint32(packet, id)
		packet[4], packet[5] = byte(index), byte(count)
		copy(packet[fragmentHeader:], payload)
		if err := conn.SendDatagram(packet); err != nil {
			return err
		}
	}
	return nil
}

func controlDatagram(kind byte, sequence uint64) []byte {
	packet := make([]byte, 14)
	binary.BigEndian.PutUint32(packet[:4], controlMagic)
	packet[4] = kind
	packet[5] = 0 // Frame fragments always have a non-zero fragment count.
	binary.BigEndian.PutUint64(packet[6:], sequence)
	return packet
}

func parseControlDatagram(packet []byte) (byte, uint64, bool) {
	if len(packet) != 14 || binary.BigEndian.Uint32(packet[:4]) != controlMagic || packet[5] != 0 {
		return 0, 0, false
	}
	kind := packet[4]
	if kind != controlPing && kind != controlPong {
		return 0, 0, false
	}
	return kind, binary.BigEndian.Uint64(packet[6:]), true
}

type incompleteFrame struct {
	start time.Time
	mask  uint8
	count int
	size  int
	frame [maxFrame]byte
}

type reassembler map[uint32]*incompleteFrame

func (pending reassembler) add(packet []byte, now time.Time) []byte {
	if len(packet) <= fragmentHeader {
		return nil
	}
	id := binary.BigEndian.Uint32(packet)
	index, count := int(packet[4]), int(packet[5])
	data := packet[fragmentHeader:]
	if count < 1 || count > (maxFrame+fragmentSize-1)/fragmentSize || index >= count ||
		len(data) > fragmentSize || (index < count-1 && len(data) != fragmentSize) ||
		index*fragmentSize+len(data) > maxFrame {
		return nil
	}
	if count == 1 {
		if len(data) < 14 {
			return nil
		}
		return data
	}
	for id, entry := range pending {
		if now.Sub(entry.start) > time.Second {
			delete(pending, id)
		}
	}
	entry := pending[id]
	if entry == nil {
		if len(pending) >= 64 {
			return nil
		}
		entry = &incompleteFrame{start: now, count: count}
		pending[id] = entry
	}
	bit := uint8(1 << index)
	if entry.count != count || entry.mask&bit != 0 {
		return nil
	}
	copy(entry.frame[index*fragmentSize:], data)
	entry.mask |= bit
	if index == count-1 {
		entry.size = index*fragmentSize + len(data)
	}
	if entry.mask != uint8(1<<count)-1 {
		return nil
	}
	delete(pending, id)
	return entry.frame[:entry.size]
}

func bridge(ctx context.Context, tap io.ReadWriter, conn *quic.Conn, presence roomPresence, localName func() string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		frame := make([]byte, maxFrame)
		for id := uint32(0); ; id++ {
			n, err := tap.Read(frame)
			if err == nil {
				err = sendFrame(conn, id, frame[:n])
			}
			if err != nil {
				done <- err
				cancel()
				return
			}
		}
	}()
	pending := make(reassembler)
	pendingPings := make(map[uint64]time.Time)
	var pingSequence uint64
	var peerNameSequence uint64
	var rosterSequence uint64
	var rosterParts [13][]byte
	var rosterMask uint16
	var rosterCount int
	lastRoster := ""
	hostPort, _ := tap.(*hubPort)
	lastPing := time.Time{}
	lastPeerPacket := time.Now()
	peerOnline := true
	var rttMs *float64
	emitPresence := func() {
		presence.PeerOnline = peerOnline
		presence.RTTMs = rttMs
		if hostPort != nil {
			hostPort.report(presence)
		}
		data, err := json.Marshal(presence)
		if err == nil {
			fmt.Println("Room status:", string(data))
		}
	}
	emitPresence()
	for {
		receiveCtx, stopReceive := context.WithTimeout(ctx, 500*time.Millisecond)
		packet, err := conn.ReceiveDatagram(receiveCtx)
		stopReceive()
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				select {
				case tapErr := <-done:
					return tapErr
				default:
				}
			} else {
				select {
				case err := <-done:
					return err
				default:
					return err
				}
			}
		} else if kind, sequence, ok := parseControlDatagram(packet); ok {
			now := time.Now()
			lastPeerPacket = now
			if !peerOnline {
				peerOnline = true
				emitPresence()
			}
			if kind == controlPing {
				if err := conn.SendDatagram(controlDatagram(controlPong, sequence)); err != nil {
					return err
				}
			} else if sent, exists := pendingPings[sequence]; exists {
				delete(pendingPings, sequence)
				measured := float64(now.Sub(sent)) / float64(time.Millisecond)
				rttMs = &measured
				emitPresence()
			}
		} else if len(packet) > 14 && len(packet) <= 270 &&
			binary.BigEndian.Uint32(packet[:4]) == controlMagic && packet[4] == controlName && packet[5] == 0 {
			sequence := binary.BigEndian.Uint64(packet[6:14])
			if sequence > peerNameSequence {
				peerNameSequence = sequence
				if name := sanitizePeerName(string(packet[14:])); name != "" && name != presence.PeerName {
					presence.PeerName = name
					emitPresence()
				}
			}
		} else if presence.LocalRole == "guest" && len(packet) >= 16 && len(packet) <= 706 &&
			binary.BigEndian.Uint32(packet[:4]) == controlMagic && packet[4] == controlRoster && packet[5] == 0 {
			sequence := binary.BigEndian.Uint64(packet[6:14])
			index, count := int(packet[14]), int(packet[15])
			if count > 0 && count <= len(rosterParts) && index < count && sequence >= rosterSequence {
				if sequence > rosterSequence {
					rosterSequence, rosterCount, rosterMask = sequence, count, 0
					clear(rosterParts[:])
				}
				if count == rosterCount && rosterMask&(1<<index) == 0 {
					rosterParts[index] = packet[16:]
					rosterMask |= 1 << index
					if rosterMask == uint16(1<<count)-1 {
						var data []byte
						for _, part := range rosterParts[:count] {
							data = append(data, part...)
						}
						if wire := string(data); wire != lastRoster {
							lastRoster = wire
							printGuestRoster(data)
						}
					}
				}
			}
		} else if frame := pending.add(packet, time.Now()); frame != nil {
			lastPeerPacket = time.Now()
			if !peerOnline {
				peerOnline = true
				emitPresence()
			}
			if err := writeAll(tap, frame); err != nil {
				return err
			}
		}
		now := time.Now()
		if name := localName(); name != presence.LocalName {
			presence.LocalName = name
			emitPresence()
			lastPing = time.Time{}
		}
		if now.Sub(lastPing) >= 2*time.Second {
			pingSequence++
			pendingPings[pingSequence] = now
			if err := conn.SendDatagram(controlDatagram(controlPing, pingSequence)); err != nil {
				return err
			}
			if err := conn.SendDatagram(append(controlDatagram(controlName, pingSequence), presence.LocalName...)); err != nil {
				return err
			}
			if hostPort != nil {
				parts := hostPort.roster()
				for index, part := range parts {
					packet := append(controlDatagram(controlRoster, pingSequence), byte(index), byte(len(parts)))
					if err := conn.SendDatagram(append(packet, part...)); err != nil {
						return err
					}
				}
			}
			lastPing = now
		}
		for sequence, sent := range pendingPings {
			if now.Sub(sent) > 10*time.Second {
				delete(pendingPings, sequence)
			}
		}
		if peerOnline && now.Sub(lastPeerPacket) > 6*time.Second {
			peerOnline = false
			rttMs = nil
			emitPresence()
		}
	}
}

func printGuestRoster(data []byte) {
	type member struct {
		IP   string `json:"ip"`
		Name string `json:"name"`
	}
	members := make([]member, 0, maxRoomSlots-2)
	for len(data) > 0 {
		if len(data) < 5 || len(members) >= maxRoomSlots-2 {
			return
		}
		size := int(data[4])
		if size == 0 || size > 64 || len(data) < 5+size {
			return
		}
		ip := netip.AddrFrom4([4]byte(data[:4]))
		name := sanitizePeerName(string(data[5 : 5+size]))
		if !ip.IsPrivate() || name == "" {
			return
		}
		members = append(members, member{IP: ip.String(), Name: name})
		data = data[5+size:]
	}
	body, err := json.Marshal(members)
	if err == nil {
		fmt.Println("Guest roster:", string(body))
	}
}
