package main

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/miekg/dns"
)

func defaultValue(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func dnsUpstreams(configured, gateway string) ([]string, error) {
	var servers []string
	if configured != "" {
		servers = strings.Split(configured, ",")
	} else {
		cfg, err := dns.ClientConfigFromFile("/etc/resolv.conf")
		if err != nil {
			return nil, fmt.Errorf("read DNS upstreams: %w", err)
		}
		servers = cfg.Servers
	}
	result := make([]string, 0, len(servers))
	for _, server := range servers {
		ip, err := netip.ParseAddr(strings.TrimSpace(server))
		if err != nil || ip.IsUnspecified() || ip.String() == gateway {
			return nil, fmt.Errorf("invalid internal DNS upstream %q", server)
		}
		result = append(result, net.JoinHostPort(ip.String(), "53"))
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("no DNS upstreams configured")
	}
	return result, nil
}
