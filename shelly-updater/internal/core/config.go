package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bkupffer/shelly-updater/internal/shelly"
)

// Bluetooth values in SiteSettings.
const (
	Unmanaged = ""
	On        = "on"
	Off       = "off"
)

// SiteSettings apply to every device. Empty values are not managed.
type SiteSettings struct {
	NTPServer string `json:"ntp_server"`
	Bluetooth string `json:"bluetooth"` // "", "on" or "off"
}

func (s *SiteSettings) clean() error {
	s.NTPServer = strings.TrimSpace(s.NTPServer)
	if s.NTPServer != "" && !validHost(s.NTPServer) {
		return fmt.Errorf("invalid NTP server %q", s.NTPServer)
	}
	switch s.Bluetooth {
	case Unmanaged, On, Off:
	default:
		return fmt.Errorf("invalid Bluetooth value %q", s.Bluetooth)
	}
	return nil
}

// Drift lists the differences between a device and the site settings.
func Drift(site SiteSettings, cfg *shelly.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	if site.NTPServer != "" && cfg.NTP != site.NTPServer {
		out = append(out, fmt.Sprintf("NTP: %s → %s", orNone(cfg.NTP), site.NTPServer))
	}
	if site.Bluetooth != Unmanaged {
		want := site.Bluetooth == On
		if cfg.BLEEnable != nil && *cfg.BLEEnable != want {
			out = append(out, "Bluetooth: "+onOff(*cfg.BLEEnable)+" → "+site.Bluetooth)
		}
		if cfg.BLERPC != nil && *cfg.BLERPC != want {
			out = append(out, "Bluetooth RPC: "+onOff(*cfg.BLERPC)+" → "+site.Bluetooth)
		}
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func onOff(b bool) string {
	if b {
		return On
	}
	return Off
}

// readConfig reads the config of one device. Errors are returned, not stored.
func (c *Core) readConfig(ctx context.Context, host string) (*shelly.Config, error) {
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return c.sh.ReadConfig(rctx, host)
}

// deviceForChange returns the host of a device that may be changed now.
func (c *Core) deviceForChange(id string) (*Device, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.devices[id]
	if d == nil {
		return nil, errors.New("unknown device")
	}
	if j := c.jobs[id]; j != nil && j.Running() {
		return nil, errors.New("a firmware update is running for this device")
	}
	if !d.Online {
		return nil, errors.New("device is offline")
	}
	cp := *d
	return &cp, nil
}

// storeConfig re-reads the config of a device after a change and saves it.
func (c *Core) storeConfig(ctx context.Context, id, host string) error {
	cfg, err := c.readConfig(ctx, host)
	c.mu.Lock()
	if d := c.devices[id]; d != nil {
		if err == nil {
			d.Config, d.ConfigErr = cfg, ""
		} else {
			d.ConfigErr = err.Error()
		}
	}
	devs := c.deviceListLocked()
	c.mu.Unlock()
	if werr := writeJSON(filepath.Join(c.opt.DataDir, "devices.json"), devs); werr != nil {
		c.log.Error("save devices", "err", werr)
	}
	return err
}

// change runs fn for one device and then re-reads its config.
func (c *Core) change(ctx context.Context, id, what string, fn func(ctx context.Context, d *Device) error) error {
	d, err := c.deviceForChange(id)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = fn(cctx, d)
	cancel()
	if err != nil {
		c.log.Error("config change", "device", id, "what", what, "err", err)
		_ = c.storeConfig(ctx, id, d.Host)
		return err
	}
	c.log.Info("config change", "device", id, "what", what)
	return c.storeConfig(ctx, id, d.Host)
}

// SetName sets the name of one device.
func (c *Core) SetName(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if len(name) > 64 {
		return errors.New("name is too long (max 64)")
	}
	return c.change(ctx, id, "name="+name, func(ctx context.Context, d *Device) error {
		return c.sh.SetName(ctx, d.Host, name)
	})
}

// SetProfile sets the mode of one device, e.g. "cover" or "switch".
func (c *Core) SetProfile(ctx context.Context, id, profile string) error {
	return c.change(ctx, id, "profile="+profile, func(ctx context.Context, d *Device) error {
		if d.Config == nil || !slices.Contains(d.Config.Profiles, profile) {
			return fmt.Errorf("device has no profile %q", profile)
		}
		if d.Config.Profile == profile {
			return nil
		}
		return c.sh.SetProfile(ctx, d.Host, profile)
	})
}

// Reboot restarts one device.
func (c *Core) Reboot(ctx context.Context, id string) error {
	d, err := c.deviceForChange(id)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.sh.Reboot(rctx, d.Host); err != nil {
		return err
	}
	c.log.Info("reboot", "device", id)
	c.mu.Lock()
	if dd := c.devices[id]; dd != nil && dd.Config != nil {
		dd.Config.RestartRequired = false
	}
	c.mu.Unlock()
	// Read the config again when the device is back.
	go func() {
		bctx := context.WithoutCancel(ctx)
		for range 12 {
			time.Sleep(5 * time.Second)
			if c.storeConfig(bctx, id, d.Host) == nil {
				return
			}
		}
	}()
	return nil
}

// ApplySite writes the site settings to the given devices.
// It returns one error message per device that failed.
func (c *Core) ApplySite(ctx context.Context, ids []string) map[string]string {
	site := c.Settings().Site
	errs := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			err := c.change(ctx, id, "site settings", func(ctx context.Context, d *Device) error {
				return c.applySite(ctx, site, d)
			})
			if err != nil {
				mu.Lock()
				errs[id] = err.Error()
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	return errs
}

func (c *Core) applySite(ctx context.Context, site SiteSettings, d *Device) error {
	cfg := d.Config
	if cfg == nil {
		return errors.New("config not read yet (scan first)")
	}
	if site.NTPServer != "" && cfg.NTP != site.NTPServer {
		if err := c.sh.SetNTP(ctx, d.Host, site.NTPServer); err != nil {
			return fmt.Errorf("NTP: %w", err)
		}
	}
	if site.Bluetooth != Unmanaged {
		want := site.Bluetooth == On
		radio := cfg.BLEEnable != nil
		if (radio && *cfg.BLEEnable != want) || (cfg.BLERPC != nil && *cfg.BLERPC != want) {
			if err := c.sh.SetBluetooth(ctx, d.Host, want, radio); err != nil {
				return fmt.Errorf("Bluetooth: %w", err)
			}
		}
	}
	return nil
}
