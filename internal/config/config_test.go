package config

import (
	"net/netip"
	"slices"
	"testing"
)

func TestParseProxiesSeparatesNamesFromAddresses(t *testing.T) {
	prefixes, hosts, err := ParseProxies("172.18.0.5, Demo-Caddy-1 10.0.0.0/8 fd00::1 proxy_2.internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("172.18.0.5/32"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::1/128")}
	if !slices.Equal(prefixes, want) {
		t.Fatal(prefixes)
	}
	if !slices.Equal(hosts, []string{"demo-caddy-1", "proxy_2.internal"}) {
		t.Fatal(hosts)
	}
}

func TestParseProxiesRejectsBrokenAddresses(t *testing.T) {
	// Опечатка в адресе не должна молча превратиться в имя для DNS.
	for _, raw := range []string{"10.0.0.300", "10.0.0.0/33", "-proxy", ".proxy", "proxy/24", "caddy:443"} {
		if _, _, err := ParseProxies(raw); err == nil {
			t.Error(raw)
		}
	}
}

func TestAllowListAcceptsNoNames(t *testing.T) {
	if _, err := ParsePrefixes("caddy"); err == nil {
		t.Fatal("client allowlist must not depend on DNS")
	}
}
