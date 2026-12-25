package api

import (
	"context"
	"net/http"
)

// A read of a row the request's body names, whose pgx.ErrNoRows reaches writeHandlerError as
// 404, and which the judge does not read.
// corpus: mapping/errnorows-body-row
func readBodyRow(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

func (s *server) handleBodyRow(w http.ResponseWriter, r *http.Request) {
	if err := readBodyRow(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeBodyRow(input string) (*ruleAtCall, error) { return nil, nil }

// The same read, which the judge reads too.
// corpus: mapping/admitted-errnorows-judged-read
func readJudgedRow(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

func (s *server) handleJudgedRow(w http.ResponseWriter, r *http.Request) {
	if err := readJudgedRow(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeJudgedRow(input string) (*ruleAtCall, error) {
	if err := readJudgedRow(context.Background(), input); err != nil {
		return nil, err
	}
	return nil, nil
}
