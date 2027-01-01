package conflicts

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
)

func (r *repository) borrowComparison(ctx context.Context) (string, error) {
	r.compMu.Lock()
	if n := len(r.compPool); n > 0 {
		dir := r.compPool[n-1]
		r.compPool = r.compPool[:n-1]
		r.compMu.Unlock()
		return dir, nil
	}
	r.compMu.Unlock()

	if err := os.MkdirAll(r.scratch, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", err
	}
	g := gitRunner{repo: r, dir: dir}
	if err := g.initBare(ctx); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "refs", "heads"), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func (r *repository) returnComparison(dir string) {
	r.compMu.Lock()
	r.compPool = append(r.compPool, dir)
	r.compMu.Unlock()
}

func (r *repository) landOne(ctx context.Context, token string, key landingKey) {
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}
	_, _ = r.land(ctx, g, key.base, key.below, key.head)
}

func (r *repository) judgeBatch(ctx context.Context, token, base string, questions []Question, batchCompare bool, finish func(i int, res judgeResult)) {
	defer r.workedN(ctx, int64(len(questions)))
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		for i := range questions {
			finish(i, judgeResult{err: err})
		}
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}

	toCheck := make([]pendingStep, 0, len(questions))
	for i, q := range questions {
		if err := ctx.Err(); err != nil {
			finish(i, judgeResult{err: err})
			continue
		}
		l, err := r.land(ctx, g, base, q.Below, q.Head)
		if err != nil {
			finish(i, judgeResult{err: err})
			continue
		}
		if l.stale {
			finish(i, judgeResult{err: errStackNotUpToDate})
			continue
		}
		if l.conflicted {
			finish(i, judgeResult{verdict: VerdictChangeConflictsBase, files: l.conflicts})
			continue
		}
		toCheck = append(toCheck, pendingStep{index: i, parent: l.parent, change: l.change})
	}
	if len(toCheck) == 0 {
		return
	}

	needMerge := make([]pendingStep, 0, len(toCheck))
	for _, item := range toCheck {
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		if cd, err := r.changeDiff(ctx, g, item.parent, item.change); err == nil && cd.eligible {
			if ps, err := r.protSummary(ctx, g, item.parent, questions[item.index].Protected); err == nil && canShortCircuitClean(cd, ps) {
				r.shortCircuits.Add(1)
				finish(item.index, judgeResult{verdict: VerdictClean, files: []string{}})
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		needMerge = append(needMerge, item)
	}
	if len(needMerge) == 0 {
		return
	}
	if err := ctx.Err(); err != nil {
		for _, item := range needMerge {
			finish(item.index, judgeResult{err: err})
		}
		return
	}

	var step1Stdin bytes.Buffer
	for _, item := range needMerge {
		step1Stdin.WriteString(item.change)
		step1Stdin.WriteByte(' ')
		step1Stdin.WriteString(questions[item.index].Protected)
		step1Stdin.WriteByte('\n')
	}
	oursList, ok := g.mergeTreeFullBatch(ctx, step1Stdin.Bytes())
	var fallbacks []pendingStep
	if !ok {
		fallbacks = needMerge
	}

	type pendingStep3 struct {
		item   pendingStep
		ours   mergeResult
		before beforeEntry
	}
	var step3Items []pendingStep3
	for i, ours := range oursList {
		item := needMerge[i]
		prot := questions[item.index].Protected
		if !ours.conflicted {
			finish(item.index, judgeResult{verdict: VerdictClean, files: []string{}})
			continue
		}
		if hasMovedAsideSuffix(ours, item.change, prot) {
			fallbacks = append(fallbacks, item)
			continue
		}
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		b, err := r.beforeStep(ctx, g, item.parent, prot)
		if err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		if !b.before.conflicted {
			finish(item.index, judgeResult{verdict: VerdictConflict, files: normalNames(ours.paths)})
			continue
		}
		step3Items = append(step3Items, pendingStep3{item: item, ours: ours, before: b})
	}

	if len(step3Items) > 0 {
		var step3Stdin bytes.Buffer
		for _, s := range step3Items {
			step3Stdin.WriteString(s.item.parent)
			step3Stdin.WriteString(" -- ")
			step3Stdin.WriteString(s.item.change)
			step3Stdin.WriteByte(' ')
			step3Stdin.WriteString(s.before.landed)
			step3Stdin.WriteByte('\n')
		}
		appliedList, step3OK := g.mergeTreeFullBatch(ctx, step3Stdin.Bytes())
		var batched []compareOutcome
		if step3OK && batchCompare {
			var toCompare []step3Compare
			for i, s := range step3Items {
				if !appliedList[i].conflicted {
					toCompare = append(toCompare, step3Compare{parent: s.item.parent, change: s.item.change, ours: s.ours, before: s.before.before, applied: appliedList[i]})
				}
			}
			batched = r.compareAll(ctx, g, toCompare)
		}
		for i, s := range step3Items {
			if !step3OK || appliedList[i].conflicted {
				fallbacks = append(fallbacks, s.item)
				continue
			}
			var o compareOutcome
			if batchCompare {
				o, batched = batched[0], batched[1:]
			} else {
				o.caused, o.err = (&comparison{g: g}).compare(ctx, s.item.parent, s.item.change, s.ours, s.before.before, appliedList[i])
			}
			if o.err == nil && len(o.caused) == 0 {
				finish(s.item.index, judgeResult{verdict: VerdictClean, files: []string{}})
				continue
			}
			fallbacks = append(fallbacks, s.item)
		}
	}

	for _, item := range fallbacks {
		if err := ctx.Err(); err != nil {
			finish(item.index, judgeResult{err: err})
			continue
		}
		v, files, err := g.steps(ctx, item.parent, item.change, questions[item.index].Protected)
		finish(item.index, judgeResult{verdict: v, files: files, err: err})
	}
}

func (r *repository) judgeUnchanged(ctx context.Context, token, base string, q Question) (Verdict, []string, error) {
	defer r.worked(ctx)
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true, unchanged: true}
	if err := g.initBare(ctx); err != nil {
		return "", nil, err
	}
	return g.judge(ctx, base, q)
}
