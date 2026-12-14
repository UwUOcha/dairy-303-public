package web

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	proxyRefreshEvery  = 30 * time.Second
	proxyMissCooldown  = 5 * time.Second
	proxyLookupTimeout = 2 * time.Second
)

// trustedProxies — чьему X-Forwarded-For верить. Подсети заданы раз и
// навсегда, а имена хостов перечитываются: контейнер прокси после перезапуска
// получает в сети Docker новый адрес, записанный в конфиг IP молча перестаёт
// совпадать, и админка закрывается для всех.
type trustedProxies struct {
	prefixes []netip.Prefix
	hosts    []string
	lookup   func(ctx context.Context, host string) ([]netip.Addr, error)
	now      func() time.Time
	log      *slog.Logger
	addrs    atomic.Pointer[[]netip.Addr]

	mu   sync.Mutex
	last time.Time
}

func newTrustedProxies(prefixes []netip.Prefix, hosts []string, log *slog.Logger) *trustedProxies {
	return &trustedProxies{
		prefixes: prefixes,
		hosts:    hosts,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		now: time.Now,
		log: log,
	}
}

// contains отвечает, доверенный ли peer. Промах по именам перечитывает их
// сразу, но не чаще раза в proxyMissCooldown: первый запрос после перезапуска
// прокси не должен получить 403, а поток прямых запросов — стать потоком
// запросов к DNS.
func (t *trustedProxies) contains(peer netip.Addr) bool {
	for _, p := range t.prefixes {
		if p.Contains(peer) {
			return true
		}
	}
	if len(t.hosts) == 0 {
		return false
	}
	if t.resolved(peer) {
		return true
	}
	t.refresh(false)
	return t.resolved(peer)
}

func (t *trustedProxies) resolved(peer netip.Addr) bool {
	addrs := t.addrs.Load()
	return addrs != nil && slices.Contains(*addrs, peer)
}

// refresh заменяет адреса целиком: имя, которое перестало резолвиться
// (контейнер остановлен), перестаёт быть доверенным, а не оставляет свой
// прежний IP тому, кто займёт его следующим.
func (t *trustedProxies) refresh(force bool) {
	if len(t.hosts) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !force && t.now().Sub(t.last) < proxyMissCooldown {
		return
	}
	t.last = t.now()
	var addrs []netip.Addr
	var failed error
	for _, host := range t.hosts {
		ctx, cancel := context.WithTimeout(context.Background(), proxyLookupTimeout)
		found, err := t.lookup(ctx, host)
		cancel()
		if err != nil {
			failed = err
		}
		for _, a := range found {
			addrs = append(addrs, a.Unmap())
		}
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	addrs = slices.Compact(addrs)
	// Пишем в журнал только смену адресов, иначе остановленный прокси
	// давал бы предупреждение каждые полминуты.
	if old := t.addrs.Load(); old == nil || !slices.Equal(*old, addrs) {
		if failed != nil {
			t.log.Warn("доверенный прокси не резолвится", "hosts", t.hosts, "addrs", addrs, "error", failed)
		} else {
			t.log.Info("адреса доверенного прокси", "hosts", t.hosts, "addrs", addrs)
		}
	}
	t.addrs.Store(&addrs)
}

func (t *trustedProxies) run(ctx context.Context) {
	if len(t.hosts) == 0 {
		return
	}
	tick := time.NewTicker(proxyRefreshEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			t.refresh(true)
		}
	}
}
