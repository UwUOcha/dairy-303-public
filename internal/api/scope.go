package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// Scope — чьё расписание спрашивают: группы (с подгруппой) или преподавателя.
//
// Экраны дня, недели, «что сейчас» и ближайшей пары у них одни и те же, а
// различается только то, откуда берутся занятия. Поэтому преподаватель — не
// отдельный набор ручек, а ещё один параметр тех же самых: teacher вытесняет
// group, и бот рисует ответ теми же форматтерами.
type Scope struct {
	Group    int64
	Subgroup int64
	Teacher  int64
}

// query кладёт область в параметры запроса.
func (sc Scope) query() url.Values {
	if sc.Teacher > 0 {
		return url.Values{"teacher": {strconv.FormatInt(sc.Teacher, 10)}}
	}
	return idParams(map[string]int64{"group": sc.Group, "subgroup": sc.Subgroup})
}

// scopeOf читает область из запроса.
func scopeOf(r *http.Request) Scope {
	if t := intParam(r, "teacher"); t > 0 {
		return Scope{Teacher: t}
	}
	return Scope{Group: intParam(r, "group"), Subgroup: intParam(r, "subgroup")}
}

// scopeContext собирает шапку ответа. Неизвестный преподаватель, как и
// неизвестная группа, — store.ErrNotFound.
func (s *Server) scopeContext(ctx context.Context, sc Scope) (Context, error) {
	if sc.Teacher == 0 {
		return s.resolveContext(ctx, sc.Group, sc.Subgroup)
	}
	t, err := s.db.Teacher(ctx, sc.Teacher)
	if errors.Is(err, sql.ErrNoRows) {
		return Context{}, store.ErrNotFound
	}
	if err != nil {
		return Context{}, err
	}
	return Context{Teacher: &t, Today: s.today()}, nil
}

// scopeGrid — сетка звонков. У преподавателя пары из разных групп, поэтому
// и учебные дни берутся общие, а не одной группы.
func (s *Server) scopeGrid(ctx context.Context, sc Scope) (schedule.Grid, error) {
	if sc.Teacher == 0 {
		return s.db.GridForGroup(ctx, sc.Group)
	}
	return s.db.Grid(ctx)
}

// scopeLoad отдаёт занятия и сетку звонков.
//
// Расписание преподавателя собирается из уже загруженных пар групп, и
// догоняющего похода к вузу у него нет: чтобы его сделать, пришлось бы
// перекачать все группы вуза ради одного нажатия. Свежесть его групп держат
// ночной обход и горячий контур (см. store.HotGroupIDs).
func (s *Server) scopeLoad(ctx context.Context, sc Scope, from, to string) ([]schedule.Lesson, schedule.Grid, error) {
	if sc.Teacher == 0 {
		return s.load(ctx, sc.Group, from, to)
	}
	lessons, err := s.db.TeacherLessons(ctx, sc.Teacher, from, to)
	if err != nil {
		return nil, schedule.Grid{}, err
	}
	grid, err := s.db.Grid(ctx)
	return lessons, grid, err
}

// scopeFreshness оценивает свежесть данных за диапазон дат.
//
// Если весь диапазон покрыт лентами преподавателя (см. store.SaveTeacherFeed),
// судить надо по ним: это его расписание целиком, и полно оно по построению.
// Иначе неполнота считается по каталогу целиком: месяц, который ни разу не
// скачан хоть у одной группы, может прятать его пару, и «занятий нет» тогда
// было бы неправдой. А возраст данных — по его группам (см.
// store.TeacherFreshness).
func (s *Server) scopeFreshness(ctx context.Context, sc Scope, from, to string) Freshness {
	if sc.Teacher == 0 {
		return s.freshness(ctx, sc.Group, from, to)
	}
	if covered, oldest, err := s.db.TeacherFeedFreshness(ctx, sc.Teacher, from, to); err == nil && covered {
		return Freshness{FetchedAt: oldest, Stale: time.Since(oldest) > s.staleAfter}
	}
	months, err := monthsBetween(from, to)
	if err != nil || len(months) == 0 {
		return Freshness{Missing: true}
	}
	loaded, expected, oldest, err := s.db.CatalogCoverage(ctx, months)
	if err != nil {
		return Freshness{Missing: true}
	}
	first, _ := store.MonthBounds(months[0][0], months[0][1])
	_, last := store.MonthBounds(months[len(months)-1][0], months[len(months)-1][1])
	groups, taught, err := s.db.TeacherFreshness(ctx, sc.Teacher, first, last)
	if err != nil {
		return Freshness{Missing: true}
	}
	if groups > 0 {
		oldest = taught
	}
	return Freshness{
		FetchedAt: oldest,
		Missing:   expected == 0 || loaded < expected,
		Stale:     !oldest.IsZero() && time.Since(oldest) > s.staleAfter,
	}
}
