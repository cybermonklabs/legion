package vcs

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
)

// conflictTrees are the three trees jj merges to hold m's conflicts: m.Tree with each conflicted
// path at merge-tree's version of that side, a missing stage a missing file. These are git's own
// versions at the path git put the conflict, which a rename can make a path the base or a side
// never held. In base, each path of forced holds a sentinel blob whose object differs from both
// sides' objects instead: where jj's merge of git's three versions comes out clean on a path git
// conflicted on, a base that differs from both sides makes jj record the conflict (an add/add or
// a modify/delete); an empty base would equal an empty side and lose it.
func conflictTrees(ctx context.Context, r *gitx.Repo, m Merge, forced []string) (base, branch, target string, err error) {
	if base, err = conflictTree(ctx, r, m, mergeTreeBaseStage, forced); err != nil {
		return "", "", "", err
	}
	if branch, err = conflictTree(ctx, r, m, mergeTreeBranchStage, nil); err != nil {
		return "", "", "", err
	}
	if target, err = conflictTree(ctx, r, m, mergeTreeTargetStage, nil); err != nil {
		return "", "", "", err
	}
	return base, branch, target, nil
}

// conflictTree is m.Tree with each conflicted path at its version of stage, and, for the base,
// each path of forced at its sentinel.
func conflictTree(ctx context.Context, r *gitx.Repo, m Merge, stage int, forced []string) (string, error) {
	versions := map[string]*[3]*gitx.Stage{}
	for i := range m.Stages {
		s := &m.Stages[i]
		if s.Number < mergeTreeBaseStage || s.Number > mergeTreeBranchStage {
			return "", invalidMergeTreeStage(s.Number, s.Path)
		}
		if versions[s.Path] == nil {
			versions[s.Path] = &[3]*gitx.Stage{}
		}
		versions[s.Path][s.Number-1] = s
	}
	var edits []gitx.Edit
	for _, p := range m.Paths() {
		switch s := versions[p][stage-1]; {
		case stage == mergeTreeBaseStage && slices.Contains(forced, p):
			oid, err := sentinel(ctx, r, p, versions[p])
			if err != nil {
				return "", err
			}
			edits = append(edits, gitx.Edit{Path: p, Mode: "100644", OID: oid})
		case s != nil:
			edits = append(edits, gitx.Edit{Path: p, Mode: s.Mode, OID: s.OID})
		default:
			edits = append(edits, gitx.Edit{Path: p, Delete: true})
		}
	}
	return r.EditTree(ctx, m.Tree, edits)
}

// sentinel is a blob for p's forced base whose object differs from both sides' objects.
func sentinel(ctx context.Context, r *gitx.Repo, p string, versions *[3]*gitx.Stage) (string, error) {
	for n := 0; ; n++ {
		oid, err := r.HashBlob(ctx, fmt.Appendf(nil, "legion-carry: no common base for %s (%d)\n", p, n))
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(versions[1:], func(s *gitx.Stage) bool { return s != nil && s.OID == oid }) {
			return oid, nil
		}
	}
}
