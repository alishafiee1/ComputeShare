// Package direct builds an encrypted point-to-point UDP connection between two
// devices from a proto.Introduction. Peers authenticate with their ed25519 keys
// (signed ephemeral X25519 keys) and every datagram is sealed with NaCl box.
package direct

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/nacl/box"

	"github.com/alishafiee1/computeshare-client/proto"
)

const (
	pktHello byte = 1 // dialer -> listener
	pktReply byte = 2 // listener -> dialer
	pktData  byte = 3

	helloLen   = 1 + ed25519.PublicKeySize + 32 + ed25519.SignatureSize
	nonceLen   = 24
	maxPayload = 1200
	retryEvery = 100 * time.Millisecond
)

// Listener waits for one authenticated peer on a UDP socket.
type Listener struct {
	pc   net.PacketConn
	priv ed25519.PrivateKey
}

// Listen opens a UDP socket on addr (e.g. ":0") for the device owning priv.
func Listen(priv ed25519.PrivateKey, addr string) (*Listener, error) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, err
	}
	return &Listener{pc: pc, priv: priv}, nil
}

// Endpoints returns the local addresses to put in an introduction.
func (l *Listener) Endpoints() []string {
	ua := l.pc.LocalAddr().(*net.UDPAddr)
	if !ua.IP.IsUnspecified() {
		return []string{ua.String()}
	}
	out := []string{net.JoinHostPort("127.0.0.1", fmt.Sprint(ua.Port))}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
			out = append(out, net.JoinHostPort(ipn.IP.String(), fmt.Sprint(ua.Port)))
		}
	}
	return out
}

func (l *Listener) Close() error { return l.pc.Close() }

// Accept waits until the peer owning peerPubkey ("ed25519:<b64>") says hello.
// Hellos signed by any other key are ignored.
func (l *Listener) Accept(peerPubkey string, timeout time.Duration) (net.Conn, error) {
	want, err := proto.DecodePubkey(peerPubkey)
	if err != nil {
		return nil, err
	}
	defer l.pc.SetReadDeadline(time.Time{})
	l.pc.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 2048)
	for {
		n, src, err := l.pc.ReadFrom(buf)
		if err != nil {
			return nil, fmt.Errorf("direct: no authenticated peer within %v: %w", timeout, err)
		}
		peerEph, ok := parseHello(buf[:n], pktHello, nil, want)
		if !ok {
			continue
		}
		pub, priv, _ := box.GenerateKey(rand.Reader)
		reply := makeHello(pktReply, l.priv, pub, peerEph[:])
		if _, err := l.pc.WriteTo(reply, src); err != nil {
			return nil, err
		}
		c := &conn{pc: l.pc, remote: src, reply: reply, peerEph: *peerEph, shared: true}
		box.Precompute(&c.key, peerEph, priv)
		return c, nil
	}
}

// Dial punches towards every endpoint of intro (plus Observed) at once and
// returns the first peer that proves it owns intro.Pubkey.
func Dial(priv ed25519.PrivateKey, intro proto.Introduction, timeout time.Duration) (net.Conn, error) {
	want, err := proto.DecodePubkey(intro.Pubkey)
	if err != nil {
		return nil, err
	}
	var targets []net.Addr
	seen := map[string]bool{}
	for _, s := range append(append([]string{}, intro.Endpoints...), intro.Observed) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		if ua, err := net.ResolveUDPAddr("udp", s); err == nil {
			targets = append(targets, ua)
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("direct: introduction has no usable endpoints")
	}
	pc, err := net.ListenPacket("udp", ":0")
	if err != nil {
		return nil, err
	}
	pub, eph, _ := box.GenerateKey(rand.Reader)
	hello := makeHello(pktHello, priv, pub, nil)
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 2048)
	mismatch := false
	for time.Now().Before(deadline) {
		for _, t := range targets {
			pc.WriteTo(hello, t)
		}
		wait := time.Now().Add(retryEvery)
		if wait.After(deadline) {
			wait = deadline
		}
		pc.SetReadDeadline(wait)
		for {
			n, src, err := pc.ReadFrom(buf)
			if err != nil {
				break
			}
			peerEph, ok := parseHello(buf[:n], pktReply, pub[:], want)
			if !ok {
				if n == helloLen && buf[0] == pktReply {
					mismatch = true
				}
				continue
			}
			pc.SetReadDeadline(time.Time{})
			c := &conn{pc: pc, remote: src}
			box.Precompute(&c.key, peerEph, eph)
			return c, nil
		}
	}
	pc.Close()
	if mismatch {
		return nil, errors.New("direct: peer answered with a key that does not match the introduction")
	}
	return nil, fmt.Errorf("direct: no direct path to peer within %v", timeout)
}

// sigMsg is what a hello signature covers: type, sender ephemeral key, and
// (for replies) the dialer's ephemeral key.
func sigMsg(typ byte, eph *[32]byte, bind []byte) []byte {
	return append(append([]byte("cs-direct-v1\n"), typ), append(eph[:], bind...)...)
}

func makeHello(typ byte, priv ed25519.PrivateKey, eph *[32]byte, bind []byte) []byte {
	out := []byte{typ}
	out = append(out, priv.Public().(ed25519.PublicKey)...)
	out = append(out, eph[:]...)
	return append(out, ed25519.Sign(priv, sigMsg(typ, eph, bind))...)
}

// parseHello validates a hello/reply signed by want and returns its ephemeral key.
func parseHello(b []byte, typ byte, bind []byte, want ed25519.PublicKey) (*[32]byte, bool) {
	if len(b) != helloLen || b[0] != typ {
		return nil, false
	}
	pub := ed25519.PublicKey(b[1 : 1+ed25519.PublicKeySize])
	if !bytes.Equal(pub, want) {
		return nil, false
	}
	var eph [32]byte
	copy(eph[:], b[1+ed25519.PublicKeySize:])
	if !ed25519.Verify(pub, sigMsg(typ, &eph, bind), b[1+ed25519.PublicKeySize+32:]) {
		return nil, false
	}
	return &eph, true
}

// conn is a datagram-preserving net.Conn: one Write is one sealed packet,
// one Read returns one packet (extra bytes beyond len(p) are dropped).
type conn struct {
	pc      net.PacketConn
	remote  net.Addr
	key     [32]byte
	reply   []byte   // listener side: resend if the dialer's hello is retransmitted
	peerEph [32]byte // listener side
	shared  bool     // the socket belongs to a Listener: Close must not close it (card 026)
	closed  atomic.Bool
}

func (c *conn) Read(p []byte) (int, error) {
	buf := make([]byte, 2048)
	for {
		n, src, err := c.pc.ReadFrom(buf)
		if c.closed.Load() {
			return 0, net.ErrClosed
		}
		if err != nil {
			return 0, err
		}
		if src.String() != c.remote.String() || n == 0 {
			continue
		}
		if buf[0] == pktHello && c.reply != nil && n == helloLen && bytes.Equal(buf[1+ed25519.PublicKeySize:1+ed25519.PublicKeySize+32], c.peerEph[:]) {
			c.pc.WriteTo(c.reply, c.remote)
			continue
		}
		if buf[0] != pktData || n < 1+nonceLen+box.Overhead {
			continue
		}
		var nonce [nonceLen]byte
		copy(nonce[:], buf[1:1+nonceLen])
		plain, ok := box.OpenAfterPrecomputation(nil, buf[1+nonceLen:n], &nonce, &c.key)
		if !ok {
			continue // forged or corrupted: drop
		}
		return copy(p, plain), nil
	}
}

func (c *conn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > maxPayload {
			chunk = p[:maxPayload]
		}
		var nonce [nonceLen]byte
		rand.Read(nonce[:])
		pkt := append([]byte{pktData}, nonce[:]...)
		pkt = box.SealAfterPrecomputation(pkt, chunk, &nonce, &c.key)
		if _, err := c.pc.WriteTo(pkt, c.remote); err != nil {
			return total, err
		}
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

// Close closes a dialer's socket. A listener's socket is shared by every accepted conn, so it stays
// open: the reader is only woken so it stops, and the listener can accept the next connection.
func (c *conn) Close() error {
	if !c.shared {
		return c.pc.Close()
	}
	if c.closed.Swap(true) {
		return nil
	}
	return c.pc.SetReadDeadline(time.Now())
}
func (c *conn) LocalAddr() net.Addr                { return c.pc.LocalAddr() }
func (c *conn) RemoteAddr() net.Addr               { return c.remote }
func (c *conn) SetDeadline(t time.Time) error      { return c.pc.SetDeadline(t) }
func (c *conn) SetReadDeadline(t time.Time) error  { return c.pc.SetReadDeadline(t) }
func (c *conn) SetWriteDeadline(t time.Time) error { return c.pc.SetWriteDeadline(t) }

// AcceptStream is Accept plus NewStream: the returned conn is a reliable, ordered byte stream.
func (l *Listener) AcceptStream(peerPubkey string, timeout time.Duration) (net.Conn, error) {
	c, err := l.Accept(peerPubkey, timeout)
	if err != nil {
		return nil, err
	}
	return NewStream(c), nil
}

// DialStream is Dial plus NewStream. Use it where a TCP-like net.Conn is needed (e.g. SSH).
func DialStream(priv ed25519.PrivateKey, intro proto.Introduction, timeout time.Duration) (net.Conn, error) {
	c, err := Dial(priv, intro, timeout)
	if err != nil {
		return nil, err
	}
	return NewStream(c), nil
}
