package mergewindow

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// RequiredHeadChecks puts the ruleset's whole-CI gate first. The window and bot's own checks
// are excluded to avoid circular readiness.
func RequiredHeadChecks(rules []string) []string {
	checks := make([]string, 0, len(rules))
	for _, verdict := range []string{contracts.CIOKJob, contracts.CIJob} {
		if slices.Contains(rules, verdict) {
			checks = append(checks, verdict)
		}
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

// MergeBotApp is the GitHub App Dispatch posts merge-bot from, legion-implementer: the cutover's
// ruleset takes merge-bot from this App alone (its integration_id).
const MergeBotApp int64 = 5341240

// otherAppsMergeBot is pins, the Apps the rules take merge-bot from alone, but the bot's own
// (MergeBotApp). Merge-bot from another App is a check the bot does not post, so R1's readiness
// needs its run like any required check's. The bot's own merge-bot, which it posts only right
// before it merges, and merge-bot the rules pin to no App, which the bot's own run satisfies, are
// its output and no input of its readiness (IsMergeOutputCheck).
func otherAppsMergeBot(pins []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == MergeBotApp })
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
// (requiredCheckStanding), which omit the window's checks, the bot's own merge-bot and merge-bot
// pinned to no App (IsMergeOutputCheck, otherAppsMergeBot), and, in check mode, approvalCheck's own
// App, which checkApproval judges, as requiredChecksRefusal omits them. Merge-bot the rules take
// from another App is judged by that App's run. ok is false where a required check failed, was
// cancelled or ended without success, or has no run and no check run that shows its CI runs.
func RunningRequiredChecks(pr PullRequest, required []string, apps map[string][]int64, approvalCheck ApprovalCheck) ([]RunningCheck, bool) {
	var running []RunningCheck
	for _, name := range required {
		pins := apps[name]
		switch {
		case name == checknames.MergeBotCheck:
			if pins = otherAppsMergeBot(pins); len(pins) == 0 {
				continue
			}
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
		// A commit status's state is success, pending, failure or error: the conclusion table
		// classes them as it classes the conclusions of the same words, and error, a word it does
		// not name, as a fail.
		switch cievidence.Conclusion(status.State).Class() {
		case cievidence.ClassPass:
		case cievidence.ClassNotCompleted:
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

// CheckReads is the moment of Dispatch's earliest read of each of a head's check facts that can
// start its running-holder limit (spec R12, "The limit"): each check run of a name by an App (Runs,
// by name and then App, 0 for none), each commit status of a context (Statuses), and each queued or
// in-progress check run by an App, the evidence that a required check's CI runs (Running). The
// head's checks keep it from their first read on, whatever rules were known then, so the first
// required-check start can be judged once the rules are known (RequiredCheckStartedAt), and a read
// before the repository's first rules were recorded still counts at its own moment.
type CheckReads struct {
	Runs     map[string]map[int64]time.Time `json:"runs,omitempty"`
	Statuses map[string]time.Time           `json:"statuses,omitempty"`
	Running  map[int64]time.Time            `json:"running,omitempty"`
}

// Add is reads with each fact of runs and statuses, a head's check runs and commit statuses, read
// at at: a fact reads lacks, or holds at a later moment, takes at. reads itself is not changed.
func (reads CheckReads) Add(runs []CheckRun, statuses []CommitStatus, at time.Time) CheckReads {
	read := CheckReads{}
	for _, run := range runs {
		read.Runs = earliest(read.Runs, run.Name, map[int64]time.Time{run.App: at})
		if run.Running {
			read.Running = earlier(read.Running, run.App, at)
		}
	}
	for _, status := range statuses {
		read.Statuses = earlier(read.Statuses, status.Context, at)
	}
	return reads.Merge(read)
}

// Merge is reads with other: each fact at the earlier of its two moments, where both hold it, and
// at its one moment where one does. Neither is changed: a read whose transaction commits after a
// later read's keeps its own moment.
func (reads CheckReads) Merge(other CheckReads) CheckReads {
	merged := CheckReads{Statuses: maps.Clone(reads.Statuses), Running: maps.Clone(reads.Running)}
	for name, byApp := range reads.Runs {
		merged.Runs = earliest(merged.Runs, name, byApp)
	}
	for name, byApp := range other.Runs {
		merged.Runs = earliest(merged.Runs, name, byApp)
	}
	for context, at := range other.Statuses {
		merged.Statuses = earlier(merged.Statuses, context, at)
	}
	for app, at := range other.Running {
		merged.Running = earlier(merged.Running, app, at)
	}
	return merged
}

// earlier is m with key at the earlier of at and the moment m holds for it.
func earlier[K comparable](m map[K]time.Time, key K, at time.Time) map[K]time.Time {
	if m == nil {
		m = map[K]time.Time{}
	}
	if held, read := m[key]; !read || at.Before(held) {
		m[key] = at
	}
	return m
}

// earliest is runs with each App's moment of byApp for name, each at the earlier of the two.
func earliest(runs map[string]map[int64]time.Time, name string, byApp map[int64]time.Time) map[string]map[int64]time.Time {
	if runs == nil {
		runs = map[string]map[int64]time.Time{}
	}
	held := maps.Clone(runs[name])
	for app, at := range byApp {
		held = earlier(held, app, at)
	}
	runs[name] = held
	return runs
}

// RequiredCheckStartedAt is a head's first required-check start by reads, its first reads of its
// check facts (spec R12, "The limit"): the earliest read of a run or a status of a check of required
// that counts by R1's producer rules with apps (requiredCheckStanding), or of a check run that counts
// as evidence for one (evidenceRun), and false where reads holds none. A check the rules pin to Apps
// counts by those Apps' runs and running runs alone; another counts by its runs of every App, its
// statuses and every running run. The window's checks, the bot's own merge-bot and merge-bot pinned
// to no App are no required check here (IsMergeOutputCheck, otherAppsMergeBot); merge-bot the rules
// take from another App is, by that App's runs.
func RequiredCheckStartedAt(reads CheckReads, required []string, apps map[string][]int64) (time.Time, bool) {
	var start time.Time
	found := false
	take := func(at time.Time, read bool) {
		if read && (!found || at.Before(start)) {
			start, found = at, true
		}
	}
	for _, name := range required {
		pins := apps[name]
		switch {
		case name == checknames.MergeBotCheck:
			if pins = otherAppsMergeBot(pins); len(pins) == 0 {
				continue
			}
		case IsMergeOutputCheck(name):
			continue
		}
		if len(pins) == 0 {
			for _, at := range reads.Runs[name] {
				take(at, true)
			}
			at, read := reads.Statuses[name]
			take(at, read)
			for _, at := range reads.Running {
				take(at, true)
			}
			continue
		}
		for _, app := range pins {
			at, read := reads.Runs[name][app]
			take(at, read)
			at, read = reads.Running[app]
			take(at, read)
		}
	}
	return start, found
}
