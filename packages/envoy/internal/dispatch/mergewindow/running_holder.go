package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// RunningHolderLimits is each repository's running-holder limit (spec R12, "The limit"), by the
// repository's name as the window's repository list names it, read from the setting that sets the
// limits (ParseRunningHolderLimits). A repository it does not name has no running holder.
type RunningHolderLimits map[string]time.Duration

// ParseRunningHolderLimits reads the limits' setting, raw: comma-separated `owner/name=<limit>`
// entries, each owner/name trimmed and lowercased as repos, the window's repository list, names
// it, one of repos and named once, and each limit a Go duration of at least a minute, such as 90m.
// A blank raw names no limit. Any other entry is refused, naming it.
func ParseRunningHolderLimits(raw string, repos []string) (RunningHolderLimits, error) {
	return parseRunningHolderLimits(raw, repos, true)
}

// CheckRunningHolderLimits refuses the limits' setting, raw, where ParseRunningHolderLimits refuses
// it whatever the window's repository list: an entry that is not owner/name=<limit>, a limit that is
// not a Go duration of at least a minute, an entry whose repository is not a GitHub owner/name
// (conflicts.CheckRepo), or a repository named twice. It holds no entry to a repository list, for a
// caller whose list was itself refused.
func CheckRunningHolderLimits(raw string) error {
	_, err := parseRunningHolderLimits(raw, nil, false)
	return err
}

// parseRunningHolderLimits is ParseRunningHolderLimits, holding each entry's repository to be one of
// repos only where listed is true, and to be a GitHub owner/name, as each of repos is, where it is
// false.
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

// Apply is s at now with its repository's running-holder limit (Snapshot.RunningHolderLimit), and
// each pull request's RequiredCheckStart, the earliest first read of its head's check facts that
// counts by s's rules (RequiredCheckStartedAt), and RunningHolderEnded: whether now is after the end
// of that limit from that start. It is the one place the setting's value enters a snapshot, and the
// one place the pass's clock decides a hold: the end of a limit changes the snapshot, so the first
// pass after it judges the repository (fingerprintOf), and no other timer is added.
func (limits RunningHolderLimits) Apply(s Snapshot, now time.Time) Snapshot {
	s.RunningHolderLimit = limits[s.Repo]
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		p.RequiredCheckStart, _ = RequiredCheckStartedAt(p.CheckReads, s.RequiredChecks, s.Rules.CheckApps)
		p.RunningHolderEnded = s.RunningHolderLimit > 0 && !p.RequiredCheckStart.IsZero() && now.After(p.RequiredCheckStart.Add(s.RunningHolderLimit))
	}
	return s
}
