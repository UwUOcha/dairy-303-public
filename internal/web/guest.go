package web

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

// Гостю открытого сайта расписание видно в окне вокруг текущей недели.
//
// Дело не в тайне: всё вне окна — прошлые и далёкие месяцы, которых нет в
// локальной копии, и каждый такой запрос ядро догоняет походом к вузу. Без
// окна перебор групп и месяцев занял бы очередь адаптера на часы, и
// расписание перестало бы обновляться и у бота. Вошедший человек привязан к
// аккаунту бота и видит всё.
const (
	guestWeeksBack  = 4
	guestWeeksAhead = 8
)

// guestWindow — первый и последний день, открытые гостю. Даты запроса
// разбираются без пояса, поэтому и окно строится от сегодняшней даты вуза, а
// не от момента.
func guestWindow(clock schedule.Clock) (from, to time.Time) {
	today, _ := schedule.ParseDate(clock.Today())
	monday := schedule.MondayOf(today)
	return monday.AddDate(0, 0, -7*guestWeeksBack), monday.AddDate(0, 0, 7*(guestWeeksAhead+1)-1)
}

// guestAllows отвечает, лежат ли даты запроса в окне гостя. Неделя задаётся
// любым своим днём, как и в ядре, поэтому monday сравнивается целой неделей.
func guestAllows(query url.Values, clock schedule.Clock) bool {
	from, to := guestWindow(clock)
	for _, key := range []string{"monday", "week", "date"} {
		raw := query.Get(key)
		if raw == "" {
			continue
		}
		d, err := schedule.ParseDate(raw)
		if err != nil {
			// Непонятную дату отвергнет проверка параметров дальше, а
			// страница её просто проигнорирует.
			continue
		}
		start, end := d, d
		if key != "date" {
			start = schedule.MondayOf(d)
			end = start.AddDate(0, 0, 6)
		}
		if end.Before(from) || start.After(to) {
			return false
		}
	}
	return true
}

const guestWindowMessage = "Без входа расписание открыто на 4 недели назад и 8 вперёд. Войдите через бота, чтобы смотреть дальше."

type upstreamKey struct{}

// withoutUpstream помечает запрос страницы: собрать её без походов к ядру.
// Так отвечаем гостю, исчерпавшему лимит или спросившему неделю вне окна:
// оболочка приложения доступна, а объяснение придёт вместе с ответом API.
func withoutUpstream(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), upstreamKey{}, false))
}

func upstreamAllowed(ctx context.Context) bool {
	allowed, ok := ctx.Value(upstreamKey{}).(bool)
	return !ok || allowed
}
