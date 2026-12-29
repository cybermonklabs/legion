package outbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestUnknownLegacyPairLeavesEligibleSiblingsResolved(t *testing.T) {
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
	if _, err := scene.database.Pool.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
		values ($1, 'BB-1', 'notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed')`, source.ID); err != nil {
		t.Fatal(err)
	}
	scene.outbox.deps.TaskPlanDependents = func(context.Context, store.Queryer, string) ([]string, error) {
		return []string{"BB-1", "BB-2", "AA-2"}, nil
	}
	scene.scan(t).await(t)
	var targetID int64
	if err := scene.database.Pool.QueryRow(ctx, `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-2'`, source.ID).Scan(&targetID); err != nil {
		t.Fatalf("unresolved legacy sibling rolled back the eligible target: %v", err)
	}
	if sourceRow := readEventRow(t, scene.database, source.ID); sourceRow.publishedAt != nil || !slices.Contains(sourceRow.destinations, "private.AA.notifications.dispatch.issue.AA.AA-2.workflow.task.dependency_changed") {
		t.Fatalf("same-project sibling did not progress while legacy pair stayed owed: %+v", sourceRow)
	}
	scene.scan(t).await(t)
	if readEventRow(t, scene.database, targetID).publishedAt == nil {
		t.Fatal("eligible foreign sibling was not published")
	}
	for _, message := range streamMessages(t, scene.conn) {
		if strings.HasSuffix(message.Subject, ".BB.BB-1.workflow.task.dependency_changed") {
			t.Fatal("unresolved legacy pair published a replacement")
		}
	}
}

func TestBusyWakeLocksLeaveUnrelatedOwnerPublishedBeforeRelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		visibility string
		lock       func(context.Context, pgx.Tx, int64) error
	}{
		{"all-public project", model.ProjectPublic, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("BB"))
		}},
		{"private project", model.ProjectPrivate, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("BB"))
		}},
		{"issue patch order", model.ProjectPrivate, func(ctx context.Context, tx pgx.Tx, _ int64) error {
			return store.LockOwner(ctx, tx, store.IssueOwner("BB-1"))
		}},
		{"source completion row", model.ProjectPrivate, func(ctx context.Context, tx pgx.Tx, id int64) error {
			_, err := tx.Exec(ctx, `select id from events where id = $1 for update`, id)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			scene.outbox.deps.MaxBatchEvents = 1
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
			unrelated := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-2"), Type: "issue.updated",
				Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: map[string]any{"changed": []string{"title"}}})
			scene.outbox.deps.TaskPlanDependents = func(context.Context, store.Queryer, string) ([]string, error) {
				return []string{"BB-1"}, nil
			}
			lockContext := poolguard.ForConcurrentWorker(t.Context())
			holder, err := scene.database.Pool.Begin(lockContext)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(lockContext)
			if err := row.lock(lockContext, holder, source.ID); err != nil {
				t.Fatal(err)
			}
			run := scene.scan(t)
			testwait.Receive(t, "scan with the wake lock still held", run.done)
			if run.end.fenced || run.end.natsLost {
				t.Fatalf("busy wake lost the holder or connection: %+v", run.end)
			}
			if got := readEventRow(t, scene.database, unrelated.ID); got.publishedAt == nil || len(got.destinations) != 2 {
				t.Fatalf("unrelated owner did not publish and record before the wake lock was released: %+v", got)
			}
			if row.name == "issue patch order" {
				locked, err := store.TryLockOwners(lockContext, holder, store.ProjectOwner("BB"))
				if err != nil || len(locked) != 1 {
					t.Fatalf("publisher retained the project while patch held the issue: %v %v", locked, err)
				}
			}
			var mapped bool
			if err := scene.database.Pool.QueryRow(t.Context(), `select exists (select from outbox_task_reconciliations where source_event_id = $1)`, source.ID).Scan(&mapped); err != nil || mapped {
				t.Fatalf("busy pair was associated before its locks were free: %t %v", mapped, err)
			}
			if err := holder.Rollback(lockContext); err != nil {
				t.Fatal(err)
			}
			if _, err := scene.database.Pool.Exec(t.Context(), `update events set next_attempt_at = null where id = $1`, source.ID); err != nil {
				t.Fatal(err)
			}
			scene.scan(t).await(t)
			if row.visibility == model.ProjectPublic {
				public := "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"
				if got := readEventRow(t, scene.database, source.ID); got.publishedAt == nil || !slices.Contains(got.destinations, public) {
					t.Fatalf("readable pair remained owed after release: %+v", got)
				}
				return
			}
			scene.scan(t).await(t)
			var targetID int64
			if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&targetID); err != nil {
				t.Fatal(err)
			}
			if readEventRow(t, scene.database, targetID).publishedAt == nil {
				t.Fatal("busy target remained owed after its lock was released")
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
	item, _, err := Envelope(source, "", model.ProjectPublic)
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
		t.Fatalf("eligible hidden pair snapshot = %+v: %v", before, err)
	}
	var mappings, targets int
	if err := snapshot.QueryRow(t.Context(), `select (select count(*) from outbox_task_reconciliations),
		(select count(*) from events where type = 'workflow.task.dependency_changed')`).Scan(&mappings, &targets); err != nil || mappings != 0 || targets != 0 {
		t.Fatalf("snapshot resolution wrote mappings=%d targets=%d: %v", mappings, targets, err)
	}
	writer := poolguard.ForConcurrentWorker(t.Context())
	if _, err := scene.database.Pool.Exec(writer, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
		values ($1, 'BB-1', 'notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed')`, source.ID); err != nil {
		t.Fatal(err)
	}
	after, err := readTaskWakePlan(t.Context(), snapshot, source.ID, target, true)
	if err != nil || after.mode != taskWakeAppend {
		t.Fatalf("snapshot read escaped to current pair state: %+v %v", after, err)
	}
	if err := snapshot.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := readTaskWakePlan(t.Context(), scene.database.Pool, source.ID, target, true); !errors.Is(err, errLegacyTaskReconciliationUnknown) {
		t.Fatalf("fresh snapshot did not see the unresolved legacy mode: %v", err)
	}
}
