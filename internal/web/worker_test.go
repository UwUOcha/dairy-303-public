package web

import (
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
)

// Версию оболочки никто не поднимает руками: webd подставляет её сам, и
// браузер видит новый sw.js при любой правке файлов оболочки.
func TestServiceWorkerCarriesShellVersion(t *testing.T) {
	h := newPublic("", true, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/sw.js", nil))
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "javascript") || w.Header().Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("sw.js: %d %v", w.Code, w.Header())
	}
	if strings.Contains(body, workerVersion) || !regexp.MustCompile(`const CACHE = "mp-shell-[0-9a-f]{12}";`).MatchString(body) {
		t.Fatalf("версия не подставлена: %.200s", body)
	}

	again := httptest.NewRequest("GET", "/sw.js", nil)
	again.Header.Set("If-None-Match", w.Header().Get("ETag"))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, again)
	if w.Code != 304 {
		t.Fatalf("повторный запрос без изменений: %d", w.Code)
	}
}

func TestShellVersionFollowsFilesAndProfile(t *testing.T) {
	files := fstest.MapFS{"sw.js": {Data: []byte("const CACHE = " + workerVersion + ";")}, "app.js": {Data: []byte("a")}}
	base := shellVersion(files, false)
	if shellVersion(files, false) != base {
		t.Fatal("версия должна зависеть только от содержимого")
	}
	files["app.js"] = &fstest.MapFile{Data: []byte("b")}
	if shellVersion(files, false) == base {
		t.Fatal("правка файла оболочки не сменила версию")
	}
	files["app.js"] = &fstest.MapFile{Data: []byte("a")}

	previous := profile.Current()
	t.Cleanup(func() { profile.Set(previous) })
	p := previous
	p.Accent = "#123456"
	profile.Set(p)
	if shellVersion(files, false) == base {
		t.Fatal("смена профиля не сменила версию: страница и цвета собираются из него")
	}
}

// Работник кэширует оболочку по явному списку FILES. Файл, которого сайт не
// отдаёт, сорвал бы установку новой версии целиком.
func TestServiceWorkerFilesAreServed(t *testing.T) {
	files, _ := fs.Sub(assets, "assets")
	source, err := fs.ReadFile(files, "sw.js")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)const FILES = \[(.*?)\];`).FindSubmatch(source)
	if list == nil {
		t.Fatal("в sw.js не найден список FILES")
	}
	paths := regexp.MustCompile(`"(/[^"]*)"`).FindAllSubmatch(list[1], -1)
	if len(paths) < 10 {
		t.Fatalf("подозрительно короткий список FILES: %d", len(paths))
	}
	h := newPublic("", true, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	for _, m := range paths {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", string(m[1]), nil))
		if w.Code != 200 {
			t.Errorf("%s из FILES отдаётся с кодом %d", m[1], w.Code)
		}
	}
}
