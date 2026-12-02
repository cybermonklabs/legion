package check

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// Report is what Head checked: the head, its merge base with main, the maps the head adds over
// that base, and each problem found.
type Report struct {
	Head, Base string
	Moves      []string
	Problems   []error
}

// Head holds the head of the checkout that holds dir to its moves: each registry directory the
// head adds over its merge base with main must be its map applied to that merge base, and the
// head may edit no map main has merged. The head is the checkout's own, as the carry reads it:
// git's HEAD, or jj's @-. An error is something Head could not read, so it checked nothing.
func Head(ctx context.Context, dir, main string) (Report, error) {
	co, err := vcs.Detect(ctx, dir)
	if err != nil {
		return Report{}, err
	}
	head, err := co.Head(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("cannot read the head of the checkout %s: %w", co.Root(), err)
	}
	return holdTo(ctx, co.Repo(), head, main)
}

// MergedRange checks the registry at each commit that changed it on main after base.
// Unrelated commits after a move do not become part of that move's write set.
func MergedRange(ctx context.Context, r *gitx.Repo, headRef, baseRef string) (Report, error) {
	head, err := r.Commit(ctx, headRef)
	if err != nil {
		return Report{}, err
	}
	base, err := r.Commit(ctx, baseRef)
	if err != nil {
		return Report{}, err
	}
	report := Report{Head: head, Base: base}
	ancestor, err := r.IsAncestor(ctx, base, head)
	if err != nil {
		return report, err
	}
	if !ancestor {
		return report, fmt.Errorf("registry range base %s is not an ancestor of %s", base, head)
	}
	commits, err := r.Line(ctx, "rev-list", "--first-parent", "--full-history", "--reverse", base+".."+head, "--", manifest.RegistryDir)
	if err != nil {
		return report, err
	}
	for commit := range strings.FieldsSeq(commits) {
		parent, err := r.Commit(ctx, commit+"^1")
		if err != nil {
			return report, err
		}
		checked, err := holdTo(ctx, r, commit, parent)
		if err != nil {
			return report, err
		}
		report.Moves = append(report.Moves, checked.Moves...)
		report.Problems = append(report.Problems, checked.Problems...)
	}
	return report, nil
}

func holdTo(ctx context.Context, r *gitx.Repo, head, main string) (Report, error) {
	report := Report{Head: head}
	if _, err := r.Commit(ctx, main); err != nil {
		return report, fmt.Errorf("cannot read %s in %s, the branch the head's moves are checked against (`git fetch origin main` makes it): %w", main, r.Dir, err)
	}
	base, err := mergeBase(ctx, r, head, main)
	if err != nil {
		return report, err
	}
	report.Base = base
	moves, err := manifest.Enumerate(ctx, r, report.Base, head)
	if err != nil {
		return report, fmt.Errorf("cannot read the move maps the head adds over %s: %w", report.Base, err)
	}
	for _, m := range moves {
		report.Moves = append(report.Moves, m.ID)
		if err := CheckRegenerates(ctx, r, head, main, m); err != nil {
			report.Problems = append(report.Problems, err)
		}
	}
	if err := CheckUnedited(ctx, r, head, main); err != nil {
		report.Problems = append(report.Problems, err)
	}
	return report, nil
}
