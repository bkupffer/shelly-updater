package shelly

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Config is the part of the device configuration the add-on manages.
type Config struct {
	Name     string   `json:"name"`
	Profile  string   `json:"profile,omitempty"`  // e.g. "cover" or "switch"
	Profiles []string `json:"profiles,omitempty"` // empty: device has no profiles
	NTP      string   `json:"ntp"`
	// BLEEnable is the Bluetooth radio. Only Gen2 has it; nil on Gen3/Gen4.
	BLEEnable *bool `json:"ble_enable,omitempty"`
	// BLERPC is control over Bluetooth (Shelly app). All generations.
	BLERPC          *bool     `json:"ble_rpc,omitempty"`
	RestartRequired bool      `json:"restart_required"`
	Read            time.Time `json:"read"`
}

// ReadConfig reads name, profile, NTP server, Bluetooth and restart state.
func (c *Client) ReadConfig(ctx context.Context, host string) (*Config, error) {
	cfg := &Config{Read: time.Now()}

	res, err := c.Call(ctx, host, "Sys.GetConfig", nil)
	if err != nil {
		return nil, err
	}
	var sys struct {
		Device struct {
			Name    *string `json:"name"`
			Profile string  `json:"profile"`
		} `json:"device"`
		SNTP struct {
			Server string `json:"server"`
		} `json:"sntp"`
	}
	if err := json.Unmarshal(res, &sys); err != nil {
		return nil, err
	}
	if sys.Device.Name != nil {
		cfg.Name = *sys.Device.Name
	}
	cfg.Profile, cfg.NTP = sys.Device.Profile, sys.SNTP.Server

	res, err = c.Call(ctx, host, "BLE.GetConfig", nil)
	if err != nil && !isNoHandler(err) {
		return nil, err
	}
	if err == nil {
		var ble struct {
			Enable *bool `json:"enable"`
			RPC    *struct {
				Enable bool `json:"enable"`
			} `json:"rpc"`
		}
		if err := json.Unmarshal(res, &ble); err != nil {
			return nil, err
		}
		cfg.BLEEnable = ble.Enable
		if ble.RPC != nil {
			cfg.BLERPC = &ble.RPC.Enable
		}
	}

	res, err = c.Call(ctx, host, "Shelly.ListProfiles", nil)
	if err != nil && !isNoHandler(err) {
		return nil, err
	}
	if err == nil {
		var p struct {
			Profiles map[string]json.RawMessage `json:"profiles"`
		}
		if err := json.Unmarshal(res, &p); err != nil {
			return nil, err
		}
		for name := range p.Profiles {
			cfg.Profiles = append(cfg.Profiles, name)
		}
		slices.Sort(cfg.Profiles)
	}

	res, err = c.Call(ctx, host, "Sys.GetStatus", nil)
	if err != nil {
		return nil, err
	}
	var st struct {
		RestartRequired bool `json:"restart_required"`
	}
	if err := json.Unmarshal(res, &st); err != nil {
		return nil, err
	}
	cfg.RestartRequired = st.RestartRequired
	return cfg, nil
}

// isNoHandler reports a "method does not exist" answer (code 404).
func isNoHandler(err error) bool {
	var e *RPCError
	return errors.As(err, &e) && e.Code == 404
}

// SetName sets the device name. An empty name removes it.
func (c *Client) SetName(ctx context.Context, host, name string) error {
	var v any
	if name != "" {
		v = name
	}
	_, err := c.Call(ctx, host, "Sys.SetConfig", map[string]any{"config": map[string]any{"device": map[string]any{"name": v}}})
	return err
}

// SetNTP sets the SNTP server.
func (c *Client) SetNTP(ctx context.Context, host, server string) error {
	_, err := c.Call(ctx, host, "Sys.SetConfig", map[string]any{"config": map[string]any{"sntp": map[string]any{"server": server}}})
	return err
}

// SetBluetooth switches Bluetooth RPC, and on Gen2 also the radio (withRadio).
func (c *Client) SetBluetooth(ctx context.Context, host string, on, withRadio bool) error {
	cfg := map[string]any{"rpc": map[string]any{"enable": on}}
	if withRadio {
		cfg["enable"] = on
	}
	_, err := c.Call(ctx, host, "BLE.SetConfig", map[string]any{"config": cfg})
	return err
}

// SetProfile changes the device profile, e.g. "cover" or "switch".
func (c *Client) SetProfile(ctx context.Context, host, profile string) error {
	_, err := c.Call(ctx, host, "Shelly.SetProfile", map[string]any{"name": profile})
	return err
}

// Reboot restarts the device.
func (c *Client) Reboot(ctx context.Context, host string) error {
	_, err := c.Call(ctx, host, "Shelly.Reboot", nil)
	return err
}
