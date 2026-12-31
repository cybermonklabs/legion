package workflowstore

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MadeByDaemon requires proof from the credential that first wrote the run.
func (s Step) MadeByDaemon() bool {
	return s.MadeBy.Proven && s.madeByDaemonSession()
}

// madeByDaemonSession matches a stored daemon session name without checking proof.
func (s Step) madeByDaemonSession() bool {
	return s.MadeBy.Kind == "session" && contracts.IsLegionDaemonSession(s.MadeBy.ID)
}

// IsLegionPR is LegionPRAmong over one read of the issue's step records: the merge bot's design
// gate and the verification decision take a pull request as Legion by the same test.
func IsLegionPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int, headBranch string) (bool, error) {
	if IsLegionBranch(issueKey, headBranch) {
		return true, nil
	}
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return LegionPRAmong(ctx, q, runs, issueKey, repo, number, headBranch)
}

// LegionPROf reports whether the head branch is the issue's Legion branch or a proven daemon run
// in runs, one read of the issue's step records (IssueSteps), names the pull request.
func LegionPROf(runs []StepRead, issueKey, repo string, number int, headBranch string) bool {
	return IsLegionBranch(issueKey, headBranch) || hasProvenDaemonRun(runs, repo, number)
}

// TaskRunNames reports whether a task run of the issue names the pull request: a launch of the
// issue placed on it, or a report of the issue, in any state, whose result names it. It reads every
// plan generation and every launch, ended or not.
func TaskRunNames(ctx context.Context, q store.Queryer, issueKey, repo string, number int) (bool, error) {
	var named bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from workflow_run_launches
			where issue_key = $1 and lower(placement->>'repository') = lower($2) and placement->'pull_request' = to_jsonb($3::int)
		) or exists (
			select 1 from workflow_run_reports
			where issue_key = $1 and lower(result_pull_request->>'repository') = lower($2) and result_pull_request->'number' = to_jsonb($3::int)
		)`, issueKey, repo, number).Scan(&named)
	return named, err
}

// LegionPRAmong reports whether the pull request is a Legion pull request, given runs, one read of
// the issue's step records (IssueSteps): its head branch is the issue's Legion branch or a proven
// daemon run names it (LegionPROf), or else a task run of the issue names it (TaskRunNames). It
// reads the task runs only where runs and the head branch do not make it one. q may be a pool or a
// read transaction.
func LegionPRAmong(ctx context.Context, q store.Queryer, runs []StepRead, issueKey, repo string, number int, headBranch string) (bool, error) {
	if LegionPROf(runs, issueKey, repo, number, headBranch) {
		return true, nil
	}
	return TaskRunNames(ctx, q, issueKey, repo, number)
}

// IsLegionBranch reports whether headBranch is the issue's default or task branch.
func IsLegionBranch(issueKey, headBranch string) bool {
	branch, ok := strings.CutPrefix(headBranch, "legion/")
	if !ok || issueKey == "" {
		return false
	}
	suffix, ok := strings.CutPrefix(branch, issueKey)
	return ok && (suffix == "" || len(suffix) > 1 && suffix[0] == '.')
}

func hasProvenDaemonRun(runs []StepRead, repo string, number int) bool {
	for i := range runs {
		run := &runs[i]
		if namesPullRequest(run.PullRequest, repo, number) && run.MadeByDaemon() {
			return true
		}
	}
	return false
}

func namesPullRequest(pr *StepPullRequest, repo string, number int) bool {
	return pr != nil && pr.Number == number && strings.EqualFold(pr.Repo, repo)
}

// AcceptanceForPR returns the newest acceptance of the kind the pull request requires.
// The caller uses AcceptedCommit to judge whether that run actually accepted a commit.
func AcceptanceForPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int, headBranch string) (Step, bool, error) {
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return Step{}, false, err
	}
	legion := LegionPROf(runs, issueKey, repo, number, headBranch)
	var plan *Plan
	if legion {
		plan, err = NewestPlan(ctx, q, issueKey)
		if err != nil {
			return Step{}, false, err
		}
	}
	step, found := AcceptanceOf(runs, legion, plan, repo, number)
	return step, found, nil
}

// AcceptanceOf returns, among runs (one read of the issue's step records), the newest acceptance
// of the kind the pull request requires: on a Legion pull request (legion) the daemon's newest run
// of plan's generation, and none where plan is nil; on any other the assignee's newest.
func AcceptanceOf(runs []StepRead, legion bool, plan *Plan, repo string, number int) (Step, bool) {
	if legion && plan == nil {
		return Step{}, false
	}
	var newest *Step
	for i := range runs {
		run := &runs[i]
		if run.Kind != StepKindStep || run.Role != RoleAcceptance || !namesPullRequest(run.PullRequest, repo, number) {
			continue
		}
		if legion {
			// IssueSteps already orders daemon runs by generation, start and ID.
			if run.Generation == plan.Generation && run.madeByDaemonSession() {
				newest = &run.Step
			}
		} else if run.MadeBy.Kind == "user" && (newest == nil || laterAssigneeAcceptance(&run.Step, newest)) {
			newest = &run.Step
		}
	}
	// An unproven newest daemon run must not uncover an older acceptance.
	if newest == nil || legion && !newest.MadeBy.Proven {
		return Step{}, false
	}
	return *newest, true
}

// The assignee supplies EndedAt; only Dispatch's write time orders these records.
func laterAssigneeAcceptance(run, newest *Step) bool {
	if order := run.MadeAt.Compare(newest.MadeAt); order != 0 {
		return order > 0
	}
	return run.ID > newest.ID
}

// AcceptedCommit reports the commit accepted by a passing run with a valid end commit.
func AcceptedCommit(s Step) (string, bool) {
	if s.Result != ResultPassed || !commitid.Valid(s.EndCommit) {
		return "", false
	}
	return s.EndCommit, true
}
