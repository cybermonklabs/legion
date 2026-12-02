// Package check holds a move pull request to its own map: its head is the map applied to its
// merge base with main, and a map main has merged is never edited.
package check

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// mergeBase is the one merge base of head and main. Where it cannot read exactly one, its error
// says whether the history is shallow, which a one-commit-deep CI checkout is.
func mergeBase(ctx context.Context, r *gitx.Repo, head, main string) (string, error) {
	bases, err := r.MergeBases(ctx, head, main)
	if err != nil || len(bases) != 1 {
		shallow, _ := r.Line(ctx, "rev-parse", "--is-shallow-repository")
		return "", fmt.Errorf("cannot read one merge base of %s and %s (merge bases %v, shallow history: %s): %v", head, main, bases, shallow, err)
	}
	return bases[0], nil
}

// CheckRegenerates applies m to B, the merge base of head and main (after the move takes main
// forward, main's commit, not head's first parent), and requires head's tree to be exactly that
// tree, the map's own registry directory aside, and every path the map changes from B to be in
// its writes.
func CheckRegenerates(ctx context.Context, r *gitx.Repo, head, main string, m manifest.Loaded) error {
	base, err := mergeBase(ctx, r, head, main)
	if err != nil {
		return err
	}
	want, err := transform.Apply(ctx, r, base+"^{tree}", m.Manifest)
	if err != nil {
		return fmt.Errorf("map %s applied to the merge base %s: %w", m.ID, base, err)
	}
	var problems []string
	differ, err := r.DiffPaths(ctx, want, head)
	if err != nil {
		return err
	}
	for _, p := range differ {
		if p == m.Dir || strings.HasPrefix(p, m.Dir+"/") {
			continue
		}
		if manifest.MatchAny(m.Writes, p) {
			problems = append(problems, strconv.Quote(p)+": the head differs from what the map makes of the merge base")
		} else {
			problems = append(problems, strconv.Quote(p)+": the head changes this path, which is outside the map's writes and not what the map makes")
		}
	}
	made, err := r.DiffPaths(ctx, base, want)
	if err != nil {
		return err
	}
	for _, p := range made {
		if !manifest.MatchAny(m.Writes, p) {
			problems = append(problems, strconv.Quote(p)+": the map writes this path, and its writes do not name it")
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return fmt.Errorf("move %s at %s is not its map applied to its merge base with main %s:\n  %s", m.ID, head, base, strings.Join(slices.Compact(problems), "\n  "))
	}
	return nil
}

// CheckUnedited refuses a modification or an addition under any registry directory main already
// holds, among the paths head changes from its merge base with main, and allows a whole such
// directory deleted. See "Delete a registry directory" in tools/moves/README.md.
func CheckUnedited(ctx context.Context, r *gitx.Repo, head, main string) error {
	base, err := mergeBase(ctx, r, head, main)
	if err != nil {
		return err
	}
	merged, err := manifest.RegistryIDs(ctx, r, main)
	if err != nil {
		return err
	}
	kept, err := manifest.RegistryIDs(ctx, r, head)
	if err != nil {
		return err
	}
	changed, err := r.DiffPaths(ctx, base, head)
	if err != nil {
		return err
	}
	var edited []string
	for _, p := range changed {
		rest, ok := strings.CutPrefix(p, manifest.RegistryDir+"/")
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if slices.Contains(merged, id) && slices.Contains(kept, id) {
			edited = append(edited, strconv.Quote(p))
		}
	}
	if len(edited) > 0 {
		return fmt.Errorf("%s edits a move map %s has merged, which no change may do while an open pull request predates the move (fix a merged map with a new move, or delete its whole directory once none does):\n  %s",
			head, main, strings.Join(edited, "\n  "))
	}
	return nil
}
