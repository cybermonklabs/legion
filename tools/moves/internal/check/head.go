package check

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/tsbridge"
	"github.com/cybermonklabs/legion/tools/moves/internal/vcs"
)

// Report describes one registry check. Head and Base name its checked endpoint and starting
// point; in Head mode Base is the merge base, and in MergedRange mode it is the supplied range
// base. Moves are the maps it found and Problems are mismatches or read and transform failures.
type Report struct {
	Head, Base string
	Moves      []string
	Problems   []error
}

// Head holds the head of the checkout that holds dir to its moves: each registry directory the
// head adds over its merge base with main must be its map applied to that merge base, and the
// head may edit no map main has merged. The head is the checkout's own, as the carry reads it:
// git's HEAD, or jj's @-. An error is something Head could not read, so it checked nothing. Every
// map it applies shares one bridge to TypeScript.
func Head(ctx context.Context, dir, main string) (_ Report, err error) {
	ctx, stopBridge := tsbridge.With(ctx)
	defer func() {
		if stopErr := stopBridge(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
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

// MergedRange checks each registry-changing commit on head's first-parent line after base.
// An unrelated commit after a move does not become part of that move's write set. Every map it
// applies shares one bridge to TypeScript.
func MergedRange(ctx context.Context, r *gitx.Repo, headRef, baseRef string) (_ Report, err error) {
	ctx, stopBridge := tsbridge.With(ctx)
	defer func() {
		if stopErr := stopBridge(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
	head, err := r.Commit(ctx, headRef)
	if err != nil {
		return Report{}, err
	}
	base, err := r.Commit(ctx, baseRef)
	if err != nil {
		return Report{}, err
	}
	report := Report{Head: head, Base: base}
	if head == base {
		return report, nil
	}
	ancestor, err := r.IsAncestor(ctx, base, head)
	if err != nil {
		return report, err
	}
	if !ancestor {
		return report, fmt.Errorf("registry range base %s is not an ancestor of %s", base, head)
	}
	firstParent, err := r.Line(ctx, "rev-list", "--first-parent", "--parents", "--reverse", base+".."+head)
	if err != nil {
		return report, err
	}
	first, _, _ := strings.Cut(firstParent, "\n")
	parts := strings.Fields(first)
	if len(parts) == 1 {
		// Traversal omits the parent of a shallow boundary, but its commit object
		// still records that parent. A real root has no parent even in a shallow checkout.
		object, readErr := r.Line(ctx, "cat-file", "commit", parts[0])
		headers, _, _ := strings.Cut(object, "\n\n")
		if readErr != nil || strings.Contains(headers, "\nparent ") {
			return report, &refuse.Refusal{
				Kind:    "incomplete-history",
				Subject: gitx.Short(parts[0]),
				Reason:  fmt.Sprintf("cannot establish the first-parent history from %s back to registry range base %s", gitx.Short(parts[0]), gitx.Short(base)),
				Next:    r.HistoryRecovery(ctx),
			}
		}
	}
	if len(parts) < 2 || parts[1] != base {
		return report, &refuse.Refusal{
			Kind:    "base-not-first-parent",
			Subject: gitx.Short(base),
			Reason:  fmt.Sprintf("registry range base %s is not on the first-parent history of %s", gitx.Short(base), gitx.Short(head)),
			Next:    "name a base on the tested head's first-parent history",
		}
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
	base, err := r.SingleMergeBase(ctx, head, main)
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
