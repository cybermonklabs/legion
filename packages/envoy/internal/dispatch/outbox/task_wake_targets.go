package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A plan record has no issue owner, so its issue also needs a canonical dependency wake.
func taskDependencySource(event model.Event, record *recordIssue) (source string, wakes, own bool) {
	if event.ArtifactID != nil {
		return "", false, false
	}
	if event.IssueKey == nil {
		if record != nil && event.Type == model.PlanRecordedEventType {
			return record.key, true, true
		}
		return "", false, false
	}
	switch event.Type {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, report.Event, model.PlanRecordedEventType, "issue.closed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		return *event.IssueKey, true, false
	case "issue.updated":
		if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded {
			return *event.IssueKey, true, false
		}
		update, _ := issueOf(event)
		if !slices.Contains(update.Changed, "status") && !slices.Contains(update.Changed, "blocked_by") {
			return "", false, false
		}
		return *event.IssueKey, true, false
	default:
		return "", false, false
	}
}

type taskDependentIssue struct {
	project string
	issue   string
}

// A team can hold a task without depending on it. A delayed event asks the
// currently executing issue to reread its grants.
func readTaskGrantWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select e.id, team.project_key, team.key
		from events e
		join issues source on source.key = e.issue_key
		join projects project on project.key = source.project_key
		cross join lateral (
			select s.attempt, s.closed_at, s.cancelled from workflow_task_slots s
			where s.issue_key = e.issue_key and (s.task_key = e.payload->>'task' or s.task_id = e.payload->>'task')
			order by (s.task_key = e.payload->>'task') desc, s.task_key limit 1
		) slot
		join workflow_task_attempts a on a.issue_key = e.issue_key and a.id = slot.attempt
		join issues team on team.key = a.task->>'team_issue' and team.project_key = a.team_project
		where e.id = any($1::bigint[]) and slot.closed_at is null and not slot.cancelled
		  and team.key <> source.key and (team.project_key = source.project_key or project.visibility <> 'private')
	`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read task grant wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[int64]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = target
	}
	return targets, rows.Err()
}

func readTaskJoinedWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64][]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select distinct e.id, source.project_key, source.key
		from events e
		`+store.AttributedPullRequestMergeSourcesJoin("e.payload->>'repository'", "(e.payload->>'number')::int")+`
		`+store.AttributedPullRequestMergeTargetJoin+`
		join issues source on source.key = h.issue_key
		where e.id = any($1::bigint[]) and e.payload->>'state' = 'merged' and h.base_ref = e.payload->>'base'
		  and landed.issue_key = e.issue_key and landed.issue_key <> source.key
		  and lower(landed.repo) = lower(e.payload->>'repository')
		  and landed.number::text = e.payload->>'number'
		  and landed.head_sha = e.payload->>'head' and landed.merge_commit_sha = e.payload->>'merge'
		order by e.id, source.project_key, source.key`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read joined delivery wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[int64][]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = append(targets[id], target)
	}
	return targets, rows.Err()
}

// readTaskDependentIssues answers, for each source issue, the issues a change of it wakes: its
// ancestors, the issues blocked by it or by an ancestor, and the issues whose selected plan depends
// on it. A source never wakes itself, except a source in own, whose record no issue owns
// (taskDependencySource): its own issue is one of its targets too.
func readTaskDependentIssues(ctx context.Context, db store.Queryer, sources, own []string,
	selectedPlanDependents func(context.Context, store.Queryer, []string) (map[string][]string, error),
) (map[string][]taskDependentIssue, error) {
	var planSources, planIssues []string
	if selectedPlanDependents != nil {
		dependents, err := selectedPlanDependents(ctx, db, sources)
		if err != nil {
			return nil, fmt.Errorf("read selected task plan dependents: %w", err)
		}
		for _, source := range sources {
			for _, issue := range dependents[source] {
				planSources = append(planSources, source)
				planIssues = append(planIssues, issue)
			}
		}
	}
	rows, err := db.Query(ctx, `
		with recursive ancestry(source, issue_key, parent_key) as (
			select i.key, i.key, i.parent_key
			from unnest($1::text[]) as source(key)
			cross join lateral (
				select key, parent_key from issues where key = source.key limit 1
			) i
			union
			select a.source, parent.key, parent.parent_key
			from ancestry a cross join lateral (
				select key, parent_key from issues where key = a.parent_key limit 1
			) parent
		), affected(source, issue_key) as (
			select source, issue_key from ancestry where issue_key <> source
			union
			select a.source, l.issue_key from ancestry a
			cross join lateral (
				select issue_key from issue_links where target_key = a.issue_key and kind = 'blocked_by'
				offset 0
			) l
			union
			select source, issue_key from unnest($2::text[], $3::text[]) as plan(source, issue_key)
			union
			select key, key from unnest($4::text[]) as own(key)
		)
		select a.source, i.project_key, i.key
		from affected a cross join lateral (
			select key, project_key from issues where key = a.issue_key limit 1
		) i
		where a.source <> i.key or a.source = any($4::text[])
		order by a.source, i.key
	`, sources, planSources, planIssues, own)
	if err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[string][]taskDependentIssue)
	for rows.Next() {
		var source string
		var target taskDependentIssue
		if err := rows.Scan(&source, &target.project, &target.issue); err != nil {
			return nil, fmt.Errorf("read task dependency wake destination: %w", err)
		}
		targets[source] = append(targets[source], target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	return targets, nil
}

func taskDependentDestination(source contracts.Envelope, sourceID int64, target taskDependentIssue) (destination, error) {
	wake := report.NewTaskDependencyWake(sourceID, target.issue, target.project)
	payload, err := json.Marshal(wake)
	if err != nil {
		return destination{}, fmt.Errorf("encode task dependency wake for %s: %w", target.issue, err)
	}
	item := contracts.Envelope{
		EventID:        source.EventID,
		Source:         source.Source,
		SourceEventID:  source.SourceEventID,
		Topic:          contracts.DispatchIssueSubject(target.project, target.issue, wake.Type),
		DedupeKey:      source.DedupeKey + ":dependency:" + target.issue,
		IssuedAt:       source.IssuedAt,
		Payload:        string(payload),
		PayloadSummary: target.issue + " task dependency changed",
		TraceID:        source.TraceID,
	}
	return destination{subject: item.Topic, label: "publish task dependency wake", id: target.issue, envelope: &item, wakes: target.project}, nil
}
