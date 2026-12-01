package check

import (
	"context"
	"fmt"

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

func holdTo(ctx context.Context, r *gitx.Repo, head, main string) (Report, error) {
	report := Report{Head: head}
	if _, err := r.Commit(ctx, main); err != nil {
		return report, fmt.Errorf("cannot read %s in %s, the branch the head's moves are checked against (`git fetch origin main` makes it): %w", main, r.Dir, err)
	}
	bases, err := r.MergeBases(ctx, head, main)
	if err != nil || len(bases) != 1 {
		shallow, _ := r.Line(ctx, "rev-parse", "--is-shallow-repository")
		return report, fmt.Errorf("cannot read one merge base of the head %s and %s (merge bases %v, shallow history: %s): %v", head, main, bases, shallow, err)
	}
	report.Base = bases[0]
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
