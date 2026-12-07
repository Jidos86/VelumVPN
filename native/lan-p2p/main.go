package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/songgao/water"
)

const roomProtocol = "velumlan/7"
const invitationMagic uint32 = 0x564c414e // VLAN
const invitationVersion byte = 7
const maxRoomSlots = 128
const invitationHeaderSize = 11
const invitationSecretSize = 64
const invitationAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var invitationEncoding = base32.NewEncoding(invitationAlphabet).WithPadding(base32.NoPadding)

type invitation struct {
	Version int
	Address string
	Subnet  netip.Prefix
	Pin     [32]byte
	Token   [32]byte
}

func makeInvitation(address string) (invitation, tls.Certificate, error) {
	invite := invitation{Version: int(invitationVersion), Address: address}
	if _, err := rand.Read(invite.Token[:]); err != nil {
		return invite, tls.Certificate{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return invite, tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return invite, tls.Certificate{}, err
	}
	invite.Pin = sha256.Sum256(raw)
	return invite, tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key}, nil
}

func encodeInvitation(invite invitation) (string, error) {
	address := []byte(invite.Address)
	if invite.Version != int(invitationVersion) || !validRoomSubnet(invite.Subnet) || len(address) == 0 || len(address) > 65535 {
		return "", errors.New("invalid invitation fields")
	}
	packet := make([]byte, invitationHeaderSize+len(address)+invitationSecretSize)
	binary.BigEndian.PutUint32(packet[:4], invitationMagic)
	packet[4] = invitationVersion
	binary.BigEndian.PutUint16(packet[5:7], uint16(len(address)))
	subnet := invite.Subnet.Addr().As4()
	copy(packet[7:11], subnet[:])
	copy(packet[invitationHeaderSize:], address)
	copy(packet[invitationHeaderSize+len(address):], invite.Pin[:])
	copy(packet[invitationHeaderSize+len(address)+len(invite.Pin):], invite.Token[:])
	encoded := invitationEncoding.EncodeToString(packet)
	var formatted strings.Builder
	formatted.WriteString("VLM7")
	for len(encoded) > 0 {
		size := min(5, len(encoded))
		formatted.WriteByte('-')
		formatted.WriteString(encoded[:size])
		encoded = encoded[size:]
	}
	return formatted.String(), nil
}

func decodeInvitation(code string) (invitation, error) {
	var invite invitation
	normalized := strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(code, "-", "")), ""))
	encoded, ok := strings.CutPrefix(normalized, "VLM7")
	if !ok {
		return invite, errors.New("incompatible invitation: both players need the current UDP version of VelumVPN LAN")
	}
	packet, err := invitationEncoding.DecodeString(encoded)
	if err != nil || len(packet) < invitationHeaderSize+invitationSecretSize {
		return invite, errors.New("invalid invitation")
	}
	if binary.BigEndian.Uint32(packet[:4]) != invitationMagic || packet[4] != invitationVersion {
		return invite, errors.New("incompatible invitation: both players need the current UDP version of VelumVPN LAN")
	}
	addressLength := int(binary.BigEndian.Uint16(packet[5:7]))
	if addressLength == 0 || len(packet) != invitationHeaderSize+addressLength+invitationSecretSize {
		return invite, errors.New("invalid invitation")
	}
	invite.Version = int(packet[4])
	invite.Subnet = netip.PrefixFrom(netip.AddrFrom4([4]byte(packet[7:11])), 24)
	if !validRoomSubnet(invite.Subnet) {
		return invite, errors.New("invalid room subnet")
	}
	invite.Address = string(packet[invitationHeaderSize : invitationHeaderSize+addressLength])
	copy(invite.Pin[:], packet[invitationHeaderSize+addressLength:invitationHeaderSize+addressLength+len(invite.Pin)])
	copy(invite.Token[:], packet[invitationHeaderSize+addressLength+len(invite.Pin):])
	return invite, nil
}

func validRoomSubnet(subnet netip.Prefix) bool {
	return subnet.Addr().Is4() && subnet.Addr().IsPrivate() && subnet.Bits() == 24 && subnet == subnet.Masked()
}

func joinConfig(invite invitation) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{roomProtocol},
		// Pin the invitation certificate before exchanging the room credential.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || sha256.Sum256(state.PeerCertificates[0].Raw) != invite.Pin {
				return errors.New("host certificate does not match the invitation")
			}
			return nil
		},
	}
}

func writeAll(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if n != len(b) && err == nil {
		return io.ErrShortWrite
	}
	return err
}

func authenticate(conn *quic.Stream, invite invitation, host bool) error {
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		return err
	}
	if host {
		var credential [32]byte
		if _, err := io.ReadFull(conn, credential[:]); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(credential[:], invite.Token[:]) != 1 {
			return errors.New("invalid room credential")
		}
		if err := writeAll(conn, []byte{1}); err != nil {
			return err
		}
	} else {
		if err := writeAll(conn, invite.Token[:]); err != nil {
			return err
		}
		var status [1]byte
		if _, err := io.ReadFull(conn, status[:]); err != nil {
			return err
		}
		if status[0] != 1 {
			return errors.New("room rejected this invitation")
		}
	}
	return conn.SetDeadline(time.Time{})
}

func openAdapter(name string) (*water.Interface, error) {
	cfg := water.Config{
		DeviceType:             water.TAP,
		PlatformSpecificParams: water.PlatformSpecificParams{ComponentID: "tap0901", InterfaceName: name},
	}
	tap, err := water.New(cfg)
	if err != nil && strings.HasPrefix(err.Error(), "Failed to find the tap device") {
		cfg.ComponentID = `root\tap0901`
		return water.New(cfg)
	}
	return tap, err
}

func run() error {
	tapName := flag.String("tap", "", "dedicated TAP adapter name (required)")
	roomTitle := flag.String("room-name", "", "display name set by the host")
	configuredSubnet := flag.String("subnet", "", "private IPv4 /24 configured on the TAP adapter")
	slots := flag.Int("slots", 4, "total room capacity, including the host (2–128)")
	displayName := flag.String("display-name", "", "participant display name")
	hostAddress := flag.String("host", "", "public host:port or [IPv6]:port (host mode)")
	bind := flag.String("bind", "", "local UDP listen address (automatic with UPnP)")
	join := flag.Bool("join", false, "read the invitation from standard input")
	upnp := flag.Bool("upnp", false, "map the UDP port on a local UPnP gateway")
	managed := flag.Bool("managed", false, "close the host when standard input closes")
	flag.Parse()
	modes := 0
	for _, enabled := range []bool{*hostAddress != "", *join, *upnp} {
		if enabled {
			modes++
		}
	}
	if strings.TrimSpace(*tapName) == "" || modes != 1 {
		return errors.New("specify -tap and one of -host, -upnp, or -join")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	kick := make(chan netip.Addr, 16)
	rotate := make(chan struct{}, 1)
	adapterReady := make(chan struct{}, 1)
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 2048), 4096)
	var currentName atomic.Value
	fallbackName, _ := os.Hostname()
	fallbackName = sanitizePeerName(fallbackName)
	if fallbackName == "" {
		fallbackName = "Velum PC"
	}
	setName := func(value string) {
		name := sanitizePeerName(value)
		if name == "" {
			name = fallbackName
		}
		currentName.Store(name)
	}
	setName(*displayName)
	localName := func() string { return currentName.Load().(string) }
	manageInput := func() {
		if !*managed {
			return
		}
		go func() {
			for input.Scan() {
				command := input.Text()
				if value, ok := strings.CutPrefix(command, "name "); ok {
					setName(value)
				} else if command == "ready" && *join {
					select {
					case adapterReady <- struct{}{}:
					default:
					}
				} else if command == "rotate" && !*join {
					select {
					case rotate <- struct{}{}:
					default:
					}
				} else if value, ok := strings.CutPrefix(command, "kick "); ok && !*join {
					ip, err := netip.ParseAddr(value)
					if err != nil {
						continue
					}
					select {
					case kick <- ip:
					default:
					}
				}
			}
			cancel()
		}()
	}

	var invite invitation
	roomName := sanitizePeerName(*roomTitle)
	subnet, err := netip.ParsePrefix(*configuredSubnet)
	if err != nil || !validRoomSubnet(subnet) {
		return errors.New("expected a private IPv4 /24 configured on the TAP adapter")
	}
	if *slots < 2 || *slots > maxRoomSlots {
		return errors.New("room capacity must be between 2 and 128 participants")
	}
	hostIP := subnet.Addr().Next().String()
	if *join {
		if !*managed {
			fmt.Fprintln(os.Stderr, "Enter the invitation:")
		}
		if !input.Scan() {
			return errors.New("could not read LAN invitation")
		}
		var err error
		invite, err = decodeInvitation(input.Text())
		if err != nil {
			return err
		}
		if invite.Subnet != subnet {
			return errors.New("invitation subnet does not match the TAP adapter")
		}
		manageInput()
		connect, release := context.WithTimeout(ctx, 10*time.Second)
		defer release()
		conn, err := quic.DialAddr(connect, invite.Address, joinConfig(invite), quicConfig())
		if err != nil {
			return fmt.Errorf("connect to host over UDP: %w", err)
		}
		defer conn.CloseWithError(0, "")
		if err := authenticatePeer(connect, conn, invite, false); err != nil {
			return fmt.Errorf("room authentication failed: %w", err)
		}
		peer, err := exchangePeerIdentity(connect, conn, false, peerIdentity{Name: localName()})
		if err != nil {
			return fmt.Errorf("exchange room participant information: %w", err)
		}
		release()
		assigned, err := netip.ParseAddr(peer.AssignedIP)
		if err != nil || !subnet.Contains(assigned) || assigned.Compare(subnet.Addr().Next()) <= 0 ||
			peer.Slots < 2 || peer.Slots > maxRoomSlots || int(assigned.As4()[3]) > peer.Slots {
			return errors.New("host did not assign a valid guest address")
		}
		fmt.Println("Guest address:", assigned)
		if *managed {
			select {
			case <-adapterReady:
			case <-ctx.Done():
				return ctx.Err()
			case <-conn.Context().Done():
				return context.Cause(conn.Context())
			case <-time.After(45 * time.Second):
				return errors.New("waiting for the guest TAP adapter timed out")
			}
		}
		roomName = peer.RoomName
		tap, err := openAdapter(*tapName)
		if err != nil {
			return fmt.Errorf("open TAP adapter %q: %w", *tapName, err)
		}
		defer tap.Close()
		err = signalGuestReady(ctx, conn, false)
		if err != nil {
			return err
		}
		err = bridge(ctx, tap, conn, roomPresence{
			LocalName: localName(), LocalRole: "guest", LocalIP: assigned.String(),
			PeerName: peer.Name, PeerRole: "host", PeerIP: hostIP, RoomName: roomName, Slots: peer.Slots,
		}, localName)
		var appError *quic.ApplicationError
		if errors.As(err, &appError) && appError.ErrorCode == 0 {
			return nil
		}
		return err
	} else {
		manageInput()
		if !*upnp {
			if _, _, err := net.SplitHostPort(*hostAddress); err != nil {
				return fmt.Errorf("invalid public endpoint: %w", err)
			}
		}
		newInvite, cert, err := makeInvitation(*hostAddress)
		if err != nil {
			return err
		}
		invite = newInvite
		invite.Subnet = subnet
		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS13, NextProtos: []string{roomProtocol}, Certificates: []tls.Certificate{cert},
		}
		var listener *quic.Listener
		if *upnp {
			bindEndpoint := *bind
			if bindEndpoint == "" {
				bindEndpoint = ":0"
			}
			bindAddress, portText, err := net.SplitHostPort(bindEndpoint)
			if err != nil {
				return fmt.Errorf("invalid UDP bind address: %w", err)
			}
			port, err := strconv.ParseUint(portText, 10, 16)
			if err != nil {
				return errors.New("invalid UDP bind port")
			}
			search, release := context.WithTimeout(ctx, 14*time.Second)
			mapping, socket, err := openUPnP(search, uint16(port))
			release()
			if err != nil {
				return fmt.Errorf("UPnP: %w. Enable UPnP on the router or configure a manual address", err)
			}
			defer mapping.keepAlive(ctx)()
			defer socket.Close()
			if bindAddress != "" && bindAddress != "0.0.0.0" && bindAddress != mapping.localIP {
				return errors.New("UDP bind address does not match the UPnP target")
			}
			listener, err = quic.Listen(socket, tlsConfig, quicConfig())
			if err != nil {
				return err
			}
			invite.Address = net.JoinHostPort(mapping.externalIP, fmt.Sprint(mapping.port))
		} else {
			bindEndpoint := *bind
			if bindEndpoint == "" {
				_, publicPort, _ := net.SplitHostPort(*hostAddress)
				bindEndpoint = ":" + publicPort
			}
			listener, err = quic.ListenAddr(bindEndpoint, tlsConfig, quicConfig())
			if err != nil {
				return err
			}
		}
		defer listener.Close()
		tap, err := openAdapter(*tapName)
		if err != nil {
			return fmt.Errorf("open TAP adapter %q: %w", *tapName, err)
		}
		defer tap.Close()
		hub := &lanHub{ctx: ctx, tap: tap, peers: make(map[netip.Addr]*hubPort)}
		var invitationMu sync.Mutex
		hostReadError := make(chan error, 1)
		go func() {
			hostReadError <- hub.readHost()
			cancel()
		}()
		go func() {
			for {
				select {
				case ip := <-kick:
					hub.kick(ip)
				case <-rotate:
					invitationMu.Lock()
					replacement := invite
					_, err := rand.Read(replacement.Token[:])
					if err == nil {
						var newCode string
						newCode, err = encodeInvitation(replacement)
						if err == nil {
							invite = replacement
							fmt.Println("Invitation:", newCode)
						}
					}
					invitationMu.Unlock()
					if err != nil {
						log.Printf("Could not rotate the invitation: %v", err)
					}
				case <-ctx.Done():
					return
				}
			}
		}()
		invitationMu.Lock()
		code, err := encodeInvitation(invite)
		if err != nil {
			invitationMu.Unlock()
			return err
		}
		fmt.Println("Invitation:", code)
		invitationMu.Unlock()
		for {
			incoming, err := listener.Accept(ctx)
			if err != nil {
				select {
				case tapErr := <-hostReadError:
					return tapErr
				default:
				}
				return err
			}
			invitationMu.Lock()
			currentInvite := invite
			invitationMu.Unlock()
			if err := authenticatePeer(ctx, incoming, currentInvite, true); err != nil {
				incoming.CloseWithError(1, "invalid invitation")
				continue
			}
			invitationMu.Lock()
			if currentInvite.Token != invite.Token {
				invitationMu.Unlock()
				incoming.CloseWithError(1, "invitation was replaced")
				continue
			}
			ip, port := hub.reserve(subnet.Addr().Next().Next(), *slots-1, incoming)
			invitationMu.Unlock()
			if port == nil {
				incoming.CloseWithError(3, "LAN room is full")
				continue
			}
			go func(ip netip.Addr, port *hubPort) {
				defer hub.remove(ip)
				defer port.conn.CloseWithError(0, "")
				peer, err := exchangePeerIdentity(ctx, port.conn, true, peerIdentity{
					Name: localName(), RoomName: roomName, AssignedIP: ip.String(), Slots: *slots,
				})
				if err != nil {
					return
				}
				if err := signalGuestReady(ctx, port.conn, true); err != nil {
					return
				}
				hub.mu.Lock()
				port.ready = true
				hub.mu.Unlock()
				defer fmt.Println("Guest left:", ip)
				_ = bridge(ctx, port, port.conn, roomPresence{
					LocalName: localName(), LocalRole: "host", LocalIP: hostIP,
					PeerName: peer.Name, PeerRole: "guest", PeerIP: ip.String(), RoomName: roomName, Slots: *slots,
				}, localName)
			}(ip, port)
		}
	}
}

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}
