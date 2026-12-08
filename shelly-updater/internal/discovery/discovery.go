// Package discovery finds Shelly devices with mDNS and with a subnet scan.
package discovery

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/mdns"
)

// MaxHostsPerSubnet limits the size of one scanned subnet (a /22).
const MaxHostsPerSubnet = 1024

// MDNS returns the IPv4 addresses of hosts that announce _shelly._tcp.
func MDNS(ctx context.Context, timeout time.Duration) ([]string, error) {
	entries := make(chan *mdns.ServiceEntry, 64)
	var hosts []string
	seen := map[string]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range entries {
			if e.AddrV4 == nil {
				continue
			}
			h := e.AddrV4.String()
			if !seen[h] {
				seen[h] = true
				hosts = append(hosts, h)
			}
		}
	}()
	params := mdns.DefaultParams("_shelly._tcp")
	params.Entries = entries
	params.Timeout = timeout
	params.DisableIPv6 = true
	params.Logger = log.New(io.Discard, "", 0)
	err := mdns.QueryContext(ctx, params)
	close(entries)
	<-done
	return hosts, err
}

// Hosts lists the host addresses of a CIDR like "192.168.1.0/24".
// A single address like "192.168.1.5" is also accepted.
func Hosts(cidr string) ([]string, error) {
	cidr = strings.TrimSpace(cidr)
	if !strings.Contains(cidr, "/") {
		a, err := netip.ParseAddr(cidr)
		if err != nil || !a.Is4() {
			return nil, fmt.Errorf("invalid IPv4 address %q", cidr)
		}
		return []string{a.String()}, nil
	}
	p, err := netip.ParsePrefix(cidr)
	if err != nil || !p.Addr().Is4() {
		return nil, fmt.Errorf("invalid IPv4 subnet %q", cidr)
	}
	p = p.Masked()
	if p.Bits() < 22 {
		return nil, fmt.Errorf("subnet %q is too large (max /22)", cidr)
	}
	var out []string
	for a := p.Addr(); p.Contains(a); a = a.Next() {
		out = append(out, a.String())
	}
	if p.Bits() <= 30 && len(out) > 2 {
		out = out[1 : len(out)-1] // skip network and broadcast address
	}
	return out, nil
}

// Scan calls probe for every host with limited parallelism.
func Scan(ctx context.Context, hosts []string, parallel int, probe func(ctx context.Context, host string)) {
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, h := range hosts {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			defer func() { <-sem }()
			probe(ctx, h)
		}(h)
	}
	wg.Wait()
}

// LocalIPFor returns the local IP address used to reach host.
// No packet is sent: a UDP "connect" only selects the route.
func LocalIPFor(host string) (string, error) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	c, err := net.Dial("udp4", net.JoinHostPort(host, "80"))
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String(), nil
}
