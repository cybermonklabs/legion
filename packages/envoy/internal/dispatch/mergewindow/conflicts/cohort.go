package conflicts

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
)

type requestPreparation struct {
	ready map[landingKey]chan struct{}
}

func (p requestPreparation) wait(ctx context.Context, base string, questions []Question, batch []int) error {
	for _, i := range batch {
		q := questions[i]
		if ready := p.ready[landingKey{base: base, below: q.Below, head: q.Head}]; ready != nil {
			select {
			case <-ready:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

func (h *handler) prepareRequest(ctx context.Context, r *repository, req Request, prepared []int, wg *sync.WaitGroup) requestPreparation {
	p := requestPreparation{ready: make(map[landingKey]chan struct{})}
	var unstacked, stacked []landingKey
	seen := make(map[landingKey]bool)
	for _, i := range prepared {
		q := req.Questions[i]
		key := landingKey{base: req.Base, below: q.Below, head: q.Head}
		if seen[key] {
			continue
		}
		seen[key] = true
		p.ready[key] = make(chan struct{})
		if q.Below == "" {
			unstacked = append(unstacked, key)
		} else {
			stacked = append(stacked, key)
		}
	}
	start := func(keys []landingKey) {
		wg.Go(func() {
			defer func() {
				for _, key := range keys {
					select {
					case <-p.ready[key]:
					default:
						close(p.ready[key])
					}
				}
			}()
			for cohort := range slices.Chunk(keys, h.parallel) {
				if h.acquire(ctx) != nil {
					return
				}
				func() {
					defer h.release()
					if len(cohort) == 1 {
						r.landOne(ctx, req.FetchToken, cohort[0])
						return
					}
					r.prepareCohort(ctx, req.FetchToken, cohort, func(key landingKey) { close(p.ready[key]) })
				}()
				for _, key := range cohort {
					select {
					case <-p.ready[key]:
					default:
						close(p.ready[key])
					}
				}
			}
		})
	}
	if len(unstacked) > 0 {
		start(unstacked)
	}
	for _, key := range stacked {
		start([]landingKey{key})
	}
	return p
}

func (r *repository) prepareCohort(ctx context.Context, token string, keys []landingKey, ready func(landingKey)) {
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: remote{token: token}, shared: true}
	landed, other, owned := r.landings.claimBatch(keys)
	unfinishedDiffs := make(map[changeDiffKey]*memoFlight[*diffSummary])
	diffs := &exactDiffBatch{g: g, ctx: ctx}
	defer func() {
		diffs.close()
		err := ctx.Err()
		if err == nil {
			err = errors.New("request preparation ended before completing its key")
		}
		for key, flight := range unfinishedDiffs {
			r.changeDiffs.finishFlight(key, flight, nil, err)
		}
		for key, flight := range owned {
			r.landings.finishFlight(key, flight, landing{}, err)
		}
	}()
	for _, key := range keys {
		if _, ok := landed[key]; ok {
			ready(key)
		}
	}

	var missing []landingKey
	for _, key := range keys {
		if _, ok := owned[key]; ok {
			missing = append(missing, key)
		}
	}
	var merged []mergeResult
	if len(missing) > 1 {
		var stdin bytes.Buffer
		for _, key := range missing {
			stdin.WriteString(key.base + " " + key.head + "\n")
		}
		merged, _ = g.mergeTreeFullBatch(ctx, stdin.Bytes())
	}
	for i, key := range missing {
		var value landing
		var err error
		if err = ctx.Err(); err == nil {
			if len(merged) == len(missing) && !merged[i].conflicted {
				value = landing{parent: key.base, tree: merged[i].tree, commit: &landingCommit{}}
			} else {
				var result mergeResult
				result, err = g.merge(ctx, nil, "change", key.base, "priority", key.head)
				if err == nil {
					if result.conflicted {
						value = landing{conflicts: normalNames(result.paths), conflicted: true}
					} else {
						value = landing{parent: key.base, tree: result.tree, commit: &landingCommit{}}
					}
				}
			}
		}
		r.landings.finishFlight(key, owned[key], value, err)
		delete(owned, key)
		if err == nil && !value.conflicted && !value.stale {
			landed[key] = value
		} else {
			ready(key)
		}
	}

	var diffKeys []changeDiffKey
	for _, key := range missing {
		if value, ok := landed[key]; ok {
			diffKeys = append(diffKeys, changeDiffKey{parent: value.parent, tree: value.tree})
		}
	}
	_, diffOther, diffOwned := r.changeDiffs.claimBatch(diffKeys)
	for key, flight := range diffOwned {
		unfinishedDiffs[key] = flight
	}
	batchDiffs := len(diffOwned) > 2
	for _, key := range missing {
		value, ok := landed[key]
		if !ok || value.conflicted || value.stale {
			continue
		}
		diffKey := changeDiffKey{parent: value.parent, tree: value.tree}
		if flight := unfinishedDiffs[diffKey]; flight != nil {
			var entries []diffTreeEntry
			var err error
			if err = ctx.Err(); err == nil {
				if batchDiffs {
					entries, err = diffs.diff(value.parent, value.tree)
				} else {
					entries, err = g.diffTreeRaw(ctx, value.parent, value.tree)
				}
			}
			var summary *diffSummary
			if err == nil {
				summary = summarizeDiff(entries)
			}
			r.changeDiffs.finishFlight(diffKey, flight, summary, err)
			delete(unfinishedDiffs, diffKey)
		}
		if diffOther[diffKey] == nil {
			ready(key)
		}
	}
	diffs.close()
	var waiting sync.WaitGroup
	for _, key := range missing {
		if value, ok := landed[key]; ok && !value.conflicted && !value.stale {
			if flight := diffOther[changeDiffKey{parent: value.parent, tree: value.tree}]; flight != nil {
				waiting.Go(func() {
					select {
					case <-flight.done:
					case <-ctx.Done():
					}
					ready(key)
				})
			}
		}
	}
	for _, key := range keys {
		if flight := other[key]; flight != nil {
			waiting.Go(func() {
				select {
				case <-flight.done:
				case <-ctx.Done():
				}
				ready(key)
			})
		}
	}
	waiting.Wait()
}
