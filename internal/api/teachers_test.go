package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/schedule"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

func TestTeacherWeekDeduplicatesFlowsAndReportsCoverage(t *testing.T) {
	srv, db, sync := testServer(t)
	ctx := context.Background()
	err := db.SaveGroupTree(ctx, importdata.GroupTree{Departments: []importdata.Department{{ID: 10, Name: "Институт"}},
		Groups: []importdata.Group{{ID: 39, Name: "ГР-22", DepartmentID: 10, Active: true}, {ID: 40, Name: "ГР-23", DepartmentID: 10, Active: true}, {ID: 41, Name: "ГР-24", DepartmentID: 10, Active: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range []int64{39, 40} {
		_, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: group, Year: 2026, Month: 9,
			LessonTimes: []importdata.LessonTime{{ID: 1, MinuteFrom: 510, MinuteTo: 605, Label: "08:30 – 10:05"}},
			Lessons: []importdata.Lesson{{ID: 10, Date: "2026-09-07", LessonTimeID: 1, Discipline: "Анатомия", Audience: importdata.AudienceFlow,
				AudienceLabel: "Поток (ГР-22, ГР-23)", Staff: []importdata.Staff{{Name: "Соколова Елена"}, {Name: "Морозов Дмитрий"}}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	var search struct {
		Teachers []store.Teacher `json:"teachers"`
	}
	if code := get(t, srv, PathTeachers, "q=СОКОЛОВА&date=2026-09-07", &search); code != 200 || len(search.Teachers) != 1 {
		t.Fatalf("search: %d %+v", code, search)
	}
	var week TeacherWeekResponse
	if code := get(t, srv, PathTeacherWeek, "teacher=1&monday=2026-09-09", &week); code != 200 {
		t.Fatalf("week: %d", code)
	}
	if week.Week.Monday != "2026-09-07" {
		t.Fatalf("week not normalized: %+v", week.Week)
	}
	var count int
	for _, d := range week.Week.Days {
		for _, l := range d.Items {
			count++
			if len(l.Staff) != 2 || l.Staff[0] != "Соколова Елена" {
				t.Fatalf("staff order: %+v", l.Staff)
			}
		}
	}
	if count != 1 {
		t.Fatalf("flow duplicated: %d", count)
	}
	if len(week.Profile.Subjects) != 1 || week.Profile.Subjects[0].Lessons != 1 || len(week.Profile.Subjects[0].Groups) != 2 {
		t.Fatalf("profile duplicates flow or drops its groups: %+v", week.Profile)
	}
	if !week.Profile.Missing || week.Profile.Loaded != 2 || week.Profile.Expected != 15 || week.Profile.From != "2026-09-01" || week.Profile.To != "2027-01-31" {
		t.Fatalf("half-year coverage must be independent of week coverage: %+v", week.Profile)
	}
	if len(week.Week.Days[0].Items[0].Groups) != 2 {
		t.Fatalf("flow groups missing: %+v", week.Week.Days[0].Items)
	}
	if !week.Missing || week.Loaded != 2 || week.Expected != 3 || week.FetchedAt.IsZero() {
		t.Fatalf("coverage: %+v", week)
	}
	if sync.ensured != 0 {
		t.Fatal("teacher browsing must not fetch every group")
	}
	if code := get(t, srv, PathTeacherWeek, "teacher=999&monday=2026-09-07", nil); code != http.StatusNotFound {
		t.Fatalf("missing teacher: %d", code)
	}
	if code := get(t, srv, PathTeacherWeek, "teacher=1&monday=wrong", nil); code != http.StatusBadRequest {
		t.Fatalf("bad date: %d", code)
	}
}

func TestPublicSubgroupsRejectsUnknownGroupBeforeCatchUp(t *testing.T) {
	srv, _, sync := testServer(t)
	if code := get(t, srv, PathSubgroups, "group=999999", nil); code != http.StatusNotFound {
		t.Fatalf("unknown group: %d", code)
	}
	if sync.ensured != 0 {
		t.Fatal("unknown group reached upstream catch-up")
	}
	if code := get(t, srv, PathSubgroups, "group=39", nil); code != http.StatusOK {
		t.Fatalf("known group: %d", code)
	}
	if sync.ensured != 1 {
		t.Fatal("subgroups must use freshness-aware EnsureRange")
	}
}

func TestTeacherWeekUsesSubgroupCatalogName(t *testing.T) {
	srv, db, _ := testServer(t)
	ctx := context.Background()
	if err := db.SaveSubgroups(ctx, 39, []importdata.Subgroup{{ID: 334, Name: "ГР-22/1"}}); err != nil {
		t.Fatal(err)
	}
	_, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9,
		Lessons: []importdata.Lesson{{ID: 200, Date: "2026-09-07", Discipline: "Анатомия",
			Audience: importdata.AudienceSubgroup, SubgroupID: 334, AudienceLabel: "ГР-22",
			Staff: []importdata.Staff{{ID: 701, Name: "Соколова Елена"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var week TeacherWeekResponse
	if code := get(t, srv, PathTeacherWeek, "teacher=1&monday=2026-09-07", &week); code != 200 {
		t.Fatalf("week: %d", code)
	}
	var count int
	for _, day := range week.Week.Days {
		for _, lesson := range day.Items {
			count++
			if lesson.SubgroupID != 334 || lesson.AudienceLabel != "ГР-22/1" {
				t.Fatalf("wrong subgroup: %+v", lesson)
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected one lesson, got %d", count)
	}
}

func TestTeachersSearchAndProfileStayWithinPeriodAndActiveGroups(t *testing.T) {
	srv, db, sync := testServer(t)
	ctx := context.Background()
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{Groups: []importdata.Group{
		{ID: 39, Name: "Группа А", Active: true}, {ID: 40, Name: "Группа Б", Active: true}, {ID: 41, Name: "Архив", Active: false},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		group   int64
		month   int
		lessons []importdata.Lesson
	}{
		{39, 9, []importdata.Lesson{
			{ID: 1, Date: "2026-09-07", Discipline: "Анатомия", ClassType: "Лек", Staff: []importdata.Staff{{ID: 701, Name: "Соколова Елена"}}},
			{ID: 2, Date: "2026-09-08", Discipline: "Окно", IsEmpty: true, Staff: []importdata.Staff{{ID: 701, Name: "Соколова Елена"}}},
		}},
		{40, 10, []importdata.Lesson{{ID: 3, Date: "2026-10-05", Discipline: "Биохимия", ClassType: "Пр", Staff: []importdata.Staff{{ID: 701, Name: "Соколова Елена"}}}}},
		{39, 2, []importdata.Lesson{{ID: 4, Date: "2026-02-02", Discipline: "Прошлый предмет", Staff: []importdata.Staff{{ID: 701, Name: "Соколова Елена"}}}}},
		{41, 9, []importdata.Lesson{{ID: 5, Date: "2026-09-07", Discipline: "Архивный предмет", Staff: []importdata.Staff{{Name: "Архивный преподаватель"}}}}},
	} {
		if _, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: fixture.group, Year: 2026, Month: fixture.month, Lessons: fixture.lessons}); err != nil {
			t.Fatal(err)
		}
	}
	var result struct {
		Teachers []store.Teacher `json:"teachers"`
	}
	for _, tc := range []struct {
		q, group string
		want     int
	}{
		{"БИОХИМИЯ", "", 1}, {"биохимия", "39", 0}, {"анатомия", "39", 1}, {"прошлый", "", 0}, {"архив", "", 0}, {"окно", "", 0},
	} {
		params := url.Values{"date": {"2026-09-07"}, "q": {tc.q}}
		if tc.group != "" {
			params.Set("group", tc.group)
		}
		if code := get(t, srv, PathTeachers, params.Encode(), &result); code != 200 || len(result.Teachers) != tc.want {
			t.Fatalf("search %+v: %d %+v", tc, code, result)
		}
	}
	if code := get(t, srv, PathTeachers, "date=2026-09-07&q="+url.QueryEscape("соколова"), &result); code != 200 || len(result.Teachers) != 1 {
		t.Fatalf("name search: %d %+v", code, result)
	}
	if !reflect.DeepEqual(result.Teachers[0].Subjects, []string{"Анатомия", "Биохимия"}) {
		t.Fatalf("subjects: %+v", result)
	}
	var profile TeacherWeekResponse
	if code := get(t, srv, PathTeacherWeek, "teacher=1&monday=2026-09-14", &profile); code != 200 {
		t.Fatal(code)
	}
	if !profile.Week.Empty() || len(profile.Profile.Subjects) != 2 {
		t.Fatalf("empty week must retain half-year subjects: %+v", profile)
	}
	for _, path := range []string{PathTeachers, PathTeacherWeek} {
		params := "date=wrong"
		if path == PathTeacherWeek {
			params = "teacher=1&monday=wrong"
		}
		if code := get(t, srv, path, params, nil); code != 400 {
			t.Fatalf("invalid date: %d", code)
		}
	}
	if code := get(t, srv, PathTeachers, "group=oops", nil); code != 400 {
		t.Fatalf("invalid group: %d", code)
	}
	if sync.ensured != 0 {
		t.Fatal("teacher catalog must not fetch all groups upstream")
	}
}

func TestTeacherSearchRanksExactSurnameAndKeepsGroupContext(t *testing.T) {
	srv, db, _ := testServer(t)
	_, err := db.SaveMonth(context.Background(), importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9,
		Lessons: []importdata.Lesson{{ID: 81, Date: "2026-09-07", Discipline: "Физиология", Staff: []importdata.Staff{{Name: "Романов А.В."}, {Name: "Романова А.Н."}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Teachers []store.Teacher `json:"teachers"`
	}
	if code := get(t, srv, PathTeachers, "date=2026-09-07&q="+url.QueryEscape("Романова"), &out); code != 200 {
		t.Fatal(code)
	}
	if len(out.Teachers) != 2 || out.Teachers[0].Name != "Романова А.Н." {
		t.Fatalf("wrong order: %+v", out)
	}
	if len(out.Teachers[0].Groups) != 1 || out.Teachers[0].Groups[0] != "ГР-22" {
		t.Fatalf("missing group context: %+v", out)
	}
}

func TestTeacherDirectoryMetadataAndHomonyms(t *testing.T) {
	srv, db, sync := testServer(t)
	ctx := context.Background()
	directory := importdata.StaffDirectory{Staff: []importdata.StaffDetails{
		{ID: 65, Name: "Смирнов В.В.", FullName: "Смирнов Владимир Владимирович", Degree: "к.п.н.", Departments: []string{"Кафедра информатики"}},
		{ID: 709, Name: "Смирнов В.В.", FullName: "Смирнов Виктор Валерьевич"},
	}}
	if err := db.SaveStaffDirectory(ctx, directory, time.Now()); err != nil {
		t.Fatal(err)
	}
	m := importdata.MonthSchedule{GroupID: 39, Year: 2026, Month: 9}
	for i, p := range directory.Staff {
		m.Lessons = append(m.Lessons, importdata.Lesson{ID: int64(i + 10), Date: "2026-09-07", Discipline: []string{"Большие данные", "Медицина"}[i], Staff: []importdata.Staff{{ID: p.ID, Name: p.Name}}})
	}
	if _, err := db.SaveMonth(ctx, m); err != nil {
		t.Fatal(err)
	}
	var search struct {
		Teachers []store.Teacher `json:"teachers"`
	}
	if code := get(t, srv, PathTeachers, "q=Смирнов&date=2026-09-07", &search); code != 200 || len(search.Teachers) != 2 {
		t.Fatalf("homonyms: %d %+v", code, search)
	}
	if code := get(t, srv, PathTeachers, "q=Владимир&date=2026-09-07", &search); code != 200 || len(search.Teachers) != 1 {
		t.Fatalf("full name search: %d %+v", code, search)
	}
	var week TeacherWeekResponse
	if code := get(t, srv, PathTeacherWeek, fmt.Sprintf("teacher=%d&monday=2026-09-07", search.Teachers[0].ID), &week); code != 200 {
		t.Fatalf("profile: %d", code)
	}
	if week.Teacher.FullName != directory.Staff[0].FullName || week.Teacher.Degree != "к.п.н." || len(week.Teacher.Departments) != 1 || len(week.Profile.Subjects) != 1 || week.Profile.Subjects[0].Name != "Большие данные" {
		t.Fatalf("profile contaminated or missing metadata: %+v", week)
	}
	if sync.ensured != 0 {
		t.Fatal("teacher profile downloaded schedule")
	}
}

// Бот рисует расписание преподавателя теми же экранами, что и расписание
// группы, поэтому ручки дня, недели, «сейчас» и ближайшей пары понимают
// teacher вместо group. Ходить к вузу за расписанием преподавателя они не
// должны: для этого пришлось бы перекачать все группы.
func TestTeacherScopeServesBotScreens(t *testing.T) {
	srv, db, sync := testServer(t)
	ctx := context.Background()
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{Departments: []importdata.Department{{ID: 10, Name: "Институт"}},
		Groups: []importdata.Group{{ID: 39, Name: "ГР-22", DepartmentID: 10, Active: true}, {ID: 40, Name: "ГР-23", DepartmentID: 10, Active: true}}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	date := now.Format("2006-01-02")
	times := []importdata.LessonTime{{ID: 1, MinuteFrom: 0, MinuteTo: 1, Label: "00:00 – 00:01"}}
	for _, group := range []int64{39, 40} {
		lessons := []importdata.Lesson{{ID: 10, Date: date, LessonTimeID: 1, Discipline: "Анатомия", Audience: importdata.AudienceFlow,
			Staff: []importdata.Staff{{ID: 77, Name: "Соколова Е.А."}}}}
		if group == 40 {
			lessons = append(lessons, importdata.Lesson{ID: 11, Date: date, LessonTimeID: 1, Discipline: "Химия",
				Staff: []importdata.Staff{{ID: 78, Name: "Морозов Д.И."}}})
		}
		if _, err := db.SaveMonth(ctx, importdata.MonthSchedule{GroupID: group, Year: now.Year(), Month: int(now.Month()),
			LessonTimes: times, Lessons: lessons}); err != nil {
			t.Fatal(err)
		}
	}

	var found TeachersResponse
	if code := get(t, srv, PathTeacherFind, "q="+url.QueryEscape("соколова е"), &found); code != 200 || len(found.Teachers) != 1 {
		t.Fatalf("поиск по фамилии: %d %+v", code, found)
	}
	id := found.Teachers[0].ID
	for _, q := range []string{"ГР-22", "Анатомия", "Морозова"} {
		if code := get(t, srv, PathTeacherFind, "q="+url.QueryEscape(q), &found); code != 200 || len(found.Teachers) != 0 {
			t.Errorf("%q нашёл преподавателей: %+v", q, found)
		}
	}

	teacher := fmt.Sprintf("teacher=%d", id)
	var day DayResponse
	if code := get(t, srv, PathDay, teacher, &day); code != 200 {
		t.Fatalf("день: %d", code)
	}
	if day.Teacher == nil || day.Teacher.ID != id || day.Group.ID != 0 {
		t.Fatalf("шапка дня: %+v", day.Context)
	}
	if len(day.Day.Items) != 1 || day.Day.Items[0].Discipline != "Анатомия" || len(day.Day.Items[0].Groups) != 2 {
		t.Fatalf("поток должен прийти один раз и с обеими группами: %+v", day.Day.Items)
	}
	if day.Missing || day.Stale || day.FetchedAt.IsZero() {
		t.Errorf("свежесть дня: %+v", day.Freshness)
	}
	var week WeekResponse
	if code := get(t, srv, PathWeek, teacher, &week); code != 200 || week.Teacher == nil || week.Week.Empty() {
		t.Fatalf("неделя: %d %+v", code, week.Context)
	}
	var current NowResponse
	if code := get(t, srv, PathNow, teacher, &current); code != 200 || current.Teacher == nil {
		t.Fatalf("сейчас: %d", code)
	}
	var next NextLessonResponse
	if code := get(t, srv, PathNextLesson, teacher+"&from=tomorrow", &next); code != 200 || next.Teacher == nil || next.Lesson != nil {
		t.Fatalf("следующий учебный день: %d %+v", code, next)
	}
	for _, path := range []string{PathDay, PathWeek, PathNow, PathNextLesson} {
		if code := get(t, srv, path, "teacher=999999", nil); code != http.StatusNotFound {
			t.Errorf("%s: неизвестный преподаватель: %d", path, code)
		}
	}
	if sync.ensured != 0 {
		t.Errorf("расписание преподавателя сходило к вузу %d раз", sync.ensured)
	}

	if err := db.SaveUser(ctx, store.User{Platform: "tg", ExtID: "1", TeacherID: id}.WithDefaults(0)); err != nil {
		t.Fatal(err)
	}
	var user UserResponse
	if code := get(t, srv, PathUserGet, "platform=tg&ext_id=1", &user); code != 200 || user.Teacher == nil || user.Teacher.ID != id || user.Group != nil {
		t.Fatalf("пользователь-преподаватель: %d %+v", code, user)
	}
}

// Ручка объявления принимает только POST с ключом и текстом и рассылает по
// ключу один раз.
func TestAnnounceIsValidatedAndOneOff(t *testing.T) {
	srv, db, _ := testServer(t)
	if err := db.SaveUser(context.Background(), store.User{Platform: "tg", ExtID: "1", GroupID: 39}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	post := func(body string) (int, AnnounceResponse) {
		t.Helper()
		resp, err := http.Post(srv.URL+PathAnnounce, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out AnnounceResponse
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code := get(t, srv, PathAnnounce, "", nil); code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", code)
	}
	for _, body := range []string{`{"key":"","text":"x"}`, `{"key":"Bad Key","text":"x"}`, `{"key":"ok","text":"  "}`,
		`{"key":"ok","text":"` + strings.Repeat("я", maxAnnouncement+1) + `"}`} {
		if code, _ := post(body); code != http.StatusBadRequest {
			t.Errorf("%.40s…: %d", body, code)
		}
	}
	if code, out := post(`{"key":"teachers-2026-10","text":"<b>Обновление</b>"}`); code != 200 || out.Queued != 1 || out.Already {
		t.Fatalf("первая рассылка: %d %+v", code, out)
	}
	if code, out := post(`{"key":"teachers-2026-10","text":"<b>Обновление</b>"}`); code != 200 || out.Queued != 0 || !out.Already {
		t.Fatalf("повтор: %d %+v", code, out)
	}
}

// «Сегодня» для бота — date=home: сегодняшний день, а в выходной без пар —
// ближайший учебный. Поле home говорит боту, какой это день. Часы стоят в
// воскресенье 21 сентября 2025, и в нём есть только отметка неучебного дня:
// пару она не заменяет и «Сегодня» на воскресенье не держит.
func TestHomeDayWord(t *testing.T) {
	srv, db, _ := testServerAt(t, schedule.FixedClock(time.Date(2025, 9, 21, 12, 0, 0, 0, time.UTC)))
	ms := importdata.MonthSchedule{GroupID: 39, Year: 2025, Month: 9,
		LessonTimes: []importdata.LessonTime{{ID: 1, MinuteFrom: 600, MinuteTo: 690}},
		Lessons: []importdata.Lesson{{ID: 1, GroupID: 39, Date: "2025-09-21", LessonTimeID: 1,
			Discipline: "Неучебный день", NonStudy: true}}}
	if _, err := db.SaveMonth(context.Background(), ms); err != nil {
		t.Fatal(err)
	}

	var day DayResponse
	if code := get(t, srv, PathDay, "group=39&date=home", &day); code != 200 {
		t.Fatalf("home: %d", code)
	}
	if day.Today != "2025-09-21" || day.Day.Date != "2025-09-22" || day.Home != "2025-09-22" {
		t.Fatalf("home = %s (поле %s) при сегодня %s, ожидался понедельник 2025-09-22", day.Day.Date, day.Home, day.Today)
	}
	if code := get(t, srv, PathDay, "group=39&date=today", &day); code != 200 || day.Day.Date != "2025-09-21" || day.Home != "2025-09-22" {
		t.Fatalf("today не должен сдвигаться: %d %s", code, day.Day.Date)
	}
	if code := get(t, srv, PathDay, "group=999999&date=home", nil); code != http.StatusNotFound {
		t.Fatalf("неизвестная группа: %d", code)
	}

	// Неделя домашнего дня: в воскресенье — следующая.
	var week WeekResponse
	if code := get(t, srv, PathWeek, "group=39&monday=home", &week); code != 200 {
		t.Fatalf("неделя home: %d", code)
	}
	if week.Week.Monday != "2025-09-22" || week.HomeMonday != "2025-09-22" {
		t.Fatalf("неделя home = %s (поле %s), ожидалось 2025-09-22", week.Week.Monday, week.HomeMonday)
	}
	if code := get(t, srv, PathWeek, "group=39", &week); code != 200 || week.Week.Monday != "2025-09-15" || week.ThisMonday != "2025-09-15" {
		t.Fatalf("неделя без даты должна остаться календарной: %d %s/%s", code, week.Week.Monday, week.ThisMonday)
	}
	if code := get(t, srv, PathWeek, "group=39&monday=wrong", nil); code != http.StatusBadRequest {
		t.Fatalf("кривая дата: %d", code)
	}
}
