package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
)

// feedNames — пары ленты как «id:группы» для сравнения в тестах.
func feedNames(t *testing.T, db *DB, teacher int64, from, to string) []string {
	t.Helper()
	ls, err := db.TeacherLessons(context.Background(), teacher, from, to)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range ls {
		names := ""
		for i, g := range l.Groups {
			if i > 0 {
				names += ","
			}
			names += g.Name
		}
		out = append(out, l.Date+":"+l.Discipline+":"+names)
	}
	return out
}

// Лента преподавателя — его расписание целиком: пока она действующая, бот и
// сайт читают её, а не сборку из групп. Группы пар она называет неполно, и
// ядро достраивает их по id пары из лент групп.
func TestTeacherFeedReplacesGroupAssembly(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]
	if err := db.SaveSubgroups(ctx, 232, []importdata.Subgroup{{ID: 334, Name: "ГР-12/1"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveUser(ctx, User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	if got, err := db.BoundTeacherAccounts(ctx); err != nil || !slices.Equal(got[loboda], []int64{501}) || len(got) != 1 {
		t.Fatalf("учётные записи привязанных: %v %v", got, err)
	}
	stamp := func(d time.Duration) string { return nowFunc().Add(d).UTC().Format(time.RFC3339) }
	feed := func(classroom string, fetched time.Duration) []importdata.TeacherMonth {
		staff := []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}
		return []importdata.TeacherMonth{{AccountID: 501, Year: 2026, Month: 9, FetchedAt: stamp(fetched), LessonTimes: testTimes, Lessons: []importdata.Lesson{
			// Пара, которую обход групп уже знает: группы — из его лент.
			{ID: 1, Date: "2026-09-07", LessonTimeID: 1, Discipline: "Анатомия", Staff: staff, GroupID: 232},
			// Новый поток: известна только якорная группа.
			{ID: 99, Date: "2026-09-15", LessonTimeID: 1, Discipline: "Гистология", Classroom: classroom, Staff: staff, GroupID: 39, Audience: importdata.AudienceFlow},
			// Пара подгруппы без группы: группа — по подгруппе.
			{ID: 98, Date: "2026-09-16", LessonTimeID: 2, Discipline: "Физиология", Staff: staff, SubgroupID: 334, Audience: importdata.AudienceSubgroup, AudienceLabel: "ГР-12/1"},
			// Другой месяц в ленту месяца не попадает.
			{ID: 97, Date: "2026-10-01", LessonTimeID: 1, Discipline: "Октябрь", Staff: staff},
		}}}
	}

	// До ленты — сборка из групп: пары 7-го в ГР-12 и 9-го в ГР-22.
	if got := feedNames(t, db, loboda, "2026-09-01", "2026-09-30"); !slices.Equal(got, []string{"2026-09-07:Анатомия:ГР-12", "2026-09-09:Анатомия:ГР-22"}) {
		t.Fatalf("сборка из групп: %v", got)
	}
	changed, err := db.SaveTeacherFeed(ctx, loboda, 2026, 9, feed("305", 0))
	if err != nil || changed != 0 {
		t.Fatalf("первая лента: %d %v", changed, err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("первая лента объявлена правкой: %+v", got)
	}
	// Пары 9-го в ленте нет — лента авторитетна, сборка из групп не подмешивается.
	want := []string{"2026-09-07:Анатомия:ГР-12", "2026-09-15:Гистология:ГР-22", "2026-09-16:Физиология:ГР-12"}
	if got := feedNames(t, db, loboda, "2026-09-01", "2026-09-30"); !slices.Equal(got, want) {
		t.Fatalf("расписание из ленты: %v", got)
	}
	if covered, oldest, err := db.TeacherFeedFreshness(ctx, loboda, "2026-09-07", "2026-09-13"); err != nil || !covered || oldest.IsZero() {
		t.Errorf("свежесть по ленте: %v %v %v", covered, oldest, err)
	}
	if covered, _, _ := db.TeacherFeedFreshness(ctx, loboda, "2026-09-28", "2026-10-04"); covered {
		t.Error("октябрь лентой не покрыт")
	}
	// Октябрь без ленты — из групп.
	if got := feedNames(t, db, loboda, "2026-09-28", "2026-10-04"); len(got) != 0 {
		t.Errorf("пара другого месяца из ленты: %v", got)
	}

	// Обход групп дописал поток второй группе. Лента та же — новости нет, а
	// группы у пары теперь обе.
	if _, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: 40, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{
		{ID: 99, Date: "2026-09-15", LessonTimeID: 1, Discipline: "Гистология", Classroom: "305", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}, Audience: importdata.AudienceFlow},
	}}); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.SaveTeacherFeed(ctx, loboda, 2026, 9, feed("305", time.Minute)); err != nil || changed != 0 {
		t.Fatalf("достройка групп объявлена правкой: %d %v", changed, err)
	}
	if got := feedNames(t, db, loboda, "2026-09-15", "2026-09-15"); !slices.Equal(got, []string{"2026-09-15:Гистология:ГР-23"}) {
		t.Errorf("группы потока из лент групп: %v", got)
	}

	// Аудиторию поменяли — новость, со старой аудиторией в «до».
	changed, err = db.SaveTeacherFeed(ctx, loboda, 2026, 9, feed("412", 2*time.Minute))
	if err != nil || changed != 1 {
		t.Fatalf("правка ленты: %d %v", changed, err)
	}
	got := teacherOutbox(t, db)
	if len(got) != 1 || !slices.Equal(got[0].Days, []int{15}) || got[0].Before[0].Before[0].Classroom != "305" {
		t.Fatalf("новость по ленте: %+v", got)
	}
	// Ответ старше записанного ничего не меняет.
	if changed, err := db.SaveTeacherFeed(ctx, loboda, 2026, 9, feed("999", time.Minute)); err != nil || changed != 0 {
		t.Fatalf("устаревший ответ: %d %v", changed, err)
	}

	// Пока лента действует, обход групп новостей преподавателю не ставит:
	// иначе отставшая группа объявила бы откат правки.
	if _, err := db.w.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{
		{ID: 4, Date: "2026-09-09", LessonTimeID: 1, Discipline: "Анатомия", Classroom: "100", Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}},
		{ID: 5, Date: "2026-09-10", LessonTimeID: 1, Discipline: "Анатомия", Staff: []importdata.Staff{{ID: 504, Name: "Лапшина И.С."}}},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := teacherOutbox(t, db); len(got) != 0 {
		t.Fatalf("обход групп поставил новость поверх ленты: %+v", got)
	}

	// Источник перестал отдавать ленту — через сутки расписание снова из групп.
	fixNow(t, "2026-09-09")
	if got := feedNames(t, db, loboda, "2026-09-09", "2026-09-09"); !slices.Equal(got, []string{"2026-09-09:Анатомия:ГР-22"}) {
		t.Errorf("протухшая лента всё ещё читается: %v", got)
	}

	// Отвязались — уборщик выбрасывает ленту.
	if _, err := db.w.Exec(`DELETE FROM users`); err != nil {
		t.Fatal(err)
	}
	if err := db.PurgeChangedDays(ctx, time.Hour, "2026-09-09"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.r.QueryRow(`SELECT COUNT(*) FROM teacher_feeds`).Scan(&n); err != nil || n != 0 {
		t.Errorf("лента отвязанного преподавателя осталась: %d %v", n, err)
	}
}
