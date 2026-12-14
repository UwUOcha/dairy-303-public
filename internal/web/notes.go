package web

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// siteClient — всё, что закрытый вход сайта спрашивает у ядра.
type siteClient interface {
	authClient
	Notes(context.Context, store.NotesRequest) (store.NotesResponse, error)
	WebVisit(context.Context, store.WebVisitRequest) error
}

// serveNotes обслуживает /notes/list, /notes/save и /notes/delete.
//
// На сервере заметки хранятся только у участников списка допуска (см.
// store.webOwner); гостю и остальным вошедшим приложение держит их в браузере. Владельца по токену находит ядро в той же транзакции, что и запись,
// поэтому webd не передаёт и не может подменить ничей идентификатор. Как и у
// /auth/, принимается только POST с собственного origin — чужая страница не
// прочитает и не перепишет заметки чужими руками.
func serveNotes(ctx context.Context, w http.ResponseWriter, r *http.Request, client siteClient, token, publicURL string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, 405, "Используйте POST")
		return
	}
	if r.Header.Get("Origin") != publicURL || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeError(w, 403, "Недопустимый источник запроса")
		return
	}
	if len(token) != 43 {
		writeError(w, 401, "Войдите через бота, чтобы сохранять заметки.")
		return
	}
	var body struct {
		From       string `json:"from"`
		To         string `json:"to"`
		Date       string `json:"date"`
		LessonID   int64  `json:"lesson_id"`
		MinuteFrom int    `json:"minute_from"`
		Discipline string `json:"discipline"`
		Text       string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil {
		writeError(w, 400, "Некорректный запрос")
		return
	}
	in := store.NotesRequest{Token: token, Date: body.Date, LessonID: body.LessonID}
	switch r.URL.Path {
	case "/notes/list":
		in.Op = "list"
		in.From, in.To = body.From, body.To
	case "/notes/save":
		in.Op = "save"
		in.MinuteFrom, in.Discipline, in.Text = body.MinuteFrom, body.Discipline, body.Text
	case "/notes/delete":
		in.Op = "delete"
	default:
		writeError(w, 404, "Не найдено")
		return
	}
	out, err := client.Notes(ctx, in)
	if err != nil {
		writeError(w, 503, "Заметки временно недоступны. Попробуйте ещё раз.")
		return
	}
	switch out.Error {
	case "":
	case "unauthorized":
		writeError(w, 401, "Войдите через бота, чтобы сохранять заметки.")
		return
	case "not_allowed":
		writeRefusal(w, 403, "Заметки этого аккаунта хранятся в браузере.", "notes_local")
		return
	case "too_long":
		writeError(w, 400, "Заметка длиннее 2000 символов. Сократите её.")
		return
	case "limit":
		writeError(w, 400, "Заметок слишком много. Удалите старые, чтобы добавить новую.")
		return
	default:
		writeError(w, 400, "Некорректный запрос")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(out)
}
