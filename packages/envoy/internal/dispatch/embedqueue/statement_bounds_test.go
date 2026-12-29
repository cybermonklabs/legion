package embedqueue

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The queue's scan (scanPending) and its commit (commitEmbeddings) each run their one statement
// under a bound of their own, scanStatementTimeout and commitStatementTimeout, rather than the
// role's default. A statement-level trigger on embeddings, which both statements update, records
// the statement_timeout in force inside each statement, so the bound is read where the statement
// runs. The pool's own is the role's default before and after: the bound is local to each
// statement's own transaction.
func TestTheQueuesScanAndCommitRunUnderTheirOwnBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "BOUND", "BOUND-1", "A bounded title")
	seen := storetest.RecordStatementTimeouts(t, database, "embeddings", "insert or update or delete")
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}

	rows, settled, err := scanPending(ctx, deps)
	if err != nil || len(rows) != 1 || settled != 0 {
		t.Fatalf("scanPending = %v, %d settled, %v, want the one pending row", rows, settled, err)
	}
	if got := seen(database.Pool); !slices.Equal(got, []time.Duration{scanStatementTimeout}) {
		t.Fatalf("the scan's statement ran under statement_timeout %v, want its own bound, [%s]", got, scanStatementTimeout)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
	if err != nil || succeeded != 1 || len(permanent) != 0 {
		t.Fatalf("commitEmbeddings = %d succeeded, %d permanent, %v, want the one row committed", succeeded, len(permanent), err)
	}
	if got := seen(database.Pool); !slices.Equal(got, []time.Duration{scanStatementTimeout, commitStatementTimeout}) {
		t.Fatalf("the scan's and the commit's statements ran under statement_timeout %v, want their own bounds, [%s %s]",
			got, scanStatementTimeout, commitStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the scan and the commit"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the scan and the commit, want the role's default %s: each bound must end with its statement's transaction",
			after, store.RoleStatementTimeout)
	}
}
