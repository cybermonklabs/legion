package asof_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read that SendBoundedRead sends runs read-only under the bound its caller gave, at the present
// and at a cut, and the connection it ran on keeps neither setting. At a cut it is bound to the
// cut: a project created after it is not in the read, which at the present holds it.
func TestABoundedReadRunsReadOnlyUnderItsBoundAtThePresentAndAtACut(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	var cutAt time.Time
	if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cutAt); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "create a project after the cut", `insert into projects (key, name, default_assignee) values ('CUTP', 'After the cut', 'alice@d.example')`)

	const query = `select current_setting('transaction_read_only'), current_setting('statement_timeout'),
		pg_backend_pid(), (select count(*) from projects where key = $1)`
	for _, at := range []struct {
		name     string
		ctx      context.Context
		projects int
	}{{"at the present", ctx, 1}, {"at the cut", asof.WithCut(ctx, asof.CutAt(cutAt)), 0}} {
		results, err := asof.SendBoundedRead(at.ctx, db.Pool, 7*time.Second, query, "CUTP")
		if err != nil {
			t.Fatalf("%s: SendBoundedRead: %v", at.name, err)
		}
		var readOnly, timeout string
		var backend, projects int
		err = results.QueryRow().Scan(&readOnly, &timeout, &backend, &projects)
		if closed := results.Close(); err != nil || closed != nil {
			t.Fatalf("%s: read: %v, close: %v", at.name, err, closed)
		}
		if readOnly != "on" || timeout != "7s" || projects != at.projects {
			t.Errorf("%s: the read ran with transaction_read_only %s and statement_timeout %s and counted %d projects CUTP, want on, 7s and %d",
				at.name, readOnly, timeout, projects, at.projects)
		}

		for _, connection := range db.Pool.AcquireAllIdle(ctx) {
			var after int
			if err := connection.QueryRow(ctx, query, "CUTP").Scan(&readOnly, &timeout, &after, &projects); err != nil {
				t.Fatal(err)
			}
			connection.Release()
			if after == backend && (readOnly != "off" || timeout == "7s") {
				t.Errorf("%s: the connection kept transaction_read_only %s and statement_timeout %s after the read", at.name, readOnly, timeout)
			}
		}
	}
}
