package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/proto"
)

// 028: the probe tries direct first, goes to the server only when direct fails, and status names the real route.
func TestProbeRouteAndStatus(t *testing.T) {
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go direct.ServeLoop(ctx, l, proto.EncodePubkey(cliPub), 200*time.Millisecond, func(c net.Conn) { io.Copy(c, c); c.Close() })
	intro := &proto.Introduction{PeerID: "n", Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}
	jumps := 0
	jump := func() (net.Conn, error) { jumps++; a, _ := net.Pipe(); return a, nil }

	r, err := probeRoute(cliPriv, intro, nil, 10*time.Second, jump)
	if err != nil || r != routeDirect || jumps != 0 {
		t.Fatal(r, err, jumps)
	}
	if got := statusText("box", r, nil); !strings.Contains(got, "مستقیم") {
		t.Fatal(got)
	}
	r, err = probeRoute(cliPriv, nil, nil, time.Second, jump) // no introduction: server
	if err != nil || r != routeServer || jumps != 1 {
		t.Fatal(r, err, jumps)
	}
	if got := statusText("box", r, nil); !strings.Contains(got, "سرور") || strings.Contains(got, "مستقیم") {
		t.Fatal(got)
	}
	r, err = probeRoute(nil, nil, nil, time.Second, func() (net.Conn, error) { return nil, errors.New("down") })
	if got := statusText("box", r, err); err == nil || !strings.Contains(got, "وصل نیست") {
		t.Fatal(got, err)
	}
	// only these three answers exist; there is no relay answer
	for _, rt := range []string{routeDirect, routeServer, ""} {
		if g := statusText("n", rt, nil); strings.Contains(g, "نود دیگر") || strings.Contains(strings.ToLower(g), "relay") {
			t.Fatal(g)
		}
	}
}

// 028: direct changes only the ProxyCommand; the server route is exactly cs ssh; the ssh config stays untouched.
func TestConnectArgsAndSSHConfigUntouched(t *testing.T) {
	c := Config{Server: "h:2222", User: "user"}
	srv := connectArgs(c, "Box", routeServer, "/x/cs", []string{"--", "ls"})
	want := append(sshBase(c), "user@box.cs", "ls")
	if strings.Join(srv, "\x00") != strings.Join(want, "\x00") {
		t.Fatal(srv)
	}
	dir := connectArgs(c, "Box", routeDirect, "/x/cs", nil)
	if !strings.HasPrefix(dir[1], `ProxyCommand="/x/cs" proxy %n`) || dir[len(dir)-1] != "user@box.cs" || len(dir) != len(srv)-1 {
		t.Fatal(dir)
	}
	ssh := t.TempDir()
	t.Setenv("CS_SSH_DIR", ssh)
	t.Setenv("CS_CONFIG_DIR", t.TempDir())
	const prev = "Host mine\n  User me\n"
	os.WriteFile(filepath.Join(ssh, "config"), []byte(prev), 0o600)
	probeNode(Config{Server: "127.0.0.1:1"}, "box") // fails fast, no network beyond loopback
	got, _ := os.ReadFile(filepath.Join(ssh, "config"))
	if string(got) != prev {
		t.Fatal(string(got))
	}
}
