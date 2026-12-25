package main

import (
	"crypto/ed25519"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/client/trust"
	"github.com/alishafiee1/computeshare-client/proto"
	"golang.org/x/crypto/ssh"
)

// Routes cs can really try (card 028). A path through another node does not exist yet, so it is not listed.
const (
	routeDirect = "direct"
	routeServer = "server"
)

// jumpErr marks a failure to reach the server itself (exit code 3 in cs proxy).
type jumpErr struct{ error }

// jumpConn closes the ssh client to the server together with the forwarded connection.
type jumpConn struct {
	net.Conn
	cl *ssh.Client
}

func (j jumpConn) Close() error { err := j.Conn.Close(); j.cl.Close(); return err }

// jumpDial opens <name>:22 through the broker jump.
func jumpDial(c Config, name string) (net.Conn, error) {
	h, p := jumpArgs(c)
	cl, err := ssh.Dial("tcp", net.JoinHostPort(h, p), &ssh.ClientConfig{User: "join", HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 15 * time.Second})
	if err != nil {
		return nil, &jumpErr{err}
	}
	nc, err := cl.Dial("tcp", net.JoinHostPort(strings.TrimSuffix(name, ".cs"), "22"))
	if err != nil {
		cl.Close()
		return nil, err
	}
	return jumpConn{nc, cl}, nil
}

// probeRoute really tries the paths in order (direct, then server) and reports the first that connects.
func probeRoute(priv ed25519.PrivateKey, intro *proto.Introduction, timeout time.Duration, jump func() (net.Conn, error)) (string, error) {
	nc, viaDirect, err := connectProxy(priv, intro, timeout, jump)
	if err != nil {
		return "", err
	}
	nc.Close()
	if viaDirect {
		return routeDirect, nil
	}
	return routeServer, nil
}

// statusText is the one-line answer of cs status.
func statusText(name, route string, err error) string {
	switch {
	case err != nil || route == "":
		return name + ": وصل نیست"
	case route == routeDirect:
		return name + ": مستقیم"
	}
	return name + ": سرور"
}

// connectArgs builds the ssh arguments of cs ssh; on the direct route only the ProxyCommand changes
// (cs proxy), so the *.cs settings, key checks and the user stay the same.
func connectArgs(c Config, name, route, self string, rest []string) []string {
	args := sshBase(c)
	if route == routeDirect {
		args[1] = fmt.Sprintf("ProxyCommand=%q proxy %%n", self)
	}
	args = append(args, c.User+"@"+strings.ToLower(name)+".cs")
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	return append(args, rest...)
}

func probeNode(c Config, name string) (string, error) {
	priv, intro := directSource(c, name)
	return probeRoute(priv, intro, 5*time.Second, func() (net.Conn, error) { return jumpDial(c, name) })
}

func connectCmd(a []string) {
	if len(a) < 1 {
		usage()
	}
	c := load()
	if trust.Load(cfgDir()).Fingerprint(a[0]) == "" {
		fmt.Fprintln(os.Stderr, tofuWarning(a[0]))
	}
	route, err := probeNode(c, a[0])
	if err != nil {
		die(3, "%s", statusText(a[0], "", err))
	}
	self, err := os.Executable()
	if err != nil {
		self = "cs"
	}
	run("ssh", connectArgs(c, a[0], route, self, a[1:]))
}

func statusCmd(a []string) {
	if len(a) != 1 {
		usage()
	}
	route, err := probeNode(load(), a[0])
	fmt.Println(statusText(a[0], route, err))
	if err != nil {
		os.Exit(1)
	}
}
