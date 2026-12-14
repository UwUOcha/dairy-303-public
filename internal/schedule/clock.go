package schedule

import "time"

// Clock — часы установки. Даты и минуты занятий заданы в поясе вуза, поэтому
// «сейчас», «сегодня» и «эта неделя» считаются по нему и только здесь, а не
// каждым вызывающим заново из профиля, переменной окружения или смещения
// пользователя.
//
// Нулевое значение — настоящие часы в UTC. Тесты останавливают время через
// FixedClock и не зависят от того, в какой день их запустили.
type Clock struct {
	loc *time.Location
	now func() time.Time
}

// NewClock — настоящие часы в поясе loc.
func NewClock(loc *time.Location) Clock { return Clock{loc: loc} }

// FixedClock — часы, остановленные на моменте at; пояс берётся из него же.
func FixedClock(at time.Time) Clock {
	return Clock{loc: at.Location(), now: func() time.Time { return at }}
}

// Location — пояс, в котором живёт расписание.
func (c Clock) Location() *time.Location {
	if c.loc == nil {
		return time.UTC
	}
	return c.loc
}

// Now — текущий момент в поясе вуза.
func (c Clock) Now() time.Time {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	return now().In(c.Location())
}

// Today — сегодняшняя дата в поясе вуза, ISO.
func (c Clock) Today() string { return FormatDate(c.Now()) }

// ThisMonday — понедельник текущей недели, ISO.
func (c Clock) ThisMonday() string { return FormatDate(MondayOf(c.Now())) }

// Tomorrow — начало завтрашнего дня в поясе вуза.
func (c Clock) Tomorrow() time.Time {
	now := c.Now()
	return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, c.Location())
}
