package pgmigrate

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestExecIndexDropDropsOneIndexConcurrently: the drop removes the one index it names, a name that
// needs quoting included, and leaves the table's other index; behind a writer's open transaction it
// waits for that transaction as DROP INDEX CONCURRENTLY does, on the writer's virtual transaction
// ID, holding SHARE UPDATE EXCLUSIVE beside the writer's ROW EXCLUSIVE, where a plain DROP INDEX
// would queue for ACCESS EXCLUSIVE on the table; and a drop of an index that is gone returns nil.
// The Locking's clock is a fake the row never moves, so the lock watch never dials the database.
func TestExecIndexDropDropsOneIndexConcurrently(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, `create table things (kind text, other text); create index "Things Kind" on things (kind); create index things_other on things (other)`); err != nil {
		t.Fatal(err)
	}
	kind, other := indexState(t, ctx, conn, "Things Kind"), indexState(t, ctx, conn, "things_other")
	if kind.OID == 0 || other.OID == 0 {
		t.Fatalf("the fixture's indexes are %+v and %+v, want both there", kind, other)
	}
	writer := connect(t, ctx, url)
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `insert into things values ('a', 'b')`); err != nil {
		t.Fatal(err)
	}
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	drop := IndexDrop{Name: "drop Things Kind", Schema: "public", Index: "Things Kind"}
	done := make(chan error, 1)
	go func() { done <- locking.ExecIndexDrop(ctx, conn, drop, nil) }()
	observer := connect(t, ctx, url)
	pid := conn.PgConn().PID()
	testwait.Until(t, "the drop waiting on the writer's virtual transaction ID", func() (string, bool) {
		var waits, tableLock string
		if err := observer.QueryRow(ctx, `select
			coalesce((select string_agg(locktype || ' ' || mode, ', ') from pg_locks where pid = $1 and not granted), ''),
			coalesce((select string_agg(mode, ', ') from pg_locks where pid = $1 and granted and relation = 'things'::regclass), '')`,
			pid).Scan(&waits, &tableLock); err != nil {
			t.Fatal(err)
		}
		holds := waits == "virtualxid ShareLock" && tableLock == "ShareUpdateExclusiveLock"
		if !holds {
			// The writer's open transaction keeps a concurrent drop waiting, so a drop that has
			// returned before it was seen waiting never waited behind the writer.
			select {
			case err := <-done:
				t.Fatalf("ExecIndexDrop returned %v before it was seen waiting behind the writer's transaction", err)
			default:
			}
		}
		return fmt.Sprintf("waits for %q, holds %q on things", waits, tableLock), holds
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the drop's end", done); err != nil {
		t.Fatalf("ExecIndexDrop = %v, want the index dropped", err)
	}
	if got := indexState(t, ctx, conn, "Things Kind"); got != (relation{}) {
		t.Fatalf("after the drop \"Things Kind\" is %+v, want no relation of that name", got)
	}
	if got := indexState(t, ctx, conn, "things_other"); got != other {
		t.Fatalf("after the drop things_other is %+v, want it untouched (%+v)", got, other)
	}
	if err := locking.ExecIndexDrop(ctx, conn, drop, nil); err != nil {
		t.Fatalf("a drop of the index that is gone = %v, want nil", err)
	}
}
