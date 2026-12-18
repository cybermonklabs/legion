package mergewindow

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// HeldLabel is the label the window keeps on a pull request of a repository of the CI gate while
// its verdict is held: ci.yaml's gate job tests nothing while it stands (spec R13).
const HeldLabel = "merge-window:held"

// LabelWrites writes HeldLabel of a pull request of a gated repository through Dispatch's grant of
// GITHUB_MERGE_WINDOW_LABEL. Each write answers the labels GitHub says the pull request holds
// after it.
type LabelWrites interface {
	AddHeld(ctx context.Context, repo string, number int) ([]string, error)
	RemoveHeld(ctx context.Context, repo string, number int) ([]string, error)
}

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
