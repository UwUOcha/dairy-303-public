package store

import (
	"context"
	"errors"
	"testing"
)

// Объявление получают все, кого бот может достать, — и выключившие
// уведомления, и не выбравшие группу; заблокировавшие бота — нет. И только
// один раз: повтор с тем же ключом ничего не ставит, даже когда первая волна
// уже доставлена и ушла из очереди.
func TestAnnouncementReachesEveryoneOnce(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	for _, u := range []User{
		User{Platform: "tg", ExtID: "on", GroupID: 232}.WithDefaults(180),
		{Platform: "tg", ExtID: "off", GroupID: 232, Notify: false},
		{Platform: "vk", ExtID: "new"},
		User{Platform: "tg", ExtID: "gone", GroupID: 232}.WithDefaults(180),
	} {
		if err := db.SaveUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DisableNotify(ctx, "tg", "gone"); err != nil {
		t.Fatal(err)
	}

	n, err := db.EnqueueAnnouncement(ctx, "teachers-2026-10", "<b>Обновление</b>")
	if err != nil || n != 3 {
		t.Fatalf("поставлено %d, ошибка %v; ожидалось 3", n, err)
	}
	var got []string
	rows, err := db.r.Query(`SELECT platform || ':' || ext_id FROM outbox WHERE kind = ? ORDER BY 1`, OutboxAnnouncement)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		got = append(got, s)
	}
	rows.Close()
	if len(got) != 3 || got[0] != "tg:off" || got[1] != "tg:on" || got[2] != "vk:new" {
		t.Fatalf("адресаты: %v", got)
	}

	if _, err := db.w.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	if n, err := db.EnqueueAnnouncement(ctx, "teachers-2026-10", "<b>Обновление</b>"); !errors.Is(err, ErrAnnounced) || n != 0 {
		t.Fatalf("повтор: %d %v", n, err)
	}
	var left int
	if err := db.r.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("повтор поставил в очередь %d", left)
	}
}
