package workflowstore

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s Step) MadeByDaemon() bool {
	return s.MadeBy.Proven && s.madeByDaemonSession()
}

func (s Step) madeByDaemonSession() bool {
	return s.MadeBy.Kind == "session" && contracts.IsLegionDaemonSession(s.MadeBy.ID)
}

func IsLegionPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int, headBranch string) (bool, error) {
	if IsLegionBranch(issueKey, headBranch) {
		return true, nil
	}
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return hasProvenDaemonRun(runs, repo, number), nil
}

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
			if run.Generation == plan.Generation && run.madeByDaemonSession() {
				newest = &run.Step
			}
		} else if run.MadeBy.Kind == "user" && (newest == nil || laterAssigneeAcceptance(&run.Step, newest)) {
			newest = &run.Step
		}
	}
	if newest == nil || legion && !newest.MadeBy.Proven {
		return Step{}, false, nil
	}
	return *newest, true, nil
}

func laterAssigneeAcceptance(run, newest *Step) bool {
	if order := run.MadeAt.Compare(newest.MadeAt); order != 0 {
		return order > 0
	}
	return run.ID > newest.ID
}

func AcceptedCommit(s Step) (string, bool) {
	if s.Result != ResultPassed || !commitid.Valid(s.EndCommit) {
		return "", false
	}
	return s.EndCommit, true
}
