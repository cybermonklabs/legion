package api

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowPullSight struct {
	Hidden       []workflowstore.PullReference
	SourceHidden []workflowstore.PullReference
}

type workflowPullVisibility func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error)

func (s *server) workflowPullCut(ctx context.Context, q store.Queryer, reader model.Viewer, load func() (*workflowstore.TaskWorkflow, error), extra ...workflowstore.PullCutObservation) (workflowstore.PullCut, *workflowstore.TaskWorkflow, error) {
	if s.workflowPullVisibility == nil {
		return workflowstore.PullCut{}, nil, nil
	}
	workflow, err := load()
	if err != nil {
		return workflowstore.PullCut{}, nil, err
	}
	var observations []workflowstore.PullCutObservation
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsTaskWorkflow, func(q store.Queryer) error {
		var err error
		observations, err = workflow.ReadAnswerPullObservations(ctx, q, extra...)
		return err
	}); err != nil {
		return workflowstore.PullCut{}, nil, err
	}
	var pulls []workflowstore.PullReference
	for _, observation := range observations {
		pull := observation.PullReference
		pull.Repository = strings.ToLower(pull.Repository)
		if pull.Number > 0 && pull.Repository != "" && !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	sight, err := s.workflowPullVisibility(ctx, q, reader, pulls)
	if err != nil || len(sight.Hidden)+len(sight.SourceHidden) == 0 {
		return workflowstore.PullCut{}, workflow, err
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
		return workflowstore.PullCut{}, nil, err
	}
	cut := workflowstore.NewPullCut(append(slices.Clone(sight.Hidden), sight.SourceHidden...), observations, func(branch string) bool {
		for _, key := range workflowBranchIssueKey.FindAllString(strings.ToUpper(branch), -1) {
			if hiddenKeys[key] {
				return false
			}
		}
		return true
	})
	return cut.WithSourceHidden(sight.SourceHidden, observations), workflow, nil
}

var workflowBranchIssueKey = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}-[0-9]+`)

func workflowDaemonReader(ctx context.Context, q store.Queryer, writer issueWriter, workflow *workflowstore.TaskWorkflow, cut workflowstore.PullCut) (workflowstore.PullCut, func(*report.TaskAttempt) bool, error) {
	own := writer.provesProjectDaemon(workflow.Project)
	openingPull := own && workflow.Plan == nil
	if openingPull {
		cut = cut.ForOwnDaemon()
	}
	allowed := make(map[string]bool)
	holdingTeamDaemon := writer.provesProjectDaemon(writer.callerProject) && !own
	if holdingTeamDaemon {
		for i := range workflow.Attempts {
			attempt := &workflow.Attempts[i]
			if !workflow.DaemonHoldsAttempt(writer.callerProject, attempt) {
				continue
			}
			var err error
			if allowed[attempt.ID], err = taskTeamWorks(ctx, q, workflow.Issue, attempt); err != nil {
				return cut, nil, err
			}
		}
	}
	if writer.provesProjectDaemon(writer.callerProject) {
		var imported workflowstore.ImportedPulls
		if err := store.AsOwnerIn(ctx, q, store.OwnerReadsTaskWorkflow, func(q store.Queryer) error {
			var err error
			imported, err = workflow.ReadImportedPulls(ctx, q, writer.callerProject)
			return err
		}); err != nil {
			return cut, nil, err
		}
		cut = cut.ForImporter(imported).ForTeam(workflow.Attempts, writer.callerProject)
	}
	return cut, func(attempt *report.TaskAttempt) bool {
		return own || attempt != nil && allowed[attempt.ID]
	}, nil
}

// taskTeamWorks says whether the attempt's team run is still its issue's current one, and that issue not stopped.
func taskTeamWorks(ctx context.Context, q store.Queryer, issue string, attempt *workflowstore.TaskAttempt) (bool, error) {
	if err := taskAttemptTeamCurrent(ctx, q, issue, attempt); err != nil {
		var refusal *apiError
		if errors.As(err, &refusal) {
			return false, nil
		}
		return false, err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = issue
	}
	var stopped bool
	err := q.QueryRow(ctx, `select coalesce((
		select stops_work from (
			select seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
			union all
			select seq, true from events where issue_key = $1 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		) lifecycle order by seq desc limit 1
	), false)`, teamIssue).Scan(&stopped)
	return !stopped, err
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
			if cut.ReturnsPlanTask(plan.ID, task) {
				plan.Tasks[i].Repository, plan.Tasks[i].PullRequest = task.Repository, task.PullRequest
			}
		}
		answer.Plan = &plan
	}
	answer.OpeningPullRequest = cut.ResultPull(answer.OpeningPullRequest, own)
	answer.LegacyMergedPulls = slices.DeleteFunc(slices.Clone(answer.LegacyMergedPulls), func(p workflowstore.LegacyMergedPull) bool { return cut.Hidden(p.Repository, p.Number) })
}

// cutWorkflowWriteAnswer leaves a launch confirmation whole for the daemon that asked for it: the daemon
// starts its worker from the confirmed place, and refuses to without one.
func cutWorkflowWriteAnswer(cut workflowstore.PullCut, answer any, attempt *workflowstore.TaskAttempt, daemon bool) any {
	switch value := answer.(type) {
	case report.Receipt:
		return cut.Receipt(value, false)
	case *report.Receipt:
		if value == nil {
			return value
		}
		receipt := cut.Receipt(*value, false)
		return &receipt
	case report.Confirmation:
		return cut.Confirmation(value, attempt, daemon)
	case report.Retirement:
		if value.Receipt != nil {
			receipt := cut.Receipt(*value.Receipt, false)
			value.Receipt = &receipt
		}
		return value
	case model.PlanRecord:
		value.Tasks = slices.Clone(value.Tasks)
		for i := range value.Tasks {
			value.Tasks[i] = cut.PlanTask(value.Tasks[i], false)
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
	reader, _ := viewerFrom(ctx)
	cut, workflow, err := s.workflowPullCut(ctx, q, reader, func() (*workflowstore.TaskWorkflow, error) {
		return workflowstore.ReadTaskWorkflowAs(ctx, q, store.OwnerReadsTaskWorkflow, issue)
	}, answerPullObservations(answer)...)
	if err != nil || cut.Empty() {
		return answer, err
	}
	if _, confirms := answer.(report.Confirmation); !confirms {
		return cutWorkflowWriteAnswer(cut, answer, nil, false), nil
	}
	cut, holds, err := workflowDaemonReader(ctx, q, writer, workflow, cut)
	if err != nil {
		return nil, err
	}
	launched := workflow.Attempt(attempt)
	return cutWorkflowWriteAnswer(cut, answer, launched, holds(launched)), nil
}

// refuseUnknownLaunchPull decides before the launch is stored. It gives one refusal for a pull request
// that Dispatch does not know and for one hidden from the daemon: a difference would tell the daemon
// that the hidden one exists. The first launch that an import prepared passes where its repository is
// open to the daemon, which sent the number itself, and taskLaunchPlacement decides it alone.
// While no row is withheld from the daemon, any number can launch.
func (s *server) refuseUnknownLaunchPull(ctx context.Context, q store.Queryer, writer issueWriter, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, launch int64, repository string, number int) error {
	reader, held := viewerFrom(ctx)
	if number <= 0 || !held || access.SeesEveryRow(reader) {
		return nil
	}
	prepared := attempt.PreparedPlacement != nil && launch == 1
	if !prepared && workflow.Pull(repository, number) == nil {
		head, err := workflowstore.ReadTaskPullHead(ctx, q, repository, number)
		if err != nil {
			return err
		}
		if head.Repository == "" {
			return errReportStale
		}
	}
	var refused bool
	var err error
	if prepared {
		var cut workflowstore.PullCut
		cut, err = s.namedPullCut(ctx, q, workflow, repository, number)
		refused = cut.SourceHidden(repository, number)
	} else {
		refused, err = s.pullHiddenFromDaemon(ctx, q, writer, workflow, attempt, repository, number)
	}
	if err == nil && refused {
		return errReportStale
	}
	return err
}

func refuseLaunchWithoutInputCommit(ctx context.Context, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt,
	launch int64, input report.Binding, placement *report.Placement) error {
	reader, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(reader) || input.Revision != "" || placement.PullRequest != 0 || retainedTaskLaunch(attempt, launch) != nil {
		return nil
	}
	for _, edge := range slices.Backward(attempt.Inputs) {
		source := workflow.Attempt(edge.Attempt)
		if !edge.Attests || source == nil || source.Report == nil {
			continue
		}
		if source.Report.Commit != "" {
			return errReportStale
		}
		return nil
	}
	return nil
}

func (s *server) namedPullCut(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, repository string, number int) (workflowstore.PullCut, error) {
	reader, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(reader) {
		return workflowstore.PullCut{}, nil
	}
	cut, _, err := s.workflowPullCut(ctx, q, reader, func() (*workflowstore.TaskWorkflow, error) { return workflow, nil },
		workflowstore.PullCutObservation{PullReference: workflowstore.PullReference{Repository: repository, Number: number}})
	return cut, err
}

// pullHiddenFromDaemon says whether the pull is hidden from the daemon and outside its exception for the attempt.
// Where it is, the daemon gets the answer that it would get for a pull that Dispatch has not read.
func (s *server) pullHiddenFromDaemon(ctx context.Context, q store.Queryer, writer issueWriter, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, repository string, number int) (bool, error) {
	cut, err := s.namedPullCut(ctx, q, workflow, repository, number)
	if err != nil || cut.Empty() {
		return false, err
	}
	cut, holds, err := workflowDaemonReader(ctx, q, writer, workflow, cut)
	if err != nil {
		return false, err
	}
	return cut.Placement(&report.Placement{Repository: repository, PullRequest: number}, holds(attempt)) == nil, nil
}

func (s *server) planAnswer(ctx context.Context, q store.Queryer, record model.PlanRecord) (model.PlanRecord, error) {
	answer, err := s.cutTaskWriteAnswer(ctx, q, issueWriter{}, record.Issue, "", record)
	if err != nil {
		return model.PlanRecord{}, err
	}
	return answer.(model.PlanRecord), nil
}

func (s *server) taskDependencyMatcher(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, project string) (context.Context, error) {
	reader, held := viewerFrom(ctx)
	cut, asked, err := s.workflowPullCut(ctx, q, reader, func() (*workflowstore.TaskWorkflow, error) { return workflow, nil })
	if err != nil {
		return ctx, err
	}
	restricted := asked != nil || held && !access.SeesEveryRow(reader)
	if !restricted {
		return ctx, nil
	}
	visibility, err := workflow.TaskDependencyEvidenceVisibility(taskDependencyContext(ctx, project), q)
	if err != nil {
		return ctx, err
	}
	return workflowstore.WithDependencyInputMatcher(ctx, func(full, sent []report.TaskDependencyResult, replay bool) bool {
		return cut.MatchesDependencyEcho(full, sent, replay, restricted, visibility.Visible)
	}), nil
}
