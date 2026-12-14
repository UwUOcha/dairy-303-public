package web

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// tier — сколько запросов позволено одному клиенту.
//
// Гостя сайт узнаёт по адресу, а за одним адресом бывает целое общежитие или
// Wi-Fi корпуса, поэтому гостевой лимит рассчитан на перемену, когда десятки
// человек открывают расписание разом: первая загрузка — около семи запросов к
// ядру, тридцать человек — двести с лишним за секунду. Вошедший узнаётся по аккаунту бота, и
// соседи по сети его лимит не делят.
type tier struct {
	rate     rate.Limit
	burst    int
	inflight int
}

var (
	guestTier   = tier{rate: 20, burst: 300, inflight: 12}
	accountTier = tier{rate: 20, burst: 200, inflight: 8}
)

const (
	// strikeLimit отказов за strikeWindow — это уже не перемена в корпусе, а
	// скрипт, который не смотрит на ответы: человек после пары отказов ждёт.
	strikeWindow = time.Minute
	strikeLimit  = 120
	// Бан растёт вдвое с каждым повтором и забывается за сутки без нарушений.
	banBase   = 5 * time.Minute
	banMax    = 24 * time.Hour
	banForget = 24 * time.Hour
	// Память о клиентах ограничена: распределённый перебор адресов не должен
	// превращаться в рост карты без конца.
	guardIdle    = 10 * time.Minute
	guardMaxKeys = 50000
)

type verdict int

const (
	pass verdict = iota
	limited
	banned
)

type guardClient struct {
	limiter  *rate.Limiter
	inflight int
	strikes  int
	window   time.Time
	until    time.Time
	bans     int
	lastBan  time.Time
	seen     time.Time
}

// guard считает запросы каждого клиента и блокирует тех, кто продолжает
// стучаться после отказов.
type guard struct {
	now func() time.Time
	log *slog.Logger

	mu      sync.Mutex
	clients map[string]*guardClient
	swept   time.Time
}

func newGuard(log *slog.Logger) *guard {
	return &guard{now: time.Now, log: log, clients: map[string]*guardClient{}}
}

// enter пропускает запрос клиента key или объясняет отказ. release нужно
// вызвать по окончании пропущенного запроса; until — конец бана.
func (g *guard) enter(key, label string, t tier) (release func(), v verdict, until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if now.Sub(g.swept) > time.Minute {
		g.sweep(now)
	}
	c := g.clients[key]
	if c == nil {
		if len(g.clients) >= guardMaxKeys {
			g.sweep(now)
		}
		if len(g.clients) >= guardMaxKeys {
			return nil, limited, time.Time{}
		}
		c = &guardClient{limiter: rate.NewLimiter(t.rate, t.burst)}
		g.clients[key] = c
	}
	c.seen = now
	if now.Before(c.until) {
		return nil, banned, c.until
	}
	// Упор в параллельность не нарушение: за одним NAT десятки человек
	// открывают расписание в одну секунду. Банит только превышение темпа.
	if c.inflight >= t.inflight {
		return nil, limited, time.Time{}
	}
	if c.limiter.AllowN(now, 1) {
		c.inflight++
		return func() {
			g.mu.Lock()
			c.inflight--
			g.mu.Unlock()
		}, pass, time.Time{}
	}
	if now.Sub(c.window) > strikeWindow {
		c.window, c.strikes = now, 0
	}
	c.strikes++
	if c.strikes < strikeLimit {
		return nil, limited, time.Time{}
	}
	if now.Sub(c.lastBan) > banForget {
		c.bans = 0
	}
	ban := banBase << c.bans
	if ban > banMax || ban <= 0 {
		ban = banMax
	}
	c.bans++
	c.lastBan = now
	c.until = now.Add(ban)
	c.strikes = 0
	g.log.Warn("сайт: клиент заблокирован", "клиент", label, "до", c.until.Format(time.RFC3339), "бан", c.bans)
	return nil, banned, c.until
}

// sweep забывает клиентов, которые давно молчат и не под баном. Счётчик
// эскалации ради этого не держим: за guardIdle лимит и так восстановился, а
// бан, пока действует, клиента из памяти не отпускает.
func (g *guard) sweep(now time.Time) {
	g.swept = now
	for key, c := range g.clients {
		if c.inflight == 0 && now.Sub(c.seen) > guardIdle && now.After(c.until) && now.Sub(c.lastBan) > banForget {
			delete(g.clients, key)
		}
	}
}

// guestKey — ключ гостя: адрес IPv4 целиком, IPv6 — подсеть /64, потому что
// столько получает один абонент, и перебор адресов внутри неё ничего не даёт.
func guestKey(addr netip.Addr) string {
	if addr.Is6() && !addr.Is4In6() {
		p, _ := addr.Prefix(64)
		return "ip:" + p.String()
	}
	return "ip:" + addr.Unmap().String()
}

// clientAddr — адрес посетителя. С настроенными доверенными прокси верим только
// их X-Forwarded-For. Без них остаётся прежнее правило: порт webd наружу не
// публикуется, а Caddy перезаписывает заголовок одним адресом.
func clientAddr(r *http.Request, proxies *trustedProxies) netip.Addr {
	if proxies != nil {
		if addr, ok := adminClientIP(r, proxies); ok {
			return addr
		}
	} else if v := r.Header.Values("X-Forwarded-For"); len(v) == 1 {
		if addr, err := netip.ParseAddr(strings.TrimSpace(v[0])); err == nil {
			return addr.Unmap()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, _ := netip.ParseAddr(host)
	return addr.Unmap()
}

// sessionCache помнит, чьи сессии недавно проверены. Без него каждый запрос
// вошедшего человека открывал бы пишущую транзакцию ядра только ради выбора
// лимита. Отозванная сессия держит повышенный лимит не дольше sessionCheckTTL;
// заметки и вход ядро проверяет само, мимо этой памяти.
type sessionCache struct {
	now func() time.Time

	mu    sync.Mutex
	known map[string]sessionEntry
}

type sessionEntry struct {
	account string // «tg:123»; пусто — сессия недействительна
	at      time.Time
}

const (
	sessionCheckTTL = time.Minute
	sessionCacheMax = 20000
)

func newSessionCache() *sessionCache {
	return &sessionCache{now: time.Now, known: map[string]sessionEntry{}}
}

func sessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:16])
}

// lookup отвечает, известна ли сессия, и чья она.
func (s *sessionCache) lookup(token string) (account string, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.known[sessionKey(token)]
	if !ok || s.now().Sub(e.at) > sessionCheckTTL {
		return "", false
	}
	return e.account, true
}

func (s *sessionCache) remember(token, account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.known) >= sessionCacheMax {
		s.known = map[string]sessionEntry{}
	}
	s.known[sessionKey(token)] = sessionEntry{account: account, at: s.now()}
}

func (s *sessionCache) forget(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.known, sessionKey(token))
}
