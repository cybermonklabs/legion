package store_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pmUndoneCopy(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `delete from priority_members where issue_key='BETA-1';update issues set project_key='ACME',number=9 where key='BETA-1'`)
	h := pmHoldBatch(t, db, false, "write_commit")
	pmExec(t, db.Pool, `update issues set project_key='BETA',number=1 where key='BETA-1'`)
	if n := pmDrain(t, db); n != 0 {
		t.Fatalf("old committed copy was already right; drain rewrote=%d", n)
	}
	h.finish(t)
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
	if pmPending(t, db) == 0 {
		t.Fatal("batch committed a changed copy without recording its own debt")
	}
	if n := pmDrain(t, db); n != 1 {
		t.Fatalf("late batch copy rewrote=%d, want one", n)
	}
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
}

// Pause the locking statement after it has its snapshot, inside its chain predicate, not before
// the statement is sent. The replacement uses the real reparent/recompute and every base trigger.
func pmSnapshotRace(t *testing.T, replacement, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	pmExec(t, db.Pool, `alter function priority_members_chain_projects(text,text) rename to priority_members_chain_projects_without_pause;
		create function priority_members_chain_projects(p_priority_id text,p_issue_key text) returns text[]
		language plpgsql stable security invoker set search_path=pg_catalog,public as $$
		begin
		 if current_setting('application_name')='priority-copy-snapshot-test'
		    and current_setting('dispatch.priority_member_upkeep',true)='on'
		    and p_issue_key='GAMMA-1' and coalesce(current_setting('dispatch.priority_snapshot_paused',true),'')<> 'done' then
		  perform set_config('dispatch.priority_snapshot_paused','done',true);
		  perform pg_advisory_xact_lock(178233,1);
		 end if;
		 return public.priority_members_chain_projects_without_pause(p_priority_id,p_issue_key);
		end $$`)
	holder := pmBegin(t, db)
	pmExec(t, holder, `select pg_advisory_xact_lock(178233,1)`)
	gate := storetest.NewStatementGate()
	pidReady := make(chan uint32, 1)
	atCommit := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	commits := 0
	gate.Arm(func(d pgx.TraceQueryStartData) bool {
		if strings.Contains(d.SQL, "with locked as materialized") {
			return true
		}
		return false
	}, func(_ context.Context, c *pgx.Conn) { pidReady <- c.PgConn().PID() })
	traced := storetest.Reopened(t, db, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = &pmSnapshotTrace{gate: gate, commits: &commits, atCommit: atCommit, release: release}
		config.ConnConfig.RuntimeParams["application_name"] = "priority-copy-snapshot-test"
	})
	answer := make(chan pmBatchAnswer, 1)
	result := make(chan error, 1)
	go func() { r, n, s, e := pmBatch(t, traced, drain); answer <- pmBatchAnswer{r, n, s, e}; result <- e }()
	pid := testwait.Receive(t, "the snapshot-taking batch's backend", pidReady)
	if _, early := storetest.WaitForQueuedBehind(t, holder, pid, result); early {
		t.Fatal("snapshot hook did not wait inside the statement")
	}
	var xmin string
	if replacement {
		pmExec(t, db.Pool, `update issues set parent_key='ACME-1' where key='GAMMA-1'`)
		if err := db.Pool.QueryRow(t.Context(), `select xmin::text from priority_members where issue_key='GAMMA-1'`).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
	} else {
		if n := pmDrain(t, db); n != 1 {
			t.Fatalf("concurrent drain repaired=%d", n)
		}
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the locking statement to reach its commit", atCommit)
	if !replacement {
		probe := pmBegin(t, db)
		if _, err := probe.Exec(t.Context(), `select from priority_members where issue_key='GAMMA-1' for update nowait`); !isPGCode(err, "55P03") {
			t.Fatalf("EPQ did not retain the updated row lock: %v", err)
		}
		_ = probe.Rollback(t.Context())
	}
	free()
	got := testwait.Receive(t, "the snapshot batch to return", answer)
	if got.err != nil || got.rewritten != 0 || (!drain && got.skipped != 1) {
		t.Fatalf("snapshot batch=%+v", got)
	}
	if replacement {
		var after string
		if err := db.Pool.QueryRow(t.Context(), `select xmin::text from priority_members where issue_key='GAMMA-1'`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != xmin {
			t.Fatal("batch rewrote the recompute's replacement row")
		}
		pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
	} else {
		pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	}
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type pmSnapshotTrace struct {
	gate     *storetest.StatementGate
	commits  *int
	atCommit chan<- struct{}
	release  <-chan struct{}
}

func (p *pmSnapshotTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	ctx = p.gate.TraceQueryStart(ctx, c, d)
	if d.SQL == "commit" {
		*p.commits++
		if *p.commits == 2 {
			p.atCommit <- struct{}{}
			select {
			case <-p.release:
			case <-ctx.Done():
			}
		}
	}
	return ctx
}
func (p *pmSnapshotTrace) TraceQueryEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryEndData) {
	p.gate.TraceQueryEnd(ctx, c, d)
}

func pmRepairedSnapshot(t *testing.T) { pmSnapshotRace(t, false, false) }
