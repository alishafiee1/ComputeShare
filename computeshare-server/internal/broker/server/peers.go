package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"

	"github.com/alishafiee1/computeshare-server/internal/broker/limits"
	"github.com/alishafiee1/computeshare-server/internal/broker/store"
)

// Coordinator (card 025): introduces two devices to each other. Only keys and addresses move here,
// never user data. Pending introductions live in memory (lost on restart; devices simply ask again).

const (
	maxEndpoints   = 16
	maxEndpointLen = 100
	maxInbox       = 64
)

type peerState struct {
	mu       sync.Mutex
	inbox    map[string][]proto.Introduction
	observed map[string]string // device id -> external address the server last saw
	relay    map[string]bool   // node id -> announced it is ready to relay (card 029-b)
}

const maxRelays = 3

func (p *peerState) setRelay(id string, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.relay == nil {
		p.relay = map[string]bool{}
	}
	if on {
		p.relay[id] = true
	} else {
		delete(p.relay, id)
	}
}

func (p *peerState) isRelay(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.relay[id]
}

// relays returns up to maxRelays introducible nodes that announced relay readiness, never a or b.
// IntroduciblePeers already drops deleted and banned nodes.
func (s *Server) relays(a, b string) []proto.Introduction {
	out := []proto.Introduction{}
	ps, err := s.St.IntroduciblePeers()
	if err != nil {
		return out
	}
	for i := range ps {
		p := &ps[i]
		if p.Kind != "node" || p.ID == a || p.ID == b || !s.peers.isRelay(p.ID) {
			continue
		}
		out = append(out, s.intro(p))
		if len(out) == maxRelays {
			break
		}
	}
	return out
}

func (p *peerState) setObserved(id, ip string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.observed == nil {
		p.observed = map[string]string{}
	}
	p.observed[id] = ip
}

func (p *peerState) getObserved(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observed[id]
}

func (p *peerState) push(id string, in proto.Introduction) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inbox == nil {
		p.inbox = map[string][]proto.Introduction{}
	}
	q := p.inbox[id]
	if len(q) >= maxInbox {
		q = q[1:]
	}
	p.inbox[id] = append(q, in)
}

func (p *peerState) drain(id string) []proto.Introduction {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := p.inbox[id]
	delete(p.inbox, id)
	return q
}

func (s *Server) peerFail(w http.ResponseWriter, code int, c, msg string) {
	writeJSON(w, code, proto.PeerResponse{Code: c, Message: msg})
}

// peerGate applies the rate limit; it reports false after answering.
func (s *Server) peerGate(w http.ResponseWriter, r *http.Request) (string, bool) {
	ip := s.ClientIP(r)
	if s.Lim != nil && !s.Lim.Allow(limits.API, ip) {
		s.peerFail(w, 429, proto.CodeRateLimited, "too many requests")
		return ip, false
	}
	return ip, true
}

func (s *Server) intro(p *store.Peer) proto.Introduction {
	eps := p.Endpoints
	if eps == nil {
		eps = []string{}
	}
	return proto.Introduction{PeerID: p.ID, Kind: p.Kind, Pubkey: p.Pubkey, Endpoints: eps, Observed: s.peers.getObserved(p.ID)}
}

// handlePeerEndpoints: a device reports its addresses (and, for a client, its key).
func (s *Server) handlePeerEndpoints(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.peerGate(w, r)
	if !ok {
		return
	}
	var req proto.PeerEndpointsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.ID == "" {
		s.peerFail(w, 400, proto.CodeBadRequest, "invalid json")
		return
	}
	if len(req.Endpoints) > maxEndpoints {
		s.peerFail(w, 400, proto.CodeBadRequest, "too many endpoints")
		return
	}
	for _, e := range req.Endpoints {
		if e == "" || len(e) > maxEndpointLen {
			s.peerFail(w, 400, proto.CodeBadRequest, "bad endpoint")
			return
		}
	}
	if !proto.SkewOK(time.Now().Unix(), req.TS) {
		s.peerFail(w, 401, proto.CodeClockSkew, "clock skew too large")
		return
	}
	var key string
	switch req.Kind {
	case "node":
		nd, err := s.St.NodeByID(req.ID)
		if err != nil {
			s.peerFail(w, 401, proto.CodeBadRequest, "unknown device")
			return
		}
		if nd.Status == "banned" || s.St.IsBanned("node", proto.NameKey(nd.Name)) || s.St.IsBanned("device", nd.DevicePubkey) {
			s.peerFail(w, 403, proto.CodeNodeBanned, "device banned")
			return
		}
		key = nd.DevicePubkey
	case "client":
		key = req.Pubkey
		if key == "" {
			s.peerFail(w, 400, proto.CodeBadRequest, "client needs pubkey")
			return
		}
		if s.St.IsBanned("device", key) {
			s.peerFail(w, 403, proto.CodeNodeBanned, "device banned")
			return
		}
		// An existing id may only be updated by the same key (no takeover).
		if ex, err := s.St.IntroduciblePeer(req.ID); err == nil && (ex.Kind != "client" || ex.Pubkey != key) {
			s.peerFail(w, 401, proto.CodeBadRequest, "id belongs to another key")
			return
		}
	default:
		s.peerFail(w, 400, proto.CodeBadRequest, "kind must be node or client")
		return
	}
	if !proto.Verify(key, proto.PeerEndpointsRelayBytes(req.ID, req.Kind, req.Endpoints, req.TS, req.RelayReady), req.Sig) {
		s.peerFail(w, 401, proto.CodeBadRequest, "bad signature")
		return
	}
	if err := s.St.RegisterPeer(req.ID, req.Kind, req.Owner, key, req.Endpoints); err != nil {
		if errors.Is(err, store.ErrPeerKeyDup) {
			s.peerFail(w, 409, proto.CodeBadRequest, err.Error())
			return
		}
		s.peerFail(w, 400, proto.CodeBadRequest, err.Error())
		return
	}
	s.peers.setObserved(req.ID, ip)
	s.peers.setRelay(req.ID, req.Kind == "node" && req.RelayReady)
	writeJSON(w, 200, proto.PeerResponse{Code: "OK", Observed: ip})
}

// handlePeerIntroduce: From asks to reach To. Both get an introduction about the other.
func (s *Server) handlePeerIntroduce(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.peerGate(w, r)
	if !ok {
		return
	}
	var req proto.PeerIntroduceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.From == "" || req.To == "" {
		s.peerFail(w, 400, proto.CodeBadRequest, "invalid json")
		return
	}
	if !proto.SkewOK(time.Now().Unix(), req.TS) {
		s.peerFail(w, 401, proto.CodeClockSkew, "clock skew too large")
		return
	}
	from, err := s.St.IntroduciblePeer(req.From)
	if err != nil || !proto.Verify(from.Pubkey, proto.PeerIntroduceBytes(req.From, req.To, req.TS), req.Sig) {
		s.peerFail(w, 401, proto.CodeBadRequest, "unknown device or bad signature")
		return
	}
	if req.From == req.To {
		s.peerFail(w, 400, proto.CodeBadRequest, "cannot introduce a device to itself")
		return
	}
	to, err := s.St.IntroduciblePeer(req.To)
	if err != nil {
		// cs only knows a node by name (GET /v1/nodes has no node_id): treat To as a node name.
		// The signature above already covers To exactly as sent.
		if nd, nerr := s.St.NodeByName(req.To); nerr == nil {
			to, err = s.St.IntroduciblePeer(nd.ID)
		}
	}
	if err != nil {
		s.peerFail(w, 404, proto.CodeBadRequest, "target not available")
		return
	}
	s.peers.setObserved(from.ID, ip)
	toIntro, fromIntro := s.intro(to), s.intro(from)
	s.peers.push(from.ID, toIntro)
	s.peers.push(to.ID, fromIntro)
	relays := s.relays(from.ID, to.ID)
	// each chosen relay learns the requester's key (Kind "relay-user": old nodes ignore it, they serve only "client")
	for _, rl := range relays {
		s.peers.push(rl.PeerID, proto.Introduction{PeerID: from.ID, Kind: "relay-user", Pubkey: from.Pubkey, Endpoints: []string{}})
	}
	writeJSON(w, 200, proto.PeerResponse{Code: "OK", Observed: ip, Introduction: &toIntro, Relays: relays})
}

// handlePeerInbox: GET ?id=&ts=&sig= returns and clears the device's pending introductions.
func (s *Server) handlePeerInbox(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.peerGate(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	id, sig := q.Get("id"), q.Get("sig")
	ts, err := strconv.ParseInt(q.Get("ts"), 10, 64)
	if id == "" || err != nil {
		s.peerFail(w, 400, proto.CodeBadRequest, "need id, ts, sig")
		return
	}
	if !proto.SkewOK(time.Now().Unix(), ts) {
		s.peerFail(w, 401, proto.CodeClockSkew, "clock skew too large")
		return
	}
	p, err := s.St.IntroduciblePeer(id)
	if err != nil || !proto.Verify(p.Pubkey, proto.PeerInboxBytes(id, ts), sig) {
		s.peerFail(w, 401, proto.CodeBadRequest, "unknown device or bad signature")
		return
	}
	s.peers.setObserved(id, ip)
	list := s.peers.drain(id)
	if list == nil {
		list = []proto.Introduction{}
	}
	writeJSON(w, 200, proto.PeerResponse{Code: "OK", Observed: ip, Introductions: list})
}
