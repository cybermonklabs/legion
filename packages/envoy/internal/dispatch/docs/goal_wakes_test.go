package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoalWaitArmsAProbeAndACheckUntilTheGoalEnds(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, owner, default_assignee) values ('WK', 'Wake', 'alice', 'alice');
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('WK-1', 'WK', 1, 'Wait for the response', 'in_progress', 'U', '{"kind":"user","id":"alice"}');
		insert into dispatch_goals (issue_key, holder_kind, holder_session, started_by, started_at)
		values ('WK-1', 'session', 'wake-session', '{"kind":"user","id":"alice"}', clock_timestamp());
	`); err != nil {
		t.Fatal(err)
	}
	check := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	var itemID string
	if err := db.Pool.QueryRow(ctx, `
		insert into plan_owner_items (issue_key, block_id, title, state, holder_session, waits_on, check_at, updated_at, updated_by)
		values ('WK-1', 'review', 'Review the report', 'waiting', 'wake-session', '{"kind":"issue","ref":"WK-2"}', $1, clock_timestamp(), '{"kind":"session","id":"wake-session"}')
		returning item_id::text`, check).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	var pending, probes int
	var checkAt *time.Time
	if err := db.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where terminal), max(due_at) filter (where not terminal)
		from plan_goal_wakes where item_id = $1 and event_id is null`, itemID).Scan(&pending, &probes, &checkAt); err != nil {
		t.Fatal(err)
	}
	if pending != 2 || probes != 1 || checkAt == nil || !checkAt.Equal(check) {
		t.Fatalf("waiting item armed %d rows including %d terminal probes and check %v, want one probe and one check at %s", pending, probes, checkAt, check)
	}
	if _, err := db.Pool.Exec(ctx, `update dispatch_goals set ended_at = clock_timestamp(), end_reason = 'stopped' where issue_key = 'WK-1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) from plan_goal_wakes where item_id = $1 and event_id is null`, itemID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("ended goal left %d pending rows: %v", pending, err)
	}
}
