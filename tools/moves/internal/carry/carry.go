// Package carry takes an open pull request's branch across the structural moves its target made:
// it applies every move map in B..U to the branch's merge base B and head H, merges U with T(H)
// over T(B) with git merge-tree, and writes that tree, or its conflict, into the branch
// owner's checkout.
package carry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

type splitSides struct {
	base, branch transform.SplitEntries
}

// afterMerge are the steps a kind's own file of this package registers from its init, run in
// order on the one merge-tree result before anything is written (file_split's settle rules).
// Each returns the result to write and may print what it changed; a step that settles every
// conflicted path returns Clean true and no Stages.
var afterMerge []func(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, entries splitSides, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, error)

// Options is one carry: the checkout (Dir, default the working directory), the target U (default
// main as the remote has it), an explicit merge base for a branch whose parent squash-merged
// (Base, default the one merge base of H and U), and whether to leave a clean merge uncommitted.
type Options struct {
	Dir, Target, Base string
	NoCommit          bool
}

// Result is what a carry that returned no error did: its exit code (0 clean, 2 conflicts left for
// the author), the maps it applied in order, and the paths it left conflicted.
type Result struct {
	Exit       int
	Moves      []string
	Conflicted []string
}

// Run carries the branch checked out in o.Dir onto o.Target. It prints its report to stdout and
// returns any refusal or failure for the caller to print with refuse.Print, which gives its exit
// code. With no map in B..U it makes the same merge over B, an ordinary merge. T(B), T(H) and a
// refusal's application of a map to the move's parent share one bridge to TypeScript, which stops
// before anything is written.
func Run(ctx context.Context, o Options, stdout io.Writer) (result Result, err error) {
	ctx, stopBridge := tsbridge.With(ctx)
	defer func() {
		if stopErr := stopBridge(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
	co, err := vcs.Detect(ctx, o.Dir)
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
	base, err := mergeBase(ctx, r, o.Base, head, upstream)
	if err != nil {
		return Result{}, err
	}
	if o.Base != "" {
		held, err := r.Run(ctx, nil, "log", "--oneline", "--no-decorate", upstream+".."+base)
		if err != nil {
			return Result{}, err
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: --base %s: these commits of the base, which %s does not hold, are treated as already in %s:\n", gitx.Short(base), target, target)
		for line := range strings.Lines(string(held)) {
			_, _ = fmt.Fprintf(stdout, "  %s\n", refuse.Path(strings.TrimSuffix(line, "\n")))
		}
	}
	if base == upstream {
		_, _ = fmt.Fprintf(stdout, "legion-carry: the branch at %s already holds %s (%s): nothing to carry\n", gitx.Short(head), target, gitx.Short(upstream))
		return Result{}, nil
	}
	moves, err := manifest.Enumerate(ctx, r, base, upstream)
	if err != nil {
		return Result{}, err
	}
	for _, m := range moves {
		result.Moves = append(result.Moves, m.ID)
	}
	if len(moves) == 0 {
		_, _ = fmt.Fprintf(stdout, "legion-carry: no move map in %s..%s: an ordinary merge over %s\n", gitx.Short(base), gitx.Short(upstream), gitx.Short(base))
	} else {
		_, _ = fmt.Fprintf(stdout, "legion-carry: moves in %s..%s, in %s's first-parent order: %s\n", gitx.Short(base), gitx.Short(upstream), target, strings.Join(result.Moves, ", "))
	}

	entries := splitSides{base: transform.SplitEntries{}, branch: transform.SplitEntries{}}
	var patches *transform.PatchCarry
	baseCtx, headCtx := transform.WithSplitEntries(ctx, entries.base), transform.WithSplitEntries(ctx, entries.branch)
	if slices.ContainsFunc(moves, func(m manifest.Loaded) bool { return len(m.Patches) > 0 }) {
		patches = &transform.PatchCarry{}
		baseCtx = transform.WithPatchCarry(baseCtx, patches, false)
		headCtx = transform.WithPatchCarry(headCtx, patches, true)
	}
	baseSide, headSide := base, head
	if len(moves) > 0 {
		if baseSide, err = transform.Compose(baseCtx, r, base+"^{tree}", moves); err != nil {
			return result, baseTransformRefusal(ctx, co, base, head, upstream, target, o, err)
		}
		if headSide, err = transform.Compose(headCtx, r, head+"^{tree}", moves); err != nil {
			var later *transform.PatchLaterMap
			if errors.As(err, &later) {
				return result, patchLaterMapRefusal(ctx, co, base, head, upstream, target, o, later)
			}
			return result, fmt.Errorf("T(H), the branch head %s with the moves applied: %w", gitx.Short(head), err)
		}
	}
	patchedBase := baseSide
	if patches != nil && len(patches.Conflicts) > 0 {
		if baseSide, err = patches.MergeBase(ctx, r, baseSide); err != nil {
			return result, err
		}
	}
	if err := stopBridge(); err != nil {
		return result, err
	}
	merged, err := r.MergeTree(ctx, baseSide, upstream, headSide)
	if err != nil {
		return result, err
	}
	if patches != nil && len(patches.Conflicts) > 0 {
		if merged, err = patches.RestoreConflicts(ctx, r, baseSide, patchedBase, merged); err != nil {
			return result, err
		}
	}
	for _, step := range afterMerge {
		if merged, err = step(ctx, r, moves, entries, merged, stdout); err != nil {
			return result, err
		}
	}

	m := vcs.Merge{Tree: merged.Tree, Head: head, Upstream: upstream, Target: target}
	if patches != nil {
		for _, id := range patches.FormatPending {
			_, _ = fmt.Fprintf(stdout, "legion-carry: FORMATTING PENDING: map %s: bazel_format did not run on your branch's side, which holds a patch conflict; once you resolve the conflict, finish the formatting as tools/moves/README.md, \"Formatting left pending by a patch conflict\", says, before you commit\n", id)
		}
	}
	if merged.Clean {
		if err := co.WriteClean(ctx, m, o.NoCommit); err != nil {
			return result, err
		}
		if o.NoCommit {
			_, _ = fmt.Fprintf(stdout, "legion-carry: CLEAN: the merge of %s (%s) into %s is left for you to commit\nNext: %s\n", target, gitx.Short(upstream), gitx.Short(head), co.Next(vcs.Staged, m))
		} else {
			_, _ = fmt.Fprintf(stdout, "legion-carry: CLEAN: merged %s (%s) into %s, parents %s then %s\nNext: %s\n", target, gitx.Short(upstream), gitx.Short(head), gitx.Short(head), gitx.Short(upstream), co.Next(vcs.Committed, m))
		}
		return result, nil
	}
	m.Stages = merged.Stages
	if err := co.WriteConflict(ctx, m); err != nil {
		return result, err
	}
	result.Conflicted = merged.Conflicted
	result.Exit = 2
	_, _ = fmt.Fprintf(stdout, "legion-carry: CONFLICT: %d path(s) left for you to resolve:\n", len(merged.Conflicted))
	for _, p := range merged.Conflicted {
		_, _ = fmt.Fprintf(stdout, "  %s\n", refuse.Path(p))
	}
	_, _ = fmt.Fprintf(stdout, "Next: %s\n", co.Next(vcs.Conflicted, m))
	return result, nil
}

// baseTransformRefusal identifies a refusal while transforming B as a merge-base problem and
// gives the branch author the carry to the move's parent, P, that clears it: B cannot take a map
// that main took at P, so carrying to P first moves the merge base to a tree the map applies to.
// When P cannot take the map either, no tree the map applies to exists, and only a merge by hand
// carries the branch. A refusal of the map itself (unsupported-kind, go_decl_extract's invalid-map,
// file_split's bad-move-map) is no tree's fault, and is returned as it is, as is a refusal of the
// machine: no Bun on PATH for the specifier pass (no-bun), or no Bazel tool for bazel_format
// (no-bazel-tool).
func baseTransformRefusal(ctx context.Context, co vcs.Checkout, base, head, upstream, target string, o Options, err error) error {
	r := co.Repo()
	var original *refuse.Refusal
	m, mapped := transform.FailedMap(err)
	if !mapped || !errors.As(err, &original) {
		return fmt.Errorf("T(B), the merge base %s with the moves applied: %w", gitx.Short(base), err)
	}
	if original.Kind == "unsupported-kind" || original.Kind == "invalid-map" || original.Kind == "bad-move-map" || original.Kind == "no-bun" || original.Kind == "no-bazel-tool" {
		return original
	}
	parent, parentErr := moveParent(ctx, r, base, upstream, m.ID)
	if parentErr != nil {
		return fmt.Errorf("T(B), the merge base %s with the moves applied: %w", gitx.Short(base), err)
	}
	refusal := *original
	refusal.Reason = fmt.Sprintf("the merge base %s cannot take map %s: %s", gitx.Short(base), m.ID, original.Reason)
	if _, applyErr := transform.Apply(ctx, r, parent+"^{tree}", m); applyErr != nil {
		refusal.Next = fmt.Sprintf("legion-carry cannot carry this branch across map %s, which %s itself does not take: %s", m.ID, gitx.Short(parent), co.Next(vcs.ByHand, vcs.Merge{Head: head, Upstream: upstream, Target: target}))
		return &refusal
	}
	refusal.Next = twoStepCarry(co.Root(), parent, o)
	return &refusal
}

func twoStepCarry(root, parent string, o Options) string {
	carry := "legion-carry -C " + vcs.ShellQuoted(root)
	first := carry
	if o.Base != "" {
		first += " --base " + vcs.ShellQuoted(o.Base)
	}
	second := carry
	if o.Target != "" {
		second += " " + vcs.ShellQuoted(o.Target)
	}
	return first + " " + gitx.Short(parent) + " && " + second
}

func moveParent(ctx context.Context, r *gitx.Repo, base, upstream, mapID string) (string, error) {
	out, err := r.Run(ctx, nil, "rev-list", "--first-parent", "--reverse", base+".."+upstream)
	if err != nil {
		return "", err
	}
	mapPath := manifest.RegistryDir + "/" + mapID + "/manifest.json"
	for commit := range strings.Lines(string(out)) {
		commit = strings.TrimSpace(commit)
		if commit == "" {
			continue
		}
		added, err := r.Run(ctx, nil, "diff-tree", "--diff-merges=first-parent", "--no-commit-id", "--name-only", "--diff-filter=A", "-r", commit, "--", mapPath)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(added)) != "" {
			return r.Commit(ctx, commit+"^")
		}
	}
	return "", fmt.Errorf("no commit in %s..%s adds %s", gitx.Short(base), gitx.Short(upstream), mapPath)
}

// mergeBase is B: the explicit base where one is given, which must be an ancestor of H past which
// H's first-parent history adds at least one commit (a stacked branch whose parent squash-merged
// names the parent's last head it holds), else the one merge base of H and U. A criss-cross
// history's several merge bases are refused: choosing one can silently drop changes.
func mergeBase(ctx context.Context, r *gitx.Repo, explicit, head, upstream string) (string, error) {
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
			return "", &refuse.Refusal{Kind: "base-not-ancestor", Subject: gitx.Short(base), Reason: fmt.Sprintf("--base %s is not in the branch's history (%s)", gitx.Short(base), gitx.Short(head)),
				Next: "name the last commit of the parent branch that this branch holds, by its SHA"}
		}
		own, err := r.Line(ctx, "rev-list", "--first-parent", "--count", base+".."+head)
		if err != nil {
			return "", err
		}
		if own == "0" {
			return "", &refuse.Refusal{Kind: "base-holds-branch", Subject: gitx.Short(base),
				Reason: fmt.Sprintf("--base %s holds every commit of the branch's first-parent history up to %s, so the carry would merge nothing of the branch and drop its work", gitx.Short(base), gitx.Short(head)),
				Next:   "name the last commit of the parent branch that this branch holds, which the branch's own commits follow (`git log --first-parent --oneline` lists them)"}
		}
		return base, nil
	}
	return r.SingleMergeBase(ctx, head, upstream)
}
