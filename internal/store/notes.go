package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
)

// Личные заметки к занятиям.
//
// Заметку видит только её автор: владелец определяется по сессии сайта здесь
// же, в ядре, а не по тому, что прислал webd. Поэтому в запросе нет ни
// платформы, ни ext_id — только токен, как у WebAuth.
//
// Заметка привязана к дню и к занятию. Идентификатор занятия выдаёт ядро, и
// при правке расписания он может смениться, поэтому рядом лежат время начала
// и название предмета: по ним сайт узнаёт пару после переимпорта, а если пары
// в дне больше нет, показывает заметку отдельно, а не теряет её молча.
const (
	// NoteMaxText — предел длины заметки в символах.
	NoteMaxText = 2000
	// NoteMaxPerUser — сколько заметок может хранить один аккаунт. Хватает на
	// заметку к каждой паре учебного года с запасом и не даёт одному
	// аккаунту раздуть базу.
	NoteMaxPerUser = 2000
	// NoteMaxRangeDays — самый длинный диапазон дат в одном запросе списка.
	NoteMaxRangeDays  = 62
	noteMaxDiscipline = 200
)

const notesSchema = `
CREATE TABLE IF NOT EXISTS notes (
  platform    TEXT    NOT NULL,
  ext_id      TEXT    NOT NULL,
  date        TEXT    NOT NULL,
  lesson_id   INTEGER NOT NULL,
  minute_from INTEGER NOT NULL DEFAULT 0,
  discipline  TEXT    NOT NULL DEFAULT '',
  text        TEXT    NOT NULL,
  updated_at  INTEGER NOT NULL,
  PRIMARY KEY (platform, ext_id, date, lesson_id)
);
`

// Note — заметка к занятию в ответе.
type Note struct {
	Date       string `json:"date"`
	LessonID   int64  `json:"lesson_id"`
	MinuteFrom int    `json:"minute_from"`
	Discipline string `json:"discipline"`
	Text       string `json:"text"`
	UpdatedAt  int64  `json:"updated_at"`
}

// NotesRequest — запрос к заметкам владельца сессии Token.
//
// Op: "list" (From..To включительно), "save" (пустой Text удаляет заметку)
// и "delete".
type NotesRequest struct {
	Op         string `json:"op"`
	Token      string `json:"token"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Date       string `json:"date,omitempty"`
	LessonID   int64  `json:"lesson_id,omitempty"`
	MinuteFrom int    `json:"minute_from,omitempty"`
	Discipline string `json:"discipline,omitempty"`
	Text       string `json:"text,omitempty"`
}

// NotesResponse — результат. Error, как и у WebAuth, — отказ по существу
// запроса: "unauthorized", "not_allowed", "invalid", "too_long" или "limit".
type NotesResponse struct {
	Error string `json:"error,omitempty"`
	Notes []Note `json:"notes,omitempty"`
	Note  *Note  `json:"note,omitempty"`
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// webOwner находит владельца живой сессии сайта. Хранить заметки на сервере
// можно только участникам списка допуска и администраторам — и в открытом
// режиме, где войти может каждый: заметки — личные данные, и круг тех, чьи
// данные лежат в базе, задаётся явно. Причина отказа: "unauthorized" — сессии
// нет, "not_allowed" — сессия есть, но аккаунта нет в списке; такому человеку
// сайт держит заметки в браузере. Исключённый из списка теряет доступ к
// заметкам, но не стирает их.
func webOwner(ctx context.Context, q rowQuerier, token string, now int64) (platform, extID, denied string) {
	if len(token) != 43 {
		return "", "", "unauthorized"
	}
	if q.QueryRowContext(ctx, `SELECT platform,ext_id FROM web_sessions WHERE token=? AND expires>?`, webHash(token), now).Scan(&platform, &extID) != nil {
		return "", "", "unauthorized"
	}
	// Блок завершает сессии сам, проверка здесь — на случай гонки с ним.
	if webBlocked(ctx, q, platform, extID) {
		return "", "", "unauthorized"
	}
	if !webListed(ctx, q, platform, extID) {
		return "", "", "not_allowed"
	}
	return platform, extID, ""
}

// webListed — аккаунт администратора или участника списка допуска.
func webListed(ctx context.Context, q rowQuerier, platform, extID string) bool {
	if profile.Current().IsAdmin(platform, extID) {
		return true
	}
	var n int
	return q.QueryRowContext(ctx, `SELECT 1 FROM web_allowlist WHERE platform=? AND ext_id=?`, platform, extID).Scan(&n) == nil
}

func validNoteDate(s string) bool {
	d, err := time.Parse("2006-01-02", s)
	return err == nil && d.Year() >= 2000 && d.Year() <= 2100
}

// cleanNoteText приводит текст к виду для хранения: переводы строк к \n,
// без управляющих символов, без пустоты по краям.
func cleanNoteText(s string) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return '\n'
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s), true
}

// Notes выполняет запрос к личным заметкам.
func (db *DB) Notes(ctx context.Context, in NotesRequest) (out NotesResponse, err error) {
	now := time.Now().Unix()
	switch in.Op {
	case "list":
		from, e1 := time.Parse("2006-01-02", in.From)
		to, e2 := time.Parse("2006-01-02", in.To)
		if e1 != nil || e2 != nil || to.Before(from) || to.Sub(from) > NoteMaxRangeDays*24*time.Hour {
			return NotesResponse{Error: "invalid"}, nil
		}
		// Список только читает, поэтому идёт через пул читателей и не
		// встаёт в очередь к писателю.
		p, e, denied := webOwner(ctx, db.r, in.Token, now)
		if denied != "" {
			return NotesResponse{Error: denied}, nil
		}
		rows, err := db.r.QueryContext(ctx, `SELECT date,lesson_id,minute_from,discipline,text,updated_at FROM notes
			WHERE platform=? AND ext_id=? AND date BETWEEN ? AND ? ORDER BY date, minute_from, lesson_id`, p, e, in.From, in.To)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		out.Notes = []Note{}
		for rows.Next() {
			var n Note
			if err := rows.Scan(&n.Date, &n.LessonID, &n.MinuteFrom, &n.Discipline, &n.Text, &n.UpdatedAt); err != nil {
				return out, err
			}
			out.Notes = append(out.Notes, n)
		}
		return out, rows.Err()
	case "save", "delete":
	default:
		return NotesResponse{Error: "invalid"}, nil
	}

	if !validNoteDate(in.Date) || in.LessonID <= 0 {
		return NotesResponse{Error: "invalid"}, nil
	}
	text := ""
	if in.Op == "save" {
		var ok bool
		if text, ok = cleanNoteText(in.Text); !ok {
			return NotesResponse{Error: "invalid"}, nil
		}
		if utf8.RuneCountInString(text) > NoteMaxText {
			return NotesResponse{Error: "too_long"}, nil
		}
		discipline, ok := cleanNoteText(in.Discipline)
		if !ok || in.MinuteFrom < 0 || in.MinuteFrom >= 24*60 {
			return NotesResponse{Error: "invalid"}, nil
		}
		if utf8.RuneCountInString(discipline) > noteMaxDiscipline {
			discipline = string([]rune(discipline)[:noteMaxDiscipline])
		}
		in.Discipline = strings.Join(strings.Fields(discipline), " ")
	}
	err = db.tx(ctx, func(tx *sql.Tx) error {
		p, e, denied := webOwner(ctx, tx, in.Token, now)
		if denied != "" {
			out.Error = denied
			return nil
		}
		if text == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM notes WHERE platform=? AND ext_id=? AND date=? AND lesson_id=?`, p, e, in.Date, in.LessonID)
			return err
		}
		var exists, total int
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM notes WHERE platform=?1 AND ext_id=?2 AND date=?3 AND lesson_id=?4),
			(SELECT count(*) FROM notes WHERE platform=?1 AND ext_id=?2)`, p, e, in.Date, in.LessonID).Scan(&exists, &total); err != nil {
			return err
		}
		if exists == 0 && total >= NoteMaxPerUser {
			out.Error = "limit"
			return nil
		}
		n := Note{Date: in.Date, LessonID: in.LessonID, MinuteFrom: in.MinuteFrom, Discipline: in.Discipline, Text: text, UpdatedAt: now}
		if _, err := tx.ExecContext(ctx, `INSERT INTO notes(platform,ext_id,date,lesson_id,minute_from,discipline,text,updated_at) VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(platform,ext_id,date,lesson_id) DO UPDATE SET minute_from=excluded.minute_from, discipline=excluded.discipline, text=excluded.text, updated_at=excluded.updated_at`,
			p, e, n.Date, n.LessonID, n.MinuteFrom, n.Discipline, n.Text, n.UpdatedAt); err != nil {
			return err
		}
		out.Note = &n
		return nil
	})
	return out, err
}
