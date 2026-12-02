package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/update"
)

// While an update runs, a second update and a removal are refused: they would replace or remove the binary under it.
func TestMaintenanceSerializesUpdateAndRemove(t *testing.T) {
	asked, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-release // the first update hangs on its download
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	m := &maintenance{
		exit:   &exitCode{stop: func() {}},
		up:     &update.Updater{Download: srv.URL, Arch: "mipsel", Current: "v0.1.0", Binary: filepath.Join(dir, "sbin", "appquota")},
		layout: update.Layout{Root: dir},
		log:    log.New(io.Discard, "", 0),
	}
	first := make(chan error, 1)
	go func() { first <- m.Update(context.Background(), "v0.2.0") }()
	<-asked
	if err := m.Update(context.Background(), "v0.2.0"); !errors.Is(err, errBusy) {
		t.Errorf("second update: %v, want errBusy", err)
	}
	if err := m.Remove(context.Background()); !errors.Is(err, errBusy) {
		t.Errorf("removal during an update: %v, want errBusy", err)
	}
	close(release)
	if err := <-first; err == nil || errors.Is(err, errBusy) {
		t.Fatalf("first update: %v, want the download error", err)
	}
	// a failed update frees the way
	if m.busy.TryLock() {
		m.busy.Unlock()
	} else {
		t.Error("still busy after a failed update")
	}
}

// A reinstallation from the /opt archive (its marker file is there at start) switches a service switched off on the
// page back on, once; a start without the marker leaves the mark alone.
func TestReenableAfterUnpack(t *testing.T) {
	for _, unpacked := range []bool{true, false} {
		t.Run(map[bool]string{true: "archive unpacked", false: "plain start"}[unpacked], func(t *testing.T) {
			root := t.TempDir()
			stateDir := filepath.Join(root, "var", "appquota")
			st := store.NewState()
			st.Uninstalled = true
			if err := store.SaveState(filepath.Join(stateDir, "state.json"), st); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, filepath.FromSlash(reenableMarker))
			if unpacked {
				os.MkdirAll(filepath.Dir(marker), 0o755)
				if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			reenableAfterUnpack(root, stateDir, log.New(io.Discard, "", 0))
			got, err := store.LoadState(filepath.Join(stateDir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			if got.Uninstalled == unpacked {
				t.Errorf("uninstalled = %v after start (archive unpacked: %v)", got.Uninstalled, unpacked)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("marker left: %v", err)
			}
		})
	}
}

// A removal whose access token could not be revoked leaves the files, so it must leave the service enforcing (unless
// it was switched off on the page before); a retry finishes it.
func TestRemoveWithTokenNotRevoked(t *testing.T) {
	for _, wasOff := range []bool{false, true} {
		t.Run(map[bool]string{false: "enforcing", true: "switched off before"}[wasOff], func(t *testing.T) {
			f := router.NewFake()
			f.St.Synced = true
			f.RevokeErr = errors.New("rci: timeout")
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			if _, err := store.EnsureConfig(cfgPath); err != nil {
				t.Fatal(err)
			}
			cfg, err := store.LoadConfig(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(dir, "state.json")
			svc, err := service.New(service.Options{Router: f, Config: cfg, Mode: service.ModeRun, Log: log.New(io.Discard, "", 0),
				Paths: service.Paths{Config: cfgPath, State: statePath, History: filepath.Join(dir, "history.json")}})
			if err != nil {
				t.Fatal(err)
			}
			if wasOff {
				if err := svc.Uninstall(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			exited := false
			m := &maintenance{svc: svc, exit: &exitCode{stop: func() { exited = true }}, up: &update.Updater{},
				layout: update.Layout{Root: dir}, log: log.New(io.Discard, "", 0)}
			if err := m.Remove(context.Background()); err == nil || exited {
				t.Fatalf("removal: err %v, exiting %v; want a failure, the service running", err, exited)
			}
			st, err := store.LoadState(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if svc.Uninstalled() != wasOff || st.Uninstalled != wasOff {
				t.Errorf("switched off = %v (on disk %v), want %v", svc.Uninstalled(), st.Uninstalled, wasOff)
			}
			f.RevokeErr = nil
			if err := m.Remove(context.Background()); err != nil || !exited || f.Revoked != 2 {
				t.Errorf("retry: err %v, exiting %v, revoke calls %d", err, exited, f.Revoked)
			}
		})
	}
}
