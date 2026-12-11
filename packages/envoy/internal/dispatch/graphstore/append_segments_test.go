package graphstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// An append of more tuples and nodes than one statement binds (appendCut) is several statements
// (appendSegments), and its rows land in the order one statement gives them: the caller's
// relations, its attributes, and the base attributes node by node, visibility before state, at
// the place the caller's baseAt names; every node moves onto the cause. Both writers are cut
// mid-relations and mid-nodes, the held one with the base attributes after the caller's own
// attributes and the one in hand with them before.
//
// The test cuts its appends at 64 rows (cutAppendsAt) rather than at production's appendRows,
// through the same code, and writes 94 nodes and 94 relations besides two titles, 30 more of each
// than one statement takes. The held writer's 96 tuples stand before its base attributes, so its
// three statements are relations 0 to 63; relations 64 to 93, both titles and nodes 0 to 31; and
// nodes 32 to 93. The writer in hand states its base attributes after its relations, so its three
// are relations 0 to 63; relations 64 to 93 and nodes 0 to 33; and nodes 34 to 93 and both titles.
func TestAnAppendPastOneStatementLandsInTheOrderOfOne(t *testing.T) {
	// Not parallel: it writes appendCut, which every append of this package reads.
	ctx := context.Background()
	database := storetest.Open(t)
	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const cause = int64(9800001)
	const cut = 64
	cutAppendsAt(t, cut)
	count := cut + 30

	write := func(document string, event int64) ([]Node, []Tuple, []Tuple) {
		nodes := make([]Node, count)
		relations := make([]Tuple, count)
		for index := range nodes {
			id := fmt.Sprintf("%s#b%05d", document, index)
			nodes[index] = Node{
				Kind: "block", ID: id, Supertag: "block",
				Visibility: VisibilityProject, State: StateLive,
				MadeAt: at, MadeBy: who, SourceEvent: event, Restates: true,
			}
			relations[index] = Tuple{
				FromKind: "block", FromID: id, Kind: "in_document", ToKind: "artifact", ToID: document,
				At: at, Who: who, SourceEvent: event, Asserted: true,
			}
		}
		values := []Tuple{
			{FromKind: "artifact", FromID: document, Kind: "title", ToKind: KindValue, ToID: "first", At: at, Who: who, SourceEvent: event, Asserted: true},
			{FromKind: "artifact", FromID: document, Kind: "title", ToKind: KindValue, ToID: "second", At: at, Who: who, SourceEvent: event, Asserted: true},
		}
		return nodes, relations, values
	}
	stated := func(tuples []Tuple) []string {
		rows := make([]string, len(tuples))
		for index, tuple := range tuples {
			rows[index] = tuple.FromID + " " + tuple.Kind + " " + tuple.ToID
		}
		return rows
	}
	based := func(nodes []Node) []string {
		rows := make([]string, 0, 2*len(nodes))
		for _, node := range nodes {
			rows = append(rows, node.ID+" "+AttributeVisibility+" "+node.Visibility, node.ID+" "+AttributeState+" "+node.State)
		}
		return rows
	}

	for _, writer := range []struct {
		name     string
		document string
		write    func(document string) (func(*store.WriteBatch) error, []string)
	}{
		{
			name:     "a write held for its cause, as the block index writes a version",
			document: "ORDER-1/spec",
			write: func(document string) (func(*store.WriteBatch) error, []string) {
				nodes, relations, values := write(document, NoEvent)
				held := PlanUncaused(nodes, slices.Concat(relations, values))
				return func(b *store.WriteBatch) error {
					QueueNodes(b, held)
					QueueCaused(b, held, cause)
					return nil
				}, slices.Concat(stated(relations), stated(values), based(nodes))
			},
		},
		{
			name:     "a write with its cause in hand, as the backfill and the seed write",
			document: "ORDER-2/spec",
			write: func(document string) (func(*store.WriteBatch) error, []string) {
				nodes, relations, values := write(document, cause)
				return func(b *store.WriteBatch) error {
					QueueWrite(b, nodes, slices.Concat(relations, values))
					return nil
				}, slices.Concat(stated(relations), based(nodes), stated(values))
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			document := writer.document
			queue, want := writer.write(document)
			recorder := new(explaintest.BatchRecorder)
			recorded := &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}
			runInOneTransaction(t, recorded, writer.name, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, queue)
			})
			appends := 0
			for _, statement := range recorder.Statements() {
				if strings.Contains(statement.SQL, "insert into graph_tuples") {
					appends++
				}
			}
			if appends < 2 {
				t.Fatalf("the append of %d nodes and %d tuples is %d statement(s), want it cut at %d rows", count, count+2, appends, appendCut)
			}
			t.Logf("the append of %d nodes and %d tuples is %d statements, cut at %d rows", count, count+2, appends, appendCut)

			rows, err := database.Pool.Query(ctx, `
				select from_id || ' ' || kind || ' ' || to_id from graph_tuples
				where source_event = $1 and (from_id = $2 or from_id like $2 || '#%')
				order by seq
			`, cause, document)
			if err != nil {
				t.Fatalf("read the appended tuples: %v", err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the appended tuples: %v", err)
			}
			if len(got) != len(want) {
				t.Fatalf("the append wrote %d tuples, want %d", len(got), len(want))
			}
			for index := range want {
				if got[index] != want[index] {
					t.Fatalf("appended tuple %d is %q, want %q: the statements broke the order of one", index, got[index], want[index])
				}
			}
			var moved int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from graph_nodes where id like $1 || '#%' and source_event = $2
			`, document, cause).Scan(&moved); err != nil {
				t.Fatalf("count the nodes on the cause: %v", err)
			}
			if moved != count {
				t.Errorf("%d of the %d nodes stand on the cause %d", moved, count, cause)
			}
		})
	}
}

// cutAppendsAt has every append of this package cut at rows tuples and nodes a statement
// (appendCut) until t ends, when it puts back the cut it found. Every append of the package reads
// that one variable, so the variable must stay out of parallel tests: a test that calls this must
// not call t.Parallel, nor run beside any test of the package that writes the store.
func cutAppendsAt(t *testing.T, rows int) {
	t.Helper()
	found := appendCut
	appendCut = rows
	t.Cleanup(func() { appendCut = found })
}
