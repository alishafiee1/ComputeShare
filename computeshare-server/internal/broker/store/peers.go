package store

import (
	"encoding/json"
	"errors"
	"strings"
)

// Direct-connect peers (card 024). A node's key is NOT copied here: it stays in nodes.device_pubkey
// and the peers row only carries owner/endpoints/last_seen. A client's key lives in peers.pubkey.

var (
	ErrPeerKind   = errors.New("peer kind must be node or client")
	ErrPeerKeyDup = errors.New("pubkey already registered for another device")
	ErrPeerNoNode = errors.New("node not found")
)

type Peer struct {
	ID        string
	Kind      string
	Owner     string
	Pubkey    string
	Endpoints []string
	LastSeen  int64
}

// RegisterPeer inserts or updates a device. For kind=node, id must be an existing node id and pubkey is ignored
// (taken from nodes.device_pubkey). For kind=client, pubkey is required and unique across all clients.
func (s *Store) RegisterPeer(id, kind, owner, pubkey string, endpoints []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case "node":
		var n int
		s.db.QueryRow(`SELECT COUNT(*) FROM nodes WHERE id=?`, id).Scan(&n)
		if n == 0 {
			return ErrPeerNoNode
		}
		pubkey = ""
	case "client":
		if pubkey == "" || id == "" {
			return errors.New("client needs id and pubkey")
		}
	default:
		return ErrPeerKind
	}
	if endpoints == nil {
		endpoints = []string{}
	}
	eps, _ := json.Marshal(endpoints)
	_, err := s.db.Exec(`INSERT INTO peers(id,kind,owner,pubkey,last_endpoints,last_seen) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET owner=excluded.owner, pubkey=excluded.pubkey, last_endpoints=excluded.last_endpoints, last_seen=excluded.last_seen
		WHERE peers.kind=excluded.kind`, id, kind, owner, pubkey, string(eps), s.now())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrPeerKeyDup
	}
	return err
}

// DeletePeer removes a peer row (a node also disappears from the list when its node row is deleted).
func (s *Store) DeletePeer(id string) error {
	_, err := s.db.Exec(`DELETE FROM peers WHERE id=?`, id)
	return err
}

// IntroduciblePeers lists devices that may be introduced: not deleted, not banned (bans table / node status).
func (s *Store) IntroduciblePeers() ([]Peer, error) {
	rows, err := s.db.Query(`SELECT p.id,p.kind,p.owner,
		CASE WHEN p.kind='node' THEN COALESCE(n.device_pubkey,'') ELSE p.pubkey END,
		p.last_endpoints,p.last_seen,COALESCE(n.name_key,''),COALESCE(n.status,''),n.id IS NULL
		FROM peers p LEFT JOIN nodes n ON p.kind='node' AND n.id=p.id ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	var out []Peer
	for rows.Next() {
		var p Peer
		var eps, nameKey, status string
		var missing bool
		if err := rows.Scan(&p.ID, &p.Kind, &p.Owner, &p.Pubkey, &eps, &p.LastSeen, &nameKey, &status, &missing); err != nil {
			rows.Close()
			return nil, err
		}
		if p.Pubkey == "" || missing && p.Kind == "node" || status == "banned" {
			continue
		}
		json.Unmarshal([]byte(eps), &p.Endpoints)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close() // MaxOpenConns=1: must release before IsBanned queries
	res := out[:0]
	for _, p := range out {
		if s.IsBanned("device", p.Pubkey) {
			continue
		}
		res = append(res, p)
	}
	return s.dropBannedNodeNames(res), nil
}

var ErrPeerUnknown = errors.New("peer not registered or banned")

// IntroduciblePeer returns one introducible peer (card 025); banned or missing devices give ErrPeerUnknown.
func (s *Store) IntroduciblePeer(id string) (*Peer, error) {
	ps, err := s.IntroduciblePeers()
	if err != nil {
		return nil, err
	}
	for i := range ps {
		if ps[i].ID == id {
			return &ps[i], nil
		}
	}
	return nil, ErrPeerUnknown
}

func (s *Store) dropBannedNodeNames(in []Peer) []Peer {
	res := in[:0]
	for _, p := range in {
		if p.Kind == "node" {
			var key string
			s.db.QueryRow(`SELECT name_key FROM nodes WHERE id=?`, p.ID).Scan(&key)
			if s.IsBanned("node", key) {
				continue
			}
		}
		res = append(res, p)
	}
	return res
}
