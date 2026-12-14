package web

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// serveVisit принимает суточную отметку браузера для счётчика посетителей в
// админке. Сессию webd не разбирает: по токену аккаунт находит ядро, как и у
// заметок. Ответ пустой — приложению нечего с ним делать.
func serveVisit(ctx context.Context, w http.ResponseWriter, r *http.Request, client siteClient, token, publicURL string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, 405, "Используйте POST")
		return
	}
	if r.Header.Get("Origin") != publicURL || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeError(w, 403, "Недопустимый источник запроса")
		return
	}
	var body struct {
		Visitor string `json:"visitor"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || !store.ValidVisitor(body.Visitor) {
		writeError(w, 400, "Некорректный запрос")
		return
	}
	if len(token) != 43 {
		token = ""
	}
	if err := client.WebVisit(ctx, store.WebVisitRequest{Visitor: body.Visitor, Token: token}); err != nil {
		writeError(w, 503, "Сервис временно недоступен")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
