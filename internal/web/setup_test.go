package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/update"
)

// fakeMaint is a controller that can also update and remove appquota.
type fakeMaint struct {
	*fakeCtl
	sys    System
	rel    update.Release
	err    error
	tag    string
	remove int
}

func (m *fakeMaint) System() System { return m.sys }
func (m *fakeMaint) CheckUpdate(ctx context.Context) (update.Release, error) {
	return m.rel, m.err
}
func (m *fakeMaint) Update(ctx context.Context, tag string) error {
	m.tag = tag
	return m.err
}
func (m *fakeMaint) Remove(ctx context.Context) error {
	m.remove++
	return m.err
}

func TestSetupActions(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		body      string
		err       error
		code      int
		wantCalls []string
	}{
		{"enable ntce", "/api/ntce/enable", ``, nil, http.StatusOK, []string{"ntce"}},
		{"enable ntce, router error", "/api/ntce/enable", ``, errors.New("rci: timeout"), http.StatusBadGateway, []string{"ntce"}},
		{"publish", "/api/publish", `{"on":true}`, nil, http.StatusOK, []string{"publish:true"}},
		{"unpublish", "/api/publish", `{"on":false}`, nil, http.StatusOK, []string{"publish:false"}},
		{"publish without KeenDNS", "/api/publish", `{"on":true}`, service.ErrNoKeenDNS, http.StatusConflict, []string{"publish:true"}},
		{"publish bad body", "/api/publish", `{}`, nil, http.StatusBadRequest, nil},
		{"issue rci token", "/api/rci-token", `{"token":""}`, nil, http.StatusOK, []string{"rci-token:"}},
		{"set rci token", "/api/rci-token", `{"token":"abc"}`, nil, http.StatusOK, []string{"rci-token:abc"}},
		{"rci token rejected", "/api/rci-token", `{"token":"abc"}`, fmt.Errorf("%w: роутер его не принял", router.ErrBadToken), http.StatusBadRequest, []string{"rci-token:abc"}},
		{"rci token, router error", "/api/rci-token", `{"token":""}`, errors.New("ndmc: no such command"), http.StatusBadGateway, []string{"rci-token:"}},
		{"rci token bad body", "/api/rci-token", `{}`, nil, http.StatusBadRequest, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCtl{st: healthy(), setupErr: tc.err}
			rec := do(signedIn(t, f), http.MethodPost, tc.path, tc.body, true)
			if rec.Code != tc.code {
				t.Fatalf("code = %d, want %d: %s", rec.Code, tc.code, rec.Body)
			}
			if !slices.Equal(f.calls, tc.wantCalls) {
				t.Errorf("calls = %q, want %q", f.calls, tc.wantCalls)
			}
		})
	}
}

func TestMaintenanceRoutesNeedAMaintainer(t *testing.T) {
	h := signedIn(t, &fakeCtl{st: healthy()})
	for _, p := range []string{"/api/system", "/api/update"} {
		if rec := do(h, http.MethodGet, p, "", false); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without a maintainer: code %d, want 404", p, rec.Code)
		}
	}
}

func TestUpdateAndRemove(t *testing.T) {
	m := &fakeMaint{fakeCtl: &fakeCtl{st: healthy()},
		sys: System{Version: "v0.1.1", Arch: "mipsel", Install: update.MethodOpt, CanUpdate: true, CanRemove: true},
		rel: update.Release{Current: "v0.1.1", Latest: "v0.2.0", Newer: true}}
	h := signedIn(t, m)

	rec := do(h, http.MethodGet, "/api/system", "", false)
	var sys System
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &sys) != nil || sys != m.sys {
		t.Fatalf("system: %d %s", rec.Code, rec.Body)
	}
	rec = do(h, http.MethodGet, "/api/update", "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"latest":"v0.2.0"`) {
		t.Fatalf("check update: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, http.MethodPost, "/api/update", `{"tag":"v0.2.0"}`, false); rec.Code != http.StatusForbidden {
		t.Errorf("update without the request header: code %d, want 403", rec.Code)
	}
	rec = do(h, http.MethodPost, "/api/update", `{"tag":"v0.2.0"}`, true)
	if rec.Code != http.StatusOK || m.tag != "v0.2.0" {
		t.Errorf("update: %d %s, tag %q", rec.Code, rec.Body, m.tag)
	}
	if rec := do(h, http.MethodPost, "/api/update", `{}`, true); rec.Code != http.StatusBadRequest {
		t.Errorf("update without tag: code %d, want 400", rec.Code)
	}
	rec = do(h, http.MethodPost, "/api/remove", ``, true)
	if rec.Code != http.StatusOK || m.remove != 1 {
		t.Errorf("remove: %d %s, calls %d", rec.Code, rec.Body, m.remove)
	}

	m.sys.CanRemove, m.sys.Install = false, update.MethodPackage
	rec = do(h, http.MethodPost, "/api/remove", ``, true)
	if rec.Code != http.StatusConflict || m.remove != 1 || !strings.Contains(rec.Body.String(), "opkg remove") {
		t.Errorf("remove of a package: %d %s, calls %d", rec.Code, rec.Body, m.remove)
	}
}

func TestMaintenanceRequiresSession(t *testing.T) {
	h := NewHandler(&fakeMaint{fakeCtl: &fakeCtl{st: healthy()}}, testNow)
	for _, p := range []string{"/api/system", "/api/update"} {
		if rec := do(h, http.MethodGet, p, "", false); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a session: code %d, want 401", p, rec.Code)
		}
	}
	if rec := do(h, http.MethodPost, "/api/remove", "", true); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST /api/remove without a session: code %d, want 401", rec.Code)
	}
}
