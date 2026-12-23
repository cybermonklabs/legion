// Package check holds a move pull request to its own map: its head is the map applied to its
// merge base with main, and a map main has merged is never edited.
package check

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// RegenerationMismatch reports the verified differences between a map's expected tree and the
// move head. History, transform and git read errors remain their own error classes.
type RegenerationMismatch struct{ message string }

func (m *RegenerationMismatch) Error() string { return m.message }

// CheckRegenerates finds B, the merge base of head and main (after the move takes main forward,
// main's commit, not head's first parent), and checks head against it with CheckRegeneratesTrees.
func CheckRegenerates(ctx context.Context, r *gitx.Repo, head, main string, m manifest.Loaded) error {
	base, err := r.SingleMergeBase(ctx, head, main)
	if err != nil {
		return err
	}
	return CheckRegeneratesTrees(ctx, r, head, base, m)
}

// CheckRegeneratesTrees applies m to base and requires head's tree to be exactly that tree, the
// map's own registry directory aside, and every path the map changes from base to be in its
// writes. head and base may be tree IDs instead of commits, as when the registry test has no Git
// checkout.
func CheckRegeneratesTrees(ctx context.Context, r *gitx.Repo, head, base string, m manifest.Loaded) error {
	want, err := transform.Apply(ctx, r, base+"^{tree}", m.Manifest)
	if err != nil {
		return fmt.Errorf("map %s applied to the merge base %s: %w", m.ID, base, err)
	}
	differ, err := r.DiffNames(ctx, want, head, []string{".", ":(exclude,literal)" + m.Dir})
	if err != nil {
		return err
	}
	made, err := r.DiffPaths(ctx, base, want)
	if err != nil {
		return err
	}
	inWrites, err := manifest.Select(ctx, r, m.Writes, append(differ, made...))
	if err != nil {
		return err
	}
	var problems []string
	for _, p := range differ {
		if inWrites[p] {
			problems = append(problems, refuse.Path(p)+": the head differs from what the map makes of the merge base")
		} else {
			problems = append(problems, refuse.Path(p)+": the head changes this path, which is outside the map's writes and not what the map makes")
		}
	}
	for _, p := range made {
		if !inWrites[p] {
			problems = append(problems, refuse.Path(p)+": the map writes this path, and its writes do not name it")
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return &RegenerationMismatch{message: fmt.Sprintf("move %s at %s is not its map applied to its merge base with main %s:\n  %s", m.ID, head, base, strings.Join(slices.Compact(problems), "\n  "))}
	}
	return nil
}

// CheckUnedited refuses a modification or an addition under any registry directory main already
// holds, among the paths head changes from its merge base with main, and allows a whole such
// directory deleted. See "Delete a registry directory" in tools/moves/README.md.
func CheckUnedited(ctx context.Context, r *gitx.Repo, head, main string) error {
	base, err := r.SingleMergeBase(ctx, head, main)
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
	return CheckUneditedPaths(head, main, merged, kept, changed)
}

// CheckUneditedPaths checks the changed paths against the registry directories at main and head.
func CheckUneditedPaths(head, main string, merged, kept, changed []string) error {
	var edited []string
	for _, p := range changed {
		rest, ok := strings.CutPrefix(p, manifest.RegistryDir+"/")
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if slices.Contains(merged, id) && slices.Contains(kept, id) {
			edited = append(edited, refuse.Path(p))
		}
	}
	if len(edited) > 0 {
		return fmt.Errorf("%s edits a move map %s has merged, which no change may do while an open pull request predates the move (fix a merged map with a new move, or delete its whole directory once none does):\n  %s",
			head, main, strings.Join(edited, "\n  "))
	}
	return nil
}
