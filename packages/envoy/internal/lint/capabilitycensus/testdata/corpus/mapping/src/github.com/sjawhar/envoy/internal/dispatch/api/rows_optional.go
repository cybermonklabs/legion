package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// readOptionalTitle reads a row's title, which may be absent.
// corpus+: mapping/admitted-errnorows-tested-and-dropped
func readOptionalTitle(ctx context.Context, key string) (string, error) {
	var title string
	err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	return title, err
}

// The caller tests the read's not-found and drops it, so the read makes no 404.
// corpus: mapping/admitted-errnorows-tested-and-dropped
func (s *server) handleOptionalTitle(w http.ResponseWriter, r *http.Request) {
	title, err := readOptionalTitle(r.Context(), r.Header.Get("Key"))
	if errors.Is(err, pgx.ErrNoRows) {
		title = ""
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeOptionalTitle(input string) (*ruleAtCall, error) { return nil, nil }
