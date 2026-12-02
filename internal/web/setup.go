package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/update"
)

// System describes the installation for the "Settings" page.
type System struct {
	Version   string `json:"version"`
	Arch      string `json:"arch"`
	Install   string `json:"install"`    // update.MethodPackage, MethodEntware or MethodOpt
	CanUpdate bool   `json:"can_update"` // the page can install a new release
	CanRemove bool   `json:"can_remove"` // the page can remove appquota (not a package: opkg owns its files)
}

// Maintainer updates and removes appquota from the page. Optional: a Controller that also implements it gets
// the /api/system, /api/update and /api/remove methods (the real service does, the demo does too).
type Maintainer interface {
	System() System
	CheckUpdate(ctx context.Context) (update.Release, error)
	// Update installs release tag and restarts the service (after the response is sent).
	Update(ctx context.Context, tag string) error
	// Remove takes appquota's changes off the router, then stops the service and deletes its files.
	Remove(ctx context.Context) error
}

// setupRoutes are the installation actions of the page: switch the traffic classifier on, publish the page on
// KeenDNS, update, remove.
func setupRoutes(mux *http.ServeMux, c Controller) {
	mux.HandleFunc("POST /api/ntce/enable", func(w http.ResponseWriter, r *http.Request) {
		if err := c.EnableNTCE(r.Context()); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, c.Status())
	})
	mux.HandleFunc("POST /api/publish", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			On *bool `json:"on"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.On == nil {
			writeError(w, http.StatusBadRequest, `ожидается {"on": true|false}`)
			return
		}
		err := c.SetPublish(r.Context(), *req.On)
		switch {
		case errors.Is(err, service.ErrNoKeenDNS):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
		default:
			writeJSON(w, http.StatusOK, c.Status())
		}
	})

	mux.HandleFunc("POST /api/rci-token", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Token *string `json:"token"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Token == nil {
			writeError(w, http.StatusBadRequest, `ожидается {"token": "…"} ("" — выпустить новый)`)
			return
		}
		err := c.SetRCIToken(r.Context(), *req.Token)
		switch {
		case errors.Is(err, router.ErrBadToken):
			writeError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
		default:
			writeJSON(w, http.StatusOK, c.Status())
		}
	})

	m, ok := c.(Maintainer)
	if !ok {
		return
	}
	mux.HandleFunc("GET /api/system", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, m.System())
	})
	mux.HandleFunc("GET /api/update", func(w http.ResponseWriter, r *http.Request) {
		rel, err := m.CheckUpdate(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rel)
	})
	mux.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tag string `json:"tag"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Tag == "" {
			writeError(w, http.StatusBadRequest, `ожидается {"tag": "v1.2.3"}`)
			return
		}
		if !m.System().CanUpdate {
			writeError(w, http.StatusConflict, "обновление из веб-интерфейса недоступно для этой сборки")
			return
		}
		if err := m.Update(r.Context(), req.Tag); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"restarting": true, "version": req.Tag})
	})
	mux.HandleFunc("POST /api/remove", func(w http.ResponseWriter, r *http.Request) {
		if !m.System().CanRemove {
			writeError(w, http.StatusConflict, "appquota установлен пакетом opkg: удалите его командой opkg remove appquota в SSH Entware")
			return
		}
		if err := m.Remove(r.Context()); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": true, "install": m.System().Install})
	})
}
