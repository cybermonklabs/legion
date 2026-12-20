package check

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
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
// An unrelated commit after a move does not become part of that move's write set, and a merge that
// integrates several pull requests at once is checked one pull request at a time (checkEntry).
// Every map it applies shares one bridge to TypeScript.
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
		parents, err := r.Line(ctx, "rev-parse", commit+"^@")
		if err != nil {
			return report, err
		}
		checked, err := checkEntry(ctx, r, base, commit, strings.Fields(parents))
		if err != nil {
			return report, err
		}
		report.Moves = append(report.Moves, checked.Moves...)
		report.Problems = append(report.Problems, checked.Problems...)
	}
	return report, nil
}

// checkEntry checks one entry of a merged range's first-parent line. A merge with two or more
// parents beside its first, one or more of them outside base's history, integrates several pull
// requests at once and is checked one pull request at a time (integration). Any other entry is
// held to its first parent: a commit, a merge of main into the line, and a merge of one pull
// request, which is that pull request merged onto the first parent, as a pull request's own run
// merges its head onto its base.
func checkEntry(ctx context.Context, r *gitx.Repo, base, entry string, parents []string) (Report, error) {
	if len(parents) == 0 {
		return Report{Head: entry}, fmt.Errorf("registry range entry %s has no parent", entry)
	}
	if len(parents) <= 2 {
		return holdTo(ctx, r, entry, parents[0])
	}
	var integrated []string
	for _, p := range parents[1:] {
		inBase, err := r.IsAncestor(ctx, p, base)
		if err != nil {
			return Report{Head: entry}, err
		}
		if !inBase {
			integrated = append(integrated, p)
		}
	}
	if len(integrated) == 0 {
		return holdTo(ctx, r, entry, parents[0])
	}
	return integration(ctx, r, entry, parents[0], integrated)
}

// integration checks a merge that integrates the pull request heads integrated at once, as the
// merge train lands them: in parent order, a pull request stacked on another of them after the one
// it holds, each merged onto the first parent with the ones before it merged in, and held to its
// moves against that commit, as its own run holds it against its base. No pull request's edit is
// charged to another's move, and a move that a pull request before it breaks is refused, as the
// train refuses it. A pull request that adds a map is refused where its merge, or the merge of a
// pull request it is stacked on, conflicts. The merge must hold what its pull requests merged in
// that order make on every path the registry or one of their maps' writes selects, so an edit made
// in the merge commit itself is checked too.
func integration(ctx context.Context, r *gitx.Repo, entry, first string, integrated []string) (Report, error) {
	report := Report{Head: entry, Base: first}
	order, holds, err := stackOrder(ctx, r, integrated)
	if err != nil {
		return report, err
	}
	onto, scope := first, []string{manifest.RegistryDir}
	var landed []string
	conflicts := map[string][]string{}
	for _, p := range order {
		next, conflicted, err := mergeOnto(ctx, r, onto, p)
		if err != nil {
			return report, err
		}
		conflicts[p] = conflicted
		checked, err := holdTo(ctx, r, next, onto)
		if err != nil {
			return report, err
		}
		// Name the merges this check made, which no ref names, by the commits they merge.
		landing := mergedOnto(first, landed)
		names := strings.NewReplacer(next, gitx.Short(p)+" merged onto "+landing, onto, landing)
		for _, problem := range checked.Problems {
			report.Problems = append(report.Problems, fmt.Errorf("pull request head %s, merged onto %s: %s", gitx.Short(p), landing, names.Replace(problem.Error())))
		}
		if len(checked.Moves) > 0 {
			var conflicting []string
			for _, q := range append([]string{p}, holds[p]...) {
				if len(conflicts[q]) > 0 {
					conflicting = append(conflicting, fmt.Sprintf("the merge of %s conflicts in %s", gitx.Short(q), refuse.Paths(conflicts[q])))
				}
			}
			if len(conflicting) > 0 {
				report.Problems = append(report.Problems, fmt.Errorf("pull request head %s adds the move maps %s, merged onto %s, and %s, so its moves do not apply there: take the move forward onto main with its map (tools/moves/README.md, \"Take `main` forward in a move\")",
					gitx.Short(p), strings.Join(checked.Moves, " "), landing, strings.Join(conflicting, "; ")))
			}
			for _, id := range checked.Moves {
				m, err := manifest.Read(ctx, r, next, id)
				if err != nil {
					return report, err
				}
				scope = append(scope, m.Writes...)
			}
		}
		report.Moves = append(report.Moves, checked.Moves...)
		landed = append(landed, p)
		onto = next
	}
	differ, err := r.DiffPaths(ctx, onto, entry)
	if err != nil {
		return report, err
	}
	var edited []string
	for _, p := range differ {
		if manifest.MatchAny(scope, p) {
			edited = append(edited, p)
		}
	}
	if len(edited) > 0 {
		report.Problems = append(report.Problems, fmt.Errorf("merge %s is not its pull requests merged onto %s: it differs from them at %s, which the registry or one of their maps' writes selects; make an edit there in a pull request, not in the merge",
			gitx.Short(entry), mergedOnto(first, landed), refuse.Paths(edited)))
	}
	return report, nil
}

// stackOrder is heads in their order, except that each comes after every other one its history
// holds (a pull request after the one it is stacked on), with the heads each one holds.
func stackOrder(ctx context.Context, r *gitx.Repo, heads []string) ([]string, map[string][]string, error) {
	holds := map[string][]string{}
	for _, p := range heads {
		for _, q := range heads {
			if q == p {
				continue
			}
			held, err := r.IsAncestor(ctx, q, p)
			if err != nil {
				return nil, nil, err
			}
			if held {
				holds[p] = append(holds[p], q)
			}
		}
	}
	order, remaining := make([]string, 0, len(heads)), slices.Clone(heads)
	for len(remaining) > 0 {
		// History is acyclic, so one remaining head always holds no other remaining head.
		i := slices.IndexFunc(remaining, func(p string) bool {
			return !slices.ContainsFunc(holds[p], func(q string) bool { return slices.Contains(remaining, q) })
		})
		order = append(order, remaining[i])
		remaining = slices.Delete(remaining, i, i+1)
	}
	return order, holds, nil
}

// mergedOnto names first with the pull request heads landed merged into it, in order.
func mergedOnto(first string, landed []string) string {
	if len(landed) == 0 {
		return gitx.Short(first)
	}
	short := make([]string, len(landed))
	for i, head := range landed {
		short[i] = gitx.Short(head)
	}
	return gitx.Short(first) + " after " + strings.Join(short, ", ")
}

// mergeOnto merges p onto onto as git merge does (MergeCommits) and returns the merge, a commit no
// ref names whose parents are onto and p, with the paths that conflict.
func mergeOnto(ctx context.Context, r *gitx.Repo, onto, p string) (string, []string, error) {
	result, err := r.MergeCommits(ctx, onto, p)
	if err != nil {
		return "", nil, err
	}
	merge, err := r.ScratchCommit(ctx, result.Tree, []string{onto, p}, "the registry check: "+p+" merged onto "+onto+"\n")
	return merge, result.Conflicted, err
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
