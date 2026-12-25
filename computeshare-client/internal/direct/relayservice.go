package direct

import (
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"
)

// Relay request protocol, carried on the node's direct UDP socket (only when the node runs with --relay):
//
//	request: [pktRelayReq] "CSRELAY1" <target host:port>        (target at most 64 bytes)
//	reply:   [pktRelayRep] <uint16 big-endian port of the session front socket>
//
// The client combines the port with the relay host it already knows. Any other shape is dropped silently.
const (
	pktRelayReq byte = 4
	pktRelayRep byte = 5

	relayMagic       = "CSRELAY1"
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
}

// EnableRelay lets this listener open relay sessions for other peers (csnode run --relay).
// Without it relay requests are ignored.
func (l *Listener) EnableRelay() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.relay == nil {
		l.relay = &relayService{sessions: map[string]*relayEntry{}, idle: relayIdle, max: relayMaxSessions}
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
	if rs == nil || len(b) < 1+len(relayMagic)+3 || string(b[1:1+len(relayMagic)]) != relayMagic {
		return
	}
	target := string(b[1+len(relayMagic):])
	if len(target) > relayMaxTarget {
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
func RequestRelay(relayAddr, target string, timeout time.Duration) (string, error) {
	ra, err := net.ResolveUDPAddr("udp", relayAddr)
	if err != nil {
		return "", err
	}
	c, err := net.DialUDP("udp", nil, ra)
	if err != nil {
		return "", err
	}
	defer c.Close()
	req := append([]byte{pktRelayReq}, relayMagic+target...)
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
