package shelly

import "testing"

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.2.1", "2.1.0", 1},
		{"2.1.0", "2.2.1", -1},
		{"2.2.1", "2.2.1", 0},
		{"2.2.2-beta1", "2.2.1", 1},
		{"2.2.2-beta1", "2.2.2", -1},
		{"2.2.2-beta2", "2.2.2-beta1", 1},
		{"2.2.2-beta10", "2.2.2-beta9", 1},
		{"2.2.2-rc1", "2.2.2-beta3", 1},
		{"1.10.0", "1.9.0", 1},
		{"1.0", "1.0.0", 0},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
