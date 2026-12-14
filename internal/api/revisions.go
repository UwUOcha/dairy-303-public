package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

func (s *Server) handleScheduleHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	group, subgroup := intParam(r, "group"), intParam(r, "subgroup")
	mon := r.URL.Query().Get("monday")
	d, err := schedule.ParseDate(mon)
	if err != nil || (int(d.Weekday())+6)%7 != 0 || group <= 0 || subgroup < 0 {
		s.fail(w, 400, fmt.Errorf("нужны группа и дата понедельника"))
		return
	}
	if _, err := s.resolveContext(ctx, group, subgroup); err != nil {
		code := 500
		if errors.Is(err, store.ErrNotFound) {
			code = 404
		}
		s.fail(w, code, err)
		return
	}
	if r.URL.Query().Has("id") {
		id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		if err != nil || id <= 0 {
			s.fail(w, 400, fmt.Errorf("некорректный снимок"))
			return
		}
		rev, err := s.db.ScheduleRevision(ctx, group, mon, id)
		if err != nil {
			code := 500
			if errors.Is(err, store.ErrNotFound) {
				code = 404
			}
			s.fail(w, code, err)
			return
		}
		filter := func(ls []schedule.Lesson) []schedule.Lesson {
			out := []schedule.Lesson{}
			for _, l := range ls {
				if subgroup == 0 || l.SubgroupID == 0 || l.SubgroupID == subgroup {
					out = append(out, l)
				}
			}
			return out
		}
		before, after := filter(rev.Before), filter(rev.After)
		// Что поменялось, считает ядро (schedule.Diff), как и для бота: сайт
		// только рассказывает о правках, а не решает, что ими считать.
		changes := schedule.Diff(before, after)
		if changes == nil {
			changes = []schedule.Change{}
		}
		writeJSON(w, 200, map[string]any{"id": rev.ID, "created_at": rev.CreatedAt, "before_at": rev.BeforeAt, "before": before, "after": after, "changes": changes})
		return
	}
	revisions, err := s.db.ScheduleRevisions(ctx, group, mon)
	if err != nil {
		s.fail(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"revisions": revisions, "retention_days": 14})
}
