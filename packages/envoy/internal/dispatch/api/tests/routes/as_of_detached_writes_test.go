//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACountedAsOfReadReturnsAfterTheWorkItDetaches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	caller := rig.Callers(t)[1]
	testserver.AwaitBackgroundWrites(t, rig.Served)

	lock, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table search_records in share mode`); err != nil {
		t.Fatalf("lock search_records in share mode: %v", err)
	}
	var holder uint32
	if err := lock.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatalf("read the lock's backend: %v", err)
	}
	answered := make(chan apitest.AsOfAnswer, 1)
	t.Cleanup(func() {
		_ = lock.Rollback(context.Background())
		testwait.ReceiveInCleanup(t, "the counted read's answer", answered)
	})
	rig.Statements.Take()
	reading := make(chan uint64, 1)
	go func() {
		defer close(answered)
		reading <- goroutinetest.ID()
		answered <- rig.Read(t, caller, "/api/v1/search?q=detachedwrites", true)
	}()
	testwait.UntilBeforeAnswer(t, "the search's record insert to wait on the share lock", "the counted read", answered, func() (error, bool) {
		var waiting int
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where not l.granted and l.relation = 'search_records'::regclass
			  and l.database = (select oid from pg_database where datname = current_database())
			  and $1 = any(pg_blocking_pids(l.pid))
			  and lower(a.query) like '%insert into search_records%'`, holder).Scan(&waiting)
		return err, err == nil && waiting > 0
	})
	apitest.AwaitParked(t, "the counted read", <-reading, "select", "testserver.AwaitBackgroundWrites", func() string {
		if len(answered) > 0 {
			return "the counted read returned while the insert it detached still waited on the share lock"
		}
		return ""
	})

	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("release the share lock: %v", err)
	}
	answer := testwait.Receive(t, "the counted read's answer", answered)
	stillRunning := testserver.DetachedWorkRuns(rig.Served)
	statements := rig.Statements.Take()

	if answer.Status != http.StatusOK {
		t.Fatalf("the search answered %d %s, want 200", answer.Status, answer.Body)
	}
	if stillRunning {
		t.Errorf("the counted read returned with the server's detached work still running: the statements the harness takes for it close before that work writes")
	}
	for _, statement := range statements {
		if strings.Contains(strings.ToLower(statement), "insert into search_records") {
			return
		}
	}
	t.Errorf("the harness took %d statements for the read and no insert into search_records, the search's own record: a write the read leaves to the server's detached work is outside the window asOfReadWrites reads; statements: %q", len(statements), statements)
}
