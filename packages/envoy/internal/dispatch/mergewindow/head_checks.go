package mergewindow

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

// HeadCheckPriority names the aggregate verdict and the pull request's own CI gate.
type HeadCheckPriority struct {
	VerdictJob string
	OwnCIJob   string
}

// RequiredHeadChecks puts the configured gates first when the rules require them.
// It excludes the window's outputs to avoid circular readiness. Merge-bot stays so that
// FirstUnsuccessfulCheck can require it from Apps the rules pin other than the bot's own.
func RequiredHeadChecks(rules []string, priority HeadCheckPriority) []string {
	checks := make([]string, 0, len(rules))
	for _, name := range []string{priority.VerdictJob, priority.OwnCIJob} {
		if name != "" && !isWindowOutputCheck(name) && !slices.Contains(checks, name) && slices.Contains(rules, name) {
			checks = append(checks, name)
		}
	}
	for _, name := range rules {
		if isWindowOutputCheck(name) || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

// IsMergeOutputRun is whether a run of name by app is an outcome of the merge window or the merge
// bot, under pins, the Apps the rules take name from alone: the window's check by either name, and
// merge-bot from any App but one other than the bot's own (MergeBotApp) that pins name, as
// otherAppsMergeBot keeps them. A run of merge-bot from such an App is an input of readiness.
func IsMergeOutputRun(name string, app int64, pins []int64) bool {
	if name == checknames.MergeBotCheck {
		return app == MergeBotApp || !slices.Contains(pins, app)
	}
	return IsMergeOutputCheck(name)
}

// IsMergeOutputCheck identifies checks written as outcomes of the merge window or merge bot.
// Treating these outputs as inputs to the readiness decision would make that decision circular.
func IsMergeOutputCheck(name string) bool {
	return isWindowOutputCheck(name) || name == checknames.MergeBotCheck
}

func isWindowOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck
}

// MergeBotApp is the GitHub App Dispatch posts merge-bot from, legion-implementer: the cutover's
// ruleset takes merge-bot from this App alone (its integration_id).
const MergeBotApp int64 = 5341240

func otherAppsMergeBot(pins []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == MergeBotApp })
}

// FirstUnsuccessfulCheck is the first of required, in its order, with no strict success at pr's
// head. Each App named in BranchRules.CheckApps must have a run of the check that concluded
// success and that the view does not group failed. An unpinned check succeeds
// by SuccessfulChecks, which holds strict successes only, so a running, skipped, neutral or
// cancelled check, and one with no recorded conclusion, is unsuccessful. Merge-bot counts only by
// the runs of the Apps other than the bot's own that the rules take it from (otherAppsMergeBot).
// The window in stage and land mode and the bot's readiness judge head checks by this one rule.
func FirstUnsuccessfulCheck(pr PullRequest, required []string, apps map[string][]int64) (string, bool) {
	for _, name := range required {
		pins := apps[name]
		if name == checknames.MergeBotCheck {
			if pins = otherAppsMergeBot(pins); len(pins) == 0 {
				continue
			}
		}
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

func checkRunOfApp(runs []CheckRun, name string, app int64) (CheckRun, bool) {
	for _, run := range runs {
		if run.Name == name && run.App == app {
			return run, true
		}
	}
	return CheckRun{}, false
}

type RunningCheck struct {
	Name, Evidence string
}

const ownCIApp int64 = 15368

// OwnCIAfterCutover applies to Legion once its rules no longer require its own CI job, job: the
// deployment's ENVOY_MERGE_BOT_OWN_CI_JOB. With no job configured there is no own CI to ask for.
func OwnCIAfterCutover(repo string, required []string, job string) bool {
	return job != "" && strings.EqualFold(repo, "cybermonklabs/legion") && !slices.Contains(required, job)
}

// WaitingOwnCI reads the same check-run view used for ordinary required checks, for the own CI
// job that OwnCIAfterCutover was asked about. The caller also checks the merge bot's own-ci fact.
func WaitingOwnCI(pr PullRequest, job string) RunningCheck {
	standing, evidence := requiredCheckStanding(pr, job, []int64{ownCIApp})
	if _, unread := pr.NotPassedChecks[job]; unread || standing != checkRuns {
		return RunningCheck{}
	}
	return RunningCheck{Name: job, Evidence: evidence}
}

type checkStanding int

const (
	checkPassed checkStanding = iota
	checkRuns
	checkNoRun
	checkEnded
)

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
		if _, unread := pr.NotPassedChecks[name]; unread {
			return nil, false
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

func evidenceRun(runs []CheckRun, from func(CheckRun) bool) string {
	for _, run := range runs {
		if run.Running && from(run) {
			return run.Name
		}
	}
	return ""
}

type CheckReads struct {
	Runs     map[string]map[int64]time.Time `json:"runs,omitempty"`
	Statuses map[string]time.Time           `json:"statuses,omitempty"`
	Running  map[int64]time.Time            `json:"running,omitempty"`
}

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

func earlier[K comparable](m map[K]time.Time, key K, at time.Time) map[K]time.Time {
	if m == nil {
		m = map[K]time.Time{}
	}
	if held, read := m[key]; !read || at.Before(held) {
		m[key] = at
	}
	return m
}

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

// RequiredCheckStartedAt is the earliest read of a check that the rules require. After Legion's own
// CI cutover (OwnCIAfterCutover) a read of its own CI job, ownCIJob, or of a running GitHub Actions
// run counts too.
func RequiredCheckStartedAt(repo string, reads CheckReads, required []string, apps map[string][]int64, ownCIJob string) (time.Time, bool) {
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
	if OwnCIAfterCutover(repo, required, ownCIJob) {
		at, read := reads.Runs[ownCIJob][ownCIApp]
		take(at, read)
		at, read = reads.Running[ownCIApp]
		take(at, read)
	}
	return start, found
}
