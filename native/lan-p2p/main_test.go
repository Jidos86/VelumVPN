package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

func readFrame(ctx context.Context, conn *quic.Conn) ([]byte, error) {
	pending := make(reassembler)
	for {
		packet, err := conn.ReceiveDatagram(ctx)
		if err != nil {
			return nil, err
		}
		if frame := pending.add(packet, time.Now()); frame != nil {
			return frame, nil
		}
	}
}

func TestDirectEncryptedFrame(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	invite, cert, err := makeInvitation("")
	if err != nil {
		t.Fatal(err)
	}
	socket, err := listenMappedUDP(ctx, "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	server, err := quic.Listen(socket, &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{roomProtocol}, Certificates: []tls.Certificate{cert},
	}, quicConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	frame := append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat([]byte{0x42}, 1508)...)
	done := make(chan error, 1)
	received := make(chan struct{})
	go func() {
		conn, err := server.Accept(ctx)
		if err != nil {
			done <- err
			return
		}
		defer conn.CloseWithError(0, "")
		if err := authenticatePeer(ctx, conn, invite, true); err != nil {
			done <- err
			return
		}
		actual, err := readFrame(ctx, conn)
		if err != nil {
			done <- err
			return
		}
		if err := sendFrame(conn, 1, actual); err != nil {
			done <- err
			return
		}
		select {
		case <-received:
			done <- nil
		case <-ctx.Done():
			done <- fmt.Errorf("guest did not receive returned frame: %w", ctx.Err())
		}
	}()
	client, err := quic.DialAddr(ctx, server.Addr().String(), joinConfig(invite), quicConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(0, "")
	if err := authenticatePeer(ctx, client, invite, false); err != nil {
		t.Fatal(err)
	}
	if err := sendFrame(client, 1, frame); err != nil {
		t.Fatal(err)
	}
	actual, err := readFrame(ctx, client)
	if err != nil || !bytes.Equal(actual, frame) {
		t.Fatalf("frame was not returned intact: %v", err)
	}
	close(received)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReassemblerOutOfOrderAndLostFragments(t *testing.T) {
	pending := make(reassembler)
	now := time.Now()
	fragment := func(id uint32, index byte, body []byte) []byte {
		header := make([]byte, fragmentHeader)
		binary.BigEndian.PutUint32(header, id)
		header[4], header[5] = index, 2
		return append(header, body...)
	}
	first := bytes.Repeat([]byte{1}, fragmentSize)
	last := bytes.Repeat([]byte{2}, 500)
	if pending.add(fragment(1, 1, last), now) != nil {
		t.Fatal("returned an incomplete frame")
	}
	if got := pending.add(fragment(1, 0, first), now); !bytes.Equal(got, append(first, last...)) {
		t.Fatal("out-of-order fragments did not reconstruct the frame")
	}
	pending.add(fragment(2, 0, first), now)
	if got := pending.add(fragment(2, 1, last), now.Add(2*time.Second)); got != nil {
		t.Fatal("combined a late fragment with an expired frame")
	}
}
