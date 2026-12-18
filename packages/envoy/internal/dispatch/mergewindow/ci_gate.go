package mergewindow

import (
	"fmt"
	"slices"
	"strings"
)

// ParseCIGate reads the CI gate's setting, raw: comma-separated repositories, each trimmed and
// lowercased as repos, the window's repository list, names it, one of repos and named once. A
// blank raw gates no repository. Any other entry is refused, naming it.
func ParseCIGate(raw string, repos []string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var gated []string
	for _, entry := range strings.Split(raw, ",") {
		repo := strings.ToLower(strings.TrimSpace(entry))
		switch {
		case repo == "":
			return nil, fmt.Errorf("entry %q: it names no repository", entry)
		case !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		case slices.Contains(gated, repo):
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		gated = append(gated, repo)
	}
	return gated, nil
}
