package direct

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"github.com/alishafiee1/computeshare-client/proto"
	"net"
	"testing"
	"time"
)

func TestRelayServiceRefusedWithoutEnable(t *testing.T) {
	_, priv := keys(t)
	l, err := Listen(priv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := RequestRelay(priv, l.Endpoints()[0], "127.0.0.1:9", 600*time.Millisecond); err == nil {
		t.Fatal("node without --relay opened a session")
	}
}

func TestRelayServiceCapAndGarbage(t *testing.T) {
	_, priv := keys(t)
	l, err := Listen(priv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.EnableRelay()
	l.AllowRelayKey(proto.EncodePubkey(priv.Public().(ed25519.PublicKey)), time.Minute)
	l.relay.max = 2
	ep := l.Endpoints()[0]
	for _, tg := range []string{"127.0.0.1:1001", "127.0.0.1:1002"} {
		if _, err := RequestRelay(priv, ep, tg, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RequestRelay(priv, ep, "127.0.0.1:1003", 600*time.Millisecond); err == nil {
		t.Fatal("session cap not enforced")
	}
	if _, err := RequestRelay(priv, ep, "not-an-address", 600*time.Millisecond); err == nil {
		t.Fatal("bad target accepted")
	}
}

func rawRelayReq(t *testing.T, addr string, req []byte) bool {
	c, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(req)
	c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	_, err = c.Read(make([]byte, 16))
	return err == nil
}

func signedReq(priv ed25519.PrivateKey, ts int64, signTarget, sendTarget string) []byte {
	pub := []byte(priv.Public().(ed25519.PublicKey))
	req := append([]byte{pktRelayReq}, relayMagic...)
	req = append(req, pub...)
	req = binary.BigEndian.AppendUint64(req, uint64(ts))
	req = append(req, ed25519.Sign(priv, relaySigBytes(pub, ts, signTarget))...)
	return append(req, sendTarget...)
}

func TestRelayServiceSignatureAndAllowlist(t *testing.T) {
	_, nodePriv := keys(t)
	l, err := Listen(nodePriv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.EnableRelay()
	ep := l.Endpoints()[0]
	okPub, okPriv, _ := ed25519.GenerateKey(rand.Reader)
	_, badPriv, _ := ed25519.GenerateKey(rand.Reader)
	l.AllowRelayKey(proto.EncodePubkey(okPub), time.Minute)
	tg := "127.0.0.1:1001"
	now := time.Now().Unix()
	if rawRelayReq(t, ep, append([]byte{pktRelayReq}, "CSRELAY1"+tg...)) {
		t.Fatal("unsigned request answered")
	}
	if _, err := RequestRelay(badPriv, ep, tg, 600*time.Millisecond); err == nil {
		t.Fatal("valid signature from a key that is not allowed was served")
	}
	if rawRelayReq(t, ep, signedReq(okPriv, now-300, tg, tg)) {
		t.Fatal("stale request answered")
	}
	if rawRelayReq(t, ep, signedReq(okPriv, now, tg, "127.0.0.1:2002")) {
		t.Fatal("changed target answered")
	}
	if _, err := RequestRelay(okPriv, ep, tg, time.Second); err != nil {
		t.Fatal("allowed key refused:", err)
	}
	l.relay.allowed[string(okPub)] = time.Now().Add(-time.Second)
	if _, err := RequestRelay(okPriv, ep, "127.0.0.1:1002", 600*time.Millisecond); err == nil {
		t.Fatal("expired key served")
	}
}
