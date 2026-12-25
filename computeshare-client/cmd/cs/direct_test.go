package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/proto"
)

// 026: the client helper reaches a node loop over the direct stream and exchanges data;
// without an introduction the server (jump) path is chosen.
func TestConnectProxyDirectAndFallback(t *testing.T) {
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := direct.ServeLoop(ctx, l, proto.EncodePubkey(cliPub), 200*time.Millisecond, func(c net.Conn) { io.Copy(c, c); c.Close() })
		done <- err
	}()
	intro := &proto.Introduction{PeerID: "n", Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}
	jumped := false
	jump := func() (net.Conn, error) { jumped = true; a, _ := net.Pipe(); return a, nil }

	for round := 0; round < 2; round++ { // two connections in a row on the same loop
		nc, via, err := connectProxy(cliPriv, intro, 10*time.Second, jump)
		if err != nil || !via || jumped {
			t.Fatal(err, via, jumped)
		}
		nc.Write([]byte("hello"))
		buf := make([]byte, 5)
		if _, err := io.ReadFull(nc, buf); err != nil || string(buf) != "hello" {
			t.Fatalf("%q %v", buf, err)
		}
		nc.Close()
	}

	for _, c := range []struct {
		k ed25519.PrivateKey
		i *proto.Introduction
	}{{nil, nil}, {cliPriv, nil}, {nil, intro}} {
		if _, via, err := connectProxy(c.k, c.i, time.Second, jump); err != nil || via || !jumped {
			t.Fatal("expected the server path", err, via, jumped)
		}
		jumped = false
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not stop with ctx")
	}
	l.Close()
}
