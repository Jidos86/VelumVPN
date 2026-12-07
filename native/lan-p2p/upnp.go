package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"time"

	"github.com/huin/goupnp"
	igd1 "github.com/huin/goupnp/dcps/internetgateway1"
	igd2 "github.com/huin/goupnp/dcps/internetgateway2"
	"github.com/huin/goupnp/soap"
)

const mappingLease = uint32(600)

var errPortMapped = errors.New("UDP port already has a mapping")

type gateway interface {
	GetServiceClient() *goupnp.ServiceClient
	GetExternalIPAddressCtx(context.Context) (string, error)
	GetSpecificPortMappingEntryCtx(context.Context, string, uint16, string) (uint16, string, bool, string, uint32, error)
	AddPortMappingCtx(context.Context, string, uint16, string, uint16, string, bool, string, uint32) error
	DeletePortMappingCtx(context.Context, string, uint16, string) error
}

type portMapping struct {
	router      gateway
	port        uint16
	localIP     string
	externalIP  string
	description string
}

var sharedIPv4 = netip.MustParsePrefix("100.64.0.0/10")
var benchIPv4 = netip.MustParsePrefix("198.18.0.0/15")

func publicIPv4(value string) bool {
	addr, err := netip.ParseAddr(value)
	return err == nil && addr.Is4() && addr.IsGlobalUnicast() &&
		!addr.IsPrivate() && !sharedIPv4.Contains(addr) && !benchIPv4.Contains(addr)
}

func tryPortMapping(ctx context.Context, router gateway, localIP string, port uint16) (*portMapping, error) {
	external, err := router.GetExternalIPAddressCtx(ctx)
	if err != nil {
		return nil, err
	}
	if !publicIPv4(external) {
		return nil, fmt.Errorf("router reports a non-public WAN address (%s)", external)
	}
	_, _, _, _, _, err = router.GetSpecificPortMappingEntryCtx(ctx, "", port, "UDP")
	if err == nil {
		return nil, fmt.Errorf("%w (%d)", errPortMapped, port)
	}
	var fault *soap.SOAPFaultError
	if !errors.As(err, &fault) || fault.Detail.UPnPError.Errorcode != 714 {
		return nil, fmt.Errorf("could not check existing port mapping: %w", err)
	}

	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	m := &portMapping{
		router: router, port: port, localIP: localIP, externalIP: external,
		description: fmt.Sprintf("VelumLAN-%x", nonce),
	}
	if err := m.add(ctx); err != nil {
		if errors.As(err, &fault) && fault.Detail.UPnPError.Errorcode == 718 {
			return nil, fmt.Errorf("%w (%d)", errPortMapped, port)
		}
		return nil, err
	}
	return m, nil
}

func (m *portMapping) add(ctx context.Context) error {
	return m.router.AddPortMappingCtx(ctx, "", m.port, "UDP", m.port, m.localIP, true, m.description, mappingLease)
}

func (m *portMapping) owns(ctx context.Context) bool {
	port, ip, _, description, _, err := m.router.GetSpecificPortMappingEntryCtx(ctx, "", m.port, "UDP")
	return err == nil && port == m.port && ip == m.localIP && description == m.description
}

// The short lease expires on its own if the process is killed or the router drops off the network.
func (m *portMapping) keepAlive(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(mappingLease/3) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				query, release := context.WithTimeout(ctx, 3*time.Second)
				if m.owns(query) {
					if err := m.add(query); err != nil {
						log.Printf("UPnP renewal failed: %v", err)
					}
				}
				release()
			}
		}
	}()
	return func() {
		cancel()
		<-done
		cleanup, release := context.WithTimeout(context.Background(), 4*time.Second)
		defer release()
		if m.owns(cleanup) {
			if err := m.router.DeletePortMappingCtx(cleanup, "", m.port, "UDP"); err != nil {
				log.Printf("UPnP cleanup failed: %v", err)
			}
		}
	}
}

func openUPnP(ctx context.Context, port uint16) (*portMapping, net.PacketConn, error) {
	results := make(chan []gateway, 3)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		clients, _, _ := igd2.NewWANIPConnection2ClientsCtx(ctx)
		var routers []gateway
		for _, client := range clients {
			routers = append(routers, client)
		}
		results <- routers
	}()
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		clients, _, _ := igd1.NewWANIPConnection1ClientsCtx(ctx)
		var routers []gateway
		for _, client := range clients {
			routers = append(routers, client)
		}
		results <- routers
	}()
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		clients, _, _ := igd1.NewWANPPPConnection1ClientsCtx(ctx)
		var routers []gateway
		for _, client := range clients {
			routers = append(routers, client)
		}
		results <- routers
	}()
	var lastErr error
	for range 3 {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case routers := <-results:
			for _, router := range routers {
				service := router.GetServiceClient()
				if service.Location == nil {
					continue
				}
				address, err := netip.ParseAddr(service.Location.Hostname())
				if err != nil || !address.Is4() || (!address.IsPrivate() && !address.IsLinkLocalUnicast()) {
					continue
				}
				// UDP Dial selects the interface towards the router without transmitting a packet.
				socket, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IP(address.AsSlice()), Port: 1900})
				if err != nil {
					lastErr = err
					continue
				}
				local := socket.LocalAddr().(*net.UDPAddr).IP.String()
				socket.Close()
				for attempt := 0; attempt < 8 && ctx.Err() == nil; attempt++ {
					bound, err := listenMappedUDP(ctx, local, port)
					if err != nil {
						lastErr = err
						break
					}
					actualPort := uint16(bound.LocalAddr().(*net.UDPAddr).Port)
					query, cancel := context.WithTimeout(ctx, 3*time.Second)
					mapping, err := tryPortMapping(query, router, local, actualPort)
					cancel()
					if err == nil {
						return mapping, bound, nil
					}
					bound.Close()
					lastErr = err
					if port != 0 || !errors.Is(err, errPortMapped) {
						break
					}
				}
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no compatible UPnP gateway was found")
	}
	return nil, nil, lastErr
}
