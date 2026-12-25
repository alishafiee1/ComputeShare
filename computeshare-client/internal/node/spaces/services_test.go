package spaces

import (
	"errors"
	"strings"
	"testing"
)

func TestServicesRegisterGetPersist(t *testing.T) {
	t.Setenv("CSNODE_DIR", t.TempDir())
	if err := NewServices().Register("web-1", "alice", 8080); err != nil {
		t.Fatal(err)
	}
	r := NewServices() // rebuilt: must read the file
	s, err := r.Get("web-1")
	if err != nil || s.Space != "alice" || s.Port != 8080 {
		t.Fatalf("got %+v %v", s, err)
	}
	l, _ := r.List()
	if len(l) != 1 {
		t.Fatalf("list %v", l)
	}
	if _, err := r.Get("nope"); !errors.Is(err, ErrServiceNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
}

func TestServicesDuplicateKeepsOld(t *testing.T) {
	t.Setenv("CSNODE_DIR", t.TempDir())
	r := NewServices()
	r.Register("db", "alice", 5432)
	if err := r.Register("db", "bob", 3306); err == nil {
		t.Fatal("duplicate accepted")
	}
	s, _ := r.Get("db")
	if s.Space != "alice" || s.Port != 5432 {
		t.Fatalf("old entry changed: %+v", s)
	}
}

func TestServicesInvalid(t *testing.T) {
	t.Setenv("CSNODE_DIR", t.TempDir())
	r := NewServices()
	for _, n := range []string{"Web", "a b", "a.b", "a/b", "", "-a", strings.Repeat("a", 33)} {
		if r.Register(n, "alice", 80) == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	for _, p := range []int{0, 65536, -1} {
		if r.Register("ok", "alice", p) == nil {
			t.Errorf("port %d accepted", p)
		}
	}
	if r.Register("ok", "", 80) == nil {
		t.Error("empty space accepted")
	}
	if err := r.Register(strings.Repeat("a", 32), "alice", 65535); err != nil {
		t.Fatal(err)
	}
}

func TestServicesRemove(t *testing.T) {
	t.Setenv("CSNODE_DIR", t.TempDir())
	r := NewServices()
	r.Register("web", "alice", 80)
	if err := r.Remove("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get("web"); !errors.Is(err, ErrServiceNotFound) {
		t.Fatal("still there")
	}
	if !errors.Is(r.Remove("web"), ErrServiceNotFound) {
		t.Fatal("remove missing should fail")
	}
}
