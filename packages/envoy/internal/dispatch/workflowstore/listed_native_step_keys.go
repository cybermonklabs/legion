package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ListedNativeStepRead holds the plan and sight facts of one issue-list snapshot.
// A nil visibleProjects means that the reader can see attempts from any project.
// A non-nil list names exactly the projects the reader can see.
type ListedNativeStepRead struct {
	plans           map[string]IssuePlans
	generations     map[string]map[string]int64
	visibleProjects []string
}

func NewListedNativeStepRead(plans map[string]IssuePlans, visibleProjects []string) ListedNativeStepRead {
	generations := make(map[string]map[string]int64, len(plans))
	for issue, held := range plans {
		byPlan := make(map[string]int64, len(held.Versions))
		for _, version := range held.Versions {
			plan := version.Plan
			if plan.Generation > 0 {
				byPlan[plan.ID] = plan.Generation
			} else {
				delete(byPlan, plan.ID)
			}
		}
		if len(byPlan) != 0 {
			generations[issue] = byPlan
		}
	}
	return ListedNativeStepRead{plans: plans, generations: generations, visibleProjects: visibleProjects}
}

const listedNativeStepMetadata = `
	cross join lateral (
		select m.plan_id, m.team_project from workflow_task_attempts m
		where m.issue_key = k.issue_key and m.id = k.id and m.plan_id <> ''
		limit 1
	) metadata`

// A standing report selects its own launch. The latest launch is used only when
// there is no standing report. Apply the session check to the selected launch.
const listedNativeStepLaunch = `
	left join lateral (
		select r.launch from workflow_run_reports r
		where r.issue_key = k.issue_key and r.run_id = k.id and r.state in ('accepted', 'applied')
		limit 1
	) standing on true
	join lateral (
		select l.launch from workflow_run_launches l
		where l.issue_key = k.issue_key and l.run_id = k.id and l.session <> ''
			and l.launch = coalesce(standing.launch, (
				select latest.launch from workflow_run_launches latest
				where latest.issue_key = k.issue_key and latest.run_id = k.id
				order by latest.launch desc limit 1
			))
		limit 1
	) bound on true`

const listedNativeStepVisible = `k.plan_id <> '' and ($2::jsonb->i.key) ? metadata.plan_id
	and (metadata.team_project in ('', i.project_key) or $3::text[] is null or metadata.team_project = any($3))`

const listedNativeStepTwin = `exists (
	select from workflow_step_order o where o.id = k.id::text collate "C" and o.issue = i.key
)`

// ListedNativeStepCounts holds exact nonduplicate counts and tasks ordered by
// their first visible native record. The caller uses this order for tasks with
// no history that are absent from the latest plan.
type ListedNativeStepCounts struct {
	ByTask map[string]int
	Order  []string
	Total  int
}

func (read ListedNativeStepRead) Counts(ctx context.Context, q store.Queryer, keys []string) (map[string]ListedNativeStepCounts, error) {
	if len(read.generations) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select i.key, groups.task_id, groups.runs
		from issues i
		cross join lateral (
			select k.task_id, count(*) as runs, min(k.started_at) as started_at
			from workflow_task_attempts k `+listedNativeStepMetadata+listedNativeStepLaunch+`
			where k.issue_key = i.key and `+listedNativeStepVisible+` and not `+listedNativeStepTwin+`
			group by k.task_id
		) groups
		cross join lateral (
			select k.id from workflow_task_attempts k `+listedNativeStepMetadata+listedNativeStepLaunch+`
			where k.issue_key = i.key and k.task_id = groups.task_id and k.started_at = groups.started_at
				and `+listedNativeStepVisible+` and not `+listedNativeStepTwin+`
			order by k.id limit 1
		) first
		where i.key = any($1) and $2::jsonb ? i.key
		order by i.key, groups.started_at, first.id
	`, keys, read.generations, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("count native steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	counts := map[string]ListedNativeStepCounts{}
	for rows.Next() {
		var issue, task string
		var runs int
		if err := rows.Scan(&issue, &task, &runs); err != nil {
			return nil, fmt.Errorf("count native steps of %d issues: %w", len(keys), err)
		}
		held := counts[issue]
		if held.ByTask == nil {
			held.ByTask = map[string]int{}
		}
		held.ByTask[task] = runs
		held.Order = append(held.Order, task)
		held.Total += runs
		counts[issue] = held
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count native steps of %d issues: %w", len(keys), err)
	}
	return counts, nil
}

type listedNativeTask struct {
	Issue string `json:"issue"`
	Task  string `json:"task"`
}

type listedNativeCursor struct {
	listedNativeTask
	Started time.Time `json:"started"`
	ID      string    `json:"id"`
}

type listedNativeTwin struct {
	task, key, id string
	started       time.Time
	generation    int64
}

// A task-form projection assigns ordinals before dropping historical twins.
// Read the keys of twins before each selected task's last attempt. No attempt or
// launch payload is needed for a twin, and a positional plan skips this read.
func (read ListedNativeStepRead) twins(ctx context.Context, q store.Queryer, cursors map[listedNativeTask]listedNativeCursor) (map[string][]listedNativeTwin, error) {
	if len(cursors) == 0 {
		return nil, nil
	}
	limits := make([]listedNativeCursor, 0, len(cursors))
	for _, cursor := range cursors {
		limits = append(limits, cursor)
	}
	rows, err := q.Query(ctx, `
		select i.key, k.task_id, k.task_key, k.id::text, k.started_at, ($2::jsonb->i.key->>metadata.plan_id)::bigint
		from jsonb_to_recordset($1::jsonb) b(issue text, task text, started timestamptz, id uuid)
		join issues i on i.key = b.issue
		join workflow_task_attempts k on k.issue_key = i.key and k.task_id = b.task
		`+listedNativeStepMetadata+listedNativeStepLaunch+`
		where (k.started_at, k.id) < (b.started, b.id) and `+listedNativeStepVisible+` and `+listedNativeStepTwin+`
		order by i.key, k.started_at, k.id
	`, limits, read.generations, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
	}
	defer rows.Close()
	twins := map[string][]listedNativeTwin{}
	for rows.Next() {
		var issue string
		var twin listedNativeTwin
		if err := rows.Scan(&issue, &twin.task, &twin.key, &twin.id, &twin.started, &twin.generation); err != nil {
			return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
		}
		twins[issue] = append(twins[issue], twin)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
	}
	return twins, nil
}
