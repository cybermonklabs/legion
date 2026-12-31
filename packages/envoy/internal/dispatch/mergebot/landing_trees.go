package mergebot

import (
	"context"
	"fmt"
	"slices"
)

func (l *landing) untestedTree(number int, commit, tree, tested string) {
	l.b.log().Error("dispatch: merge bot: a merge gave an untested tree",
		"repo", l.s.Repo, "staging", l.s.ID, "number", number, "commit", commit, "tree", tree, "tested", tested)
}

func (l *landing) compareTestedTrees(ctx context.Context, merges []MergeAction) {
	differs := func(layer MergeLayer) bool { return layer.TestedTree != "" && layer.Tree != layer.TestedTree }
	known := slices.ContainsFunc(merges, func(a MergeAction) bool { return slices.ContainsFunc(a.Layers, differs) })
	for _, a := range merges {
		if a.ConfirmedAt.IsZero() || !slices.ContainsFunc(a.Layers, func(layer MergeLayer) bool { return layer.TestedTree == "" }) {
			continue
		}
		layers, err := l.withTestedTrees(ctx, a.Layers)
		owed := []int{}
		if i := slices.IndexFunc(layers, differs); err == nil && i >= 0 && !known {
			known, owed = true, []int{layers[i].Number}
			l.untestedTree(layers[i].Number, layers[i].Commit, layers[i].Tree, layers[i].TestedTree)
		}
		if err == nil {
			err = l.store.RecordTestedTrees(ctx, a.ID, layers, owed)
		}
		if err != nil {
			l.b.log().Warn("dispatch: merge bot: a merge is not compared with the tree that its staging tested", "repo", l.s.Repo, "staging", l.s.ID, "merge", a.ID, "error", err)
			return
		}
	}
}

func (l *landing) withTestedTrees(ctx context.Context, merged []MergeLayer) ([]MergeLayer, error) {
	layers := slices.Clone(merged)
	for i := range layers {
		at := slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == layers[i].Number })
		if at < 0 || at >= len(l.s.Commits) {
			return nil, fmt.Errorf("the staging holds no commit of #%d", layers[i].Number)
		}
		tested, err := l.reads.Commit(ctx, l.s.Repo, l.s.Commits[at])
		if err != nil {
			return nil, err
		}
		layers[i].TestedTree = tested.Tree
	}
	return layers, nil
}
