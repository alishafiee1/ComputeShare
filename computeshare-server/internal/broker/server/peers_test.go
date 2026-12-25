package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
	"github.com/alishafiee1/computeshare-server/internal/broker/store"
)

type dev struct {
	id   string
	priv ed25519.PrivateKey
	pub  string
}

func newDev(id string) dev {
	p, k, _ := ed25519.GenerateKey(rand.Reader)
	return dev{id, k, proto.EncodePubkey(p)}
}

func peerEnv(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Server{St: st}
}

func post(t *testing.T, h http.HandlerFunc, body any) (int, proto.PeerResponse) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/", bytes.NewReader(b))
	req.RemoteAddr = "203.0.113.7:4000"
	h(rec, req)
	var resp proto.PeerResponse
	json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp
}

func (s *Server) report(t *testing.T, d dev, eps []string, ts int64) (int, proto.PeerResponse) {
	sig := proto.Sign(d.priv, proto.PeerEndpointsBytes(d.id, "client", eps, ts))
	return post(t, s.handlePeerEndpoints, proto.PeerEndpointsRequest{ID: d.id, Kind: "client", Pubkey: d.pub, Endpoints: eps, TS: ts, Sig: sig})
}

func (s *Server) inbox(d dev) (int, proto.PeerResponse) {
	ts := time.Now().Unix()
	q := url.Values{"id": {d.id}, "ts": {itoa(ts)}, "sig": {proto.Sign(d.priv, proto.PeerInboxBytes(d.id, ts))}}
	rec := httptest.NewRecorder()
	s.handlePeerInbox(rec, httptest.NewRequest("GET", "/?"+q.Encode(), nil))
	var resp proto.PeerResponse
	json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestPeersIntroduceBothSides(t *testing.T) {
	s := peerEnv(t)
	a, b := newDev("a"), newDev("b")
	now := time.Now().Unix()
	if c, _ := s.report(t, a, []string{"10.0.0.1:1"}, now); c != 200 {
		t.Fatal(c)
	}
	if c, r := s.report(t, b, []string{"10.0.0.2:2"}, now); c != 200 || r.Observed != "203.0.113.7" {
		t.Fatal(c, r)
	}
	sig := proto.Sign(a.priv, proto.PeerIntroduceBytes("a", "b", now))
	c, r := post(t, s.handlePeerIntroduce, proto.PeerIntroduceRequest{From: "a", To: "b", TS: now, Sig: sig})
	if c != 200 || r.Introduction == nil || r.Introduction.Pubkey != b.pub || r.Introduction.Endpoints[0] != "10.0.0.2:2" || r.Introduction.Observed == "" {
		t.Fatal(c, r)
	}
	_, ib := s.inbox(b)
	if len(ib.Introductions) != 1 || ib.Introductions[0].PeerID != "a" || ib.Introductions[0].Pubkey != a.pub || ib.Introductions[0].Endpoints[0] != "10.0.0.1:1" {
		t.Fatalf("%+v", ib)
	}
	if _, again := s.inbox(b); len(again.Introductions) != 0 {
		t.Fatal("inbox not cleared")
	}
	if _, ia := s.inbox(a); len(ia.Introductions) != 1 || ia.Introductions[0].PeerID != "b" {
		t.Fatalf("%+v", ia)
	}
}

func TestPeersRejectBadAuth(t *testing.T) {
	s := peerEnv(t)
	a, b, evil := newDev("a"), newDev("b"), newDev("evil")
	now := time.Now().Unix()
	s.report(t, a, nil, now)
	s.report(t, b, nil, now)
	// wrong signature on endpoints
	sig := proto.Sign(evil.priv, proto.PeerEndpointsBytes("c", "client", nil, now))
	if c, _ := post(t, s.handlePeerEndpoints, proto.PeerEndpointsRequest{ID: "c", Kind: "client", Pubkey: a.pub, TS: now, Sig: sig}); c != 401 {
		t.Fatal("bad sig endpoints", c)
	}
	// stale timestamp
	if c, _ := s.report(t, a, nil, now-10000); c != 401 {
		t.Fatal("stale", c)
	}
	// takeover of an existing id with another key
	hijack := dev{"a", evil.priv, evil.pub}
	if c, _ := s.report(t, hijack, nil, now); c != 401 {
		t.Fatal("takeover", c)
	}
	// introduce signed by someone else
	bad := proto.Sign(evil.priv, proto.PeerIntroduceBytes("a", "b", now))
	if c, _ := post(t, s.handlePeerIntroduce, proto.PeerIntroduceRequest{From: "a", To: "b", TS: now, Sig: bad}); c != 401 {
		t.Fatal("bad sig introduce", c)
	}
	// inbox without signature
	rec := httptest.NewRecorder()
	s.handlePeerInbox(rec, httptest.NewRequest("GET", "/?id=a&ts="+itoa(now)+"&sig=", nil))
	if rec.Code != 401 {
		t.Fatal("inbox", rec.Code)
	}
}

func TestPeersBannedNotIntroduced(t *testing.T) {
	s := peerEnv(t)
	a, b := newDev("a"), newDev("b")
	now := time.Now().Unix()
	s.report(t, a, nil, now)
	s.report(t, b, nil, now)
	if err := s.St.Ban("device", b.pub, time.Hour, "test"); err != nil {
		t.Fatal(err)
	}
	sig := proto.Sign(a.priv, proto.PeerIntroduceBytes("a", "b", now))
	if c, _ := post(t, s.handlePeerIntroduce, proto.PeerIntroduceRequest{From: "a", To: "b", TS: now, Sig: sig}); c != 404 {
		t.Fatal("banned target introduced", c)
	}
	if c, _ := s.report(t, b, nil, now); c != 403 {
		t.Fatal("banned report", c)
	}
	if _, ia := s.inbox(a); len(ia.Introductions) != 0 {
		t.Fatal("a got an introduction")
	}
}

func TestPeersIntroduceByNodeName(t *testing.T) {
	s := peerEnv(t)
	a, n := newDev("a"), newDev("")
	now := time.Now().Unix()
	s.report(t, a, nil, now)
	_, tok, terr := s.St.TokenCreate("t", time.Hour, 1)
	if terr != nil {
		t.Fatal(terr)
	}
	nd, err := s.St.Register(&proto.RegisterRequest{Token: tok, Name: "MyPc", DevicePubkey: n.pub, HostKey: "hk", HostKeySig: "s", RegisteredAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	n.id = nd.ID
	nsig := proto.Sign(n.priv, proto.PeerEndpointsBytes(n.id, "node", []string{"10.0.0.9:9"}, now))
	if c, r := post(t, s.handlePeerEndpoints, proto.PeerEndpointsRequest{ID: n.id, Kind: "node", Endpoints: []string{"10.0.0.9:9"}, TS: now, Sig: nsig}); c != 200 {
		t.Fatal(c, r)
	}
	for _, to := range []string{"MyPc", "mypc"} {
		sig := proto.Sign(a.priv, proto.PeerIntroduceBytes("a", to, now))
		c, r := post(t, s.handlePeerIntroduce, proto.PeerIntroduceRequest{From: "a", To: to, TS: now, Sig: sig})
		if c != 200 || r.Introduction == nil || r.Introduction.PeerID != n.id || r.Introduction.Pubkey != n.pub {
			t.Fatal(to, c, r)
		}
	}
	if _, ib := s.inbox(n); len(ib.Introductions) != 2 || ib.Introductions[0].PeerID != "a" {
		t.Fatalf("%+v", ib)
	}
	sig := proto.Sign(a.priv, proto.PeerIntroduceBytes("a", "NoSuchNode", now))
	if c, _ := post(t, s.handlePeerIntroduce, proto.PeerIntroduceRequest{From: "a", To: "NoSuchNode", TS: now, Sig: sig}); c != 404 {
		t.Fatal("unknown name must be 404", c)
	}
}
