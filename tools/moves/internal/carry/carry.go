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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// splitSides is what the steps after the merge read besides the merge: the entries each split of
// T(B) and of T(H) wrote, for the settle rules; the whole shared file each map with a joiner split
// there, for the whole-file merge; U, the target commit; and the native patch recovery inputs.
type splitSides struct {
	base, branch           transform.SplitEntries
	baseJoins, branchJoins transform.SplitJoins
	upstream               string
	patches                *transform.PatchCarry
	patchBase, patchedBase string
}

// afterMerge are the steps run in this order on the one merge-tree result, after the whole-file
// merge of a file_split map whose entry boundaries moved (whole.go) and before anything is
// written: file_split's settle rules (settle.go). Each returns the result to write and may print
// what it changed; a step that settles every conflicted path returns Clean true and no Stages.
var afterMerge = []func(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, sides splitSides, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, error){
	settle,
}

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
	moves, err := manifest.Enumerate(ctx, r, base, upstream, upstream)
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

	sides := splitSides{
		base: transform.SplitEntries{}, branch: transform.SplitEntries{},
		baseJoins: transform.SplitJoins{}, branchJoins: transform.SplitJoins{},
		upstream: upstream,
	}
	var patches *transform.PatchCarry
	baseCtx := transform.WithSplitJoins(transform.WithSplitEntries(ctx, sides.base), sides.baseJoins)
	headCtx := transform.WithSplitJoins(transform.WithSplitEntries(ctx, sides.branch), sides.branchJoins)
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
		sides.patches, sides.patchBase, sides.patchedBase = patches, baseSide, patchedBase
	}
	merged, unsplit, err := mergeWhole(ctx, r, moves, sides, merged, stdout)
	if err != nil {
		return result, err
	}
	for _, step := range afterMerge {
		if merged, err = step(ctx, r, moves, sides, merged, stdout); err != nil {
			return result, err
		}
	}
	// Keep each unresolved patch conflict's native stages at a companion beside its real path.
	var repaired []transform.PatchConflict
	var companions []vcs.Companion
	if patches != nil {
		if merged, companions, err = addCompanions(ctx, co, patches.Unresolved, []string{base, head, upstream, patchedBase, baseSide, headSide}, merged); err != nil {
			return result, err
		}
		for _, c := range patches.Repaired {
			if slices.Contains(merged.Conflicted, c.Path) {
				repaired = append(repaired, c)
			}
		}
	}

	m := vcs.Merge{Tree: merged.Tree, Head: head, Upstream: upstream, Target: target, Companions: companions}
	for _, c := range repaired {
		m.Repaired = append(m.Repaired, c.Path)
	}
	if patches != nil {
		for _, id := range patches.FormatPending {
			_, _ = fmt.Fprintf(stdout, "legion-carry: FORMATTING PENDING: map %s: bazel_format did not run on your branch's side, which holds a patch conflict; once you resolve the conflict, %s\n", id, vcs.FormattingRecovery)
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
	m.Stages, m.Unsplit = merged.Stages, unsplit
	if err := co.WriteConflict(ctx, m); err != nil {
		return result, err
	}
	result.Conflicted = merged.Conflicted
	result.Exit = 2
	for _, c := range repaired {
		_, _ = fmt.Fprintf(stdout, "legion-carry: PATCH REPAIRED: map %s: %s: stage 3 and the target side of the markers hold the target with the patch's change at each patched hunk where the target had your branch's line or already held the patch's change\n", c.MapID, refuse.Path(c.Path))
	}
	for _, c := range companions {
		if c.Settled {
			_, _ = fmt.Fprintf(stdout, "legion-carry: PATCH COMPANION: map %s: %s was settled by a settle rule (see the SETTLED line above), and the companion %s holds the patch's own conflict there to reconcile into the real file: its base (stage 1) is the patch preimage, index stage 2 your branch's input, and index stage 3, in jj the side whose label names the target, the patch postimage\n", c.Map, refuse.Path(c.Real), refuse.Path(c.Path))
		} else {
			_, _ = fmt.Fprintf(stdout, "legion-carry: PATCH COMPANION: map %s: %s keeps its final conflict with the target, and the companion %s holds the patch's own conflict there, with the clean hunks of both: its base (stage 1) is the patch preimage, index stage 2 your branch's input, and index stage 3, in jj the side whose label names the target, the patch postimage\n", c.Map, refuse.Path(c.Real), refuse.Path(c.Path))
		}
	}
	_, _ = fmt.Fprintf(stdout, "legion-carry: CONFLICT: %d path(s) left for you to resolve:\n", len(merged.Conflicted))
	for _, p := range merged.Conflicted {
		_, _ = fmt.Fprintf(stdout, "  %s\n", refuse.Path(p))
	}
	_, _ = fmt.Fprintf(stdout, "Next: %s\n", co.Next(vcs.Conflicted, m))
	return result, nil
}

// companionPrefix begins the name of each companion path: the first .legion-carry-patch-<n> at the
// repository root, n = 0, 1, ..., that nothing holds.
const companionPrefix = ".legion-carry-patch-"

// addCompanions keeps, for each unresolved patch conflict, its native conflict at a companion path
// beside the real path, where merged keeps the final conflict. Each companion takes the first
// companionPrefix name that no entry of trees or of merged's tree, no unmerged path, no index
// entry, no earlier companion and no entry of the work tree, ignored ones included, holds, so it
// overwrites nothing.
func addCompanions(ctx context.Context, co vcs.Checkout, unresolved []transform.PatchConflict, trees []string, merged gitx.MergeResult) (gitx.MergeResult, []vcs.Companion, error) {
	if len(unresolved) == 0 {
		return merged, nil, nil
	}
	r := co.Repo()
	taken, err := takenNames(ctx, r, append(trees, merged.Tree), merged.Stages, unresolved)
	if err != nil {
		return merged, nil, err
	}
	empty, err := r.Line(ctx, "mktree")
	if err != nil {
		return merged, nil, err
	}
	var edits []gitx.Edit
	companions := make([]vcs.Companion, 0, len(unresolved))
	for _, c := range unresolved {
		name, err := companionName(co.Root(), taken)
		if err != nil {
			return merged, nil, err
		}
		entry, stages, err := companionConflict(ctx, r, empty, name, c.Stages)
		if err != nil {
			return merged, nil, err
		}
		if entry != nil {
			edits = append(edits, *entry)
		}
		settled := !slices.Contains(merged.Conflicted, c.Path)
		merged.Stages = append(merged.Stages, stages...)
		merged.Conflicted = append(merged.Conflicted, name)
		companions = append(companions, vcs.Companion{Path: name, Real: c.Path, Map: c.MapID, Settled: settled})
	}
	if merged.Tree, err = r.EditTree(ctx, merged.Tree, edits); err != nil {
		return merged, nil, err
	}
	merged.Clean = false
	return merged, companions, nil
}

// takenNames holds the first path element of each entry of trees, of each unmerged path of stages
// and of the unresolved conflicts, and, where the checkout has an index (git's, or a colocated jj
// workspace's), of each index entry whose name can collide with companionPrefix.
func takenNames(ctx context.Context, r *gitx.Repo, trees []string, stages []gitx.Stage, unresolved []transform.PatchConflict) (map[string]bool, error) {
	taken := map[string]bool{}
	add := func(p string) {
		first, _, _ := strings.Cut(p, "/")
		taken[first] = true
	}
	list := func(args ...string) error {
		out, err := r.Run(ctx, nil, args...)
		if err != nil {
			return err
		}
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p != "" {
				add(p)
			}
		}
		return nil
	}
	listed := map[string]bool{}
	for _, tree := range trees {
		if listed[tree] {
			continue
		}
		listed[tree] = true
		if err := list("ls-tree", "-z", "--name-only", tree); err != nil {
			return nil, err
		}
	}
	if !r.JJ || r.Colocated {
		if err := list("ls-files", "-z", "--", companionPrefix+"*"); err != nil {
			return nil, err
		}
	}
	for _, s := range stages {
		add(s.Path)
	}
	for _, c := range unresolved {
		add(c.Path)
		for _, s := range c.Stages {
			add(s.Path)
		}
	}
	return taken, nil
}

// companionName reserves in taken and returns the first companionPrefix name that taken does not
// hold and that has no entry in the work tree under root: a file, a directory or a symbolic link.
func companionName(root string, taken map[string]bool) (string, error) {
	for n := 0; ; n++ {
		name := companionPrefix + strconv.Itoa(n)
		if taken[name] {
			continue
		}
		_, err := os.Lstat(filepath.Join(root, name))
		if errors.Is(err, fs.ErrNotExist) {
			taken[name] = true
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("look for %s in the work tree: %w", refuse.Path(name), err)
		}
	}
}

// companionConflict is the patch conflict of native, in git apply's numbering (1 the preimage, 2
// your branch's input, 3 the patch postimage), merged at its original path from native's stages
// and placed at path. git merge-tree merges three trees that hold that original path alone, so
// its rename detection pairs it with no other while Git reads its own attributes, not those of
// the associated real path, which may now be a whole shared file. The preimage is the base, the
// postimage takes the target slot and the input the branch slot, each at its own mode, and a side
// the native conflict lacks stays missing. It returns path's entry from that merge, the marker
// file or the side a deletion conflict keeps (none where the merge holds none), and native in
// merge-tree's numbering at path.
func companionConflict(ctx context.Context, r *gitx.Repo, empty, path string, native []gitx.Stage) (*gitx.Edit, []gitx.Stage, error) {
	original := native[0].Path
	// slot is merge-tree's stage for each of git apply's.
	slot := [4]int{1: 1, 2: 3, 3: 2}
	trees := [3]string{empty, empty, empty}
	stages := make([]gitx.Stage, 0, len(native))
	for _, s := range native {
		n := slot[s.Number]
		tree, err := r.EditTree(ctx, empty, []gitx.Edit{{Path: s.Path, Mode: s.Mode, OID: s.OID}})
		if err != nil {
			return nil, nil, err
		}
		trees[n-1] = tree
		stages = append(stages, gitx.Stage{Mode: s.Mode, OID: s.OID, Number: n, Path: path})
	}
	slices.SortFunc(stages, func(a, b gitx.Stage) int { return a.Number - b.Number })
	merged, err := r.MergeTree(ctx, trees[0], trees[1], trees[2])
	if err != nil {
		return nil, nil, err
	}
	entries, err := r.LsTree(ctx, merged.Tree)
	if err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(entries, func(e gitx.Entry) bool { return e.Path == original })
	if i < 0 {
		return nil, stages, nil
	}
	return &gitx.Edit{Path: path, Mode: entries[i].Mode, OID: entries[i].OID}, stages, nil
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
