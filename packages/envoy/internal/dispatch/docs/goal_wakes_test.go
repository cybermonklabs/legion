package docs

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestGoalWakeWorkerFiresEachTerminalSourceAndRepeatsOnlyUntilTheHolderWrites(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	service := New(Deps{Store: db, Events: events.NewBroker()})
	t.Cleanup(func() { _ = service.Shutdown(t.Context()) })
	ctx := t.Context()
	const issue, holder = "WK-1", "wake-session"
	const answerAsk = "00000000-0000-4000-8000-000000000001"
	const resolveAsk = "00000000-0000-4000-8000-000000000002"
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, owner, default_assignee) values ('WK', 'Wake', 'alice', 'alice');
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('WK-1', 'WK', 1, 'Waits for a goal', 'in_progress', 'U', '{"kind":"user","id":"alice"}'),
		       ('WK-2', 'WK', 2, 'Another issue', 'in_progress', 'V', '{"kind":"user","id":"alice"}');
		insert into dispatch_goals (issue_key, holder_kind, holder_session, started_by, started_at)
		values ('WK-1', 'session', 'goal-session', '{"kind":"user","id":"alice"}', clock_timestamp());
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		values ('Acme/Widget', 3, 'head-3', 'topic', 'main', 'open'),
		       ('Acme/Widget', 4, 'head-4', 'topic', 'main', 'open'),
		       ('Acme/Widget', 5, 'head-5', 'topic', 'main', 'merged');
	`); err != nil {
		t.Fatal(err)
	}
	checkAt := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	waits := []struct {
		block, kind, ref, terminal string
	}{
		{"answer", "ask", answerAsk, "ask_answered"},
		{"resolve", "ask", resolveAsk, "ask_resolved"},
		{"close", "issue", "WK-2", "issue_done"},
		{"merge", "pull_request", "acme/widget#3", "pr_merged"},
		{"close-pr", "pull_request", "acme/widget#4", "pr_closed"},
		{"past-pr", "pull_request", "acme/widget#5", "pr_merged"},
		{"time", "time", "", ""},
	}
	for _, wait := range waits {
		if _, err := db.Pool.Exec(ctx, `
			insert into plan_owner_items (issue_key, block_id, title, state, holder_session, waits_on, check_at, updated_at, updated_by)
			values ($1, $2, $2, 'waiting', $3, $4, $5, clock_timestamp(), '{"kind":"session","id":"wake-session","proven":true}')
		`, issue, wait.block, holder, OwnerItemWait{Kind: OwnerItemWaitKind(wait.kind), Ref: wait.ref}, checkAt); err != nil {
			t.Fatal(err)
		}
	}
	// A previously ended PR is the positive control for the initial probe.
	if err := service.sendDueGoalWakes(ctx, checkAt.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	appendTerminal := func(owner, kind, id string) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		event := model.Event{IssueKey: &owner, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]string{"id": id}}
		if _, err := service.events.Append(ctx, tx, event); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	appendTerminal(issue, "ask.answered", answerAsk)
	appendTerminal(issue, "ask.resolved", resolveAsk)
	appendTerminal("WK-2", "issue.closed", "WK-2")
	// The close can commit after the initial wait probe, even when its event was
	// timestamped earlier than the wait. The terminal row is authoritative now.
	if _, err := db.Pool.Exec(ctx, `
		update issues set status = 'done' where key = 'WK-2';
		update plan_goal_wait_inputs set happened_at = happened_at - interval '1 hour' where kind = 'issue' and ref = 'WK-2';
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update pull_request_heads set state = 'merged' where number = 3;
		update pull_request_heads set state = 'closed' where number = 4`); err != nil {
		t.Fatal(err)
	}
	expectPass := func(at time.Time, want map[string]int) {
		t.Helper()
		if err := service.sendDueGoalWakes(ctx, at); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Pool.Query(ctx, `select i.block_id, w.reason, count(*), bool_and(
			e.type = 'goal.wake' and not e.notify and e.payload->>'wake_id' = w.wake_id::text
			and e.payload->>'item_id' = w.item_id::text and (e.payload->>'revision')::bigint = w.revision
			and w.holder_session = $1 and not w.architect_route)
			from plan_goal_wakes w join events e on e.id = w.event_id join plan_owner_items i on i.item_id = w.item_id
			group by i.block_id, w.reason`, holder)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]int{}
		for rows.Next() {
			var block, reason string
			var count int
			var valid bool
			if err := rows.Scan(&block, &reason, &count, &valid); err != nil {
				t.Fatal(err)
			}
			if !valid {
				t.Errorf("%s %s has wrong event identity, recipient, or notification", block, reason)
			}
			got[block+":"+reason] = count
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("wakes at %s: got %v, want %v", at, got, want)
		}
	}
	want := map[string]int{}
	for _, wait := range waits {
		if wait.terminal != "" {
			want[wait.block+":"+wait.terminal] = 1
		}
	}
	expectPass(checkAt.Add(-time.Minute), want)
	for _, wait := range waits {
		want[wait.block+":check_due"] = 1
	}
	expectPass(checkAt, want)
	for _, wait := range waits {
		want[wait.block+":check_repeat"] = 1
	}
	expectPass(checkAt.Add(time.Hour), want)
	if _, err := db.Pool.Exec(ctx, `update plan_owner_items
		set revision = revision + 1, updated_at = $2, updated_by = '{"kind":"session","id":"wake-session","proven":true}'
		where issue_key = $1 and block_id = 'time'`, issue, checkAt.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update plan_owner_items
		set revision = revision + 1, updated_at = $2,
		    updated_by = '{"kind":"user","id":"alice","proven":true,"act":{"session":"wake-session"}}'
		where issue_key = $1 and block_id = 'past-pr'`, issue, checkAt.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, wait := range waits {
		if wait.block != "time" {
			want[wait.block+":check_repeat"] = 2
		}
	}
	expectPass(checkAt.Add(2*time.Hour), want)
	expectPass(checkAt.Add(2*time.Hour), want)
}
