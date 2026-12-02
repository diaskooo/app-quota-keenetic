package web

import (
	"context"
	"net"
	"net/http"
	"testing"
)

// freeAddr returns a loopback address with a port nobody listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func get(addr string) (int, error) {
	resp, err := http.Get("http://" + addr + "/api/health")
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func TestLANServerMovesAddress(t *testing.T) {
	l := NewLANServer(NewHandler(&fakeCtl{st: healthy()}, testNow), t.Logf)
	defer l.Shutdown(context.Background())
	a, b := freeAddr(t), freeAddr(t)

	if err := l.Bind(a); err != nil {
		t.Fatal(err)
	}
	if code, err := get(a); err != nil || code != http.StatusOK {
		t.Fatalf("on %s: %d %v", a, code, err)
	}
	if err := l.Bind(b); err != nil {
		t.Fatal(err)
	}
	if code, err := get(b); err != nil || code != http.StatusOK {
		t.Fatalf("on %s: %d %v", b, code, err)
	}
	if _, err := get(a); err == nil {
		t.Errorf("old address %s still served", a)
	}
	// back to the old address at once: its port was released synchronously
	if err := l.Bind(a); err != nil {
		t.Fatalf("rebind %s: %v", a, err)
	}
	if err := l.Bind(""); err != nil {
		t.Fatal(err)
	}
	if _, err := get(a); err == nil {
		t.Error("still served after Bind(\"\")")
	}
}

func TestLANServerKeepsOldAddressWhenNewFails(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	l := NewLANServer(NewHandler(&fakeCtl{st: healthy()}, testNow), t.Logf)
	defer l.Shutdown(context.Background())
	a := freeAddr(t)
	if err := l.Bind(a); err != nil {
		t.Fatal(err)
	}
	if err := l.Bind(busy.Addr().String()); err == nil {
		t.Fatal("bind to a busy port succeeded")
	}
	if code, err := get(a); err != nil || code != http.StatusOK {
		t.Errorf("old address after a failed move: %d %v", code, err)
	}
}
