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

type GroupSizes map[string]int

const MaxStagedGroupSize = 43

func ParseGroupSizes(raw string, repos []string, modes Modes) (GroupSizes, error) {
	return parseGroupSizes(raw, repos, modes, true)
}

func CheckGroupSizes(raw string) error {
	_, err := parseGroupSizes(raw, nil, nil, false)
	return err
}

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
			mode := modes.Of(repo)
			if (mode == ModeStage || finishesLanding(mode)) && (err != nil || n < 1 || n > MaxStagedGroupSize) {
				return nil, fmt.Errorf("%s is in %s mode: N must be a whole number from 1 through %d", repo, mode, MaxStagedGroupSize)
			}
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
		if mode := modes.Of(repo); mode != ModeOff && sizes[repo] == 0 {
			return nil, fmt.Errorf("%s is in %s mode but has no group size N", repo, mode)
		}
	}
	return sizes, nil
}
