package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

const PathChangeSummary = "/changes/summary"

type ChangeSummaryRequest struct {
	GroupID    int64 `json:"group_id"`
	SubgroupID int64 `json:"subgroup_id"`
	// TeacherID вытесняет группу: «после» тогда — пары преподавателя по всем
	// группам, как и «до» из store.TeacherChangePayload.
	TeacherID int64              `json:"teacher_id,omitempty"`
	Before    []store.ChangedDay `json:"before"`
}

type ChangeSummaryResponse struct {
	Context
	Days []ChangeDayResponse `json:"days"`
}

func (s *Server) handleChangeSummary(w http.ResponseWriter, r *http.Request) {
	var req ChangeSummaryRequest
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(req.Before) > 31 {
		s.fail(w, 400, errors.New("слишком много дней"))
		return
	}
	ctx := r.Context()
	sc := Scope{Group: req.GroupID, Subgroup: req.SubgroupID, Teacher: req.TeacherID}
	if sc.Teacher > 0 {
		sc.Group, sc.Subgroup = 0, 0
	}
	cx, err := s.scopeContext(ctx, sc)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	grid, err := s.db.Grid(ctx)
	if err != nil {
		s.fail(w, 500, err)
		return
	}
	out := ChangeSummaryResponse{Context: cx}
	sort.Slice(req.Before, func(i, j int) bool { return req.Before[i].Date < req.Before[j].Date })
	for _, d := range req.Before {
		if _, err := schedule.ParseDate(d.Date); err != nil {
			s.fail(w, 400, err)
			return
		}
		if d.Date < cx.Today {
			continue
		}
		var after []schedule.Lesson
		var freshness Freshness
		if sc.Teacher > 0 {
			after, err = s.db.TeacherLessons(ctx, sc.Teacher, d.Date, d.Date)
			freshness = s.scopeFreshness(ctx, sc, d.Date, d.Date)
			// Бот откладывает новость с неполными данными. У преподавателя
			// неполнота считается по всему каталогу, и одна не скачанная ни
			// разу группа держала бы его новости до тех пор, пока они не
			// протухнут. Сама правка пришла из только что записанного месяца,
			// а «до» и «после» сравниваются по известным парам.
			freshness.Missing = false
		} else {
			after, err = s.db.Lessons(ctx, req.GroupID, d.Date, d.Date)
			freshness = s.freshness(ctx, req.GroupID, d.Date, d.Date)
		}
		if err != nil {
			s.fail(w, 500, err)
			return
		}
		out.Days = append(out.Days, ChangeDayResponse{Context: cx, Date: d.Date, Known: true,
			Before:    schedule.BuildDay(d.Date, d.Before, grid, sc.Subgroup),
			After:     schedule.BuildDay(d.Date, after, grid, sc.Subgroup),
			Freshness: freshness,
		})
	}
	writeJSON(w, 200, out)
}
