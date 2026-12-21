package workflowstore

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MadeByDaemon uses the stored writer, not the session that ran the step. A daemon
// authorized to run another project's issue writes its own session as the maker.
func (s Step) MadeByDaemon() bool {
	project, prefixed := strings.CutPrefix(s.MadeBy.ID, ciphertoken.LegionDaemonSessionPrefix)
	return s.MadeBy.Kind == "session" && prefixed && project != ""
}

// IsLegionPR reports whether a daemon run of the issue has ever named the pull request.
func IsLegionPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int) (bool, error) {
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return isLegionPR(runs, repo, number), nil
}

func isLegionPR(runs []StepRead, repo string, number int) bool {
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
func AcceptanceForPR(ctx context.Context, q store.Queryer, issueKey, repo string, number int) (Step, bool, error) {
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return Step{}, false, err
	}
	legion := isLegionPR(runs, repo, number)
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
		if run.Role != RoleAcceptance || !namesPullRequest(run.PullRequest, repo, number) || run.MadeByDaemon() != legion {
			continue
		}
		if legion {
			// IssueSteps already orders daemon runs by generation, start and ID.
			if run.Generation == plan.Generation {
				newest = &run.Step
			}
		} else if newest == nil || laterAssigneeAcceptance(&run.Step, newest) {
			newest = &run.Step
		}
	}
	if newest == nil {
		return Step{}, false, nil
	}
	return *newest, true, nil
}

// Assignee writes need not have a start time, and their IDs do not encode time.
func laterAssigneeAcceptance(run, newest *Step) bool {
	switch {
	case run.EndedAt == nil && newest.EndedAt != nil:
		return false
	case run.EndedAt != nil && newest.EndedAt == nil:
		return true
	case run.EndedAt != nil:
		if order := run.EndedAt.Compare(*newest.EndedAt); order != 0 {
			return order > 0
		}
	}
	return run.ID > newest.ID
}

// AcceptedCommit reports the commit accepted by a passing run with a valid end commit.
func AcceptedCommit(s Step) (string, bool) {
	if s.Result != ResultPassed || !commitForm.MatchString(s.EndCommit) {
		return "", false
	}
	return s.EndCommit, true
}
