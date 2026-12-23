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
// ParseGroupSizes requires an entry for every repository whose bot is enabled.
type GroupSizes map[string]int

// MaxStagedGroupSize is the largest N of a repository that stages: a stack's unit takes a group
// to N plus half of N (Build), which then stays within the staging worker's 64 members.
const MaxStagedGroupSize = 43

// GroupSizeAboveMaximum refuses an entry whose N is above PostgreSQL integer's maximum.
// A caller that must not quote the entry can name the bound alone.
type GroupSizeAboveMaximum struct{ entry string }

func (e GroupSizeAboveMaximum) Error() string {
	return fmt.Sprintf("entry %q: N must be at most %d", e.entry, math.MaxInt32)
}

// ParseGroupSizes reads comma-separated owner/name=<N> entries. Names are trimmed,
// lowercased, in repos and unique; N is from 1 through PostgreSQL integer's maximum,
// 2147483647. Stage, drain and land sizes are at most MaxStagedGroupSize.
// A blank setting is allowed only when every repository's bot is off.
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

func groupSizeEntry(entry string) (repo, value string, err error) {
	entry = strings.TrimSpace(entry)
	name, value, ok := strings.Cut(entry, "=")
	if !ok {
		return "", "", fmt.Errorf("entry %q: want owner/name=<N>", entry)
	}
	return strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value), nil
}

func CheckGroupSizeRepository(entry string, repos []string) error {
	repo, _, err := groupSizeEntry(entry)
	if err != nil {
		return err
	}
	return checkGroupSizeRepository(strings.TrimSpace(entry), repo, repos)
}

func checkGroupSizeRepository(entry, repo string, repos []string) error {
	if !slices.Contains(repos, repo) {
		return fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
	}
	return nil
}

// parseGroupSizes holds names to the configured list only when listed, and otherwise checks
// their GitHub owner/name shape. Only accepted modes can require a missing print-mode size.
func parseGroupSizes(raw string, repos []string, modes Modes, listed bool) (GroupSizes, error) {
	var sizes GroupSizes
	if strings.TrimSpace(raw) != "" {
		sizes = GroupSizes{}
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			repo, value, err := groupSizeEntry(entry)
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(value)
			mode := modes.Of(repo)
			if (mode == ModeStage || finishesLanding(mode)) && (err != nil || n < 1 || n > MaxStagedGroupSize) {
				return nil, fmt.Errorf("%s is in %s mode: N must be a whole number from 1 through %d", repo, mode, MaxStagedGroupSize)
			}
			switch {
			case err != nil || n < 1:
				return nil, fmt.Errorf("entry %q: N must be a whole number of at least 1", entry)
			case n > math.MaxInt32:
				return nil, GroupSizeAboveMaximum{entry}
			case !listed && conflicts.CheckRepo(repo) != nil:
				return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
			}
			if listed {
				if err := checkGroupSizeRepository(entry, repo, repos); err != nil {
					return nil, err
				}
			}
			if _, named := sizes[repo]; named {
				return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
			}
			sizes[repo] = n
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		if mode := modes.Of(repo); mode != ModeOff && sizes[repo] == 0 {
			return nil, fmt.Errorf("%s is in %s mode but has no group size N", repo, mode)
		}
	}
	return sizes, nil
}
