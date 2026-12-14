package providerclient_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/providerclient"
	"github.com/UwUOcha/dairy-303-public/internal/store"
	"github.com/UwUOcha/dairy-303-public/internal/syncer"
	"github.com/UwUOcha/dairy-303-public/pkg/provider"
)

// teacherFixture — тот же адаптер, что и fixture, но с лентой преподавателя.
type teacherFixture struct {
	*fixture
	asked []string
}

func (f *teacherFixture) Info(ctx context.Context) (provider.Info, error) {
	i, e := f.fixture.Info(ctx)
	i.TeacherSchedule = true
	return i, e
}
func (f *teacherFixture) TeacherSchedule(_ context.Context, teacher, from, to string) (provider.TeacherSnapshot, error) {
	f.asked = append(f.asked, teacher)
	return provider.TeacherSnapshot{TeacherID: teacher, From: from, To: to, Complete: true, Status: "published", FetchedAt: f.fetched,
		Slots: []provider.TimeSlot{{ID: "slot-1", Start: f.start, End: "11:20", Number: 1}},
		Lessons: []provider.Lesson{
			// Та же пара, что пришла лентой группы: id должен совпасть.
			{ID: "alpha:" + from, Date: from, Start: f.start, End: "11:20", SlotID: "slot-1", Subject: "Algorithms", AnchorGroupID: "alpha", Teachers: []provider.Teacher{{ID: teacher, Name: "Same Person"}}},
			// Пара подгруппы чужой группы без якоря.
			{ID: "beta:lab:" + from, Date: from, Subject: "Lab", Audience: "subgroup", SubgroupID: "beta:sub", Teachers: []provider.Teacher{{ID: teacher, Name: "Same Person"}}},
		}}, nil
}

// Лента преподавателя сопоставляется теми же внешними ID, что и ленты групп:
// общая пара получает тот же внутренний id, и ядро достраивает по нему её
// группы. Учётная запись спрашивается по своему внешнему ID.
func TestTeacherMonthSharesIdentitiesWithGroupFeeds(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(ctx, filepath.Join(t.TempDir(), "core.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	f := &teacherFixture{fixture: &fixture{source: "independent", complete: true, start: "09:10", fetched: time.Now().UTC().Format(time.RFC3339)}}
	server := httptest.NewServer(provider.Handler(f, ""))
	defer server.Close()
	c, e := providerclient.New(server.URL, "", db, false, "UTC")
	if e != nil {
		t.Fatal(e)
	}
	s := syncer.New(c, db, syncer.Options{Location: time.UTC}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if e = s.SyncGroupTree(ctx); e != nil {
		t.Fatal(e)
	}
	y, m, from, _ := period()
	ids, e := db.ProviderIDs(ctx, "independent", []store.ProviderIdentity{{Kind: "group", External: "alpha"}}, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SyncMonth(ctx, ids[store.ProviderIdentity{Kind: "group", External: "alpha"}], y, m); e != nil {
		t.Fatal(e)
	}
	keys := []store.ProviderIdentity{{Kind: "teacher", External: "person:1"}, {Kind: "lesson", External: "alpha:" + from}, {Kind: "group", External: "alpha"}}
	ids, e = db.ProviderIDs(ctx, "independent", keys, false)
	if e != nil {
		t.Fatal(e)
	}

	if ok, e := c.HasTeacherSchedule(ctx); e != nil || !ok {
		t.Fatalf("возможность: %v %v", ok, e)
	}
	got, e := c.TeacherMonth(ctx, ids[keys[0]], y, m)
	if e != nil {
		t.Fatal(e)
	}
	if len(f.asked) != 1 || f.asked[0] != "person:1" {
		t.Fatalf("учётная запись спрошена по %v", f.asked)
	}
	if got.AccountID != ids[keys[0]] || got.Year != y || got.Month != m || len(got.Lessons) != 2 {
		t.Fatalf("лента: %+v", got)
	}
	if got.Lessons[0].ID != ids[keys[1]] || got.Lessons[0].GroupID != ids[keys[2]] || got.Lessons[0].LessonTimeID == 0 {
		t.Errorf("общая пара получила другие ID: %+v, ожидались %v", got.Lessons[0], ids)
	}
	if got.Lessons[1].SubgroupID == 0 || got.Lessons[1].GroupID != 0 {
		t.Errorf("пара подгруппы: %+v", got.Lessons[1])
	}
}
