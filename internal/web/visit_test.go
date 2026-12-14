package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// Отметка браузера доходит до ядра вместе с сессией, а не с аккаунтом:
// владельца по токену находит ядро. Чужой сайт отметиться не может, и до
// приложения запрос не доходит.
func TestVisitReachesCoreOnlyFromTheSite(t *testing.T) {
	f := &authFake{}
	gate, seen := publicGate(t, f)
	visitor := strings.Repeat("a", 32)
	post := func(origin, body, cookie string) int {
		r := httptest.NewRequest("POST", "https://beta.test/visit", strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Forwarded-For", "192.0.2.7")
		if cookie != "" {
			r.Header.Set("Cookie", sessionCookie+"="+cookie)
		}
		w := httptest.NewRecorder()
		gate.ServeHTTP(w, r)
		return w.Code
	}
	if code := post("https://beta.test", `{"visitor":"`+visitor+`"}`, ""); code != 204 {
		t.Fatal(code)
	}
	token := strings.Repeat("t", 43)
	if code := post("https://beta.test", `{"visitor":"`+visitor+`"}`, token); code != 204 {
		t.Fatal(code)
	}
	for _, c := range []struct{ origin, body string }{
		{"https://evil.test", `{"visitor":"` + visitor + `"}`},
		{"https://beta.test", `{"visitor":"short"}`},
		{"https://beta.test", `{"visitor":"` + visitor + `","group":1}`},
	} {
		if code := post(c.origin, c.body, ""); code != 403 && code != 400 {
			t.Fatalf("%+v: %d", c, code)
		}
	}
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, from("192.0.2.7", "/visit"))
	if w.Code != 405 {
		t.Fatal(w.Code)
	}
	if len(f.visits) != 2 || f.visits[0].Token != "" || f.visits[1].Token != token || f.visits[1].Visitor != visitor {
		t.Fatalf("%+v", f.visits)
	}
	if len(*seen) != 0 {
		t.Fatal("отметка дошла до приложения")
	}
}
