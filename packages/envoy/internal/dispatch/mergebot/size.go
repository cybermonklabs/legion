package mergebot

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// GroupSizes holds each repository's configured maximum group size N.
// ParseGroupSizes requires an entry for every repository whose bot is enabled.
type GroupSizes map[string]int

// MaxStagedGroupSize is the largest N of a repository that stages: a stack's unit takes a group
// to N plus half of N (Build), which then stays within the staging worker's 64 members.
const MaxStagedGroupSize = 43

// ParseGroupSizes reads comma-separated owner/name=<N> entries. Names are trimmed,
// lowercased, in repos and unique; N is decimal digits alone (text.Digits), from 1 through
// PostgreSQL integer's maximum, 2147483647. Stage, drain and land sizes are at most
// MaxStagedGroupSize. A blank setting is allowed only when every repository's bot is off.
func ParseGroupSizes(raw string, repos []string, modes Modes) (GroupSizes, error) {
	return parseGroupSizes(raw, repos, modes, true)
}

// CheckGroupSizes checks explicit sizes' entry syntax, values, ranges, GitHub owner/name shapes
// and duplicate names while the repository list is refused. It judges neither repository
// membership nor which print-mode repositories require a size.
func CheckGroupSizes(raw string) error {
	_, err := parseGroupSizes(raw, nil, nil, false)
	return err
}

// parseGroupSizes holds names to the configured list only when listed, and otherwise checks
// their GitHub owner/name shape. Only accepted modes can require a missing print-mode size.
func parseGroupSizes(raw string, repos []string, modes Modes, listed bool) (GroupSizes, error) {
	var sizes GroupSizes
	if strings.TrimSpace(raw) != "" {
		sizes = GroupSizes{}
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			name, value, ok := strings.Cut(entry, "=")
			if !ok {
				return nil, fmt.Errorf("entry %q: want owner/name=<N>", entry)
			}
			repo := strings.ToLower(strings.TrimSpace(name))
			n, read := text.Digits(strings.TrimSpace(value))
			mode := modes.Of(repo)
			if (mode == ModeStage || finishesLanding(mode)) && (!read || n < 1 || n > MaxStagedGroupSize) {
				return nil, fmt.Errorf("%s is in %s mode: N must be a whole number from 1 through %d", repo, mode, MaxStagedGroupSize)
			}
			switch {
			case !read || n < 1:
				return nil, fmt.Errorf("entry %q: N must be a whole number of at least 1", entry)
			case n > math.MaxInt32:
				return nil, fmt.Errorf("entry %q: N must be at most %d", entry, math.MaxInt32)
			case !listed && conflicts.CheckRepo(repo) != nil:
				return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
			case listed && !slices.Contains(repos, repo):
				return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
			}
			if _, named := sizes[repo]; named {
				return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
			}
			sizes[repo] = int(n)
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		if mode := modes.Of(repo); mode != ModeOff && sizes[repo] == 0 {
			return nil, fmt.Errorf("%s is in %s mode but has no group size N", repo, mode)
		}
	}
	return sizes, nil
}
