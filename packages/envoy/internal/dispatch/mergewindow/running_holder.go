package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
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
