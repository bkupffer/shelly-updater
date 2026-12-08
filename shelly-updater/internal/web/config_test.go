package web_test

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"testing"

	"github.com/bkupffer/shelly-updater/internal/core"
)

func deviceView(t *testing.T, c *core.Core, id string) core.DeviceView {
	t.Helper()
	for _, d := range c.State().Devices {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("device %s not found", id)
	return core.DeviceView{}
}

func TestScanReadsConfig(t *testing.T) {
	e := setup(t, true, "")
	e.core.Scan(context.Background())
	d := deviceView(t, e.core, "fake-1")
	cfg := d.Config
	if cfg == nil {
		t.Fatalf("no config: %s", d.ConfigErr)
	}
	if cfg.Profile != "cover" || !slices.Equal(cfg.Profiles, []string{"cover", "switch"}) || cfg.NTP != "time.cloudflare.com" {
		t.Fatalf("config %+v", cfg)
	}
	if cfg.BLEEnable != nil || cfg.BLERPC == nil || !*cfg.BLERPC {
		t.Fatalf("bluetooth %+v %+v", cfg.BLEEnable, cfg.BLERPC)
	}
	if len(d.Drift) != 0 {
		t.Fatalf("drift without site settings: %v", d.Drift)
	}
}

func TestApplySiteGen4(t *testing.T) {
	e := setup(t, true, "")
	e.core.Scan(context.Background())
	s := e.core.Settings()
	s.Site = core.SiteSettings{NTPServer: "192.168.1.1", Bluetooth: core.Off}
	if err := e.core.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	if d := deviceView(t, e.core, "fake-1"); len(d.Drift) != 2 {
		t.Fatalf("want 2 drift lines, got %v", d.Drift)
	}

	resp := post(t, e.base+"/api/site/apply", `{"devices":["fake-1"]}`)
	var out struct{ Errors map[string]string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if len(out.Errors) > 0 {
		t.Fatal(out.Errors)
	}
	d := deviceView(t, e.core, "fake-1")
	if len(d.Drift) != 0 || !d.Config.RestartRequired {
		t.Fatalf("after apply: drift %v, restart %v", d.Drift, d.Config.RestartRequired)
	}
	e.dev.mu.Lock()
	if e.dev.ntp != "192.168.1.1" || e.dev.bleRPC || e.dev.reboots != 0 {
		t.Errorf("device ntp %s ble %v reboots %d", e.dev.ntp, e.dev.bleRPC, e.dev.reboots)
	}
	e.dev.calls = nil
	e.dev.mu.Unlock()

	// Applying again changes nothing.
	if errs := e.core.ApplySite(context.Background(), []string{"fake-1"}); len(errs) > 0 {
		t.Fatal(errs)
	}
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if len(e.dev.calls) != 0 {
		t.Errorf("second apply wrote %v", e.dev.calls)
	}
}

func TestApplySiteGen2Radio(t *testing.T) {
	e := setup(t, true, "")
	on := true
	e.dev.bleRadio = &on
	e.core.Scan(context.Background())
	s := e.core.Settings()
	s.Site.Bluetooth = core.Off
	_ = e.core.SetSettings(s)
	if errs := e.core.ApplySite(context.Background(), []string{"fake-1"}); len(errs) > 0 {
		t.Fatal(errs)
	}
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if *e.dev.bleRadio || e.dev.bleRPC {
		t.Errorf("radio %v rpc %v", *e.dev.bleRadio, e.dev.bleRPC)
	}
}

func TestNameProfileReboot(t *testing.T) {
	e := setup(t, true, "")
	e.core.Scan(context.Background())

	if resp := post(t, e.base+"/api/device/name", `{"id":"fake-1","name":"Test Blind äöü"}`); resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("name: %d %s", resp.StatusCode, b)
	}
	if n := deviceView(t, e.core, "fake-1").Config.Name; n != "Test Blind äöü" {
		t.Fatalf("name %q", n)
	}
	if err := e.core.SetName(context.Background(), "fake-1", ""); err != nil {
		t.Fatal(err)
	}
	e.dev.mu.Lock()
	if e.dev.name != nil {
		t.Errorf("empty name must be null, got %q", *e.dev.name)
	}
	e.dev.mu.Unlock()

	if err := e.core.SetProfile(context.Background(), "fake-1", "light"); err == nil {
		t.Error("unknown profile accepted")
	}
	if err := e.core.SetProfile(context.Background(), "fake-1", "switch"); err != nil {
		t.Fatal(err)
	}
	d := deviceView(t, e.core, "fake-1")
	if d.Config.Profile != "switch" || !d.Config.RestartRequired {
		t.Fatalf("profile %s restart %v", d.Config.Profile, d.Config.RestartRequired)
	}
	if err := e.core.Reboot(context.Background(), "fake-1"); err != nil {
		t.Fatal(err)
	}
	e.dev.mu.Lock()
	defer e.dev.mu.Unlock()
	if e.dev.reboots != 1 {
		t.Errorf("reboots %d", e.dev.reboots)
	}
}

func TestUnknownDevice(t *testing.T) {
	e := setup(t, true, "")
	resp := post(t, e.base+"/api/device/name", `{"id":"nope","name":"x"}`)
	if resp.StatusCode != 400 {
		t.Errorf("unknown device: HTTP %d", resp.StatusCode)
	}
}
