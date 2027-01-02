package workflowstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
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
	runs, err := IssueSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return hasProvenDaemonRun(runs, repo, number), nil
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

// defaultTask is the id of the task of the daemon's default plan, which works on legion/<issue>.
const defaultTask = "default"

var (
	// branchTaskSlug and notBranchTaskSlugs are the daemon's rule for a task id that its branch
	// names as it is (the daemon's claim.IsTaskSlug); hashedBranchTaskSlug is the shape of the
	// name it gives any other id (plan.TaskSlug).
	branchTaskSlug       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	hashedBranchTaskSlug = regexp.MustCompile(`^t-[0-9a-f]{12}$`)
	notBranchTaskSlugs   = []string{"lock", "removing", "join"}
	// laterBranchGive is the number the daemon gives a task's branch from its second give on
	// (claim.TaskBranchOfGive).
	laterBranchGive = regexp.MustCompile(`^(?:[2-9]|[1-9][0-9]+)$`)
)

// taskBranchSlug is the name the daemon gives task in its branch legion/<issue>.<slug>: the id
// itself where it is a task slug that is not of the hashed shape, else "t-" and the first 6 bytes
// of the SHA-256 of the id in hex (the daemon's plan.TaskSlug).
func taskBranchSlug(task string) string {
	if branchTaskSlug.MatchString(task) && !slices.Contains(notBranchTaskSlugs, task) && !hashedBranchTaskSlug.MatchString(task) {
		return task
	}
	sum := sha256.Sum256([]byte(task))
	return "t-" + hex.EncodeToString(sum[:6])
}

// OwnTask answers the task of plan, the newest plan of issue, whose Legion branch headBranch is,
// and false where no task of plan names headBranch as its own. Each task owns
// legion/<issue>.<slug>, with slug as taskBranchSlug gives it, and legion/<issue>.<slug>.<n> for
// each later give n from 2. The one task of a plan of one task, and the task `default`, also own
// legion/<issue>. Only the branch decides: a step record that names the pull request does not make
// it a task's own.
func OwnTask(plan *Plan, issue, headBranch string) (PlanTask, bool) {
	if plan == nil || issue == "" {
		return PlanTask{}, false
	}
	if headBranch == "legion/"+issue {
		for _, task := range plan.Tasks {
			if len(plan.Tasks) == 1 || task.ID == defaultTask {
				return task, true
			}
		}
		return PlanTask{}, false
	}
	rest, ok := strings.CutPrefix(headBranch, "legion/"+issue+".")
	if !ok {
		return PlanTask{}, false
	}
	slug, give, given := strings.Cut(rest, ".")
	if given && !laterBranchGive.MatchString(give) {
		return PlanTask{}, false
	}
	for _, task := range plan.Tasks {
		if taskBranchSlug(task.ID) == slug {
			return task, true
		}
	}
	return PlanTask{}, false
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
