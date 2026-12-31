package graphstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const callersStatementTimeout = 7 * time.Second

// Each statement of a tuple append runs under appendStatementTimeout, not the role's default nor
// the caller's own bound, and the append gives the caller's transaction back the bound it had
// after its last statement, so the write's other statements keep theirs. The append is cut at 4
// rows (cutAppendsAt), so a write of 3 nodes and 3 relations is two statements, both between one
// setting of the bound and one giving back. A statement-level trigger on graph_tuples records the
// statement_timeout in force inside each statement that appends; each writer runs in a caller's
// transaction that set a bound of its own, which the transaction reads again once the write has
// run.
//
//nolint:paralleltest // it sets the package variable appendCut, which every append of this package reads (cutAppendsAt).
func TestTheGraphAppendRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	cutAppendsAt(t, 4)
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const cause = int64(9900001)
	write := func(document string, event int64) ([]Node, []Tuple) {
		nodes := make([]Node, 3)
		relations := make([]Tuple, len(nodes))
		for index := range nodes {
			id := fmt.Sprintf("%s#b%d", document, index)
			nodes[index] = Node{
				Kind: "block", ID: id, Supertag: "block",
				Visibility: VisibilityProject, State: StateLive,
				MadeAt: at, MadeBy: who, SourceEvent: event,
			}
			relations[index] = Tuple{
				FromKind: "block", FromID: id, Kind: "in_document", ToKind: "artifact", ToID: document,
				At: at, Who: who, SourceEvent: event, Asserted: true,
			}
		}
		return nodes, relations
	}
	for _, writer := range []struct {
		name  string
		write func(*store.WriteBatch) error
	}{
		{
			name: "a write held for its cause, as the block index writes a version",
			write: func() func(*store.WriteBatch) error {
				held := PlanUncaused(write("BOUND-1/spec", NoEvent))
				return func(b *store.WriteBatch) error {
					QueueNodes(b, held)
					QueueCaused(b, held, cause)
					return nil
				}
			}(),
		},
		{
			name: "a write with its cause in hand, as the backfill and the seed write",
			write: func() func(*store.WriteBatch) error {
				nodes, relations := write("BOUND-2/spec", cause)
				return func(b *store.WriteBatch) error {
					QueueWrite(b, nodes, relations)
					return nil
				}
			}(),
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			labels := make([]string, 0, 8)
			for _, statement := range withoutSourceLockWaits(t, queuedBy(t, writer.write)) {
				labels = append(labels, boundLabel(statement.SQL))
			}
			first := slices.Index(labels, "save")
			if want := []string{"save", "set", "append", "append", "restore"}; first < 0 || !slices.Equal(labels[first:], want) ||
				slices.ContainsFunc(labels[:first], func(label string) bool { return label != "other" }) {
				t.Errorf("the write queued %q, want the node write's statements and then %q: the append's two statements between one setting of its bound and one giving back", labels, want)
			}

			seen := storetest.RecordStatementTimeouts(t, database, "graph_tuples", "insert")
			tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
			if err := store.RunWrite(ctx, tx, writer.write); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := seen(tx); !slices.Equal(got, []time.Duration{appendStatementTimeout, appendStatementTimeout}) {
				t.Errorf("the append's statements ran under statement_timeout %v, want its own bound, %s, in each", got, appendStatementTimeout)
			}
			if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction"); after != callersStatementTimeout {
				t.Errorf("statement_timeout = %s in the caller's transaction after the append, want the caller's own %s back", after, callersStatementTimeout)
			}
		})
	}
}

func boundLabel(sql string) string {
	switch {
	case sql == store.SaveStatementTimeout:
		return "save"
	case sql == store.StatementTimeoutConfig(appendStatementTimeout):
		return "set"
	case sql == store.RestoreStatementTimeout:
		return "restore"
	case strings.Contains(sql, "insert into graph_tuples"):
		return "append"
	}
	return "other"
}

func boundsTheAppend(statement explaintest.Statement) bool {
	return slices.Contains([]string{"save", "set", "restore"}, boundLabel(statement.SQL))
}

func withoutSourceLockWaits(t *testing.T, statements []explaintest.Statement) []explaintest.Statement {
	t.Helper()
	wait := []string{store.SaveStatementTimeout, store.LiftDefaultStatementTimeout, "select public.dispatch_lock_graph_inputs(", store.RestoreStatementTimeout}
	kept := statements[:0]
	for index := 0; index < len(statements); index++ {
		if index+1 == len(statements) || statements[index].SQL != wait[0] || statements[index+1].SQL != wait[1] {
			kept = append(kept, statements[index])
			continue
		}
		if index+len(wait) > len(statements) || !strings.Contains(statements[index+2].SQL, wait[2]) || statements[index+3].SQL != wait[3] {
			t.Fatalf("source-lock wait at statement %d did not preserve its complete timeout group", index)
		}
		index += len(wait) - 1
	}
	return kept
}
