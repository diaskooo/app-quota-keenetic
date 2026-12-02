package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// LANServer serves the page on the optional home-network address and can move it while running.
type LANServer struct {
	handler http.Handler
	logf    func(format string, a ...any)

	mu   sync.Mutex
	srv  *http.Server
	ln   net.Listener
	addr string
}

// NewLANServer returns a stopped server for the handler; logf receives serve errors.
func NewLANServer(h http.Handler, logf func(format string, a ...any)) *LANServer {
	return &LANServer{handler: h, logf: logf}
}

// Bind serves on addr ("" = stop). The new address is taken before the old one is released, so a failure leaves
// the old one working. The old server finishes its requests in the background: the request that moved the
// address may itself have come through it.
func (l *LANServer) Bind(addr string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if addr == l.addr {
		return nil
	}
	var next *http.Server
	var ln net.Listener
	if addr != "" {
		var err error
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		next = &http.Server{Handler: RequireHost(l.handler, addr), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := next.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				l.logf("http %s: %v", addr, err)
			}
		}()
	}
	if old := l.srv; old != nil {
		l.ln.Close() // the port is free at once: the same address can be bound again right away
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			old.Shutdown(ctx)
		}()
	}
	l.srv, l.ln, l.addr = next, ln, addr
	return nil
}

// Shutdown stops serving (at exit).
func (l *LANServer) Shutdown(ctx context.Context) error {
	l.mu.Lock()
	srv := l.srv
	l.srv, l.ln, l.addr = nil, nil, ""
	l.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}
