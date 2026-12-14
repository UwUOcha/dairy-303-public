package web

import (
	"context"
	"encoding/json"
	"github.com/UwUOcha/dairy-303-public/internal/api"
	"github.com/UwUOcha/dairy-303-public/internal/config"
	"github.com/UwUOcha/dairy-303-public/internal/profile"
	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
	"golang.org/x/time/rate"
	"hash/fnv"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

const sessionCookie = "__Host-mp_session"
const browserCookie = "__Host-mp_login"

func New(socket string, demo bool, log *slog.Logger, publicURL string) http.Handler {
	next := newPublic(socket, demo, log, publicURL)
	if demo {
		return next
	}
	if publicURL == "" {
		publicURL = profile.Current().PublicURL
	}
	return newGate(next, api.NewClient(socket), strings.TrimRight(publicURL, "/"), siteProxies(log), log)
}

// siteProxies — чьему X-Forwarded-For верить при подсчёте лимитов. Та же
// переменная, что у админки; пустая оставляет прежнее правило (см. clientAddr).
func siteProxies(log *slog.Logger) *trustedProxies {
	prefixes, hosts, err := config.ParseProxies(os.Getenv("WEB_TRUSTED_PROXIES"))
	if err != nil {
		log.Error("сайт: WEB_TRUSTED_PROXIES не разобран, адрес посетителя берётся из X-Forwarded-For", "ошибка", err)
		return nil
	}
	if len(prefixes) == 0 && len(hosts) == 0 {
		return nil
	}
	proxies := newTrustedProxies(prefixes, hosts, log)
	proxies.refresh(true)
	go proxies.run(context.Background())
	return proxies
}

type authClient interface {
	WebAuth(context.Context, store.WebAuthRequest) (store.WebAuthResponse, error)
}

func betaGate(next http.Handler, client siteClient, publicURL string) http.Handler {
	return newGate(next, client, publicURL, nil, slog.Default())
}

// costly — запросы, которые доходят до ядра. Остальное на открытом сайте —
// файлы приложения, встроенные в бинарь: они стоят копейки, и лимиты на них
// только ломали бы первую загрузку, когда ссылку открывают всем потоком.
func costly(path string) bool {
	return isPage(path) || strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/auth/") || strings.HasPrefix(path, "/notes/") || path == "/visit"
}

func isPage(path string) bool { return path == "/" || path == "/index.html" }

func newGate(next http.Handler, client siteClient, publicURL string, proxies *trustedProxies, log *slog.Logger) http.Handler {
	// Общий потолок — последняя страховка ядра от распределённого потока.
	// Отдельного человека или скрипт останавливают лимиты клиента ниже.
	global := rate.NewLimiter(200, 400)
	starts := rate.NewLimiter(2, 10)
	botRequests := rate.NewLimiter(2, 20)
	var buckets [1024]*rate.Limiter
	for i := range buckets {
		buckets[i] = rate.NewLimiter(2, 20)
	}
	bucket := func(addr netip.Addr) *rate.Limiter {
		h := fnv.New32a()
		h.Write([]byte(guestKey(addr)))
		return buckets[h.Sum32()%1024]
	}
	slots := make(chan struct{}, 16)
	// admit берёт место в общем потолке ядра или отвечает отказом.
	admit := func(w http.ResponseWriter) (func(), bool) {
		if !global.Allow() {
			w.Header().Set("Retry-After", "2")
			writeError(w, 429, "Слишком много запросов. Попробуйте чуть позже.")
			return nil, false
		}
		select {
		case slots <- struct{}{}:
			return func() { <-slots }, true
		default:
			w.Header().Set("Retry-After", "2")
			writeError(w, 429, "Слишком много запросов")
			return nil, false
		}
	}
	clients := newGuard(log)
	sessions := newSessionCache()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		public := profile.Current().Access == "public"
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !public {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if serveSource(w, r) {
			return
		}
		if r.URL.Path == "/health" {
			w.Write([]byte("ok\n"))
			return
		}
		if r.URL.Path == "/login" || r.URL.Path == "/account" {
			if r.Method != "GET" && r.Method != "HEAD" {
				writeError(w, 405, "Метод не поддерживается")
				return
			}
			body, _ := assets.ReadFile("assets/login.html")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Method != "HEAD" {
				w.Write(profileHTML(body, false))
			}
			return
		}
		if public && !costly(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Public files contain no schedule or user data. The beta worker removes
		// earlier public/offline shells, including SSR schedule snapshots.
		switch r.URL.Path {
		case "/auth.js", "/auth.css", "/theme.js", "/stars.svg", "/config.mjs", "/profile.css", "/icon.svg", "/app-icon-192.png", "/app-icon-512.png":
			next.ServeHTTP(w, r)
			return
		case "/sw.js":
			body, _ := assets.ReadFile("assets/beta-sw.js")
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Service-Worker-Allowed", "/")
			w.Write(body)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if strings.HasPrefix(r.URL.Path, "/api/bot/") {
			release, ok := admit(w)
			if !ok {
				return
			}
			defer release()
			if !botRequests.Allow() {
				w.Header().Set("Retry-After", "2")
				writeError(w, 429, "Слишком много запросов")
				return
			}
			// raspd checks the dedicated Bearer key; browser cookies grant no access.
			next.ServeHTTP(&privateWriter{w}, r)
			return
		}
		token := ""
		if c, err := r.Cookie(sessionCookie); err == nil {
			token = c.Value
		}
		addr := clientAddr(r, proxies)
		if strings.HasPrefix(r.URL.Path, "/auth/") {
			release, ok := admit(w)
			if !ok {
				return
			}
			defer release()
			serveAuth(ctx, w, r, client, sessions, token, publicURL, bucket(addr), starts)
			return
		}
		// Заметки сами объясняют отказ: без сессии — 401, а не переход на вход.
		notes := strings.HasPrefix(r.URL.Path, "/notes/")
		if !public && len(token) != 43 && !notes {
			denyBeta(w, r)
			return
		}
		// Сессию знаем по памяти или проверяем у ядра. Незнакомые токены
		// проверяются за счёт адреса: поток выдуманных cookie не должен стать
		// потоком пишущих транзакций.
		account := ""
		if len(token) == 43 {
			if known, ok := sessions.lookup(token); ok && (public || notes) {
				account = known
			} else if ok || bucket(addr).Allow() {
				out, err := client.WebAuth(ctx, store.WebAuthRequest{Op: "session", Token: token})
				switch {
				case err != nil && !public:
					writeError(w, 503, "Сайт временно недоступен. Попробуйте ещё раз.")
					return
				case err == nil && out.Error == "":
					account = out.Platform + ":" + out.ExtID
					sessions.remember(token, account)
				case err == nil:
					sessions.remember(token, "")
				}
			} else if !public {
				w.Header().Set("Retry-After", "10")
				writeError(w, 429, "Подождите немного и повторите.")
				return
			}
		}
		if !public && account == "" && !notes {
			denyBeta(w, r)
			return
		}
		key, label, limits := guestKey(addr), addr.String(), guestTier
		if account != "" {
			key, label, limits = "acct:"+account, account, accountTier
		}
		release, verdict, until := clients.enter(key, label, limits)
		if verdict != pass {
			if isPage(r.URL.Path) {
				// Оболочка приложения не трогает ядро, а объяснение отказа
				// человек увидит в ответе на первый же запрос расписания.
				next.ServeHTTP(w, withoutUpstream(r))
				return
			}
			refuse(w, verdict, until, account == "")
			return
		}
		defer release()
		// Общий потолок тратят только пропущенные запросы: заблокированный
		// клиент не должен вычерпывать его за всех остальных.
		capacity, ok := admit(w)
		if !ok {
			return
		}
		defer capacity()
		if notes {
			serveNotes(ctx, w, r, client, token, publicURL)
			return
		}
		if r.URL.Path == "/visit" {
			serveVisit(ctx, w, r, client, token, publicURL)
			return
		}
		if public {
			if account == "" && !guestAllows(r.URL.Query(), schedule.NewClock(profile.Current().Location())) {
				if isPage(r.URL.Path) {
					next.ServeHTTP(w, withoutUpstream(r))
					return
				}
				writeRefusal(w, 403, guestWindowMessage, "login_required")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// Authenticated HTML must never return a cached SSR page after revocation.
		r.Header.Del("If-None-Match")
		r.Header.Del("If-Modified-Since")
		next.ServeHTTP(&privateWriter{w}, r)
	})
}

// denyBeta отвечает закрытой установке на запрос без живой сессии.
func denyBeta(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, 401, "Войдите через бота, чтобы продолжить.")
	} else {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

// refuse объясняет отказ лимита клиента. Гостю предлагаем войти: у аккаунта
// свой лимит, и соседи по сети его не делят.
func refuse(w http.ResponseWriter, v verdict, until time.Time, guest bool) {
	if v == banned {
		loc := profile.Current().Location()
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(until).Seconds())+1))
		message := "С этого аккаунта пришло слишком много запросов: доступ закрыт до " + until.In(loc).Format("15:04") + "."
		if guest {
			message = "С вашего адреса пришло слишком много запросов: доступ закрыт до " + until.In(loc).Format("15:04") + ". Если вы тут ни при чём, войдите через бота — у аккаунта свой лимит."
		}
		writeRefusal(w, 429, message, "banned")
		return
	}
	w.Header().Set("Retry-After", "2")
	message := "Слишком много запросов. Подождите пару секунд."
	if guest {
		message = "Слишком много запросов с вашей сети. Подождите пару секунд — или войдите через бота: у аккаунта свой лимит, не общий с соседями."
	}
	writeRefusal(w, 429, message, "rate_limited")
}

// writeRefusal — ошибка с машинным кодом: по нему приложение решает, звать ли
// человека войти.
func writeRefusal(w http.ResponseWriter, status int, message, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message, "code": code})
}

// serveAuth обслуживает вход: /auth/start, /auth/finish и сессионные ручки.
func serveAuth(ctx context.Context, w http.ResponseWriter, r *http.Request, client siteClient, sessions *sessionCache, token, publicURL string, bucket, starts *rate.Limiter) {
	if r.Method != "POST" {
		writeError(w, 405, "Используйте POST")
		return
	}
	if r.Header.Get("Origin") != publicURL || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeError(w, 403, "Недопустимый источник запроса")
		return
	}
	if !bucket.Allow() {
		w.Header().Set("Retry-After", "10")
		writeError(w, 429, "Подождите немного и повторите.")
		return
	}
	var body struct {
		Platform  string `json:"platform"`
		Challenge string `json:"challenge"`
		Code      string `json:"code"`
		ID        string `json:"id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil {
		writeError(w, 400, "Некорректный запрос")
		return
	}
	in := store.WebAuthRequest{Token: token}
	switch r.URL.Path {
	case "/auth/start":
		if !starts.Allow() {
			writeError(w, 429, "Подождите несколько секунд.")
			return
		}
		if body.Platform != "tg" && body.Platform != "vk" {
			writeError(w, 400, "Выберите мессенджер")
			return
		}
		in.Op = "start"
		in.Platform = body.Platform
		in.Browser = store.WebSecret()
		if c, err := r.Cookie(browserCookie); err == nil && len(c.Value) == 43 {
			in.Browser = c.Value
		}
	case "/auth/finish":
		in.Op = "finish"
		in.Challenge = body.Challenge
		in.Code = body.Code
		in.Label = deviceLabel(r.UserAgent())
		if c, err := r.Cookie(browserCookie); err == nil {
			in.Browser = c.Value
		}
	case "/auth/me":
		in.Op = "session"
	case "/auth/devices":
		in.Op = "devices"
	case "/auth/revoke":
		in.Op = "revoke"
		in.ID = body.ID
	case "/auth/logout":
		in.Op = "logout"
	default:
		writeError(w, 404, "Не найдено")
		return
	}
	// Открытый сайт спрашивает /auth/me у каждого гостя; без cookie ответ
	// известен и без пишущей транзакции ядра.
	if in.Op != "start" && in.Op != "finish" && len(token) != 43 {
		writeError(w, 401, authError("unauthorized"))
		return
	}
	out, err := client.WebAuth(ctx, in)
	if err != nil {
		writeError(w, 503, "Вход временно недоступен. Попробуйте ещё раз.")
		return
	}
	if out.Error != "" {
		status := 400
		if out.Error == "unauthorized" {
			status = 401
			sessions.forget(token)
		}
		writeError(w, status, authError(out.Error))
		return
	}
	if in.Op == "start" {
		setAuthCookie(w, browserCookie, in.Browser, 300)
	}
	if in.Op == "finish" {
		setAuthCookie(w, sessionCookie, out.Token, store.WebSessionDays*86400)
		setAuthCookie(w, browserCookie, "", -1)
		out.Token = ""
	}
	if in.Op == "logout" {
		sessions.forget(token)
		setAuthCookie(w, sessionCookie, "", -1)
		w.Header().Set("Clear-Site-Data", "\"cache\", \"storage\"")
	}
	w.Header().Set("Content-Type", "application/json")
	out.ExtID = ""
	json.NewEncoder(w).Encode(out)
}

type privateWriter struct{ http.ResponseWriter }

func (w *privateWriter) WriteHeader(code int) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.ResponseWriter.WriteHeader(code)
}
func (w *privateWriter) Write(b []byte) (int, error) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	return w.ResponseWriter.Write(b)
}
func setAuthCookie(w http.ResponseWriter, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: age})
}
func deviceLabel(ua string) string {
	os := "Компьютер"
	switch {
	case strings.Contains(ua, "Android"):
		os = "Android"
	case strings.Contains(ua, "iPhone"):
		os = "iPhone"
	case strings.Contains(ua, "iPad"):
		os = "iPad"
	case strings.Contains(ua, "Windows"):
		os = "Windows"
	case strings.Contains(ua, "Macintosh"):
		os = "Mac"
	case strings.Contains(ua, "Linux"):
		os = "Linux"
	}
	browser := "Браузер"
	switch {
	case strings.Contains(ua, "Edg"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari"):
		browser = "Safari"
	}
	return browser + " · " + os
}
func authError(code string) string {
	switch code {
	case "not_allowed":
		return "Аккаунту пока не разрешён вход в эту установку."
	case "blocked":
		return "Вход на сайт для этого аккаунта закрыт."
	case "expired":
		return "Время входа истекло. Начните заново."
	case "pending":
		return "Сначала получите код в личном диалоге с ботом."
	case "code":
		return "Код не подошёл. Проверьте 8 цифр из сообщения бота."
	case "device_limit":
		return "Уже подключены 4 устройства. Завершите ненужный сеанс в настройках сайта или отправьте боту /web_logout для выхода везде."
	case "unauthorized":
		return "Войдите через бота, чтобы продолжить."
	default:
		return "Не удалось войти. Попробуйте начать заново."
	}
}
