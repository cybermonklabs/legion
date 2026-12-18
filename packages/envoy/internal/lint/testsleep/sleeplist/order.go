package main

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// ordered answers the ids of wanted, maps of testsleep.RegistryDir, in the order tip's
// first-parent history after stop ("" for its whole history) adds them, as legion-carry applies
// maps (tools/moves/internal/manifest's ordered, tools/moves/README.md, "The map"): a commit that
// adds one map orders it; a merge that adds several orders them by its second parent's
// first-parent history after its first parent; a commit that adds several and is no such merge
// orders none, and a map no commit adds has no order, each an error. It reads the history of the
// git repository at root.
func ordered(root, tip, stop string, wanted []string) ([]string, error) {
	if len(wanted) == 0 {
		return nil, nil
	}
	revisions := []string{tip}
	if stop != "" {
		revisions = append(revisions, "^"+stop)
	}
	args := append([]string{"-C", root, "log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames",
		"--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P"}, revisions...)
	out, err := exec.Command("git", append(args, "--", testsleep.RegistryDir+"/")...).Output()
	if err != nil {
		return nil, fmt.Errorf("git log of %s's first-parent history: %w", tip, err)
	}
	type commit struct {
		id      string
		parents []string
		adds    []string
	}
	var commits []*commit
	seen := map[string]bool{}
	for _, field := range strings.Split(string(out), "\x00") {
		field = strings.TrimLeft(field, "\n")
		if field == "" {
			continue
		}
		if !strings.Contains(field, "/") {
			words := strings.Fields(field)
			commits = append(commits, &commit{id: words[0], parents: words[1:]})
			continue
		}
		rest, ok := strings.CutPrefix(field, testsleep.RegistryDir+"/")
		if !ok || len(commits) == 0 {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if !seen[id] && slices.Contains(wanted, id) {
			seen[id] = true
			last := commits[len(commits)-1]
			last.adds = append(last.adds, id)
		}
	}
	var order []string
	for _, c := range commits {
		switch {
		case len(c.adds) == 1:
			order = append(order, c.adds[0])
		case len(c.adds) > 1 && len(c.parents) == 2:
			inner, err := ordered(root, c.parents[1], c.parents[0], c.adds)
			if err != nil {
				return nil, err
			}
			order = append(order, inner...)
		case len(c.adds) > 1:
			return nil, fmt.Errorf("commit %s adds the maps %s together and is no merge, so their order among the moves is unknown", c.id, strings.Join(c.adds, ", "))
		}
	}
	var missing []string
	for _, id := range wanted {
		if !slices.Contains(order, id) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no first-parent commit of %s adds the maps %s, so their order among the moves is unknown", tip, strings.Join(missing, ", "))
	}
	return order, nil
}
