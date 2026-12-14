package syncer

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// Считаем реальные обращения к источнику, а не число ожидающих singleflight.
// Успешный каталог ещё не означает, что снова доступно расписание.
type sourceOutage struct {
	mu           sync.Mutex
	failures     int
	firstFailure int64
	since        int64
	nextProbe    time.Time
}

func (s *Syncer) sourceResult(err error) {
	if err != nil && !errors.Is(err, importdata.ErrUnavailable) {
		return
	}
	o := &s.outage
	o.mu.Lock()
	defer o.mu.Unlock()
	now := s.Now()
	var since int64
	if err == nil {
		o.failures = 0
	} else {
		o.nextProbe = now.Add(3 * time.Minute)
		if o.since != 0 {
			return
		}
		o.failures++
		if o.failures == 1 {
			o.firstFailure = now.Unix()
			// При первом запуске посреди долгого сбоя история ошибок ещё
			// не велась. Считаем время без обновлений от последней загрузки.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			last, e := s.db.LatestFetch(ctx)
			cancel()
			if e == nil && last > 0 && last <= now.Add(-24*time.Hour).Unix() {
				o.firstFailure = last
			}
		}
		if o.failures < 3 && o.firstFailure > now.Add(-24*time.Hour).Unix() {
			return
		}
		since = o.firstFailure
	}
	if since == o.since {
		return
	}
	// Контекст запроса к источнику мог уже истечь. Пишем лишь при смене состояния.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.db.SetMeta(ctx, store.MetaSourceDownSince, strconv.FormatInt(since, 10)); err != nil {
		s.log.Warn("не удалось сохранить состояние источника", "ошибка", err)
		return
	}
	o.since = since
}

// Во время сбоя пользователь не ждёт даже первую попытку. Фоновые обходы
// продолжаются. Если их нет, один запрос за три минуты проверит восстановление.
func (s *Syncer) serveSaved(ctx context.Context, groupID int64, year, month int) bool {
	o := &s.outage
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.since == 0 {
		return false
	}
	if now := s.Now(); !now.Before(o.nextProbe) {
		o.nextProbe = now.Add(3 * time.Minute)
		go s.SyncMonth(context.WithoutCancel(ctx), groupID, year, month)
	}
	return true
}
