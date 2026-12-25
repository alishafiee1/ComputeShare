//go:build !windows

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/internal/direct"
	"github.com/alishafiee1/computeshare-client/internal/node/config"
	"github.com/alishafiee1/computeshare-client/internal/node/gateway"
	"github.com/alishafiee1/computeshare-client/proto"
)

func newPeerAgent(t *testing.T, server, nodeID string) (*agent, ed25519.PublicKey) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	l, err := direct.Listen(priv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	a := newAgent(&config.Config{Server: server, NodeID: nodeID}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.key, a.dl, a.gw = priv, l, &gateway.Gateway{}
	return a, pub
}

// 026-ز: the node announces its endpoints (signed by the device key), reads the inbox and starts one
// serve loop for the introduced client key, not two.
func TestNodeAnnouncesAndServesIntroducedClient(t *testing.T) {
	cliPub, _, _ := ed25519.GenerateKey(rand.Reader)
	cliKey := proto.EncodePubkey(cliPub)
	var nodeKey string
	var announced, polled atomic.Int32
	var gotEps atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/peers/endpoints":
			var req proto.PeerEndpointsRequest
			json.NewDecoder(r.Body).Decode(&req)
			if req.ID != "node-1" || req.Kind != "node" ||
				!proto.Verify(nodeKey, proto.PeerEndpointsBytes(req.ID, req.Kind, req.Endpoints, req.TS), req.Sig) {
				w.WriteHeader(401)
				json.NewEncoder(w).Encode(proto.PeerResponse{Code: "BAD"})
				return
			}
			gotEps.Store(req.Endpoints)
			announced.Add(1)
			json.NewEncoder(w).Encode(proto.PeerResponse{Code: "OK"})
		case "/v1/peers/inbox":
			q := r.URL.Query()
			var ts int64
			json.Unmarshal([]byte(q.Get("ts")), &ts)
			if q.Get("id") != "node-1" || !proto.Verify(nodeKey, proto.PeerInboxBytes("node-1", ts), q.Get("sig")) {
				w.WriteHeader(401)
				json.NewEncoder(w).Encode(proto.PeerResponse{Code: "BAD"})
				return
			}
			polled.Add(1)
			// the same introduction arrives on every poll, plus a node one that must be ignored
			json.NewEncoder(w).Encode(proto.PeerResponse{Code: "OK", Introductions: []proto.Introduction{
				{PeerID: "c1", Kind: "client", Pubkey: cliKey, Endpoints: []string{"1.2.3.4:5"}},
				{PeerID: "n2", Kind: "node", Pubkey: "ed25519:other"},
			}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	a, pub := newPeerAgent(t, srv.URL, "node-1")
	nodeKey = proto.EncodePubkey(pub)
	var mu sync.Mutex
	var started []string
	a.peers.announceEvery, a.peers.inboxEvery = time.Hour, 20*time.Millisecond
	a.peers.serve = func(ctx context.Context, p string) error {
		mu.Lock()
		started = append(started, p)
		mu.Unlock()
		<-ctx.Done()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.startPeers(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for polled.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if announced.Load() != 1 || polled.Load() < 3 {
		t.Fatalf("announced=%d polled=%d", announced.Load(), polled.Load())
	}
	if eps, _ := gotEps.Load().([]string); len(eps) == 0 || eps[0] != a.dl.Endpoints()[0] {
		t.Fatalf("endpoints %v", eps)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(started) != 1 || started[0] != cliKey {
		t.Fatalf("serve loops started: %v (want exactly the client key once)", started)
	}
}

// 026-ز R4: no listener or no node id → no request at all.
func TestNodeSendsNothingWithoutListenerOrNodeID(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a, _ := newPeerAgent(t, srv.URL, "")
	a.peers.announceEvery, a.peers.inboxEvery = 10*time.Millisecond, 10*time.Millisecond
	a.startPeers(ctx)
	b, _ := newPeerAgent(t, srv.URL, "node-1")
	b.dl = nil
	b.peers.announceEvery, b.peers.inboxEvery = 10*time.Millisecond, 10*time.Millisecond
	b.startPeers(ctx)
	time.Sleep(150 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("%d requests sent", hits.Load())
	}
}
