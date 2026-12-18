package mergebot

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// ChainDepths is each repository's chain depth D: how many of its groups may be unmerged at once,
// a passed group that waits to merge included, each built on the staging commit of the group
// ahead of it. A repository it does not name has depth 1, one group at a time.
type ChainDepths map[string]int

// ParseChainDepths reads the depths' setting, raw: comma-separated `owner/name=<D>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of repos
// and named once, and each D a whole number from 1 through PostgreSQL integer's maximum. A blank
// raw names no depth. Any other entry is refused, naming it.
func ParseChainDepths(raw string, repos []string) (ChainDepths, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	depths := ChainDepths{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("entry %q: want owner/name=<depth>", entry)
		}
		repo := strings.ToLower(strings.TrimSpace(name))
		depth, err := strconv.Atoi(strings.TrimSpace(value))
		switch {
		case err != nil || depth < 1:
			return nil, fmt.Errorf("entry %q: the depth must be a whole number of at least 1", entry)
		case depth > math.MaxInt32:
			return nil, fmt.Errorf("entry %q: the depth must be at most %d", entry, math.MaxInt32)
		case !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := depths[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		depths[repo] = depth
	}
	return depths, nil
}

// Of is repo's chain depth, 1 where the setting names none.
func (d ChainDepths) Of(repo string) int {
	if depth, ok := d[repo]; ok && depth >= 1 {
		return depth
	}
	return 1
}
