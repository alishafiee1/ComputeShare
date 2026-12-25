package direct

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Stream turns a datagram-preserving net.Conn (like the one from Dial/Accept,
// where packets may be lost, duplicated or reordered) into a reliable, ordered
// byte stream that behaves like a net.Conn. Each side must wrap its end.
//
// Wire format of every frame (one datagram):
//
//	DATA: 1 | seq u32 | payload
//	FIN : 3 | seq u32 (no payload; takes one sequence number, so it arrives after all data)
//	ACK : 2 | cumulative u32 (everything below it arrived) | seq u32 (the one just received)
//
// The sender keeps up to streamWindow unacknowledged packets and resends any
// that stay unacknowledged for streamRTO. The receiver buffers out-of-order
// packets and hands bytes to Read strictly in order.
const (
	frameData byte = 1
	frameAck  byte = 2
	frameFin  byte = 3

	frameHdr     = 9
	streamMSS    = maxPayload - frameHdr // one frame must fit one direct packet
	streamWindow = 64
	streamRTO    = 200 * time.Millisecond
	maxResends   = 100 // ~20s without an ack: the path is dead
	closeFlush   = 2 * time.Second
)

type segment struct {
	data   []byte
	sentAt time.Time
	tries  int
	fin    bool
}

type Stream struct {
	c net.Conn

	mu   sync.Mutex
	cond *sync.Cond

	// sender
	nextSeq uint32
	unacked map[uint32]*segment

	// receiver
	rnext   uint32
	ooo     map[uint32][]byte
	rbuf    []byte
	finAt   uint32 // seq of the peer's FIN, valid if finSeen
	finSeen bool
	eof     bool // everything before the peer's FIN was delivered

	err     error // sticky; set once the stream is unusable
	rdl     time.Time
	wdl     time.Time
	closing bool // Close started: our FIN is queued, no more Writes
	closed  bool
	done    chan struct{}
}

// NewStream starts the reliability layer on c. Closing the Stream closes c.
func NewStream(c net.Conn) *Stream {
	s := &Stream{c: c, unacked: map[uint32]*segment{}, ooo: map[uint32][]byte{}, done: make(chan struct{})}
	s.cond = sync.NewCond(&s.mu)
	go s.recvLoop()
	go s.resendLoop()
	return s
}

// ErrBroken is the sticky error of a stream that was dropped without a normal close.
var ErrBroken = errors.New("direct: connection broken")

// Abnormal reports whether err from a Stream's Read/Write means the path broke (lost peer, resend
// timeout, socket error, Abort). A normal end (io.EOF from the peer's Close, or our own Close) is not.
func Abnormal(err error) bool {
	return err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed)
}

// Abort drops the stream at once, without a FIN: readers and writers get ErrBroken, and the underlying
// conn is released so the listener forgets it.
func (s *Stream) Abort() {
	s.mu.Lock()
	s.abortLocked(ErrBroken)
	s.mu.Unlock()
}

func (s *Stream) abortLocked(err error) {
	s.fail(err)
	if !s.closed {
		s.closed = true
		close(s.done)
		go s.c.Close()
	}
}

func (s *Stream) fail(err error) {
	if s.err == nil {
		s.err = err
	}
	s.cond.Broadcast()
}

func (s *Stream) sendData(seq uint32, data []byte) {
	f := make([]byte, 0, frameHdr+len(data))
	f = append(f, frameData)
	f = binary.BigEndian.AppendUint32(f, seq)
	f = append(f, data...)
	s.c.Write(f)
}

func (s *Stream) sendFin(seq uint32) {
	f := []byte{frameFin}
	f = binary.BigEndian.AppendUint32(f, seq)
	s.c.Write(f)
}

func (s *Stream) sendAck(cum, seq uint32) {
	f := []byte{frameAck}
	f = binary.BigEndian.AppendUint32(f, cum)
	f = binary.BigEndian.AppendUint32(f, seq)
	s.c.Write(f)
}

func (s *Stream) recvLoop() {
	buf := make([]byte, 2048)
	for {
		n, err := s.c.Read(buf)
		if err != nil {
			s.mu.Lock()
			if s.closed {
				err = net.ErrClosed
			}
			s.fail(err)
			s.mu.Unlock()
			return
		}
		if n < 5 {
			continue
		}
		switch buf[0] {
		case frameData, frameFin:
			seq := binary.BigEndian.Uint32(buf[1:5])
			isFin := buf[0] == frameFin
			payload := append([]byte(nil), buf[5:n]...)
			s.mu.Lock()
			if seq >= s.rnext && seq < s.rnext+4*streamWindow {
				if isFin {
					s.finSeen, s.finAt = true, seq
				}
				if _, dup := s.ooo[seq]; !dup {
					s.ooo[seq] = payload
				}
				for {
					p, ok := s.ooo[s.rnext]
					if !ok {
						break
					}
					delete(s.ooo, s.rnext)
					if s.finSeen && s.rnext == s.finAt {
						s.eof = true
					} else {
						s.rbuf = append(s.rbuf, p...)
					}
					s.rnext++
				}
				s.cond.Broadcast()
			}
			cum := s.rnext
			s.mu.Unlock()
			s.sendAck(cum, seq) // also for duplicates: our earlier ack may be lost
		case frameAck:
			if n < frameHdr {
				continue
			}
			cum := binary.BigEndian.Uint32(buf[1:5])
			seq := binary.BigEndian.Uint32(buf[5:9])
			s.mu.Lock()
			for q := range s.unacked {
				if q < cum {
					delete(s.unacked, q)
				}
			}
			delete(s.unacked, seq)
			s.cond.Broadcast()
			s.mu.Unlock()
		}
	}
}

func (s *Stream) resendLoop() {
	t := time.NewTicker(streamRTO / 4)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-t.C:
			s.mu.Lock()
			for seq, sg := range s.unacked {
				if now.Sub(sg.sentAt) < streamRTO {
					continue
				}
				if sg.tries++; sg.tries > maxResends {
					s.abortLocked(os.ErrDeadlineExceeded)
					break
				}
				sg.sentAt = now
				if sg.fin {
					s.sendFin(seq)
				} else {
					s.sendData(seq, sg.data)
				}
			}
			s.mu.Unlock()
		}
	}
}

// waitLocked waits on the condition until the deadline dl (zero = none).
// It reports false if the deadline has passed.
func (s *Stream) waitLocked(dl time.Time) bool {
	if !dl.IsZero() {
		d := time.Until(dl)
		if d <= 0 {
			return false
		}
		tm := time.AfterFunc(d, func() { s.mu.Lock(); s.cond.Broadcast(); s.mu.Unlock() })
		defer tm.Stop()
	}
	s.cond.Wait()
	return true
}

func (s *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.rbuf) == 0 {
		if s.eof && !s.closed {
			return 0, io.EOF
		}
		if s.err != nil {
			return 0, s.err
		}
		if !s.rdl.IsZero() && !time.Now().Before(s.rdl) {
			return 0, os.ErrDeadlineExceeded
		}
		s.waitLocked(s.rdl)
	}
	n := copy(p, s.rbuf)
	s.rbuf = s.rbuf[n:]
	if len(s.rbuf) == 0 {
		s.rbuf = nil
	}
	return n, nil
}

func (s *Stream) Write(p []byte) (int, error) {
	total := 0
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(p) > 0 {
		for len(s.unacked) >= streamWindow {
			if s.err != nil {
				return total, s.err
			}
			if !s.wdl.IsZero() && !time.Now().Before(s.wdl) {
				return total, os.ErrDeadlineExceeded
			}
			s.waitLocked(s.wdl)
		}
		if s.err != nil || s.closing || s.closed {
			if s.err == nil {
				return total, net.ErrClosed
			}
			return total, s.err
		}
		chunk := p
		if len(chunk) > streamMSS {
			chunk = p[:streamMSS]
		}
		data := append([]byte(nil), chunk...)
		seq := s.nextSeq
		s.nextSeq++
		s.unacked[seq] = &segment{data: data, sentAt: time.Now()}
		s.sendData(seq, data)
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

// Close queues a FIN after the outstanding data, waits briefly for everything
// (FIN included) to be acknowledged, then closes the underlying connection.
// The peer reads the remaining data and then gets io.EOF.
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return nil
	}
	s.closing = true
	if s.err == nil {
		seq := s.nextSeq
		s.nextSeq++
		s.unacked[seq] = &segment{sentAt: time.Now(), fin: true}
		s.sendFin(seq)
	}
	dl := time.Now().Add(closeFlush)
	for len(s.unacked) > 0 && s.err == nil && time.Now().Before(dl) {
		s.waitLocked(dl)
	}
	s.closed = true
	s.fail(net.ErrClosed)
	s.mu.Unlock()
	close(s.done)
	return s.c.Close()
}

func (s *Stream) LocalAddr() net.Addr  { return s.c.LocalAddr() }
func (s *Stream) RemoteAddr() net.Addr { return s.c.RemoteAddr() }

func (s *Stream) SetDeadline(t time.Time) error {
	s.SetReadDeadline(t)
	return s.SetWriteDeadline(t)
}

func (s *Stream) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	s.rdl = t
	s.cond.Broadcast()
	s.mu.Unlock()
	return nil
}

func (s *Stream) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	s.wdl = t
	s.cond.Broadcast()
	s.mu.Unlock()
	return nil
}

var _ net.Conn = (*Stream)(nil)
var _ io.ReadWriteCloser = (*Stream)(nil)
