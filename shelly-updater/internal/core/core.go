// Package core holds the add-on state: devices, settings, firmware and update jobs.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bkupffer/shelly-updater/internal/discovery"
	"github.com/bkupffer/shelly-updater/internal/firmware"
	"github.com/bkupffer/shelly-updater/internal/shelly"
)

// Channels that can be installed.
var Channels = []string{"stable", "beta"}

// Device is a known Shelly.
type Device struct {
	shelly.DeviceInfo
	Host      string         `json:"host"`
	Online    bool           `json:"online"`
	LastSeen  time.Time      `json:"last_seen"`
	Config    *shelly.Config `json:"config,omitempty"`
	ConfigErr string         `json:"config_error,omitempty"`
}

// Settings are edited in the UI and stored in settings.json.
type Settings struct {
	Subnets       []string `json:"subnets"`
	AdvertiseHost string   `json:"advertise_host"`
	MDNS          bool     `json:"mdns"`
	// UpdateMethod is "upload" (push the ZIP to the device with OTA.Write,
	// default) or "url" (the device downloads it from this add-on).
	UpdateMethod string `json:"update_method"`
	// Site settings are written to every device on "Apply".
	Site SiteSettings `json:"site"`
}

// Update methods.
const (
	MethodUpload = "upload"
	MethodURL    = "url"
)

// Method returns the update method, with the default filled in.
func (s Settings) Method() string {
	if s.UpdateMethod == MethodURL {
		return MethodURL
	}
	return MethodUpload
}

// Job states.
const (
	JobQueued     = "queued"
	JobDownload   = "downloading"
	JobUploading  = "uploading"
	JobSending    = "sending"
	JobInstalling = "installing"
	JobDone       = "done"
	JobFailed     = "failed"
)

// Job is one firmware update of one device.
type Job struct {
	DeviceID string    `json:"device_id"`
	App      string    `json:"app"`
	Channel  string    `json:"channel"`
	Version  string    `json:"version"`
	URL      string    `json:"url,omitempty"`
	Method   string    `json:"method"`
	Progress int       `json:"progress"` // upload progress in percent
	State    string    `json:"state"`
	Message  string    `json:"message,omitempty"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
}

// Running reports whether the job is not finished.
func (j *Job) Running() bool { return j.State != JobDone && j.State != JobFailed }

// Options configure a Core.
type Options struct {
	DataDir         string
	FilePort        int           // port the devices download firmware from
	RefreshInterval time.Duration // full index check and pre-fetch (default 24 h)
	RetryInterval   time.Duration // next full check after a failed one (default 1 h)
	IndexGap        time.Duration // pause between two index requests (default 2 s)
	InstallTimeout  time.Duration // max time from Shelly.Update to new version
	PollInterval    time.Duration
	MaxParallel     int // parallel update jobs
}

// Core is the add-on state.
type Core struct {
	opt Options
	fw  *firmware.Manager
	sh  *shelly.Client
	log *slog.Logger

	mu          sync.Mutex
	devices     map[string]*Device
	settings    Settings
	jobs        map[string]*Job
	scanning    bool
	refreshing  bool
	lastScan    time.Time
	lastRefresh time.Time
	refreshErrs []string
	scanErrs    []string
	nextRefresh time.Time // next scheduled full check
	wantFull    bool      // a full check was asked for

	jobSem  chan struct{}
	refresh chan struct{}
}

// New loads the stored state from opt.DataDir.
func New(opt Options, fw *firmware.Manager, sh *shelly.Client, log *slog.Logger) (*Core, error) {
	if opt.MaxParallel <= 0 {
		opt.MaxParallel = 3
	}
	if opt.PollInterval <= 0 {
		opt.PollInterval = 5 * time.Second
	}
	if opt.RefreshInterval <= 0 {
		opt.RefreshInterval = 24 * time.Hour
	}
	if opt.RetryInterval <= 0 {
		opt.RetryInterval = time.Hour
	}
	if opt.IndexGap <= 0 {
		opt.IndexGap = 2 * time.Second
	}
	if opt.InstallTimeout <= 0 {
		opt.InstallTimeout = 10 * time.Minute
	}
	if err := os.MkdirAll(opt.DataDir, 0o755); err != nil {
		return nil, err
	}
	c := &Core{
		opt: opt, fw: fw, sh: sh, log: log,
		devices:  map[string]*Device{},
		settings: Settings{MDNS: true},
		jobs:     map[string]*Job{},
		jobSem:   make(chan struct{}, opt.MaxParallel),
		refresh:  make(chan struct{}, 1),
	}
	var devs []*Device
	if err := readJSON(filepath.Join(opt.DataDir, "devices.json"), &devs); err != nil {
		return nil, err
	}
	for _, d := range devs {
		c.devices[d.ID] = d
	}
	if err := readJSON(filepath.Join(opt.DataDir, "settings.json"), &c.settings); err != nil {
		return nil, err
	}
	if fw != nil {
		c.lastRefresh = fw.LoadIndexes()
		c.nextRefresh = c.lastRefresh.Add(opt.RefreshInterval) // zero time: check at start
	}
	return c, nil
}

// Run checks the firmware index every RefreshInterval, or when asked.
// The schedule survives restarts: the stored index tells when it was fetched.
func (c *Core) Run(ctx context.Context) {
	for {
		c.mu.Lock()
		wait := time.Until(c.nextRefresh)
		c.mu.Unlock()
		t := time.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			c.mu.Lock()
			c.wantFull = true
			c.mu.Unlock()
		case <-c.refresh:
			t.Stop()
		}
		c.mu.Lock()
		full := c.wantFull
		c.wantFull = false
		c.mu.Unlock()
		c.Refresh(ctx, full)
	}
}

// TriggerRefresh asks Run to check the index of every device type now.
func (c *Core) TriggerRefresh() {
	c.mu.Lock()
	c.wantFull = true
	c.mu.Unlock()
	c.signalRefresh()
}

// triggerMissing asks Run to fetch the index only for device types that
// have none yet, for example after a scan found a new device.
func (c *Core) triggerMissing() { c.signalRefresh() }

func (c *Core) signalRefresh() {
	select {
	case c.refresh <- struct{}{}:
	default:
	}
}

// ----- settings -----

// Settings returns a copy of the settings.
func (c *Core) Settings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.settings
	s.Subnets = slices.Clone(s.Subnets)
	return s
}

// SetSettings checks and stores new settings.
func (c *Core) SetSettings(s Settings) error {
	var clean []string
	for _, sub := range s.Subnets {
		sub = strings.TrimSpace(sub)
		if sub == "" {
			continue
		}
		if _, err := discovery.Hosts(sub); err != nil {
			return err
		}
		clean = append(clean, sub)
	}
	s.Subnets = clean
	s.AdvertiseHost = strings.TrimSpace(s.AdvertiseHost)
	if err := s.Site.clean(); err != nil {
		return err
	}
	switch s.UpdateMethod {
	case "", MethodUpload, MethodURL:
	default:
		return fmt.Errorf("unknown update method %q", s.UpdateMethod)
	}
	if s.AdvertiseHost != "" && !validHost(s.AdvertiseHost) {
		return fmt.Errorf("invalid advertise host %q", s.AdvertiseHost)
	}
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
	return writeJSON(filepath.Join(c.opt.DataDir, "settings.json"), s)
}

func validHost(h string) bool {
	if net.ParseIP(h) != nil {
		return true
	}
	for _, r := range h {
		if !(r == '-' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return len(h) <= 253
}

// ----- discovery -----

// Scan finds devices with mDNS, the configured subnets and the known hosts.
// It returns at once if a scan is already running.
func (c *Core) Scan(ctx context.Context) {
	c.mu.Lock()
	if c.scanning {
		c.mu.Unlock()
		return
	}
	c.scanning = true
	s := c.settings
	known := map[string]string{} // host -> device id
	for _, d := range c.devices {
		known[d.Host] = d.ID
	}
	c.mu.Unlock()

	var errs []string
	hosts := map[string]bool{}
	for h := range known {
		hosts[h] = true
	}
	if s.MDNS {
		found, err := discovery.MDNS(ctx, 3*time.Second)
		if err != nil {
			errs = append(errs, "mDNS: "+err.Error())
		}
		for _, h := range found {
			hosts[h] = true
		}
	}
	for _, sub := range s.Subnets {
		list, err := discovery.Hosts(sub)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for _, h := range list {
			hosts[h] = true
		}
	}

	var mu sync.Mutex
	found := map[string]*Device{}
	discovery.Scan(ctx, keys(hosts), scanParallel, func(ctx context.Context, host string) {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		info, err := c.sh.GetInfo(pctx, host)
		if err != nil {
			return
		}
		d := &Device{DeviceInfo: *info, Host: host, Online: true, LastSeen: time.Now()}
		if cfg, err := c.readConfig(ctx, host); err == nil {
			d.Config = cfg
		} else {
			d.ConfigErr = err.Error()
		}
		mu.Lock()
		found[info.ID] = d
		mu.Unlock()
	})

	c.mu.Lock()
	for _, d := range c.devices {
		if _, ok := found[d.ID]; !ok {
			d.Online = false
		}
	}
	for id, d := range found {
		if old := c.devices[id]; old != nil && d.Config == nil {
			d.Config = old.Config // keep the last known config
		}
		c.devices[id] = d
	}
	c.scanning = false
	c.lastScan = time.Now()
	c.scanErrs = errs
	devs := c.deviceListLocked()
	c.mu.Unlock()

	c.log.Info("scan finished", "hosts", len(hosts), "found", len(found), "errors", len(errs))
	if err := writeJSON(filepath.Join(c.opt.DataDir, "devices.json"), devs); err != nil {
		c.log.Error("save devices", "err", err)
	}
	c.triggerMissing()
}

// scanParallel limits parallel probes, so a scan does not flood the network.
const scanParallel = 16

// RemoveDevice forgets a device.
func (c *Core) RemoveDevice(id string) error {
	c.mu.Lock()
	if j := c.jobs[id]; j != nil && j.Running() {
		c.mu.Unlock()
		return errors.New("an update is running for this device")
	}
	delete(c.devices, id)
	delete(c.jobs, id)
	devs := c.deviceListLocked()
	c.mu.Unlock()
	return writeJSON(filepath.Join(c.opt.DataDir, "devices.json"), devs)
}

func (c *Core) deviceListLocked() []*Device {
	out := make([]*Device, 0, len(c.devices))
	for _, d := range c.devices {
		cp := *d
		out = append(out, &cp)
	}
	slices.SortFunc(out, func(a, b *Device) int { return compareHosts(a.Host, b.Host) })
	return out
}

// ----- firmware refresh -----

// Refresh fetches the index for every known app and downloads all offered
// firmware (stable, beta, alt apps). Old ZIPs are deleted.
func (c *Core) Refresh(ctx context.Context, full bool) {
	c.mu.Lock()
	if c.refreshing {
		c.mu.Unlock()
		return
	}
	apps := map[string]bool{}
	for _, d := range c.devices {
		if full || c.fw.Index(d.App) == nil {
			apps[d.App] = true
		}
	}
	if !full && len(apps) == 0 {
		c.mu.Unlock()
		return
	}
	c.refreshing = true
	c.mu.Unlock()

	var errs []string
	keep := map[string]bool{}
	var fetched []*firmware.Index
	for _, app := range keys(apps) {
		// One request per type. Zigbee and Matter types list each other as
		// alternative, so one index covers both.
		if slices.ContainsFunc(fetched, func(i *firmware.Index) bool { return i.ForApp(app) != nil }) {
			c.fw.ForgetIndex(app) // an older own index would hide the fresh data
			continue
		}
		if len(fetched) > 0 { // be gentle with the Shelly server
			select {
			case <-ctx.Done():
			case <-time.After(c.opt.IndexGap):
			}
		}
		idx, err := c.fw.FetchIndex(ctx, app)
		if err != nil {
			errs = append(errs, err.Error())
			// Keep what we have: the index may be down for a short time.
			if old := c.fw.Index(app); old != nil {
				markKeep(keep, old)
			}
			continue
		}
		fetched = append(fetched, idx)
		markKeep(keep, idx)
		for _, target := range append([]*firmware.Index{idx}, mapValues(idx.Alt)...) {
			for _, ch := range Channels {
				r := target.Release(ch)
				if r == nil {
					continue
				}
				if _, err := c.fw.Ensure(ctx, target.App, r); err != nil {
					errs = append(errs, err.Error())
				}
			}
		}
	}
	// Only a full check knows every version to keep.
	if full && len(errs) == 0 {
		if err := c.fw.Prune(keep); err != nil {
			errs = append(errs, err.Error())
		}
	}

	c.mu.Lock()
	c.refreshing = false
	c.refreshErrs = errs
	if full {
		c.lastRefresh = time.Now()
		c.nextRefresh = c.lastRefresh.Add(c.opt.RefreshInterval)
		if len(errs) > 0 {
			c.nextRefresh = time.Now().Add(c.opt.RetryInterval)
		}
	}
	c.mu.Unlock()
	c.log.Info("firmware refresh finished", "full", full, "apps", len(apps), "errors", len(errs))
	for _, e := range errs {
		c.log.Warn("firmware refresh", "err", e)
	}
}

func markKeep(keep map[string]bool, idx *firmware.Index) {
	for _, target := range append([]*firmware.Index{idx}, mapValues(idx.Alt)...) {
		for _, ch := range Channels {
			if r := target.Release(ch); r != nil {
				keep[target.App+"/"+r.Version] = true
			}
		}
	}
}

// ----- updates -----

// UpdateRequest asks to install a channel of an app on some devices.
// App empty means: keep the app the device runs now.
type UpdateRequest struct {
	Devices []string `json:"devices"`
	Channel string   `json:"channel"`
	App     string   `json:"app"`
}

// StartUpdates validates the request and starts one job per device.
// It returns one error message per device that was not started.
func (c *Core) StartUpdates(ctx context.Context, req UpdateRequest) map[string]string {
	errs := map[string]string{}
	for _, id := range req.Devices {
		if err := c.startUpdate(ctx, id, req.App, req.Channel); err != nil {
			errs[id] = err.Error()
		}
	}
	return errs
}

func (c *Core) startUpdate(ctx context.Context, id, app, channel string) error {
	if !slices.Contains(Channels, channel) {
		return fmt.Errorf("unknown channel %q", channel)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.devices[id]
	if d == nil {
		return errors.New("unknown device")
	}
	if j := c.jobs[id]; j != nil && j.Running() {
		return errors.New("an update is already running")
	}
	if app == "" {
		app = d.App
	}
	idx := c.fw.Index(d.App).ForApp(app)
	if idx == nil {
		return fmt.Errorf("no firmware %s known for this device (refresh first)", app)
	}
	r := idx.Release(channel)
	if r == nil {
		return fmt.Errorf("no %s release for %s", channel, app)
	}
	if app == d.App && shelly.CompareVersions(r.Version, d.Ver) == 0 {
		return fmt.Errorf("version %s is already installed", r.Version)
	}
	now := time.Now()
	job := &Job{DeviceID: id, App: app, Channel: channel, Version: r.Version, Method: c.settings.Method(),
		State: JobQueued, Started: now, Updated: now}
	c.jobs[id] = job
	go c.runJob(context.WithoutCancel(ctx), job, d.Host, d.App, *r)
	return nil
}

func (c *Core) setJob(j *Job, state, msg string) {
	c.mu.Lock()
	j.State, j.Message, j.Updated = state, msg, time.Now()
	c.mu.Unlock()
	lvl := slog.LevelInfo
	if state == JobFailed {
		lvl = slog.LevelError
	}
	c.log.Log(context.Background(), lvl, "update", "device", j.DeviceID, "app", j.App, "version", j.Version, "state", state, "msg", msg)
}

func (c *Core) runJob(ctx context.Context, j *Job, host, currentApp string, r firmware.Release) {
	c.jobSem <- struct{}{}
	defer func() { <-c.jobSem }()

	c.setJob(j, JobDownload, "")
	if _, err := c.fw.Ensure(ctx, j.App, &r); err != nil {
		c.setJob(j, JobFailed, err.Error())
		return
	}
	man, err := c.fw.Manifest(j.App, r.Version)
	if err != nil {
		c.setJob(j, JobFailed, err.Error())
		return
	}
	if man.Compatible != "" {
		if ok, _ := path.Match(man.Compatible, currentApp); !ok {
			c.setJob(j, JobFailed, fmt.Sprintf("firmware is for %q, device runs %s", man.Compatible, currentApp))
			return
		}
	}

	if j.Method == MethodURL {
		if err := c.sendURL(ctx, j, host); err != nil {
			c.setJob(j, JobFailed, "Shelly.Update: "+err.Error())
			return
		}
	} else {
		if err := c.upload(ctx, j, host); err != nil {
			c.setJob(j, JobFailed, "upload: "+err.Error())
			return
		}
	}

	c.setJob(j, JobInstalling, "device downloads and installs the firmware")
	deadline := time.Now().Add(c.opt.InstallTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			c.setJob(j, JobFailed, "stopped")
			return
		case <-time.After(c.opt.PollInterval):
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		info, err := c.sh.GetInfo(pctx, host)
		cancel()
		if err != nil {
			continue // device reboots
		}
		if info.App == j.App && shelly.CompareVersions(info.Ver, r.Version) == 0 {
			c.mu.Lock()
			if d := c.devices[j.DeviceID]; d != nil {
				d.DeviceInfo = *info
				d.Online, d.LastSeen = true, time.Now()
			}
			c.mu.Unlock()
			_ = c.storeConfig(ctx, j.DeviceID, host)
			c.setJob(j, JobDone, "now running "+info.App+" "+info.Ver)
			if info.App != currentApp {
				c.TriggerRefresh() // new app: fetch its index
			}
			return
		}
	}
	c.setJob(j, JobFailed, "timeout: device did not report the new version")
}

// sendURL tells the device to download the ZIP from this add-on.
func (c *Core) sendURL(ctx context.Context, j *Job, host string) error {
	u, err := c.firmwareURL(host, j.App, j.Version)
	if err != nil {
		return err
	}
	c.mu.Lock()
	j.URL = u
	c.mu.Unlock()
	c.setJob(j, JobSending, u)
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.sh.Update(callCtx, host, u)
}

// upload pushes the ZIP to the device with OTA.Start / OTA.Write.
func (c *Core) upload(ctx context.Context, j *Job, host string) error {
	p, err := c.fw.Path(j.App, j.Version)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	c.setJob(j, JobUploading, fmt.Sprintf("%d KiB", len(data)/1024))
	start := time.Now()
	err = c.sh.Upload(ctx, host, data, func(done, total int) {
		c.mu.Lock()
		j.Progress, j.Updated = done*100/total, time.Now()
		c.mu.Unlock()
	})
	if err != nil {
		return err
	}
	c.log.Info("upload finished", "device", j.DeviceID, "bytes", len(data), "took", time.Since(start).Round(time.Second))
	return nil
}

// firmwareURL is the URL the device downloads the ZIP from.
func (c *Core) firmwareURL(deviceHost, app, version string) (string, error) {
	host := c.Settings().AdvertiseHost
	if host == "" {
		ip, err := discovery.LocalIPFor(deviceHost)
		if err != nil {
			return "", fmt.Errorf("find own IP for %s: %w", deviceHost, err)
		}
		host = ip
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.opt.FilePort)) + "/fw/" + app + "/" + version + ".zip", nil
}

// FirmwarePath returns the cached ZIP for app/version, for the file server.
func (c *Core) FirmwarePath(app, version string) (string, bool) {
	p, err := c.fw.Path(app, version)
	if err != nil || !c.fw.Have(app, version) {
		return "", false
	}
	return p, true
}

// ----- view -----

// Offer is a firmware the UI can offer for a device.
type Offer struct {
	App     string `json:"app"`
	Desc    string `json:"desc"`
	Channel string `json:"channel"`
	Version string `json:"version"`
	Cached  bool   `json:"cached"`
	Newer   bool   `json:"newer"` // newer than the installed version (same app only)
	Same    bool   `json:"same"`  // same app and version as installed
	Switch  bool   `json:"switch"`
}

// DeviceView is one row in the UI.
type DeviceView struct {
	*Device
	Desc   string   `json:"desc"`
	Offers []Offer  `json:"offers"`
	Job    *Job     `json:"job,omitempty"`
	Drift  []string `json:"drift,omitempty"` // differences to the site settings
}

// State is everything the UI shows.
type State struct {
	Devices     []DeviceView `json:"devices"`
	Settings    Settings     `json:"settings"`
	Scanning    bool         `json:"scanning"`
	Refreshing  bool         `json:"refreshing"`
	LastScan    time.Time    `json:"last_scan"`
	LastRefresh time.Time    `json:"last_refresh"`
	Errors      []string     `json:"errors"`
	FilePort    int          `json:"file_port"`
	CacheFiles  int          `json:"cache_files"` // cached firmware ZIPs
	CacheBytes  int64        `json:"cache_bytes"`
}

// State builds the UI view.
func (c *Core) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := State{
		Devices:  []DeviceView{}, // [] not null in JSON: the UI reads devices.length
		Settings: c.settings, Scanning: c.scanning, Refreshing: c.refreshing,
		LastScan: c.lastScan, LastRefresh: c.lastRefresh, FilePort: c.opt.FilePort,
		Errors: append(append([]string{}, c.scanErrs...), c.refreshErrs...),
	}
	st.CacheFiles, st.CacheBytes = c.fw.CacheSize()
	for _, d := range c.deviceListLocked() {
		v := DeviceView{Device: d, Drift: Drift(c.settings.Site, d.Config)}
		if j := c.jobs[d.ID]; j != nil {
			cp := *j
			v.Job = &cp
		}
		idx := c.fw.Index(d.App)
		if idx != nil {
			v.Desc = idx.Desc
			for _, target := range append([]*firmware.Index{idx}, sortedAlts(idx)...) {
				for _, ch := range Channels {
					r := target.Release(ch)
					if r == nil {
						continue
					}
					o := Offer{App: target.App, Desc: target.Desc, Channel: ch, Version: r.Version,
						Cached: c.fw.Have(target.App, r.Version), Switch: target.App != d.App}
					if !o.Switch {
						cmp := shelly.CompareVersions(r.Version, d.Ver)
						o.Newer, o.Same = cmp > 0, cmp == 0
					}
					v.Offers = append(v.Offers, o)
				}
			}
		}
		st.Devices = append(st.Devices, v)
	}
	return st
}

// ErrBusy means the cache is in use: a firmware check or an update runs.
var ErrBusy = errors.New("busy")

// PurgeCache deletes all cached firmware. The next firmware check downloads
// the offered versions again. It is refused while a check or an update runs,
// because both read the cache.
func (c *Core) PurgeCache() (files int, bytes int64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refreshing {
		return 0, 0, fmt.Errorf("%w: a firmware check is running, try again when it is done", ErrBusy)
	}
	for _, j := range c.jobs {
		if j.State != JobDone && j.State != JobFailed {
			return 0, 0, fmt.Errorf("%w: an update is running, try again when it is done", ErrBusy)
		}
	}
	files, bytes, err = c.fw.Purge()
	c.log.Info("firmware cache purged", "files", files, "bytes", bytes, "err", err)
	return files, bytes, err
}

func sortedAlts(idx *firmware.Index) []*firmware.Index {
	out := mapValues(idx.Alt)
	slices.SortFunc(out, func(a, b *firmware.Index) int { return strings.Compare(a.App, b.App) })
	return out
}

// ----- helpers -----

// compareHosts sorts IP addresses numerically and other names as text after them.
func compareHosts(a, b string) int {
	ia, errA := netip.ParseAddr(a)
	ib, errB := netip.ParseAddr(b)
	switch {
	case errA == nil && errB == nil:
		return ia.Compare(ib)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func mapValues[V any](m map[string]V) []V {
	out := make([]V, 0, len(m))
	for _, k := range keys(m) {
		out = append(out, m[k])
	}
	return out
}

func readJSON(p string, v any) error {
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

// writeMu serializes writes of the state files.
var writeMu sync.Mutex

func writeJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
