package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/api"
	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/store"
	"github.com/UwUOcha/dairy-303-public/internal/syncer"
)

type failingSource struct {
	importdata.Source
	calls atomic.Int32
}

func (s *failingSource) Month(context.Context, int64, int, int) (importdata.MonthSchedule, error) {
	s.calls.Add(1)
	return importdata.MonthSchedule{}, importdata.ErrUnavailable
}

// Уже при первой ошибке после обновления ядра видим долгий простой. Ни
// домашний день, ни выбранная неделя, ни подгруппы не ждут чужой сервер.
func TestSiteServesSavedWeekDuringOutage(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{Groups: []importdata.Group{{ID: 39, Name: "ГР-22", Active: true}}}); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Add(-30 * time.Hour).Truncate(time.Second)
	if _, err := db.SaveMonth(ctx, importdata.MonthSchedule{
		GroupID: 39, Year: 2026, Month: 9, FetchedAt: stamp.Format(time.RFC3339),
		Lessons: []importdata.Lesson{{ID: 1, GroupID: 39, Date: "2026-09-11", Discipline: "Проверочная пара"}},
	}); err != nil {
		t.Fatal(err)
	}
	src := &failingSource{}
	s := syncer.New(src, db, syncer.Options{}, slog.Default())
	if err := s.SyncMonth(ctx, 39, 2026, 9); err == nil {
		t.Fatal("ожидалась недоступность источника")
	}
	socket := filepath.Join(t.TempDir(), "api.sock")
	ln, err := api.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api.NewServer(db, s, time.UTC, time.Hour, slog.Default()).Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	site := newPublic(socket, false, slog.Default(), "")
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		site.ServeHTTP(w, httptest.NewRequest("GET", "/api/"+path, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", path, w.Code, w.Header())
		}
		return w.Body.String()
	}
	var status map[string]int64
	if err := json.Unmarshal([]byte(get("source/status")), &status); err != nil || len(status) != 2 || status["down_since"] != stamp.Unix() || status["now"] <= stamp.Unix() {
		t.Fatalf("статус источника: %v, %v", status, err)
	}
	week := get("schedule/week?group=39&monday=2026-09-07")
	if !strings.Contains(week, "Проверочная пара") || !strings.Contains(week, `"stale":true`) {
		t.Fatalf("нет сохранённого расписания: %s", week)
	}
	get("groups/subgroups?group=39")
	if src.calls.Load() != 1 {
		t.Fatalf("запросов к источнику: %d, ожидался только первый", src.calls.Load())
	}
}
