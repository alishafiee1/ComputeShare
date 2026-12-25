package direct

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Relay request protocol, carried on the node's direct UDP socket (only when the node runs with --relay):
//
//	request: [pktRelayReq] "CSRELAY2" <32-byte ed25519 pubkey> <int64 BE unix ts> <64-byte sig> <target host:port>
//	         (target at most 64 bytes; sig covers "cs-relay-v2" LF pubkey LF ts LF target)
//	reply:   [pktRelayRep] <uint16 big-endian port of the session front socket>
//
// The client combines the port with the relay host it already knows. A request is served only when the
// signature is valid, the timestamp is within relaySkew and the pubkey is on the relay's allowlist (keys the
// server introduced, see AllowRelayKey). Anything else is dropped silently.
const (
	pktRelayReq byte = 4
	pktRelayRep byte = 5

	relayMagic       = "CSRELAY2"
	relaySkew        = 60 * time.Second
	relayHeader      = ed25519.PublicKeySize + 8 + ed25519.SignatureSize
	relayMaxTarget   = 64
	relayMaxSessions = 16
	relayIdle        = 60 * time.Second
)

type relayEntry struct {
	s    *Session
	last time.Time
}

// relayService hands out Relay sessions. It holds no keys.
type relayService struct {
	mu       sync.Mutex
	sessions map[string]*relayEntry // key: requester + "|" + target
	idle     time.Duration
	max      int
	closed   bool
	allowed  map[string]time.Time // raw pubkey -> expiry
}

func relaySigBytes(pub []byte, ts int64, target string) []byte {
	return []byte("cs-relay-v2\n" + string(pub) + "\n" + strconv.FormatInt(ts, 10) + "\n" + target)
}

// AllowRelayKey lets the device with the encoded pubkey ("ed25519:<base64>") ask this node for relay
// sessions until ttl passes. It does nothing when relay is not enabled.
func (l *Listener) AllowRelayKey(encoded string, ttl time.Duration) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "ed25519:"))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return
	}
	rs := l.relaySvc()
	if rs == nil {
		return
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := time.Now()
	for k, e := range rs.allowed {
		if now.After(e) {
			delete(rs.allowed, k)
		}
	}
	rs.allowed[string(raw)] = now.Add(ttl)
}

func (rs *relayService) isAllowed(pub []byte) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	e, ok := rs.allowed[string(pub)]
	return ok && time.Now().Before(e)
}

// EnableRelay lets this listener open relay sessions for other peers (csnode run --relay).
// Without it relay requests are ignored.
func (l *Listener) EnableRelay() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.relay == nil {
		l.relay = &relayService{sessions: map[string]*relayEntry{}, allowed: map[string]time.Time{}, idle: relayIdle, max: relayMaxSessions}
	}
}

func (l *Listener) relaySvc() *relayService {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.relay
}

// handleRelayReq answers one request datagram; invalid ones are ignored.
func (l *Listener) handleRelayReq(b []byte, src net.Addr) {
	rs := l.relaySvc()
	if rs == nil || len(b) < 1+len(relayMagic)+relayHeader+3 || string(b[1:1+len(relayMagic)]) != relayMagic {
		return
	}
	h := b[1+len(relayMagic):]
	pub, ts, sig, target := h[:32], int64(binary.BigEndian.Uint64(h[32:40])), h[40:40+ed25519.SignatureSize], string(h[relayHeader:])
	if len(target) > relayMaxTarget {
		return
	}
	if d := time.Since(time.Unix(ts, 0)); d > relaySkew || d < -relaySkew {
		return
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), relaySigBytes(pub, ts, target), sig) || !rs.isAllowed(pub) {
		return
	}
	if h, p, err := net.SplitHostPort(target); err != nil || h == "" {
		return
	} else if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
		return
	}
	port, err := rs.open(src.String(), target)
	if err != nil {
		return
	}
	rep := make([]byte, 3)
	rep[0] = pktRelayRep
	binary.BigEndian.PutUint16(rep[1:], uint16(port))
	l.pc.WriteTo(rep, src)
}

func (rs *relayService) open(requester, target string) (int, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.closed {
		return 0, errors.New("closed")
	}
	now := time.Now()
	for k, e := range rs.sessions { // drop idle sessions
		if now.Sub(e.last) > rs.idle {
			e.s.Close()
			delete(rs.sessions, k)
		}
	}
	key := requester + "|" + target
	if e, ok := rs.sessions[key]; ok {
		e.last = now
		return e.s.front.LocalAddr().(*net.UDPAddr).Port, nil
	}
	if len(rs.sessions) >= rs.max {
		return 0, errors.New("relay busy")
	}
	r := NewRelay("")
	e := &relayEntry{last: now}
	r.Tap = func([]byte) { rs.mu.Lock(); e.last = time.Now(); rs.mu.Unlock() }
	s, err := r.NewSession(target)
	if err != nil {
		return 0, err
	}
	e.s = s
	rs.sessions[key] = e
	return s.front.LocalAddr().(*net.UDPAddr).Port, nil
}

func (rs *relayService) close() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.closed = true
	for _, e := range rs.sessions {
		e.s.Close()
	}
	rs.sessions = map[string]*relayEntry{}
}

// RequestRelay asks the relay node at relayAddr (host:port of its direct listener) for a session toward
// target. It returns the address the dialer should use. A node without relay enabled never answers.
func RequestRelay(priv ed25519.PrivateKey, relayAddr, target string, timeout time.Duration) (string, error) {
	ra, err := net.ResolveUDPAddr("udp", relayAddr)
	if err != nil {
		return "", err
	}
	c, err := net.DialUDP("udp", nil, ra)
	if err != nil {
		return "", err
	}
	defer c.Close()
	pub := []byte(priv.Public().(ed25519.PublicKey))
	ts := time.Now().Unix()
	req := append([]byte{pktRelayReq}, relayMagic...)
	req = append(req, pub...)
	req = binary.BigEndian.AppendUint64(req, uint64(ts))
	req = append(req, ed25519.Sign(priv, relaySigBytes(pub, ts, target))...)
	req = append(req, target...)
	c.SetDeadline(time.Now().Add(timeout))
	for tries := 0; tries < 3; tries++ {
		if _, err := c.Write(req); err != nil {
			return "", err
		}
		c.SetReadDeadline(time.Now().Add(timeout / 3))
		buf := make([]byte, 16)
		n, err := c.Read(buf)
		if err != nil {
			continue
		}
		if n == 3 && buf[0] == pktRelayRep {
			return net.JoinHostPort(ra.IP.String(), strconv.Itoa(int(binary.BigEndian.Uint16(buf[1:3])))), nil
		}
	}
	return "", errors.New("relay did not answer")
}
