package mergewindow

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

// RequiredHeadChecks is what the merge bot and its window require at a pull request's head: the
// ruleset's checks, ci-ok first so it is the first refusal, as the bot has always named it, and
// without the window's check, by either name, and the bot's, which would make readiness circular.
func RequiredHeadChecks(rules []string) []string {
	checks := make([]string, 0, len(rules))
	if slices.Contains(rules, "ci-ok") {
		checks = append(checks, "ci-ok")
	}
	for _, name := range rules {
		if IsMergeOutputCheck(name) || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

// IsMergeOutputCheck identifies checks written as outcomes of the merge window or merge bot.
// Treating these outputs as inputs to the readiness decision would make that decision circular.
func IsMergeOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck || name == checknames.MergeBotCheck
}

// FirstUnsuccessfulCheck is the first of required, in its order, with no strict success at pr's
// head. Each App named in BranchRules.CheckApps must have a run of the check that concluded
// success and that the view does not group failed. An unpinned check succeeds
// by SuccessfulChecks, which holds strict successes only, so a running, skipped, neutral or
// cancelled check, and one with no recorded conclusion, is unsuccessful. The window in stage and
// land mode and the bot's readiness judge head checks by this one rule.
func FirstUnsuccessfulCheck(pr PullRequest, required []string, apps map[string][]int64) (string, bool) {
	for _, name := range required {
		pins := apps[name]
		if len(pins) == 0 && !slices.Contains(pr.SuccessfulChecks, name) {
			return name, true
		}
		for _, app := range pins {
			run, found := checkRunOfApp(pr.CheckRuns, name, app)
			if !found || run.Failed || cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassPass {
				return name, true
			}
		}
	}
	return "", false
}

// checkRunOfApp finds one rule's exact check producer. A status or a run from another App
// supplies no result for that rule.
func checkRunOfApp(runs []CheckRun, name string, app int64) (CheckRun, bool) {
	for _, run := range runs {
		if run.Name == name && run.App == app {
			return run, true
		}
	}
	return CheckRun{}, false
}

// RunningCheck is one required check whose CI still runs at a pull request's head (spec R12,
// "The facts"): its name, and, where it has no run of its own there yet, Evidence, the name of the
// check run that shows its CI runs.
type RunningCheck struct {
	Name, Evidence string
}

// checkStanding is how one required check stands at a pull request's head by R1's producer rules.
type checkStanding int

const (
	checkPassed checkStanding = iota
	checkRuns
	checkNoRun
	checkEnded
)

// RunningRequiredChecks is the required checks of required, in its order, whose CI still runs at
// pr's ChecksHead, and ok, whether every other one passed there (spec R12, "The facts"). Each is
// judged by R1's producer rules with apps, the Apps the rules take each check from alone
// (requiredCheckStanding), which omit the window's checks and the bot's (IsMergeOutputCheck) and,
// in check mode, approvalCheck's own App, which checkApproval judges, as requiredChecksRefusal
// omits them. ok is false where a required check failed, was cancelled or ended without success,
// or has no run and no check run that shows its CI runs.
func RunningRequiredChecks(pr PullRequest, required []string, apps map[string][]int64, approvalCheck ApprovalCheck) ([]RunningCheck, bool) {
	var running []RunningCheck
	for _, name := range required {
		pins := apps[name]
		switch {
		case IsMergeOutputCheck(name):
			continue
		case approvalCheck.Name != "" && name == approvalCheck.Name:
			if len(pins) == 0 {
				continue
			}
			if pins = slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == approvalCheck.AppID }); len(pins) == 0 {
				continue
			}
		}
		switch standing, evidence := requiredCheckStanding(pr, name, pins); standing {
		case checkEnded, checkNoRun:
			return nil, false
		case checkRuns:
			running = append(running, RunningCheck{Name: name, Evidence: evidence})
		}
	}
	return running, true
}

// requiredCheckStanding is how required check name stands at pr's ChecksHead by R1's producer
// rules, with pins the Apps the rules take it from alone. A pinned check counts each pinned App's
// newest run there (checkRunOfApp), and no commit status or run of another App. Any other check
// counts the newest run of its name by each App (CheckRuns), each commit status of its name
// (Statuses), and its name in FailedChecks. The check passed where each counted run concluded
// success and each counted status is success; it runs where a counted run has no conclusion yet or
// a counted status is pending; and it ended where a counted run or status ended without success,
// also beside a pending one. Where nothing counts for it, or for one of its pinned Apps, it has no
// run yet unless a check run at the head, queued or in progress, from that App, or from any App
// where the rules pin none, shows its CI runs (evidenceRun), which evidence names.
func requiredCheckStanding(pr PullRequest, name string, pins []int64) (standing checkStanding, evidence string) {
	if len(pins) == 0 {
		return unpinnedStanding(pr, name)
	}
	noRun := false
	for _, app := range pins {
		run, found := checkRunOfApp(pr.CheckRuns, name, app)
		switch {
		case !found:
			shown := evidenceRun(pr.CheckRuns, func(r CheckRun) bool { return r.App == app })
			if shown == "" {
				noRun = true
				continue
			}
			standing, evidence = checkRuns, cmp.Or(evidence, shown)
		case run.Failed:
			return checkEnded, ""
		default:
			switch cievidence.Conclusion(run.Conclusion).Class() {
			case cievidence.ClassPass:
			case cievidence.ClassNotCompleted:
				standing = checkRuns
			default:
				return checkEnded, ""
			}
		}
	}
	if noRun {
		return checkNoRun, ""
	}
	return standing, evidence
}

// unpinnedStanding is requiredCheckStanding of a check the rules pin to no App.
func unpinnedStanding(pr PullRequest, name string) (checkStanding, string) {
	if slices.Contains(pr.FailedChecks, name) {
		return checkEnded, ""
	}
	counted, runs := false, false
	for _, run := range pr.CheckRuns {
		if run.Name != name {
			continue
		}
		counted = true
		switch class := cievidence.Conclusion(run.Conclusion).Class(); {
		case run.Failed || class != cievidence.ClassPass && class != cievidence.ClassNotCompleted:
			return checkEnded, ""
		case class == cievidence.ClassNotCompleted:
			runs = true
		}
	}
	for _, status := range pr.Statuses {
		if status.Context != name {
			continue
		}
		counted = true
		switch status.State {
		case "success":
		case "pending":
			runs = true
		default:
			return checkEnded, ""
		}
	}
	switch {
	case !counted:
		if shown := evidenceRun(pr.CheckRuns, func(CheckRun) bool { return true }); shown != "" {
			return checkRuns, shown
		}
		return checkNoRun, ""
	case runs:
		return checkRuns, ""
	}
	return checkPassed, ""
}

// evidenceRun is the first check run of runs, in their order, that is queued or in progress
// (CheckRun.Running) and that from takes, "" where none is: the run that shows the CI of a head
// runs for a required check with no run of its own there yet. The view names no run's workflow, so
// a job of another workflow of the same App counts too, which the running-holder limit bounds.
func evidenceRun(runs []CheckRun, from func(CheckRun) bool) string {
	for _, run := range runs {
		if run.Running && from(run) {
			return run.Name
		}
	}
	return ""
}

// RequiredCheckStarted is whether runs and statuses, a head's check runs and commit statuses, hold
// the head's first required-check start (spec R12, "The limit"): a run or a status of a check of
// required that counts by R1's producer rules with apps (requiredCheckStanding), or a check run that
// counts as evidence for one (evidenceRun). The window's checks and the bot's are no required
// check here (IsMergeOutputCheck).
func RequiredCheckStarted(runs []CheckRun, statuses []CommitStatus, required []string, apps map[string][]int64) bool {
	for _, name := range required {
		if IsMergeOutputCheck(name) {
			continue
		}
		pins := apps[name]
		from := func(CheckRun) bool { return true }
		if len(pins) == 0 {
			if slices.ContainsFunc(runs, func(r CheckRun) bool { return r.Name == name }) ||
				slices.ContainsFunc(statuses, func(s CommitStatus) bool { return s.Context == name }) {
				return true
			}
		} else {
			from = func(r CheckRun) bool { return slices.Contains(pins, r.App) }
			if slices.ContainsFunc(runs, func(r CheckRun) bool { return r.Name == name && from(r) }) {
				return true
			}
		}
		if evidenceRun(runs, from) != "" {
			return true
		}
	}
	return false
}
