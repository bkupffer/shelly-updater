// Package web serves the UI (via Home Assistant Ingress) and the firmware files.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/bkupffer/shelly-updater/internal/core"
	"github.com/bkupffer/shelly-updater/internal/firmware"
)

//go:embed static
var staticFS embed.FS

// IngressIP is the address the Home Assistant Supervisor proxies Ingress from.
const IngressIP = "172.30.32.2"

// Server is the HTTP handler.
type Server struct {
	Core       *core.Core
	Log        *slog.Logger
	UIAllowAll bool // allow the UI from any address (local development)
	BaseCtx    context.Context
}

// Handler returns the routes.
//
//	/fw/{app}/{version}.zip  firmware for the devices, open to the LAN
//	everything else          UI and API, only via Ingress (or UIAllowAll)
func (s *Server) Handler() http.Handler {
	ui := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	ui.Handle("GET /", http.FileServerFS(static))
	ui.HandleFunc("GET /api/state", s.state)
	ui.HandleFunc("POST /api/scan", s.scan)
	ui.HandleFunc("POST /api/refresh", s.refresh)
	ui.HandleFunc("POST /api/settings", s.saveSettings)
	ui.HandleFunc("POST /api/update", s.update)
	ui.HandleFunc("POST /api/remove", s.remove)
	ui.HandleFunc("POST /api/cache/purge", s.purgeCache)
	ui.HandleFunc("POST /api/site/apply", s.applySite)
	ui.HandleFunc("POST /api/device/name", s.deviceName)
	ui.HandleFunc("POST /api/device/profile", s.deviceProfile)
	ui.HandleFunc("POST /api/device/reboot", s.deviceReboot)

	root := http.NewServeMux()
	root.HandleFunc("GET /fw/{app}/{file}", s.firmware)
	root.Handle("/", s.guard(ui))
	return root
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.UIAllowAll {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if host != IngressIP {
				http.Error(w, "Open this UI from the Home Assistant sidebar.", http.StatusForbidden)
				return
			}
		}
		if r.Method == http.MethodPost {
			// JSON-only POSTs: a plain HTML form from another site cannot send this.
			mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mt != "application/json" {
				http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) firmware(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	version, ok := strings.CutSuffix(r.PathValue("file"), ".zip")
	if !ok || !firmware.ValidName(app) || !firmware.ValidName(version) {
		http.NotFound(w, r)
		return
	}
	p, ok := s.Core.FirmwarePath(app, version)
	if !ok {
		s.Log.Warn("firmware not cached", "app", app, "version", version, "client", r.RemoteAddr)
		http.NotFound(w, r)
		return
	}
	s.Log.Info("serving firmware", "app", app, "version", version, "client", r.RemoteAddr, "range", r.Header.Get("Range"))
	w.Header().Set("Content-Type", "application/zip")
	http.ServeFile(w, r, p)
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Core.State())
}

func (s *Server) scan(w http.ResponseWriter, r *http.Request) {
	go s.Core.Scan(s.BaseCtx)
	time.Sleep(50 * time.Millisecond) // let the UI see "scanning"
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	s.Core.TriggerRefresh()
	time.Sleep(50 * time.Millisecond)
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var in core.Settings
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Core.SetSettings(in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.Core.Settings())
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	var in core.UpdateRequest
	if !readJSON(w, r, &in) {
		return
	}
	errs := s.Core.StartUpdates(s.BaseCtx, in)
	writeJSON(w, http.StatusOK, map[string]any{"errors": errs})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Core.RemoveDevice(in.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) purgeCache(w http.ResponseWriter, r *http.Request) {
	files, bytes, err := s.Core.PurgeCache()
	switch {
	case errors.Is(err, core.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"files": files, "bytes": bytes})
	}
}

func (s *Server) applySite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Devices []string `json:"devices"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"errors": s.Core.ApplySite(r.Context(), in.Devices)})
}

type deviceChange struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Profile string `json:"profile"`
}

func (s *Server) deviceName(w http.ResponseWriter, r *http.Request) {
	var in deviceChange
	if readJSON(w, r, &in) {
		result(w, s.Core.SetName(r.Context(), in.ID, in.Name))
	}
}

func (s *Server) deviceProfile(w http.ResponseWriter, r *http.Request) {
	var in deviceChange
	if readJSON(w, r, &in) {
		result(w, s.Core.SetProfile(r.Context(), in.ID, in.Profile))
	}
}

func (s *Server) deviceReboot(w http.ResponseWriter, r *http.Request) {
	var in deviceChange
	if readJSON(w, r, &in) {
		result(w, s.Core.Reboot(r.Context(), in.ID))
	}
}

func result(w http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: " + err.Error()})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
