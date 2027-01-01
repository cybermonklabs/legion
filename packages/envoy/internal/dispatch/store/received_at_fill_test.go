package store

import (
	"testing"
	"time"
)

const (
	// receivedAtIndexVersion is the migration just before the fill of received_at.
	receivedAtIndexVersion = 20261231063454
	receivedAtFillVersion  = 20261231063455
)

// A report stored before 20261231063453 took the time that migration ran as received_at. The fill
// gives each waiting report the time Dispatch received it: its acceptance event's time, or, for a
// report an import converted from a handoff, the handoff's time. A waiting report with neither,
// and a decided report, keep the migration's time.
func TestTheReceivedAtFillGivesEachWaitingReportTheTimeDispatchReceivedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, receivedAtIndexVersion)
	execFixture(t, ctx, db, "file the issue, a launch of each run and a handoff", `
		insert into projects (key, name, default_assignee) values ('FILL', 'Fill', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FILL-1', 'FILL', 1, 'Fill', '{"kind":"user","id":"alice"}', 'F1');
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select 'FILL-1', ('00000000-0000-4000-8000-0000000000f' || n)::uuid, 1, 'test', 'tester', 0, n, 'ses_fill_' || n, gen_random_uuid()
		from generate_series(1, 4) n;
		insert into handoffs (id, issue_key, phase, version, body, author, created_at)
		values ('00000000-0000-4000-8000-00000000f0a2', 'FILL-1', 'test', 1, 'Test recorded', '{"kind":"user","id":"alice"}',
			now() - interval '20 minutes');`)
	reports := []struct {
		name, receipt, decision, handoff string
		accepted                         time.Duration
	}{
		{name: "native waiting", receipt: "00000000-0000-4000-8000-00000000f0b1", decision: "waiting", accepted: 30 * time.Minute},
		{name: "imported waiting", receipt: "00000000-0000-4000-8000-00000000f0b2", decision: "waiting", handoff: "00000000-0000-4000-8000-00000000f0a2"},
		{name: "waiting with no evidence", receipt: "00000000-0000-4000-8000-00000000f0b3", decision: "waiting"},
		{name: "decided", receipt: "00000000-0000-4000-8000-00000000f0b4", decision: "pass", accepted: 40 * time.Minute},
	}
	for i, r := range reports {
		execFixture(t, ctx, db, "store the "+r.name+" report", `
			insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id, state, task_decision)
			values ($1::uuid, 'FILL-1', ('00000000-0000-4000-8000-0000000000f' || $2::int)::uuid, 1, 'Test recorded', 'pass', $3, '{}',
				nullif($4, '')::uuid, 'accepted', $5)`, r.receipt, i+1, "0123456789abcdef0123456789abcdef01234567", r.handoff, r.decision)
		if r.accepted == 0 {
			continue
		}
		execFixture(t, ctx, db, "accept the "+r.name+" report", `
			with owner as (select key, last_seq from issues where key = 'FILL-1' for no key update),
			appended as (
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select key, last_seq + 1, 'workflow.report.accepted', '{"kind":"user","id":"alice"}',
					jsonb_build_object('run', ('00000000-0000-4000-8000-0000000000f' || $2::int), 'receipt', $1::text), false,
					now() - make_interval(secs => $3::double precision)
				from owner
				returning seq)
			update issues set last_seq = appended.seq from appended where issues.key = 'FILL-1'`,
			r.receipt, i+1, r.accepted.Seconds())
	}
	before := map[string]time.Time{}
	for _, r := range reports {
		var at time.Time
		if err := db.Pool.QueryRow(ctx, `select received_at from workflow_run_reports where id = $1::uuid`, r.receipt).Scan(&at); err != nil {
			t.Fatalf("read the %s report's received_at before the fill: %v", r.name, err)
		}
		before[r.receipt] = at
	}

	if err := db.MigrateThrough(ctx, receivedAtFillVersion); err != nil {
		t.Fatalf("migrate through %d: %v", receivedAtFillVersion, err)
	}

	var accepted, handedOff time.Time
	if err := db.Pool.QueryRow(ctx, `select
			(select created_at from events where issue_key = 'FILL-1' and payload->>'receipt' = $1),
			(select created_at from handoffs where id = $2::uuid)`,
		reports[0].receipt, reports[1].handoff).Scan(&accepted, &handedOff); err != nil {
		t.Fatalf("read the acceptance event's and the handoff's times: %v", err)
	}
	want := map[string]time.Time{
		reports[0].receipt: accepted,
		reports[1].receipt: handedOff,
		reports[2].receipt: before[reports[2].receipt],
		reports[3].receipt: before[reports[3].receipt],
	}
	for _, r := range reports {
		var got time.Time
		if err := db.Pool.QueryRow(ctx, `select received_at from workflow_run_reports where id = $1::uuid`, r.receipt).Scan(&got); err != nil {
			t.Fatalf("read the %s report's received_at after the fill: %v", r.name, err)
		}
		if !got.Equal(want[r.receipt]) {
			t.Errorf("the %s report has received_at %s after the fill, want %s (before it: %s)",
				r.name, got.Format(time.RFC3339Nano), want[r.receipt].Format(time.RFC3339Nano), before[r.receipt].Format(time.RFC3339Nano))
		}
	}
	if !accepted.Before(before[reports[0].receipt]) || !handedOff.Before(before[reports[1].receipt]) {
		t.Fatalf("premise: the acceptance event at %s and the handoff at %s are not before the migration's times %s and %s",
			accepted, handedOff, before[reports[0].receipt], before[reports[1].receipt])
	}
}
