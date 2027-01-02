package workflowstore

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WithNativeEnds gives a step that no record of its own ends, and that runs on as a native attempt of
// the same id since a continued import brought it, the end of that attempt once it has one, and answers
// the ids of the steps that such an attempt carries on. The daemon writes the end of such a run to the
// attempt alone. The step keeps its place and its attempt number, and each fact that the attempt does
// not name.
func WithNativeEnds(steps []StepRead, native []model.StepRecord) ([]StepRead, map[string]bool) {
	attempts := make(map[string]model.StepRecord, len(native))
	for _, run := range native {
		attempts[run.ID] = run
	}
	joined, carried := slices.Clone(steps), map[string]bool{}
	for index := range joined {
		step := &joined[index]
		run, held := attempts[step.ID]
		if !held {
			continue
		}
		step.fillRetroRating(run)
		if step.ended() {
			continue
		}
		carried[step.ID] = true
		if run.EndedAt != nil || run.Result != "" {
			step.endAs(run)
		}
	}
	return joined, carried
}

func (step StepRead) ended() bool { return step.EndedAt != nil || step.Result != "" }

func (step *StepRead) endAs(run model.StepRecord) {
	step.EndedAt, step.Result = run.EndedAt, run.Result
	for _, fact := range []struct {
		held  *string
		named *string
	}{
		{&step.Agent, &run.Agent}, {&step.Session, &run.Session}, {&step.Model, &run.Model}, {&step.Report, run.Report},
		{&step.StartCommit, run.StartCommit}, {&step.EndCommit, run.EndCommit},
	} {
		if fact.named != nil && *fact.named != "" {
			*fact.held = *fact.named
		}
	}
	if run.Repo != nil && run.PullRequest != nil {
		step.PullRequest = &StepPullRequest{Repo: *run.Repo, Number: *run.PullRequest}
	}
}

func (step *StepRead) fillRetroRating(run model.StepRecord) {
	if step.Kind == StepKindRetro && step.Rating == nil && run.Rating != nil && run.RatingReason != nil {
		step.Rating = &StepRating{Rating: *run.Rating, Reason: *run.RatingReason}
	}
}

// WithEnds reads the native attempts that can supply a missing end or retro rating to a listed step.
func (read ListedNativeStepRead) WithEnds(ctx context.Context, q store.Queryer, runs map[string]IssueFirstRuns) error {
	type lookup struct {
		Issue string    `json:"issue"`
		Run   uuid.UUID `json:"run"`
	}
	var lookups []lookup
	for issue, held := range runs {
		if len(read.generations[issue]) == 0 {
			continue
		}
		for _, step := range held.Steps {
			if run, err := uuid.Parse(step.ID); err == nil && (!step.ended() || step.Kind == StepKindRetro && step.Rating == nil) {
				lookups = append(lookups, lookup{issue, run})
			}
		}
	}
	if len(lookups) == 0 {
		return nil
	}
	native, _, err := read.picked(ctx, q, `
		select i.key as issue, k.id, k.started_at, bound.launch
		from jsonb_to_recordset($1::jsonb) b(issue text, run uuid)
		join issues i on i.key = b.issue
		join workflow_task_attempt_keys k on k.issue_key = i.key and k.id = b.run `+listedNativeStepLaunch+`
		where `+listedNativeStepVisible, lookups)
	if err != nil {
		return err
	}
	for issue, workflow := range native {
		held := runs[issue]
		held.Steps, _ = WithNativeEnds(held.Steps, listedNativeStepRecords(workflow.Attempts, nil))
		runs[issue] = held
	}
	return nil
}
