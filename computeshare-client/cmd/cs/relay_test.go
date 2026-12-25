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

func relayFixture(t *testing.T, relayOn bool) (ed25519.PrivateKey, *proto.Introduction, []proto.Introduction) {
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); l.Close() })
	go direct.ServeLoop(ctx, l, proto.EncodePubkey(cliPub), 200*time.Millisecond, func(c net.Conn) { io.Copy(c, c); c.Close() })
	_, rPriv, _ := ed25519.GenerateKey(rand.Reader)
	rl, err := direct.Listen(rPriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.Close() })
	if relayOn {
		rl.EnableRelay()
		rl.AllowRelayKey(proto.EncodePubkey(cliPub), time.Minute)
	}
	intro := &proto.Introduction{Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}
	return cliPriv, intro, []proto.Introduction{{Kind: "node", Endpoints: rl.Endpoints()}}
}

func echoOnce(t *testing.T, nc net.Conn) {
	nc.Write([]byte("secret"))
	buf := make([]byte, 6)
	if _, err := io.ReadFull(nc, buf); err != nil || string(buf) != "secret" {
		t.Fatalf("%q %v", buf, err)
	}
	nc.Close()
}

func badIntro(in *proto.Introduction) *proto.Introduction {
	b := *in
	b.Endpoints = []string{"127.0.0.1:1"} // direct path cannot work
	return &b
}

func TestRelayRouteWhenDirectFails(t *testing.T) {
	priv, intro, relays := relayFixture(t, true)
	realDial := directDial
	calls := 0
	directDial = func(p ed25519.PrivateKey, in proto.Introduction, to time.Duration) (net.Conn, error) {
		calls++
		if calls == 1 { // first call is the direct attempt: fail it
			return nil, io.ErrUnexpectedEOF
		}
		return realDial(p, in, to)
	}
	t.Cleanup(func() { directDial = realDial })
	nc, route, err := connectRoute(priv, intro, relays, 3*time.Second, func() (net.Conn, error) { t.Fatal("server used"); return nil, nil })
	if err != nil || route != routeRelay {
		t.Fatal(err, route)
	}
	if nc.RemoteAddr().String() == intro.Endpoints[0] {
		t.Fatal("went direct, not through the relay")
	}
	echoOnce(t, nc)
}

func TestDirectOkSkipsRelay(t *testing.T) {
	priv, intro, _ := relayFixture(t, true)
	nc, route, err := connectRoute(priv, intro, []proto.Introduction{{Endpoints: []string{"127.0.0.1:1"}}}, 2*time.Second, nil)
	if err != nil || route != routeDirect {
		t.Fatal(err, route)
	}
	echoOnce(t, nc)
}

func TestRelayFailsFallsToServer(t *testing.T) {
	priv, intro, relays := relayFixture(t, false) // relay not enabled
	called := false
	_, route, err := connectRoute(priv, badIntro(intro), relays, 500*time.Millisecond, func() (net.Conn, error) {
		called = true
		a, _ := net.Pipe()
		return a, nil
	})
	if err != nil || route != routeServer || !called {
		t.Fatal(err, route, called)
	}
}

func failFirstDirect(t *testing.T) {
	realDial := directDial
	calls := 0
	directDial = func(p ed25519.PrivateKey, in proto.Introduction, to time.Duration) (net.Conn, error) {
		calls++
		if calls == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return realDial(p, in, to)
	}
	t.Cleanup(func() { directDial = realDial })
}

func TestRelayRetryAfterKeyArrives(t *testing.T) {
	priv, intro, relays := relayFixture(t, false)
	// the relay learns the key ~3s later, like its inbox poll
	_, rPriv, _ := ed25519.GenerateKey(rand.Reader)
	_ = rPriv
	failFirstDirect(t)
	// relayFixture(false) has relay disabled; enable it after 3s via a fresh fixture listener
	rl, err := direct.Listen(rPriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.Close() })
	rl.EnableRelay()
	cliPub := priv.Public().(ed25519.PublicKey)
	time.AfterFunc(3*time.Second, func() { rl.AllowRelayKey(proto.EncodePubkey(cliPub), time.Minute) })
	relays = []proto.Introduction{{Kind: "node", Endpoints: rl.Endpoints()}}
	nc, route, err := connectRoute(priv, intro, relays, 3*time.Second, func() (net.Conn, error) { t.Fatal("server used"); return nil, nil })
	if err != nil || route != routeRelay {
		t.Fatal(err, route)
	}
	echoOnce(t, nc)
}

func TestRelayNeverAnswersFallsToServerAfterRetry(t *testing.T) {
	priv, intro, relays := relayFixture(t, false)
	old := relayRetryAfter
	relayRetryAfter = 500 * time.Millisecond
	t.Cleanup(func() { relayRetryAfter = old })
	called := false
	_, route, err := connectRoute(priv, badIntro(intro), relays, 500*time.Millisecond, func() (net.Conn, error) {
		called = true
		a, _ := net.Pipe()
		return a, nil
	})
	if err != nil || route != routeServer || !called {
		t.Fatal(err, route, called)
	}
}

func TestNoRelaysNoExtraWait(t *testing.T) {
	priv, intro, _ := relayFixture(t, false)
	start := time.Now()
	_, route, err := connectRoute(priv, badIntro(intro), nil, 300*time.Millisecond, func() (net.Conn, error) {
		a, _ := net.Pipe()
		return a, nil
	})
	if err != nil || route != routeServer || time.Since(start) > 2*time.Second {
		t.Fatal(err, route, time.Since(start))
	}
}
