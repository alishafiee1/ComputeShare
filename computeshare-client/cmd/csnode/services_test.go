//go:build !windows

package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/alishafiee1/computeshare-client/internal/node/spaces"
)

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var b bytes.Buffer
	err := runServices(args, &b)
	return b.String(), err
}

func TestServicesCommand(t *testing.T) {
	t.Setenv("CSNODE_DIR", t.TempDir())

	out, err := run(t, "ls")
	if err != nil || !strings.Contains(out, "no services") {
		t.Fatalf("empty ls: %q %v", out, err)
	}
	if _, err := run(t, "add", "web", "--space", "ali", "--port", "8080"); err != nil {
		t.Fatal(err)
	}
	out, err = run(t, "ls")
	if err != nil || !strings.Contains(out, "web") || !strings.Contains(out, "ali") || !strings.Contains(out, "8080") {
		t.Fatalf("ls: %q %v", out, err)
	}
	out, err = run(t, "show", "web")
	if err != nil || !strings.Contains(out, "8080") {
		t.Fatalf("show: %q %v", out, err)
	}
	if _, err := run(t, "add", "web", "--space", "bob", "--port", "9"); err == nil {
		t.Fatal("duplicate accepted")
	}
	if _, err := run(t, "add", "Bad_Name", "--space", "ali", "--port", "80"); err == nil {
		t.Fatal("invalid name accepted")
	}
	if _, err := run(t, "add", "x", "--space", "ali", "--port", "70000"); err == nil {
		t.Fatal("invalid port accepted")
	}
	var ue usageError
	if _, err := run(t, "add", "x"); !errors.As(err, &ue) {
		t.Fatalf("missing flags should be a usage error: %v", err)
	}
	if _, err := run(t, "rm", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "show", "web"); !errors.Is(err, spaces.ErrServiceNotFound) {
		t.Fatalf("show after rm: %v", err)
	}
	if _, err := run(t, "rm", "web"); !errors.Is(err, spaces.ErrServiceNotFound) {
		t.Fatalf("rm twice: %v", err)
	}
}
