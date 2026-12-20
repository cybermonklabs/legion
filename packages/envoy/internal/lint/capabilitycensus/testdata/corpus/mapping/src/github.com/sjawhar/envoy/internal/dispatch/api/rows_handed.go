package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// scanRank reads a rank from the row its caller hands it.
// corpus+: mapping/admitted-one-row-row-handed-to-helper
func scanRank(row pgx.Row) (int, error) {
	var rank int
	err := row.Scan(&rank)
	return rank, err
}

// The one-row stop is keyed at the function whose body runs the QueryRow; the Scan that reads its
// row is the helper's, and the stop holds it there.
// corpus: mapping/admitted-one-row-row-handed-to-helper
func readHandedRank(ctx context.Context) (int, error) {
	return scanRank(rowPool.QueryRow(ctx, "select x from (select 1 as x) as one limit 1"))
}

func (s *server) handleHandedRank(w http.ResponseWriter, r *http.Request) {
	rank, err := readHandedRank(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, rank)
}

func (s *server) judgeHandedRank(input string) (*ruleAtCall, error) { return nil, nil }

// scanRankOf reads a rank from the row its caller hands it; the 404 is its Scan's.
// corpus: mapping/one-row-row-handed-no-stop
func scanRankOf(row pgx.Row) (int, error) {
	var rank int
	err := row.Scan(&rank)
	return rank, err
}

// The same handoff from a statement that can answer no row, with no stop: its 404 reaches the writer.
// corpus+: mapping/one-row-row-handed-no-stop
func readHandedRankOf(ctx context.Context, key string) (int, error) {
	return scanRankOf(rowPool.QueryRow(ctx, "select rank from rows where key = $1", key))
}

func (s *server) handleHandedRankOf(w http.ResponseWriter, r *http.Request) {
	rank, err := readHandedRankOf(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, rank)
}

func (s *server) judgeHandedRankOf(input string) (*ruleAtCall, error) { return nil, nil }
