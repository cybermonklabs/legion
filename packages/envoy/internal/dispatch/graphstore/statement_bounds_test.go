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

// callersStatementTimeout is the bound the caller's transaction sets of its own below, unlike both
// the role's default and the append's own bound, so a statement that runs under it after the
// append shows the append gave the transaction back the bound it had.
const callersStatementTimeout = 7 * time.Second

// boundedWriter is a node write the bound tests below run, as one of the store's two shapes of it.
type boundedWriter struct {
	name  string
	write func(*store.WriteBatch) error
}

// boundedWriters are the two shapes of a node write, each writing 3 block nodes and 3 relations
// of a document of its own: a write held for its cause, as the block index writes a version, and
// a write with its cause in hand, as the backfill and the seed write.
func boundedWriters() []boundedWriter {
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
	held := PlanUncaused(write("BOUND-1/spec", NoEvent))
	nodes, relations := write("BOUND-2/spec", cause)
	return []boundedWriter{
		{
			name: "a write held for its cause, as the block index writes a version",
			write: func(b *store.WriteBatch) error {
				QueueNodes(b, held)
				QueueCaused(b, held, cause)
				return nil
			},
		},
		{
			name: "a write with its cause in hand, as the backfill and the seed write",
			write: func(b *store.WriteBatch) error {
				QueueWrite(b, nodes, relations)
				return nil
			},
		},
	}
}

// Each statement of a tuple append runs under appendStatementTimeout, not the role's default nor
// the caller's own bound, and the append gives the caller's transaction back the bound it had
// after its last statement, so the write's other statements keep theirs. The append is cut at 4
// rows (cutAppendsAt), so a write of 3 nodes and 3 relations is two statements, both between one
// setting of the bound and one giving back; before them, the node write's insert stands between
// its own bound's setting and giving back (TestTheGraphNodeInsertRunsUnderItsOwnBoundAndGivesTheEarlierOneBack).
// A statement-level trigger on graph_tuples records the statement_timeout in force inside each
// statement that appends; each writer runs in a caller's transaction that set a bound of its own,
// which the transaction reads again once the write has run.
func TestTheGraphAppendRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	// Not parallel: it writes appendCut, which every append of this package reads.
	cutAppendsAt(t, 4)
	for _, writer := range boundedWriters() {
		t.Run(writer.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			labels := make([]string, 0, 12)
			for _, statement := range queuedBy(t, writer.write) {
				labels = append(labels, boundLabel(statement.SQL))
			}
			first := slices.Index(labels, "set") - 1
			nodeWrite := slices.DeleteFunc(slices.Clone(labels[:max(first, 0)]), func(label string) bool { return label == "other" })
			if want := []string{"save", "set", "append", "append", "restore"}; first < 0 || !slices.Equal(labels[first:], want) ||
				!slices.Equal(nodeWrite, []string{"save", "set the insert's", "insert", "restore"}) {
				t.Errorf("the write queued %q, want the node write's statements, its insert between its own bound's setting and giving back, and then %q: the append's two statements between one setting of its bound and one giving back", labels, want)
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

// The node write's insert into graph_nodes runs under nodeInsertStatementTimeout, not the role's
// default nor the caller's own bound, and gives the caller's transaction back the bound it had, so
// the write's other statements keep theirs. A statement-level trigger on graph_nodes records the
// statement_timeout in force inside each statement that inserts there, which is the insert alone:
// the move updates. Each writer runs in a caller's transaction that set a bound of its own, which
// the transaction reads again once the write has run.
func TestTheGraphNodeInsertRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	for _, writer := range boundedWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seen := storetest.RecordStatementTimeouts(t, database, "graph_nodes", "insert")
			tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
			if err := store.RunWrite(ctx, tx, writer.write); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := seen(tx); !slices.Equal(got, []time.Duration{nodeInsertStatementTimeout}) {
				t.Errorf("the node insert ran under statement_timeout %v, want its own bound, [%s]", got, nodeInsertStatementTimeout)
			}
			if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction"); after != callersStatementTimeout {
				t.Errorf("statement_timeout = %s in the caller's transaction after the write, want the caller's own %s back", after, callersStatementTimeout)
			}
		})
	}
}

// boundLabel names a statement a write queued: the save, the setting and the giving back of a
// statement's own bound (store.WriteBatch.QueueStatementTimeout), at appendStatementTimeout or at
// nodeInsertStatementTimeout, a statement of the append, the node insert, or another.
func boundLabel(sql string) string {
	switch {
	case sql == store.SaveStatementTimeout:
		return "save"
	case sql == store.StatementTimeoutConfig(appendStatementTimeout):
		return "set"
	case sql == store.StatementTimeoutConfig(nodeInsertStatementTimeout):
		return "set the insert's"
	case sql == store.RestoreStatementTimeout:
		return "restore"
	case strings.Contains(sql, "insert into graph_tuples"):
		return "append"
	case strings.Contains(sql, "insert into graph_nodes"):
		return "insert"
	}
	return "other"
}

// setsABound is whether statement is one of the three that set a statement's own bound and give
// the earlier one back around it: the node insert's (queueNodes) or the append's (queueAppend).
func setsABound(statement explaintest.Statement) bool {
	return slices.Contains([]string{"save", "set", "set the insert's", "restore"}, boundLabel(statement.SQL))
}
