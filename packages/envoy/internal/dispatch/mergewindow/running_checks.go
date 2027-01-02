package mergewindow

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// RunningHolder is whether pr would be ready at base by GitHub's facts, as GitHubAdmission judges
// them with producer and policy, but for required checks that are queued or run, and the names of
// those checks. A required check runs where the newest run the admission reads has not completed, or
// its commit status is pending or expected. With no run yet from an App the rules pin it to, or no
// context of an unpinned check, it runs where another check run in the same rollup, from that App or
// from any App where unpinned, has not completed. A check that ended without passing, a check with
// no run and no such other run, any other fact that keeps pr from ready, a queued pull request and
// an unread queue place answer false. ok is also true where every check passed.
func RunningHolder(pr PullRequest, base string, producer AdmissionProducer, policy AdmissionPolicy) (running []string, ok bool) {
	if pr.Queued || QueuePlaceUnread(pr) {
		return nil, false
	}
	o := pr.gitHubReadinessAt(base)
	if o == nil || o.Rules == nil {
		return nil, false
	}
	settled := *o
	if o.HeadChecks != nil && o.MergeChecks != nil {
		head := &GitHubReadinessChecks{Commit: o.HeadChecks.Commit, Contexts: slices.Clone(o.HeadChecks.Contexts)}
		merge := &GitHubReadinessChecks{Commit: o.MergeChecks.Commit, Contexts: slices.Clone(o.MergeChecks.Contexts)}
		for _, name := range o.Rules.Required {
			pins := o.Rules.Checks.CheckApps[name]
			if name == checknames.DispatchVerificationCheck && producer.DispatchApp > 0 && !slices.Contains(pins, producer.DispatchApp) {
				pins = append(slices.Clone(pins), producer.DispatchApp)
			}
			own := producer.ownApp(name)
			sets := []*GitHubReadinessChecks{head}
			if slices.ContainsFunc(merge.Contexts, func(c GitHubCheckEvidence) bool { return c.Name == name }) {
				sets = []*GitHubReadinessChecks{merge}
				if policy == RequireHeadCIOK && name == contracts.CIOKJob {
					sets = append(sets, head)
				}
			}
			for _, set := range sets {
				if settleRunningCheck(set, name, pins, own) && !slices.Contains(running, name) {
					running = append(running, name)
				}
			}
		}
		settled.HeadChecks, settled.MergeChecks = head, merge
	}
	pr.GitHubReadiness = &settled
	if !GitHubAdmission(pr, base, producer, policy).Ready {
		return nil, false
	}
	return running, true
}

func settleRunningCheck(set *GitHubReadinessChecks, name string, pins []int64, own int64) bool {
	runs := false
	if len(pins) == 0 {
		found := false
		for k, c := range set.Contexts {
			if c.Name != name || own > 0 && c.Run > 0 && c.App == own ||
				slices.ContainsFunc(set.Contexts, func(other GitHubCheckEvidence) bool { return supersedesGitHubCheck(other, c) }) {
				found = found || c.Name == name
				continue
			}
			found = true
			if gitHubCheckRuns(c) {
				set.Contexts[k], runs = passedGitHubCheck(c), true
			}
		}
		if !found && own == 0 && anyGitHubCheckRuns(set.Contexts, 0) {
			set.Contexts, runs = append(set.Contexts, GitHubCheckEvidence{Name: name, State: "SUCCESS"}), true
		}
		return runs
	}
	for _, app := range pins {
		if own > 0 && app == own {
			continue
		}
		latest := -1
		for k, c := range set.Contexts {
			if c.Name == name && c.App == app && app > 0 && c.Run > 0 && (latest < 0 || c.Run > set.Contexts[latest].Run) {
				latest = k
			}
		}
		switch {
		case latest >= 0:
			if gitHubCheckRuns(set.Contexts[latest]) {
				set.Contexts[latest], runs = passedGitHubCheck(set.Contexts[latest]), true
			}
		case app > 0 && anyGitHubCheckRuns(set.Contexts, app):
			set.Contexts = append(set.Contexts, GitHubCheckEvidence{Name: name, App: app, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"})
			runs = true
		}
	}
	return runs
}

func gitHubCheckRuns(check GitHubCheckEvidence) bool {
	if check.Run == 0 {
		return check.State == "PENDING" || check.State == "EXPECTED"
	}
	return check.State != "COMPLETED"
}

func passedGitHubCheck(check GitHubCheckEvidence) GitHubCheckEvidence {
	if check.Run == 0 {
		check.State = "SUCCESS"
		return check
	}
	check.State, check.Conclusion = "COMPLETED", "SUCCESS"
	return check
}

func anyGitHubCheckRuns(checks []GitHubCheckEvidence, app int64) bool {
	return slices.ContainsFunc(checks, func(c GitHubCheckEvidence) bool {
		return c.Run > 0 && c.State != "COMPLETED" && (app == 0 || c.App == app)
	})
}

const ownCIApp int64 = 15368

// OwnCIAfterCutover applies to Legion once its rules no longer require ci.
func OwnCIAfterCutover(repo string, required []string) bool {
	return strings.EqualFold(repo, "cybermonklabs/legion") && !slices.Contains(required, contracts.CIJob)
}

// WaitingOwnCI is whether the pull request's own ci still runs: the Dispatch CI record of its head
// shows ci from GitHub Actions queued or running, or, with no run of ci yet, another run of that App
// running. Own ci is the merge bot's gate, not one of GitHub's rules, so GitHub's facts hold no run
// of it. The record can be a moment older than GitHub's facts, and its caller first reads the merge
// bot's own-ci fact, which says that ci waits.
func WaitingOwnCI(pr PullRequest) bool {
	if _, unread := pr.NotPassedChecks[contracts.CIJob]; unread {
		return false
	}
	for _, run := range pr.CheckRuns {
		if run.Name == contracts.CIJob && run.App == ownCIApp {
			return !run.Failed && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassNotCompleted
		}
	}
	return slices.ContainsFunc(pr.CheckRuns, func(run CheckRun) bool { return run.Running && run.App == ownCIApp })
}
