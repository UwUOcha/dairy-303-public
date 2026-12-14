package schedule

import (
	"testing"
	"time"
)

// Сегодняшняя дата — дата вуза, а не сервера: в 22:30 по UTC в Екатеринбурге
// уже следующий день.
func TestClockCountsInUniversityZone(t *testing.T) {
	yekt := time.FixedZone("YEKT", 5*60*60)
	c := FixedClock(time.Date(2025, 9, 20, 22, 30, 0, 0, time.UTC).In(yekt))

	if got := c.Today(); got != "2025-09-21" {
		t.Errorf("Today = %q, ожидалось воскресенье 2025-09-21", got)
	}
	if got := c.ThisMonday(); got != "2025-09-15" {
		t.Errorf("ThisMonday = %q, ожидалось 2025-09-15: воскресенье ещё в той неделе", got)
	}
	if got := c.Tomorrow(); !got.Equal(time.Date(2025, 9, 22, 0, 0, 0, 0, yekt)) {
		t.Errorf("Tomorrow = %v, ожидалась полночь понедельника по поясу вуза", got)
	}
}

func TestZeroClockIsRealTimeInUTC(t *testing.T) {
	var c Clock
	if c.Location() != time.UTC {
		t.Errorf("Location = %v, ожидался UTC", c.Location())
	}
	if d := time.Since(c.Now()); d < 0 || d > time.Minute {
		t.Errorf("Now отстаёт от настоящего времени на %v", d)
	}
}
