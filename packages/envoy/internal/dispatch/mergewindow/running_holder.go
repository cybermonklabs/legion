package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/internal/contracts"
)

type RunningHolderLimits map[string]time.Duration

func ParseRunningHolderLimits(raw string, repos []string) (RunningHolderLimits, error) {
	return parseRunningHolderLimits(raw, repos, true)
}

func CheckRunningHolderLimits(raw string) error {
	_, err := parseRunningHolderLimits(raw, nil, false)
	return err
}

func parseRunningHolderLimits(raw string, repos []string, listed bool) (RunningHolderLimits, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	limits := RunningHolderLimits{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("entry %q: want owner/name=<limit>", entry)
		}
		repo := strings.ToLower(strings.TrimSpace(name))
		limit, err := time.ParseDuration(strings.TrimSpace(value))
		switch {
		case err != nil || limit < time.Minute:
			return nil, fmt.Errorf("entry %q: the limit must be a Go duration of at least 1m, such as 90m", entry)
		case !listed && dispatchsettings.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := limits[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		limits[repo] = limit
	}
	return limits, nil
}

func (limits RunningHolderLimits) Apply(s Snapshot, now time.Time) Snapshot {
	s.RunningHolderLimit = limits[s.Repo]
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		p.RunningHolderEnded = s.RunningHolderLimit > 0 && !p.RequiredCheckStart.IsZero() && now.After(p.RequiredCheckStart.Add(s.RunningHolderLimit))
	}
	return s
}

type RunningCheck struct {
	Name, Evidence string
}

// RunningHolder is whether pr would be ready at base by GitHub's facts, as GitHubAdmission judges
// them with producer and policy, but for required checks that are queued or run, and those checks.
// A required check runs where the newest run the admission reads has not completed, or its commit
// status is pending or expected; a status named for a check that Dispatch's or Legion's own
// processes post counts for nothing, as in the admission (gitHubEvidence). With no run yet from an
// App the rules pin it to, or no context of an unpinned check, it runs where another required
// check's run in the same rollup, from that App or from any App where unpinned, has not completed:
// its Evidence, and the admission then reads a passing run of it. A check that ended without
// passing, a check with no run and no such evidence, any other fact that keeps pr from ready, a
// queued pull request and an unread queue place hold nothing. ok is also true where every check
// passed.
func RunningHolder(pr PullRequest, base string, producer AdmissionProducer, policy AdmissionPolicy) ([]RunningCheck, bool) {
	if pr.Queued || QueuePlaceUnread(pr) {
		return nil, false
	}
	o := pr.gitHubReadinessAt(base)
	if o == nil || o.Rules == nil {
		return nil, false
	}
	settled := *o
	var running []RunningCheck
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
			if holdsGitHubEvidence(merge.Contexts, name) {
				sets = []*GitHubReadinessChecks{merge}
				if policy == RequireHeadCIOK && name == contracts.CIOKJob {
					sets = append(sets, head)
				}
			}
			for _, set := range sets {
				if check, runs := settleRunningCheck(set, name, pins, own); runs && !slices.ContainsFunc(running, func(c RunningCheck) bool { return c.Name == name }) {
					running = append(running, check)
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

func settleRunningCheck(set *GitHubReadinessChecks, name string, pins []int64, own int64) (RunningCheck, bool) {
	check, runs := RunningCheck{Name: name}, false
	if len(pins) == 0 {
		found := false
		for k, c := range set.Contexts {
			if c.Name != name || !gitHubEvidence(c) {
				continue
			}
			found = true
			if own > 0 && c.Run > 0 && c.App == own ||
				slices.ContainsFunc(set.Contexts, func(other GitHubCheckEvidence) bool { return supersedesGitHubCheck(other, c) }) {
				continue
			}
			if gitHubCheckRuns(c) {
				set.Contexts[k], runs = passedGitHubCheck(c), true
			}
		}
		if !found && own == 0 {
			if check.Evidence = runningGitHubEvidence(set.Contexts, 0); check.Evidence != "" {
				set.Contexts, runs = append(set.Contexts, GitHubCheckEvidence{Name: name, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"}), true
			}
		}
		return check, runs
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
		case app > 0:
			if shown := runningGitHubEvidence(set.Contexts, app); shown != "" {
				set.Contexts = append(set.Contexts, GitHubCheckEvidence{Name: name, App: app, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"})
				check.Evidence, runs = cmp.Or(check.Evidence, shown), true
			}
		}
	}
	return check, runs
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

func runningGitHubEvidence(checks []GitHubCheckEvidence, app int64) string {
	for _, c := range checks {
		if c.Run > 0 && c.State != "COMPLETED" && (app == 0 || c.App == app) {
			return c.Name
		}
	}
	return ""
}

const ownCIApp int64 = 15368

// OwnCIAfterCutover applies to Legion once its rules no longer require ci.
func OwnCIAfterCutover(repo string, required []string) bool {
	return strings.EqualFold(repo, "cybermonklabs/legion") && !slices.Contains(required, contracts.CIJob)
}

// WaitingOwnCI is the pull request's own ci while the Dispatch CI record of its head shows ci from
// GitHub Actions queued or running, or, with no run of ci yet, another run of that App running (its
// Evidence). Own ci is the merge bot's gate, not one of GitHub's rules, so GitHub's facts hold no
// run of it. The record can be a moment older than GitHub's facts, and its caller first reads the
// merge bot's own-ci fact, which says that ci waits.
func WaitingOwnCI(pr PullRequest) RunningCheck {
	if _, unread := pr.NotPassedChecks[contracts.CIJob]; unread {
		return RunningCheck{}
	}
	for _, run := range pr.CheckRuns {
		if run.Name != contracts.CIJob || run.App != ownCIApp {
			continue
		}
		if run.Failed || cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassNotCompleted {
			return RunningCheck{}
		}
		return RunningCheck{Name: contracts.CIJob}
	}
	for _, run := range pr.CheckRuns {
		if run.Running && run.App == ownCIApp {
			return RunningCheck{Name: contracts.CIJob, Evidence: run.Name}
		}
	}
	return RunningCheck{}
}

func otherAppsMergeBot(pins []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == MergeBotApp })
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

func RequiredCheckStartedAt(repo string, reads CheckReads, required []string, apps map[string][]int64) (time.Time, bool) {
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
	if OwnCIAfterCutover(repo, required) {
		at, read := reads.Runs[contracts.CIJob][ownCIApp]
		take(at, read)
		at, read = reads.Running[ownCIApp]
		take(at, read)
	}
	return start, found
}
