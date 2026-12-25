package direct

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
)

// 026-ز R5: a second direct connection is served while the first is still open.
func TestServeLoopServesConnectionsConcurrently(t *testing.T) {
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ServeLoop(ctx, l, proto.EncodePubkey(cliPub), 100*time.Millisecond, func(c net.Conn) { io.Copy(c, c); c.Close() })
	}()
	intro := proto.Introduction{PeerID: "n", Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}

	var conns []net.Conn
	for i := 0; i < 2; i++ { // both stay open: the first is never closed before the second starts
		nc, err := DialStream(cliPriv, intro, 10*time.Second)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		defer nc.Close()
		conns = append(conns, nc)
		nc.Write([]byte("ping"))
		buf := make([]byte, 4)
		nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(nc, buf); err != nil || string(buf) != "ping" {
			t.Fatalf("connection %d echo: %q %v", i, buf, err)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeLoop did not stop")
	}
	l.Close()
}
