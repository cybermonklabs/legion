package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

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

// taskHolderSource names the issue whose tasks an event changes: for each event that wakes the issue's
// dependents, and for each other one at which the daemon of a task's holder reads the issue again.
func taskHolderSource(event model.Event, record *recordIssue) (source string, wakes bool) {
	if source, wakes, _ := taskDependencySource(event, record); wakes {
		return source, true
	}
	if event.IssueKey == nil || event.ArtifactID != nil {
		return "", false
	}
	update, _ := issueOf(event)
	return *event.IssueKey, report.ChangesIssueTasks(event.Type, report.IssueUpdate{Changed: update.Changed, Status: update.Status,
		StatusRights: update.StatusRights, LegionLabelChange: update.LegionLabelChange})
}

type taskDependentIssue struct {
	project string
	issue   string
}

// taskSourceEvent is an event of the issue source that changes its tasks (taskHolderSource). A plan
// record has no issue of its own, so the source stands beside its id.
type taskSourceEvent struct {
	id     int64
	source string
}

// readTaskGrantWakeTargets answers the issues whose teams hold or held a task of an event's source. A
// team can hold a task without depending on it.
//
// The daemon of a team in the source's own project reads the source's events itself, and is asked only
// to reread the open grant of a changed task. The daemon of another project hears of the source by
// these wakes alone: every event of the source wakes the holder, also of a closed or cancelled task,
// and a change of a task wakes each open issue that has held it, since a release takes the holder out
// of the slot before the event is sent. A private source wakes them too: the wake names the team's
// issue and no other.
//
// The slot is read when the event is sent. A holder that another plan took out of it in the seconds
// before is not found, and its daemon learns of the event at its next hourly read of the source.
//
// The lateral with offset 0 takes the team's issue out of the attempt before the join. Under the row
// rules Postgres gives an index no condition that holds the operator ->>, which is not leakproof, and
// would read every issue of the team's project for each attempt.
func readTaskGrantWakeTargets(ctx context.Context, db store.Queryer, events []taskSourceEvent) (map[int64][]taskDependentIssue, error) {
	ids, sources := make([]int64, len(events)), make([]string, len(events))
	for i, event := range events {
		ids[i], sources[i] = event.id, event.source
	}
	rows, err := db.Query(ctx, `
		select distinct e.id, team.project_key, team.key
		from unnest($1::bigint[], $2::text[]) as changed(id, source)
		join events e on e.id = changed.id
		join issues source on source.key = changed.source
		join workflow_task_slots s on s.issue_key = source.key
		cross join lateral (
			select e.type = $3 and coalesce(e.payload->>'task' in (s.task_key, s.task_id), false) as task
		) changes
		cross join lateral (
			select a.id, a.task->>'team_issue' as team_issue, a.team_project
			from workflow_task_attempts a
			where a.issue_key = s.issue_key and a.task_key = s.task_key and (a.id = s.attempt or changes.task)
			offset 0
		) a
		join issues team on team.key = a.team_issue and team.project_key = a.team_project
		where team.key <> source.key and case when team.project_key = source.project_key
			then changes.task and a.id = s.attempt and s.closed_at is null and not s.cancelled
			else a.id = s.attempt or team.closed_at is null end
		order by e.id, team.project_key, team.key
	`, ids, sources, report.TaskChangedEvent)
	if err != nil {
		return nil, fmt.Errorf("read task grant wake destinations: %w", err)
	}
	return readWakeTargets(rows)
}

func readWakeTargets(rows pgx.Rows) (map[int64][]taskDependentIssue, error) {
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
	return readWakeTargets(rows)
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
