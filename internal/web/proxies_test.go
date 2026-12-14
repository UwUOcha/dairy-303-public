package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/config"
	"github.com/UwUOcha/dairy-303-public/internal/profile"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

type fakeDNS struct {
	addrs   []netip.Addr
	err     error
	lookups int
}

func (d *fakeDNS) proxies(now *time.Time) *trustedProxies {
	t := newTrustedProxies(nil, []string{"proxy"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.lookup = func(context.Context, string) ([]netip.Addr, error) {
		d.lookups++
		return d.addrs, d.err
	}
	t.now = func() time.Time { return *now }
	return t
}

func TestTrustedProxyHostFollowsRestartedContainer(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	dns := &fakeDNS{addrs: []netip.Addr{netip.MustParseAddr("172.18.0.5")}}
	p := dns.proxies(&now)
	p.refresh(true)
	if !p.contains(netip.MustParseAddr("172.18.0.5")) {
		t.Fatal("resolved proxy is not trusted")
	}
	// Прокси перезапустился и занял другой адрес: первый же запрос с него
	// перечитывает имя, а не ждёт периодического обновления.
	now = now.Add(time.Minute)
	dns.addrs = []netip.Addr{netip.MustParseAddr("::ffff:172.18.0.2")}
	if !p.contains(netip.MustParseAddr("172.18.0.2")) {
		t.Fatal("new proxy address is not trusted after a miss")
	}
	if p.contains(netip.MustParseAddr("172.18.0.5")) {
		t.Fatal("stale proxy address is still trusted")
	}
}

func TestTrustedProxyMissesAreRateLimited(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	dns := &fakeDNS{addrs: []netip.Addr{netip.MustParseAddr("172.18.0.2")}}
	p := dns.proxies(&now)
	p.refresh(true)
	for range 50 {
		p.contains(netip.MustParseAddr("203.0.113.8"))
	}
	if dns.lookups != 1 {
		t.Fatalf("misses within cooldown caused %d lookups", dns.lookups)
	}
	now = now.Add(proxyMissCooldown)
	p.contains(netip.MustParseAddr("203.0.113.8"))
	if dns.lookups != 2 {
		t.Fatalf("miss after cooldown caused %d lookups", dns.lookups)
	}
}

func TestTrustedProxyFailsClosedWhenNameDisappears(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	dns := &fakeDNS{addrs: []netip.Addr{netip.MustParseAddr("172.18.0.2")}}
	p := dns.proxies(&now)
	p.refresh(true)
	dns.addrs, dns.err = nil, errors.New("no such host")
	p.refresh(true)
	if p.contains(netip.MustParseAddr("172.18.0.2")) {
		t.Fatal("address of a stopped proxy stays trusted")
	}
}

func TestAdminTrustsForwardedAddressFromNamedProxy(t *testing.T) {
	old := profile.Current()
	p := old
	p.AdminTG = "700"
	profile.Set(p)
	defer profile.Set(old)
	ips, _ := config.ParsePrefixes("203.0.113.7")
	now := time.Unix(1_700_000_000, 0)
	dns := &fakeDNS{addrs: []netip.Addr{netip.MustParseAddr("10.0.0.2")}}
	proxies := dns.proxies(&now)
	proxies.refresh(true)
	identity := &adminIdentity{response: store.WebAuthResponse{Platform: "tg", ExtID: "700"}}
	h := adminGate(http.NotFoundHandler(), http.NotFoundHandler(), identity, config.Admin{AllowIPs: ips}, proxies, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tt := range []struct {
		peer, xff string
		want      int
	}{
		{"10.0.0.2:1", "203.0.113.7", 200},
		{"10.0.0.2:1", "203.0.113.8", 403},
		{"10.0.0.3:1", "203.0.113.7", 403},
	} {
		r := httptest.NewRequest("GET", "/admin/access", nil)
		r.RemoteAddr = tt.peer
		r.Header.Set("X-Forwarded-For", tt.xff)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: strings.Repeat("a", 43)})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Fatalf("%s via %s: got %d want %d", tt.xff, tt.peer, w.Code, tt.want)
		}
	}
}
