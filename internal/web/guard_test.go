package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

func quietGuard(now *time.Time) *guard {
	g := newGuard(slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.now = func() time.Time { return *now }
	return g
}

func TestGuardBansOnlyThoseWhoIgnoreRefusals(t *testing.T) {
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	g := quietGuard(&now)
	small := tier{rate: 1, burst: 3, inflight: 10}
	hit := func(key string) verdict {
		release, v, _ := g.enter(key, key, small)
		if release != nil {
			release()
		}
		return v
	}
	for i := 0; i < 3; i++ {
		if v := hit("ip:a"); v != pass {
			t.Fatalf("запрос %d в пределах запаса: %v", i, v)
		}
	}
	// Человек, получивший пару отказов и подождавший, не банится.
	for i := 0; i < 5; i++ {
		if v := hit("ip:a"); v != limited {
			t.Fatal(v)
		}
	}
	now = now.Add(2 * time.Minute)
	if v := hit("ip:a"); v != pass {
		t.Fatal(v)
	}
	// Скрипт, долбящий после отказов, получает бан, соседний адрес — нет.
	var until time.Time
	for i := 0; i < strikeLimit+5; i++ {
		_, v, u := g.enter("ip:a", "a", small)
		if v == banned {
			until = u
			break
		}
	}
	if until != now.Add(banBase) {
		t.Fatalf("первый бан до %v", until)
	}
	if v := hit("ip:b"); v != pass {
		t.Fatal("бан задел соседа")
	}
	now = now.Add(banBase - time.Second)
	if v := hit("ip:a"); v != banned {
		t.Fatal("бан кончился раньше срока")
	}
	// Повтор удваивает бан.
	now = now.Add(time.Hour)
	for i := 0; i < strikeLimit+5; i++ {
		if _, v, u := g.enter("ip:a", "a", small); v == banned {
			until = u
			break
		}
	}
	if until != now.Add(2*banBase) {
		t.Fatalf("повторный бан до %v", until)
	}
	// Сутки без нарушений — и счёт начинается заново.
	now = now.Add(banForget + time.Hour)
	for i := 0; i < strikeLimit+5; i++ {
		if _, v, u := g.enter("ip:a", "a", small); v == banned {
			until = u
			break
		}
	}
	if until != now.Add(banBase) {
		t.Fatalf("забытый бан до %v", until)
	}
}

func TestGuardCapsParallelRequestsAndForgetsIdleClients(t *testing.T) {
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	g := quietGuard(&now)
	two := tier{rate: 100, burst: 100, inflight: 2}
	r1, _, _ := g.enter("ip:a", "a", two)
	r2, _, _ := g.enter("ip:a", "a", two)
	if _, v, _ := g.enter("ip:a", "a", two); v != limited {
		t.Fatal("третий параллельный запрос пропущен")
	}
	r1()
	if release, v, _ := g.enter("ip:a", "a", two); v != pass {
		t.Fatal(v)
	} else {
		release()
	}
	r2()
	now = now.Add(guardIdle + 2*time.Minute)
	g.enter("ip:b", "b", two)
	if _, ok := g.clients["ip:a"]; ok {
		t.Fatal("молчащий клиент не забыт")
	}
}

func TestGuestKeyGroupsIPv6BySubscriberSubnet(t *testing.T) {
	a := guestKey(netip.MustParseAddr("2001:db8:1:2::1"))
	b := guestKey(netip.MustParseAddr("2001:db8:1:2:ffff::9"))
	c := guestKey(netip.MustParseAddr("2001:db8:1:3::1"))
	if a != b || a == c {
		t.Fatal(a, b, c)
	}
	if guestKey(netip.MustParseAddr("::ffff:192.0.2.1")) != guestKey(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("IPv4 в IPv6-записи — тот же клиент")
	}
}

func TestGuestWindowAroundTheCurrentWeek(t *testing.T) {
	// Понедельник 26 октября 2026: открыто с 28 сентября по 27 декабря.
	clock := schedule.FixedClock(time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC))
	for raw, want := range map[string]bool{
		"monday=2026-09-28": true,
		"monday=2026-09-21": false,
		"monday=2026-09-27": false, // неделя задаётся любым днём: воскресенье 27-го — неделя 21-го
		"monday=2026-10-01": true,
		"date=2026-09-27":   false,
		"date=2026-12-27":   true,
		"date=2026-12-28":   false,
		"monday=2026-12-21": true,
		"monday=2026-12-28": false,
		"week=2025-01-06":   false,
		"group=5":           true,
	} {
		q, _ := url.ParseQuery(raw)
		if got := guestAllows(q, clock); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}

// publicGate — шлюз открытого сайта и счётчик того, что дошло до приложения.
func publicGate(t *testing.T, f *authFake) (http.Handler, *[]*http.Request) {
	t.Helper()
	previous := profile.Current()
	p := previous
	p.Access = "public"
	profile.Set(p)
	t.Cleanup(func() { profile.Set(previous) })
	var seen []*http.Request
	gate := newGate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		w.Write([]byte("ok"))
	}), f, "https://beta.test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return gate, &seen
}

func from(ip, path string) *http.Request {
	r := httptest.NewRequest("GET", "https://beta.test"+path, nil)
	r.Header.Set("X-Forwarded-For", ip)
	return r
}

func TestPublicSiteServesAppFilesWithoutLimits(t *testing.T) {
	gate := New("/does-not-exist", false, slog.New(slog.NewTextHandler(io.Discard, nil)), "https://beta.test")
	previous := profile.Current()
	p := previous
	p.Access = "public"
	profile.Set(p)
	defer profile.Set(previous)
	// Ссылку кинули в чат потока: сотня первых загрузок с одного адреса.
	for i := 0; i < 500; i++ {
		w := httptest.NewRecorder()
		gate.ServeHTTP(w, from("192.0.2.1", "/app.js"))
		if w.Code != 200 {
			t.Fatalf("запрос %d: %d", i, w.Code)
		}
	}
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.1", "/sw.js"))
	if !strings.Contains(w.Body.String(), "mp-shell-") {
		t.Fatal("открытый сайт отдал работника закрытой беты")
	}
	if w.Header().Get("X-Robots-Tag") != "" {
		t.Fatal("открытый сайт закрыт от поиска")
	}
}

func TestGuestSeesAWindowAndAccountSeesEverything(t *testing.T) {
	f := &authFake{response: store.WebAuthResponse{Platform: "tg", ExtID: "1"}}
	gate, seen := publicGate(t, f)
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.1", "/api/schedule/week?group=5&monday=2020-01-06"))
	var body map[string]string
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 403 || body["code"] != "login_required" || len(*seen) != 0 {
		t.Fatal(w.Code, body, len(*seen))
	}
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.1", "/api/schedule/week?group=5"))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	// Страница с далёкой неделей отдаётся, но собирается без ядра.
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.1", "/?group=5&week=2020-01-06"))
	if w.Code != 200 || upstreamAllowed((*seen)[len(*seen)-1].Context()) {
		t.Fatal("страница вне окна пошла к ядру")
	}
	token := store.WebSecret()
	for i := 0; i < 5; i++ {
		r := from("192.0.2.1", "/api/schedule/week?group=5&monday=2020-01-06")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w = httptest.NewRecorder()
		gate.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if len(f.calls) != 1 {
		t.Fatalf("сессия проверена %d раз, а не один", len(f.calls))
	}
}

func TestFloodIsBannedWithoutTouchingNeighboursOrAccounts(t *testing.T) {
	f := &authFake{response: store.WebAuthResponse{Platform: "tg", ExtID: "1"}}
	gate, _ := publicGate(t, f)
	var last *httptest.ResponseRecorder
	// Флуд длиннее общего потолка: отказанные запросы его не тратят.
	for i := 0; i < 3000; i++ {
		last = httptest.NewRecorder()
		gate.ServeHTTP(last, from("192.0.2.66", "/api/groups/search?q=a"))
	}
	var body map[string]string
	json.Unmarshal(last.Body.Bytes(), &body)
	if last.Code != 429 || body["code"] != "banned" || last.Header().Get("Retry-After") == "" {
		t.Fatal(last.Code, body)
	}
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.7", "/api/groups/search?q=a"))
	if w.Code != 200 {
		t.Fatal("бан задел другой адрес", w.Code)
	}
	// Сосед по заблокированной сети входит через бота и продолжает.
	r := from("192.0.2.66", "/api/groups/search?q=a")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: store.WebSecret()})
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("аккаунт под чужим баном адреса", w.Code)
	}
	// Страница под баном отдаётся оболочкой, а не ошибкой в JSON.
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.66", "/"))
	if w.Code != 200 || w.Body.String() != "ok" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestGuestAuthChecksAndForeignNotesStayLocal(t *testing.T) {
	f := &authFake{notesOut: store.NotesResponse{Error: "not_allowed"}}
	gate, _ := publicGate(t, f)
	r := from("192.0.2.1", "/auth/me")
	r.Method = "POST"
	r.Body = io.NopCloser(strings.NewReader("{}"))
	r.Header.Set("Origin", "https://beta.test")
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, r)
	if w.Code != 401 || len(f.calls) != 0 {
		t.Fatal("гость без cookie дошёл до ядра", w.Code, len(f.calls))
	}
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, notesRequest("POST", "/notes/list", "https://beta.test", `{"from":"2026-09-07","to":"2026-09-13"}`, store.WebSecret()))
	var body map[string]string
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 403 || body["code"] != "notes_local" {
		t.Fatal(w.Code, body)
	}
}

func TestCrowdBehindOneAddressIsNotBannedForParallelism(t *testing.T) {
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	g := quietGuard(&now)
	busy := tier{rate: 1000, burst: 1000, inflight: 1}
	hold, _, _ := g.enter("ip:nat", "nat", busy)
	for i := 0; i < strikeLimit*3; i++ {
		if _, v, _ := g.enter("ip:nat", "nat", busy); v != limited {
			t.Fatalf("запрос %d: %v", i, v)
		}
	}
	hold()
}
