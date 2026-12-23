package mergebot

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type Stacks map[string]bool

func ParseStacks(raw string, repos []string) (Stacks, error) {
	return parseStacks(raw, repos, true)
}

func CheckStacks(raw string) error {
	_, err := parseStacks(raw, nil, false)
	return err
}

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
