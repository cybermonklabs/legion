package mergebot

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

// Stacks is the repositories whose stack route is proven: in a test repository, one asynchronous
// squash merge of a GitHub stack's top layer, made as land mode makes it, landed every layer of the
// stack's unit as tested. Land mode takes a stack's unit only in such a repository, and leaves every
// layer of a stack out elsewhere (LeftOutStackNotProven).
type Stacks map[string]bool

// ParseStacks reads the stacks' setting, raw: comma-separated owner/name entries, each trimmed and
// lowercased as repos, the window's repository list, names it, one of repos and named once. A
// blank raw names none. Any other entry is refused, naming it.
func ParseStacks(raw string, repos []string) (Stacks, error) {
	return parseStacks(raw, repos, true)
}

// CheckStacks checks entry syntax, GitHub owner/name shapes and duplicate names without requiring
// a valid repository list. It withholds only ParseStacks' repository-membership check, as
// CheckModes does.
func CheckStacks(raw string) error {
	_, err := parseStacks(raw, nil, false)
	return err
}

// parseStacks holds names to the configured list only when listed; otherwise it checks that each
// name could belong to a valid list.
func parseStacks(raw string, repos []string, listed bool) (Stacks, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	stacks := Stacks{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		repo := strings.ToLower(entry)
		switch {
		case repo == "":
			return nil, fmt.Errorf("entry %q: want owner/name", entry)
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		case stacks[repo]:
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		stacks[repo] = true
	}
	return stacks, nil
}
