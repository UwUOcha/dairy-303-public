package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

type Teacher struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	FullName    string   `json:"full_name,omitempty"`
	Degree      string   `json:"degree,omitempty"`
	Departments []string `json:"departments,omitempty"`
	Subjects    []string `json:"subjects,omitempty"`
	Groups      []string `json:"groups,omitempty"`
}

// SearchTeachers searches both names and subjects in the selected half-year.
// Unicode matching stays in Go: SQLite LOWER only folds ASCII.
func (db *DB) SearchTeachers(ctx context.Context, query, from, to string, group int64) ([]Teacher, error) {
	rows, err := db.r.QueryContext(ctx, `SELECT DISTINCT s.id, s.name, s.full_name, s.degree,
 (SELECT json_group_array(department) FROM (SELECT department FROM staff_departments WHERE staff_id=s.id ORDER BY department)), COALESCE(di.name,''), g.name
		FROM staff s JOIN lesson_staff ls ON ls.staff_id=s.id
		JOIN lessons l ON l.id=ls.lesson_id
		LEFT JOIN disciplines di ON di.id=l.discipline_id
		JOIN group_lessons gl ON gl.lesson_id=l.id JOIN groups g ON g.id=gl.group_id
		WHERE l.date BETWEEN ? AND ? AND (l.flags & 9)=0
		AND g.is_active=1 AND g.shadowed=0 AND (?=0 OR g.id=?)
		ORDER BY s.name, s.id, di.name, g.name`, from, to, group, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	catalog := []Teacher{}
	indices := map[int64]int{}
	for rows.Next() {
		var id int64
		var name, fullName, degree, departments, subject, groupName string
		if err := rows.Scan(&id, &name, &fullName, &degree, &departments, &subject, &groupName); err != nil {
			return nil, err
		}
		i, ok := indices[id]
		if !ok {
			i = len(catalog)
			indices[id] = i
			var deps []string
			if err := json.Unmarshal([]byte(departments), &deps); err != nil {
				return nil, err
			}
			catalog = append(catalog, Teacher{ID: id, Name: name, FullName: fullName, Degree: degree, Departments: deps, Subjects: []string{}})
		}
		if !slices.Contains(catalog[i].Groups, groupName) {
			catalog[i].Groups = append(catalog[i].Groups, groupName)
		}
		if subject != "" && !slices.Contains(catalog[i].Subjects, subject) {
			catalog[i].Subjects = append(catalog[i].Subjects, subject)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Teacher{}
	query = NormalizeName(query)
	for _, t := range catalog {

		match := strings.Contains(NormalizeName(t.Name), query) || strings.Contains(NormalizeName(t.FullName), query)
		for _, subject := range t.Subjects {
			match = match || strings.Contains(NormalizeName(subject), query)
		}
		if match {
			out = append(out, t)
		}
	}
	score := func(t Teacher) int {
		parts := strings.Fields(t.Name)
		if NormalizeName(t.Name) == query || (len(parts) > 0 && NormalizeName(parts[0]) == query) {
			return 0
		}
		if strings.HasPrefix(NormalizeName(t.Name), query) {
			return 1
		}
		if strings.Contains(NormalizeName(t.Name), query) {
			return 2
		}
		return 3
	}
	if query != "" {
		sort.SliceStable(out, func(i, j int) bool { return score(out[i]) < score(out[j]) })
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out, nil
}

func (db *DB) Teacher(ctx context.Context, id int64) (Teacher, error) {
	var t Teacher
	var departments string
	err := db.r.QueryRowContext(ctx, `SELECT id, name, full_name, degree,
 (SELECT json_group_array(department) FROM (SELECT department FROM staff_departments WHERE staff_id=staff.id ORDER BY department))
 FROM staff WHERE id = COALESCE((SELECT staff_id FROM staff_aliases WHERE id=?),?)`, id, id).Scan(&t.ID, &t.Name, &t.FullName, &t.Degree, &departments)
	if err == nil {
		err = json.Unmarshal([]byte(departments), &t.Departments)
	}
	return t, err
}

// TeacherLessons starts from unique lessons, so a lecture shared by several
// groups appears once. It never fetches every group's schedule from upstream.
//
// Месяцы, для которых есть действующая лента преподавателя (см.
// teacher_feeds.go), берутся из неё; остальные собираются из групп.
func (db *DB) TeacherLessons(ctx context.Context, id int64, from, to string) ([]schedule.Lesson, error) {
	feeds, err := db.activeTeacherFeeds(ctx, id, from, to)
	if err != nil || len(feeds) == 0 {
		if err != nil {
			return nil, err
		}
		return teacherLessons(ctx, db.r, id, from, to)
	}
	months, err := monthsOf(from, to)
	if err != nil {
		return nil, err
	}
	out := []schedule.Lesson{}
	for _, m := range months {
		first, last := MonthBounds(m[0], m[1])
		first, last = max(first, from), min(last, to)
		feed, ok := feeds[m]
		if !ok {
			part, err := teacherLessons(ctx, db.r, id, first, last)
			if err != nil {
				return nil, err
			}
			out = append(out, part...)
			continue
		}
		for _, l := range feed.lessons {
			if l.Date >= first && l.Date <= last {
				out = append(out, l)
			}
		}
	}
	return out, nil
}

// queryer — то общее, что есть у пула читателей и у транзакции писателя:
// расписание преподавателя читают и обработчики, и запись месяца изнутри
// своей транзакции (см. teacher_changes.go).
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func teacherLessons(ctx context.Context, q queryer, id int64, from, to string) ([]schedule.Lesson, error) {
	rows, err := q.QueryContext(ctx, `SELECT l.id, l.date, l.lesson_time_id,
		COALESCE(lt.minute_from,0), COALESCE(lt.minute_to,0), COALESCE(lt.label,''),
		COALESCE(di.name,''), COALESCE(ct.name,''), COALESCE(cr.name,''),
		l.audience, l.subgroup_id, COALESCE(NULLIF(sg.name,''),l.audience_label), l.flags, l.comments, l.topic,
		(SELECT json_group_array(name) FROM (SELECT s.name FROM lesson_staff ls
		 JOIN staff s ON s.id=ls.staff_id WHERE ls.lesson_id=l.id ORDER BY ls.pos)),
		(SELECT json_group_array(json_object('id',id,'name',name)) FROM
		 (SELECT DISTINCT g.id, g.name FROM group_lessons gl JOIN groups g ON g.id=gl.group_id
		 WHERE gl.lesson_id=l.id AND g.is_active=1 AND g.shadowed=0 ORDER BY g.name, g.id))
		FROM lessons l JOIN lesson_staff target ON target.lesson_id=l.id AND target.staff_id=COALESCE((SELECT staff_id FROM staff_aliases WHERE id=?),?)
		LEFT JOIN lesson_times lt ON lt.id=l.lesson_time_id
		LEFT JOIN disciplines di ON di.id=l.discipline_id
		LEFT JOIN class_types ct ON ct.id=l.class_type_id
		LEFT JOIN classrooms cr ON cr.id=l.classroom_id
		LEFT JOIN subgroups sg ON sg.id=l.subgroup_id
		WHERE l.date BETWEEN ? AND ? AND EXISTS (SELECT 1 FROM group_lessons gl
		JOIN groups g ON g.id=gl.group_id WHERE gl.lesson_id=l.id AND g.is_active=1 AND g.shadowed=0)
		ORDER BY l.date, lt.minute_from, l.id`, id, id, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []schedule.Lesson{}
	for rows.Next() {
		var l schedule.Lesson
		var staff, groups string
		if err := rows.Scan(&l.ID, &l.Date, &l.TimeID, &l.MinuteFrom, &l.MinuteTo, &l.TimeLabel,
			&l.Discipline, &l.ClassType, &l.Classroom, &l.Audience, &l.SubgroupID,
			&l.AudienceLabel, &l.Flags, &l.Comments, &l.Topic, &staff, &groups); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(staff), &l.Staff); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(groups), &l.Groups); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// CatalogCoverage counts downloaded group-months, including empty schedules.
// Absence of lessons is never evidence that a teacher is free.
func (db *DB) CatalogCoverage(ctx context.Context, months [][2]int) (loaded, expected int, oldest time.Time, err error) {
	if len(months) == 0 {
		return
	}
	values := make([]string, len(months))
	args := make([]any, 0, len(months)*2)
	for i, month := range months {
		values[i] = "(?,?)"
		args = append(args, month[0], month[1])
	}
	// Batch indexed group/month lookups into one statement. Counts and freshness
	// share a database snapshot; a zero timestamp remains unknown freshness.
	var stamp int64
	err = db.r.QueryRowContext(ctx, `WITH requested(year,month) AS (VALUES `+strings.Join(values, ",")+`),
	active AS (SELECT id FROM groups WHERE is_active=1 AND shadowed=0)
	SELECT COUNT(ms.group_id),
	 (SELECT COUNT(*) FROM active)*(SELECT COUNT(*) FROM requested),
	 COALESCE(MIN(ms.fetched_at),0)
	 FROM requested r CROSS JOIN active g LEFT JOIN month_state ms
	 ON ms.group_id=g.id AND ms.year=r.year AND ms.month=r.month`, args...).Scan(&loaded, &expected, &stamp)
	if stamp > 0 {
		oldest = time.Unix(stamp, 0)
	}
	return
}

// FindTeachers ищет преподавателя так, как его называет человек: фамилия
// целиком или началом, с именем и отчеством, инициалами или без них, в любом
// порядке слов. Фамилия при этом обязательна: «Анна» — это не запрос о
// преподавателе, а одно имя на полсотни карточек.
//
// Предметы, в отличие от SearchTeachers, не участвуют. Бот ищет по одному и
// тому же тексту и группы, и преподавателей, и «математика» должна остаться
// запросом о группе, а не превращаться в список всех математиков вуза.
//
// В выдачу попадают только те, у кого в периоде есть занятия: справочник
// сотрудников знает и тех, кто не преподаёт вовсе, а пустое расписание никому
// не нужно.
func (db *DB) FindTeachers(ctx context.Context, query, from, to string, limit int) ([]Teacher, error) {
	words, ok := nameQuery(query)
	if !ok {
		return []Teacher{}, nil
	}
	rows, err := db.r.QueryContext(ctx, `SELECT id, name, full_name, degree,
 (SELECT json_group_array(department) FROM (SELECT department FROM staff_departments WHERE staff_id=staff.id ORDER BY department))
 FROM staff`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type hit struct {
		Teacher
		rank int
	}
	var hits []hit
	for rows.Next() {
		var t Teacher
		var departments string
		if err := rows.Scan(&t.ID, &t.Name, &t.FullName, &t.Degree, &departments); err != nil {
			return nil, err
		}
		rank, ok := matchTeacher(words, t)
		if !ok {
			continue
		}
		if err := json.Unmarshal([]byte(departments), &t.Departments); err != nil {
			return nil, err
		}
		hits = append(hits, hit{t, rank})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(hits) == 0 {
		return []Teacher{}, nil
	}

	marks := make([]string, len(hits))
	args := make([]any, 0, len(hits)+2)
	for i, h := range hits {
		marks[i] = "?"
		args = append(args, h.ID)
	}
	args = append(args, from, to)
	active := map[int64]bool{}
	rows, err = db.r.QueryContext(ctx, `SELECT DISTINCT ls.staff_id FROM lesson_staff ls
		JOIN lessons l ON l.id = ls.lesson_id
		WHERE ls.staff_id IN (`+strings.Join(marks, ",")+`) AND l.date BETWEEN ? AND ? AND (l.flags & 9) = 0
		AND EXISTS (SELECT 1 FROM group_lessons gl JOIN groups g ON g.id = gl.group_id
		            WHERE gl.lesson_id = l.id AND g.is_active = 1 AND g.shadowed = 0)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		active[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []Teacher{}
	kept := hits[:0]
	for _, h := range hits {
		if active[h.ID] {
			kept = append(kept, h)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].rank != kept[j].rank {
			return kept[i].rank < kept[j].rank
		}
		if a, b := kept[i].Label(), kept[j].Label(); a != b {
			return a < b
		}
		return kept[i].ID < kept[j].ID
	})
	for _, h := range kept {
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, h.Teacher)
	}
	return out, nil
}

// Label — как назвать преподавателя человеку: полным именем, если справочник
// его знает, иначе как в расписании. Короткие «Пучкова А.В.» у разных людей
// совпадают, полные имена — почти никогда.
func (t Teacher) Label() string {
	if t.FullName != "" {
		return t.FullName
	}
	return t.Name
}

// nameWord — слово имени. Surname отмечает слова фамилии: у двойной фамилии
// их два, и любое из них годится, чтобы человека найти.
type nameWord struct {
	text    string
	surname bool
}

// nameWords режет имя на слова без регистра, точек и дефисов: «Иванов И.И.»
// и «иванов и и» должны давать одно и то же. Фамилия — первое слово до
// пробела, как в расписании и в справочнике.
func nameWords(s string) []nameWord {
	var out []nameWord
	for i, chunk := range strings.Fields(strings.ReplaceAll(strings.ToLower(s), "ё", "е")) {
		for _, w := range strings.FieldsFunc(chunk, func(r rune) bool { return !unicode.IsLetter(r) }) {
			out = append(out, nameWord{w, i == 0})
		}
	}
	return out
}

// nameQuery решает, похож ли запрос на имя человека. Цифр в именах не бывает,
// а в названиях групп они есть всегда; запрос из одних инициалов ничего не
// сужает.
func nameQuery(query string) ([]string, bool) {
	if strings.IndexFunc(query, unicode.IsDigit) >= 0 {
		return nil, false
	}
	var words []string
	long := false
	for _, w := range nameWords(query) {
		words = append(words, w.text)
		long = long || utf8.RuneCountInString(w.text) > 1
	}
	return words, long && len(words) <= 4
}

// matchTeacher сверяет запрос с полным и коротким именем. rank 0 — фамилия
// написана целиком, 1 — началом: «Иванов» должен стоять выше «Иванова» и
// «Ивановского».
func matchTeacher(words []string, t Teacher) (rank int, ok bool) {
	rank = 2
	for _, name := range []string{t.FullName, t.Name} {
		parts := nameWords(name)
		if len(parts) == 0 {
			continue
		}
		if !coverName(words, parts) && !coverName(splitInitials(words), parts) {
			continue
		}
		ok = true
		r := 1
		for _, w := range words {
			for _, p := range parts {
				if p.surname && p.text == w {
					r = 0
				}
			}
		}
		rank = min(rank, r)
	}
	return rank, ok
}

// coverName ищет каждому слову запроса своё слово имени, причём хотя бы одно
// из них — фамилия. Слов в имени три-четыре, перебор с возвратом тут дешевле
// любой хитрости.
func coverName(words []string, parts []nameWord) bool {
	used := make([]bool, len(parts))
	var try func(i int, surname bool) bool
	try = func(i int, surname bool) bool {
		if i == len(words) {
			return surname
		}
		for j, p := range parts {
			if used[j] || !wordFits(words[i], p.text) {
				continue
			}
			used[j] = true
			if try(i+1, surname || p.surname) {
				return true
			}
			used[j] = false
		}
		return false
	}
	return try(0, false)
}

// wordFits: «иван» подходит к «иванович» как начало, а инициал «и» из
// карточки без полного имени — к любому слову на ту же букву.
func wordFits(word, part string) bool {
	return strings.HasPrefix(part, word) || (utf8.RuneCountInString(part) == 1 && strings.HasPrefix(word, part))
}

// splitInitials читает «ии» как два инициала: «Иванов ИИ» пишут так же часто,
// как «Иванов И.И.». Пробуется, только если запрос не сошёлся как есть, и
// никогда не трогает первое слово: одинокое «Ли» — это фамилия, а не
// «Л. И.», иначе по нему нашлась бы любая Лапшина Ирина.
func splitInitials(words []string) []string {
	var out []string
	split := false
	for i, w := range words {
		if n := utf8.RuneCountInString(w); i > 0 && (n == 2 || n == 3) {
			for _, r := range w {
				out = append(out, string(r))
			}
			split = true
			continue
		}
		out = append(out, w)
	}
	if !split {
		return nil
	}
	return out
}

// TeacherFreshness оценивает свежесть расписания преподавателя за даты
// from..to (границы месяцев): самая старая загрузка среди групп, у которых он
// в эти месяцы ведёт. groups == 0 — таких групп нет, и судить можно только
// по каталогу целиком.
//
// Каталог целиком здесь — плохая мера. Днём горячий контур обновляет лишь
// группы, за которыми стоят пользователи, остальные ждут ночного обхода, и по
// самой старой из шестисот групп расписание любого преподавателя выглядело
// бы протухшим уже к обеду. Его пары лежат в его группах — их и меряем.
func (db *DB) TeacherFreshness(ctx context.Context, id int64, from, to string) (groups int, oldest time.Time, err error) {
	var stamp int64
	err = db.r.QueryRowContext(ctx, `WITH taught AS (
		SELECT DISTINCT gl.group_id, CAST(substr(l.date,1,4) AS INTEGER) AS y, CAST(substr(l.date,6,2) AS INTEGER) AS m
		FROM lesson_staff ls
		JOIN lessons l ON l.id = ls.lesson_id
		JOIN group_lessons gl ON gl.lesson_id = l.id
		JOIN groups g ON g.id = gl.group_id
		WHERE ls.staff_id = COALESCE((SELECT staff_id FROM staff_aliases WHERE id=?),?)
		  AND l.date BETWEEN ? AND ? AND g.is_active = 1 AND g.shadowed = 0)
	SELECT COUNT(DISTINCT t.group_id), COALESCE(MIN(ms.fetched_at), 0)
	FROM taught t LEFT JOIN month_state ms ON ms.group_id = t.group_id AND ms.year = t.y AND ms.month = t.m`,
		id, id, from, to).Scan(&groups, &stamp)
	if stamp > 0 {
		oldest = time.Unix(stamp, 0)
	}
	return
}
