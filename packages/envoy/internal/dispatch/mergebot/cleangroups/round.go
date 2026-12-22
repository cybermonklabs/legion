package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
)

// solveRound chooses a round among set (Plan, step 3).
func (p *planner) solveRound(set bitset) (bitset, []Part) {
	members := set.members()
	local := make([]int, p.n)
	for li, i := range members {
		local[i] = li
	}
	restrict := func(s bitset) bitset {
		out := newBitset(len(members))
		for _, i := range members {
			if s.has(i) {
				out.set(local[i])
			}
		}
		return out
	}
	prob := problem{adj: make([]bitset, len(members)), anc: make([]bitset, len(members)), class: make([]int, len(members))}
	for li, i := range members {
		prob.adj[li] = restrict(p.adj[i])
		prob.anc[li] = restrict(p.anc[i])
		prob.class[li] = p.cands[i].Priority
	}
	got, parts := solve(prob, limits{exactSize: p.opts.ExactSize, exactNodes: p.opts.ExactNodes, swapSteps: p.opts.SwapSteps})
	chosen := newBitset(p.n)
	for _, li := range got.members() {
		chosen.set(members[li])
	}
	return chosen, parts
}

// roundOne is round 1 as firstRound leaves it.
type roundOne struct {
	set      bitset
	members  []int // in the chain's order
	parts    []Part
	chain    Chain
	moved    []Move
	repaired []int
}

// firstRound chooses round 1 and merges it onto the base as a chain (Plan, steps 3 and 4).
func (p *planner) firstRound(ctx context.Context, pool bitset) (roundOne, error) {
	out := newBitset(p.n)
	moves := map[int]Move{}
	var r roundOne
	for {
		candidates := pool.clone()
		candidates.andNot(out)
		chosen, parts := p.solveRound(candidates)
		chain, members, moved, err := p.check(ctx, p.landingOrder(chosen), moves)
		if err != nil {
			return roundOne{}, err
		}
		if len(moved) == 0 {
			r = roundOne{set: chosen, members: members, parts: parts, chain: chain}
			break
		}
		// What must land after a moved candidate cannot ride round 1 either.
		for _, i := range moved {
			out.set(i)
			out.or(p.desc[i])
		}
	}
	repaired, err := p.repair(ctx, pool, &r)
	if err != nil {
		return roundOne{}, err
	}
	r.repaired = repaired
	for _, i := range repaired {
		delete(moves, p.cands[i].Number)
	}
	if order := p.landingOrder(r.set); !slices.Equal(order, r.members) {
		chain, clean, err := p.build(ctx, order)
		if err != nil {
			return roundOne{}, err
		}
		if clean {
			r.chain, r.members = chain, order
		}
	}
	r.moved = slices.SortedFunc(maps.Values(moves), func(x, y Move) int { return cmp.Compare(x.Number, y.Number) })
	if r.moved == nil {
		r.moved = []Move{}
	}
	return r, nil
}

// check merges order onto the base one member at a time. A member that conflicts with the chain
// so far, or that must land after one that did, is moved: it is left out of the chain and moves
// says why. It answers the chain, its members and the members it moved.
func (p *planner) check(ctx context.Context, order []int, moves map[int]Move) (Chain, []int, []int, error) {
	chain := Chain{Head: p.in.Base, Links: []Link{}}
	in := newBitset(p.n)
	movedNow := newBitset(p.n)
	var members, moved []int
	for _, i := range order {
		c := p.cands[i]
		if waits := p.anc[i].clone(); waits.intersects(movedNow) {
			waits.and(movedNow)
			w := p.sortedNumbers(waits.members())
			moved = append(moved, i)
			movedNow.set(i)
			moves[c.Number] = Move{Number: c.Number, Members: w, Files: []string{},
				Reason: "must land after " + numberList(w) + ", which the chain check moved out of round 1"}
			continue
		}
		m, err := p.chainMerge(ctx, chain.Head, c.Head, p.mergeBase(i, in))
		if err != nil {
			return Chain{}, nil, nil, fmt.Errorf("merge #%d onto round 1's chain: %w", c.Number, err)
		}
		if !m.Clean() {
			met := p.touching(m.Conflicts, members)
			if len(met) == 0 {
				met = members
			}
			numbers := p.sortedNumbers(met)
			moved = append(moved, i)
			movedNow.set(i)
			moves[c.Number] = Move{Number: c.Number, Members: numbers, Files: m.Conflicts,
				Reason: "conflicts in " + fileList(m.Conflicts) + " when merged onto round 1's chain after " + numberList(numbers)}
			continue
		}
		if err := p.extend(ctx, &chain, i, m.Tree); err != nil {
			return Chain{}, nil, nil, err
		}
		in.set(i)
		members = append(members, i)
	}
	return chain, members, moved, nil
}

// build merges order onto the base one member at a time, and answers whether every merge was
// clean.
func (p *planner) build(ctx context.Context, order []int) (Chain, bool, error) {
	chain := Chain{Head: p.in.Base, Links: []Link{}}
	in := newBitset(p.n)
	for _, i := range order {
		m, err := p.chainMerge(ctx, chain.Head, p.cands[i].Head, p.mergeBase(i, in))
		if err != nil {
			return Chain{}, false, fmt.Errorf("merge #%d onto round 1's chain: %w", p.cands[i].Number, err)
		}
		if !m.Clean() {
			return Chain{}, false, nil
		}
		if err := p.extend(ctx, &chain, i, m.Tree); err != nil {
			return Chain{}, false, err
		}
		in.set(i)
	}
	return chain, true, nil
}

// repair adds to round 1, one at a time, the first candidate of pool in tie order that round 1
// left out, whose After are all in round 1, and that merges cleanly onto the chain head, until
// none does, and answers those it added. The chain check's moves and a choice made on pairs leave
// out candidates that merge cleanly onto the chain as it ends.
func (p *planner) repair(ctx context.Context, pool bitset, r *roundOne) ([]int, error) {
	var added []int
	for {
		var tries []int
		for _, i := range pool.members() {
			if !r.set.has(i) && p.anc[i].subsetOf(r.set) {
				tries = append(tries, i)
			}
		}
		merges, err := p.mergeOntoChain(ctx, r.chain.Head, tries, r.set)
		if err != nil {
			return nil, err
		}
		k := slices.IndexFunc(merges, Merge.Clean)
		if k < 0 {
			return added, nil
		}
		i := tries[k]
		if err := p.extend(ctx, &r.chain, i, merges[k].Tree); err != nil {
			return nil, err
		}
		r.set.set(i)
		r.members = append(r.members, i)
		added = append(added, i)
	}
}

// mergeOntoChain merges each of list onto head, a chain that holds in.
func (p *planner) mergeOntoChain(ctx context.Context, head string, list []int, in bitset) ([]Merge, error) {
	out := make([]Merge, len(list))
	err := p.each(ctx, len(list), func(ctx context.Context, k int) error {
		i := list[k]
		m, err := p.chainMerge(ctx, head, p.cands[i].Head, p.mergeBase(i, in))
		if err != nil {
			return fmt.Errorf("merge #%d onto round 1's chain head: %w", p.cands[i].Number, err)
		}
		out[k] = m
		return nil
	})
	return out, err
}

// extend commits tree, i merged onto the chain's head, as the chain's next commit.
func (p *planner) extend(ctx context.Context, chain *Chain, i int, tree string) error {
	c := p.cands[i]
	key := [3]string{chain.Head, tree, c.Head}
	p.mu.Lock()
	commit, ok := p.commits[key]
	p.mu.Unlock()
	if !ok {
		var err error
		if commit, err = p.git.Commit(ctx, chain.Head, tree, c.Number, c.Head); err != nil {
			return fmt.Errorf("commit #%d onto round 1's chain: %w", c.Number, err)
		}
		p.mu.Lock()
		p.commits[key] = commit
		p.mu.Unlock()
	}
	chain.Head, chain.Tree = commit, tree
	chain.Links = append(chain.Links, Link{Number: c.Number, Commit: commit})
	return nil
}

// chainMerge is Git.Merge, kept: the chain check, the repair and the final reads ask many of the
// same merges again.
func (p *planner) chainMerge(ctx context.Context, onto, head, mergeBase string) (Merge, error) {
	key := [3]string{onto, head, mergeBase}
	p.mu.Lock()
	m, ok := p.merges[key]
	p.mu.Unlock()
	if ok {
		return m, nil
	}
	m, err := p.git.Merge(ctx, onto, head, mergeBase)
	if err != nil {
		return Merge{}, err
	}
	p.mu.Lock()
	p.merges[key] = m
	p.mu.Unlock()
	return m, nil
}

// laterStatus is where i, a candidate of a later round, stands, given onHead, i merged onto round
// 1's chain head, nil for a layer whose layer below is not in round 1.
func (p *planner) laterStatus(i, round int, inFirst bitset, onHead *Merge) Status {
	c := p.cands[i]
	if onHead != nil && !onHead.Clean() {
		met := p.adj[i].clone()
		met.and(inFirst)
		for _, j := range p.touching(onHead.Conflicts, inFirst.members()) {
			met.set(j)
		}
		if met.empty() {
			met = inFirst.clone()
		}
		members := p.sortedNumbers(met.members())
		return Status{Number: c.Number, Round: round, Class: ClassRound1Conflict, Do: DoMergeChainHead, Members: members, Files: onHead.Conflicts,
			Reason: "conflicts with round 1 (" + numberList(members) + ") in " + fileList(onHead.Conflicts) + ": merge round 1's chain head"}
	}
	waits := p.anc[i].clone()
	waits.andNot(inFirst)
	w := p.sortedNumbers(waits.members())
	reason := "must land after " + numberList(w) + ", which rides a later round"
	if onHead != nil {
		reason = "merges cleanly onto round 1's chain head and must land after " + numberList(w)
	}
	return Status{Number: c.Number, Round: round, Class: ClassWaits, Do: DoWait, Members: w, Files: []string{}, Reason: reason}
}

// touching is the candidates of among whose changed paths hold one of files, else those that
// change a file in the directory of one of files, else none.
func (p *planner) touching(files []string, among []int) []int {
	match := func(test func(string) bool) []int {
		var out []int
		for _, j := range among {
			if slices.ContainsFunc(p.paths[j], test) {
				out = append(out, j)
			}
		}
		return out
	}
	if out := match(func(f string) bool { return slices.Contains(files, f) }); len(out) > 0 {
		return out
	}
	dirs := map[string]bool{}
	for _, f := range files {
		dirs[path.Dir(f)] = true
	}
	return match(func(f string) bool { return dirs[path.Dir(f)] })
}

func (p *planner) numbers(indexes []int) []int {
	out := make([]int, len(indexes))
	for k, i := range indexes {
		out[k] = p.cands[i].Number
	}
	return out
}

func (p *planner) sortedNumbers(indexes []int) []int {
	out := p.numbers(indexes)
	slices.Sort(out)
	return out
}
