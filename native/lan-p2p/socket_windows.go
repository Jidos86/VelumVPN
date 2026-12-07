package main

import (
	"context"
	"fmt"
	"math/bits"
	"net"
	"syscall"

	"golang.org/x/sys/windows"
)

// IP_UNICAST_IF from Winsock ws2ipdef.h takes an IPv4 interface index in network byte order.
const ipUnicastInterface = 31

func ipv4InterfaceIndex(ip net.IP) (int, error) {
	if ip.To4() == nil {
		return 0, fmt.Errorf("invalid local IPv4 address %v", ip)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return 0, err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && network.IP.Equal(ip) {
				return iface.Index, nil
			}
		}
	}
	return 0, fmt.Errorf("no active interface owns %v", ip)
}

func listenMappedUDP(ctx context.Context, address string, port uint16) (net.PacketConn, error) {
	ip := net.ParseIP(address)
	index, err := ipv4InterfaceIndex(ip)
	if err != nil {
		return nil, err
	}
	cfg := net.ListenConfig{
		Control: func(_, _ string, raw syscall.RawConn) error {
			var socketErr error
			err := raw.Control(func(fd uintptr) {
				socketErr = windows.SetsockoptInt(
					windows.Handle(fd), windows.IPPROTO_IP, ipUnicastInterface,
					int(bits.ReverseBytes32(uint32(index))),
				)
			})
			if err != nil {
				return err
			}
			return socketErr
		},
	}
	return cfg.ListenPacket(ctx, "udp4", net.JoinHostPort(ip.String(), fmt.Sprint(port)))
}
