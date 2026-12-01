// Package carry takes an open pull request's branch across the structural moves its target made:
// it applies every move map in B..U to the branch's merge base B and head H, merges U with T(H)
// over T(B) in one git merge-tree run, and writes that one tree, or its conflict, into the branch
// owner's checkout.
package carry

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// afterMerge are the steps a kind's own file of this package registers from its init, run in
// order on the one merge-tree result before anything is written (file_split's settle rules).
// Each returns the result to write and may print what it changed; a step that settles every
// conflicted path returns Clean true and no Stages.
var afterMerge []func(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, error)

// Options is one carry: the checkout (Dir, default the working directory), the target U (default
// main as the remote has it), an explicit merge base for a branch whose parent squash-merged
// (Base, default the one merge base of H and U), and whether to leave a clean merge uncommitted.
type Options struct {
	Dir, Target, Base string
	NoCommit          bool
}

// Result is what a carry did: its exit code (0 clean, 1 refused or failed before writing, 2
// conflicts left for the author, 3 failed after writing began), the maps it applied in order, and
// the paths it left conflicted.
type Result struct {
	Exit       int
	Moves      []string
	Conflicted []string
}

// Run carries the branch checked out in o.Dir onto o.Target. It prints its report to stdout and
// returns any refusal or failure for the caller to print with refuse.Print; Result.Exit is the
// process's exit code either way. With no map in B..U it makes the same merge over B, an ordinary
// merge.
func Run(ctx context.Context, o Options, stdout, stderr io.Writer) (Result, error) {
	result, err := run(ctx, o, stdout)
	if err != nil {
		result.Exit = refuse.Code(err)
	}
	return result, err
}

func run(ctx context.Context, o Options, stdout io.Writer) (Result, error) {
	dir := o.Dir
	if dir == "" {
		dir = "."
	}
	co, err := vcs.Detect(ctx, dir)
	if err != nil {
		return Result{}, err
	}
	if err := co.Refuse(ctx); err != nil {
		return Result{}, err
	}
	target := o.Target
	if target == "" {
		target = co.DefaultTarget()
	}
	head, upstream, err := co.Heads(ctx, target)
	if err != nil {
		return Result{}, err
	}
	r := co.Repo()
	base, err := mergeBase(ctx, co, o.Base, head, upstream)
	if err != nil {
		return Result{}, err
	}
	if o.Base != "" {
		held, err := r.Run(ctx, nil, "log", "--oneline", "--no-decorate", upstream+".."+base)
		if err != nil {
			return Result{}, err
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: --base %s: these commits of the base, which %s does not hold, are treated as already in %s:\n", short(base), target, target)
		for line := range strings.Lines(string(held)) {
			_, _ = fmt.Fprintf(stdout, "  %s", line)
		}
	}
	if base == upstream {
		_, _ = fmt.Fprintf(stdout, "legion-carry: the branch at %s already holds %s (%s): nothing to carry\n", short(head), target, short(upstream))
		return Result{}, nil
	}
	moves, err := manifest.Enumerate(ctx, r, base, upstream)
	if err != nil {
		return Result{}, err
	}
	var result Result
	for _, m := range moves {
		result.Moves = append(result.Moves, m.ID)
	}
	if len(moves) == 0 {
		_, _ = fmt.Fprintf(stdout, "legion-carry: no move map in %s..%s: an ordinary merge over %s\n", short(base), short(upstream), short(base))
	} else {
		_, _ = fmt.Fprintf(stdout, "legion-carry: moves in %s..%s, in %s's first-parent order: %s\n", short(base), short(upstream), target, strings.Join(result.Moves, ", "))
	}

	baseSide, headSide := base, head
	if len(moves) > 0 {
		if baseSide, err = transform.Compose(ctx, r, base+"^{tree}", moves); err != nil {
			return result, fmt.Errorf("T(B), the merge base %s with the moves applied: %w", short(base), err)
		}
		if headSide, err = transform.Compose(ctx, r, head+"^{tree}", moves); err != nil {
			return result, fmt.Errorf("T(H), the branch head %s with the moves applied: %w", short(head), err)
		}
	}
	merged, err := r.MergeTree(ctx, baseSide, upstream, headSide)
	if err != nil {
		return result, err
	}
	for _, step := range afterMerge {
		if merged, err = step(ctx, r, moves, merged, stdout); err != nil {
			return result, err
		}
	}

	if merged.Clean {
		if err := co.WriteClean(ctx, merged.Tree, head, upstream, o.NoCommit); err != nil {
			return result, err
		}
	} else {
		// A path no applied map reads or writes is the ordinary merge there: a jj workspace may
		// take jj's own merge of it. Inside a map's reads or writes, git's conflict stands.
		moved := func(p string) bool {
			return slices.ContainsFunc(moves, func(m manifest.Loaded) bool {
				return manifest.MatchAny(m.Writes, p) || manifest.MatchAny(m.Reads, p)
			})
		}
		left, err := co.WriteConflict(ctx, vcs.Conflict{Tree: merged.Tree, Head: head, Upstream: upstream, Stages: merged.Stages, Moved: moved, NoCommit: o.NoCommit})
		if err != nil {
			return result, err
		}
		var settled []string
		for _, p := range merged.Conflicted {
			if !slices.Contains(left, p) {
				settled = append(settled, p)
			}
		}
		if len(settled) > 0 {
			_, _ = fmt.Fprintf(stdout, "legion-carry: %d path(s) that no move reads or writes, where git conflicts and jj's own merge does not, take jj's merge, as `jj new` would: %s\n", len(settled), strings.Join(settled, ", "))
		}
		if len(left) > 0 {
			result.Conflicted = left
			result.Exit = 2
			_, _ = fmt.Fprintf(stdout, "legion-carry: CONFLICT: %d path(s) left for you to resolve:\n", len(left))
			for _, p := range left {
				_, _ = fmt.Fprintf(stdout, "  %s\n", p)
			}
			_, _ = fmt.Fprintf(stdout, "Next: %s\n", co.Next(vcs.Conflicted, left))
			return result, nil
		}
	}
	if o.NoCommit {
		_, _ = fmt.Fprintf(stdout, "legion-carry: CLEAN: the merge of %s (%s) into %s is left for you to commit\nNext: %s\n", target, short(upstream), short(head), co.Next(vcs.Staged, nil))
	} else {
		_, _ = fmt.Fprintf(stdout, "legion-carry: CLEAN: merged %s (%s) into %s, parents %s then %s\nNext: %s\n", target, short(upstream), short(head), short(head), short(upstream), co.Next(vcs.Committed, nil))
	}
	return result, nil
}

// mergeBase is B: the explicit base where one is given, which must be an ancestor of H past which
// H's first-parent history adds at least one commit (a stacked branch whose parent squash-merged
// names the parent's last head it holds), else the one merge base of H and U. A criss-cross
// history's several merge bases are refused: choosing one can silently drop changes.
func mergeBase(ctx context.Context, co vcs.Checkout, explicit, head, upstream string) (string, error) {
	r := co.Repo()
	if explicit != "" {
		base, err := r.Commit(ctx, explicit)
		if err != nil {
			return "", &refuse.Refusal{Kind: "unknown-base", Subject: explicit, Reason: "--base names no commit this checkout holds",
				Next: "name the last commit of the parent branch that this branch holds, by its SHA"}
		}
		ancestor, err := r.IsAncestor(ctx, base, head)
		if err != nil {
			return "", err
		}
		if !ancestor {
			return "", &refuse.Refusal{Kind: "base-not-ancestor", Subject: short(base), Reason: fmt.Sprintf("--base %s is not in the branch's history (%s)", short(base), short(head)),
				Next: "name the last commit of the parent branch that this branch holds, by its SHA"}
		}
		own, err := r.Line(ctx, "rev-list", "--first-parent", "--count", base+".."+head)
		if err != nil {
			return "", err
		}
		if own == "0" {
			return "", &refuse.Refusal{Kind: "base-holds-branch", Subject: short(base),
				Reason: fmt.Sprintf("--base %s holds every commit of the branch's first-parent history up to %s, so the carry would merge nothing of the branch and drop its work", short(base), short(head)),
				Next:   "name the last commit of the parent branch that this branch holds, which the branch's own commits follow (`git log --first-parent --oneline` lists them)"}
		}
		return base, nil
	}
	bases, err := r.MergeBases(ctx, head, upstream)
	if err != nil {
		return "", err
	}
	switch len(bases) {
	case 1:
		return bases[0], nil
	case 0:
		return "", &refuse.Refusal{Kind: "no-merge-base", Subject: short(head), Reason: fmt.Sprintf("the branch %s and the target %s share no history", short(head), short(upstream)),
			Next: "carry onto a target the branch was made from"}
	}
	return "", &refuse.Refusal{
		Kind:    "multiple-merge-bases",
		Subject: strings.Join(bases, ", "),
		Reason:  fmt.Sprintf("the branch and the target have %d merge bases (a criss-cross history), and choosing one can silently drop changes", len(bases)),
		Next:    "merge or rebuild the branch's edits onto the target by hand; legion-carry carries a history with one merge base",
	}
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
