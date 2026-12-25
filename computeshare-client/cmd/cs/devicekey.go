package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alishafiee1/computeshare-client/proto"
)

const directTimeout = 5 * time.Second

// loadDeviceKey reads cfgDir()/device.key (an ed25519 seed, mode 0600) and creates it when missing.
func loadDeviceKey() (ed25519.PrivateKey, error) {
	dir := cfgDir()
	path := filepath.Join(dir, "device.key")
	if b, err := os.ReadFile(path); err == nil {
		if len(b) != ed25519.SeedSize {
			return nil, fmt.Errorf("%s is damaged", path)
		}
		return ed25519.NewKeyFromSeed(b), nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, seed, 0o600); err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// peerPost sends a signed JSON body to the broker and decodes the PeerResponse.
func peerPost(ctx context.Context, c Config, path string, body any) (*proto.PeerResponse, error) {
	b, _ := json.Marshal(body)
	u := strings.TrimRight(c.API, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIHost != "" {
		if pu, err := url.Parse(u); err == nil && net.ParseIP(pu.Hostname()) != nil {
			req.Host = c.APIHost
		}
	}
	resp, err := httpClient(c).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var pr proto.PeerResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&pr); err != nil || resp.StatusCode != 200 {
		return nil, fmt.Errorf("server answered %d", resp.StatusCode)
	}
	return &pr, nil
}

// registerClient tells the broker this client's key (no addresses). id is the encoded public key.
func registerClient(ctx context.Context, c Config, priv ed25519.PrivateKey) (string, error) {
	pub := proto.EncodePubkey(priv.Public().(ed25519.PublicKey))
	ts := time.Now().Unix()
	eps := []string{}
	_, err := peerPost(ctx, c, "/v1/peers/endpoints", proto.PeerEndpointsRequest{
		ID: pub, Kind: "client", Pubkey: pub, Endpoints: eps, TS: ts,
		Sig: proto.Sign(priv, proto.PeerEndpointsBytes(pub, "client", eps, ts)),
	})
	return pub, err
}

// introduceTo asks the broker to introduce this client to the node called name.
func introduceTo(ctx context.Context, c Config, priv ed25519.PrivateKey, id, name string) (*proto.Introduction, error) {
	in, _, err := introduceWithRelays(ctx, c, priv, id, name)
	return in, err
}

// introduceWithRelays is introduceTo that also returns the relay nodes the server listed (card 029).
func introduceWithRelays(ctx context.Context, c Config, priv ed25519.PrivateKey, id, name string) (*proto.Introduction, []proto.Introduction, error) {
	ts := time.Now().Unix()
	pr, err := peerPost(ctx, c, "/v1/peers/introduce", proto.PeerIntroduceRequest{
		From: id, To: name, TS: ts, Sig: proto.Sign(priv, proto.PeerIntroduceBytes(id, name, ts)),
	})
	if err != nil {
		return nil, nil, err
	}
	if pr.Introduction == nil {
		return nil, nil, fmt.Errorf("empty introduction")
	}
	return pr.Introduction, pr.Relays, nil
}

// directSource returns the device key and the node's introduction. Any failure gives nil, nil
// (one short line on stderr) so cs proxy keeps using the server.
func directSource(c Config, name string) (ed25519.PrivateKey, *proto.Introduction) {
	p, i, _ := directSourceRelays(c, name)
	return p, i
}

// directSourceRelays is directSource plus the relay list from the introduction answer.
func directSourceRelays(c Config, name string) (ed25519.PrivateKey, *proto.Introduction, []proto.Introduction) {
	if c.API == "" {
		return nil, nil, nil
	}
	fail := func(err error) (ed25519.PrivateKey, *proto.Introduction, []proto.Introduction) {
		fmt.Fprintf(os.Stderr, "direct path unavailable (%v); using the server\n", err)
		return nil, nil, nil
	}
	priv, err := loadDeviceKey()
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), directTimeout)
	defer cancel()
	id, err := registerClient(ctx, c, priv)
	if err != nil {
		return fail(err)
	}
	intro, relays, err := introduceWithRelays(ctx, c, priv, id, strings.TrimSuffix(name, ".cs"))
	if err != nil {
		return fail(err)
	}
	return priv, intro, relays
}
