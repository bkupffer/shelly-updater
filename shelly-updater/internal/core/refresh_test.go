package core

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bkupffer/shelly-updater/internal/firmware"
	"github.com/bkupffer/shelly-updater/internal/shelly"
)

// fakeIndexServer serves the S2PMG4ZB and S2PMG4 indexes (each lists the
// other as alternative) and counts the index requests. ZIP downloads get 404.
func fakeIndexServer(t *testing.T) (url string, requests *atomic.Int32) {
	t.Helper()
	data, err := os.ReadFile("../firmware/testdata/index_S2PMG4ZB.json")
	if err != nil {
		t.Fatal(err)
	}
	// The real server answers S2PMG4 too, with S2PMG4ZB as its alternative.
	var zb map[string]any
	if err := json.Unmarshal(data, &zb); err != nil {
		t.Fatal(err)
	}
	matter := zb["alt"].(map[string]any)["S2PMG4"].(map[string]any)
	zbOnly := map[string]any{}
	for k, v := range zb {
		if k != "alt" {
			zbOnly[k] = v
		}
	}
	matter["alt"] = map[string]any{"S2PMG4ZB": zbOnly}
	docs := map[string][]byte{"S2PMG4ZB": data}
	docs["S2PMG4"], _ = json.Marshal(matter)

	requests = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if app, ok := strings.CutPrefix(r.URL.Path, "/update/"); ok {
			requests.Add(1)
			if doc := docs[app]; doc != nil {
				_, _ = w.Write(doc)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/update/", requests
}

func newTestCore(t *testing.T, dir, indexURL string, apps ...string) *Core {
	t.Helper()
	var devs []Device
	for i, app := range apps {
		devs = append(devs, Device{DeviceInfo: shelly.DeviceInfo{ID: app + "-" + string(rune('a'+i)), App: app, Ver: "1.0.0", Gen: 4}, Host: "192.0.2.1"})
	}
	b, _ := json.Marshal(devs)
	if err := os.WriteFile(filepath.Join(dir, "devices.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	fw := firmware.NewManager(filepath.Join(dir, "fw"), http.DefaultClient)
	fw.IndexURL = indexURL
	c, err := New(Options{DataDir: dir, IndexGap: time.Millisecond}, fw, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Three devices, two types that are each other's alternative: one request.
func TestRefreshOneRequestPerTypePair(t *testing.T) {
	url, requests := fakeIndexServer(t)
	dir := t.TempDir()
	c := newTestCore(t, dir, url, "S2PMG4ZB", "S2PMG4ZB", "S2PMG4")

	c.Refresh(context.Background(), true)
	if n := requests.Load(); n != 1 {
		t.Fatalf("full check sent %d index requests, want 1", n)
	}

	// The Matter device gets its releases and can switch back to Zigbee.
	var matter *DeviceView
	st := c.State()
	for i := range st.Devices {
		if st.Devices[i].App == "S2PMG4" {
			matter = &st.Devices[i]
		}
	}
	if matter == nil {
		t.Fatal("no S2PMG4 device in state")
	}
	var own, toZigbee bool
	for _, o := range matter.Offers {
		own = own || (o.App == "S2PMG4" && o.Version == "2.2.1")
		toZigbee = toZigbee || (o.Switch && o.App == "S2PMG4ZB")
	}
	if !own || !toZigbee {
		t.Fatalf("Matter offers %+v: own release %v, switch to Zigbee %v", matter.Offers, own, toZigbee)
	}

	// A scan with no new type sends nothing.
	c.Refresh(context.Background(), false)
	if n := requests.Load(); n != 1 {
		t.Fatalf("check for missing types sent %d requests in total, want 1", n)
	}

	// After a restart the stored index is used and the next check is a day away.
	c2 := newTestCore(t, dir, url, "S2PMG4ZB", "S2PMG4")
	if c2.fw.Index("S2PMG4ZB") == nil || c2.fw.Index("S2PMG4") == nil {
		t.Fatal("stored index not loaded after restart")
	}
	if wait := time.Until(c2.nextRefresh); wait < 23*time.Hour {
		t.Fatalf("next full check in %s after restart, want about 24 h", wait)
	}
	c2.Refresh(context.Background(), false)
	if n := requests.Load(); n != 1 {
		t.Fatalf("restart sent %d requests in total, want 1", n)
	}
}

// A failed full check is tried again after RetryInterval, not after a day.
func TestRefreshRetryAfterError(t *testing.T) {
	url, _ := fakeIndexServer(t)
	c := newTestCore(t, t.TempDir(), url, "UNKNOWN")
	c.Refresh(context.Background(), true)
	if wait := time.Until(c.nextRefresh); wait > 2*time.Hour {
		t.Fatalf("next check in %s after an error, want about 1 h", wait)
	}
}
