package transform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// PatchCarry tracks native head patch conflicts separately from the valid trees Compose
// passes to later transformers. Use the same state first on the base, then on the head.
// Its base-side trace detects later maps that change a path only on that side. FormatPending
// lists, in order, the maps whose bazel_format the head skipped because it held a conflict.
// RestoreConflicts sorts the conflicts at paths the final merge left conflicted: Repaired
// lists those whose stage 3 the agreeing-hunk repair gave the patch's change, and Unresolved
// those it could not resolve, each with its native stages for a companion path.
type PatchCarry struct {
	Conflicts            []PatchConflict
	FormatPending        []string
	Repaired, Unresolved []PatchConflict
	changes              map[string][]string
	preimages            map[patchPreimageKey][]patchPreimage
}

// PatchConflict is a native apply conflict at Git's destination path, attributed to its map.
// Stages retain git apply's blobs and numbering: 1 preimage, 2 input, 3 patch postimage.
type PatchConflict struct {
	MapID, Path  string
	Stages       []gitx.Stage
	base, origin string
}

type patchCarryKey struct{}
type patchSide struct {
	state *PatchCarry
	head  bool
}

// Registry pins the complete manifest and its patch files. The declared base is explicit in
// the key too; this cache belongs to one carry, never to another command or repository.
type patchPreimageKey struct{ registry, base string }

type patchPreimage struct {
	tree, patched, carriedBase string
	data                       []byte
}

// WithPatchCarry records the base trace, or permits and records head patch conflicts.
// Other callers remain strict and fail on every patch conflict.
func WithPatchCarry(ctx context.Context, state *PatchCarry, head bool) context.Context {
	return context.WithValue(ctx, patchCarryKey{}, patchSide{state: state, head: head})
}

// headFormatPending reports whether map id's bazel_format waits on the carried head, which holds
// a native patch conflict of this map or an earlier one, and records that it waits.
func headFormatPending(ctx context.Context, id string) bool {
	side, _ := ctx.Value(patchCarryKey{}).(patchSide)
	if side.state == nil || !side.head || len(side.state.Conflicts) == 0 {
		return false
	}
	side.state.FormatPending = append(side.state.FormatPending, id)
	return true
}

func applyPatches(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	side, _ := ctx.Value(patchCarryKey{}).(patchSide)
	preimages, err := patchPreimages(ctx, r, m, side.state)
	if err != nil {
		return "", err
	}
	for i := range preimages {
		preimage := &preimages[i]
		if side.state != nil && !side.head {
			preimage.carriedBase = tree
		}
		p := m.Patches[i]
		// Validate in application order, caching only completed declared-base results.
		// A later invalid patch must not mask an earlier base-side application failure.
		if preimage.patched == "" {
			data, err := r.Blob(ctx, m.Registry+":"+p)
			if err != nil {
				return "", err
			}
			declared, err := r.ApplyPatch(ctx, preimage.tree, data)
			if err != nil || !declared.Clean {
				reason := fmt.Sprintf("the patch does not apply cleanly to its declared kind-transformed patches_base: %v", err)
				if err == nil {
					reason = "the patch does not apply cleanly to its declared kind-transformed patches_base: it conflicts at " + refuse.Paths(declared.Conflicted)
				}
				return "", &refuse.Refusal{Kind: "bad-move-map", Subject: m.ID + "/" + p,
					Reason: reason,
					Next:   "recreate the patch with git diff --full-index against the kind-transformed patches_base"}
			}
			preimage.data, preimage.patched = data, declared.Tree
			if i+1 < len(preimages) {
				preimages[i+1].tree = declared.Tree
			}
		}
		applied := gitx.MergeResult{Tree: preimage.patched, Clean: true}
		merged := false
		if tree != preimage.tree {
			applied, err = r.ApplyPatch(ctx, tree, preimage.data)
			var rejected *gitx.PatchApplyFailure
			if side.head && errors.As(err, &rejected) {
				deleted, diffErr := r.Run(ctx, nil, "diff-tree", "-r", "--no-renames", "--name-only", "--diff-filter=D", "-z", preimage.tree, preimage.patched)
				if diffErr != nil {
					return "", diffErr
				}
				if len(deleted) > 0 {
					applied, err = r.MergePatch(ctx, preimage.tree, preimage.patched, tree)
					merged = true
				}
			}
			if err != nil {
				return "", &refuse.Refusal{Kind: "patch-failed", Subject: m.ID + "/" + p,
					Reason: err.Error(), Next: "fix the patch or carry to the move's parent first, then retry"}
			}
		}
		var renames [][2]string
		if side.state != nil && side.head && (len(preimages) > 1 || !applied.Clean) {
			// Follow the path transitions of the Git command that applied the patch, within
			// this map; the later-map refusal still applies only to later maps.
			renames, err = patchRenames(ctx, r, preimage, merged)
			if err != nil {
				return "", &refuse.Refusal{Kind: "bad-move-map", Subject: m.ID + "/" + p, Reason: err.Error(),
					Next: "recreate the patch with git diff --full-index against the kind-transformed patches_base"}
			}
			for k := range side.state.Conflicts {
				c := &side.state.Conflicts[k]
				if c.MapID != m.ID {
					continue
				}
				for _, rename := range renames {
					if c.Path == rename[0] {
						c.Path = rename[1]
						break
					}
				}
			}
		}
		if !applied.Clean {
			if side.state == nil || !side.head {
				return "", &refuse.Refusal{Kind: "patch-conflict", Subject: m.ID + "/" + p,
					Reason: "the patch conflicts at " + refuse.Paths(applied.Conflicted),
					Next:   "create a patch that applies cleanly to the kind-transformed base"}
			}
			for _, path := range applied.Conflicted {
				k := slices.IndexFunc(side.state.Conflicts, func(c PatchConflict) bool { return c.Path == path })
				// Preserve another map's attribution for the later-map refusal.
				if k >= 0 && side.state.Conflicts[k].MapID != m.ID {
					continue
				}
				origin := path
				for _, rename := range renames {
					if rename[1] == path {
						origin = rename[0]
						break
					}
				}
				conflict := PatchConflict{MapID: m.ID, Path: path, origin: origin, base: preimage.carriedBase}
				for _, stage := range applied.Stages {
					if stage.Path == path {
						conflict.Stages = append(conflict.Stages, stage)
					}
				}
				// A later native conflict in this map supersedes its earlier preimage and
				// stages, even if the ordered patches have no net change at this line.
				if k >= 0 {
					side.state.Conflicts[k] = conflict
				} else {
					side.state.Conflicts = append(side.state.Conflicts, conflict)
				}
			}
		}
		tree = applied.Tree
	}
	return tree, nil
}

// patchRenames lists the renames, source then destination, that applied a validated patch. git
// apply follows the renames the patch declares, at any similarity. Git's tree merge, which
// stages a head deletion conflict, detects renames as diff-tree -M does.
func patchRenames(ctx context.Context, r *gitx.Repo, preimage *patchPreimage, merged bool) ([][2]string, error) {
	if !merged {
		return gitx.PatchRenames(preimage.data)
	}
	out, err := r.Run(ctx, nil, "diff-tree", "-r", "-M", "--diff-filter=R", "--name-status", "-z", preimage.tree, preimage.patched)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	names := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(names)%3 != 0 {
		return nil, fmt.Errorf("git diff-tree printed an invalid rename list: %+q", out)
	}
	renames := make([][2]string, 0, len(names)/3)
	for j := 0; j < len(names); j += 3 {
		renames = append(renames, [2]string{names[j+1], names[j+2]})
	}
	return renames, nil
}

func patchPreimages(ctx context.Context, r *gitx.Repo, m manifest.Manifest, state *PatchCarry) ([]patchPreimage, error) {
	key := patchPreimageKey{registry: m.Registry, base: m.PatchesBase}
	if state != nil {
		if cached, ok := state.preimages[key]; ok {
			return cached, nil
		}
	}
	// Full-index preimages may be kind-generated blobs that no commit holds. Generate
	// them even for strict one-off Apply calls. Record neither this transform's split entries
	// nor its split joins: the patches base's shared file is not the merge base's.
	seed, err := applyKind(WithSplitJoins(WithSplitEntries(ctx, nil), nil), r, m.PatchesBase+"^{tree}", m)
	if err != nil {
		return nil, &refuse.Refusal{Kind: "bad-move-map", Subject: m.ID,
			Reason: fmt.Sprintf("patches_base %s cannot take the kind transform: %v", m.PatchesBase, err),
			Next:   "fix patches_base or the map, then create the diffs against its kind-transformed tree"}
	}
	preimages := make([]patchPreimage, len(m.Patches))
	preimages[0].tree = seed
	if state != nil {
		if state.preimages == nil {
			state.preimages = map[patchPreimageKey][]patchPreimage{}
		}
		state.preimages[key] = preimages
	}
	return preimages, nil
}

// PatchLaterMap identifies a conflict that a later map changes on either side. The carry
// supplies checkout-specific recovery; transforms still write only Git objects.
type PatchLaterMap struct {
	Path, Earlier, Later string
}

func (e *PatchLaterMap) Error() string {
	return fmt.Sprintf("patch conflict at %s from map %s is changed by later map %s", refuse.Path(e.Path), e.Earlier, e.Later)
}

func checkLaterPatchMap(ctx context.Context, r *gitx.Repo, before, after, id string) error {
	side, _ := ctx.Value(patchCarryKey{}).(patchSide)
	if side.state == nil {
		return nil
	}
	var changed []string
	if after != "" {
		var err error
		changed, err = r.DiffPaths(ctx, before, after)
		if err != nil {
			return err
		}
	}
	if !side.head {
		if after != "" {
			if side.state.changes == nil {
				side.state.changes = map[string][]string{}
			}
			side.state.changes[id] = changed
		}
		return nil
	}
	for _, c := range side.state.Conflicts {
		if c.MapID != id && (slices.Contains(changed, c.Path) || slices.Contains(side.state.changes[id], c.Path)) {
			return &PatchLaterMap{Path: c.Path, Earlier: c.MapID, Later: id}
		}
	}
	return nil
}

// MergeBase replaces only a conflicted path's patched ancestor with the base side's entry
// immediately before its latest native patch conflict. Merging the final target against this
// ancestor and the marker-free head probe preserves both the patch conflict and independent
// edits, including main's intervening edits when B is older than patches_base.
func (p *PatchCarry) MergeBase(ctx context.Context, r *gitx.Repo, tree string) (string, error) {
	var edits []gitx.Edit
	for _, c := range p.Conflicts {
		edit, err := patchEntry(ctx, r, c.base, c.origin)
		if err != nil {
			return "", err
		}
		edit.Path = c.Path
		// If the carried base predates this path, Git's full-index stage supplies its ancestor.
		if edit.Delete {
			for _, s := range c.Stages {
				if s.Number == 1 {
					edit = gitx.Edit{Path: c.Path, Mode: s.Mode, OID: s.OID}
				}
			}
		}
		edits = append(edits, edit)
	}
	return r.EditTree(ctx, tree, edits)
}

// RestoreConflicts replays the patch delta at native head-conflict paths. A clean final
// result can agree with the marker-free head probe without containing the patch change.
// An already-conflicted path can also lose the patch choice where U agrees with the probe.
// Native file and tree merges retain independent target edits and recreate the conflict.
// At each path the final merge left conflicted, it records whether the agreeing-hunk repair
// repaired the path (p.Repaired), kept the merge's own stages, or left it unresolved
// (p.Unresolved), so the carry keeps the native patch conflict beside it.
func (p *PatchCarry) RestoreConflicts(ctx context.Context, r *gitx.Repo, base, patched string, merged gitx.MergeResult) (gitx.MergeResult, error) {
	var ancestors, postimages []gitx.Edit
	for _, c := range p.Conflicts {
		if slices.Contains(merged.Conflicted, c.Path) {
			var repair patchRepair
			var err error
			merged, repair, err = restorePatchContentConflict(ctx, r, base, patched, c.Path, merged)
			if err != nil {
				return gitx.MergeResult{}, err
			}
			switch repair {
			case patchRepaired:
				p.Repaired = append(p.Repaired, c)
			case patchUnresolved:
				p.Unresolved = append(p.Unresolved, c)
			}
			continue
		}
		ancestor, err := patchEntry(ctx, r, base, c.Path)
		if err != nil {
			return gitx.MergeResult{}, err
		}
		postimage, err := patchEntry(ctx, r, patched, c.Path)
		if err != nil {
			return gitx.MergeResult{}, err
		}
		ancestors = append(ancestors, ancestor)
		postimages = append(postimages, postimage)
	}
	if len(ancestors) == 0 {
		return merged, nil
	}
	baseTree, err := r.EditTree(ctx, merged.Tree, ancestors)
	if err != nil {
		return gitx.MergeResult{}, err
	}
	patchTree, err := r.EditTree(ctx, merged.Tree, postimages)
	if err != nil {
		return gitx.MergeResult{}, err
	}
	replayed, err := r.MergeTree(ctx, baseTree, patchTree, merged.Tree)
	if err != nil {
		return gitx.MergeResult{}, err
	}
	merged.Tree = replayed.Tree
	merged.Clean = merged.Clean && replayed.Clean
	merged.Conflicted = append(merged.Conflicted, replayed.Conflicted...)
	merged.Stages = append(merged.Stages, replayed.Stages...)
	return merged, nil
}

// patchRepair is what the agreeing-hunk repair did at a path the final merge left conflicted.
type patchRepair int

const (
	// patchUnresolved: a precondition failed, a merge of the repair conflicted or failed, or
	// the regenerated path is not conflicted, so the merge is unchanged.
	patchUnresolved patchRepair = iota
	// patchKept: the repair's second merge is clean and leaves U unchanged, so the merge's own
	// stages hold every choice.
	patchKept
	// patchRepaired: stage 3 is now U with the patch's change.
	patchRepaired
)

// restorePatchContentConflict carries only the patch's conflicting choices from the head
// probe H onto U, and only when that unbiased merge is clean: in each zone where the
// intermediate takes the patch, U equals H or U equals the intermediate. The favored
// intermediate is never staged; merge-tree regenerates the path from the ancestor, new
// target and branch.
func restorePatchContentConflict(ctx context.Context, r *gitx.Repo, base, patched, path string, merged gitx.MergeResult) (gitx.MergeResult, patchRepair, error) {
	var sides [3]gitx.Stage
	for _, s := range merged.Stages {
		if s.Path == path {
			sides[s.Number-1] = s
		}
	}
	for _, s := range sides {
		if s.Mode != sides[0].Mode || (s.Mode != "100644" && s.Mode != "100755") {
			return merged, patchUnresolved, nil
		}
	}
	ancestor, err := patchEntry(ctx, r, base, path)
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	postimage, err := patchEntry(ctx, r, patched, path)
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	for _, e := range []gitx.Edit{ancestor, postimage} {
		if e.Mode != sides[0].Mode {
			return merged, patchUnresolved, nil
		}
	}
	if sides[0].OID != ancestor.OID {
		return merged, patchUnresolved, nil
	}
	// merge-tree's ll_merge reads the default attribute stack, not an input tree.
	// The same Repo and no --source give check-attr that same directory and environment.
	// check-attr takes literal pathnames, not pathspecs; only an unspecified merge is safe.
	attr, err := r.Run(ctx, nil, "check-attr", "-z", "merge", "--", path)
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	if string(attr) != path+"\x00merge\x00unspecified\x00" {
		return merged, patchUnresolved, nil
	}
	target, branch := sides[1], sides[2]
	intermediate, err := r.MergeFile(ctx, branch.OID, ancestor.OID, postimage.OID, "--theirs")
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	if intermediate == "" {
		return merged, patchUnresolved, nil
	}
	targetOID, err := r.MergeFile(ctx, target.OID, branch.OID, intermediate, "")
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	if targetOID == "" {
		return merged, patchUnresolved, nil
	}
	if targetOID == target.OID {
		return merged, patchKept, nil
	}
	var trees [3]string
	for i, edit := range []gitx.Edit{
		ancestor,
		{Path: path, Mode: target.Mode, OID: targetOID},
		{Path: path, Mode: branch.Mode, OID: branch.OID},
	} {
		trees[i], err = r.EditTree(ctx, merged.Tree, []gitx.Edit{edit})
		if err != nil {
			return gitx.MergeResult{}, patchUnresolved, err
		}
	}
	replayed, err := r.MergeTree(ctx, trees[0], trees[1], trees[2])
	if err != nil {
		return gitx.MergeResult{}, patchUnresolved, err
	}
	if !slices.Contains(replayed.Conflicted, path) {
		return merged, patchUnresolved, nil
	}
	// merge-tree groups stages by path. Replace this group in place, preserving every
	// other path and the original order of the conflict-path list.
	first := slices.IndexFunc(merged.Stages, func(s gitx.Stage) bool { return s.Path == path })
	last := first
	for last < len(merged.Stages) && merged.Stages[last].Path == path {
		last++
	}
	merged.Tree = replayed.Tree
	merged.Stages = slices.Replace(merged.Stages, first, last, replayed.Stages...)
	return merged, patchRepaired, nil
}

func patchEntry(ctx context.Context, r *gitx.Repo, tree, path string) (gitx.Edit, error) {
	entry, err := r.Run(ctx, nil, "ls-tree", "-z", tree, "--", ":(literal)"+path)
	if err != nil {
		return gitx.Edit{}, err
	}
	edit := gitx.Edit{Path: path, Delete: true}
	if meta, _, found := strings.Cut(string(entry), "\t"); found {
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return gitx.Edit{}, fmt.Errorf("git ls-tree printed no entry for %s: %+q", refuse.Path(path), entry)
		}
		if fields[1] != "tree" {
			edit = gitx.Edit{Path: path, Mode: fields[0], OID: fields[2]}
		}
	}
	return edit, nil
}
