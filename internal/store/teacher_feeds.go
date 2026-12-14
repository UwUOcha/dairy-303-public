package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

// Лента преподавателя — его расписание целиком, полученное из источника одним
// запросом на учётную запись в месяц.
//
// Без неё расписание преподавателя собирается из лент групп, и чтобы оно не
// устаревало днём, горячими приходится делать все его группы — у лектора
// потока и физрука это десятки групп. Лента стоит пару запросов за проход
// при любом числе групп, поэтому синк держит её для тех, к кому в боте
// кто-то привязан. Гостевой просмотр преподавателя по-прежнему собирается из
// групп.
//
// Лента хранится отдельно от пар групп и в них не пишет: общая таблица
// занятий — это ленты групп, и подмешанная туда чужая версия пары сбила бы
// студентам и снимки, и новости о правках. Читает ленту TeacherLessons, пока
// она действующая (см. TeacherFeedTTL), — и бот, и сайт видят одно и то же.

const teacherFeedsSchema = `
CREATE TABLE IF NOT EXISTS teacher_feeds (
  teacher_id   INTEGER NOT NULL,
  year         INTEGER NOT NULL,
  month        INTEGER NOT NULL,
  lessons_json TEXT    NOT NULL,
  fetched_at   INTEGER NOT NULL,
  PRIMARY KEY (teacher_id, year, month)
);`

// TeacherFeedTTL — сколько лента считается действующей. Обновляется она
// каждым горячим проходом; если источник перестал её отдавать, через сутки
// расписание снова собирается из групп, которые ночной обход держит свежими.
const TeacherFeedTTL = 24 * time.Hour

// BoundTeacherAccounts — учётные записи источника у преподавателей, к которым
// кто-то привязан, по id карточки. У человека их бывает несколько: источник
// заводит его заново на каждой кафедре, и спрашивать надо каждую.
func (db *DB) BoundTeacherAccounts(ctx context.Context) (map[int64][]int64, error) {
	rows, err := db.r.QueryContext(ctx, `SELECT a.staff_id, a.account_id FROM staff_accounts a
		WHERE a.staff_id IN (SELECT `+resolvedTeacher+` FROM users WHERE group_id = 0 AND teacher_id > 0)
		  AND a.account_id NOT IN (SELECT account_id FROM staff_vacancies)
		ORDER BY a.staff_id, a.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var teacher, account int64
		if err := rows.Scan(&teacher, &account); err != nil {
			return nil, err
		}
		out[teacher] = append(out[teacher], account)
	}
	return out, rows.Err()
}

// SaveTeacherFeed записывает ленту преподавателя за месяц, собранную из всех
// его учётных записей, и возвращает, в скольких днях она разошлась с прежней.
//
// Аудиторию пары лента называет неполно (см. importdata.TeacherMonth), поэтому
// группы берутся из лент групп по id пары, а если пару ещё не видел ни один
// обход групп — из того, что назвал источник.
//
// Новость о правке ставится, только если прежняя лента была: первая лента
// после привязки или для нового месяца — это не правка, а первое знакомство.
// Сравнение идёт по полям источника, без достроенных групп: иначе пара,
// которую ночной обход дополнил второй группой потока, выглядела бы правкой.
func (db *DB) SaveTeacherFeed(ctx context.Context, teacher int64, year, month int, parts []importdata.TeacherMonth) (changed int, err error) {
	// Лента не свежее самой старой из своих учётных записей.
	var fetched time.Time
	for _, p := range parts {
		if p.Year != year || p.Month != month {
			return 0, fmt.Errorf("store: лента учётной записи %d за %d-%02d в месяце %d-%02d", p.AccountID, p.Year, p.Month, year, month)
		}
		if p.FetchedAt == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, p.FetchedAt)
		if err != nil {
			return 0, err
		}
		if fetched.IsZero() || t.Before(fetched) {
			fetched = t
		}
	}
	if fetched.IsZero() {
		fetched = nowFunc()
	}
	today := schedule.FormatDate(nowFunc())
	from, to := MonthBounds(year, month)
	err = db.tx(ctx, func(tx *sql.Tx) error {
		var raw string
		var prevFetched int64
		err := tx.QueryRowContext(ctx, `SELECT lessons_json, fetched_at FROM teacher_feeds WHERE teacher_id = ? AND year = ? AND month = ?`,
			teacher, year, month).Scan(&raw, &prevFetched)
		known := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// Ответ, полученный раньше уже записанного, ничего не знает о правках
		// после него.
		if known && fetched.Unix() < prevFetched {
			return nil
		}
		var prev []schedule.Lesson
		if known {
			if err := json.Unmarshal([]byte(raw), &prev); err != nil {
				return err
			}
		}

		lessons, err := feedLessons(ctx, tx, parts, from, to)
		if err != nil {
			return err
		}
		data, err := json.Marshal(lessons)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO teacher_feeds(teacher_id, year, month, lessons_json, fetched_at) VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(teacher_id, year, month) DO UPDATE SET lessons_json = excluded.lessons_json, fetched_at = excluded.fetched_at`,
			teacher, year, month, string(data), fetched.Unix()); err != nil {
			return err
		}
		// Эталон идёт следом за лентой: если она перестанет приходить, сборка
		// из групп продолжит сравнивать с последним, что человек видел.
		if err := saveTeacherBaseline(ctx, tx, teacher, year, month, lessons); err != nil {
			return err
		}
		if !known {
			return nil
		}
		days := changedTeacherDays(prev, lessons, today, storedRow)
		changed = len(days)
		hold, dedup := teacherHoldKey(teacher, year, month), teacherChangeDedup(teacher, year, month)
		// Новость уходит только после повторной проверки (см. change_hold.go):
		// лента без правок подтверждает прежнюю.
		if changed == 0 {
			return confirmChange(ctx, tx, db.confirm, hold, OutboxTeacherChange, dedup, fetched.Unix(), 0)
		}
		if err := holdChange(ctx, tx, hold, OutboxTeacherChange, dedup, fetched.Unix(), onlyLosses(days, lessons, storedRow), 0); err != nil {
			return err
		}
		return enqueueTeacherChange(ctx, tx, teacher, year, month, days, time.Now().Unix())
	})
	return changed, err
}

// feedLessons переводит учётные записи преподавателя в одну ленту в формате
// TeacherLessons: общая пара двух учётных записей — одна пара.
func feedLessons(ctx context.Context, tx *sql.Tx, parts []importdata.TeacherMonth, from, to string) ([]schedule.Lesson, error) {
	out := []schedule.Lesson{}
	seen := map[int64]bool{}
	var source []importdata.Lesson
	for _, p := range parts {
		if err := saveLessonTimes(ctx, tx, p.LessonTimes); err != nil {
			return nil, err
		}
		times := map[int64]importdata.LessonTime{}
		for _, t := range p.LessonTimes {
			times[t.ID] = t
			if t.Number > 0 {
				if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
					fmt.Sprintf("slot_number:%d", t.ID), fmt.Sprint(t.Number)); err != nil {
					return nil, err
				}
			}
		}
		for _, l := range p.Lessons {
			if l.ID == 0 || seen[l.ID] || l.Date < from || l.Date > to {
				continue
			}
			seen[l.ID] = true
			t := times[l.LessonTimeID]
			item := schedule.Lesson{ID: l.ID, Date: l.Date, TimeID: l.LessonTimeID, MinuteFrom: t.MinuteFrom, MinuteTo: t.MinuteTo, TimeLabel: t.Label,
				Discipline: l.Discipline, ClassType: l.ClassType, Classroom: l.Classroom, Audience: schedule.Audience(l.Audience),
				SubgroupID: l.SubgroupID, AudienceLabel: l.AudienceLabel, Flags: flagsOf(l), Comments: l.Comments, Topic: l.Topic}
			for _, s := range l.Staff {
				item.Staff = append(item.Staff, s.Name)
			}
			out = append(out, item)
			source = append(source, l)
		}
	}
	if err := feedAudience(ctx, tx, out, source); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		if out[i].MinuteFrom != out[j].MinuteFrom {
			return out[i].MinuteFrom < out[j].MinuteFrom
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// feedAudience достраивает группы пар ленты. Сначала — из лент групп по id
// пары: там у потока все его группы. Если пару ещё не видел ни один обход
// групп, остаётся то, что назвал источник: якорная группа, участники сборного
// потока и группа подгруппы.
func feedAudience(ctx context.Context, tx *sql.Tx, lessons []schedule.Lesson, source []importdata.Lesson) error {
	if len(lessons) == 0 {
		return nil
	}
	marks := make([]string, len(lessons))
	args := make([]any, len(lessons))
	for i, l := range lessons {
		marks[i], args[i] = "?", l.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT gl.lesson_id, g.id, g.name FROM group_lessons gl
		JOIN groups g ON g.id = gl.group_id
		WHERE gl.lesson_id IN (`+strings.Join(marks, ",")+`) AND g.is_active = 1 AND g.shadowed = 0
		ORDER BY g.name, g.id`, args...)
	if err != nil {
		return err
	}
	known := map[int64][]schedule.LessonGroup{}
	for rows.Next() {
		var lesson int64
		var g schedule.LessonGroup
		if err := rows.Scan(&lesson, &g.ID, &g.Name); err != nil {
			rows.Close()
			return err
		}
		known[lesson] = append(known[lesson], g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	group := func(id int64) (schedule.LessonGroup, bool) {
		g := schedule.LessonGroup{ID: id}
		err := tx.QueryRowContext(ctx, `SELECT name FROM groups WHERE id = ? AND is_active = 1 AND shadowed = 0`, id).Scan(&g.Name)
		return g, err == nil
	}
	parent := func(subgroup int64) int64 {
		var id int64
		_ = tx.QueryRowContext(ctx, `SELECT group_id FROM subgroups WHERE id = ?`, subgroup).Scan(&id)
		return id
	}
	for i := range lessons {
		if groups, ok := known[lessons[i].ID]; ok {
			lessons[i].Groups = groups
			continue
		}
		l := source[i]
		candidates := append([]int64{l.GroupID}, l.SuperflowGroupIDs...)
		for _, sub := range append([]int64{l.SubgroupID}, l.SuperflowSubgroupIDs...) {
			if sub != 0 {
				candidates = append(candidates, parent(sub))
			}
		}
		seen := map[int64]bool{}
		groups := []schedule.LessonGroup{}
		for _, id := range candidates {
			if id == 0 || seen[id] {
				continue
			}
			seen[id] = true
			if g, ok := group(id); ok {
				groups = append(groups, g)
			}
		}
		sort.Slice(groups, func(a, b int) bool {
			if groups[a].Name != groups[b].Name {
				return groups[a].Name < groups[b].Name
			}
			return groups[a].ID < groups[b].ID
		})
		lessons[i].Groups = groups
	}
	return nil
}

// teacherFeed — действующая лента одного месяца.
type teacherFeed struct {
	lessons []schedule.Lesson
	fetched time.Time
}

// activeTeacherFeeds отдаёт действующие ленты преподавателя за месяцы
// диапазона from..to. Старый id карточки разрешается через псевдоним.
func (db *DB) activeTeacherFeeds(ctx context.Context, id int64, from, to string) (map[[2]int]teacherFeed, error) {
	if len(from) < 7 || len(to) < 7 {
		// Без дат лент не бывает: TeacherLessons соберёт пустое из групп.
		return nil, nil
	}
	rows, err := db.r.QueryContext(ctx, `SELECT year, month, lessons_json, fetched_at FROM teacher_feeds
		WHERE teacher_id = COALESCE((SELECT staff_id FROM staff_aliases WHERE id = ?), ?)
		  AND fetched_at >= ? AND printf('%04d-%02d', year, month) BETWEEN substr(?, 1, 7) AND substr(?, 1, 7)`,
		id, id, nowFunc().Add(-TeacherFeedTTL).Unix(), from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]int]teacherFeed{}
	for rows.Next() {
		var year, month int
		var raw string
		var stamp int64
		if err := rows.Scan(&year, &month, &raw, &stamp); err != nil {
			return nil, err
		}
		var f teacherFeed
		if err := json.Unmarshal([]byte(raw), &f.lessons); err != nil {
			return nil, err
		}
		f.fetched = time.Unix(stamp, 0)
		out[[2]int{year, month}] = f
	}
	return out, rows.Err()
}

// TeacherFeedFreshness сообщает, покрывают ли действующие ленты весь диапазон,
// и когда самая старая из них получена. Неполное покрытие — расписание хотя
// бы части диапазона собрано из групп, и судить о нём надо по ним.
func (db *DB) TeacherFeedFreshness(ctx context.Context, id int64, from, to string) (covered bool, oldest time.Time, err error) {
	feeds, err := db.activeTeacherFeeds(ctx, id, from, to)
	if err != nil || len(feeds) == 0 {
		return false, time.Time{}, err
	}
	months, err := monthsOf(from, to)
	if err != nil {
		return false, time.Time{}, err
	}
	for _, m := range months {
		f, ok := feeds[m]
		if !ok {
			return false, time.Time{}, nil
		}
		if oldest.IsZero() || f.fetched.Before(oldest) {
			oldest = f.fetched
		}
	}
	return true, oldest, nil
}

// monthsOf перечисляет месяцы диапазона дат.
func monthsOf(from, to string) ([][2]int, error) {
	start, err := schedule.ParseDate(from)
	if err != nil {
		return nil, err
	}
	end, err := schedule.ParseDate(to)
	if err != nil {
		return nil, err
	}
	var out [][2]int
	for cur := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC); !cur.After(end); cur = cur.AddDate(0, 1, 0) {
		out = append(out, [2]int{cur.Year(), int(cur.Month())})
	}
	return out, nil
}
