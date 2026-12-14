package api

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/UwUOcha/dairy-303-public/internal/store"
	"net/http"
)

func (s *Server) handleWebAuth(w http.ResponseWriter, r *http.Request) {
	var in store.WebAuthRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid"})
		return
	}
	out, err := s.db.WebAuth(r.Context(), in)
	if err != nil {
		s.log.Error("web auth storage", "error", err)
		writeJSON(w, 503, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(w, 200, out)
}
func (c *Client) WebAuth(ctx context.Context, in store.WebAuthRequest) (store.WebAuthResponse, error) {
	var out store.WebAuthResponse
	err := c.post(ctx, "/web-auth", in, &out)
	return out, err
}

// handleWebVisit записывает суточную отметку браузера для счётчика
// посетителей сайта. День считается по часам вуза.
func (s *Server) handleWebVisit(w http.ResponseWriter, r *http.Request) {
	var in store.WebVisitRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid"})
		return
	}
	switch err := s.db.WebVisit(r.Context(), s.clock.Now(), in); {
	case errors.Is(err, store.ErrBadVisitor):
		writeJSON(w, 400, map[string]string{"error": "invalid"})
	case err != nil:
		s.log.Error("посетители сайта: хранилище", "ошибка", err)
		writeJSON(w, 503, map[string]string{"error": "unavailable"})
	default:
		writeJSON(w, 200, struct{}{})
	}
}
func (c *Client) WebVisit(ctx context.Context, in store.WebVisitRequest) error {
	return c.post(ctx, "/web-visit", in, nil)
}

func (s *Server) handleNotes(w http.ResponseWriter, r *http.Request) {
	var in store.NotesRequest
	// Заметка до 2000 символов кириллицей — около 4 КиБ, с запасом на JSON.
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid"})
		return
	}
	out, err := s.db.Notes(r.Context(), in)
	if err != nil {
		s.log.Error("заметки: хранилище", "ошибка", err)
		writeJSON(w, 503, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(w, 200, out)
}
func (c *Client) Notes(ctx context.Context, in store.NotesRequest) (store.NotesResponse, error) {
	var out store.NotesResponse
	err := c.post(ctx, "/notes", in, &out)
	return out, err
}
