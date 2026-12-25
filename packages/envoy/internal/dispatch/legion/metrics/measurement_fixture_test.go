package metrics

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	measurementTreeIssues       = 4
	measurementOtherIssues      = 32
	measurementTreeEvents       = 1024
	measurementOtherEvents      = 64
	measurementQuietIssueEvents = 8
)

func seedMetricsMeasurements(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const project = "MEAS"
	keys := seedIssues(t, ctx, pool, project, measurementTreeIssues+measurementOtherIssues+1)
	mustExec(t, ctx, pool, "set up the measurement issue tree", `
		update issues
		set parent_key = case when number between 2 and $2 then $3::text end,
		    status = 'in_progress', created_at = created_at - interval '1 day'
		where project_key = $1`, project, measurementTreeIssues, keys[0])

	// The measured tree needs many events per answer to distinguish the two layouts.
	// Matching events on the other roots keep an unscoped read from matching the oracle.
	mustExec(t, ctx, pool, "seed measurement event history", `
		with seeded as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select i.key, s,
				case s
					when 1 then 'issue.created'
					when 2 then 'issue.updated'
					when 3 then 'ask.opened'
					when 4 then 'ask.answered'
					when 5 then 'ask.handed_back'
					when 6 then 'ask.resolved'
					else 'comment.created'
				end,
				case
					when s in (1, 4, 5) or (s > 6 and s % 3 = 0) then '{"kind":"user","id":"alice"}'::jsonb
					else jsonb_build_object('kind', 'session', 'id', 'measurement-session-' || (s % 2))
				end,
				case
					when s = 1 then '{"status":"triage"}'::jsonb
					when s = 2 then '{"status":"in_progress"}'::jsonb
					when s between 3 and 6 then jsonb_build_object('id', '00000000-0000-0000-0000-' || lpad(to_hex(i.number), 12, '0'))
					else '{}'::jsonb
				end,
				false, i.created_at + (s - 1) * interval '1 second'
			from issues i
			cross join lateral generate_series(1, case
				when i.number <= $2 then $3::int
				when i.number <= $2 + $4::int then $5::int
				else $6::int
			end) as s
			where i.project_key = $1
			order by i.number, s
			returning issue_key, seq, created_at
		), last_events as (
			select distinct on (issue_key) issue_key, seq, created_at from seeded order by issue_key, seq desc
		)
		update issues i
		set last_seq = l.seq, last_event_at = l.created_at, last_event_at_seq = l.seq, updated_at = l.created_at
		from last_events l where i.key = l.issue_key`,
		project, measurementTreeIssues, measurementTreeEvents, measurementOtherIssues, measurementOtherEvents, measurementQuietIssueEvents)
	t.Logf("seeded %d issues and %d events: %d events per issue in the %d-issue measured tree, %d per issue on %d other roots, and %d on the quiet root",
		len(keys), measurementTreeIssues*measurementTreeEvents+measurementOtherIssues*measurementOtherEvents+measurementQuietIssueEvents,
		measurementTreeEvents, measurementTreeIssues, measurementOtherEvents, measurementOtherIssues, measurementQuietIssueEvents)
}

func metricsMeasurementProject(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var project string
	if err := pool.QueryRow(ctx, `
		select project_key from issues group by project_key order by count(*) desc, project_key limit 1`).Scan(&project); err != nil {
		t.Fatalf("find the project with the most issues: %v", err)
	}
	return project
}
