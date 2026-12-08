package firmware

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseIndex(t *testing.T) {
	data, err := os.ReadFile("testdata/index_S2PMG4ZB.json")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := ParseIndex("S2PMG4ZB", data)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Stable == nil || idx.Beta == nil {
		t.Fatalf("stable/beta missing: %+v", idx)
	}
	alt := idx.ForApp("S2PMG4")
	if alt == nil || alt.Stable == nil {
		t.Fatalf("alt S2PMG4 missing: %+v", idx.Alt)
	}
	if idx.ForApp("S2PMG4ZB") != idx || idx.ForApp("") != idx {
		t.Error("ForApp of own app must return the index itself")
	}
	if idx.ForApp("NOPE") != nil {
		t.Error("unknown app must return nil")
	}
	var nilIdx *Index
	if nilIdx.ForApp("x") != nil || nilIdx.Release("stable") != nil {
		t.Error("nil index must be safe")
	}
}

func TestParseIndexDropsUnsafeNames(t *testing.T) {
	idx, err := ParseIndex("A", []byte(`{"stable":{"version":"../x","url":"https://fwcdn.shelly.cloud/a"},
		"alt":{"../evil":{"stable":{"version":"1.0.0","url":"u"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if idx.Stable != nil {
		t.Error("unsafe version accepted")
	}
	if len(idx.Alt) != 0 {
		t.Error("unsafe alt app accepted")
	}
}

func TestValidName(t *testing.T) {
	for _, s := range []string{"S2PMG4ZB", "2.2.2-beta1", "a_b"} {
		if !ValidName(s) {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []string{"", "..", "a/b", "../x", ".hidden", "a..b"} {
		if ValidName(s) {
			t.Errorf("%q should be invalid", s)
		}
	}
}

func writeZip(t *testing.T, p, manifest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write([]byte(manifest))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestManifestAndPrune(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, nil)
	p, _ := m.Path("APP", "1.0.0")
	writeZip(t, p, `{"name":"APP","version":"1.0.0","compatible":"APP*"}`)
	old, _ := m.Path("APP", "0.9.0")
	writeZip(t, old, `{"name":"APP","version":"0.9.0"}`)

	man, err := m.Manifest("APP", "1.0.0")
	if err != nil || man.Compatible != "APP*" {
		t.Fatalf("manifest: %+v %v", man, err)
	}
	if err := m.Prune(map[string]bool{"APP/1.0.0": true}); err != nil {
		t.Fatal(err)
	}
	if !m.Have("APP", "1.0.0") || m.Have("APP", "0.9.0") {
		t.Error("prune kept or deleted the wrong file")
	}
	if _, err := m.Path("../x", "1"); err == nil {
		t.Error("path traversal accepted")
	}
}

func TestEnsureRefusesForeignURL(t *testing.T) {
	m := NewManager(t.TempDir(), NewHTTPClient())
	_, err := m.Ensure(t.Context(), "APP", &Release{Version: "1.0.0", URL: "https://example.com/fw.zip"})
	if err == nil {
		t.Fatal("foreign URL accepted")
	}
}

// TestLiveIndex checks TLS against the real Shelly servers. Skipped with -short.
func TestLiveIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("network test")
	}
	m := NewManager(t.TempDir(), NewHTTPClient())
	idx, err := m.FetchIndex(t.Context(), "S2PMG4ZB")
	if err != nil {
		t.Fatal(err)
	}
	if idx.Stable == nil {
		t.Fatal("no stable release")
	}
	// The firmware CDN must pass TLS too; a public site must not (Allterco CA only).
	c := NewHTTPClient()
	resp, err := c.Get("https://fwcdn.shelly.cloud/")
	if err == nil {
		resp.Body.Close()
	}
	if err != nil && strings.Contains(err.Error(), "tls") {
		t.Fatalf("fwcdn TLS failed: %v", err)
	}
	if _, err := c.Get("https://example.com/"); err == nil {
		t.Fatal("public site accepted: only the Allterco CA must be trusted")
	}
}

func TestPurge(t *testing.T) {
	m := NewManager(t.TempDir(), nil)
	for _, v := range []string{"1.0.0", "1.1.0-beta1"} {
		p, _ := m.Path("APP", v)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if n, b := m.CacheSize(); n != 2 || b != 200 {
		t.Fatalf("CacheSize = %d files, %d bytes; want 2, 200", n, b)
	}
	n, b, err := m.Purge()
	if err != nil || n != 2 || b != 200 {
		t.Fatalf("Purge = %d, %d, %v; want 2, 200, nil", n, b, err)
	}
	if m.Have("APP", "1.0.0") {
		t.Fatal("ZIP still cached after Purge")
	}
	if n, _ := m.CacheSize(); n != 0 {
		t.Fatalf("CacheSize after Purge = %d files, want 0", n)
	}
}
