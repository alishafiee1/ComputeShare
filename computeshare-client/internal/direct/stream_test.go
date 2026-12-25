package direct

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	mrand "math/rand"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

// lossyConn is one end of an in-memory datagram link that drops, duplicates
// and reorders (random delay) the packets it sends.
type lossyConn struct {
	in     chan []byte
	peer   *lossyConn
	mu     sync.Mutex
	rng    *mrand.Rand
	drop   float64
	closed chan struct{}
	once   sync.Once
}

func lossyPair(seed int64, drop float64) (*lossyConn, *lossyConn) {
	a := &lossyConn{in: make(chan []byte, 4096), rng: mrand.New(mrand.NewSource(seed)), drop: drop, closed: make(chan struct{})}
	b := &lossyConn{in: make(chan []byte, 4096), rng: mrand.New(mrand.NewSource(seed + 1)), drop: drop, closed: make(chan struct{})}
	a.peer, b.peer = b, a
	return a, b
}

func (c *lossyConn) Write(p []byte) (int, error) {
	pkt := append([]byte(nil), p...)
	c.mu.Lock()
	drop := c.rng.Float64() < c.drop
	dup := c.rng.Float64() < 0.05
	d1 := time.Duration(c.rng.Intn(30)) * time.Millisecond // random delay => reordering
	d2 := time.Duration(c.rng.Intn(30)) * time.Millisecond
	c.mu.Unlock()
	if drop {
		return len(p), nil
	}
	deliver := func(d time.Duration) {
		time.AfterFunc(d, func() {
			select {
			case c.peer.in <- pkt:
			default:
			}
		})
	}
	deliver(d1)
	if dup {
		deliver(d2)
	}
	return len(p), nil
}

func (c *lossyConn) Read(p []byte) (int, error) {
	select {
	case b := <-c.in:
		return copy(p, b), nil
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *lossyConn) Close() error                     { c.once.Do(func() { close(c.closed) }); return nil }
func (c *lossyConn) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (c *lossyConn) RemoteAddr() net.Addr             { return &net.UDPAddr{} }
func (c *lossyConn) SetDeadline(time.Time) error      { return nil }
func (c *lossyConn) SetReadDeadline(time.Time) error  { return nil }
func (c *lossyConn) SetWriteDeadline(time.Time) error { return nil }

func TestStreamSurvivesLossReorderDuplicates(t *testing.T) {
	ca, cb := lossyPair(42, 0.2)
	a, b := NewStream(ca), NewStream(cb)
	defer a.Close()
	defer b.Close()

	want := make([]byte, 150_000)
	rand.Read(want)
	back := make([]byte, 40_000)
	rand.Read(back)

	var wg sync.WaitGroup
	write := func(s *Stream, data []byte) {
		defer wg.Done()
		// odd-sized writes exercise chunking
		for len(data) > 0 {
			n := 7919
			if n > len(data) {
				n = len(data)
			}
			if _, err := s.Write(data[:n]); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			data = data[n:]
		}
	}
	read := func(s *Stream, n int) []byte {
		s.SetReadDeadline(time.Now().Add(30 * time.Second))
		got := make([]byte, n)
		if _, err := io.ReadFull(s, got); err != nil {
			t.Errorf("read: %v", err)
		}
		return got
	}

	wg.Add(2)
	go write(a, want)
	go write(b, back)
	var gotAB, gotBA []byte
	var rw sync.WaitGroup
	rw.Add(2)
	go func() { defer rw.Done(); gotAB = read(b, len(want)) }()
	go func() { defer rw.Done(); gotBA = read(a, len(back)) }()
	rw.Wait()
	wg.Wait()

	if !bytes.Equal(gotAB, want) {
		t.Fatal("a->b data differs")
	}
	if !bytes.Equal(gotBA, back) {
		t.Fatal("b->a data differs")
	}
}

func TestStreamReadDeadline(t *testing.T) {
	ca, cb := lossyPair(1, 0)
	a, b := NewStream(ca), NewStream(cb)
	defer a.Close()
	defer b.Close()
	a.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err := a.Read(make([]byte, 8))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("want deadline error, got %v", err)
	}
}

func TestStreamCloseGivesPeerEOFAfterData(t *testing.T) {
	ca, cb := lossyPair(7, 0.2)
	a, b := NewStream(ca), NewStream(cb)
	defer b.Close()

	want := make([]byte, 30_000)
	rand.Read(want)
	if _, err := a.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	b.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(b)
	if err != nil {
		t.Fatalf("want clean EOF, got %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("data lost before EOF: got %d of %d bytes", len(got), len(want))
	}
}

func TestStreamCloseWithNoDataGivesEOF(t *testing.T) {
	ca, cb := lossyPair(9, 0)
	a, b := NewStream(ca), NewStream(cb)
	defer b.Close()
	a.Close()
	b.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := b.Read(make([]byte, 10)); err != io.EOF {
		t.Fatalf("want io.EOF, got %v", err)
	}
}
