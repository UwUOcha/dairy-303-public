package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
)

// teacherFixture — три группы и несколько преподавателей с занятиями в
// сентябре 2026 года, один — только весной, ещё один — только в справочнике.
func teacherFixture(t *testing.T) (*DB, map[string]int64) {
	t.Helper()
	fixNow(t, "2026-09-07")
	db := openTest(t)
	ctx := context.Background()
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{
		Departments: []importdata.Department{{ID: 10, Name: "Учебный факультет"}},
		Groups: []importdata.Group{
			{ID: 232, Name: "ГР-12", DepartmentID: 10, Course: 1, Active: true},
			{ID: 39, Name: "ГР-22", DepartmentID: 10, Course: 2, Active: true},
			{ID: 40, Name: "ГР-23", DepartmentID: 10, Course: 2, Active: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	lesson := func(id int64, date string, staff int64, name string) importdata.Lesson {
		return importdata.Lesson{ID: id, Date: date, LessonTimeID: 1, Discipline: "Анатомия",
			Staff: []importdata.Staff{{ID: staff, Name: name}}}
	}
	for _, ms := range []importdata.MonthSchedule{
		{GroupID: 232, Year: 2026, Month: 9, Lessons: []importdata.Lesson{
			lesson(1, "2026-09-07", 501, "Лобода Н.Б."),
			lesson(2, "2026-09-08", 502, "Смирнов В.В."),
			lesson(3, "2026-09-08", 503, "Смирнова Г.О."),
		}},
		{GroupID: 39, Year: 2026, Month: 9, Lessons: []importdata.Lesson{
			lesson(4, "2026-09-09", 501, "Лобода Н.Б."),
			lesson(5, "2026-09-10", 504, "Лапшина И.С."),
		}},
		{GroupID: 40, Year: 2026, Month: 3, Lessons: []importdata.Lesson{
			lesson(6, "2026-03-10", 505, "Архипов П.П."),
		}},
	} {
		ms.LessonTimes = testTimes
		if _, err := db.SaveMonth(ctx, ms); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveStaffDirectory(ctx, importdata.StaffDirectory{Staff: []importdata.StaffDetails{
		{ID: 501, Name: "Лобода Н.Б.", FullName: "Лобода Надежда Борисовна", Departments: []string{"Кафедра анатомии"}},
		{ID: 502, Name: "Смирнов В.В.", FullName: "Смирнов Владимир Владимирович"},
		{ID: 503, Name: "Смирнова Г.О.", FullName: "Смирнова Галина Олеговна"},
		{ID: 504, Name: "Лапшина И.С.", FullName: "Лапшина Ирина Сергеевна"},
		{ID: 505, Name: "Архипов П.П.", FullName: "Архипов Пётр Петрович"},
		// В справочнике, но не преподаёт.
		{ID: 507, Name: "Лобанов О.О.", FullName: "Лобанов Олег Олегович"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	rows, err := db.r.Query(`SELECT a.account_id, s.full_name FROM staff_accounts a JOIN staff s ON s.id = a.staff_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var account int64
		var name string
		if err := rows.Scan(&account, &name); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := db.r.QueryRow(`SELECT staff_id FROM staff_accounts WHERE account_id=?`, account).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	return db, ids
}

// Человек пишет имя как придётся: регистром, началом, с инициалами слитно или
// с именем впереди. Бот ищет тем же текстом и группы, поэтому промахи в
// другую сторону дороже: имя без фамилии, начало чужих инициалов, название
// группы и предмет преподавателей находить не должны.
func TestFindTeachersByName(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	tests := []struct {
		query string
		want  []string
	}{
		{"лобода", []string{"Лобода Надежда Борисовна"}},
		{"Лобода Надежда", []string{"Лобода Надежда Борисовна"}},
		{"Надежда Лобода", []string{"Лобода Надежда Борисовна"}},
		{"ЛОБОДА НБ", []string{"Лобода Надежда Борисовна"}},
		{"Лобода Н. Б.", []string{"Лобода Надежда Борисовна"}},
		// Лобанов в справочнике есть, но не ведёт ни одной пары.
		{"Лоб", []string{"Лобода Надежда Борисовна"}},
		// Фамилия целиком — выше фамилии, которая с неё только начинается.
		{"Смирнов", []string{"Смирнов Владимир Владимирович", "Смирнова Галина Олеговна"}},
		{"смирнова", []string{"Смирнова Галина Олеговна"}},
		// «Ли» — фамилия, а не инициалы Лапшиной Ирины.
		{"Ли", nil},
		{"Ирина", nil},
		{"Анатомия", nil},
		{"ГР-12", nil},
		{"Л", nil},
		// Архипов вёл только весной.
		{"Архипов", nil},
	}
	for _, tt := range tests {
		got, err := db.FindTeachers(ctx, tt.query, "2026-09-01", "2027-01-31", 8)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, teacher := range got {
			names = append(names, teacher.Label())
		}
		if !slices.Equal(names, tt.want) {
			t.Errorf("%q: найдено %q, ожидалось %q", tt.query, names, tt.want)
		}
	}
	got, err := db.FindTeachers(ctx, "лобода", "2026-09-01", "2027-01-31", 8)
	if err != nil || len(got) != 1 || got[0].ID != ids["Лобода Надежда Борисовна"] ||
		!slices.Equal(got[0].Departments, []string{"Кафедра анатомии"}) {
		t.Fatalf("карточка Лободы: %+v %v", got, err)
	}
}

// Преподаватель вместо группы — полноценная настройка: запись хранит его,
// рассылка его видит, а горячий контур обновляет его группы.
func TestTeacherUserNotifiesAndKeepsGroupsHot(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]

	u := User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)
	if err := db.SaveUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	got, err := db.User(ctx, "tg", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got.TeacherID != loboda || got.GroupID != 0 || !got.Configured() || !got.IsTeacher() {
		t.Fatalf("преподаватель не сохранился: %+v", got)
	}

	targets, err := db.UsersToNotify(ctx, 4*60)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].TeacherID != loboda {
		t.Fatalf("утренняя рассылка преподавателю: %+v", targets)
	}

	// Лобода ведёт в ГР-12 седьмого и в ГР-22 девятого.
	hot, err := db.HotGroupIDs(ctx, "2026-09-01", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hot, []int64{39, 232}) {
		t.Errorf("горячие группы с начала месяца = %v", hot)
	}
	hot, err = db.HotGroupIDs(ctx, "2026-09-09", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hot, []int64{39}) {
		t.Errorf("группа, где пары уже прошли, осталась горячей: %v", hot)
	}
	// С лентами горячими остаются только группы студентов: у Лободы есть
	// учётная запись, и её обновляет лента.
	if hot, err = db.HotGroupIDs(ctx, "2026-09-01", true); err != nil || len(hot) != 0 {
		t.Errorf("с лентами группы преподавателя горячие: %v %v", hot, err)
	}
	// Без учётной записи ленту не запросить — группы остаются горячими.
	if _, err := db.w.Exec(`DELETE FROM staff_accounts WHERE staff_id = ?`, loboda); err != nil {
		t.Fatal(err)
	}
	if hot, err = db.HotGroupIDs(ctx, "2026-09-01", true); err != nil || !slices.Equal(hot, []int64{39, 232}) {
		t.Errorf("преподаватель без учётной записи: %v %v", hot, err)
	}

	groups, oldest, err := db.TeacherFreshness(ctx, loboda, "2026-09-01", "2026-09-30")
	if err != nil || groups != 2 || oldest.IsZero() {
		t.Errorf("свежесть по группам преподавателя: %d %v %v", groups, oldest, err)
	}
	if groups, _, err := db.TeacherFreshness(ctx, loboda, "2026-10-01", "2026-10-31"); err != nil || groups != 0 {
		t.Errorf("в октябре у него групп нет: %d %v", groups, err)
	}

	stats, err := db.Stats(ctx, time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Users.Configured != 1 || stats.Users.Teachers != 1 {
		t.Errorf("статистика: настроили %d, преподавателей %d", stats.Users.Configured, stats.Users.Teachers)
	}
	if probe, err := db.UsersToProbe(ctx, "tg", 10, time.Now()); err != nil || len(probe) != 1 {
		t.Errorf("преподавателя не проверяют на живость: %+v %v", probe, err)
	}

	// Переезд в группу снимает преподавателя.
	got.GroupID, got.TeacherID = 232, 0
	if err := db.SaveUser(ctx, got); err != nil {
		t.Fatal(err)
	}
	if got, _ = db.User(ctx, "tg", "t1"); got.IsTeacher() || got.TeacherID != 0 || got.GroupID != 232 {
		t.Fatalf("группа не вытеснила преподавателя: %+v", got)
	}
}

// teacherOutbox — новости о правках преподавателя в очереди.
func teacherOutbox(t *testing.T, db *DB) []TeacherChangePayload {
	t.Helper()
	rows, err := db.r.Query(`SELECT payload FROM outbox WHERE kind = ? ORDER BY id`, OutboxTeacherChange)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []TeacherChangePayload
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p TeacherChangePayload
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// Потоковая пара хранится один раз, а приходит лентой каждой группы потока.
// Новость преподавателю — одна, по первой ленте; вторая находит эталон уже
// обновлённым и молчит.
func TestTeacherChangeIsReportedOncePerFlow(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]
	if err := db.SaveUser(ctx, User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	flow := importdata.Lesson{ID: 20, Date: "2026-09-15", LessonTimeID: 1, Discipline: "Анатомия", Classroom: "305",
		Audience: importdata.AudienceFlow, Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}}
	feed := func(group int64, extra ...importdata.Lesson) importdata.MonthSchedule {
		ms := importdata.MonthSchedule{GroupID: group, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{flow}}
		if group == 232 {
			ms.Lessons = append(ms.Lessons,
				importdata.Lesson{ID: 1, Date: "2026-09-07", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
				importdata.Lesson{ID: 2, Date: "2026-09-08", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 502, Name: "Смирнов В.В."}}})
		} else {
			ms.Lessons = append(ms.Lessons,
				importdata.Lesson{ID: 4, Date: "2026-09-09", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}})
		}
		ms.Lessons = append(ms.Lessons, extra...)
		return ms
	}
	save := func(ms importdata.MonthSchedule) {
		t.Helper()
		if _, err := db.SaveMonth(ctx, ms); err != nil {
			t.Fatal(err)
		}
	}
	// Поток появился в обеих лентах — это правка, и о ней одна новость.
	save(feed(232))
	save(feed(39))
	if got := teacherOutbox(t, db); len(got) != 1 || len(got[0].Before) != 1 || got[0].Before[0].Date != "2026-09-15" || len(got[0].Before[0].Before) != 0 {
		t.Fatalf("новая пара потока: %+v", got)
	}
	if _, err := db.w.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}

	// Аудиторию потока поменяли: тоже одна новость, со старой аудиторией в «до».
	flow.Classroom = "412"
	save(feed(232))
	save(feed(39))
	got := teacherOutbox(t, db)
	if len(got) != 1 || got[0].TeacherID != loboda || !slices.Equal(got[0].Days, []int{15}) {
		t.Fatalf("перенос аудитории потока: %+v", got)
	}
	if before := got[0].Before[0].Before; len(before) != 1 || before[0].Classroom != "305" || len(before[0].Groups) != 2 {
		t.Fatalf("«до» должно быть первым состоянием со всеми группами: %+v", before)
	}

	// Пока новость не доставлена, следующая правка дописывается в неё же, а
	// «до» уже известного дня остаётся первым.
	flow.Classroom = "500"
	save(feed(232, importdata.Lesson{ID: 21, Date: "2026-09-16", LessonTimeID: 2, Discipline: "Гистология",
		Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}}))
	got = teacherOutbox(t, db)
	if len(got) != 1 || !slices.Equal(got[0].Days, []int{15, 16}) || got[0].Before[0].Before[0].Classroom != "305" {
		t.Fatalf("правка поверх недоставленной новости: %+v", got)
	}

	// Пару Смирнова отдали Лободе — она узнаёт о новой паре.
	if _, err := db.w.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	ms := feed(232, importdata.Lesson{ID: 21, Date: "2026-09-16", LessonTimeID: 2, Discipline: "Гистология",
		Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}})
	ms.Lessons[2].Staff = []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}
	ms.Lessons[2].Date = "2026-09-18"
	save(ms)
	if got := teacherOutbox(t, db); len(got) != 1 || !slices.Equal(got[0].Days, []int{18}) {
		t.Fatalf("пару передали преподавателю: %+v", got)
	}
}

// Новость — это правка будущего в уже известном месяце. Первая загрузка
// месяца и правка прошедших дней эталон обновляют молча: иначе следующая
// настоящая правка принесла бы «добавлено двадцать пар».
func TestTeacherBaselineAbsorbsQuietWrites(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]
	u := User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)
	if err := db.SaveUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	october := func(classroom string) importdata.MonthSchedule {
		return importdata.MonthSchedule{GroupID: 232, Year: 2026, Month: 10, LessonTimes: testTimes, Lessons: []importdata.Lesson{
			{ID: 30, Date: "2026-10-05", LessonTimeID: 1, Discipline: "Анатомия", Classroom: classroom, Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
			{ID: 31, Date: "2026-10-06", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
		}}
	}
	if _, err := db.SaveMonth(ctx, october("305")); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("первая загрузка месяца объявлена правкой: %+v", got)
	}
	if _, err := db.SaveMonth(ctx, october("412")); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 1 || !slices.Equal(got[0].Days, []int{5}) {
		t.Fatalf("правка после тихой загрузки: %+v", got)
	}

	// Правка прошедшего дня (сегодня 7 сентября) — не новость.
	if _, err := db.w.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	past := importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{
		{ID: 4, Date: "2026-09-09", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
		{ID: 5, Date: "2026-09-10", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 504, Name: "Лапшина И.С."}}},
		{ID: 40, Date: "2026-09-02", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
	}}
	if _, err := db.SaveMonth(ctx, past); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("правка прошедшего дня объявлена: %+v", got)
	}

	// Отписавшемуся новость не ставится, а смена привязки чистит очередь.
	if _, err := db.SaveMonth(ctx, october("500")); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 1 {
		t.Fatalf("правка не поставлена: %+v", got)
	}
	u.TeacherID = ids["Смирнов Владимир Владимирович"]
	if err := db.SaveUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("новость о прежнем преподавателе пережила смену привязки: %+v", got)
	}
	u.TeacherID, u.Changes = loboda, false
	if err := db.SaveUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMonth(ctx, october("600")); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("новость отписавшемуся: %+v", got)
	}

	// Уборщик выбрасывает прошлые месяцы и тех, к кому никто не привязан.
	if err := db.PurgeChangedDays(ctx, time.Hour, "2026-10-01"); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := db.r.Query(`SELECT teacher_id || ':' || month FROM teacher_baselines ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		rows.Scan(&k)
		left = append(left, k)
	}
	if want := []string{fmt.Sprintf("%d:10", loboda)}; !slices.Equal(left, want) {
		t.Errorf("эталоны после уборки: %v, ожидалось %v", left, want)
	}
}
