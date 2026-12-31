package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (l *landing) untestedTree(number int, commit, tree, tested string) {
	l.b.log().Error("dispatch: merge bot: a merge gave an untested tree",
		"repo", l.s.Repo, "staging", l.s.ID, "number", number, "commit", commit, "tree", tree, "tested", tested)
}

func (l *landing) compareTestedTrees(ctx context.Context, merges []MergeAction) bool {
	compared := true
	differs := func(layer MergeLayer) bool { return layer.TestedTree != "" && layer.Tree != layer.TestedTree }
	known := slices.ContainsFunc(merges, func(a MergeAction) bool { return slices.ContainsFunc(a.Layers, differs) })
	for _, a := range merges {
		if a.ConfirmedAt.IsZero() || !slices.ContainsFunc(a.Layers, func(layer MergeLayer) bool { return layer.TestedTree == "" }) {
			continue
		}
		layers, err := l.withTestedTrees(ctx, a.Layers)
		owed := []int{}
		for i, layer := range layers {
			if a.Layers[i].TestedTree == "" && differs(layer) && (!known || l.memberLeftBefore(layer.Number)) {
				known, owed = true, append(owed, layer.Number)
				l.untestedTree(layer.Number, layer.Commit, layer.Tree, layer.TestedTree)
			}
		}
		if err = errors.Join(err, l.store.RecordTestedTrees(ctx, a.ID, layers, owed)); err != nil {
			compared = false
			l.b.log().Warn("dispatch: merge bot: a merge is not compared with the tree that its staging tested", "repo", l.s.Repo, "staging", l.s.ID, "merge", a.ID, "error", err)
		}
	}
	return compared
}

func (l *landing) withTestedTrees(ctx context.Context, merged []MergeLayer) ([]MergeLayer, error) {
	layers := slices.Clone(merged)
	var unread []error
	for i := range layers {
		if layers[i].TestedTree != "" {
			continue
		}
		at := slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == layers[i].Number })
		if at < 0 || at >= len(l.s.Commits) {
			unread = append(unread, fmt.Errorf("the staging holds no commit of #%d", layers[i].Number))
			continue
		}
		tree, err := l.testedTree(ctx, at, layers[i])
		if err != nil {
			unread = append(unread, err)
		}
		layers[i].TestedTree = tree
	}
	return layers, errors.Join(unread...)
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
	answer, err := l.gitMerge(ctx, []Member{m}, parent)
	if err == nil && answer.Conflict != nil {
		err = fmt.Errorf("git does not merge #%d into %s", m.Number, parent)
	}
	return answer.Tree, err
}

func (l *landing) mergesInGit(ctx context.Context, unit []Member, base, branch string) error {
	top := unit[len(unit)-1]
	answer, err := l.gitMerge(ctx, unit, base)
	if err != nil {
		return memberWait(top, fmt.Sprintf("git has not merged the tested head of #%d into %s", top.Number, branch), err)
	}
	if answer.Conflict == nil {
		return nil
	}
	m, found := memberNumber(unit, answer.Conflict.Number)
	if !found {
		return fmt.Errorf("git names a conflict of #%d, which is not in the unit of #%d", answer.Conflict.Number, top.Number)
	}
	return memberLeft(l.leave(ctx, m, m.Head, LeftConflict, strings.Join(answer.Conflict.Files, ", "), nil))
}

func (l *landing) gitMerge(ctx context.Context, members []Member, base string) (conflicts.StageAnswer, error) {
	access, ok := l.b.membersAccess(ctx, l.s.Repo, members)
	if !ok {
		return conflicts.StageAnswer{}, fmt.Errorf("the merge bot has no access to stage #%d", members[0].Number)
	}
	req := conflicts.StageRequest{Repo: l.s.Repo, Token: access.Token, Proxy: access.Proxy, Base: base}
	for _, m := range members {
		below := ""
		if lower, stacked := memberNumber(l.s.Members, m.Lower); m.Lower != 0 && stacked {
			below = lower.Head
		}
		req.Members = append(req.Members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	answer, err := l.b.Builder.Stage(ctx, req)
	if err == nil && answer.Conflict == nil && answer.Tree == "" {
		err = fmt.Errorf("git gives no tree of #%d on %s", members[len(members)-1].Number, base)
	}
	return answer, err
}
