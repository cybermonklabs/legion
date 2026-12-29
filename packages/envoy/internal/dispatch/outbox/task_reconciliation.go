package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

var errLegacyTaskReconciliationUnknown = errors.New("legacy dependency wake completion is unknown; its privacy transition is not selected")

type taskWakePair struct {
	published []string
	targetID  *int64
	legacy    *string
	eligible  bool
}

func readTaskWakePair(ctx context.Context, tx pgx.Tx, sourceID int64, issue string) (taskWakePair, error) {
	var pair taskWakePair
	if err := tx.QueryRow(ctx, `
		select e.published_destinations, exists (select from outbox_task_wake_sources s where s.event_id = e.id)
		from events e where e.id = $1 for update
	`, sourceID).Scan(&pair.published, &pair.eligible); err != nil {
		return pair, fmt.Errorf("lock dependency source completion: %w", err)
	}
	err := tx.QueryRow(ctx, `select target_event_id, legacy_subject from outbox_task_reconciliations where source_event_id = $1 and target_issue = $2`, sourceID, issue).Scan(&pair.targetID, &pair.legacy)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pair, err
	}
	return pair, nil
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
	if err := store.LockOwner(ctx, tx, store.IssueOwner(target.issue)); err != nil {
		return model.Event{}, err
	}
	pair, err := readTaskWakePair(ctx, tx, sourceID, target.issue)
	if err != nil || pair.targetID != nil {
		return model.Event{}, err
	}
	subject := contracts.DispatchIssueSubject(target.project, target.issue, report.TaskDependencyChangedEvent)
	if reached, ok := reachedTaskWake(pair.published, subject); ok {
		if pair.legacy == nil {
			_, err = tx.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject) values ($1, $2, $3)`, sourceID, target.issue, reached)
		}
		return model.Event{}, err
	}
	if pair.legacy != nil || !pair.eligible {
		return model.Event{}, errLegacyTaskReconciliationUnknown
	}
	targetEvent, err := broker.Append(ctx, tx, model.Event{
		IssueKey: &target.issue, Type: report.TaskDependencyChangedEvent,
		Actor:   model.Actor{Kind: "system", ID: "dispatch-outbox"},
		Payload: map[string]any{"pending": true},
	})
	if err != nil {
		return model.Event{}, err
	}
	if _, err := tx.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id) values ($1, $2, $3)`, sourceID, target.issue, targetEvent.ID); err != nil {
		return model.Event{}, err
	}
	return targetEvent, nil
}

func retainLegacyTaskWake(ctx context.Context, tx pgx.Tx, sourceID int64, target taskDependentIssue) (bool, error) {
	pair, err := readTaskWakePair(ctx, tx, sourceID, target.issue)
	if err != nil || pair.targetID != nil {
		return false, err
	}
	if pair.legacy == nil {
		subject := contracts.DispatchIssueSubject(target.project, target.issue, report.TaskDependencyChangedEvent)
		if _, err := tx.Exec(ctx, `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject) values ($1, $2, $3)`, sourceID, target.issue, subject); err != nil {
			return false, err
		}
	}
	return true, nil
}

func taskWakeDestinations(ctx context.Context, deps Deps, event *batchEvent, targets []taskDependentIssue) ([]destination, error) {
	rows, err := deps.Store.Pool.Query(ctx, `
		select i.project_key, i.key from outbox_task_reconciliations r join issues i on i.key = r.target_issue
		where r.source_event_id = $1 and r.legacy_subject is not null
	`, event.event.ID)
	if err != nil {
		return nil, fmt.Errorf("read recorded dependency wakes: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskDependentIssue, error) {
		var target taskDependentIssue
		err := row.Scan(&target.project, &target.issue)
		return target, err
	})
	if err != nil {
		return nil, fmt.Errorf("read recorded dependency wakes: %w", err)
	}
	targets = append(targets, recorded...)
	if len(targets) == 0 {
		return nil, nil
	}
	sourceProject := event.event.Project
	if event.record != nil {
		sourceProject = event.record.project
	}
	slices.SortFunc(targets, func(a, b taskDependentIssue) int { return cmp.Compare(a.issue, b.issue) })
	targets = slices.CompactFunc(targets, func(a, b taskDependentIssue) bool { return a.issue == b.issue })
	var destinations []destination
	var appended []model.Event
	err = pgx.BeginFunc(ctx, deps.Store.Pool, func(tx pgx.Tx) error {
		owners := []store.Owner{store.ProjectOwner(sourceProject)}
		for _, target := range targets {
			owners = append(owners, store.ProjectOwner(target.project))
		}
		if err := store.LockOwnersShared(ctx, tx, owners...); err != nil {
			return err
		}
		var sourceVisibility string
		if err := tx.QueryRow(ctx, `select visibility from projects where key = $1`, sourceProject).Scan(&sourceVisibility); err != nil {
			return err
		}
		if sourceVisibility == model.ProjectPrivate {
			var owners []store.Owner
			for _, target := range targets {
				if sourceProject != target.project {
					owners = append(owners, store.IssueOwner(target.issue))
				}
			}
			if err := store.LockOwners(ctx, tx, owners...); err != nil {
				return err
			}
		}
		for _, target := range targets {
			if err := tx.QueryRow(ctx, `select visibility from projects where key = $1`, target.project).Scan(&target.visibility); err != nil {
				return err
			}
			target.sourceVisibility = sourceVisibility
			for _, visibility := range []string{target.visibility, target.sourceVisibility} {
				if visibility != model.ProjectPublic && visibility != model.ProjectPrivate {
					return fmt.Errorf("task dependency wake for %s requires stored project visibility, got %q", target.issue, visibility)
				}
			}
			if sourceProject != target.project {
				if sourceVisibility == model.ProjectPrivate {
					written, err := appendTaskReconciliation(ctx, tx, deps.Broker, event.event.ID, target)
					if err != nil {
						return err
					}
					if written.ID != 0 {
						appended = append(appended, written)
					}
					continue
				}
				legacy, err := retainLegacyTaskWake(ctx, tx, event.event.ID, target)
				if err != nil {
					return err
				}
				if !legacy {
					continue
				}
			}
			dest, err := taskDependentDestination(event.item, event.event.ID, target)
			if err != nil {
				return err
			}
			destinations = append(destinations, dest)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, written := range appended {
		deps.Broker.Publish(written)
	}
	return destinations, nil
}

func taskReconciliationEnvelope(event model.Event, visibility string) (contracts.Envelope, error) {
	if event.IssueKey == nil || event.ArtifactID != nil || event.ProjectKey != nil || event.Project == "" || !payloadBool(event.Payload, "pending") {
		return contracts.Envelope{}, fmt.Errorf("target reconciliation requires pending issue-owned work")
	}
	id := events.EnvelopeEventID(event.ID)
	source := contracts.Envelope{EventID: id, Source: "dispatch", SourceEventID: fmt.Sprint(event.ID), TraceID: id, DedupeKey: id, IssuedAt: event.CreatedAt.UnixMilli()}
	dest, err := taskDependentDestination(source, event.ID, taskDependentIssue{
		project: event.Project, issue: *event.IssueKey, visibility: visibility, sourceVisibility: visibility,
	})
	if err != nil {
		return contracts.Envelope{}, err
	}
	return *dest.envelope, nil
}
