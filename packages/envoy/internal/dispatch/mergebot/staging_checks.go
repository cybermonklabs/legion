package mergebot

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// StagingCheck is one check run at a staging commit, the newest of its name from its App: its
// id, its name, the App that posted it, GitHub's status of it (queued, in_progress, completed, …),
// its conclusion ("" before it completes), when it started and when it completed (zero before, or
// where GitHub did not say), and the check suite that holds it (zero where GitHub did not say).
type StagingCheck struct {
	ID                     int64
	Name                   string
	App                    int64
	Status, Conclusion     string
	StartedAt, CompletedAt time.Time
	Suite                  int64
}

// githubActionsApp is GitHub Actions' App: a check run of it can be a job of the push's run.
var githubActionsApp, _ = strconv.ParseInt(contracts.GithubActionsAppID, 10, 64)

// StagingCheckLists is a deployment's own list of the checks that must pass at a staging commit,
// by repository (DISPATCH_MERGE_BOT_STAGING_CHECKS, spec R21). A repository's list replaces the
// default, the checks the rules of its default branch require: for example where a required check
// does not run on a test branch. The bot still finds each check of it by name and by the App that
// the rules take it from.
type StagingCheckLists map[string][]string

// ParseStagingCheckLists reads the setting, raw: a JSON object from owner/name to a list of check
// names. Each repository is trimmed and lowercased, one of repos and named once. Each list holds
// one name at least, each name once, and none of the checks Dispatch posts itself. A blank raw
// sets no list.
func ParseStagingCheckLists(raw string, repos []string) (StagingCheckLists, error) {
	return parseStagingCheckLists(raw, repos, true)
}

// CheckStagingCheckLists checks the setting as ParseStagingCheckLists does, without the
// repository list.
func CheckStagingCheckLists(raw string) error {
	_, err := parseStagingCheckLists(raw, nil, false)
	return err
}

func parseStagingCheckLists(raw string, repos []string, listed bool) (StagingCheckLists, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var read map[string][]string
	if err := json.Unmarshal([]byte(raw), &read); err != nil {
		return nil, fmt.Errorf("want a JSON object from owner/name to a list of check names: %w", err)
	}
	lists := StagingCheckLists{}
	for _, key := range slices.Sorted(maps.Keys(read)) {
		repo := strings.ToLower(strings.TrimSpace(key))
		switch {
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", key, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", key, repo)
		case lists[repo] != nil:
			return nil, fmt.Errorf("entry %q: %s is named twice", key, repo)
		case len(read[key]) == 0:
			return nil, fmt.Errorf("entry %q: the list names no check, and an empty list starts no group", key)
		}
		list := make([]string, 0, len(read[key]))
		for _, name := range read[key] {
			switch {
			case strings.TrimSpace(name) != name || name == "":
				return nil, fmt.Errorf("entry %q: check name %q is blank or has spaces at an end", key, name)
			case dispatchPosts(name):
				return nil, fmt.Errorf("entry %q: Dispatch posts the check %s itself, on pull request heads alone", key, name)
			case slices.Contains(list, name):
				return nil, fmt.Errorf("entry %q: check %s is named twice", key, name)
			}
			list = append(list, name)
		}
		lists[repo] = list
	}
	return lists, nil
}

// dispatchPosts reports whether Dispatch posts the check name itself: such a check is on no list.
func dispatchPosts(name string) bool {
	return name == checknames.MergeBotCheck || name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck ||
		name == checknames.DispatchVerificationCheck || name == checknames.LegionVerificationCheck
}

// stagingApps is the Apps that the rules take the check name from at a staging commit, none for any
// App, and whether the commit owes that check at all (spec R21): Dispatch posts its own checks on
// pull request heads alone, so none of them is asked for there.
func stagingApps(s mergewindow.Snapshot, name string) ([]int64, bool) {
	pins := s.Rules.CheckApps[name]
	var own int64
	switch {
	case name == checknames.DispatchVerificationCheck, name == checknames.LegionVerificationCheck:
		return nil, false
	case name == checknames.MergeBotCheck:
		own = mergewindow.MergeBotApp
	default:
		return pins, true
	}
	pins = slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == own })
	return pins, len(pins) > 0
}

// stagingCheckList is the default list of checks that must pass at a staging commit (spec R21): the
// checks that the rules require, the whole-CI gate first, less the window's checks and those
// Dispatch posts itself.
func stagingCheckList(s mergewindow.Snapshot) []string {
	list := make([]string, 0, len(s.RequiredChecks))
	for _, gate := range []string{CIOKCheck, CICheck} {
		if slices.Contains(s.RequiredChecks, gate) {
			list = append(list, gate)
		}
	}
	for _, name := range s.RequiredChecks {
		if name != checknames.MergeWindowCheck && name != checknames.MergeOrderCheck && !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	return slices.DeleteFunc(list, func(name string) bool {
		_, owed := stagingApps(s, name)
		return !owed
	})
}

// stagingChecks is the list of checks that must pass at a staging commit of repo under the
// judgment s (spec R21): the deployment's own list where it sets one (StagingChecks), else the
// default (stagingCheckList). It answers false where the rules of the default branch were not read,
// so that no one knows which App a check needs: such a list cannot be read.
func (b *Bot) stagingChecks(repo string, s mergewindow.Snapshot) ([]string, bool) {
	if !s.Rules.Read {
		return nil, false
	}
	if list, set := b.StagingChecks[repo]; set {
		return slices.Clone(list), true
	}
	return stagingCheckList(s), true
}

// CheckWait is how long the bot waits by default for the listed checks at a staging commit to end
// (spec R21): GitHub's event for the end of a check can be lost. After a wait, the bot reads the
// checks again; if one still runs or never started, it waits once more for the same time, and then
// the run has no result. A staging waits from its push run's completion, and a landing from its
// staging's pass.
const CheckWait = 10 * time.Minute

// ParseCheckWait reads DISPATCH_MERGE_BOT_CHECK_WAIT: a Go duration such as 10m, blank for
// CheckWait. Both waits end before a completed staging run stalls (StagingStallAfter), so a wait is
// shorter than half of that bound.
func ParseCheckWait(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return CheckWait, nil
	}
	wait, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("want a duration such as 10m: %w", err)
	}
	if wait <= 0 || wait >= StagingStallAfter/2 {
		return 0, fmt.Errorf("the wait %s must be above zero and shorter than %s, so that both waits end before a completed staging run stalls", wait, StagingStallAfter/2)
	}
	return wait, nil
}

// checkWaits is how long the bot waits in all for a listed check to end: the deployment's wait
// (CheckWait), twice.
func (b *Bot) checkWaits() time.Duration {
	if b.CheckWait > 0 {
		return 2 * b.CheckWait
	}
	return 2 * CheckWait
}

// checksJudgement is what the checks of a staging's list at its commit say (spec R21). Failed holds
// each listed check run that failed there and FailedNames the name of each listed check that failed,
// a status's included. Waiting names the first listed check that is missing there or still runs, and
// Running whether a listed check has started there and not ended: a check run, or a pending status.
// NoResult names each listed
// check that ended as no result (cancelled, stale or startup_failure). Succeeded is whether one
// listed check at least ended with success. Foreign is whether a listed check failed as a status or
// as a check run of an App other than GitHub Actions: no job of an Actions run explains it.
type checksJudgement struct {
	Failed      []StagingCheck
	FailedNames []string
	Waiting     string
	Running     bool
	NoResult    []string
	Succeeded   bool
	Foreign     bool
}

// noSuccessWork is the lost work that a list whose checks all passed with no success names: such a
// commit tested nothing, so it is no result.
const noSuccessWork = "no listed check ended with success"

// State is the judgement as a run's state: red where a listed check failed, else incomplete where
// one is missing or runs, where one ended with no result, or where none ended with success; else
// green. Wait is whether the bot waits for a check: a failure does not wait for a check that runs.
func (j checksJudgement) State() (state RunState, wait bool) {
	switch {
	case len(j.FailedNames) > 0:
		return RunRed, false
	case j.Waiting != "":
		return RunIncomplete, true
	case len(j.NoResult) > 0 || !j.Succeeded:
		return RunIncomplete, false
	}
	return RunGreen, false
}

// LostWork names the checks of a judgement with no result, for the count of runs with no result.
func (j checksJudgement) LostWork() []string {
	if len(j.NoResult) > 0 {
		return slices.Clone(j.NoResult)
	}
	return []string{noSuccessWork}
}

// judgeStagingChecks judges the checks of list at a staging commit from runs, the newest run of each
// name from each App there, and statuses, the newest status of each context there (spec R21). The
// bot finds each check by name and App: where the rules take the check from Apps (stagingApps), the
// newest run of each of those Apps, and no run of another App; else each run of its name, of which
// there is one at least or a status. Each status of the name counts beside its runs: GitHub
// requires each check and status of a required name to pass, so a failed status fails a name whose
// App's run passed. A status is not the App's check, so the success of a status gives the list its
// success only for a name that the rules take from no App. It reads no job name. success, neutral
// and skipped pass, and success counts as the list's success; cancelled, stale and startup_failure
// are no result; a run with no conclusion, or a pending status, still runs; any other conclusion
// fails.
func judgeStagingChecks(s mergewindow.Snapshot, list []string, runs []StagingCheck, statuses []mergewindow.CommitStatus) checksJudgement {
	var j checksJudgement
	wait := func(name string) {
		if j.Waiting == "" {
			j.Waiting = name
		}
	}
	for _, name := range list {
		var found []StagingCheck
		pins, _ := stagingApps(s, name)
		if len(pins) > 0 {
			for _, app := range pins {
				at := slices.IndexFunc(runs, func(run StagingCheck) bool { return run.Name == name && run.App == app })
				if at < 0 {
					wait(name)
					continue
				}
				found = append(found, runs[at])
			}
		} else {
			for _, run := range runs {
				if run.Name == name {
					found = append(found, run)
				}
			}
		}
		runCount := len(found)
		for _, status := range statuses {
			if status.Context == name {
				found = append(found, statusCheck(status))
			}
		}
		if len(found) == 0 {
			wait(name)
		}
		failed := false
		for i, check := range found {
			status := i >= runCount
			switch checkEnd(check) {
			case checkRuns:
				wait(name)
				j.Running = true
			case checkSucceeded:
				j.Succeeded = j.Succeeded || !status || len(pins) == 0
			case checkNoResult:
				if !slices.Contains(j.NoResult, name) {
					j.NoResult = append(j.NoResult, name)
				}
			case checkFailed:
				failed = true
				j.Foreign = j.Foreign || status || check.App != githubActionsApp
				if check.ID > 0 {
					j.Failed = append(j.Failed, check)
				}
			}
		}
		if failed {
			j.FailedNames = append(j.FailedNames, name)
		}
	}
	return j
}

type checkEndClass int

const (
	checkRuns checkEndClass = iota
	checkPassed
	checkSucceeded
	checkNoResult
	checkFailed
)

func checkEnd(check StagingCheck) checkEndClass {
	if check.Status != "completed" || check.Conclusion == "" {
		return checkRuns
	}
	switch c := cievidence.Conclusion(check.Conclusion); c {
	case cievidence.ConclusionSuccess:
		return checkSucceeded
	case cievidence.ConclusionNeutral, cievidence.ConclusionSkipped:
		return checkPassed
	case cievidence.ConclusionCancelled, cievidence.ConclusionStale, cievidence.ConclusionStartupFailure:
		return checkNoResult
	}
	return checkFailed
}

// statusCheck reads a commit status as a check: success succeeds, pending runs, and failure and
// error fail.
func statusCheck(status mergewindow.CommitStatus) StagingCheck {
	check := StagingCheck{Name: status.Context, Status: "completed"}
	switch status.State {
	case "success":
		check.Conclusion = string(cievidence.ConclusionSuccess)
	case "pending", "":
		check.Status = "pending"
	default:
		check.Conclusion = string(cievidence.ConclusionFailure)
	}
	return check
}

// readStagingChecks reads the checks of the staging's list at its commit, those of push
// (readPushChecks), and judges them, under the judgment the bot holds for the repository. It
// answers false where the bot holds no judgment or where the list cannot be read or is empty: the
// caller waits.
func (b *Bot) readStagingChecks(ctx context.Context, reads stagingCheckReads, s Staging, push StagingPush) (checksJudgement, bool, error) {
	seen, judged := b.latest[s.Repo]
	if !judged {
		return checksJudgement{}, false, nil
	}
	list, read := b.stagingChecks(s.Repo, seen.snapshot)
	if !read || len(list) == 0 {
		return checksJudgement{}, false, nil
	}
	runs, statuses, err := readPushChecks(ctx, reads, s, push, list)
	if err != nil {
		return checksJudgement{}, false, err
	}
	return judgeStagingChecks(seen.snapshot, list, runs, statuses), true, nil
}

// stagingCheckReads reads the checks at a staging commit (ChecksAt), and the branch of each GitHub
// Actions check suite there (ActionsSuiteBranches).
type stagingCheckReads interface {
	ChecksAt(ctx context.Context, repo, sha string, names []string) ([]StagingCheck, []mergewindow.CommitStatus, error)
	ActionsSuiteBranches(ctx context.Context, repo, sha string) (map[int64]string, error)
}

// readPushChecks reads the check runs and statuses of list at the staging commit, of push alone
// where an earlier push of the staging tested the same commit (pushChecks), and then keeps the
// newest check run of each name from each App (newestChecks): a newer run of an earlier push, such
// as a rerun of its Actions run, does not hide the push's own.
func readPushChecks(ctx context.Context, reads stagingCheckReads, s Staging, push StagingPush, list []string) ([]StagingCheck, []mergewindow.CommitStatus, error) {
	runs, statuses, err := reads.ChecksAt(ctx, s.Repo, s.SHA, list)
	if err != nil {
		return nil, nil, err
	}
	if len(s.Pushes) < 2 {
		return newestChecks(runs), statuses, nil
	}
	var branches map[int64]string
	if slices.ContainsFunc(runs, func(run StagingCheck) bool { return run.App == githubActionsApp }) {
		if branches, err = reads.ActionsSuiteBranches(ctx, s.Repo, s.SHA); err != nil {
			return nil, nil, err
		}
	}
	runs, statuses = pushChecks(push, runs, statuses, branches)
	return newestChecks(runs), statuses, nil
}

// newestChecks keeps, of runs, the newest check run of each name from each App: the largest id.
func newestChecks(runs []StagingCheck) []StagingCheck {
	return slices.DeleteFunc(slices.Clone(runs), func(run StagingCheck) bool {
		return slices.ContainsFunc(runs, func(other StagingCheck) bool {
			return other.Name == run.Name && other.App == run.App && other.ID > run.ID
		})
	})
}

// pushChecks keeps, of the check runs and statuses at a staging commit that an earlier push tested
// too, those of push (spec R21, what must pass on a test branch): the earlier push's stay at the
// commit, and their results are not the push's, whenever they end. A check run of GitHub Actions is
// the push's where its check suite is a run on the push's ref (branches, by suite); a check run of
// another App where it did not start or complete before the push was intended, and a status where
// GitHub did not set it before then. A time GitHub did not give excludes nothing.
func pushChecks(push StagingPush, runs []StagingCheck, statuses []mergewindow.CommitStatus, branches map[int64]string) ([]StagingCheck, []mergewindow.CommitStatus) {
	since := push.IntendedAt
	if since.IsZero() {
		since = push.SentAt
	}
	before := func(at time.Time) bool { return !at.IsZero() && at.Before(since) }
	runs = slices.DeleteFunc(slices.Clone(runs), func(run StagingCheck) bool {
		if run.App == githubActionsApp {
			branch, found := branches[run.Suite]
			return !found || branch != push.Ref
		}
		return before(run.StartedAt) || before(run.CompletedAt)
	})
	statuses = slices.DeleteFunc(slices.Clone(statuses), func(status mergewindow.CommitStatus) bool { return before(status.At) })
	return runs, statuses
}
