package direct

import (
	"bytes"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
)

func TestRelayCarriesStreamWithoutSeeingPlaintext(t *testing.T) {
	aPub, aPriv := keys(t)
	bPub, bPriv := keys(t)
	l, err := Listen(bPriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	var mu sync.Mutex
	var seen []byte
	r := NewRelay("127.0.0.1")
	r.Tap = func(b []byte) { mu.Lock(); seen = append(seen, b...); mu.Unlock() }
	defer r.Close()
	s, err := r.NewSession(l.Endpoints()[0])
	if err != nil {
		t.Fatal(err)
	}

	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := l.AcceptStream(proto.EncodePubkey(aPub), 3*time.Second)
		ch <- res{c, err}
	}()
	intro := proto.Introduction{PeerID: "b", Kind: "node", Pubkey: proto.EncodePubkey(bPub), Endpoints: []string{s.Addr()}}
	dc, err := DialStream(aPriv, intro, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	rr := <-ch
	if rr.err != nil {
		t.Fatal(rr.err)
	}
	defer rr.c.Close()

	secret := bytes.Repeat([]byte("TOP-SECRET-PLAINTEXT "), 200)
	go dc.Write(secret)
	got := make([]byte, len(secret))
	rr.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(rr.c, got); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("data through relay wrong: %v", err)
	}
	go rr.c.Write([]byte("pong"))
	back := make([]byte, 4)
	dc.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(dc, back); err != nil || string(back) != "pong" {
		t.Fatalf("reverse path: %q %v", back, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("relay forwarded nothing")
	}
	if bytes.Contains(seen, []byte("TOP-SECRET")) || bytes.Contains(seen, []byte("pong")) {
		t.Fatal("relay saw plaintext")
	}
}
