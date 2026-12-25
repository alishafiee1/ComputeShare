package direct

import (
	"context"
	"errors"
	"net"
	"time"
)

// ServeLoop accepts direct streams from peerPubkey and hands each to handle in its own goroutine
// (handle returns when the session ends), so a second session never waits for the first. It returns nil when ctx ends and
// the error from the listener once it is closed. wait is how long one accept waits before ctx is checked again.
func ServeLoop(ctx context.Context, l *Listener, peerPubkey string, wait time.Duration, handle func(net.Conn)) error {
	if wait <= 0 {
		wait = time.Second
	}
	for ctx.Err() == nil {
		nc, err := l.AcceptStream(peerPubkey, wait)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			if _, ok := err.(interface{ Timeout() bool }); ok || errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err // e.g. a malformed peer key: retrying would spin
		}
		go handle(nc)
	}
	return nil
}
