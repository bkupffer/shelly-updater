package discovery

import "testing"

func TestHosts(t *testing.T) {
	h, err := Hosts("192.168.1.0/24")
	if err != nil || len(h) != 254 || h[0] != "192.168.1.1" || h[253] != "192.168.1.254" {
		t.Fatalf("/24: %d hosts, err %v", len(h), err)
	}
	h, err = Hosts("192.168.1.219/32")
	if err != nil || len(h) != 1 || h[0] != "192.168.1.219" {
		t.Fatalf("/32: %v %v", h, err)
	}
	h, err = Hosts(" 192.168.1.219 ")
	if err != nil || len(h) != 1 {
		t.Fatalf("single IP: %v %v", h, err)
	}
	h, err = Hosts("10.0.0.5/22")
	if err != nil || len(h) != 1022 || h[0] != "10.0.0.1" {
		t.Fatalf("/22 not masked: %d %v", len(h), err)
	}
	for _, bad := range []string{"10.0.0.0/16", "nope", "fe80::/64", ""} {
		if _, err := Hosts(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
