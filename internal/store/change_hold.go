package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

// Повторная проверка правок.
//
// Источник ненадёжен: посреди работы диспетчеров он на полчаса, а то и на
// час отдаёт месяц группы без части занятий, а потом возвращает те же пары с
// теми же id. Новость о такой «правке» через один-два обхода оборачивалась
// второй — об откате.
//
// Поэтому новость не уходит сразу. Сообщения встают в очередь придержанными
// (next_try_at = outboxHeld), и отпускает их только следующий успешный запрос
// того же месяца, показавший то же самое, — не раньше, чем правка простоит
// ChangeConfirm. Новая правка за это время начинает отсчёт заново. Откатившиеся
// дни отсеивать здесь не нужно: бот при доставке сравнивает «до» с тем, что
// лежит в базе сейчас, и пустую сводку не отправляет (PersonalChangeMessage).
// Не дождавшееся проверки сообщение уберёт PurgeOutbox вместе с протухшими.

// ChangeConfirm — сколько правка должна простоять, прежде чем стать
// новостью. Нули — хватит следующего же запроса с тем же ответом.
type ChangeConfirm struct {
	// After — для любой правки. Разумно чуть меньше периода горячего обхода:
	// тогда подтверждает следующий проход.
	After time.Duration
	// LossAfter — для правки, которая только убрала пары. Такие откатываются
	// чаще всего: по истории правок установки — половина, большей частью за
	// один-три обхода, а переносы и замены не откатились ни разу.
	LossAfter time.Duration
}

// SetChangeConfirm задаёт выдержку правок перед новостью. Зовётся до начала
// синхронизации.
func (db *DB) SetChangeConfirm(c ChangeConfirm) { db.confirm = c }

// outboxHeld — next_try_at придержанного сообщения: TakeOutbox его не отдаст.
const outboxHeld int64 = math.MaxInt64

// changeHold — правка, ждущая повторной проверки. Лежит в meta.
type changeHold struct {
	// Since — когда источник последний раз показал новое: время получения
	// ответа, а не записи. По нему же меряется и подтверждение.
	Since int64 `json:"since"`
	// Loss — все правки за время ожидания только убирали пары.
	Loss bool `json:"loss,omitempty"`
	// Wait — группы, которые ещё должны подтвердить свою часть правки.
	// Только у преподавателя без ленты: его расписание собрано из групп, и
	// сбой в одной из них не подтвердит запрос другой.
	Wait []int64 `json:"wait,omitempty"`
}

// Ключи кончаются месяцем: так их убирает PurgeChangedDays.
func groupHoldKey(group int64, year, month int) string {
	return fmt.Sprintf("change_hold:%d:%04d-%02d", group, year, month)
}

func teacherHoldKey(teacher int64, year, month int) string {
	return fmt.Sprintf("teacher_hold:%d:%04d-%02d", teacher, year, month)
}

func groupChangeDedup(group int64, year, month int) string {
	return fmt.Sprintf("%d:%04d-%02d", group, year, month)
}

func teacherChangeDedup(teacher int64, year, month int) string {
	return fmt.Sprintf("teacher:%d:%04d-%02d", teacher, year, month)
}

// rowQueryer — общее у пула читателей и транзакции писателя для чтения одной строки.
type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func loadHold(ctx context.Context, q rowQueryer, key string) (changeHold, bool, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return changeHold{}, false, nil
	}
	if err != nil {
		return changeHold{}, false, err
	}
	var h changeHold
	return h, true, json.Unmarshal([]byte(raw), &h)
}

func saveHold(ctx context.Context, tx *sql.Tx, key string, h changeHold) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(raw))
	return err
}

// holdChange отмечает свежую правку: отсчёт проверки начинается заново, а
// уже стоящие в очереди сообщения по этому ключу снова придерживаются, даже
// если их успели отпустить. group — чья лента её принесла, у группы ноль.
func holdChange(ctx context.Context, tx *sql.Tx, key, kind, dedup string, now int64, loss bool, group int64) error {
	h, held, err := loadHold(ctx, tx, key)
	if err != nil {
		return err
	}
	h.Loss = loss && (!held || h.Loss)
	h.Since = now
	if group != 0 && !slices.Contains(h.Wait, group) {
		h.Wait = append(h.Wait, group)
	}
	if err := saveHold(ctx, tx, key, h); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE outbox SET next_try_at = ? WHERE kind = ? AND dedup_key = ?`, outboxHeld, kind, dedup)
	return err
}

// confirmChange — источник ещё раз показал то же самое. Если правка
// простояла достаточно, её сообщения уходят в доставку. group — чья лента
// подтверждает, у группы ноль.
func confirmChange(ctx context.Context, tx *sql.Tx, c ChangeConfirm, key, kind, dedup string, now int64, group int64) error {
	h, held, err := loadHold(ctx, tx, key)
	if err != nil || !held {
		return err
	}
	wait := c.After
	if h.Loss {
		wait = max(c.LossAfter, c.After)
	}
	if now-h.Since < int64(wait/time.Second) {
		return nil
	}
	if group != 0 {
		h.Wait = slices.DeleteFunc(h.Wait, func(id int64) bool { return id == group })
		if len(h.Wait) > 0 {
			return saveHold(ctx, tx, key, h)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE outbox SET next_try_at = ? WHERE kind = ? AND dedup_key = ? AND next_try_at = ?`,
		time.Now().Unix(), kind, dedup, outboxHeld)
	return err
}

// confirmTeachersOf подтверждает часть правок преподавателей, которую ждут
// от этой группы: её месяц пришёл тем же, что и в прошлый раз.
func confirmTeachersOf(ctx context.Context, tx *sql.Tx, c ChangeConfirm, group int64, year, month int, now int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM meta WHERE key LIKE 'teacher_hold:%' AND substr(key, -7) = ?`,
		fmt.Sprintf("%04d-%02d", year, month))
	if err != nil {
		return err
	}
	var teachers []int64
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			rows.Close()
			return err
		}
		var h changeHold
		if err := json.Unmarshal([]byte(raw), &h); err != nil {
			rows.Close()
			return err
		}
		var teacher int64
		var y, m int
		if _, err := fmt.Sscanf(key, "teacher_hold:%d:%04d-%02d", &teacher, &y, &m); err != nil {
			rows.Close()
			return err
		}
		if slices.Contains(h.Wait, group) {
			teachers = append(teachers, teacher)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, t := range teachers {
		if err := confirmChange(ctx, tx, c, teacherHoldKey(t, year, month), OutboxTeacherChange, teacherChangeDedup(t, year, month), now, group); err != nil {
			return err
		}
	}
	return nil
}

// isHeld — придержана ли сейчас новость по этому ключу: тогда новые
// сообщения встают в очередь тоже придержанными.
func isHeld(ctx context.Context, q rowQueryer, key string) (bool, error) {
	_, held, err := loadHold(ctx, q, key)
	return held, err
}

// onlyLosses — правка только убрала пары: в каждом задетом дне осталась
// часть прежних, без новых и изменённых. row решает, какие поля сравниваются.
func onlyLosses(days []ChangedDay, after []schedule.Lesson, row func(schedule.Lesson) string) bool {
	if len(days) == 0 {
		return false
	}
	now := map[string][]schedule.Lesson{}
	for _, l := range after {
		now[l.Date] = append(now[l.Date], l)
	}
	for _, d := range days {
		left := map[string]int{}
		for _, l := range d.Before {
			left[row(l)]++
		}
		for _, l := range now[d.Date] {
			r := row(l)
			if left[r] == 0 {
				return false
			}
			left[r]--
		}
	}
	return true
}
