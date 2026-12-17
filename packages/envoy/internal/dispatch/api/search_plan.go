package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// SearchPlanRequest names a search of the present as GET /api/v2/search-results takes it, by a
// caller who sees every project and draws no display trees, with no project, filter or date, at
// the default limit and offset 0.
type SearchPlanRequest struct {
	Words string
	// Kind is "" for every kind, or one of issue, document, comment, ask and message.
	Kind         string
	KeywordsOnly bool
	// Vector is the query embedding the meaning statement binds, and nil for KeywordsOnly.
	Vector []float32
	// Embedder is the identity of the embedder that made Vector, which the meaning statement binds
	// as the model of the vectors it reads, and "" for KeywordsOnly.
	Embedder string
}

// SearchPlan is the statement such a search sends and its executed plan.
type SearchPlan struct {
	// Shape is the shape the search's record names (search_records.shape).
	Shape string
	// Settings are the settings the search's transaction opens with, in the order it sets them.
	Settings  []string
	Statement string
	Arguments []any
	// Plan is EXPLAIN (ANALYZE, FORMAT JSON) of Statement with Arguments.
	Plan json.RawMessage
}

// SearchPlanBeginner opens the transaction ExplainSearch runs in.
type SearchPlanBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// ExplainSearch answers the statement the search request names sends, with its arguments, and the
// plan Postgres executes it by.
func ExplainSearch(ctx context.Context, db SearchPlanBeginner, request SearchPlanRequest) (SearchPlan, error) {
	return SearchPlan{}, errors.New("explain a search: not built")
}
