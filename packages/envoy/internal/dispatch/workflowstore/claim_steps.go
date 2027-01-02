package workflowstore

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const activeClaimPlansStatement = `
	select n.id, n.attributes->'` + claimPlanKind + `'
	from workflow_nodes n
	where n.kind = '` + claimPlanKind + `' and n.id = any($1)
		and not exists (
			select 1 from workflow_tuples t join workflow_nodes p on p.kind = t.from_kind and p.id = t.from_id
			where t.to_kind = '` + KindIssue + `' and t.to_id = n.id and t.kind = '` + RelationPartOf + `'
				and t.from_kind = '` + KindPlan + `' and t.asserted
		)`

func scanActiveClaimPlans(rows pgx.Rows) (map[string]ClaimPlan, error) {
	plans := make(map[string]ClaimPlan)
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var plan ClaimPlan
		if err := json.Unmarshal(raw, &plan); err != nil {
			return nil, err
		}
		plans[key] = plan
	}
	return plans, rows.Err()
}

func ReadActiveClaimPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]ClaimPlan, error) {
	rows, err := q.Query(ctx, activeClaimPlansStatement, issues)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanActiveClaimPlans(rows)
}

func QueueClaimProgress(batch *pgx.Batch, issue string, progress *model.IssueProgress) {
	batch.Queue(activeClaimPlansStatement, []string{issue}).Query(func(rows pgx.Rows) error {
		plans, err := scanActiveClaimPlans(rows)
		if plan, present := plans[issue]; present {
			progress.ClaimSteps = new(plan.stepProgress())
		}
		return err
	})
}

func (plan ClaimPlan) stepProgress() model.ProgressCount {
	var count model.ProgressCount
	for _, task := range plan.Tasks {
		for _, step := range plan.StepsOf(task) {
			if step.State == model.ClaimStepDropped {
				continue
			}
			count.Total++
			if step.State == model.ClaimStepDone {
				count.Done++
			}
		}
	}
	return count
}

func claimStepNames(task PlanTask) []string {
	if len(task.Steps) == 0 {
		return []string{task.ID}
	}
	var names []string
	for _, word := range task.Steps {
		names = append(names, JoinedSteps(word)...)
	}
	return names
}

// StepsOf returns the current recorded state in the order of the claim outline.
func (plan ClaimPlan) StepsOf(task PlanTask) []model.ClaimStep {
	names := claimStepNames(task)
	steps := make([]model.ClaimStep, len(names))
	for index, name := range names {
		place := index + 1
		timing := plan.StepStates[task.ID][place]
		if timing.State == "" {
			timing.State = model.ClaimStepNotStarted
		}
		steps[index] = model.ClaimStep{ClaimStepTiming: timing, Step: place, Name: name}
	}
	return steps
}

func (plan ClaimPlan) retainStepStates(tasks []PlanTask) map[string]map[int]model.ClaimStepTiming {
	if len(plan.StepStates) == 0 {
		return nil
	}
	oldTasks := make(map[string]PlanTask, len(plan.Tasks))
	for _, task := range plan.Tasks {
		oldTasks[task.ID] = task
	}
	next := make(map[string]map[int]model.ClaimStepTiming)
	for _, task := range tasks {
		old, ok := oldTasks[task.ID]
		if !ok || (len(old.Steps) == 0) != (len(task.Steps) == 0) {
			continue
		}
		states := plan.StepStates[task.ID]
		if len(states) == 0 {
			continue
		}
		byName := make(map[string][]model.ClaimStepTiming)
		for index, name := range claimStepNames(old) {
			byName[name] = append(byName[name], states[index+1])
		}
		for index, name := range claimStepNames(task) {
			overlap := byName[name]
			if len(overlap) == 0 {
				continue
			}
			byName[name] = overlap[1:]
			if overlap[0].State == "" {
				continue
			}
			if next[task.ID] == nil {
				next[task.ID] = make(map[int]model.ClaimStepTiming)
			}
			next[task.ID][index+1] = overlap[0]
		}
	}
	return next
}

func claimStepPlace(task PlanTask, given string, steps []string) (int, error) {
	if given == "" {
		if len(task.Steps) == 0 {
			return 1, nil
		}
		return 0, refusal(ErrPlanInput, "task %s has named steps. Give its step name or number", task.ID)
	}
	if place, err := strconv.Atoi(given); err == nil && place > 0 && place <= len(steps) {
		return place, nil
	}
	index := slices.Index(steps, given)
	if index < 0 {
		return 0, refusal(ErrPlanInput, "task %s has no step %q", task.ID, given)
	}
	if slices.Contains(steps[index+1:], given) {
		return 0, refusal(ErrPlanInput, "task %s names step %q more than once. Give its step number", task.ID, given)
	}
	return index + 1, nil
}

func (plan ClaimPlan) unfinishedNeeds(task PlanTask) []string {
	needs := []string{}
	if task.Needs == nil {
		return needs
	}
	for _, need := range *task.Needs {
		index := slices.IndexFunc(plan.Tasks, func(other PlanTask) bool { return other.ID == need })
		if index == -1 || model.ClaimTaskTimingOf(plan.StepsOf(plan.Tasks[index])).State != model.ClaimTaskDone {
			needs = append(needs, need)
		}
	}
	return needs
}

// ChangeClaimStep updates the plan's own timing fact. The caller holds the issue lock.
func ChangeClaimStep(ctx context.Context, tx pgx.Tx, issue, taskID, step, action string, actor model.Actor, at time.Time) (model.ClaimStepChange, bool, error) {
	var state string
	switch action {
	case "start":
		state = model.ClaimStepRunning
	case "done":
		state = model.ClaimStepDone
	case "drop":
		state = model.ClaimStepDropped
	default:
		return model.ClaimStepChange{}, false, refusal(ErrPlanInput, "give action start, done or drop")
	}
	plan, err := readClaimPlan(ctx, tx, issue, true)
	if err != nil {
		return model.ClaimStepChange{}, false, err
	}
	if plan == nil {
		return model.ClaimStepChange{}, false, refusal(ErrPlanInput, "write a claim plan before recording a step")
	}
	index := slices.IndexFunc(plan.Tasks, func(task PlanTask) bool { return task.ID == taskID })
	if index == -1 {
		return model.ClaimStepChange{}, false, refusal(ErrPlanInput, "the claim plan has no task %q", taskID)
	}
	task := plan.Tasks[index]
	names := claimStepNames(task)
	place, err := claimStepPlace(task, strings.TrimSpace(step), names)
	if err != nil {
		return model.ClaimStepChange{}, false, err
	}
	timing := plan.StepStates[taskID][place]
	answer := model.ClaimStepChange{Task: taskID, UnfinishedNeeds: []string{}}
	if state == model.ClaimStepRunning {
		answer.UnfinishedNeeds = plan.unfinishedNeeds(task)
	}
	changed := timing.State != state
	if changed {
		utc := at.UTC()
		timing.State = state
		if state == model.ClaimStepRunning {
			timing.StartedAt, timing.EndedAt = &utc, nil
		} else {
			timing.EndedAt = &utc
		}
		if plan.StepStates == nil {
			plan.StepStates = make(map[string]map[int]model.ClaimStepTiming)
		}
		if plan.StepStates[taskID] == nil {
			plan.StepStates[taskID] = make(map[int]model.ClaimStepTiming)
		}
		plan.StepStates[taskID][place] = timing
		if err := writeClaimPlan(ctx, tx, issue, plan.Version, *plan, actor, at); err != nil {
			return model.ClaimStepChange{}, false, err
		}
	}
	answer.Step = model.ClaimStep{ClaimStepTiming: timing, Step: place, Name: names[place-1]}
	return answer, changed, nil
}
