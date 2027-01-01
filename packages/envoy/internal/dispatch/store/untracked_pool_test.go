package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAnUntrackedQueryNeedsNoTrackingWrapper(t *testing.T) {
	t.Parallel()
	pool := openTestStore(t).Pool
	for _, query := range []struct {
		name    string
		ctx     context.Context
		tracked bool
	}{
		{"an untracked query", context.Background(), false},
		{"a query under a caller's mark", poolguard.WithTransactionTracking(context.Background()), true},
	} {
		rows, err := pool.Query(query.ctx, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		held, ok := rows.(*trackedRows)
		if !ok {
			t.Fatalf("%s answered %T, want the rows that give back their connection", query.name, rows)
		}
		_, tracked := held.Rows.(*trackedRows)
		rows.Close()
		if tracked != query.tracked {
			t.Errorf("%s has a tracking wrapper: %v, want %v", query.name, tracked, query.tracked)
		}
	}
}
