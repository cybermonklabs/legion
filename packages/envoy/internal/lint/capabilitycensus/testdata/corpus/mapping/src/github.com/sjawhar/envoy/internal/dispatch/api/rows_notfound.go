package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// errRowMissing is the not-found a hidden row answers: pgx.ErrNoRows, which writeHandlerError
// answers 404.
var errRowMissing = pgx.ErrNoRows

// readHidden reads whether the request's row is hidden; the judge reads it too.
func readHidden(ctx context.Context, key string) (bool, error) {
	var hidden bool
	err := rowPool.QueryRow(ctx, "select hidden from rows where key = $1", key).Scan(&hidden)
	return hidden, err
}

// It returns a package-level alias of pgx.ErrNoRows on a condition the judge does not decide.
// corpus: mapping/sentinel-alias
func rowMissingAlias(hidden bool) error {
	if hidden {
		return errRowMissing
	}
	return nil
}

func (s *server) handleSentinelAlias(w http.ResponseWriter, r *http.Request) {
	hidden, err := readHidden(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := rowMissingAlias(hidden); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeSentinelAlias(input string) (*ruleAtCall, error) {
	_, err := readHidden(context.Background(), input)
	if err != nil {
		return nil, err
	}
	return nil, nil
}
