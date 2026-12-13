package mergebot

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// GroupSizes holds each repository's configured maximum group size N.
// ParseGroupSizes requires an entry for every repository in print mode.
type GroupSizes map[string]int

// ParseGroupSizes reads comma-separated owner/name=<N> entries. Names are trimmed,
// lowercased, in repos and unique; N is from 1 through PostgreSQL integer's maximum,
// 2147483647. A blank setting is allowed only when no repository is in print mode.
func ParseGroupSizes(raw string, repos []string, modes Modes) (GroupSizes, error) {
	return parseGroupSizes(raw, repos, modes, true)
}

// CheckGroupSizes checks explicit sizes' entry syntax, values, ranges, GitHub owner/name shapes
// and duplicate names when the repository list or modes are refused. It judges neither repository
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
			n, err := strconv.Atoi(strings.TrimSpace(value))
			switch {
			case err != nil || n < 1:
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
			sizes[repo] = n
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		if modes.Of(repo) == ModePrint && sizes[repo] == 0 {
			return nil, fmt.Errorf("%s is in print mode but has no group size N", repo)
		}
	}
	return sizes, nil
}
