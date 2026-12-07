package main

import (
	"context"
	"testing"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/soap"
)

type testGateway struct {
	external    string
	port        uint16
	ip          string
	description string
	lease       uint32
	added       int
	deleted     int
}

func (g *testGateway) GetServiceClient() *goupnp.ServiceClient { return nil }

func (g *testGateway) GetExternalIPAddressCtx(context.Context) (string, error) {
	return g.external, nil
}

func (g *testGateway) GetSpecificPortMappingEntryCtx(context.Context, string, uint16, string) (uint16, string, bool, string, uint32, error) {
	if g.description == "" {
		err := &soap.SOAPFaultError{}
		err.Detail.UPnPError.Errorcode = 714
		return 0, "", false, "", 0, err
	}
	return g.port, g.ip, true, g.description, g.lease, nil
}

func (g *testGateway) AddPortMappingCtx(_ context.Context, _ string, _ uint16, _ string, port uint16, ip string, _ bool, description string, lease uint32) error {
	g.port, g.ip, g.description, g.lease = port, ip, description, lease
	g.added++
	return nil
}

func (g *testGateway) DeletePortMappingCtx(context.Context, string, uint16, string) error {
	g.description = ""
	g.deleted++
	return nil
}

func TestUPnPOwnedMapping(t *testing.T) {
	g := &testGateway{external: "93.184.216.34"}
	m, err := tryPortMapping(t.Context(), g, "192.168.0.247", 41052)
	if err != nil {
		t.Fatal(err)
	}
	if m.externalIP != g.external || !m.owns(t.Context()) || g.lease == 0 || g.added != 1 {
		t.Fatalf("unexpected mapping: %+v", g)
	}
	stop := m.keepAlive(t.Context())
	stop()
	if g.deleted != 1 {
		t.Fatal("the room mapping was not removed")
	}
}

func TestUPnPPreservesExistingMappingAndRejectsSharedWAN(t *testing.T) {
	for _, g := range []*testGateway{
		{external: "93.184.216.34", port: 41052, ip: "192.168.0.10", description: "other app"},
		{external: "100.72.0.1"},
	} {
		if _, err := tryPortMapping(t.Context(), g, "192.168.0.247", 41052); err == nil {
			t.Fatalf("unexpected success: %+v", g)
		}
		if g.added != 0 || g.deleted != 0 {
			t.Fatalf("router state changed: %+v", g)
		}
	}
}
