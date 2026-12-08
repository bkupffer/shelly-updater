package core

import (
	"slices"
	"testing"
)

func TestCompareHosts(t *testing.T) {
	hosts := []string{"192.168.1.245", "shelly.local", "192.168.1.40", "192.168.1.118", "10.0.0.1"}
	slices.SortFunc(hosts, compareHosts)
	want := []string{"10.0.0.1", "192.168.1.40", "192.168.1.118", "192.168.1.245", "shelly.local"}
	if !slices.Equal(hosts, want) {
		t.Fatalf("got %v", hosts)
	}
}
