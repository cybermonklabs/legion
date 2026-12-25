package mergewindow

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
		case !listed && conflicts.CheckRepo(repo) != nil:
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

// RunningHolderChecks is checks, the required checks that R12's running-holder rule reads, and the
// Apps the rules take them from, with ci of GitHub Actions' App added once the rules show the
// cutover's write (INFRA-7964's R16): they take merge-bot from the bot's App and require no ci.
// The pull request's own ci still decides then whether it is ready. A head's first
// required-check start counts a read of that ci too, so the write starts no new limit.
func RunningHolderChecks(rules, checks []string, apps map[string][]int64) ([]string, map[string][]int64) {
	if slices.Contains(rules, contracts.CIJob) || !slices.Contains(rules, checknames.MergeBotCheck) || !slices.Contains(apps[checknames.MergeBotCheck], MergeBotApp) {
		return checks, apps
	}
	apps = maps.Clone(apps)
	apps[contracts.CIJob] = []int64{githubActionsApp}
	return append(slices.Clone(checks), contracts.CIJob), apps
}

const githubActionsApp int64 = 15368
