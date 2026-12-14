package api

import (
	"errors"
	"net/http"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

const PathNextLesson = "/schedule/next-lesson"
const NextLessonDays = 14

type NextLessonResponse struct {
	Context
	From   string         `json:"from"`
	To     string         `json:"to"`
	Day    schedule.Day   `json:"day"`
	Lesson *schedule.Item `json:"lesson,omitempty"`
	Prev   string         `json:"prev,omitempty"`
	Next   string         `json:"next,omitempty"`
	Freshness
}

func (s *Server) handleNextLesson(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := scopeOf(r)
	cx, err := s.scopeContext(ctx, sc)
	if errors.Is(err, store.ErrNotFound) {
		// Как у дня и недели: бот отличает пропавшее расписание от сбоя.
		s.fail(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	now := s.clock.Now()
	if r.URL.Query().Get("from") == "tomorrow" {
		now = s.clock.Tomorrow()
	}
	from, to := schedule.FormatDate(now), schedule.FormatDate(now.AddDate(0, 0, NextLessonDays-1))
	lessons, grid, err := s.scopeLoad(ctx, sc, from, to)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	out := NextLessonResponse{Context: cx, From: from, To: to}
	out.Day, out.Lesson = schedule.NextLesson(lessons, grid, sc.Subgroup, now, NextLessonDays)
	checkedTo := to
	if out.Lesson != nil {
		checkedTo = out.Day.Date
		out.Prev = schedule.ShiftWorkday(out.Day.Date, -1, grid)
		out.Next = schedule.ShiftWorkday(out.Day.Date, 1, grid)
	}
	out.Freshness = s.scopeFreshness(ctx, sc, from, checkedTo)
	writeJSON(w, http.StatusOK, out)
}
