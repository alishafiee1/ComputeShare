package main

import (
	"net"
	"sync"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
)

const (
	redialDelay = 300 * time.Millisecond
	maxRedials  = 3 // total per session, so a flapping path cannot loop forever
)

// resilientConn wraps a direct stream. When it breaks abnormally (not a normal close or EOF) it asks
// redial once for a fresh connection (new registration + introduction + one direct try, else the server)
// and carries on with it. Only a direct connection is rebuilt; a server connection is left alone.
type resilientConn struct {
	redial func() (net.Conn, bool, error)
	delay  time.Duration

	mu     sync.Mutex
	cur    net.Conn
	direct bool
	redone int
	closed bool
}

func newResilientConn(c net.Conn, viaDirect bool, redial func() (net.Conn, bool, error)) *resilientConn {
	return &resilientConn{cur: c, direct: viaDirect, redial: redial, delay: redialDelay}
}

func (r *resilientConn) get() net.Conn { r.mu.Lock(); defer r.mu.Unlock(); return r.cur }

// swap replaces old with a new connection; false means there is nothing to continue on.
func (r *resilientConn) swap(old net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != old { // the other direction already rebuilt it
		return true
	}
	if r.closed || !r.direct || r.redone >= maxRedials {
		return false
	}
	r.redone++
	old.Close()
	time.Sleep(r.delay)
	nc, via, err := r.redial()
	if err != nil || nc == nil {
		return false
	}
	r.cur, r.direct = nc, via
	return true
}

func (r *resilientConn) Read(p []byte) (int, error) {
	for {
		c := r.get()
		n, err := c.Read(p)
		if err == nil || n > 0 || !direct.Abnormal(err) || !r.swap(c) {
			return n, err
		}
	}
}

func (r *resilientConn) Write(p []byte) (int, error) {
	for {
		c := r.get()
		n, err := c.Write(p)
		if err == nil || !direct.Abnormal(err) || !r.swap(c) {
			return n, err
		}
	}
}

func (r *resilientConn) Close() error {
	r.mu.Lock()
	r.closed = true
	c := r.cur
	r.mu.Unlock()
	return c.Close()
}
