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
	Slots int `json:"slots"`
}

// Steps loads only the native payloads that fit in the listed issues' prefixes.
// The ordered per-task index probes select keys before any wide lookup.
func (read ListedNativeStepRead) Steps(ctx context.Context, q store.Queryer, budgets map[string]map[string]int) (map[string][]StepRead, error) {
	var selected []listedNativeStepBudget
	for issue, tasks := range budgets {
		for task, slots := range tasks {
			selected = append(selected, listedNativeStepBudget{listedNativeTask{issue, task}, slots})
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	stored, err := readTaskRuns(ctx, q, `
		select i.key as issue, chosen.id
		from jsonb_to_recordset($1::jsonb) b(issue text, task text, slots integer)
		join issues i on i.key = b.issue
		cross join lateral (
			select k.id from workflow_task_attempt_keys k
			where k.issue_key = i.key and k.task_id = b.task
				and `+listedNativeStepVisible+` and `+listedNativeStepRan+` and not `+listedNativeStepTwin+`
			order by k.started_at, k.id
			limit b.slots
		) chosen
	`, selected, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read native steps of %d issues: %w", len(budgets), err)
	}
	attempts := map[string][]storedTaskRun{}
	cursors := map[listedNativeTask]listedNativeCursor{}
	for _, run := range stored {
		attempts[run.issue] = append(attempts[run.issue], run)
		task := listedNativeTask{run.issue, run.attempt.Task}
		cursors[task] = listedNativeCursor{task, *run.attempt.StartedAt, run.attempt.ID}
	}
	twins, err := read.twins(ctx, q, cursors)
	if err != nil {
		return nil, err
	}
	steps := make(map[string][]StepRead, len(attempts))
	for issue, held := range attempts {
		steps[issue] = countTwins(nativeRuns(held, read.plans[issue].Versions), twins[issue])
	}
	return steps, nil
}

func countTwins(runs []StepRead, twins []listedNativeTwin) []StepRead {
	offsets := map[nativeStepOrdinal]int{}
	for i := range runs {
		run := &runs[i]
		for len(twins) > 0 && cmp.Or(twins[0].started.Compare(*run.StartedAt), cmp.Compare(twins[0].id, run.ID)) < 0 {
			offsets[twins[0].run]++
			twins = twins[1:]
		}
		run.Attempt += offsets[nativeStepOrdinal{run.Generation, run.Task, run.Kind}]
	}
	return runs
}

// Imported answers by id the run of each attempt whose id is that of a listed historical record
// that has no end or no pull request, which OverNode takes from the attempt. The one id proves no
// import: a person can record an acceptance under the id of an attempt that they cannot see.
func (read ListedNativeStepRead) Imported(ctx context.Context, q store.Queryer, listed map[string]IssueFirstRuns) (map[string]StepRead, error) {
	type node struct {
		Issue string `json:"issue"`
		ID    string `json:"id"`
	}
	var nodes []node
	for issue, first := range listed {
		for _, step := range first.Steps {
			if step.EndedAt != nil && step.PullRequest != nil || uuid.Validate(step.ID) != nil {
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
		join workflow_task_attempt_keys k on k.issue_key = i.key and k.id = b.id
		where `+listedNativeStepVisible, nodes, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read the attempts of %d historical steps: %w", len(nodes), err)
	}
	runs := make(map[string]StepRead, len(stored))
	for _, attempt := range stored {
		if run, ran := attempt.run(); ran {
			runs[run.ID] = run
		}
	}
	return runs, nil
}
