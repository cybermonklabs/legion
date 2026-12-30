package outbox

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readTaskWakeDestinations(ctx context.Context, db store.Queryer, event *batchEvent, targets []taskDependentIssue) ([]destination, error) {
	rows, err := db.Query(ctx, `select i.project_key, i.key from outbox_task_reconciliations r
		join issues i on i.key = r.target_issue where r.source_event_id = $1 and r.legacy_subject is not null`, event.event.ID)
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
	slices.SortFunc(targets, func(a, b taskDependentIssue) int { return cmp.Compare(a.issue, b.issue) })
	targets = slices.CompactFunc(targets, func(a, b taskDependentIssue) bool { return a.issue == b.issue })
	if len(targets) == 0 {
		return nil, nil
	}
	sourceProject := event.event.Project
	if event.record != nil {
		sourceProject = event.record.project
	}
	var sourceVisibility string
	if err := db.QueryRow(ctx, `select visibility from projects where key = $1`, sourceProject).Scan(&sourceVisibility); err != nil {
		return nil, err
	}
	var destinations []destination
	for _, target := range targets {
		if err := db.QueryRow(ctx, `select visibility from projects where key = $1`, target.project).Scan(&target.visibility); err != nil {
			return nil, err
		}
		target.sourceVisibility = sourceVisibility
		for _, visibility := range []string{target.visibility, target.sourceVisibility} {
			if visibility != model.ProjectPublic && visibility != model.ProjectPrivate {
				return nil, fmt.Errorf("task dependency wake for %s requires stored project visibility, got %q", target.issue, visibility)
			}
		}
		source, sourceID, unappended := event.item, event.event.ID, false
		if sourceProject != target.project {
			plan, err := readTaskWakePlan(ctx, db, event.event.ID, target, sourceVisibility == model.ProjectPrivate)
			if err != nil {
				return nil, err
			}
			if plan.mode == taskWakeMapped || plan.mode == taskWakeComplete {
				continue
			}
			if plan.mode == taskWakeAppend {
				source, sourceID, unappended = contracts.Envelope{}, 0, true
			}
		}
		dest, err := taskDependentDestination(source, sourceID, target)
		if err != nil {
			return nil, err
		}
		dest.unappended = unappended
		destinations = append(destinations, dest)
	}
	return destinations, nil
}
