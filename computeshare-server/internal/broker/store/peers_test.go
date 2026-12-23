package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func addNode(t *testing.T, s *Store, id, name, key string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO nodes(id,name,name_key,device_pubkey,host_key,host_key_sig,registered_at) VALUES(?,?,?,?,'hk','sig',1)`, id, name, name, key); err != nil {
		t.Fatal(err)
	}
}

func TestPeerRegisterAndUpdate(t *testing.T) {
	s, _ := open(t)
	addNode(t, s, "n1", "pc", "nodekey")
	if err := s.RegisterPeer("n1", "node", "ali", "ignored", []string{"1.2.3.4:5"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterPeer("c1", "client", "ali", "ckey", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterPeer("c1", "client", "ali", "ckey2", []string{"9.9.9.9:1"}); err != nil {
		t.Fatal(err)
	}
	ps, err := s.IntroduciblePeers()
	if err != nil || len(ps) != 2 {
		t.Fatalf("%v %v", err, ps)
	}
	if ps[1].Pubkey != "nodekey" && ps[0].Pubkey != "nodekey" {
		t.Fatalf("%+v", ps)
	}
	if ps[0].ID != "c1" || ps[0].Pubkey != "ckey2" || ps[0].Endpoints[0] != "9.9.9.9:1" {
		t.Fatalf("%+v", ps)
	}
	if s.RegisterPeer("x", "bad", "", "k", nil) != ErrPeerKind || s.RegisterPeer("zz", "node", "", "", nil) != ErrPeerNoNode {
		t.Fatal("validation")
	}
}

func TestPeerDuplicateKey(t *testing.T) {
	s, _ := open(t)
	s.RegisterPeer("c1", "client", "a", "same", nil)
	if err := s.RegisterPeer("c2", "client", "b", "same", nil); err != ErrPeerKeyDup {
		t.Fatalf("got %v", err)
	}
}

func TestPeerBannedOrDeletedHidden(t *testing.T) {
	s, _ := open(t)
	addNode(t, s, "n1", "pc", "nk")
	addNode(t, s, "n2", "pc2", "nk2")
	s.RegisterPeer("n1", "node", "a", "", nil)
	s.RegisterPeer("n2", "node", "a", "", nil)
	s.RegisterPeer("c1", "client", "a", "ck", nil)
	s.RegisterPeer("c2", "client", "a", "ck2", nil)
	s.RegisterPeer("c3", "client", "a", "ck3", nil)
	s.SetNodeBanned("n1")
	s.Ban("device", "ck", 0, "x")
	s.DeletePeer("c2")
	s.db.Exec(`DELETE FROM nodes WHERE id='n2'`)
	ps, _ := s.IntroduciblePeers()
	if len(ps) != 1 || ps[0].ID != "c3" {
		t.Fatalf("%+v", ps)
	}
}

func TestMigrateV1KeepsDataAndAddsPeers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v1.db")
	db, _ := sql.Open("sqlite", "file:"+p)
	if _, err := db.Exec(v1Schema); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO nodes(id,name,name_key,device_pubkey,host_key,host_key_sig,port,status,registered_at) VALUES('n1','myPc','mypc','dk','hk','sig',40000,'offline',1)`)
	db.Close()
	for i := 0; i < 2; i++ { // second open = already-current db
		s, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RegisterPeer("n1", "node", "o", "", nil); err != nil {
			t.Fatal(err)
		}
		ps, _ := s.IntroduciblePeers()
		if len(ps) != 1 || ps[0].Pubkey != "dk" {
			t.Fatalf("%+v", ps)
		}
		s.Close()
	}
}
