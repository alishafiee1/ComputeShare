package main

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
)

func TestDeviceKeyCreatedAndReused(t *testing.T) {
	t.Setenv("CS_CONFIG_DIR", filepath.Join(t.TempDir(), "cs"))
	k1, err := loadDeviceKey()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := loadDeviceKey()
	if err != nil || !k1.Equal(k2) {
		t.Fatal("key changed", err)
	}
	if st, _ := os.Stat(filepath.Join(cfgDir(), "device.key")); st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatal("mode", st.Mode())
	}
}

func fakeBroker(t *testing.T, introCode int) (*httptest.Server, *[]string) {
	var seen []string
	var pub ed25519.PublicKey
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/peers/endpoints", func(w http.ResponseWriter, r *http.Request) {
		var q proto.PeerEndpointsRequest
		json.NewDecoder(r.Body).Decode(&q)
		pub, _ = proto.DecodePubkey(q.Pubkey)
		if q.Kind != "client" || q.ID != q.Pubkey || !proto.Verify(q.Pubkey, proto.PeerEndpointsBytes(q.ID, q.Kind, q.Endpoints, q.TS), q.Sig) {
			w.WriteHeader(401)
			return
		}
		seen = append(seen, "endpoints")
		json.NewEncoder(w).Encode(proto.PeerResponse{Code: "OK"})
	})
	mux.HandleFunc("POST /v1/peers/introduce", func(w http.ResponseWriter, r *http.Request) {
		var q proto.PeerIntroduceRequest
		json.NewDecoder(r.Body).Decode(&q)
		if !proto.Verify(proto.EncodePubkey(pub), proto.PeerIntroduceBytes(q.From, q.To, q.TS), q.Sig) || q.To != "mypc" {
			w.WriteHeader(401)
			return
		}
		if introCode != 200 {
			w.WriteHeader(introCode)
			return
		}
		seen = append(seen, "introduce")
		json.NewEncoder(w).Encode(proto.PeerResponse{Code: "OK", Introduction: &proto.Introduction{PeerID: "n_1", Kind: "node", Pubkey: "k", Endpoints: []string{"1.2.3.4:5"}}})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s, &seen
}

func TestDirectSource(t *testing.T) {
	t.Setenv("CS_CONFIG_DIR", t.TempDir())
	s, seen := fakeBroker(t, 200)
	priv, intro := directSource(Config{API: s.URL}, "mypc.cs")
	if priv == nil || intro == nil || intro.PeerID != "n_1" || len(*seen) != 2 {
		t.Fatal(priv != nil, intro, *seen)
	}
	k, _ := loadDeviceKey()
	if !k.Equal(priv) {
		t.Fatal("not the stored key")
	}
	_ = time.Now
}

func TestDirectSourceFailures(t *testing.T) {
	t.Setenv("CS_CONFIG_DIR", t.TempDir())
	for _, code := range []int{404, 500} {
		s, _ := fakeBroker(t, code)
		if p, i := directSource(Config{API: s.URL}, "mypc"); p != nil || i != nil {
			t.Fatal(code, "expected empty")
		}
	}
	if p, i := directSource(Config{API: "http://127.0.0.1:1"}, "mypc"); p != nil || i != nil {
		t.Fatal("unreachable")
	}
	if p, i := directSource(Config{}, "mypc"); p != nil || i != nil {
		t.Fatal("no api")
	}
	bad := httptest.NewServer(http.NotFoundHandler()) // old server without the routes
	defer bad.Close()
	if p, i := directSource(Config{API: bad.URL}, "mypc"); p != nil || i != nil {
		t.Fatal("old server")
	}
}
