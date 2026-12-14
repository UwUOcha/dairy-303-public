package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

// Новости о правках для преподавателя.
//
// У группы «до» правки — снимок её ленты. Преподавателю это не подходит: его
// расписание складывается из лент многих групп, а потоковая пара хранится
// один раз и обновляется из каждой. Сравнивай по лентам — и перенос одной
// лекции на три группы пришёл бы тремя новостями: первая честная, а две
// следующие — о том же самом, по снимкам ещё не перекачанных групп.
//
// Поэтому «до» у преподавателя своё: эталон — его расписание за месяц в том
// виде, в каком его видели последний раз. Запись месяца группы, задевшая его
// пары, сравнивает с эталоном живое расписание и тут же эталон обновляет:
// вторая группа потока находит его уже новым, и повтора не случается.
//
// Всё это происходит внутри транзакции SaveMonth, при каждой настоящей записи
// месяца, а не только той, что породила новость студентам. Эталон, отставший
// от базы хотя бы на одну тихую запись — первую загрузку месяца, правку
// прошедших дней, — превратил бы следующую правку в ложное «добавлено
// двадцать пар».

const teacherBaselinesSchema = `
CREATE TABLE IF NOT EXISTS teacher_baselines (
  teacher_id   INTEGER NOT NULL,
  year         INTEGER NOT NULL,
  month        INTEGER NOT NULL,
  lessons_json TEXT    NOT NULL,
  PRIMARY KEY (teacher_id, year, month)
);`

// TeacherChangePayload — тело новости о правке расписания преподавателя.
type TeacherChangePayload struct {
	TeacherID int64 `json:"teacher_id"`
	Year      int   `json:"year"`
	Month     int   `json:"month"`
	// Days — числа месяца, в которых что-то поменялось.
	Days []int `json:"days,omitempty"`
	// Before — его пары этих дней до правки, по всем группам сразу.
	Before []ChangedDay `json:"before"`
}

// Date собирает ISO-дату по числу месяца из этого сообщения.
func (p TeacherChangePayload) Date(day int) string {
	return fmt.Sprintf("%04d-%02d-%02d", p.Year, p.Month, day)
}

// resolvedTeacher — id карточки преподавателя из записи пользователя с учётом
// слияний: справочник мог объединить две карточки, и тогда у человека
// остался старый id.
const resolvedTeacher = `COALESCE((SELECT staff_id FROM staff_aliases WHERE id = users.teacher_id), users.teacher_id)`

// teacherTracker помнит, кого из преподавателей задела запись месяца.
type teacherTracker struct {
	group       int64
	year, month int
	from, to    string
	bound       map[int64]bool
	touched     map[int64]bool
}

// trackTeachers вызывается в транзакции SaveMonth до того, как старые пары
// группы удалены. Он запоминает, чьи пары лежали в месяце группы, и заводит
// эталон тем привязанным преподавателям, у кого его на этот месяц ещё нет, —
// пока база показывает состояние до правки. nil — привязанных преподавателей
// нет, и следить не за кем.
func trackTeachers(ctx context.Context, tx *sql.Tx, group int64, year, month int) (*teacherTracker, error) {
	bound, err := boundTeachers(ctx, tx)
	if err != nil || len(bound) == 0 {
		return nil, err
	}
	// У кого на этот месяц есть действующая лента (см. teacher_feeds.go),
	// того сверяет сама лента. Сборка из групп отстаёт от неё на группы,
	// которые днём не обновляются, и сравнение с ней объявило бы правкой
	// откат к устаревшей версии.
	rows, err := tx.QueryContext(ctx, `SELECT teacher_id FROM teacher_feeds WHERE year = ? AND month = ? AND fetched_at >= ?`,
		year, month, nowFunc().Add(-TeacherFeedTTL).Unix())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		delete(bound, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(bound) == 0 {
		return nil, nil
	}
	from, to := MonthBounds(year, month)
	t := &teacherTracker{group: group, year: year, month: month, from: from, to: to, bound: bound, touched: map[int64]bool{}}

	have := map[int64]bool{}
	rows, err = tx.QueryContext(ctx, `SELECT teacher_id FROM teacher_baselines WHERE year = ? AND month = ?`, year, month)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		have[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for id := range bound {
		if have[id] {
			continue
		}
		lessons, err := teacherLessons(ctx, tx, id, from, to)
		if err != nil {
			return nil, err
		}
		if err := saveTeacherBaseline(ctx, tx, id, year, month, lessons); err != nil {
			return nil, err
		}
	}
	return t, t.collect(ctx, tx)
}

// collect добавляет к задетым привязанных преподавателей, чьи пары сейчас
// лежат в месяце группы. Зовётся до правки и после: и тот, у кого пару
// забрали, и тот, кому её отдали, должны о ней узнать.
func (t *teacherTracker) collect(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ls.staff_id FROM group_lessons gl
		JOIN lesson_staff ls ON ls.lesson_id = gl.lesson_id
		WHERE gl.group_id = ? AND gl.date BETWEEN ? AND ?`, t.group, t.from, t.to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if t.bound[id] {
			t.touched[id] = true
		}
	}
	return rows.Err()
}

// finish сверяет расписание задетых преподавателей с эталоном и обновляет
// его. notify — запись месяца стоит новости (см. SaveMonth); иначе эталон
// обновляется молча. Сравниваются только дни начиная с today: правка
// прошедшей пары новостью не является.
func (t *teacherTracker) finish(ctx context.Context, tx *sql.Tx, notify bool, today string, now int64) error {
	if t == nil {
		return nil
	}
	if err := t.collect(ctx, tx); err != nil {
		return err
	}
	ids := make([]int64, 0, len(t.touched))
	for id := range t.touched {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		before, _, err := loadTeacherBaseline(ctx, tx, id, t.year, t.month)
		if err != nil {
			return err
		}
		after, err := teacherLessons(ctx, tx, id, t.from, t.to)
		if err != nil {
			return err
		}
		if err := saveTeacherBaseline(ctx, tx, id, t.year, t.month, after); err != nil {
			return err
		}
		days := changedTeacherDays(before, after, today, rowWithGroups)
		if !notify || len(days) == 0 {
			continue
		}
		// Подтвердить правку должна та группа, что её принесла.
		if err := holdChange(ctx, tx, teacherHoldKey(id, t.year, t.month), OutboxTeacherChange, teacherChangeDedup(id, t.year, t.month),
			now, onlyLosses(days, after, rowWithGroups), t.group); err != nil {
			return err
		}
		if err := enqueueTeacherChange(ctx, tx, id, t.year, t.month, days, now); err != nil {
			return err
		}
	}
	return nil
}

// rowWithGroups — строка сравнения для расписания, собранного из групп. Кроме
// полей, по которым сравнивается расписание группы, здесь важны и сами
// группы: преподавателю новость, что к лекции добавили ещё один поток.
func rowWithGroups(l schedule.Lesson) string {
	groups := make([]string, 0, len(l.Groups))
	for _, g := range l.Groups {
		groups = append(groups, strconv.FormatInt(g.ID, 10))
	}
	sort.Strings(groups)
	return storedRow(l) + "\x1f" + strings.Join(groups, ",")
}

// changedTeacherDays — дни начиная с today, в которых расписание
// преподавателя разошлось с эталоном, со снимком «до». row решает, какие поля
// пары сравниваются.
func changedTeacherDays(before, after []schedule.Lesson, today string, row func(schedule.Lesson) string) []ChangedDay {
	was, now := map[string][]string{}, map[string][]string{}
	snapshot := map[string][]schedule.Lesson{}
	for _, l := range before {
		was[l.Date] = append(was[l.Date], row(l))
		snapshot[l.Date] = append(snapshot[l.Date], l)
	}
	for _, l := range after {
		now[l.Date] = append(now[l.Date], row(l))
	}
	dates := map[string]bool{}
	for d := range was {
		dates[d] = true
	}
	for d := range now {
		dates[d] = true
	}
	var out []ChangedDay
	for d := range dates {
		if d < today || sameRows(was[d], now[d]) {
			continue
		}
		lessons := snapshot[d]
		if lessons == nil {
			lessons = []schedule.Lesson{}
		}
		out = append(out, ChangedDay{Date: d, Before: lessons})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// enqueueTeacherChange ставит новость всем, кто привязан к преподавателю и
// не отписался от правок.
//
// Как и у группы, сообщение ждёт повторной проверки правки (holdChange
// зовут до него, см. change_hold.go).
//
// Повторы схлопываются так же, как у группы (см. EnqueueChange): пока
// новость не доставлена, следующая правка того же месяца дописывает в неё
// дни, а «до» у уже известных дней остаётся первым — тем, что человек видел.
func enqueueTeacherChange(ctx context.Context, tx *sql.Tx, teacher int64, year, month int, days []ChangedDay, now int64) error {
	key := teacherChangeDedup(teacher, year, month)
	p := TeacherChangePayload{TeacherID: teacher, Year: year, Month: month, Before: days}
	for _, d := range days {
		if t, err := schedule.ParseDate(d.Date); err == nil {
			p.Days = append(p.Days, t.Day())
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, payload FROM outbox WHERE kind = ? AND dedup_key = ?`, OutboxTeacherChange, key)
	if err != nil {
		return err
	}
	updates := map[int64]string{}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var old TeacherChangePayload
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			rows.Close()
			return err
		}
		merged := p
		merged.Before = mergeChangeBefore(old.Before, p.Before)
		sort.Slice(merged.Before, func(i, j int) bool { return merged.Before[i].Date < merged.Before[j].Date })
		merged.Days = nil
		for _, d := range merged.Before {
			if t, err := schedule.ParseDate(d.Date); err == nil {
				merged.Days = append(merged.Days, t.Day())
			}
		}
		data, err := json.Marshal(merged)
		if err != nil {
			rows.Close()
			return err
		}
		updates[id] = string(data)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for id, payload := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET payload = ? WHERE id = ?`, payload, id); err != nil {
			return err
		}
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	next := now
	if held, err := isHeld(ctx, tx, teacherHoldKey(teacher, year, month)); err != nil {
		return err
	} else if held {
		next = outboxHeld
	}
	_, err = tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO outbox(platform, ext_id, kind, dedup_key, payload, next_try_at, created_at)
		SELECT platform, ext_id, ?, ?, ?, ?, ?
		FROM users
		WHERE group_id = 0 AND teacher_id > 0 AND `+resolvedTeacher+` = ?
		  AND notify_on = 1 AND changes_on = 1`,
		OutboxTeacherChange, key, string(payload), next, now, teacher)
	return err
}

// boundTeachers — преподаватели, к которым привязан хотя бы один человек.
// Эталон держится и для тех, кто от правок отписался: иначе возврат подписки
// начался бы с новости о всём, что поменялось за время молчания.
func boundTeachers(ctx context.Context, q queryer) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT `+resolvedTeacher+` FROM users WHERE group_id = 0 AND teacher_id > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func loadTeacherBaseline(ctx context.Context, tx *sql.Tx, teacher int64, year, month int) ([]schedule.Lesson, bool, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT lessons_json FROM teacher_baselines WHERE teacher_id = ? AND year = ? AND month = ?`,
		teacher, year, month).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var lessons []schedule.Lesson
	return lessons, true, json.Unmarshal([]byte(raw), &lessons)
}

func saveTeacherBaseline(ctx context.Context, tx *sql.Tx, teacher int64, year, month int, lessons []schedule.Lesson) error {
	raw, err := json.Marshal(lessons)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO teacher_baselines(teacher_id, year, month, lessons_json) VALUES(?, ?, ?, ?)
		ON CONFLICT(teacher_id, year, month) DO UPDATE SET lessons_json = excluded.lessons_json`,
		teacher, year, month, string(raw))
	return err
}

// refreshTeacherBaselines молча переписывает эталоны по живому расписанию.
// Нужна после справочника преподавателей: слияние карточек меняет, чьи это
// пары, хотя вуз ничего не правил, — и новостью это быть не должно.
func refreshTeacherBaselines(ctx context.Context, tx *sql.Tx) error {
	type key struct {
		teacher     int64
		year, month int
	}
	rows, err := tx.QueryContext(ctx, `SELECT teacher_id, year, month FROM teacher_baselines`)
	if err != nil {
		return err
	}
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.teacher, &k.year, &k.month); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, k := range keys {
		from, to := MonthBounds(k.year, k.month)
		lessons, err := teacherLessons(ctx, tx, k.teacher, from, to)
		if err != nil {
			return err
		}
		if err := saveTeacherBaseline(ctx, tx, k.teacher, k.year, k.month, lessons); err != nil {
			return err
		}
	}
	return nil
}

// purgeTeacherState выбрасывает эталоны и ленты прошедших месяцев и тех
// преподавателей, к которым больше никто не привязан.
func purgeTeacherState(ctx context.Context, tx *sql.Tx, today string) error {
	if len(today) < 7 {
		return nil
	}
	for _, table := range []string{"teacher_baselines", "teacher_feeds"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+`
			WHERE printf('%04d-%02d', year, month) < substr(?, 1, 7)
			   OR teacher_id NOT IN (SELECT `+resolvedTeacher+` FROM users WHERE group_id = 0 AND teacher_id > 0)`, today); err != nil {
			return err
		}
	}
	return nil
}
