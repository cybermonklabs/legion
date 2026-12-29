package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowPullVisibility func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) ([]workflowstore.PullReference, error)
type workflowPullVisibilityKey struct{}

// workflowPullCut is the stage-A seam for the item-use reader: without that reader nothing is hidden.
func (s *server) workflowPullCut(ctx context.Context, q store.Queryer, reader model.Viewer, workflow *workflowstore.TaskWorkflow, extra ...workflowstore.PullCutObservation) (workflowstore.PullCut, error) {
	visibility, installed := ctx.Value(workflowPullVisibilityKey{}).(workflowPullVisibility)
	if !installed {
		return workflowstore.PullCut{}, nil
	}
	observations, err := workflow.ReadAnswerPullObservations(ctx, q, extra...)
	if err != nil {
		return workflowstore.PullCut{}, err
	}
	var pulls []workflowstore.PullReference
	for _, observation := range observations {
		pull := observation.PullReference
		pull.Repository = strings.ToLower(pull.Repository)
		if pull.Number > 0 && pull.Repository != "" && !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	hidden, err := visibility(ctx, q, reader, pulls)
	if err != nil || len(hidden) == 0 {
		return workflowstore.PullCut{}, err
	}
	var keys []string
	for _, observation := range observations {
		keys = append(keys, workflowBranchIssueKey.FindAllString(strings.ToUpper(observation.Branch), -1)...)
	}
	for _, pull := range workflow.PullRequests {
		keys = append(keys, workflowBranchIssueKey.FindAllString(strings.ToUpper(pull.OriginalBranch+"/"+pull.Base), -1)...)
	}
	hiddenKeys, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return workflowstore.PullCut{}, err
	}
	return workflowstore.NewPullCut(hidden, observations, func(branch string) bool {
		for _, key := range workflowBranchIssueKey.FindAllString(strings.ToUpper(branch), -1) {
			if hiddenKeys[key] {
				return false
			}
		}
		return true
	}), nil
}

var workflowBranchIssueKey = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}-[0-9]+`)

func workflowDaemonReader(ctx context.Context, q store.Queryer, writer issueWriter, workflow *workflowstore.TaskWorkflow) (func(*report.TaskAttempt) bool, error) {
	own := writer.provesProjectDaemon(workflow.Project)
	allowed := make(map[string]bool)
	if writer.provesProjectDaemon(writer.callerProject) && !own {
		for i := range workflow.Attempts {
			attempt := &workflow.Attempts[i]
			if !workflow.DaemonHoldsAttempt(writer.callerProject, attempt) {
				continue
			}
			if err := taskAttemptTeamCurrent(ctx, q, workflow.Issue, attempt); err != nil {
				var refusal *apiError
				if errors.As(err, &refusal) {
					continue
				}
				return nil, err
			}
			teamIssue := attempt.TeamIssue
			if teamIssue == "" {
				teamIssue = workflow.Issue
			}
			var stopped bool
			if err := q.QueryRow(ctx, `select coalesce((
				select stops_work from (
					select seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
					union all
					select seq, true from events where issue_key = $1 and
						(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
				) lifecycle order by seq desc limit 1
			), false)`, teamIssue).Scan(&stopped); err != nil {
				return nil, err
			}
			allowed[attempt.ID] = !stopped
		}
	}
	return func(attempt *report.TaskAttempt) bool {
		return own || attempt != nil && allowed[attempt.ID]
	}, nil
}

func (answer *issueWorkflowSnapshot) cutHiddenPulls(cut workflowstore.PullCut, holds func(*report.TaskAttempt) bool) {
	if answer.TaskWorkflow == nil || cut.Empty() {
		return
	}
	original := answer.TaskWorkflow
	wire := cut.Workflow(original.TaskWorkflow, holds)
	copy := *original
	copy.TaskWorkflow = wire
	answer.TaskWorkflow = &copy
	own := holds != nil && holds(nil)
	if answer.Plan != nil {
		plan := *answer.Plan
		plan.Tasks = slices.Clone(plan.Tasks)
		for i, task := range plan.Tasks {
			daemon := own
			if !daemon && holds != nil {
				for j := range original.Attempts {
					a := &original.Attempts[j]
					if a.Task == task.ID && holds(a) {
						daemon = true
						break
					}
				}
			}
			plan.Tasks[i] = cut.PlanTask(task, daemon)
		}
		answer.Plan = &plan
	}
	answer.OpeningPullRequest = cut.ResultPull(answer.OpeningPullRequest, own)
	answer.LegacyMergedPulls = slices.DeleteFunc(slices.Clone(answer.LegacyMergedPulls), func(p workflowstore.LegacyMergedPull) bool { return cut.Hidden(p.Repository, p.Number) })
}

func cutWorkflowWriteAnswer(cut workflowstore.PullCut, answer any, daemon bool) any {
	switch value := answer.(type) {
	case report.Receipt:
		return cut.Receipt(value, daemon)
	case *report.Receipt:
		if value == nil {
			return value
		}
		receipt := cut.Receipt(*value, daemon)
		return &receipt
	case report.Confirmation:
		return cut.Confirmation(value, daemon)
	case report.Retirement:
		if value.Receipt != nil {
			receipt := cut.Receipt(*value.Receipt, daemon)
			value.Receipt = &receipt
		}
		return value
	case model.PlanRecord:
		value.Tasks = slices.Clone(value.Tasks)
		for i := range value.Tasks {
			value.Tasks[i] = cut.PlanTask(value.Tasks[i], daemon)
		}
		return value
	default:
		return answer
	}
}

func answerPullObservations(answer any) []workflowstore.PullCutObservation {
	var observations []workflowstore.PullCutObservation
	add := func(repository string, number int, commits ...string) {
		if repository != "" && number > 0 {
			observations = append(observations, workflowstore.PullCutObservation{PullReference: workflowstore.PullReference{Repository: repository, Number: number}, Commits: commits})
		}
	}
	receipt := func(value *report.Receipt) {
		if value != nil && value.PullRequest != nil {
			add(value.PullRequest.Repository, value.PullRequest.Number, value.Commit, value.PullRequest.MergeCommit)
		}
	}
	switch value := answer.(type) {
	case report.Receipt:
		receipt(&value)
	case *report.Receipt:
		receipt(value)
	case report.Retirement:
		receipt(value.Receipt)
	case report.Confirmation:
		if p := value.Placement; p != nil {
			add(p.Repository, p.PullRequest, p.Revision)
		}
		receipt(value.PrecedingReview)
		if c := value.ReviewComparison; c != nil {
			add(c.Repository, c.PullRequest, c.Head, c.Previous)
		}
	case model.PlanRecord:
		for _, task := range value.Tasks {
			add(task.Repository, task.PullRequest)
		}
	}
	return observations
}

func (s *server) cutTaskWriteAnswer(ctx context.Context, q store.Queryer, writer issueWriter, issue, attempt string, answer any) (any, error) {
	if _, installed := ctx.Value(workflowPullVisibilityKey{}).(workflowPullVisibility); !installed {
		return answer, nil
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	reader, _ := viewerFrom(ctx)
	cut, err := s.workflowPullCut(ctx, q, reader, workflow, answerPullObservations(answer)...)
	if err != nil {
		return nil, err
	}
	holds, err := workflowDaemonReader(ctx, q, writer, workflow)
	if err != nil {
		return nil, err
	}
	if record, ok := answer.(model.PlanRecord); ok {
		snapshot := issueWorkflowSnapshot{TaskWorkflow: workflow, Plan: &record}
		snapshot.cutHiddenPulls(cut, holds)
		return *snapshot.Plan, nil
	}
	return cutWorkflowWriteAnswer(cut, answer, holds(workflow.Attempt(attempt))), nil
}

func (s *server) planAnswer(ctx context.Context, q store.Queryer, r *http.Request, record model.PlanRecord) (model.PlanRecord, error) {
	if _, installed := ctx.Value(workflowPullVisibilityKey{}).(workflowPullVisibility); !installed {
		return record, nil
	}
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		return model.PlanRecord{}, err
	}
	answer, err := s.cutTaskWriteAnswer(ctx, q, writer, record.Issue, "", record)
	if err != nil {
		return model.PlanRecord{}, err
	}
	return answer.(model.PlanRecord), nil
}

func (s *server) taskDependencyMatcher(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow) (context.Context, error) {
	_, installed := ctx.Value(workflowPullVisibilityKey{}).(workflowPullVisibility)
	reader, held := viewerFrom(ctx)
	restricted := installed || held && !access.SeesEveryRow(reader)
	if !restricted {
		return ctx, nil
	}
	cut, err := s.workflowPullCut(ctx, q, reader, workflow)
	if err != nil {
		return ctx, err
	}
	var issues []string
	for _, slot := range workflow.Tasks {
		for _, input := range slot.DependencyInputs {
			issues = append(issues, input.Issue)
		}
	}
	for _, attempt := range workflow.Attempts {
		for _, input := range attempt.Definition.DependencyInputs {
			issues = append(issues, input.Issue)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, issues)
	if err != nil {
		return ctx, err
	}
	return workflowstore.WithDependencyInputMatcher(ctx, func(full, sent []report.TaskDependencyResult, replay bool) bool {
		return cut.MatchesDependencyEcho(full, sent, replay, restricted, func(issue string) bool { return !hidden[issue] })
	}), nil
}
