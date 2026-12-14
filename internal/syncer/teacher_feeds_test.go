package syncer

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// memorySource — источник в памяти, который умеет или не умеет ленты
// преподавателей, и помнит, о чём его спрашивали.
type memorySource struct {
	mu       sync.Mutex
	feeds    bool
	broken   map[int64]bool
	lessons  map[int64][]importdata.Lesson
	months   []int64
	accounts []int64
}

func (m *memorySource) GroupTree(context.Context) (importdata.GroupTree, error) {
	return importdata.GroupTree{}, nil
}
func (m *memorySource) Month(_ context.Context, group int64, year, month int) (importdata.MonthSchedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.months = append(m.months, group)
	return importdata.MonthSchedule{GroupID: group, Year: year, Month: month, Lessons: m.lessons[group],
		LessonTimes: []importdata.LessonTime{{ID: 1, MinuteFrom: 510, MinuteTo: 605, Label: "08:30 - 10:05"}}}, nil
}
func (m *memorySource) HasStaffDirectory(context.Context) (bool, error) { return false, nil }
func (m *memorySource) StaffDirectory(context.Context) (importdata.StaffDirectory, error) {
	return importdata.StaffDirectory{}, nil
}
func (m *memorySource) HasTeacherSchedule(context.Context) (bool, error) { return m.feeds, nil }
func (m *memorySource) TeacherMonth(_ context.Context, account int64, year, month int) (importdata.TeacherMonth, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts = append(m.accounts, account)
	if m.broken[account] {
		return importdata.TeacherMonth{}, errors.New("источник недоступен")
	}
	return importdata.TeacherMonth{AccountID: account, Year: year, Month: month, FetchedAt: time.Now().UTC().Format(time.RFC3339),
		LessonTimes: []importdata.LessonTime{{ID: 1, MinuteFrom: 510, MinuteTo: 605, Label: "08:30 - 10:05"}},
		Lessons: []importdata.Lesson{{ID: 900 + account, Date: time.Now().UTC().Format("2006-01-02"), LessonTimeID: 1, Discipline: "Из ленты",
			Staff: []importdata.Staff{{ID: account, Name: "Лобода Н.Б."}}}}}, nil
}

// Горячим становится сам преподаватель, а не его группы: если источник
// отдаёт ленту, горячий проход спрашивает её по каждой учётной записи и
// обходит только группы студентов. Не отдаёт — горячими становятся группы
// преподавателя, как раньше.
func TestHotSyncFollowsTeacherInsteadOfHisGroups(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{Groups: []importdata.Group{
		{ID: 232, Name: "ГР-12", Active: true}, {ID: 39, Name: "ГР-22", Active: true},
	}}); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Format("2006-01-02")
	teacherLesson := []importdata.Lesson{{ID: 1, Date: today, LessonTimeID: 1, Discipline: "Анатомия",
		Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}, {ID: 502, Name: "Лобода Н.Б."}}}}
	src := &memorySource{feeds: true, lessons: map[int64][]importdata.Lesson{39: teacherLesson}}
	s := New(src, db, Options{Location: time.UTC, MonthTimeout: 10 * time.Second}, testLog())
	if err := s.SyncMonth(ctx, 39, time.Now().UTC().Year(), int(time.Now().UTC().Month())); err != nil {
		t.Fatal(err)
	}
	// Две учётные записи одного человека — одна карточка.
	if err := db.SaveStaffDirectory(ctx, importdata.StaffDirectory{Staff: []importdata.StaffDetails{
		{ID: 501, Identity: "loboda", Name: "Лобода Н.Б.", FullName: "Лобода Надежда Борисовна"},
		{ID: 502, Identity: "loboda", Name: "Лобода Н.Б.", FullName: "Лобода Надежда Борисовна"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	found, err := db.FindTeachers(ctx, "лобода", "2000-01-01", "2100-01-01", 1)
	if err != nil || len(found) != 1 {
		t.Fatalf("преподаватель: %+v %v", found, err)
	}
	teacher := found[0].ID
	for _, u := range []store.User{
		{Platform: "tg", ExtID: "student", GroupID: 232},
		{Platform: "tg", ExtID: "teacher", TeacherID: teacher},
	} {
		if err := db.SaveUser(ctx, u.WithDefaults(180)); err != nil {
			t.Fatal(err)
		}
	}

	src.months, src.accounts = nil, nil
	if err := s.HotSync(ctx); err != nil {
		t.Fatal(err)
	}
	sort.Slice(src.accounts, func(i, j int) bool { return src.accounts[i] < src.accounts[j] })
	if !slices.Equal(src.months, []int64{232}) || !slices.Equal(src.accounts, []int64{501, 502}) {
		t.Fatalf("с лентами: группы %v, учётные записи %v", src.months, src.accounts)
	}
	ls, err := db.TeacherLessons(ctx, teacher, today, today)
	if err != nil || len(ls) != 2 || ls[0].Discipline != "Из ленты" {
		t.Fatalf("лента обеих учётных записей не записана: %+v %v", ls, err)
	}

	// Одна учётная запись не ответила — месяц не записывается вовсе:
	// половина ленты объявила бы пары второй половины отменёнными.
	src.broken = map[int64]bool{502: true}
	src.lessons = map[int64][]importdata.Lesson{}
	before, _ := db.TeacherLessons(ctx, teacher, today, today)
	if err := s.HotSync(ctx); err == nil {
		t.Fatal("ошибка учётной записи потерялась")
	}
	after, _ := db.TeacherLessons(ctx, teacher, today, today)
	if len(after) != len(before) {
		t.Fatalf("неполная лента записана: было %d, стало %d", len(before), len(after))
	}

	// Источник лент не умеет — горячими становятся группы преподавателя.
	src.feeds, src.broken, src.months, src.accounts = false, nil, nil, nil
	if err := s.HotSync(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(src.months, []int64{39, 232}) || len(src.accounts) != 0 {
		t.Fatalf("без лент: группы %v, учётные записи %v", src.months, src.accounts)
	}
}
