package direct

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
)

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func TestRoundTripAndWireIsEncrypted(t *testing.T) {
	aPub, aPriv := keys(t)
	bPub, bPriv := keys(t)
	l, err := Listen(bPriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := l.Accept(proto.EncodePubkey(aPub), 3*time.Second)
		ch <- res{c, err}
	}()
	intro := proto.Introduction{PeerID: "b", Kind: "node", Pubkey: proto.EncodePubkey(bPub), Endpoints: l.Endpoints()}
	dc, err := Dial(aPriv, intro, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.c.Close()

	msg := []byte("hello direct")
	if _, err := dc.Write(msg); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	r.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := r.c.Read(buf)
	if err != nil || !bytes.Equal(buf[:n], msg) {
		t.Fatalf("got %q err %v", buf[:n], err)
	}
	if _, err := r.c.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	dc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err = dc.Read(buf)
	if err != nil || string(buf[:n]) != "pong" {
		t.Fatalf("got %q err %v", buf[:n], err)
	}
}

func TestPlaintextNotOnWire(t *testing.T) {
	aPub, aPriv := keys(t)
	bPub, bPriv := keys(t)
	l, _ := Listen(bPriv, "127.0.0.1:0")
	defer l.Close()
	// Sniffer: forward dialer<->listener through a proxy socket and record bytes.
	proxy, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer proxy.Close()
	lAddr, _ := net.ResolveUDPAddr("udp", l.Endpoints()[0])
	var seen bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		var client net.Addr
		buf := make([]byte, 2048)
		for {
			n, src, err := proxy.ReadFrom(buf)
			if err != nil {
				return
			}
			seen.Write(buf[:n])
			if src.String() == lAddr.String() {
				if client != nil {
					proxy.WriteTo(buf[:n], client)
				}
			} else {
				client = src
				proxy.WriteTo(buf[:n], lAddr)
			}
		}
	}()
	ch := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept(proto.EncodePubkey(aPub), 3*time.Second)
		ch <- c
	}()
	// The proxy forwards with its own source port, so the listener's replies come back to the proxy.
	intro := proto.Introduction{Pubkey: proto.EncodePubkey(bPub), Endpoints: []string{proxy.LocalAddr().String()}}
	dc, err := Dial(aPriv, intro, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	_ = <-ch
	secret := []byte("TOP-SECRET-PAYLOAD-12345")
	dc.Write(secret)
	time.Sleep(200 * time.Millisecond)
	proxy.Close()
	<-done
	if bytes.Contains(seen.Bytes(), secret) {
		t.Fatal("plaintext visible on the wire")
	}
	if seen.Len() == 0 {
		t.Fatal("sniffer saw nothing")
	}
}

func TestWrongKeyRejected(t *testing.T) {
	aPub, aPriv := keys(t)
	_, bPriv := keys(t)
	otherPub, _ := keys(t)
	l, _ := Listen(bPriv, "127.0.0.1:0")
	defer l.Close()
	go l.Accept(proto.EncodePubkey(aPub), 1500*time.Millisecond)
	// The introduction claims the peer has a different key than the one that answers.
	intro := proto.Introduction{Pubkey: proto.EncodePubkey(otherPub), Endpoints: l.Endpoints()}
	if c, err := Dial(aPriv, intro, 700*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("dial accepted a peer with the wrong key")
	}
	// A listener expecting someone else ignores our hello.
	l2, _ := Listen(bPriv, "127.0.0.1:0")
	defer l2.Close()
	go l2.Accept(proto.EncodePubkey(otherPub), 1500*time.Millisecond)
	bPub := bPriv.Public().(ed25519.PublicKey)
	intro2 := proto.Introduction{Pubkey: proto.EncodePubkey(bPub), Endpoints: l2.Endpoints()}
	if c, err := Dial(aPriv, intro2, 700*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("listener accepted an unexpected peer")
	}
}

func TestTimeoutIsClear(t *testing.T) {
	_, aPriv := keys(t)
	bPub, _ := keys(t)
	intro := proto.Introduction{Pubkey: proto.EncodePubkey(bPub), Endpoints: []string{"127.0.0.1:9"}}
	start := time.Now()
	_, err := Dial(aPriv, intro, 400*time.Millisecond)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("want quick timeout error, got %v after %v", err, time.Since(start))
	}
}
