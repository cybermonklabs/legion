package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// corpus: mapping/errnorows-querier-row
func readQuerierRow(ctx context.Context, q versions.Querier, key string) error {
	var title string
	return q.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

func (s *server) handleQuerierRow(w http.ResponseWriter, r *http.Request) {
	if err := readQuerierRow(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeQuerierRow(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: mapping/admitted-errnorows-querier-judged-read
func readJudgedQuerierRow(ctx context.Context, q versions.Querier, key string) error {
	var title string
	return q.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

func (s *server) handleJudgedQuerierRow(w http.ResponseWriter, r *http.Request) {
	if err := readJudgedQuerierRow(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeJudgedQuerierRow(input string) (*ruleAtCall, error) {
	if err := readJudgedQuerierRow(context.Background(), rowPool, input); err != nil {
		return nil, err
	}
	return nil, nil
}

func readRowQuerierRow(ctx context.Context, q versions.RowQuerier, key string) error {
	var title string
	return q.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// corpus: mapping/row-querier-row-unread
func (s *server) handleRowQuerierRow(w http.ResponseWriter, r *http.Request) {
	if err := readRowQuerierRow(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeRowQuerierRow(input string) (*ruleAtCall, error) { return nil, nil }

func readShapedQuerierRow(ctx context.Context, q versions.ShapedQuerier, key string) error {
	var title string
	return q.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// corpus: mapping/shaped-querier-row-unread
func (s *server) handleShapedQuerierRow(w http.ResponseWriter, r *http.Request) {
	if err := readShapedQuerierRow(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeShapedQuerierRow(input string) (*ruleAtCall, error) { return nil, nil }
