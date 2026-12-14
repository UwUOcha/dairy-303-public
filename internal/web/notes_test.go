package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

func notesRequest(method, path, origin, body string, token string) *http.Request {
	r := httptest.NewRequest(method, "https://beta.test"+path, strings.NewReader(body))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if token != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	return r
}

func TestNotesNeedSessionOriginAndPostEvenOnPublicSite(t *testing.T) {
	previous := profile.Current()
	defer profile.Set(previous)
	for _, access := range []string{"allowlist", "public"} {
		p := previous
		p.Access = access
		profile.Set(p)
		f := &authFake{}
		hits := 0
		gate := betaGate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }), f, "https://beta.test")
		token := store.WebSecret()
		for _, tc := range []struct {
			r    *http.Request
			code int
		}{
			{notesRequest("GET", "/notes/list", "https://beta.test", "", token), 405},
			{notesRequest("POST", "/notes/list", "https://evil.test", `{}`, token), 403},
			{notesRequest("POST", "/notes/list", "", `{}`, token), 403},
			{notesRequest("POST", "/notes/list", "https://beta.test", `{"from":"2026-09-07","to":"2026-09-13"}`, ""), 401},
			{notesRequest("POST", "/notes/save", "https://beta.test", `{"date":"2026-09-07","lesson_id":1,"platform":"tg","ext_id":"1"}`, token), 400},
			{notesRequest("POST", "/notes/purge", "https://beta.test", `{}`, token), 404},
		} {
			w := httptest.NewRecorder()
			gate.ServeHTTP(w, tc.r)
			if w.Code != tc.code {
				t.Fatalf("%s %s %s: %d, ждали %d", access, tc.r.Method, tc.r.URL.Path, w.Code, tc.code)
			}
		}
		if hits != 0 || len(f.notes) != 0 {
			t.Fatalf("%s: непроверенный запрос дошёл до ядра", access)
		}
	}
}

func TestNotesForwardOnlyTheSessionToken(t *testing.T) {
	f := &authFake{notesOut: store.NotesResponse{Notes: []store.Note{{Date: "2026-09-07", LessonID: 5, Text: "<b>x</b>"}}}}
	gate := betaGate(http.NotFoundHandler(), f, "https://beta.test")
	token := store.WebSecret()
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, notesRequest("POST", "/notes/save", "https://beta.test",
		`{"date":"2026-09-07","lesson_id":5,"minute_from":510,"discipline":"Анатомия","text":"Халат"}`, token))
	if w.Code != 200 || len(f.notes) != 1 {
		t.Fatal(w.Code, f.notes)
	}
	got := f.notes[0]
	if got.Op != "save" || got.Token != token || got.Date != "2026-09-07" || got.LessonID != 5 || got.MinuteFrom != 510 || got.Text != "Халат" {
		t.Fatalf("%+v", got)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatal(cc)
	}
	// Отказы ядра становятся понятными статусами, а не «200 с ошибкой».
	for errCode, status := range map[string]int{"unauthorized": 401, "too_long": 400, "limit": 400, "invalid": 400} {
		f.notesOut = store.NotesResponse{Error: errCode}
		w := httptest.NewRecorder()
		gate.ServeHTTP(w, notesRequest("POST", "/notes/delete", "https://beta.test", `{"date":"2026-09-07","lesson_id":5}`, token))
		if w.Code != status {
			t.Fatal(errCode, w.Code)
		}
	}
}
