package mergebot

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
		for _, layer := range layers {
			if differs(layer) && (!known || l.memberLeftBefore(layer.Number)) {
				known, owed = true, append(owed, layer.Number)
				l.untestedTree(layer.Number, layer.Commit, layer.Tree, layer.TestedTree)
			}
		}
		if err == nil {
			err = l.store.RecordTestedTrees(ctx, a.ID, layers, owed)
		}
		if err != nil {
			l.b.log().Warn("dispatch: merge bot: a merge is not compared with the tree that its staging tested", "repo", l.s.Repo, "staging", l.s.ID, "merge", a.ID, "error", err)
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
		tree, err := l.testedTree(ctx, at, layers[i])
		if err != nil {
			return nil, err
		}
		layers[i].TestedTree = tree
	}
	return layers, nil
}

func (l *landing) memberLeftBefore(number int) bool {
	at := slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == number })
	return at > 0 && slices.ContainsFunc(l.s.Members[:at], l.left)
}

func (l *landing) testedTree(ctx context.Context, at int, merged MergeLayer) (string, error) {
	if l.memberLeftBefore(merged.Number) {
		return l.changeOn(ctx, l.s.Members[at], merged.Parent)
	}
	if at == len(l.s.Members)-1 && l.s.Tree != "" {
		return l.s.Tree, nil
	}
	tested, err := l.reads.Commit(ctx, l.s.Repo, l.s.Commits[at])
	return tested.Tree, err
}

func (l *landing) changeOn(ctx context.Context, m Member, parent string) (string, error) {
	access, ok := l.b.membersAccess(ctx, l.s.Repo, []Member{m})
	if !ok {
		return "", fmt.Errorf("the merge bot has no access to stage #%d", m.Number)
	}
	below := ""
	if lower, stacked := memberNumber(l.s.Members, m.Lower); m.Lower != 0 && stacked {
		below = lower.Head
	}
	answer, err := l.b.Builder.Stage(ctx, conflicts.StageRequest{Repo: l.s.Repo, Token: access.Token, Proxy: access.Proxy, Base: parent,
		Members: []conflicts.StageMember{{Number: m.Number, Head: m.Head, Below: below}}})
	if err == nil && answer.Tree == "" {
		err = fmt.Errorf("git does not merge #%d into %s", m.Number, parent)
	}
	return answer.Tree, err
}
