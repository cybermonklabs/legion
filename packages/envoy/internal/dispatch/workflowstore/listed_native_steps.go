package workflowstore

import (
	"cmp"
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type listedNativeStepBudget struct {
	listedNativeTask
	Slots *int `json:"slots"`
}

// Steps loads only the native payloads that fit in the listed issues' prefixes.
// The ordered per-task index probes select keys before any wide lookup.
func (read ListedNativeStepRead) Steps(ctx context.Context, q store.Queryer, budgets map[string]map[string]int) (map[string][]StepRead, error) {
	var selected []listedNativeStepBudget
	for issue, tasks := range budgets {
		for task, slots := range tasks {
			selected = append(selected, listedNativeStepBudget{listedNativeTask{issue, task}, &slots})
		}
	}
	stored, err := read.chosen(ctx, q, selected)
	if err != nil {
		return nil, err
	}
	attempts := map[string][]storedTaskRun{}
	cursors := map[listedNativeTask]listedNativeCursor{}
	for _, run := range stored {
		attempts[run.issue] = append(attempts[run.issue], run)
		task := listedNativeTask{run.issue, run.attempt.Task}
		cursors[task] = listedNativeCursor{task, *run.attempt.StartedAt, run.attempt.ID}
	}
	unlisted, err := read.unlisted(ctx, q, cursors)
	if err != nil {
		return nil, err
	}
	steps := make(map[string][]StepRead, len(attempts))
	for issue, held := range attempts {
		steps[issue] = countUnlisted(nativeRuns(held, read.plans[issue].Versions), unlisted[issue])
	}
	return steps, nil
}

// TaskRuns loads every native run of the named tasks of each issue. It gives them no number.
func (read ListedNativeStepRead) TaskRuns(ctx context.Context, q store.Queryer, tasks map[string][]string) (map[string][]StepRead, error) {
	var selected []listedNativeStepBudget
	for issue, named := range tasks {
		for _, task := range named {
			selected = append(selected, listedNativeStepBudget{listedNativeTask: listedNativeTask{issue, task}})
		}
	}
	stored, err := read.chosen(ctx, q, selected)
	if err != nil {
		return nil, err
	}
	runs := make(map[string][]StepRead, len(tasks))
	for _, attempt := range stored {
		runs[attempt.issue] = append(runs[attempt.issue], attempt.run())
	}
	return runs, nil
}

func (read ListedNativeStepRead) chosen(ctx context.Context, q store.Queryer, budgets []listedNativeStepBudget) ([]storedTaskRun, error) {
	if len(budgets) == 0 {
		return nil, nil
	}
	stored, err := readTaskRuns(ctx, q, `
		select i.key as issue, chosen.id
		from jsonb_to_recordset($1::jsonb) b(issue text, task text, slots integer)
		join issues i on i.key = b.issue
		cross join lateral (
			select k.id from workflow_task_attempts k
			where k.issue_key = i.key and k.task_id = b.task
				and `+listedNativeStepVisible+` and `+listedNativeStepRan+` and not `+listedNativeStepTwin+`
			order by k.started_at, k.id
			limit b.slots
		) chosen
	`, budgets, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read native steps of %d tasks: %w", len(budgets), err)
	}
	return stored, nil
}

func countUnlisted(runs []StepRead, unlisted []listedNativeUnlisted) []StepRead {
	offsets := map[nativeStepOrdinal]int{}
	for i := range runs {
		run := &runs[i]
		for len(unlisted) > 0 && cmp.Or(unlisted[0].started.Compare(*run.StartedAt), cmp.Compare(unlisted[0].id, run.ID)) < 0 {
			offsets[unlisted[0].run]++
			unlisted = unlisted[1:]
		}
		run.Attempt += offsets[nativeStepOrdinal{run.Generation, run.Task, run.Kind}]
	}
	return runs
}

// Imported answers, by issue, the run of each attempt that has the id of a listed historical record
// and can end it (OverNode).
func (read ListedNativeStepRead) Imported(ctx context.Context, q store.Queryer, listed map[string]IssueFirstRuns) (map[string][]StepRead, error) {
	type node struct {
		Issue string `json:"issue"`
		ID    string `json:"id"`
	}
	var nodes []node
	for issue, first := range listed {
		for _, step := range first.Steps {
			if step.Ended() || uuid.Validate(step.ID) != nil {
				continue
			}
			nodes = append(nodes, node{issue, step.ID})
		}
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	stored, err := readTaskRuns(ctx, q, `
		select i.key as issue, k.id
		from jsonb_to_recordset($1::jsonb) b(issue text, id uuid)
		join issues i on i.key = b.issue
		join workflow_task_attempts k on k.issue_key = i.key and k.id = b.id
		where `+listedNativeStepVisible, nodes, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read the attempts of %d historical steps: %w", len(nodes), err)
	}
	runs := make(map[string][]StepRead, len(listed))
	for _, attempt := range stored {
		runs[attempt.issue] = append(runs[attempt.issue], attempt.run())
	}
	return runs, nil
}
