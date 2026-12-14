package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Посетители сайта — единственная телеметрия сайта.
//
// Отметку присылает сам браузер, раз в сутки и только когда в нём выбрана
// группа: открыть чужую ссылку ещё не значит пользоваться сайтом. Ни адреса,
// ни групп, ни страниц здесь нет — только номер, который приложение
// случайно придумало себе само, и день. Хранится не номер, а его хэш.
//
// Человек с телефона и ноутбука — это два браузера. Если в обоих он вошёл
// через бота, оба номера привязываются к аккаунту и считаются одним
// человеком, причём задним числом: вчерашний визит гостем склеивается с
// сегодняшним после входа.

// WebVisitDays — сколько дней хранятся отметки. Панель показывает месяц;
// запас нужен, чтобы граница графика не съедалась уборкой.
const WebVisitDays = 45

const webVisitsSchema = `
CREATE TABLE IF NOT EXISTS web_visitors(visitor TEXT PRIMARY KEY, account TEXT NOT NULL DEFAULT '', last_day TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS web_visitors_last ON web_visitors(last_day);
CREATE TABLE IF NOT EXISTS web_visits(day TEXT NOT NULL, visitor TEXT NOT NULL, PRIMARY KEY(day, visitor)) WITHOUT ROWID;
`

// ErrBadVisitor — номер браузера не похож на тот, что придумывает приложение.
var ErrBadVisitor = errors.New("store: некорректный номер браузера")

// WebVisitRequest — отметка браузера. Token — сессия сайта, если человек
// вошёл; аккаунт по ней находит ядро, а не webd.
type WebVisitRequest struct {
	Visitor string `json:"visitor"`
	Token   string `json:"token,omitempty"`
}

// ValidVisitor проверяет номер браузера: 16–64 символа из base64url.
func ValidVisitor(s string) bool {
	if len(s) < 16 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// WebVisit записывает, что браузер пользовался сайтом в день now. Повтор за
// тот же день ничего не меняет.
func (db *DB) WebVisit(ctx context.Context, now time.Time, in WebVisitRequest) error {
	if !ValidVisitor(in.Visitor) {
		return ErrBadVisitor
	}
	day := now.Format("2006-01-02")
	cutoff := now.AddDate(0, 0, -WebVisitDays).Format("2006-01-02")
	visitor := webHash(in.Visitor)
	return db.tx(ctx, func(tx *sql.Tx) error {
		account := ""
		if len(in.Token) == 43 {
			var p, e string
			err := tx.QueryRowContext(ctx, `SELECT platform,ext_id FROM web_sessions WHERE token=? AND expires>?`, webHash(in.Token), now.Unix()).Scan(&p, &e)
			switch {
			case err == nil:
				account = p + ":" + e
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		// Выход из аккаунта привязку не снимает: браузер остаётся тем же
		// человеком.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO web_visitors(visitor, account, last_day) VALUES(?, ?, ?)
			 ON CONFLICT(visitor) DO UPDATE SET last_day = max(last_day, excluded.last_day),
			   account = CASE WHEN excluded.account <> '' THEN excluded.account ELSE account END`,
			visitor, account, day); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO web_visits(day, visitor) VALUES(?, ?)`, day, visitor); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM web_visits WHERE day < ?`, cutoff); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM web_visitors WHERE last_day < ?`, cutoff)
		return err
	})
}

// VisitStats — сколько людей пользуются сайтом. Человек — аккаунт бота, если
// он хоть раз входил с этого браузера, иначе сам браузер. Дни календарные,
// в поясе вуза: «за 3 дня» — сегодня и два дня до него.
type VisitStats struct {
	Today     int `json:"today"`
	Active3d  int `json:"active_3d"`
	Active7d  int `json:"active_7d"`
	Active30d int `json:"active_30d"`
	// Browsers3d — браузеров за те же три дня. Разница с Active3d — вошедшие
	// с нескольких устройств.
	Browsers3d int        `json:"browsers_3d"`
	ByDay      []DayCount `json:"by_day"`
}

func (db *DB) statsVisits(ctx context.Context, s *Stats, now time.Time) error {
	v := &s.Visits
	since := func(days int) string { return now.AddDate(0, 0, -(days - 1)).Format("2006-01-02") }
	const people = `WITH v AS (
	  SELECT w.day, w.visitor, CASE WHEN p.account <> '' THEN p.account ELSE w.visitor END AS person
	  FROM web_visits w LEFT JOIN web_visitors p ON p.visitor = w.visitor
	  WHERE w.day >= ?)`
	err := db.r.QueryRowContext(ctx, people+`
	 SELECT COUNT(DISTINCT CASE WHEN day >= ? THEN person END),
	        COUNT(DISTINCT CASE WHEN day >= ? THEN person END),
	        COUNT(DISTINCT CASE WHEN day >= ? THEN person END),
	        COUNT(DISTINCT person),
	        COUNT(DISTINCT CASE WHEN day >= ? THEN visitor END)
	 FROM v`, since(30), since(1), since(3), since(7), since(3)).
		Scan(&v.Today, &v.Active3d, &v.Active7d, &v.Active30d, &v.Browsers3d)
	if err != nil {
		return err
	}

	rows, err := db.r.QueryContext(ctx, people+` SELECT day, COUNT(DISTINCT person) FROM v GROUP BY day`, since(statsNewDays))
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make(map[string]int, statsNewDays)
	for rows.Next() {
		var day string
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			return err
		}
		seen[day] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Пустые дни дорисовываются по той же причине, что в newByDay.
	v.ByDay = make([]DayCount, 0, statsNewDays)
	for i := statsNewDays - 1; i >= 0; i-- {
		d := now.AddDate(0, 0, -i).Format("2006-01-02")
		v.ByDay = append(v.ByDay, DayCount{Date: d, Count: seen[d]})
	}
	return nil
}
