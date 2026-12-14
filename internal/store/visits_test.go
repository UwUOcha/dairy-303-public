package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
)

// Один человек — одна единица, сколько бы раз и с скольких браузеров он ни
// заходил, если хоть где-то вошёл через бота. Гости считаются по браузеру.
func TestWebVisitsCountPeopleNotLoads(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	loc := time.FixedZone("UTC+3", 3*3600)
	now := time.Date(2026, 10, 27, 23, 30, 0, 0, loc)
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	token := strings.Repeat("a", 43)
	if _, err := db.w.Exec(`INSERT INTO web_sessions VALUES('s1',?, 'tg','1','phone',0,?)`, webHash(token), now.Unix()+3600); err != nil {
		t.Fatal(err)
	}
	phone, laptop, guest, old := strings.Repeat("p", 32), strings.Repeat("l", 32), strings.Repeat("g", 32), strings.Repeat("o", 32)
	for _, v := range []struct {
		at      time.Time
		visitor string
		token   string
	}{
		// Ноутбук сначала заходил гостем, потом тот же человек вошёл на нём:
		// вчерашний визит склеивается с сегодняшним телефоном.
		{day(1), laptop, ""},
		{day(0), laptop, token},
		{day(0), phone, token},
		{day(0), phone, token},
		{day(2), guest, ""},
		{day(5), old, ""},
	} {
		if err := db.WebVisit(ctx, v.at, WebVisitRequest{Visitor: v.visitor, Token: v.token}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := db.Stats(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	v := st.Visits
	if v.Today != 1 || v.Active3d != 2 || v.Browsers3d != 3 || v.Active7d != 3 || v.Active30d != 3 {
		t.Fatalf("%+v", v)
	}
	if len(v.ByDay) != statsNewDays || v.ByDay[len(v.ByDay)-1] != (DayCount{Date: "2026-10-27", Count: 1}) ||
		v.ByDay[len(v.ByDay)-2] != (DayCount{Date: "2026-10-26", Count: 1}) || v.ByDay[0].Date != "2026-09-28" {
		t.Fatalf("%+v", v.ByDay)
	}

	// Старые отметки убираются при следующей записи.
	if err := db.WebVisit(ctx, now.AddDate(0, 0, WebVisitDays+1), WebVisitRequest{Visitor: guest}); err != nil {
		t.Fatal(err)
	}
	var visits, visitors int
	if err := db.r.QueryRow(`SELECT (SELECT COUNT(*) FROM web_visits), (SELECT COUNT(*) FROM web_visitors)`).Scan(&visits, &visitors); err != nil {
		t.Fatal(err)
	}
	if visits != 1 || visitors != 1 {
		t.Fatalf("visits=%d visitors=%d", visits, visitors)
	}

	for _, bad := range []string{"", "short", strings.Repeat("x", 65), strings.Repeat("я", 16), strings.Repeat("a", 15) + "/"} {
		if err := db.WebVisit(ctx, now, WebVisitRequest{Visitor: bad}); !errors.Is(err, ErrBadVisitor) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

// На открытом сайте вошедшим считается любой незаблокированный аккаунт, а не
// только участник списка допуска.
func TestStatsWebCountsEveryoneOnPublicSite(t *testing.T) {
	previous := profile.Current()
	defer profile.Set(previous)
	p := previous
	p.Access = "public"
	profile.Set(p)
	db := openTest(t)
	now := time.Unix(1800000000, 0)
	if _, err := db.w.Exec(`INSERT INTO web_sessions VALUES('1','1','tg','1','x',0,?),('2','2','vk','2','x',0,?),('3','3','tg','3','x',0,?)`,
		now.Unix()+10, now.Unix()+10, now.Unix()+10); err != nil {
		t.Fatal(err)
	}
	if _, err := db.w.Exec(`INSERT INTO web_blocked VALUES('tg','3',1)`); err != nil {
		t.Fatal(err)
	}
	st, err := db.Stats(context.Background(), now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.Web.SignedIn != 2 || st.Web.Telegram != 1 || st.Web.VK != 1 {
		t.Fatalf("%+v", st.Web)
	}
}
