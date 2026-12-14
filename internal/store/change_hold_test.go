package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
)

// holdFixture — группа с подписчиком и выдержкой правок как на установке.
// Время идёт по fetched_at ответов: at — минуты от первого запроса.
func holdFixture(t *testing.T) (db *DB, save func(at int, lessons ...importdata.Lesson), ready func() []ChangePayload) {
	t.Helper()
	ctx := context.Background()
	fixNow(t, "2026-09-01")
	db = openTest(t)
	db.SetChangeConfirm(ChangeConfirm{After: 20 * time.Minute, LossAfter: time.Hour})
	if err := db.SaveGroupTree(ctx, testTree()); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveUser(ctx, User{Platform: "tg", ExtID: "1", GroupID: 232}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	save = func(at int, lessons ...importdata.Lesson) {
		t.Helper()
		ms := importdata.MonthSchedule{GroupID: 232, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: lessons,
			FetchedAt: start.Add(time.Duration(at) * time.Minute).Format(time.RFC3339)}
		changed, err := db.SaveMonth(ctx, ms)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			if _, err := db.EnqueueChange(ctx, 232, 2026, 9); err != nil {
				t.Fatal(err)
			}
		}
	}
	ready = func() []ChangePayload {
		t.Helper()
		items, err := db.TakeOutbox(ctx, "tg", 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []ChangePayload
		for _, it := range items {
			var p ChangePayload
			if err := json.Unmarshal([]byte(it.Payload), &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		return out
	}
	return db, save, ready
}

var (
	holdChem = importdata.Lesson{ID: 1, Date: "2026-09-10", LessonTimeID: 1, Discipline: "Химия", GroupID: 232, Classroom: "305"}
	holdPhys = importdata.Lesson{ID: 2, Date: "2026-09-10", LessonTimeID: 2, Discipline: "Физика", GroupID: 232, Classroom: "100"}
)

// Источник на два обхода потерял пару, потом вернул. Новость так и не
// отпущена, пока пропажа не простояла час, а после возврата уходит с «до»,
// равным нынешнему расписанию, — такую бот выбрасывает, не отправляя.
func TestTransientLossIsNotNews(t *testing.T) {
	_, save, ready := holdFixture(t)
	save(0, holdChem, holdPhys)
	save(26, holdChem)
	if got := ready(); len(got) != 0 {
		t.Fatalf("пропажа ушла без проверки: %+v", got)
	}
	save(52, holdChem)
	if got := ready(); len(got) != 0 {
		t.Fatalf("пропажа ушла раньше часа: %+v", got)
	}
	save(78, holdChem, holdPhys)
	save(104, holdChem, holdPhys)
	got := ready()
	if len(got) != 1 || len(got[0].Before) != 1 || len(got[0].Before[0].Before) != 2 {
		t.Fatalf("после отката в очереди: %+v", got)
	}
}

// Перенос подтверждает следующий же обход, но не запрос через пять минут.
func TestChangeIsReleasedAfterRecheck(t *testing.T) {
	_, save, ready := holdFixture(t)
	moved := holdPhys
	moved.Classroom = "412"
	save(0, holdChem, holdPhys)
	save(26, holdChem, moved)
	save(31, holdChem, moved)
	if got := ready(); len(got) != 0 {
		t.Fatalf("правка ушла раньше выдержки: %+v", got)
	}
	save(52, holdChem, moved)
	got := ready()
	if len(got) != 1 || len(got[0].Before) != 1 || got[0].Before[0].Before[1].Classroom != "100" {
		t.Fatalf("подтверждённая правка: %+v", got)
	}
}

// Настоящая отмена тоже доходит — когда простоит час. Новая правка во время
// выдержки начинает отсчёт заново, а уже отпущенное сообщение придерживает.
func TestLossIsReleasedAfterLongerRecheck(t *testing.T) {
	_, save, ready := holdFixture(t)
	save(0, holdChem, holdPhys)
	save(26, holdChem)
	save(52, holdChem)
	save(78, holdChem)
	if got := ready(); len(got) != 0 {
		t.Fatalf("отмена ушла раньше часа: %+v", got)
	}
	save(104, holdChem)
	got := ready()
	if len(got) != 1 || len(got[0].Before[0].Before) != 2 {
		t.Fatalf("отмена после часа: %+v", got)
	}
	moved := holdChem
	moved.Classroom = "412"
	save(130, moved)
	if got := ready(); len(got) != 0 {
		t.Fatalf("сообщение не придержано после новой правки: %+v", got)
	}
	save(156, moved)
	got = ready()
	if len(got) != 1 || len(got[0].Before[0].Before) != 2 {
		t.Fatalf("«до» после второй правки — не то, что видел человек: %+v", got)
	}
}

// Правка ленты преподавателя ждёт следующей ленты с тем же ответом.
func TestTeacherFeedChangeWaitsForRecheck(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]
	if err := db.SaveUser(ctx, User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	db.SetChangeConfirm(ChangeConfirm{After: 20 * time.Minute, LossAfter: time.Hour})
	feed := func(classroom string, at int) {
		t.Helper()
		staff := []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}
		parts := []importdata.TeacherMonth{{AccountID: 501, Year: 2026, Month: 9, LessonTimes: testTimes,
			FetchedAt: nowFunc().Add(time.Duration(at) * time.Minute).UTC().Format(time.RFC3339),
			Lessons:   []importdata.Lesson{{ID: 1, Date: "2026-09-07", LessonTimeID: 1, Discipline: "Анатомия", Classroom: classroom, Staff: staff, GroupID: 232}}}}
		if _, err := db.SaveTeacherFeed(ctx, loboda, 2026, 9, parts); err != nil {
			t.Fatal(err)
		}
	}
	ready := func() int {
		t.Helper()
		items, err := db.TakeOutbox(ctx, "tg", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	feed("305", 0)
	feed("412", 26)
	if n := ready(); n != 0 {
		t.Fatalf("правка ленты ушла без проверки: %d", n)
	}
	feed("412", 52)
	if n := ready(); n != 1 {
		t.Fatalf("подтверждённая правка ленты: %d", n)
	}
}

// Без ленты расписание преподавателя собрано из групп, и правку
// подтверждает та группа, что её принесла, а не любая другая.
func TestTeacherGroupChangeIsConfirmedByItsGroup(t *testing.T) {
	db, ids := teacherFixture(t)
	ctx := context.Background()
	loboda := ids["Лобода Надежда Борисовна"]
	if err := db.SaveUser(ctx, User{Platform: "tg", ExtID: "t1", TeacherID: loboda}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	staff := func(id int64, name string) []importdata.Staff { return []importdata.Staff{{ID: id, Name: name}} }
	group232 := func(classroom string) importdata.MonthSchedule {
		return importdata.MonthSchedule{GroupID: 232, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{
			{ID: 1, Date: "2026-09-07", LessonTimeID: 1, Discipline: "Анатомия", Classroom: classroom, Staff: staff(501, "Лобода Н.Б.")},
			{ID: 2, Date: "2026-09-08", LessonTimeID: 1, Discipline: "Анатомия", Staff: staff(502, "Смирнов В.В.")},
			{ID: 3, Date: "2026-09-08", LessonTimeID: 1, Discipline: "Анатомия", Staff: staff(503, "Смирнова Г.О.")},
		}}
	}
	group39 := importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9, LessonTimes: testTimes, Lessons: []importdata.Lesson{
		{ID: 4, Date: "2026-09-09", LessonTimeID: 1, Discipline: "Анатомия", Staff: staff(501, "Лобода Н.Б.")},
		{ID: 5, Date: "2026-09-10", LessonTimeID: 1, Discipline: "Анатомия", Staff: staff(504, "Лапшина И.С.")},
	}}
	ready := func() int {
		t.Helper()
		items, err := db.TakeOutbox(ctx, "tg", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	for _, ms := range []importdata.MonthSchedule{group232("412"), group39} {
		if _, err := db.SaveMonth(ctx, ms); err != nil {
			t.Fatal(err)
		}
	}
	if len(teacherOutbox(t, db)) != 1 {
		t.Fatalf("новость преподавателю не поставлена: %+v", teacherOutbox(t, db))
	}
	if n := ready(); n != 0 {
		t.Fatalf("правку подтвердила чужая группа: %d", n)
	}
	if _, err := db.SaveMonth(ctx, group232("412")); err != nil {
		t.Fatal(err)
	}
	if n := ready(); n != 1 {
		t.Fatalf("правка не подтверждена своей группой: %d", n)
	}
}
