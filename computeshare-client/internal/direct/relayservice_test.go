package direct

import (
	"testing"
	"time"
)

func TestRelayServiceRefusedWithoutEnable(t *testing.T) {
	_, priv := keys(t)
	l, err := Listen(priv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := RequestRelay(l.Endpoints()[0], "127.0.0.1:9", 600*time.Millisecond); err == nil {
		t.Fatal("node without --relay opened a session")
	}
}

func TestRelayServiceCapAndGarbage(t *testing.T) {
	_, priv := keys(t)
	l, err := Listen(priv, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.EnableRelay()
	l.relay.max = 2
	ep := l.Endpoints()[0]
	for _, tg := range []string{"127.0.0.1:1001", "127.0.0.1:1002"} {
		if _, err := RequestRelay(ep, tg, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RequestRelay(ep, "127.0.0.1:1003", 600*time.Millisecond); err == nil {
		t.Fatal("session cap not enforced")
	}
	if _, err := RequestRelay(ep, "not-an-address", 600*time.Millisecond); err == nil {
		t.Fatal("bad target accepted")
	}
}
