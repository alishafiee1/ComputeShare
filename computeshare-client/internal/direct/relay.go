package direct

import (
	"net"
	"sync"
	"sync/atomic"
)

// Relay is a third node that carries sealed datagrams between two peers. It holds no keys and never
// parses a packet: it only copies bytes. Each session owns two sockets:
//
//	dialer <-> front [Relay] back <-> listener
//
// The dialer uses Session.Addr() as its endpoint; the listener is reached at the address given to
// NewSession. The peers' own handshake and NaCl box run end to end through it, so no change to Dial
// or Listen is needed.
type Relay struct {
	// Tap, if set, sees every byte slice the relay forwards (for tests and metrics).
	Tap  func([]byte)
	host string
	mu   sync.Mutex
	list []*Session
}

// Session is one relayed pairing.
type Session struct {
	front, back net.PacketConn
	listener    net.Addr
	dialer      atomic.Pointer[net.UDPAddr]
	once        sync.Once
}

// NewRelay returns a relay whose sockets bind to host (e.g. "127.0.0.1").
func NewRelay(host string) *Relay { return &Relay{host: host} }

// NewSession opens a session that forwards the dialer's datagrams to listenerAddr and back.
func (r *Relay) NewSession(listenerAddr string) (*Session, error) {
	la, err := net.ResolveUDPAddr("udp", listenerAddr)
	if err != nil {
		return nil, err
	}
	front, err := net.ListenPacket("udp", net.JoinHostPort(r.host, "0"))
	if err != nil {
		return nil, err
	}
	back, err := net.ListenPacket("udp", net.JoinHostPort(r.host, "0"))
	if err != nil {
		front.Close()
		return nil, err
	}
	s := &Session{front: front, back: back, listener: la}
	tap := r.Tap
	if tap == nil {
		tap = func([]byte) {}
	}
	go s.pump(front, func(b []byte, src net.Addr) {
		tap(b)
		s.dialer.Store(src.(*net.UDPAddr))
		back.WriteTo(b, la)
	})
	go s.pump(back, func(b []byte, src net.Addr) {
		tap(b)
		if d := s.dialer.Load(); d != nil && src.String() == la.String() {
			front.WriteTo(b, d)
		}
	})
	r.mu.Lock()
	r.list = append(r.list, s)
	r.mu.Unlock()
	return s, nil
}

func (s *Session) pump(pc net.PacketConn, forward func([]byte, net.Addr)) {
	buf := make([]byte, 2048)
	for {
		n, src, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		forward(buf[:n], src)
	}
}

// Addr is the endpoint the dialer should put in its introduction.
func (s *Session) Addr() string { return s.front.LocalAddr().String() }

func (s *Session) Close() {
	s.once.Do(func() { s.front.Close(); s.back.Close() })
}

// Close ends every session.
func (r *Relay) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.list {
		s.Close()
	}
	r.list = nil
}
