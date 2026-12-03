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

// callersStatementTimeout is the bound the caller's transaction sets of its own below, unlike both
// the role's default and the append's own bound, so a statement that runs under it after the
// append shows the append gave the transaction back the bound it had.
const callersStatementTimeout = 7 * time.Second

// Each statement of a tuple append runs under appendStatementTimeout, not the role's default nor
// the caller's own bound, and the append gives the caller's transaction back the bound it had
// after its last statement, so the write's other statements keep theirs. The append is cut at 4
// rows (cutAppendsAt), so a write of 3 nodes and 3 relations is two statements, both between one
// setting of the bound and one giving back. A statement-level trigger on graph_tuples records the
// statement_timeout in force inside each statement that appends; each writer runs in a caller's
// transaction that set a bound of its own, which the transaction reads again once the write has
// run.
func TestTheGraphAppendRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	// Not parallel: it writes appendCut, which every append of this package reads.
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
			for _, statement := range queuedBy(t, writer.write) {
				labels = append(labels, boundLabel(statement.SQL))
			}
			first := slices.Index(labels, "save")
			if want := []string{"save", "set", "append", "append", "restore"}; first < 0 || !slices.Equal(labels[first:], want) ||
				slices.ContainsFunc(labels[:first], func(label string) bool { return label != "other" }) {
				t.Errorf("the write queued %q, want the node write's statements and then %q: the append's two statements between one setting of its bound and one giving back", labels, want)
			}

			seen := recordAppendBounds(t, database)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the caller's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(callersStatementTimeout)); err != nil {
				t.Fatalf("bound the caller's transaction: %v", err)
			}
			if err := store.RunWrite(ctx, tx, writer.write); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := seen(tx); !slices.Equal(got, []time.Duration{appendStatementTimeout, appendStatementTimeout}) {
				t.Errorf("the append's statements ran under statement_timeout %v, want its own bound, %s, in each", got, appendStatementTimeout)
			}
			if after := statementTimeoutOn(t, tx); after != callersStatementTimeout {
				t.Errorf("statement_timeout = %s in the caller's transaction after the append, want the caller's own %s back", after, callersStatementTimeout)
			}
		})
	}
}

// boundLabel names a statement a write queued: the save, the setting and the giving back of a
// statement's own bound (store.WriteBatch.QueueStatementTimeout) at appendStatementTimeout, a
// statement of the append, or another.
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

// boundsTheAppend is whether statement is one of the three that set the append's own bound and
// give the earlier one back around its statements (queueAppend).
func boundsTheAppend(statement explaintest.Statement) bool {
	return slices.Contains([]string{"save", "set", "restore"}, boundLabel(statement.SQL))
}

// recordAppendBounds puts on graph_tuples, in database, a statement-level trigger that records the
// statement_timeout in force inside each statement that inserts rows of it, and answers the
// function that reads, on tx, what it recorded, in order.
func recordAppendBounds(t *testing.T, database *store.Store) func(tx pgx.Tx) []time.Duration {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table statement_timeouts_seen (seen bigserial primary key, milliseconds bigint not null)`,
		`create function record_statement_timeout() returns trigger language plpgsql as $$
		begin
			insert into statement_timeouts_seen (milliseconds)
			select setting::bigint from pg_settings where name = 'statement_timeout';
			return null;
		end $$`,
		`create trigger record_statement_timeout after insert on graph_tuples
			for each statement execute function record_statement_timeout()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the statement_timeout of each append: %v", err)
		}
	}
	return func(tx pgx.Tx) []time.Duration {
		t.Helper()
		var milliseconds []int64
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(milliseconds order by seen), '{}') from statement_timeouts_seen`).Scan(&milliseconds); err != nil {
			t.Fatalf("read the statement_timeouts recorded on graph_tuples: %v", err)
		}
		seen := make([]time.Duration, len(milliseconds))
		for index, each := range milliseconds {
			seen[index] = time.Duration(each) * time.Millisecond
		}
		return seen
	}
}

// statementTimeoutOn reads the statement_timeout in force in tx, as pg_settings holds it in
// milliseconds.
func statementTimeoutOn(t *testing.T, tx pgx.Tx) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := tx.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout in the caller's transaction: %v", err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}
