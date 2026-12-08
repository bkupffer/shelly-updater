package web_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bkupffer/shelly-updater/internal/core"
	"github.com/bkupffer/shelly-updater/internal/firmware"
	"github.com/bkupffer/shelly-updater/internal/shelly"
	"github.com/bkupffer/shelly-updater/internal/web"
)

// fakeShelly acts like a Gen2+ device: Shelly.Update downloads the ZIP from
// the given URL and then reports the version from its manifest.
type fakeShelly struct {
	mu        sync.Mutex
	app, ver  string
	updateURL string
	upload    []byte // OTA.Start/OTA.Write buffer
	size      int
	writes    int
	failAt    int  // OTA.Write number that fails (0 = never)
	partial   bool // like the real device: accept odd amounts and answer "busy" (same offset)
	aborted   bool

	// config
	name     *string
	profile  string
	ntp      string
	bleRadio *bool // nil = Gen3/Gen4 style (no radio switch)
	bleRPC   bool
	restart  bool
	reboots  int
	calls    []string // config-changing methods
}

func (f *fakeShelly) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/shelly":
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(shelly.DeviceInfo{ID: "fake-1", Model: "S4SW-002P16EU", Gen: 4, App: f.app, Ver: f.ver})
	case "/rpc":
		var req struct {
			Method string `json:"method"`
			Params struct {
				URL    string          `json:"url"`
				Size   int             `json:"size"`
				Offset int             `json:"offset"`
				Data   string          `json:"data"`
				Name   string          `json:"name"`
				Config json.RawMessage `json:"config"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch req.Method {
		case "Shelly.Update":
			f.updateURL = req.Params.URL
			go f.install(req.Params.URL)
			_, _ = w.Write([]byte(`{"id":1,"result":null}`))
		case "OTA.Start":
			f.size, f.upload, f.writes = req.Params.Size, nil, 0
			_, _ = w.Write([]byte(`{"id":1,"result":null}`))
		case "OTA.Write":
			f.writes++
			chunk, err := base64.StdEncoding.DecodeString(req.Params.Data)
			if err != nil || req.Params.Offset != len(f.upload) || f.writes == f.failAt {
				_, _ = w.Write([]byte(`{"id":1,"error":{"code":-103,"message":"bad write"}}`))
				return
			}
			if f.partial {
				switch f.writes % 3 {
				case 0:
					chunk = nil // busy: offset does not move
				case 1:
					chunk = chunk[:len(chunk)*2/3] // only part accepted
				}
			}
			f.upload = append(f.upload, chunk...)
			if len(f.upload) >= f.size {
				f.installZip(f.upload)
			}
			_, _ = fmt.Fprintf(w, `{"id":1,"result":{"offset":%d}}`, len(f.upload))
		case "OTA.Abort":
			f.aborted = true
			_, _ = w.Write([]byte(`{"id":1,"result":null}`))
		default:
			res, ok := f.configRPC(req.Method, req.Params.Name, req.Params.Config)
			if !ok {
				_, _ = w.Write([]byte(`{"id":1,"error":{"code":404,"message":"No handler"}}`))
				return
			}
			out, _ := json.Marshal(map[string]any{"id": 1, "result": res})
			_, _ = w.Write(out)
		}
	default:
		http.NotFound(w, r)
	}
}

// configRPC handles config methods. Caller holds f.mu.
func (f *fakeShelly) configRPC(method, name string, cfg json.RawMessage) (any, bool) {
	switch method {
	case "Sys.GetConfig":
		return map[string]any{"device": map[string]any{"name": f.name, "profile": f.profile}, "sntp": map[string]any{"server": f.ntp}}, true
	case "Sys.GetStatus":
		return map[string]any{"restart_required": f.restart}, true
	case "BLE.GetConfig":
		out := map[string]any{"rpc": map[string]any{"enable": f.bleRPC}}
		if f.bleRadio != nil {
			out["enable"] = *f.bleRadio
		}
		return out, true
	case "Shelly.ListProfiles":
		if f.profile == "" {
			return nil, false
		}
		return map[string]any{"profiles": map[string]any{"cover": map[string]any{}, "switch": map[string]any{}}}, true
	case "Sys.SetConfig":
		f.calls = append(f.calls, method)
		var c struct {
			Device *struct {
				Name *string `json:"name"`
			} `json:"device"`
			SNTP *struct {
				Server string `json:"server"`
			} `json:"sntp"`
		}
		_ = json.Unmarshal(cfg, &c)
		if c.Device != nil {
			f.name = c.Device.Name
		}
		if c.SNTP != nil {
			f.ntp = c.SNTP.Server
		}
		return map[string]any{"restart_required": false}, true
	case "BLE.SetConfig":
		f.calls = append(f.calls, method)
		var c struct {
			Enable *bool `json:"enable"`
			RPC    struct {
				Enable bool `json:"enable"`
			} `json:"rpc"`
		}
		_ = json.Unmarshal(cfg, &c)
		if c.Enable != nil {
			if f.bleRadio == nil {
				return nil, false // Gen3/4 do not know "enable"
			}
			f.bleRadio = c.Enable
		}
		f.bleRPC = c.RPC.Enable
		f.restart = true
		return map[string]any{"restart_required": true}, true
	case "Shelly.SetProfile":
		f.calls = append(f.calls, method)
		f.profile = name
		f.restart = true
		return map[string]any{"restart_required": true}, true
	case "Shelly.Reboot":
		f.reboots++
		f.restart = false
		return nil, true
	}
	return nil, false
}

func (f *fakeShelly) install(url string) {
	resp, err := http.Get(url)
	if err != nil || resp.StatusCode != 200 {
		return
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installZip(data)
}

// installZip sets app and version from the ZIP manifest. Caller holds f.mu.
func (f *fakeShelly) installZip(data []byte) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}
	mf, err := zr.Open("manifest.json")
	if err != nil {
		return
	}
	var man firmware.Manifest
	_ = json.NewDecoder(mf).Decode(&man)
	f.app, f.ver = man.Name, man.Version
}

func writeZip(t *testing.T, p string, man firmware.Manifest) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("manifest.json")
	_ = json.NewEncoder(w).Encode(man)
	_ = zw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// randomHex makes the test ZIP big enough for several OTA.Write chunks.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type env struct {
	core *core.Core
	base string
	dev  *fakeShelly
}

func setup(t *testing.T, uiAllowAll bool, method string) *env {
	t.Helper()
	dir := t.TempDir()
	dev := &fakeShelly{app: "DEVZB", ver: "1.0.0", profile: "cover", ntp: "time.cloudflare.com", bleRPC: true}
	devSrv := httptest.NewServer(dev)
	t.Cleanup(devSrv.Close)
	devHost := strings.TrimPrefix(devSrv.URL, "http://")

	// Known device, so Scan probes it (no subnet, no mDNS needed).
	devs, _ := json.Marshal([]core.Device{{DeviceInfo: shelly.DeviceInfo{ID: "fake-1", App: "DEVZB", Ver: "1.0.0", Gen: 4}, Host: devHost}})
	_ = os.WriteFile(filepath.Join(dir, "devices.json"), devs, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"mdns":false,"advertise_host":"127.0.0.1","update_method":"`+method+`"}`), 0o644)

	fw := firmware.NewManager(filepath.Join(dir, "fw"), nil)
	fw.PutIndex(&firmware.Index{
		App: "DEVZB", Desc: "Device with Zigbee",
		Stable: &firmware.Release{Version: "2.0.0", URL: "https://fwcdn.shelly.cloud/x"},
		Beta:   &firmware.Release{Version: "2.1.0-beta1", URL: "https://fwcdn.shelly.cloud/y"},
		Alt: map[string]*firmware.Index{"DEV": {App: "DEV", Desc: "Device with Matter",
			Stable: &firmware.Release{Version: "2.0.0", URL: "https://fwcdn.shelly.cloud/z"}}},
	})
	for _, z := range []struct{ app, ver string }{{"DEVZB", "2.0.0"}, {"DEVZB", "2.1.0-beta1"}, {"DEV", "2.0.0"}} {
		p, _ := fw.Path(z.app, z.ver)
		writeZip(t, p, firmware.Manifest{Name: z.app, Version: z.ver, Compatible: "DEV*", BuildID: randomHex(8000)})
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := core.New(core.Options{DataDir: dir, FilePort: port, RefreshInterval: time.Hour,
		PollInterval: 50 * time.Millisecond, InstallTimeout: 5 * time.Second}, fw, shelly.NewClient(2*time.Second), log)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer((&web.Server{Core: c, Log: log, UIAllowAll: uiAllowAll, BaseCtx: context.Background()}).Handler())
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return &env{core: c, base: "http://127.0.0.1:" + strconv.Itoa(port), dev: dev}
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func waitJob(t *testing.T, c *core.Core, id string) *core.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, d := range c.State().Devices {
			if d.ID == id && d.Job != nil && !d.Job.Running() {
				return d.Job
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

func TestUpdateThenSwitchApp(t *testing.T) {
	e := setup(t, true, "url")
	e.core.Scan(context.Background())

	st := e.core.State()
	if len(st.Devices) != 1 || !st.Devices[0].Online {
		t.Fatalf("device not found online: %+v", st.Devices)
	}
	if n := len(st.Devices[0].Offers); n != 3 {
		t.Fatalf("want 3 offers (stable, beta, alt stable), got %d", n)
	}

	// 1. Update to stable via the API.
	resp := post(t, e.base+"/api/update", `{"devices":["fake-1"],"channel":"stable"}`)
	var out struct{ Errors map[string]string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if len(out.Errors) > 0 {
		t.Fatalf("update not started: %v", out.Errors)
	}
	j := waitJob(t, e.core, "fake-1")
	if j.State != core.JobDone {
		t.Fatalf("job %s: %s", j.State, j.Message)
	}
	if !strings.HasPrefix(e.dev.updateURL, e.base+"/fw/DEVZB/2.0.0.zip") {
		t.Errorf("device got URL %q", e.dev.updateURL)
	}

	// 2. Same version again is refused.
	errs := e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "stable"})
	if errs["fake-1"] == "" {
		t.Error("reinstall of same version was accepted")
	}

	// 3. Switch to the alt app (Matter).
	errs = e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "stable", App: "DEV"})
	if len(errs) > 0 {
		t.Fatalf("switch not started: %v", errs)
	}
	j = waitJob(t, e.core, "fake-1")
	if j.State != core.JobDone {
		t.Fatalf("switch job %s: %s", j.State, j.Message)
	}
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if e.dev.app != "DEV" {
		t.Errorf("device app = %s", e.dev.app)
	}
}

func TestIncompatibleFirmwareIsRefused(t *testing.T) {
	e := setup(t, true, "")
	e.core.Scan(context.Background())
	// Overwrite the cached stable ZIP with one for another device family.
	p, _ := e.core.FirmwarePath("DEVZB", "2.0.0")
	writeZip(t, p, firmware.Manifest{Name: "DEVZB", Version: "2.0.0", Compatible: "OTHER*"})
	errs := e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "stable"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	j := waitJob(t, e.core, "fake-1")
	if j.State != core.JobFailed || e.dev.updateURL != "" || e.dev.size != 0 {
		t.Fatalf("incompatible firmware was sent: state %s, url %q", j.State, e.dev.updateURL)
	}
}

func TestGuard(t *testing.T) {
	e := setup(t, false, "")
	resp, err := http.Get(e.base + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("UI from non-Ingress address: HTTP %d, want 403", resp.StatusCode)
	}
	resp, err = http.Get(e.base + "/fw/DEVZB/2.0.0.zip")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("firmware download: HTTP %d, want 200", resp.StatusCode)
	}
	for _, p := range []string{"/fw/DEVZB/missing.zip", "/fw/..%2f..%2fsettings/x.zip", "/fw/DEVZB/2.0.0.txt"} {
		resp, err = http.Get(e.base + p)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: HTTP %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestUploadUpdate(t *testing.T) {
	e := setup(t, true, "") // default method: upload
	e.core.Scan(context.Background())
	errs := e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "beta"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	j := waitJob(t, e.core, "fake-1")
	if j.State != core.JobDone || j.Method != core.MethodUpload || j.Progress != 100 {
		t.Fatalf("job %+v", j)
	}
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if e.dev.updateURL != "" || e.dev.writes < 2 || e.dev.ver != "2.1.0-beta1" {
		t.Fatalf("url %q, writes %d, ver %s", e.dev.updateURL, e.dev.writes, e.dev.ver)
	}
}

// TestUploadPartialAndBusy copies what the real Shelly 2PM Gen4 did:
// OTA.Write answered with offsets that are not multiples of the chunk size,
// and with an unchanged offset while busy.
func TestUploadPartialAndBusy(t *testing.T) {
	e := setup(t, true, "upload")
	e.dev.partial = true
	e.core.Scan(context.Background())
	if errs := e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "stable"}); len(errs) > 0 {
		t.Fatal(errs)
	}
	j := waitJob(t, e.core, "fake-1")
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if j.State != core.JobDone || e.dev.ver != "2.0.0" || e.dev.aborted {
		t.Fatalf("state %s (%s), ver %s, aborted %v", j.State, j.Message, e.dev.ver, e.dev.aborted)
	}
}

func TestUploadErrorAborts(t *testing.T) {
	e := setup(t, true, "upload")
	e.dev.failAt = 2
	e.core.Scan(context.Background())
	_ = e.core.StartUpdates(context.Background(), core.UpdateRequest{Devices: []string{"fake-1"}, Channel: "stable"})
	j := waitJob(t, e.core, "fake-1")
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if j.State != core.JobFailed || !e.dev.aborted || e.dev.ver != "1.0.0" {
		t.Fatalf("state %s, aborted %v, ver %s", j.State, e.dev.aborted, e.dev.ver)
	}
}

func TestPostNeedsJSON(t *testing.T) {
	e := setup(t, true, "")
	resp, err := http.Post(e.base+"/api/scan", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form POST: HTTP %d, want 415", resp.StatusCode)
	}
}

func TestPurgeCache(t *testing.T) {
	e := setup(t, true, "")
	if st := e.core.State(); st.CacheFiles != 3 || st.CacheBytes == 0 {
		t.Fatalf("before purge: %d files, %d bytes; want 3 files", st.CacheFiles, st.CacheBytes)
	}
	resp := post(t, e.base+"/api/cache/purge", `{}`)
	var out struct {
		Files int   `json:"files"`
		Bytes int64 `json:"bytes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.Files != 3 {
		t.Fatalf("purge: HTTP %d, %+v, %v", resp.StatusCode, out, err)
	}
	if st := e.core.State(); st.CacheFiles != 0 || st.CacheBytes != 0 {
		t.Fatalf("after purge: %d files, %d bytes; want 0", st.CacheFiles, st.CacheBytes)
	}
	if resp, _ := http.Get(e.base + "/fw/DEVZB/2.0.0.zip"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("purged ZIP still served: HTTP %d", resp.StatusCode)
	}
}
