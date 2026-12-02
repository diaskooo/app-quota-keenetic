package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

func TestRCIAccessInStatus(t *testing.T) {
	f := trafficFake()
	f.Acc = router.Access{Mode: router.AccessLegacy}
	svc := newTrafficService(t, f)
	if got := svc.Status().RCI.Mode; got != router.AccessLegacy {
		t.Errorf("status rci mode = %q, want legacy", got)
	}
	if err := svc.SetRCIToken(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if len(f.TokenSets) != 1 || f.TokenSets[0] != "" {
		t.Errorf("router calls = %q, want one automatic issue", f.TokenSets)
	}
	if got := svc.Status().RCI; got.Mode != router.AccessToken || !got.Own {
		t.Errorf("status rci = %+v, want appquota's token", got)
	}
}

func TestSetRCITokenError(t *testing.T) {
	f := trafficFake()
	f.TokenErr = router.ErrBadToken
	svc := newTrafficService(t, f)
	if err := svc.SetRCIToken(context.Background(), "x"); !errors.Is(err, router.ErrBadToken) {
		t.Errorf("err = %v, want ErrBadToken", err)
	}
}

func TestPollErrorWhenRouterWantsToken(t *testing.T) {
	f := trafficFake()
	f.StErr = &router.AuthError{Code: 401}
	svc := newTrafficService(t, f)
	if err := svc.Cycle(context.Background()); !errors.Is(err, router.ErrRCIAuth) {
		t.Fatalf("cycle err = %v, want ErrRCIAuth", err)
	}
	if e := svc.Status().LastError; !strings.Contains(e, "rci: HTTP 401") || !strings.Contains(e, "токен доступа") {
		t.Errorf("last error = %q", e)
	}
}

func TestRevokeRCITokenReportsFailure(t *testing.T) {
	f := trafficFake()
	f.RevokeErr = errors.New("rci: timeout")
	var buf bytes.Buffer
	dir := t.TempDir()
	svc, err := New(Options{Router: f, Config: testConfig(t, tablet), Now: func() time.Time { return trafficNow },
		Paths: Paths{Config: filepath.Join(dir, "c.json"), State: filepath.Join(dir, "s.json"), History: filepath.Join(dir, "h.json")},
		Log:   log.New(&buf, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.RevokeRCIToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "повторите удаление") || !strings.Contains(err.Error(), "Токены доступа") {
		t.Errorf("err = %v, want a failure that tells to retry", err)
	}
	if f.Revoked != 1 {
		t.Errorf("revoke calls = %d, want 1", f.Revoked)
	}
	if !strings.Contains(buf.String(), "токен доступа appquota не удалён") {
		t.Errorf("log = %q", buf.String())
	}
}
