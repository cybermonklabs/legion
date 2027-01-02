package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (l *landing) untestedTree(layer MergeLayer) {
	l.b.log().Error("dispatch: merge bot: a merge gave an untested tree",
		"repo", l.s.Repo, "staging", l.s.ID, "group", l.s.Group, "member", layer.Number, "commit", layer.Commit, "tree", layer.Tree, "tested", layer.TestedTree)
}

func (b *Bot) compareMerges(ctx context.Context, repo string) error {
	store, stored := b.Stagings.(LandStore)
	reads, read := b.StagingGitHub.(LandReads)
	if !stored || !read || b.now().Before(b.compareAfter[repo]) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, landUnitBudget)
	defer cancel()
	owed, err := store.UncomparedStagings(ctx, repo)
	last, tried := b.comparedLast[repo], map[string]bool{}
	for _, again := range []bool{false, true} {
		turn := func(commit string) bool {
			if ctx.Err() != nil || last[commit] != again {
				return false
			}
			tried[commit] = true
			return true
		}
		for _, id := range owed {
			err = errors.Join(err, b.compareStaging(ctx, store, reads, repo, id, turn))
		}
	}
	if b.comparedLast == nil {
		b.comparedLast = map[string]map[string]bool{}
	}
	b.comparedLast[repo] = tried
	if err != nil {
		if b.compareAfter == nil {
			b.compareAfter = map[string]time.Time{}
		}
		b.compareAfter[repo] = b.now().Add(MergeCallWait)
	}
	return err
}

func (b *Bot) compareStaging(ctx context.Context, store LandStore, reads LandReads, repo string, id uuid.UUID, turn func(commit string) bool) error {
	s, found, err := b.Stagings.Staging(ctx, repo, id)
	if err != nil || !found {
		return err
	}
	merges, err := store.Merges(ctx, repo, id)
	if err != nil {
		return err
	}
	l := &landing{b: b, store: store, reads: reads, s: s}
	if _, err := l.landingMembers(ctx); err != nil {
		return err
	}
	if err := l.compareTestedTrees(ctx, merges, turn); err != nil {
		return fmt.Errorf("compare the merges of staging %s with the trees that it tested: %w", id, err)
	}
	return nil
}

func (l *landing) compareTestedTrees(ctx context.Context, merges []MergeAction, turn func(commit string) bool) error {
	var failed error
	known := map[string]string{}
	for _, a := range merges {
		for _, layer := range a.Layers {
			if a.givesMerges() && layer.Commit != "" && layer.TestedTree != "" {
				known[layer.Commit] = layer.TestedTree
			}
		}
	}
	moved, prev, chain := false, l.s.BaseSHA, map[string]bool{}
	for _, a := range merges {
		if !a.givesMerges() {
			continue
		}
		layers, compared := slices.Clone(a.Layers), false
		for i := range layers {
			layer := &layers[i]
			if layer.Commit != "" && !chain[layer.Commit] {
				chain[layer.Commit] = true
				moved = moved || layer.Parent != "" && layer.Parent != prev
				prev = layer.Commit
			}
			if layer.Tree == "" || layer.Parent == "" {
				continue
			}
			if layer.TestedTree == "" && known[layer.Commit] != "" {
				layer.TestedTree, compared = known[layer.Commit], true
			}
			if layer.TestedTree != "" || !turn(layer.Commit) {
				continue
			}
			tree, err := l.testedTree(ctx, *layer, moved)
			if err != nil {
				failed = errors.Join(failed, err)
				continue
			}
			layer.TestedTree, compared = tree, true
			known[layer.Commit] = tree
			if layer.Tree != tree {
				l.untestedTree(*layer)
			}
		}
		if compared {
			failed = errors.Join(failed, l.recordTestedTrees(ctx, a.ID, layers))
		}
	}
	return failed
}

func (l *landing) recordTestedTrees(ctx context.Context, id int64, layers []MergeLayer) error {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	return l.store.RecordTestedTrees(ctx, id, layers)
}

func (l *landing) testedTree(ctx context.Context, merged MergeLayer, moved bool) (string, error) {
	at := slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == merged.Number })
	if at < 0 || at >= len(l.s.Commits) {
		return "", fmt.Errorf("the staging holds no commit of #%d", merged.Number)
	}
	if moved || slices.ContainsFunc(l.s.Members[:at], l.left) {
		return l.changeOn(ctx, l.s.Members[at], merged.Parent)
	}
	if at == len(l.s.Members)-1 && l.s.Tree != "" {
		return l.s.Tree, nil
	}
	tested, err := l.reads.Commit(ctx, l.s.Repo, l.s.Commits[at])
	if err == nil && tested.Tree == "" {
		err = fmt.Errorf("the staging's commit of #%d has no tree", merged.Number)
	}
	return tested.Tree, err
}

func (l *landing) changeOn(ctx context.Context, m Member, parent string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, GitMergeLimit)
	defer cancel()
	workflows, err := l.unitChangesWorkflows(ctx, []Member{m})
	if err != nil {
		return "", err
	}
	answer, err := l.gitMerge(ctx, []Member{m}, parent, workflows)
	if err == nil && answer.Conflict != nil {
		err = fmt.Errorf("git does not merge #%d into %s", m.Number, parent)
	}
	return answer.Tree, err
}

func (l *landing) mergesInGit(ctx context.Context, seen evaluated, unit []Member, base string, workflows bool) error {
	top := unit[len(unit)-1]
	branch := seen.snapshot.DefaultBranch
	answer, err := l.gitMerge(ctx, unit, base, workflows)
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
	if _, err := l.verifyLandingBase(ctx, seen, unit); err != nil {
		return err
	}
	return memberLeft(l.leave(ctx, m, m.Head, LeftConflict, strings.Join(answer.Conflict.Files, ", "), nil))
}

// GitMergeLimit bounds one merge that the git worker makes for a landing, well under the minute of
// the merge window's lease: a worker that does not answer leaves the pass time to say so.
const GitMergeLimit = 15 * time.Second

func (l *landing) gitMerge(ctx context.Context, members []Member, base string, workflows bool) (conflicts.StageAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, GitMergeLimit)
	defer cancel()
	access, err := l.b.Tokens.StagingAccess(ctx, l.s.Repo, workflows)
	if err != nil {
		return conflicts.StageAnswer{}, fmt.Errorf("get access to stage #%d: %w", members[0].Number, err)
	}
	req := conflicts.StageRequest{Repo: l.s.Repo, Token: access.Token, Proxy: access.Proxy, Base: base}
	for _, m := range members {
		below := ""
		if m.Lower != 0 {
			lower, found := memberNumber(l.s.Members, m.Lower)
			if !found || lower.Head == "" {
				return conflicts.StageAnswer{}, fmt.Errorf("the staging holds no head of #%d, the layer below #%d", m.Lower, m.Number)
			}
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
