package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
)

func noteSession(t *testing.T, call func(WebAuthRequest) WebAuthResponse, platform, extID string) string {
	t.Helper()
	b := WebSecret()
	s := call(WebAuthRequest{Op: "start", Platform: platform, Browser: b})
	issued := call(WebAuthRequest{Op: "issue", Platform: platform, ExtID: extID, Challenge: s.Challenge})
	out := call(WebAuthRequest{Op: "finish", Browser: b, Challenge: s.Challenge, Code: issued.Code})
	if out.Token == "" {
		t.Fatal(s, issued, out)
	}
	return out.Token
}

func TestNotesArePrivateToTheSessionOwner(t *testing.T) {
	db, call := authFixture(t)
	ctx := context.Background()
	notes := func(in NotesRequest) NotesResponse {
		t.Helper()
		out, err := db.Notes(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	alice := noteSession(t, call, "tg", "1")
	bob := noteSession(t, call, "vk", "2")

	saved := notes(NotesRequest{Op: "save", Token: alice, Date: "2026-09-07", LessonID: 10, MinuteFrom: 510,
		Discipline: "  Анатомия\n", Text: "  Принести халат\r\nи атлас\x00  "})
	if saved.Error != "" || saved.Note == nil || saved.Note.Text != "Принести халат\nи атлас" || saved.Note.Discipline != "Анатомия" {
		t.Fatalf("%+v", saved)
	}
	// Повторное сохранение правит ту же заметку, а не плодит вторую.
	notes(NotesRequest{Op: "save", Token: alice, Date: "2026-09-07", LessonID: 10, MinuteFrom: 510, Discipline: "Анатомия", Text: "Халат"})
	got := notes(NotesRequest{Op: "list", Token: alice, From: "2026-09-07", To: "2026-09-13"})
	if len(got.Notes) != 1 || got.Notes[0].Text != "Халат" || got.Notes[0].LessonID != 10 || got.Notes[0].MinuteFrom != 510 {
		t.Fatalf("%+v", got)
	}
	// Другой аккаунт той же установки чужих заметок не видит и удалить их
	// не может: владельца определяет сессия, а не параметры запроса.
	if other := notes(NotesRequest{Op: "list", Token: bob, From: "2026-09-07", To: "2026-09-13"}); len(other.Notes) != 0 {
		t.Fatalf("%+v", other)
	}
	notes(NotesRequest{Op: "delete", Token: bob, Date: "2026-09-07", LessonID: 10})
	if got := notes(NotesRequest{Op: "list", Token: alice, From: "2026-09-07", To: "2026-09-07"}); len(got.Notes) != 1 {
		t.Fatal("чужое удаление задело заметку")
	}
	// Без живой сессии нет ни чтения, ни записи.
	for _, token := range []string{"", "short", WebSecret()} {
		for _, in := range []NotesRequest{
			{Op: "list", Token: token, From: "2026-09-07", To: "2026-09-13"},
			{Op: "save", Token: token, Date: "2026-09-07", LessonID: 11, Text: "x"},
			{Op: "delete", Token: token, Date: "2026-09-07", LessonID: 10},
		} {
			if out := notes(in); out.Error != "unauthorized" {
				t.Fatalf("%+v → %+v", in, out)
			}
		}
	}
	// Пустой текст — то же удаление.
	notes(NotesRequest{Op: "save", Token: alice, Date: "2026-09-07", LessonID: 10, Text: " \n "})
	if got := notes(NotesRequest{Op: "list", Token: alice, From: "2026-09-01", To: "2026-09-30"}); len(got.Notes) != 0 {
		t.Fatalf("%+v", got)
	}
	// Исключённый из списка теряет доступ и к заметкам.
	notes(NotesRequest{Op: "save", Token: alice, Date: "2026-09-08", LessonID: 12, Text: "Зачёт"})
	call(WebAuthRequest{Op: "deny", Platform: "tg", ExtID: "1"})
	if out := notes(NotesRequest{Op: "list", Token: alice, From: "2026-09-08", To: "2026-09-08"}); out.Error != "unauthorized" {
		t.Fatalf("%+v", out)
	}
}

func TestNotesRejectMalformedAndOversizedInput(t *testing.T) {
	db, call := authFixture(t)
	ctx := context.Background()
	token := noteSession(t, call, "tg", "1")
	for _, in := range []NotesRequest{
		{Op: "save", Date: "2026-02-30", LessonID: 1, Text: "x"},
		{Op: "save", Date: "07.09.2026", LessonID: 1, Text: "x"},
		{Op: "save", Date: "2026-09-07", LessonID: 0, Text: "x"},
		{Op: "save", Date: "2026-09-07", LessonID: 1, MinuteFrom: 1440, Text: "x"},
		{Op: "save", Date: "2026-09-07", LessonID: 1, Text: "\xff"},
		{Op: "list", From: "2026-09-13", To: "2026-09-07"},
		{Op: "list", From: "2026-01-01", To: "2026-12-31"},
		{Op: "purge"},
	} {
		in.Token = token
		if out, err := db.Notes(ctx, in); err != nil || out.Error != "invalid" {
			t.Fatalf("%+v → %+v %v", in, out, err)
		}
	}
	long := NotesRequest{Op: "save", Token: token, Date: "2026-09-07", LessonID: 1, Text: strings.Repeat("я", NoteMaxText+1)}
	if out, _ := db.Notes(ctx, long); out.Error != "too_long" {
		t.Fatalf("%+v", out)
	}
	long.Text = strings.Repeat("я", NoteMaxText)
	if out, _ := db.Notes(ctx, long); out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestNotesLimitPerAccountStillAllowsEdits(t *testing.T) {
	db, call := authFixture(t)
	ctx := context.Background()
	token := noteSession(t, call, "tg", "1")
	// Заполняем лимит напрямую: тысячи вызовов ничего не добавили бы к проверке.
	if err := db.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
			INSERT INTO notes(platform,ext_id,date,lesson_id,text,updated_at) SELECT 'tg','1','2026-09-07',i,'x',0 FROM n`, NoteMaxPerUser)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out, _ := db.Notes(ctx, NotesRequest{Op: "save", Token: token, Date: "2026-09-08", LessonID: 1, Text: "новая"}); out.Error != "limit" {
		t.Fatalf("%+v", out)
	}
	if out, _ := db.Notes(ctx, NotesRequest{Op: "save", Token: token, Date: "2026-09-07", LessonID: 1, Text: "правка"}); out.Error != "" {
		t.Fatalf("%+v", out)
	}
	db.Notes(ctx, NotesRequest{Op: "delete", Token: token, Date: "2026-09-07", LessonID: 2})
	if out, _ := db.Notes(ctx, NotesRequest{Op: "save", Token: token, Date: "2026-09-08", LessonID: 1, Text: "новая"}); out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestNotesTableArrivesWithMigration(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	if _, err := db.w.Exec(`DROP TABLE notes; PRAGMA user_version = 17`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var v int
	db.w.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != schemaVersion {
		t.Fatal(v)
	}
	if _, err := db.w.Exec(`INSERT INTO notes(platform,ext_id,date,lesson_id,text,updated_at) VALUES('tg','1','2026-09-07',1,'x',0)`); err != nil {
		t.Fatal(err)
	}
}

// На открытом сайте войти может любой пользователь бота, а заметки на
// сервере хранятся только у участников списка: остальным сайт держит их в
// браузере и по отказу not_allowed понимает, что войти заново не поможет.
func TestPublicSiteLetsAnyoneInButKeepsNotesForTheList(t *testing.T) {
	previous := profile.Current()
	defer profile.Set(previous)
	p := previous
	p.Access = "public"
	profile.Set(p)
	db, call := authFixture(t)
	ctx := context.Background()
	stranger := noteSession(t, call, "tg", "777")
	member := noteSession(t, call, "tg", "1")
	if me := call(WebAuthRequest{Op: "session", Token: stranger}); me.Error != "" || me.Notes {
		t.Fatalf("%+v", me)
	}
	if me := call(WebAuthRequest{Op: "session", Token: member}); me.Error != "" || !me.Notes {
		t.Fatalf("%+v", me)
	}
	for _, in := range []NotesRequest{
		{Op: "list", Token: stranger, From: "2026-09-07", To: "2026-09-13"},
		{Op: "save", Token: stranger, Date: "2026-09-07", LessonID: 1, Text: "x"},
	} {
		if out, err := db.Notes(ctx, in); err != nil || out.Error != "not_allowed" {
			t.Fatalf("%s: %+v %v", in.Op, out, err)
		}
	}
	if out, _ := db.Notes(ctx, NotesRequest{Op: "save", Token: member, Date: "2026-09-07", LessonID: 1, Text: "x"}); out.Error != "" {
		t.Fatalf("%+v", out)
	}
	var stored int
	db.r.QueryRow(`SELECT count(*) FROM notes WHERE ext_id='777'`).Scan(&stored)
	if stored != 0 {
		t.Fatal("заметка постороннего попала в базу")
	}
	// Закрытая установка постороннего не пускает вовсе.
	p.Access = "allowlist"
	profile.Set(p)
	if me := call(WebAuthRequest{Op: "session", Token: stranger}); me.Error != "unauthorized" {
		t.Fatalf("%+v", me)
	}
}
