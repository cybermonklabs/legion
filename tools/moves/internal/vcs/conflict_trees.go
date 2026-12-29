package vcs

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
)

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
