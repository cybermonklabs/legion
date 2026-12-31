package outbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestAHiddenSourceCompletesItsUnansweredInlinePairWithEverySibling(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	ctx := t.Context()
	if _, err := scene.database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'AA';
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('AA-2', 'AA', 2, 'local target', 'open', '{"kind":"user","id":"alice"}', 'b'),
		       ('BB-2', 'BB', 2, 'new foreign target', 'open', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
	recordInlineBB1Wake(t, scene.database, source.ID)
	activateStateOnly(t, scene.database)
	scene.outbox.deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
		return []string{"BB-1", "BB-2", "AA-2"}, nil
	})
	scene.scan(t).await(t)
	if sourceRow := readTaskWakeDelivery(t, scene.database, source.ID); sourceRow.publishedAt == nil || !slices.Contains(sourceRow.destinations, "private.AA.notifications.dispatch.issue.AA.AA-2.workflow.task.dependency_changed") {
		t.Fatalf("the source was not published with its same-project wake: %+v", sourceRow)
	}
	var published []string
	if err := scene.database.Pool.QueryRow(ctx, `select coalesce(array_agg(r.target_issue order by r.target_issue), '{}')
		from outbox_task_reconciliations r join event_delivery e on e.id = r.target_event_id
		where r.source_event_id = $1 and e.published_at is not null`, source.ID).Scan(&published); err != nil || !slices.Equal(published, []string{"BB-1", "BB-2"}) {
		t.Fatalf("target events published for %v, want BB-1 and BB-2: %v", published, err)
	}
	var woken []string
	for _, message := range streamMessages(t, scene.conn) {
		if !strings.HasPrefix(message.Subject, "private.BB.") {
			continue
		}
		if recordEnvelope(t, message.Data).EventID == events.EnvelopeEventID(source.ID) {
			t.Fatalf("the hidden source's event id reached %s", message.Subject)
		}
		woken = append(woken, message.Subject)
	}
	slices.Sort(woken)
	if want := []string{"private.BB." + inlineBB1Wake, "private.BB.notifications.dispatch.issue.BB.BB-2.workflow.task.dependency_changed"}; !slices.Equal(woken, want) {
		t.Fatalf("foreign wakes stored on %v, want %v", woken, want)
	}
}

func TestBusyWakeLocksLeaveUnrelatedOwnerPublishedBeforeRelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		visibility string
		stateOnly  bool
		busy       bool
		lock       func(context.Context, pgx.Tx, int64) error
	}{
		{"all-public project", model.ProjectPublic, false, false, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("BB"))
		}},
		{"private project", model.ProjectPrivate, true, false, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("BB"))
		}},
		{"issue patch order", model.ProjectPrivate, true, true, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.IssueOwner("BB-1"))
		}},
		{"source completion row", model.ProjectPrivate, false, true, func(ctx context.Context, tx pgx.Tx, id int64) error {
			_, err := tx.Exec(ctx, `select id from events where id = $1 for update`, id)
			return err
		}},
		{"authoritative source completion row", model.ProjectPrivate, true, true, func(ctx context.Context, tx pgx.Tx, id int64) error {
			_, err := tx.Exec(ctx, `select id from event_delivery_state where id = $1 for update`, id)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			timers := clocktest.New(time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC))
			scene := newLaneScene(t, bus.WithWindowClock(timers))
			seedRecordProjects(t, scene.database)
			if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key in ('AA', 'BB')`, row.visibility); err != nil {
				t.Fatal(err)
			}
			if _, err := scene.database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('AA-2', 'AA', 2, 'unrelated owner', 'open', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
				t.Fatal(err)
			}
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
			later := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: "issue.updated",
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
			unrelated := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-2"), Type: "issue.updated",
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
			if row.stateOnly {
				activateStateOnly(t, scene.database)
			}
			readDelivery := func(id int64) eventRow {
				t.Helper()
				var got eventRow
				if err := scene.database.Pool.QueryRow(t.Context(), `select published_destinations, attempt_count, next_attempt_at, published_at
					from event_delivery where id = $1`, id).Scan(&got.destinations, &got.attempts, &got.nextAttempt, &got.publishedAt); err != nil {
					t.Fatal(err)
				}
				return got
			}
			committed := map[int64][3]string{}
			for _, id := range []int64{source.ID, later.ID, unrelated.ID} {
				committed[id] = committedEvent(t, scene.database, id)
			}
			began := timers.Now()
			timed, move := databaseMoment(t, scene.database, timers)
			pool, err := timed.Pool.Outbox()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			box := New(Deps{Store: &store.Store{Pool: pool}, Publisher: scene.publisher, Broker: scene.broker, Clock: timers,
				TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil })})
			box.instance = scene.outbox.instance
			box.holdClock = timers
			armed := make(chan time.Duration, 8)
			box.afterRetryArmed = func(wait time.Duration) { armed <- wait }
			waiting := make(chan struct{}, 8)
			box.afterServeWait = notify(waiting)
			serveContext, cancel := context.WithCancel(poolguard.ForConcurrentWorker(t.Context()))
			defer cancel()
			hold, _ := box.tryHold(serveContext)
			if hold == nil {
				t.Fatal("publisher did not take its hold")
			}
			defer hold.Release(context.WithoutCancel(serveContext))
			lockContext := poolguard.ForConcurrentWorker(t.Context())
			holder, err := scene.database.Pool.Begin(lockContext)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(lockContext)
			if err := row.lock(lockContext, holder, source.ID); err != nil {
				t.Fatal(err)
			}
			ended := make(chan holdEnd, 1)
			go func() { ended <- box.serve(serveContext, hold, nil) }()
			defer func() {
				cancel()
				testwait.Receive(t, "publisher service to stop", ended)
			}()
			testwait.Receive(t, "publisher to finish its first scan with the lock still held", waiting)
			copies := 2
			if row.visibility == model.ProjectPrivate {
				copies = 1
			}
			if got := readDelivery(unrelated.ID); got.publishedAt == nil || len(got.destinations) != copies {
				t.Fatalf("unrelated owner did not publish and record before release: %+v", got)
			}
			sourceRow := readDelivery(source.ID)
			if sourceRow.attempts != 0 {
				t.Fatalf("contention consumed %d failed-send attempts", sourceRow.attempts)
			}
			var wait time.Duration
			if row.busy {
				if sourceRow.publishedAt != nil {
					t.Fatalf("busy pair was marked complete: %+v", sourceRow)
				}
				if sourceRow.nextAttempt != nil {
					t.Fatalf("contention changed the stored retry schedule: %+v", sourceRow)
				}
				if got := readDelivery(later.ID); got.publishedAt != nil || got.attempts != 0 || got.nextAttempt != nil {
					t.Fatalf("later source-owner event passed the contended source: %+v", got)
				}
				wait = testwait.Receive(t, "publisher's actual contention retry timer", armed)
				if wait <= 0 || wait >= time.Second {
					t.Fatalf("contention retry waits %v, leaving no room inside the 1s bound", wait)
				}
			} else if sourceRow.publishedAt == nil {
				t.Fatalf("project lock delayed a wake that needs no project owner lock: %+v", sourceRow)
			}
			if row.name == "issue patch order" {
				locked, err := store.TryLockOwners(lockContext, holder, store.ProjectOwner("BB"))
				if err != nil || len(locked) != 1 {
					t.Fatalf("publisher retained the project while patch held its issue: %v %v", locked, err)
				}
			}
			if err := holder.Rollback(lockContext); err != nil {
				t.Fatal(err)
			}
			if row.busy {
				move(began.Add(wait))
			}
			testwait.Until(t, "source wake and later owner event completed by the publisher's own retry", func() (bool, bool) {
				published := readDelivery(source.ID).publishedAt != nil &&
					readDelivery(later.ID).publishedAt != nil
				if row.stateOnly {
					var targetPublished bool
					if err := scene.database.Pool.QueryRow(t.Context(), `select exists (
						select from outbox_task_reconciliations r join event_delivery e on e.id = r.target_event_id
						where r.source_event_id = $1 and r.target_issue = 'BB-1' and e.published_at is not null)`, source.ID).Scan(&targetPublished); err != nil {
						t.Fatal(err)
					}
					published = published && targetPublished
				}
				return published, published
			})
			for _, id := range []int64{source.ID, later.ID} {
				if got := readDelivery(id); got.attempts != 0 {
					t.Fatalf("event %d accumulated attempts through contention: %+v", id, got)
				}
			}
			if !row.stateOnly {
				if mapped, inline := readBB1Pair(t, scene.database, source.ID); mapped != 0 || inline != inlineBB1Wake || countBB1Events(t, scene.database) != 0 {
					t.Fatalf("while the previous build may still publish, the pair names event %d and inline wake %q, want the inline wake alone", mapped, inline)
				}
			}
			var sourcePosition, laterPosition int
			for index, message := range streamMessages(t, scene.conn) {
				item := recordEnvelope(t, message.Data)
				switch {
				case strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent):
				case item.EventID == events.EnvelopeEventID(source.ID):
					sourcePosition = index + 1
				case item.EventID == events.EnvelopeEventID(later.ID):
					laterPosition = index + 1
				}
			}
			if sourcePosition == 0 || laterPosition <= sourcePosition {
				t.Fatalf("source/later publication order = %d/%d", sourcePosition, laterPosition)
			}
			if row.stateOnly {
				for id, before := range committed {
					if committedEvent(t, scene.database, id) != before {
						t.Fatalf("state-only contention retry changed committed event %d", id)
					}
				}
			}
		})
	}
}

func TestWakeResolverReportsBusyWithoutWaitingForTheSourceRow(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
	item, _, err := Envelope(source, "")
	if err != nil {
		t.Fatal(err)
	}
	lockContext := poolguard.ForConcurrentWorker(t.Context())
	holder, err := scene.database.Pool.Begin(lockContext)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(lockContext)
	if _, err := holder.Exec(lockContext, `select id from events where id = $1 for update`, source.ID); err != nil {
		t.Fatal(err)
	}
	_, err = taskWakeDestinations(t.Context(), scene.outbox.deps, &batchEvent{pendingEvent: pendingEvent{event: source}, item: item}, []taskDependentIssue{{project: "BB", issue: "BB-1"}})
	if !errors.Is(err, errTaskWakeSourceBusy) {
		t.Fatalf("source row wait was not classified without waiting: %v", err)
	}
}

func TestTaskWakePairResolutionUsesOnlyItsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
	target := taskDependentIssue{project: "BB", issue: "BB-1"}
	snapshot, err := scene.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Rollback(t.Context())
	before, err := readTaskWakePlan(t.Context(), snapshot, source.ID, target, true)
	if err != nil || before.mode != taskWakeAppend {
		t.Fatalf("hidden pair snapshot = %+v: %v", before, err)
	}
	var mappings, targets int
	if err := snapshot.QueryRow(t.Context(), `select (select count(*) from outbox_task_reconciliations),
		(select count(*) from events where type = 'workflow.task.dependency_changed')`).Scan(&mappings, &targets); err != nil || mappings != 0 || targets != 0 {
		t.Fatalf("snapshot resolution wrote mappings=%d targets=%d: %v", mappings, targets, err)
	}
	writer := poolguard.ForConcurrentWorker(t.Context())
	var mapped model.Event
	if err := pgx.BeginFunc(writer, scene.database.Pool, func(tx pgx.Tx) error {
		var err error
		mapped, err = appendTaskReconciliation(writer, tx, scene.broker, source.ID, target)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after, err := readTaskWakePlan(t.Context(), snapshot, source.ID, target, true)
	if err != nil || after.mode != taskWakeAppend {
		t.Fatalf("snapshot read escaped to current pair state: %+v %v", after, err)
	}
	if err := snapshot.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fresh, err := readTaskWakePlan(t.Context(), scene.database.Pool, source.ID, target, true); err != nil || fresh.mode != taskWakeMapped || fresh.targetID != mapped.ID {
		t.Fatalf("fresh read did not see the mapped pair: %+v %v", fresh, err)
	}
}

func TestHiddenReconciliationRestoresLockTimeoutBeforeAppendAndConcurrentCommit(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA';
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('AA-2', 'AA', 2, 'other writer', '{"kind":"user","id":"alice"}', 'b');
		create table test_wake_timeouts (phase text not null, held text not null);
		create function test_wake_append_timeout() returns trigger language plpgsql as $$
		begin
			if new.type = 'workflow.task.dependency_changed' then
				insert into test_wake_timeouts values ('append', current_setting('lock_timeout'));
			end if;
			return new;
		end $$;
		create trigger test_wake_append_timeout before insert on events for each row
			execute function test_wake_append_timeout();
		create function test_wake_commit_timeout() returns trigger language plpgsql as $$
		begin
			if new.type = 'workflow.task.dependency_changed' or new.issue_key = 'AA-2' then
				if current_setting('lock_timeout') = '1ms' then
					raise exception 'bounded probe timeout leaked into event commit';
				end if;
				insert into test_wake_timeouts values ('commit', current_setting('lock_timeout'));
				perform pg_advisory_xact_lock_shared(71770901);
			end if;
			return new;
		end $$;
		create constraint trigger test_wake_commit_timeout after insert on events
			deferrable initially deferred for each row execute function test_wake_commit_timeout()`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
	activateStateOnly(t, scene.database)
	item, _, err := Envelope(source, "")
	if err != nil {
		t.Fatal(err)
	}
	var normal string
	if err := scene.outbox.deps.Store.Pool.QueryRow(t.Context(), `show lock_timeout`).Scan(&normal); err != nil {
		t.Fatal(err)
	}
	controlContext := poolguard.ForConcurrentWorker(t.Context())
	control, err := scene.database.Pool.Begin(controlContext)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(controlContext)
	if _, err := control.Exec(controlContext, `select pg_advisory_xact_lock(71770901)`); err != nil {
		t.Fatal(err)
	}
	targetDone := make(chan error, 1)
	go func() {
		_, err := taskWakeDestinations(poolguard.ForConcurrentWorker(t.Context()), scene.outbox.deps,
			&batchEvent{pendingEvent: pendingEvent{event: source}, item: item}, []taskDependentIssue{{project: "BB", issue: "BB-1"}})
		targetDone <- err
	}()
	writerDone := make(chan error, 1)
	go func() {
		ctx := poolguard.ForConcurrentWorker(t.Context())
		writerDone <- pgx.BeginFunc(ctx, scene.database.Pool, func(tx pgx.Tx) error {
			_, err := events.NewBroker().Append(ctx, tx, model.Event{IssueKey: new("AA-2"), Type: "issue.updated",
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
			return err
		})
	}()
	testwait.Until(t, "target and ordinary event commits both waiting at the deferred commit gate", func() (int, bool) {
		select {
		case err := <-targetDone:
			t.Fatalf("target commit returned before competing event commits were released: %v", err)
		case err := <-writerDone:
			t.Fatalf("ordinary event commit returned before release: %v", err)
		default:
		}
		waiting, err := storetest.LockWaiters(controlContext, control)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 2
	})
	if err := control.Rollback(controlContext); err != nil {
		t.Fatal(err)
	}
	for label, done := range map[string]<-chan error{"target": targetDone, "ordinary": writerDone} {
		if err := testwait.Receive(t, label+" event commit after the shared gate was released", done); err != nil {
			t.Fatalf("%s event commit rolled back under contention: %v", label, err)
		}
	}
	var appendTimeout string
	if err := scene.database.Pool.QueryRow(t.Context(), `select held from test_wake_timeouts where phase = 'append'`).Scan(&appendTimeout); err != nil || appendTimeout != normal {
		t.Fatalf("target append timeout = %q, want original %q: %v", appendTimeout, normal, err)
	}
	var commits, pairs int
	if err := scene.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from test_wake_timeouts where phase = 'commit'),
		(select count(*) from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null)`, source.ID).Scan(&commits, &pairs); err != nil || commits != 2 || pairs != 1 {
		t.Fatalf("concurrent commits=%d target pairs=%d, want two commits and one pair: %v", commits, pairs, err)
	}
	var incorrect int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from test_wake_timeouts where held <> $1`, normal).Scan(&incorrect); err != nil || incorrect != 0 {
		t.Fatalf("%d append/commit observations used a changed lock timeout: %v", incorrect, err)
	}
}

func TestTaskReconciliationProbeRestoresTimeoutOnEveryEarlyExit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		lock      func(context.Context, pgx.Tx, int64) error
		completed bool
		legacy    bool
		want      error
	}{
		{name: "target owner busy", want: errTaskWakePairBusy, lock: func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.IssueOwner("BB-1"))
		}},
		{name: "target row busy", want: errTaskWakePairBusy, lock: func(ctx context.Context, tx pgx.Tx, _ int64) error {
			_, err := tx.Exec(ctx, `select key from issues where key = 'BB-1' for update`)
			return err
		}},
		{name: "source row busy", want: errTaskWakeSourceBusy, lock: func(ctx context.Context, tx pgx.Tx, id int64) error {
			_, err := tx.Exec(ctx, `select id from events where id = $1 for update`, id)
			return err
		}},
		{name: "authoritative source row busy", want: errTaskWakeSourceBusy, lock: func(ctx context.Context, tx pgx.Tx, id int64) error {
			_, err := tx.Exec(ctx, `select id from event_delivery_state where id = $1 for update`, id)
			return err
		}},
		{name: "completed wake association after probe", completed: true},
		{name: "legacy completed wake association after probe", completed: true, legacy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			seedRecordProjects(t, scene.database)
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
			if (row.completed && !row.legacy) || row.name == "authoritative source row busy" {
				activateStateOnly(t, scene.database)
			}
			committed := committedEvent(t, scene.database, source.ID)
			if row.completed {
				deliveryTable := "event_delivery_state"
				if row.legacy {
					deliveryTable = "events"
				}
				if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set published_destinations =
					array['notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed'] where id = $1`, source.ID); err != nil {
					t.Fatal(err)
				}
			}
			if row.legacy {
				committed = committedEvent(t, scene.database, source.ID)
			}
			lockContext := poolguard.ForConcurrentWorker(t.Context())
			holder, err := scene.database.Pool.Begin(lockContext)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(lockContext)
			if row.lock != nil {
				if err := row.lock(lockContext, holder, source.ID); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := scene.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), `set local lock_timeout = '137ms'`); err != nil {
				t.Fatal(err)
			}
			var before, after string
			if err := tx.QueryRow(t.Context(), `show lock_timeout`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			_, err = appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
			if !errors.Is(err, row.want) {
				t.Fatalf("probe returned %v, want %v", err, row.want)
			}
			if row.completed {
				var associated bool
				if err := tx.QueryRow(t.Context(), `select count(*) = 1 and bool_and(target_event_id is null and
					legacy_subject = 'notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed')
					from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&associated); err != nil || !associated {
					t.Fatalf("completed but unassociated wake did not write its exact legacy association: %t %v", associated, err)
				}
			}
			if err := tx.QueryRow(t.Context(), `show lock_timeout`).Scan(&after); err != nil || after != before {
				t.Fatalf("early exit left timeout=%q want=%q, or aborted its caller: %v", after, before, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if row.completed || row.name == "authoritative source row busy" {
				if committedEvent(t, scene.database, source.ID) != committed {
					t.Fatal("state-only pair pre-read or locked re-read changed its source event")
				}
			}
		})
	}
}

type taskWakeService struct {
	move    func(time.Time)
	armed   <-chan time.Duration
	waiting <-chan struct{}
}

func startTaskWakeService(t *testing.T, scene *laneScene, timers *clocktest.Fake, configure func(*Deps)) taskWakeService {
	t.Helper()
	timed, move := databaseMoment(t, scene.database, timers)
	pool, err := timed.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	deps := Deps{Store: &store.Store{Pool: pool}, Publisher: scene.publisher, Broker: scene.broker, Clock: timers}
	configure(&deps)
	box := New(deps)
	box.instance, box.holdClock = scene.outbox.instance, timers
	armed := make(chan time.Duration, 8)
	box.afterRetryArmed = func(wait time.Duration) { armed <- wait }
	waiting := make(chan struct{}, 8)
	box.afterServeWait = notify(waiting)
	ctx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(t.Context()))
	hold, _ := box.tryHold(ctx)
	if hold == nil {
		cancel()
		t.Fatal("publisher did not take its hold")
	}
	ended := make(chan holdEnd, 1)
	go func() { ended <- box.serve(ctx, hold, nil) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "publisher service to stop", ended)
		hold.Release(context.WithoutCancel(ctx))
	})
	return taskWakeService{move: move, armed: armed, waiting: waiting}
}

func TestHiddenTargetsCompleteWithAlternatingBusyIssueOwners(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"legacy writes", "state only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			stateOnly := phase == "state only"
			timers := clocktest.New(time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC))
			scene := newLaneScene(t, bus.WithWindowClock(timers))
			seedRecordProjects(t, scene.database)
			if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA';
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('BB-2', 'BB', 2, 'second target', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
				t.Fatal(err)
			}
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
			later := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: "issue.updated",
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
			if stateOnly {
				activateStateOnly(t, scene.database)
			}
			committed := map[int64][3]string{}
			for _, id := range []int64{source.ID, later.ID} {
				committed[id] = committedEvent(t, scene.database, id)
			}
			locks := poolguard.ForConcurrentWorker(t.Context())
			second, err := scene.database.Pool.Begin(locks)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Rollback(locks)
			if err := store.LockOwner(locks, second, store.IssueOwner("BB-2")); err != nil {
				t.Fatal(err)
			}
			service := startTaskWakeService(t, scene, timers, func(deps *Deps) {
				deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
					return []string{"BB-1", "BB-2"}, nil
				})
			})
			testwait.Receive(t, "the first scan ends while the second target is locked", service.waiting)
			if !stateOnly {
				got := readTaskWakeDelivery(t, scene.database, source.ID)
				if got.publishedAt == nil || got.attempts != 0 || !slices.Contains(got.destinations, "private.BB."+inlineBB1Wake) ||
					!slices.Contains(got.destinations, "private.BB.notifications.dispatch.issue.BB.BB-2.workflow.task.dependency_changed") {
					t.Fatalf("a locked target issue held back an inline wake: %+v", got)
				}
				if got := readTaskWakeDelivery(t, scene.database, later.ID); got.publishedAt == nil {
					t.Fatalf("the later source event did not follow its source: %+v", got)
				}
				var targets int
				if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'workflow.task.dependency_changed'`).Scan(&targets); err != nil || targets != 0 {
					t.Fatalf("while the previous build may still publish, the wakes got %d events of their issues: %v", targets, err)
				}
				assertTaskWakeLegacyMirror(t, scene.database, source.ID, later.ID)
				return
			}
			var firstID int64
			if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations
				where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&firstID); err != nil {
				t.Fatal(err)
			}
			var firstPublished, secondMapped bool
			if err := scene.database.Pool.QueryRow(t.Context(), `select
				(select published_at is not null from event_delivery where id = $1),
				exists (select from outbox_task_reconciliations where source_event_id = $2 and target_issue = 'BB-2')`,
				firstID, source.ID).Scan(&firstPublished, &secondMapped); err != nil || !firstPublished || secondMapped {
				t.Fatalf("first scan did not complete only its unlocked target: first=%t second=%t %v", firstPublished, secondMapped, err)
			}
			if got := readTaskWakeDelivery(t, scene.database, source.ID); got.publishedAt != nil || got.attempts != 0 || got.nextAttempt != nil {
				t.Fatalf("second target contention consumed source completion or attempts: %+v", got)
			}
			if got := readTaskWakeDelivery(t, scene.database, later.ID); got.publishedAt != nil {
				t.Fatalf("later source event passed its pending source: %+v", got)
			}
			assertTaskQueueInvariant(t, scene.database)
			firstContext := poolguard.ForConcurrentWorker(t.Context())
			first, err := scene.database.Pool.Begin(firstContext)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(firstContext)
			if err := store.LockOwner(firstContext, first, store.IssueOwner("BB-1")); err != nil {
				t.Fatal(err)
			}
			if err := second.Rollback(locks); err != nil {
				t.Fatal(err)
			}
			wait := testwait.Receive(t, "contention retry for the second target", service.armed)
			if wait <= 0 || wait >= time.Second {
				t.Fatalf("contention timer = %v, want a retry inside one second", wait)
			}
			service.move(timers.Now().Add(wait))
			testwait.Until(t, "both hidden pairs complete while the already-mapped first target remains locked", func() (bool, bool) {
				var complete bool
				if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) = 2 and bool_and(e.published_at is not null)
					from outbox_task_reconciliations r join event_delivery e on e.id = r.target_event_id where r.source_event_id = $1`, source.ID).Scan(&complete); err != nil {
					t.Fatal(err)
				}
				complete = complete && readTaskWakeDelivery(t, scene.database, source.ID).publishedAt != nil &&
					readTaskWakeDelivery(t, scene.database, later.ID).publishedAt != nil
				return complete, complete
			})
			var retained int64
			if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations
				where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&retained); err != nil || retained != firstID {
				t.Fatalf("first target receipt changed from %d to %d: %v", firstID, retained, err)
			}
			for _, id := range []int64{source.ID, later.ID} {
				if got := readTaskWakeDelivery(t, scene.database, id); got.attempts != 0 || got.nextAttempt != nil {
					t.Fatalf("alternating target locks changed source-owner retry evidence: %+v", got)
				}
			}
			assertTaskQueueInvariant(t, scene.database)
			for id, before := range committed {
				if committedEvent(t, scene.database, id) != before {
					t.Fatalf("state-only alternating target locks changed committed event %d", id)
				}
			}
		})
	}
}

func TestBusyResolvedHiddenPairDoesNotSuppressSameProjectWake(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"legacy writes", "state only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			stateOnly := phase == "state only"
			deliveryTable := "events"
			if stateOnly {
				deliveryTable = "event_delivery_state"
			}
			for _, completed := range []string{"mapped", "recorded legacy"} {
				t.Run(completed, func(t *testing.T) {
					t.Parallel()
					timers := clocktest.New(time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC))
					scene := newLaneScene(t, bus.WithWindowClock(timers))
					seedRecordProjects(t, scene.database)
					if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA';
						insert into issues (key, project_key, number, title, created_by, rank)
						values ('AA-2', 'AA', 2, 'local target', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
						t.Fatal(err)
					}
					source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
					if stateOnly {
						activateStateOnly(t, scene.database)
					}
					committed := committedEvent(t, scene.database, source.ID)
					if completed == "mapped" {
						if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
							_, err := appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
							return err
						}); err != nil {
							t.Fatal(err)
						}
					} else if _, err := scene.database.Pool.Exec(t.Context(), `with mode as (
						insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
						values ($1, 'BB-1', 'notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed'))
						update `+deliveryTable+` set published_destinations = array['notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed']
						where id = $1`, source.ID); err != nil {
						t.Fatal(err)
					}
					lockContext := poolguard.ForConcurrentWorker(t.Context())
					holder, err := scene.database.Pool.Begin(lockContext)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Rollback(lockContext)
					if err := store.LockOwner(lockContext, holder, store.IssueOwner("BB-1")); err != nil {
						t.Fatal(err)
					}
					service := startTaskWakeService(t, scene, timers, func(deps *Deps) {
						deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
							return []string{"BB-1", "AA-2"}, nil
						})
					})
					testwait.Receive(t, "resolved foreign pair bypasses its busy target", service.waiting)
					want := "private.AA.notifications.dispatch.issue.AA.AA-2.workflow.task.dependency_changed"
					if got := readTaskWakeDelivery(t, scene.database, source.ID); got.publishedAt == nil || !slices.Contains(got.destinations, want) || got.attempts != 0 {
						t.Fatalf("busy %s pair suppressed local source wake: %+v", completed, got)
					}
					if !stateOnly {
						assertTaskWakeLegacyMirror(t, scene.database, source.ID)
					}
					if stateOnly && committedEvent(t, scene.database, source.ID) != committed {
						t.Fatal("state-only resolved pair or local wake changed its committed source")
					}
					select {
					case wait := <-service.armed:
						t.Fatalf("resolved pair armed a needless %v retry", wait)
					default:
					}
				})
			}
		})
	}
}

type failedWakeExpiryReader struct {
	KeptLaneReader
}

func (failedWakeExpiryReader) StreamID(context.Context) (string, error) {
	return "", errors.New("expiry stream identity read failed")
}

func TestContendedWakeKeepsScanExpiryAndRetryReadFailuresOnFailureBackoff(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"legacy writes", "state only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			stateOnly := phase == "state only"
			deliveryTable := "events"
			if stateOnly {
				deliveryTable = "event_delivery_state"
			}
			for _, failure := range []string{"scan record", "expiry read", "next retry read"} {
				t.Run(failure, func(t *testing.T) {
					t.Parallel()
					timers := clocktest.New(time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC))
					scene := newLaneScene(t, bus.WithWindowClock(timers))
					seedRecordProjects(t, scene.database)
					if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
						t.Fatal(err)
					}
					source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: report.TaskChanged{Task: "work"}})
					if stateOnly {
						activateStateOnly(t, scene.database)
					}
					committed := committedEvent(t, scene.database, source.ID)
					if failure == "scan record" {
						if _, err := scene.database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
							values ('AA-2', 'AA', 2, 'record failure owner', '{"kind":"user","id":"alice"}', 'b');
							create function fail_wake_sibling_record() returns trigger language plpgsql as $$
							begin
								if new.published_at is not null and exists (select from events where id = new.id and issue_key = 'AA-2') then
									raise exception 'event completion write failed';
								end if;
								return new;
							end $$;
							create trigger fail_wake_sibling_record before update on `+deliveryTable+` for each row
								execute function fail_wake_sibling_record()`); err != nil {
							t.Fatal(err)
						}
						appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-2"), Type: "issue.updated",
							Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
					}
					if failure == "next retry read" {
						parked := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("BB-1"), Type: "issue.updated",
							Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
						if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set next_attempt_at = 'infinity' where id = $1`, parked.ID); err != nil {
							t.Fatal(err)
						}
					}
					lockContext := poolguard.ForConcurrentWorker(t.Context())
					holder, err := scene.database.Pool.Begin(lockContext)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Rollback(lockContext)
					lockWakePair(t, lockContext, holder, stateOnly, source.ID)
					service := startTaskWakeService(t, scene, timers, func(deps *Deps) {
						deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
							return []string{"BB-1"}, nil
						})
						if failure == "expiry read" {
							deps.KeptLanes = failedWakeExpiryReader{KeptLaneReader: scene.client}
						}
					})
					testwait.Receive(t, "mixed failed/contended service at rest", service.waiting)
					if got := readTaskWakeDelivery(t, scene.database, source.ID); got.publishedAt != nil || got.attempts != 0 || got.nextAttempt != nil {
						t.Fatalf("source contention no longer stayed owed without a send failure: %+v", got)
					}
					if !stateOnly {
						assertTaskWakeLegacyMirror(t, scene.database, source.ID)
					}
					if wait := testwait.Receive(t, "failure backoff despite contention", service.armed); wait != retry.BaseDelay {
						t.Fatalf("%s with contention armed %v, want failure backoff %v", failure, wait, retry.BaseDelay)
					}
					if committedEvent(t, scene.database, source.ID) != committed {
						t.Fatal("mixed failure and contention changed its committed source event")
					}
				})
			}
		})
	}
}

func lockWakePair(t *testing.T, ctx context.Context, holder pgx.Tx, stateOnly bool, sourceID int64) {
	t.Helper()
	if stateOnly {
		if err := store.LockOwner(ctx, holder, store.IssueOwner("BB-1")); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := holder.Exec(ctx, `select id from events where id = $1 for update`, sourceID); err != nil {
		t.Fatal(err)
	}
}

func readTaskWakeDelivery(t *testing.T, database *store.Store, id int64) eventRow {
	t.Helper()
	var row eventRow
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations, attempt_count, next_attempt_at, published_at
		from event_delivery where id = $1`, id).Scan(&row.destinations, &row.attempts, &row.nextAttempt, &row.publishedAt); err != nil {
		t.Fatal(err)
	}
	return row
}

func assertTaskWakeLegacyMirror(t *testing.T, database *store.Store, ids ...int64) {
	t.Helper()
	var equal bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(bool_and(
		(e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations, e.publish_error,
		 e.refused_destinations, e.owed_keys, e.owed_seq) is not distinct from
		(d.published_at, d.attempt_count, d.next_attempt_at, d.published_destinations, d.publish_error,
		 d.refused_destinations, d.owed_keys, d.owed_seq)), false)
		from events e join event_delivery d using (id)
		where e.id = any($1::bigint[]) or e.id in (
			select target_event_id from outbox_task_reconciliations where source_event_id = any($1::bigint[]))`,
		ids).Scan(&equal); err != nil || !equal {
		t.Fatalf("legacy publisher stopped mirroring delivery columns into events for sources and targets %v: equal=%t %v", ids, equal, err)
	}
}
