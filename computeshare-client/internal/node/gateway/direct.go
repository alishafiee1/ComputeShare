//go:build !windows

package gateway

import (
	"net"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/proto"
)

// ServeDirect waits for the peer owning peerPubkey on l, then serves one SSH connection
// over a direct reliable stream (no broker in the path). It returns when the connection ends.
// The tunnel path (Serve called by the stream handler) is unchanged.
func (g *Gateway) ServeDirect(l *direct.Listener, peerPubkey string, wait time.Duration) error {
	nc, err := l.AcceptStream(peerPubkey, wait)
	if err != nil {
		return err
	}
	g.ServeDirectConn(nc)
	return nil
}

// ServeDirectConn serves one SSH connection on an accepted direct stream.
func (g *Gateway) ServeDirectConn(nc net.Conn) {
	ip := ""
	if h, _, err := net.SplitHostPort(nc.RemoteAddr().String()); err == nil {
		ip = h
	}
	g.Serve(nc, &proto.StreamOpen{Kind: "ssh", Via: "direct", SrcIP: ip, StartedAt: time.Now().Unix()})
}
