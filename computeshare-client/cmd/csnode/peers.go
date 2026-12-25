//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/node/register"
	"github.com/alishafiee1/computeshare-client/proto"
)

// Defaults for how often the node tells the broker its addresses and reads its inbox (card 026).
const (
	defaultAnnounceEvery = 3 * time.Minute
	defaultInboxEvery    = 3 * time.Second
)

// peerState is the direct-path bookkeeping of the agent: which client keys already have a serve loop.
type peerState struct {
	mu      sync.Mutex
	serving map[string]bool
	// overridable in tests
	announceEvery, inboxEvery time.Duration
	serve                     func(ctx context.Context, pub string) error
	http                      *http.Client
}

// startPeers announces the direct address and polls the inbox. It sends nothing unless the direct
// listener is open and the node is registered. Errors are only logged: the tunnel is never touched.
func (a *agent) startPeers(ctx context.Context) {
	if a.dl == nil || a.c.NodeID == "" || a.gw == nil {
		return
	}
	if a.peers.http == nil {
		a.peers.http = register.HTTPClient(a.c.CAFile)
	}
	go a.announceLoop(ctx)
	go a.inboxLoop(ctx)
}

func (a *agent) announceLoop(ctx context.Context) {
	every := a.peers.announceEvery
	if every <= 0 {
		every = defaultAnnounceEvery
	}
	for {
		if err := a.announceEndpoints(); err != nil {
			a.log.Warn("direct: announce failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (a *agent) inboxLoop(ctx context.Context) {
	every := a.peers.inboxEvery
	if every <= 0 {
		every = defaultInboxEvery
	}
	for {
		if err := a.pollInbox(ctx); err != nil {
			a.log.Warn("direct: inbox failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (a *agent) peerURL(path string) string { return strings.TrimRight(a.c.Server, "/") + path }

// announceEndpoints posts the listener's addresses, signed with the device key.
func (a *agent) announceEndpoints() error {
	if a.dl == nil || a.c.NodeID == "" {
		return nil
	}
	eps := a.dl.Endpoints()
	ts := time.Now().Unix()
	body, _ := json.Marshal(proto.PeerEndpointsRequest{ID: a.c.NodeID, Kind: "node", Endpoints: eps, TS: ts, RelayReady: a.relayReady,
		Sig: proto.Sign(a.key, proto.PeerEndpointsRelayBytes(a.c.NodeID, "node", eps, ts, a.relayReady))})
	resp, err := a.peers.http.Post(a.peerURL("/v1/peers/endpoints"), "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r proto.PeerResponse
	json.NewDecoder(resp.Body).Decode(&r)
	if resp.StatusCode != 200 || r.Code != "OK" {
		return fmt.Errorf("broker answered %d %s", resp.StatusCode, r.Code)
	}
	return nil
}

// relayAllowTTL is how long a server-introduced key may ask this node for relay sessions.
const relayAllowTTL = 10 * time.Minute

// pollInbox reads the introductions waiting for this node and starts a loop for each new client key.
func (a *agent) pollInbox(ctx context.Context) error {
	if a.dl == nil || a.c.NodeID == "" {
		return nil
	}
	ts := time.Now().Unix()
	q := url.Values{"id": {a.c.NodeID}, "ts": {strconv.FormatInt(ts, 10)},
		"sig": {proto.Sign(a.key, proto.PeerInboxBytes(a.c.NodeID, ts))}}
	resp, err := a.peers.http.Get(a.peerURL("/v1/peers/inbox") + "?" + q.Encode())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r proto.PeerResponse
	json.NewDecoder(resp.Body).Decode(&r)
	if resp.StatusCode != 200 || r.Code != "OK" {
		return fmt.Errorf("broker answered %d %s", resp.StatusCode, r.Code)
	}
	for _, in := range r.Introductions {
		if in.Kind == "relay-user" && in.Pubkey != "" {
			if a.relayReady {
				a.dl.AllowRelayKey(in.Pubkey, relayAllowTTL)
			}
			continue
		}
		if in.Kind == "client" && in.Pubkey != "" {
			a.startServing(ctx, in.Pubkey)
		}
	}
	return nil
}

// startServing runs one serve loop per client key; a key whose loop ended can be started again.
func (a *agent) startServing(ctx context.Context, pub string) {
	p := &a.peers
	p.mu.Lock()
	if p.serving[pub] {
		p.mu.Unlock()
		return
	}
	if p.serving == nil {
		p.serving = map[string]bool{}
	}
	p.serving[pub] = true
	p.mu.Unlock()
	serve := p.serve
	if serve == nil {
		serve = a.serveDirect
	}
	go func() {
		err := serve(ctx, pub)
		p.mu.Lock()
		delete(p.serving, pub)
		p.mu.Unlock()
		if err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("direct: serve loop ended", "err", err)
		}
	}()
}
