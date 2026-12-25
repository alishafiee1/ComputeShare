package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/proto"
)

func echoNode(t *testing.T) (*direct.Listener, ed25519.PrivateKey, *proto.Introduction, func()) {
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go direct.ServeLoop(ctx, l, proto.EncodePubkey(cliPub), 100*time.Millisecond, func(c net.Conn) { io.Copy(c, c); c.Close() })
	intro := &proto.Introduction{PeerID: "n", Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}
	return l, cliPriv, intro, func() { cancel(); l.Close() }
}

func echo(t *testing.T, c io.ReadWriter, msg string) {
	t.Helper()
	c.Write([]byte(msg))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != msg {
		t.Fatalf("%q %v", buf, err)
	}
}

// 027: the direct path breaks, the client asks for a fresh introduction, rebuilds the direct
// connection once, and data flows again.
func TestResilientRedialsAfterBreak(t *testing.T) {
	_, priv, intro, stop := echoNode(t)
	defer stop()
	first, via, err := connectProxy(priv, intro, 5*time.Second, nil)
	if err != nil || !via {
		t.Fatal(err, via)
	}
	var redials atomic.Int32
	r := newResilientConn(first, true, func() (net.Conn, bool, error) {
		redials.Add(1)
		return connectProxy(priv, intro, 5*time.Second, func() (net.Conn, error) { return nil, errors.New("no server") })
	})
	r.delay = 10 * time.Millisecond
	echo(t, r, "one")
	first.(*direct.Stream).Abort()
	echo(t, r, "two")
	if redials.Load() != 1 || r.get() == first {
		t.Fatal("expected exactly one rebuild", redials.Load())
	}
	r.Close()
}

// 027: a normal close (peer EOF or our own Close) never asks for a new introduction.
func TestResilientNormalCloseNoRedial(t *testing.T) {
	a, b := net.Pipe()
	var redials atomic.Int32
	r := newResilientConn(a, true, func() (net.Conn, bool, error) { redials.Add(1); return nil, false, errors.New("x") })
	b.Close()
	if _, err := r.Read(make([]byte, 4)); err != io.EOF {
		t.Fatal(err)
	}
	r.Close()
	if _, err := r.Read(make([]byte, 4)); err == nil {
		t.Fatal("read after close")
	}
	if redials.Load() != 0 {
		t.Fatal("normal close redialed")
	}
}

// 027: when the new introduction/dial fails, the client lands on the server path and keeps working.
func TestResilientFallsBackToServer(t *testing.T) {
	_, priv, intro, stop := echoNode(t)
	defer stop()
	first, _, err := connectProxy(priv, intro, 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv, srvPeer := net.Pipe()
	go io.Copy(srvPeer, srvPeer)
	r := newResilientConn(first, true, func() (net.Conn, bool, error) {
		return connectProxy(nil, nil, time.Second, func() (net.Conn, error) { return srv, nil }) // no introduction
	})
	r.delay = 10 * time.Millisecond
	first.(*direct.Stream).Abort()
	echo(t, r, "via server")
	if r.get() != srv || r.direct {
		t.Fatal("did not fall back")
	}
}
