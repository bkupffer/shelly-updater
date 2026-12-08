package core

import (
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bkupffer/shelly-updater/internal/firmware"
)

// A fresh install has no devices. The UI reads devices.length, so the
// JSON must hold [] and not null.
func TestStateEmptyLists(t *testing.T) {
	dir := t.TempDir()
	fw := firmware.NewManager(filepath.Join(dir, "fw"), nil)
	c, err := New(Options{DataDir: dir}, fw, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c.State())
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"devices":[]`, `"errors":[]`} {
		if !strings.Contains(string(b), field) {
			t.Errorf("state JSON has no %s: %s", field, b)
		}
	}
}
