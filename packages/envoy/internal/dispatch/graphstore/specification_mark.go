package graphstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const RequirementsAsNodes = "requirements_as_nodes"

// The mark is permanent. A later retraction cannot turn an issue back into
// a document owner while a review still refers to its node snapshot.
func RequirementsAsNodesSQL(issue string) string {
	return `exists (select from graph_tuples mark where mark.from_kind='issue'
		and mark.from_id=` + issue + ` and mark.kind='` + RequirementsAsNodes + `'
		and mark.to_kind='value' and mark.to_id='true' and mark.asserted)`
}

func Marked(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var marked bool
	err := q.QueryRow(ctx, `select `+RequirementsAsNodesSQL("$1"), issue).Scan(&marked)
	return marked, err
}
