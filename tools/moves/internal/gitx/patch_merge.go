package gitx

import "context"

func (r *Repo) MergePatch(ctx context.Context, base, patched, input string) (MergeResult, error) {
	merged, err := r.MergeTree(ctx, base, patched, input)
	if err != nil || merged.Clean {
		return merged, err
	}
	edits := make([]Edit, 0, len(merged.Conflicted)+len(merged.Stages))
	for _, p := range merged.Conflicted {
		edits = append(edits, Edit{Path: p, Delete: true})
	}
	for i := range merged.Stages {
		s := &merged.Stages[i]
		switch s.Number {
		case 2:
			s.Number = 3
		case 3:
			s.Number = 2
			edits = append(edits, Edit{Path: s.Path, Mode: s.Mode, OID: s.OID})
		}
	}
	merged.Tree, err = r.EditTree(ctx, merged.Tree, edits)
	return merged, err
}
