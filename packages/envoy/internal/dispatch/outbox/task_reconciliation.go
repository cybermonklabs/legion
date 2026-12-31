package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

const taskWakeRetryDelay = 50 * time.Millisecond

var (
	errTaskWakePairBusy   = errors.New("task dependency pair is busy")
	errTaskWakeSourceBusy = errors.New("task dependency source completion is busy")
)

type taskWakePair struct {
	published []string
	targetID  *int64
	legacy    *string
}

type taskWakeMode uint8

const (
	taskWakeInline taskWakeMode = iota
	taskWakeMapped
	taskWakeComplete
	taskWakeAppend
)

type taskWakePlan struct {
	mode      taskWakeMode
	targetID  int64
	completed string
	recorded  bool
}

func planTaskWake(pair taskWakePair, target taskDependentIssue, targetEvent bool) taskWakePlan {
	if pair.targetID != nil {
		return taskWakePlan{mode: taskWakeMapped, targetID: *pair.targetID}
	}
	if !targetEvent {
		return taskWakePlan{mode: taskWakeInline}
	}
	subject := contracts.DispatchIssueSubject(target.project, target.issue, report.TaskDependencyChangedEvent)
	if reached, ok := reachedTaskWake(pair.published, subject); ok {
		return taskWakePlan{mode: taskWakeComplete, completed: reached, recorded: pair.legacy != nil}
	}
	return taskWakePlan{mode: taskWakeAppend}
}

func readTaskWakePlan(ctx context.Context, snapshot store.Queryer, sourceID int64, target taskDependentIssue, targetEvent bool) (taskWakePlan, error) {
	var pair taskWakePair
	rows, err := snapshot.Query(ctx, `
		select e.published_destinations, r.target_event_id, r.legacy_subject
		from event_delivery e left join outbox_task_reconciliations r on r.source_event_id = e.id and r.target_issue = $2
		where e.id = $1
	`, sourceID, target.issue)
	if err != nil {
		return taskWakePlan{}, err
	}
	pair, err = pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (taskWakePair, error) {
		var pair taskWakePair
		err := row.Scan(&pair.published, &pair.targetID, &pair.legacy)
		return pair, err
	})
	if err != nil {
		return taskWakePlan{}, err
	}
	return planTaskWake(pair, target, targetEvent), nil
}

func readTaskWakePair(ctx context.Context, tx pgx.Tx, sourceID int64, issue string) (taskWakePair, error) {
	var pair taskWakePair
	if _, err := tx.Exec(ctx, `select from events e where e.id = $1 and (
		(select legacy_writes from event_delivery_rollout where one)
		or not exists (select from event_delivery_state where id = e.id)
	) for no key update of e nowait`, sourceID); err != nil {
		if taskWakeLockBusy(err) {
			return pair, errTaskWakeSourceBusy
		}
		return pair, fmt.Errorf("lock legacy dependency source: %w", err)
	}
	err := tx.QueryRow(ctx, `select published_destinations from event_delivery_state where id = $1 for no key update nowait`,
		sourceID).Scan(&pair.published)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select published_destinations from events where id = $1`, sourceID).Scan(&pair.published)
	}
	if err != nil {
		if taskWakeLockBusy(err) {
			return pair, errTaskWakeSourceBusy
		}
		return pair, fmt.Errorf("read dependency source completion: %w", err)
	}
	err = tx.QueryRow(ctx, `select target_event_id, legacy_subject from outbox_task_reconciliations where source_event_id = $1 and target_issue = $2`, sourceID, issue).Scan(&pair.targetID, &pair.legacy)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pair, err
	}
	return pair, nil
}

func taskWakeLockBusy(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable)
}

func reachedTaskWake(published []string, subject string) (string, bool) {
	for _, reached := range published {
		if subjectnames.OldForm(reached) == subject {
			return reached, true
		}
	}
	return "", false
}

func appendTaskReconciliation(ctx context.Context, tx pgx.Tx, broker *events.Broker, sourceID int64, target taskDependentIssue) (model.Event, error) {
	plan, err := readTaskWakePlan(ctx, tx, sourceID, target, true)
	if err != nil {
		return model.Event{}, err
	}
	if plan.mode == taskWakeMapped || plan.mode == taskWakeComplete && plan.recorded {
		return model.Event{}, nil
	}
	var pair taskWakePair
	err = pgx.BeginFunc(ctx, tx, func(probe pgx.Tx) error {
		var lockTimeout string
		if err := probe.QueryRow(ctx, `show lock_timeout`).Scan(&lockTimeout); err != nil {
			return err
		}
		if _, err := probe.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
			return err
		}
		locked, err := store.TryLockOwners(ctx, probe, store.IssueOwner(target.issue))
		if err != nil {
			return err
		}
		if len(locked) != 1 {
			return errTaskWakePairBusy
		}
		if _, err := probe.Exec(ctx, `select key from issues where key = $1 for no key update nowait`, target.issue); err != nil {
			return err
		}
		if _, err := probe.Exec(ctx, `select key from issue_last_event where key = $1 for no key update nowait`, target.issue); err != nil {
			return err
		}
		pair, err = readTaskWakePair(ctx, probe, sourceID, target.issue)
		if err != nil {
			return err
		}
		_, err = probe.Exec(ctx, `select set_config('lock_timeout', $1, true)`, lockTimeout)
		return err
	})
	if err != nil {
		if taskWakeLockBusy(err) {
			err = errors.Join(errTaskWakePairBusy, err)
		}
		return model.Event{}, err
	}
	plan = planTaskWake(pair, target, true)
	switch plan.mode {
	case taskWakeMapped:
		return model.Event{}, nil
	case taskWakeComplete:
		if pair.legacy == nil {
			_, err = tx.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject) values ($1, $2, $3)`, sourceID, target.issue, plan.completed)
		}
		return model.Event{}, err
	}
	targetEvent, err := broker.Append(ctx, tx, model.WorkflowTaskDependencyChanged.New(
		model.Event{IssueKey: &target.issue},
		model.Actor{Kind: "system", ID: "dispatch-outbox"},
		model.WorkflowTaskDependencyChangedEventPayload{Pending: true},
	))
	if err != nil {
		return model.Event{}, err
	}
	mapTarget := `insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id) values ($1, $2, $3)`
	if pair.legacy != nil {
		mapTarget = `update outbox_task_reconciliations set target_event_id = $3, legacy_subject = null where source_event_id = $1 and target_issue = $2`
	}
	if _, err := tx.Exec(ctx, mapTarget, sourceID, target.issue, targetEvent.ID); err != nil {
		return model.Event{}, err
	}
	return targetEvent, nil
}

func retainLegacyTaskWake(ctx context.Context, tx pgx.Tx, sourceID int64, target taskDependentIssue) (bool, error) {
	pair, err := readTaskWakePair(ctx, tx, sourceID, target.issue)
	if err != nil {
		return false, err
	}
	if planTaskWake(pair, target, false).mode != taskWakeInline {
		return false, nil
	}
	if pair.legacy == nil {
		subject := contracts.DispatchIssueSubject(target.project, target.issue, report.TaskDependencyChangedEvent)
		if _, err := tx.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject) values ($1, $2, $3)`, sourceID, target.issue, subject); err != nil {
			return false, err
		}
	}
	return true, nil
}

func taskWakeNeedsTargetEvent(ctx context.Context, db store.Queryer, sourceID int64, project string) (bool, error) {
	var legacyWrites bool
	var writtenPrivate *bool
	if err := db.QueryRow(ctx, `select r.legacy_writes, e.private_at_write from event_delivery_rollout r, events e
		where r.one and e.id = $1`, sourceID).Scan(&legacyWrites, &writtenPrivate); err != nil {
		return false, fmt.Errorf("read how the wakes of event %d go out: %w", sourceID, err)
	}
	if legacyWrites {
		return false, nil
	}
	projects, err := access.ReadPrivacy(ctx, db, map[string]int64{project: 0})
	if err != nil {
		return false, err
	}
	says, known := projects[project]
	if !known {
		return false, fmt.Errorf("the wakes of event %d need the visibility of its project %q, which does not exist", sourceID, project)
	}
	return !says.PublicFor(writtenPrivate), nil
}

func taskWakeDestinations(ctx context.Context, deps Deps, event *batchEvent, targets []taskDependentIssue) ([]destination, error) {
	var recorded []taskDependentIssue
	if err := deps.lanes.statement(func() error {
		rows, err := deps.Store.Pool.Query(ctx, `
			select i.project_key, i.key from outbox_task_reconciliations r join issues i on i.key = r.target_issue
			where r.source_event_id = $1 and r.legacy_subject is not null
		`, event.event.ID)
		if err != nil {
			return err
		}
		recorded, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskDependentIssue, error) {
			var target taskDependentIssue
			err := row.Scan(&target.project, &target.issue)
			return target, err
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read recorded dependency wakes: %w", err)
	}
	targets = append(targets, recorded...)
	slices.SortFunc(targets, func(a, b taskDependentIssue) int { return cmp.Compare(a.issue, b.issue) })
	targets = slices.CompactFunc(targets, func(a, b taskDependentIssue) bool { return a.issue == b.issue })
	sourceProject := event.project()
	var destinations []destination
	var failures []error
	for _, target := range targets {
		if target.project == sourceProject {
			dest, err := event.dependencyWake(target)
			if err != nil {
				failures = append(failures, err)
			} else {
				destinations = append(destinations, dest)
			}
			continue
		}
		var written model.Event
		var inline *destination
		err := deps.lanes.statement(func() error {
			return pgx.BeginFunc(ctx, deps.Store.Pool, func(tx pgx.Tx) error {
				targetEvent, err := taskWakeNeedsTargetEvent(ctx, tx, event.event.ID, sourceProject)
				if err != nil {
					return err
				}
				if targetEvent {
					written, err = appendTaskReconciliation(ctx, tx, deps.Broker, event.event.ID, target)
					return err
				}
				legacy, err := retainLegacyTaskWake(ctx, tx, event.event.ID, target)
				if err != nil || !legacy {
					return err
				}
				dest, err := event.dependencyWake(target)
				if err == nil {
					inline = &dest
				}
				return err
			})
		})
		if err != nil {
			if taskWakeLockBusy(err) {
				err = errors.Join(errTaskWakePairBusy, err)
			}
			failures = append(failures, fmt.Errorf("task dependency target %s: %w", target.issue, err))
			continue
		}
		if written.ID != 0 {
			deps.Broker.Publish(written)
		}
		if inline != nil {
			destinations = append(destinations, *inline)
		}
	}
	return destinations, errors.Join(failures...)
}

func taskReconciliationEnvelope(event model.Event) (contracts.Envelope, error) {
	change, err := model.WorkflowTaskDependencyChanged.Payload(event)
	if err != nil {
		return contracts.Envelope{}, err
	}
	if event.IssueKey == nil || event.ArtifactID != nil || event.ProjectKey != nil || event.Project == "" || !change.Pending {
		return contracts.Envelope{}, fmt.Errorf("target reconciliation requires pending issue-owned work")
	}
	id := events.EnvelopeEventID(event.ID)
	source := contracts.Envelope{EventID: id, Source: "dispatch", SourceEventID: fmt.Sprint(event.ID), TraceID: id, DedupeKey: id, IssuedAt: event.CreatedAt.UnixMilli()}
	dest, err := taskDependentDestination(source, event.ID, taskDependentIssue{project: event.Project, issue: *event.IssueKey})
	if err != nil {
		return contracts.Envelope{}, err
	}
	return *dest.envelope, nil
}
