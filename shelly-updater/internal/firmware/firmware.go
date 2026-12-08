// Package firmware reads the Shelly update index and caches firmware ZIPs.
package firmware

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// allterco_ca.pem is the private CA used by updates.shelly.cloud and
// fwcdn.shelly.cloud. It was extracted from the fs.img of a Shelly firmware.
//
//go:embed allterco_ca.pem
var caPEM []byte

// IndexBaseURL is the Shelly update index. One JSON document per app.
const IndexBaseURL = "https://updates.shelly.cloud/update/"

const maxZipSize = 32 << 20

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName reports whether s is safe to use as an app name or version in a path.
func ValidName(s string) bool { return safeName.MatchString(s) && !strings.Contains(s, "..") }

// Release is one firmware build from the index.
type Release struct {
	Version string `json:"version"`
	BuildID string `json:"build_id"`
	URL     string `json:"url"`
}

// Index is the parsed update index for one app.
type Index struct {
	App     string            `json:"app"`
	Name    string            `json:"name"`
	Desc    string            `json:"desc"`
	Stable  *Release          `json:"stable,omitempty"`
	Beta    *Release          `json:"beta,omitempty"`
	Alt     map[string]*Index `json:"alt,omitempty"`
	Fetched time.Time         `json:"fetched"`
}

// Release returns the release for a channel ("stable" or "beta").
func (i *Index) Release(channel string) *Release {
	if i == nil {
		return nil
	}
	switch channel {
	case "stable":
		return i.Stable
	case "beta":
		return i.Beta
	}
	return nil
}

// ForApp returns the index for app: the index itself or one of its alt entries.
func (i *Index) ForApp(app string) *Index {
	if i == nil {
		return nil
	}
	if app == "" || app == i.App {
		return i
	}
	return i.Alt[app]
}

type rawIndex struct {
	Stable *Release            `json:"stable"`
	Beta   *Release            `json:"beta"`
	Name   string              `json:"name"`
	Desc   string              `json:"desc"`
	Alt    map[string]rawIndex `json:"alt"`
}

// ParseIndex parses an index document for app.
func ParseIndex(app string, data []byte) (*Index, error) {
	var raw rawIndex
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse index %s: %w", app, err)
	}
	idx := convert(app, raw)
	idx.Alt = map[string]*Index{}
	for name, alt := range raw.Alt {
		if ValidName(name) {
			idx.Alt[name] = convert(name, alt)
		}
	}
	return idx, nil
}

func convert(app string, raw rawIndex) *Index {
	idx := &Index{App: app, Name: raw.Name, Desc: raw.Desc, Fetched: time.Now()}
	if validRelease(raw.Stable) {
		idx.Stable = raw.Stable
	}
	if validRelease(raw.Beta) {
		idx.Beta = raw.Beta
	}
	return idx
}

func validRelease(r *Release) bool {
	return r != nil && ValidName(r.Version) && r.URL != ""
}

// Manifest is the manifest.json inside a firmware ZIP.
type Manifest struct {
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Version    string `json:"version"`
	BuildID    string `json:"build_id"`
	Compatible string `json:"compatible"`
}

// NewHTTPClient returns a client that trusts only the Allterco CA.
func NewHTTPClient() *http.Client {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		panic("firmware: embedded Allterco CA is invalid")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The Shelly server certificates carry the host name only in the
		// Common Name, without SANs. Go's default check rejects that, so the
		// default check is off and VerifyConnection does the full check.
		InsecureSkipVerify: true,
		VerifyConnection:   func(cs tls.ConnectionState) error { return verifyConn(pool, cs) },
	}
	return &http.Client{Transport: tr, Timeout: 5 * time.Minute}
}

// verifyConn checks the chain against the Allterco CA and the host name
// against the SANs, or the Common Name if the certificate has no SANs.
func verifyConn(pool *x509.CertPool, cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("tls: no server certificate")
	}
	leaf := cs.PeerCertificates[0]
	inter := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: pool, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return fmt.Errorf("tls: %w", err)
	}
	if len(leaf.DNSNames) > 0 || len(leaf.IPAddresses) > 0 {
		return leaf.VerifyHostname(cs.ServerName)
	}
	if !strings.EqualFold(leaf.Subject.CommonName, cs.ServerName) {
		return fmt.Errorf("tls: certificate is for %q, not %q", leaf.Subject.CommonName, cs.ServerName)
	}
	return nil
}

// Manager fetches indexes and keeps firmware ZIPs in a directory.
type Manager struct {
	// IndexURL is the index base URL, IndexBaseURL by default. Tests change it.
	IndexURL string

	dir    string
	client *http.Client

	mu      sync.Mutex
	indexes map[string]*Index
	dlMu    sync.Mutex // one download at a time
}

// NewManager creates a Manager that stores ZIPs below dir.
func NewManager(dir string, client *http.Client) *Manager {
	return &Manager{IndexURL: IndexBaseURL, dir: dir, client: client, indexes: map[string]*Index{}}
}

// FetchIndex downloads and stores the index for app.
func (m *Manager) FetchIndex(ctx context.Context, app string) (*Index, error) {
	if !ValidName(app) {
		return nil, fmt.Errorf("invalid app name %q", app)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.IndexURL+app, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch index %s: %w", app, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch index %s: HTTP %d", app, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read index %s: %w", app, err)
	}
	idx, err := ParseIndex(app, data)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.indexes[app] = idx
	m.mu.Unlock()
	// Keep it on disk, so a restart does not need to fetch it again.
	if err := os.MkdirAll(filepath.Join(m.dir, app), 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(m.dir, app, indexFile), data, 0o644)
	}
	return idx, nil
}

// ForgetIndex drops the own index of app, in memory and on disk.
func (m *Manager) ForgetIndex(app string) {
	if !ValidName(app) {
		return
	}
	m.mu.Lock()
	delete(m.indexes, app)
	m.mu.Unlock()
	_ = os.Remove(filepath.Join(m.dir, app, indexFile))
}

// indexFile is the stored index of an app: dir/<app>/index.json.
const indexFile = "index.json"

// LoadIndexes reads the indexes stored by FetchIndex. It returns when the
// newest one was fetched, or the zero time if none is stored.
func (m *Manager) LoadIndexes() (newest time.Time) {
	apps, err := os.ReadDir(m.dir)
	if err != nil {
		return time.Time{}
	}
	for _, a := range apps {
		if !a.IsDir() || !ValidName(a.Name()) {
			continue
		}
		p := filepath.Join(m.dir, a.Name(), indexFile)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		idx, err := ParseIndex(a.Name(), data)
		if err != nil {
			continue
		}
		m.mu.Lock()
		m.indexes[a.Name()] = idx
		m.mu.Unlock()
		if st, err := os.Stat(p); err == nil && st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	return newest
}

// PutIndex stores an index as if it was fetched (used by tests).
func (m *Manager) PutIndex(idx *Index) {
	m.mu.Lock()
	m.indexes[idx.App] = idx
	m.mu.Unlock()
}

// Index returns the last fetched index for app, or nil.
// An app that was not fetched itself but is the alternative firmware of a
// fetched one (Matter in the Zigbee index) gets a mirrored index: its own
// releases, with the fetched app as its alternative.
func (m *Manager) Index(app string) *Index {
	m.mu.Lock()
	defer m.mu.Unlock()
	if idx := m.indexes[app]; idx != nil {
		return idx
	}
	for _, name := range slices.Sorted(maps.Keys(m.indexes)) {
		parent := m.indexes[name]
		if alt := parent.Alt[app]; alt != nil {
			back := *parent
			back.Alt = nil
			mirror := *alt
			mirror.Alt = map[string]*Index{parent.App: &back}
			return &mirror
		}
	}
	return nil
}

// Path returns the cache path of a firmware ZIP.
func (m *Manager) Path(app, version string) (string, error) {
	if !ValidName(app) || !ValidName(version) {
		return "", errors.New("invalid app or version")
	}
	return filepath.Join(m.dir, app, version+".zip"), nil
}

// Have reports whether the ZIP for app/version is cached.
func (m *Manager) Have(app, version string) bool {
	p, err := m.Path(app, version)
	if err != nil {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Ensure downloads the release for app into the cache if it is missing.
func (m *Manager) Ensure(ctx context.Context, app string, r *Release) (string, error) {
	p, err := m.Path(app, r.Version)
	if err != nil {
		return "", err
	}
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	if m.Have(app, r.Version) {
		return p, nil
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".shelly.cloud") {
		return "", fmt.Errorf("refusing firmware URL %q", r.URL)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s %s: %w", app, r.Version, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s %s: HTTP %d", app, r.Version, resp.StatusCode)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxZipSize+1))
	if err != nil {
		return "", fmt.Errorf("download %s %s: %w", app, r.Version, err)
	}
	if n > maxZipSize {
		return "", fmt.Errorf("download %s %s: file too large", app, r.Version)
	}
	// The last part of a fwcdn URL is the SHA-256 of the ZIP.
	if want := path.Base(u.Path); sha256Hex.MatchString(want) {
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return "", fmt.Errorf("download %s %s: SHA-256 mismatch", app, r.Version)
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	man, err := ReadManifest(tmp.Name())
	if err != nil {
		return "", fmt.Errorf("check %s %s: %w", app, r.Version, err)
	}
	if man.Name != app || man.Version != r.Version {
		return "", fmt.Errorf("check %s %s: manifest says %s %s", app, r.Version, man.Name, man.Version)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return "", err
	}
	return p, nil
}

// Manifest reads the manifest of a cached ZIP.
func (m *Manager) Manifest(app, version string) (*Manifest, error) {
	p, err := m.Path(app, version)
	if err != nil {
		return nil, err
	}
	return ReadManifest(p)
}

// ReadManifest opens a firmware ZIP and returns its manifest.json.
func ReadManifest(path string) (*Manifest, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("not a firmware ZIP: %w", err)
	}
	defer zr.Close()
	f, err := zr.Open("manifest.json")
	if err != nil {
		return nil, errors.New("manifest.json missing")
	}
	defer f.Close()
	var man Manifest
	if err := json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&man); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	return &man, nil
}

// Prune deletes cached ZIPs whose "app/version" key is not in keep.
func (m *Manager) Prune(keep map[string]bool) error {
	apps, err := os.ReadDir(m.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, a := range apps {
		if !a.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(m.dir, a.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			version, ok := strings.CutSuffix(f.Name(), ".zip")
			if !ok || keep[a.Name()+"/"+version] {
				continue
			}
			_ = os.Remove(filepath.Join(m.dir, a.Name(), f.Name()))
		}
	}
	return nil
}

// CacheSize returns the number and total size of the cached ZIPs.
func (m *Manager) CacheSize() (files int, bytes int64) {
	m.walkZips(func(path string, size int64) {
		files++
		bytes += size
	})
	return files, bytes
}

// Purge deletes every cached ZIP and returns what it deleted.
// It waits for a running download to finish first.
func (m *Manager) Purge() (files int, bytes int64, err error) {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	m.walkZips(func(path string, size int64) {
		if e := os.Remove(path); e != nil {
			err = errors.Join(err, e)
			return
		}
		files++
		bytes += size
	})
	return files, bytes, err
}

// walkZips calls fn for every cached ZIP (dir/<app>/<version>.zip).
func (m *Manager) walkZips(fn func(path string, size int64)) {
	apps, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, a := range apps {
		if !a.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(m.dir, a.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".zip") {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			fn(filepath.Join(m.dir, a.Name(), f.Name()), info.Size())
		}
	}
}
