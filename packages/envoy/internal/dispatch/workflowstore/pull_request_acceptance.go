package workflowstore

import (
	"context"
	"slices"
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

// IsLegionPR reports whether the head is on the issue's Legion branch or a proven daemon run names it.
func IsLegionPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int, headBranch string) (bool, error) {
	if IsLegionBranch(issueKey, headBranch) {
		return true, nil
	}
	runs, err := IssuesRuns(ctx, q, []string{issueKey}, nil)
	if err != nil {
		return false, err
	}
	return hasProvenDaemonRun(runs[issueKey], repo, number), nil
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
	names := func(pr StepPullRequest) bool { return namesPullRequest(&pr, repo, number) }
	return slices.ContainsFunc(runs, func(run StepRead) bool {
		return run.recorded != nil && names(*run.recorded) && run.MadeByDaemon() ||
			run.TeamProject != "" && slices.ContainsFunc(run.PullRequests, names)
	})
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
	legion := IsLegionBranch(issueKey, headBranch) || hasProvenDaemonRun(runs, repo, number)
	var plan *Plan
	if legion {
		plan, err = NewestPlan(ctx, q, issueKey)
		if err != nil || plan == nil {
			return Step{}, false, err
		}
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
		return Step{}, false, nil
	}
	return *newest, true, nil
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
