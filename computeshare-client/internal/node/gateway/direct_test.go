//go:build !windows

package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/proto"
)

// 026: a full SSH login and command run over the direct stream, no broker involved.
func TestSSHOverDirectStream(t *testing.T) {
	r := newRig(t)
	nodePub, nodePriv, _ := ed25519.GenerateKey(rand.Reader)
	cliPub, cliPriv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	served := make(chan error, 1)
	go func() { served <- r.g.ServeDirect(l, proto.EncodePubkey(cliPub), 10*time.Second) }()

	intro := proto.Introduction{PeerID: "node", Kind: "node", Pubkey: proto.EncodePubkey(nodePub), Endpoints: l.Endpoints()}
	nc, err := direct.DialStream(cliPriv, intro, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cc, chans, reqs, err := ssh.NewClientConn(nc, "box.cs:22", &ssh.ClientConfig{User: "ali", Auth: []ssh.AuthMethod{ssh.PublicKeys(r.key)},
		HostKeyCallback: ssh.FixedHostKey(r.hk), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	c := ssh.NewClient(cc, chans, reqs)
	out, _, err := run(t, c, "echo $SPACE_USER; seq 1 20000 | tail -1")
	if err != nil || out != "ali\n20000\n" {
		t.Fatalf("%q %v", out, err)
	}
	c.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("ServeDirect did not return after client closed")
	}
}
