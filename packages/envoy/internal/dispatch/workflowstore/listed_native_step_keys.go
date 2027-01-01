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
	visibleProjects []string
}

func NewListedNativeStepRead(plans map[string]IssuePlans, visibleProjects []string) ListedNativeStepRead {
	return ListedNativeStepRead{plans: plans, visibleProjects: visibleProjects}
}

const listedNativeStepVisible = `(k.team_project in ('', i.project_key) or $2::text[] is null or k.team_project = any($2))`

// An attempt is a run from its first launch that has a session.
const listedNativeStepRan = `exists (
	select from workflow_run_launches l where l.issue_key = k.issue_key and l.run_id = k.id and l.session <> ''
)`

func listedStepWriterVisible(projects string) string {
	return `coalesce(o.writer_projects, public.unfilled_step_writer_projects(o.id))
		<@ array_append(` + projects + `::text[], i.project_key)`
}

var listedNativeStepTwin = `exists (
	select from workflow_step_order o where o.id = k.id::text collate "C" and o.issue = i.key
		and ($2::text[] is null or ` + listedStepWriterVisible("$2") + `)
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
	rows, err := q.Query(ctx, `
		select i.key, groups.task_id, groups.runs
		from issues i
		cross join lateral (
			select k.task_id, count(*) as runs, min(k.started_at) as started_at
			from workflow_task_attempt_keys k
			where k.issue_key = i.key and `+listedNativeStepVisible+` and `+listedNativeStepRan+` and not `+listedNativeStepTwin+`
			group by k.task_id
		) groups
		cross join lateral (
			select k.id from workflow_task_attempt_keys k
			where k.issue_key = i.key and k.task_id = groups.task_id and k.started_at = groups.started_at
				and `+listedNativeStepVisible+` and `+listedNativeStepRan+` and not `+listedNativeStepTwin+`
			order by k.id limit 1
		) first
		where i.key = any($1)
		order by i.key, groups.started_at, first.id
	`, keys, read.visibleProjects)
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
	run     nativeStepOrdinal
	id      string
	started time.Time
}

// The page numbers the attempts before it drops those that a historical record shows already.
// Read the keys of these twins before each selected task's last attempt. No attempt or launch
// payload is needed for a twin.
func (read ListedNativeStepRead) twins(ctx context.Context, q store.Queryer, cursors map[listedNativeTask]listedNativeCursor) (map[string][]listedNativeTwin, error) {
	if len(cursors) == 0 {
		return nil, nil
	}
	limits := make([]listedNativeCursor, 0, len(cursors))
	for _, cursor := range cursors {
		limits = append(limits, cursor)
	}
	rows, err := q.Query(ctx, `
		select i.key, k.task_id, k.task_key, k.plan_id, k.id::text, k.started_at
		from jsonb_to_recordset($1::jsonb) b(issue text, task text, started timestamptz, id uuid)
		join issues i on i.key = b.issue
		join workflow_task_attempt_keys k on k.issue_key = i.key and k.task_id = b.task
		where (k.started_at, k.id) < (b.started, b.id) and `+listedNativeStepVisible+` and `+listedNativeStepRan+` and `+listedNativeStepTwin+`
		order by i.key, k.started_at, k.id
	`, limits, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
	}
	defer rows.Close()
	generations := map[string]map[string]int64{}
	twins := map[string][]listedNativeTwin{}
	for rows.Next() {
		var issue, task, key, plan string
		var twin listedNativeTwin
		if err := rows.Scan(&issue, &task, &key, &plan, &twin.id, &twin.started); err != nil {
			return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
		}
		if generations[issue] == nil {
			generations[issue] = planGenerations(read.plans[issue].Versions)
		}
		kind, _ := nativeStepPlacement(key)
		twin.run = nativeStepOrdinal{runGeneration(generations[issue][plan], key), task, kind}
		twins[issue] = append(twins[issue], twin)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read historical twins of listed native steps: %w", err)
	}
	return twins, nil
}
