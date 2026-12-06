package rankorder_test

import (
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestTheAllocatorsLocksKeepTodaysKeys(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, row := range []struct {
		name, hashSQL string
		collection    rankorder.Collection
	}{
		{"board", `select hashtext('issue-rank:' || 'ACME')::bigint`, rankorder.Board("ACME")},
		{"priorities", `select hashtext('priority-rank')::bigint`, rankorder.PriorityList()},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := rankorder.Lock(ctx, tx, row.collection); err != nil {
				t.Fatal(err)
			}
			var want int64
			if err := tx.QueryRow(ctx, row.hashSQL).Scan(&want); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, `
				select (classid::bigint << 32) | objid::bigint from pg_locks
				where locktype = 'advisory' and pid = pg_backend_pid() and granted
					and mode = 'ExclusiveLock' and objsubid = 1
			`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0] != want {
				t.Errorf("held advisory keys = %v, want [%d]", got, want)
			}
		})
	}
}

func TestAllocateTakesNoLockOfItsOwn(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedRanks(t, pool)
	var trace storetest.StatementTrace
	traced := storetest.Traced(t, pool, &trace, nil)
	for _, row := range []struct {
		name, first, second string
		collection          rankorder.Collection
	}{
		{"board", "ACME-1", "ACME-3", rankorder.Board("ACME")},
		{"priorities", "first", "second", rankorder.PriorityList()},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := traced.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			held, err := rankorder.Lock(ctx, tx, row.collection)
			if err != nil {
				t.Fatal(err)
			}
			place := rankorder.Place{After: &row.first, Before: &row.second}
			if _, err := rankorder.Allocate(storetest.MarkStatements(ctx, row.name), tx, held, "new", place); err != nil {
				t.Fatal(err)
			}
			statements := trace.Statements(row.name)
			if len(statements) == 0 {
				t.Fatal("Allocate sent no gap reads")
			}
			for _, statement := range statements {
				if class := storetest.ClassifyStatement(statement).Class; class != storetest.PlainRead {
					t.Errorf("Allocate sent a %s: %s", class, statement)
				}
			}
		})
	}
	t.Run("equal-board-run", func(t *testing.T) {
		ctx := t.Context()
		if _, err := pool.Exec(ctx, `update issues set rank = 'A',
			created_at = case when project_key = 'ACME' then '2026-01-01T00:00:01Z'::timestamptz else '2026-01-01T00:00:02Z'::timestamptz end
			where key in ('ACME-1', 'OTHER-1')`); err != nil {
			t.Fatal(err)
		}
		tx, err := traced.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		place := rankorder.Place{After: new("ACME-1"), Before: new("OTHER-1")}
		planned, err := rankorder.PlaceOnBoard(ctx, tx, "ACME", "ACME-2", place)
		if err != nil || !planned.Equal() {
			t.Fatalf("equal placement = %+v, %v", planned, err)
		}
		if len(planned.Run) != 1 || planned.Run[0].Key != "OTHER-1" {
			t.Fatalf("run = %+v", planned.Run)
		}
		held, err := rankorder.LockPlacement(ctx, tx, planned)
		if err != nil {
			t.Fatal(err)
		}
		move, err := rankorder.AllocateMove(storetest.MarkStatements(ctx, "equal-board-run"), tx, held, "ACME-2", place, planned)
		if err != nil || len(move.Run) != 1 || !(move.Rank > "A" && move.Rank < move.Run[0].Rank) {
			t.Fatalf("move = %+v, %v", move, err)
		}
		for _, statement := range trace.Statements("equal-board-run") {
			if class := storetest.ClassifyStatement(statement).Class; class != storetest.PlainRead {
				t.Errorf("AllocateMove sent %s: %s", class, statement)
			}
		}
		if err := rankorder.WriteRun(ctx, tx, held, move.Run); err != nil {
			t.Fatal(err)
		}
		if err := rankorder.WriteRun(ctx, tx, held, []rankorder.Rewrite{{Key: "MISSING-1", Project: "MISSING", Rank: "Z"}}); err == nil {
			t.Fatal("WriteRun accepted a project whose rank lock is not held")
		}
	})
}

func TestAllocateOnEachCollection(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedRanks(t, pool)
	board, priorities := rankorder.Board("ACME"), rankorder.PriorityList()
	id := func(s string) *string { return &s }
	for _, row := range []struct {
		name, self string
		collection rankorder.Collection
		place      rankorder.Place
		want       string
		wantErr    error
	}{
		{"board/append", "new", board, rankorder.Place{}, "a", nil},
		{"board/between", "new", board, rankorder.Place{After: id("ACME-1"), Before: id("ACME-3")}, "C", nil},
		{"board/before-first", "new", board, rankorder.Place{Before: id("ACME-1")}, "5", nil},
		{"board/leave-self-out", "ACME-2", board, rankorder.Place{Before: id("ACME-3")}, "G", nil},
		{"board/not-ordered", "new", board, rankorder.Place{After: id("ACME-3"), Before: id("ACME-1")}, "", rankorder.ErrNotOrdered},
		{"board/self", "ACME-1", board, rankorder.Place{After: id("ACME-1")}, "", rankorder.ErrNeighbourIsSelf},
		{"board/empty", "new", board, rankorder.Place{Before: id("")}, "", rankorder.ErrNeighbourIsSelf},
		{"board/missing", "new", board, rankorder.Place{Before: id("ACME-99")}, "", rankorder.ErrNoNeighbour},
		{"board/other-project", "new", board, rankorder.Place{Before: id("OTHER-1")}, "m", nil},
		{"priority/append-after-gone", "new", priorities, rankorder.Place{}, "c", nil},
		{"priority/between", "new", priorities, rankorder.Place{After: id("first"), Before: id("second")}, "C", nil},
		{"priority/before-first-live-but-after-gone", "new", priorities, rankorder.Place{Before: id("first")}, "7", nil},
		{"priority/leave-self-out", "second", priorities, rankorder.Place{Before: id("last")}, "P", nil},
		{"priority/not-ordered", "new", priorities, rankorder.Place{After: id("second"), Before: id("first")}, "", rankorder.ErrNotOrdered},
		{"priority/self", "first", priorities, rankorder.Place{After: id("first")}, "", rankorder.ErrNeighbourIsSelf},
		{"priority/missing", "new", priorities, rankorder.Place{Before: id("missing")}, "", rankorder.ErrNoNeighbour},
		{"priority/gone", "new", priorities, rankorder.Place{Before: id("retired")}, "", rankorder.ErrNeighbourOutside},
		{"priority/other-kind", "new", priorities, rankorder.Place{Before: id("other-kind")}, "", rankorder.ErrNeighbourOutside},
		{"priority/unkeyed", "new", priorities, rankorder.Place{Before: id("unkeyed")}, "", rankorder.ErrNeighbourUnkeyed},
		// Without the gone G between A and M, this move would allocate G again.
		{"priority/gone-key-in-gap", "moving", priorities, rankorder.Place{After: id("first"), Before: id("second")}, "D", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			if err := rankorder.CheckNeighbours(ctx, pool, row.collection, row.self, row.place); !errors.Is(err, row.wantErr) {
				t.Errorf("CheckNeighbours = %v, want %v", err, row.wantErr)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			held, err := rankorder.Lock(ctx, tx, row.collection)
			if err != nil {
				t.Fatal(err)
			}
			got, err := rankorder.Allocate(ctx, tx, held, row.self, row.place)
			if got != row.want || !errors.Is(err, row.wantErr) {
				t.Errorf("Allocate = (%q, %v), want (%q, %v)", got, err, row.want, row.wantErr)
			}
		})
	}
}

func seedRanks(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee)
		values ('ACME', 'Acme', 'alice@example.com'), ('OTHER', 'Other', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values
			('ACME-1', 1, 'ACME', 'A', 'First', '{}'),
			('ACME-2', 2, 'ACME', 'E', 'Moving', '{}'),
			('ACME-3', 3, 'ACME', 'M', 'Second', '{}'),
			('ACME-4', 4, 'ACME', 'Z', 'Last', '{}'),
			('OTHER-1', 1, 'OTHER', 'z', 'Other', '{}');
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, id, 'priority', 'public', state, attributes::jsonb, now(), '{}', 0
		from (values
			('priority', 'retired-first', 'gone', '{"rank":"4"}'),
			('priority', 'first', 'live', '{"rank":"A"}'),
			('priority', 'moving', 'live', '{"rank":"E"}'),
			('priority', 'retired', 'gone', '{"rank":"G"}'),
			('priority', 'second', 'live', '{"rank":"M"}'),
			('priority', 'last', 'live', '{"rank":"Z"}'),
			('priority', 'retired-last', 'gone', '{"rank":"b"}'),
			('priority', 'unkeyed', 'live', '{}'),
			('issue', 'other-kind', 'live', '{"rank":"z"}')
		) as fixture(kind, id, state, attributes)
	`); err != nil {
		t.Fatalf("seed the ordered collections: %v", err)
	}
}
