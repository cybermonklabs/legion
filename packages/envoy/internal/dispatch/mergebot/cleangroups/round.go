package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// solveRound chooses a round among set (Plan, step 3).
func (p *planner) solveRound(set, required bitset) (bitset, []Part) {
	members := set.members()
	prob := problem{adj: make([]bitset, len(members)), anc: make([]bitset, len(members))}
	if !required.empty() {
		prob.required = required.restrict(members)
	}
	for li, i := range members {
		prob.adj[li] = p.adj[i].restrict(members)
		prob.anc[li] = p.anc[i].restrict(members)
	}
	got, parts := solve(prob, limits{exactNodes: p.opts.ExactNodes, swapSteps: p.opts.SwapSteps})
	chosen := newBitset(p.n)
	for _, li := range got.members() {
		chosen.set(members[li])
	}
	return chosen, parts
}

func (p *planner) roundOneRequirements(pool bitset) (bitset, []int) {
	required := newBitset(p.n)
	var unmet []int
	for i, c := range p.cands {
		if c.Required {
			if pool.has(i) {
				required.set(i)
				required.or(p.anc[i])
			} else {
				unmet = append(unmet, c.Number)
			}
		}
	}
	return required, unmet
}

func (p *planner) roundTwoRequirements(rest bitset, moved []Move) bitset {
	if len(moved) == 0 || rest.empty() {
		return nil
	}
	promoted := newBitset(p.n)
	for _, m := range moved {
		promoted.set(p.index[m.Number])
	}
	promoted.and(rest)
	required, try := newBitset(p.n), newBitset(p.n)
	for _, i := range promoted.members() {
		copy(try, p.anc[i])
		try.and(rest)
		try.set(i)
		try.or(required)
		if independent(p.adj, try) {
			required, try = try, required
		}
	}
	return required
}

func (p *planner) approximation(parts []Part) string {
	var reasons []string
	for _, part := range parts {
		if part.Method == MethodApproximate {
			reasons = append(reasons, fmt.Sprintf("a part of %d candidates exhausted the exact search's budget of %d nodes", part.Candidates, p.opts.ExactNodes))
		}
	}
	if len(reasons) == 0 {
		return ""
	}
	return strings.Join(reasons, "; ") + "; this round is the largest set found, not proven largest"
}

// roundOne is round 1 as firstRound leaves it.
type roundOne struct {
	set         bitset
	members     []int // in the chain's order
	parts       []Part
	chain       Chain
	moved       []Move
	repaired    []int
	approximate string
}

// firstRound chooses round 1 and merges it onto the base as a chain (Plan, steps 3 and 4).
func (p *planner) firstRound(ctx context.Context, pool, required bitset) (roundOne, error) {
	for _, i := range required.members() {
		for _, j := range p.adj[i].members() {
			if j <= i || !required.has(j) {
				continue
			}
			key := [2]int{i, j}
			if p.cands[i].Number > p.cands[j].Number {
				key = [2]int{j, i}
			}
			return roundOne{}, refuse("required pull requests %s conflict in %s",
				numberList(p.sortedNumbers([]int{i, j})), fileList(p.edges[key]))
		}
	}
	if !required.empty() {
		if _, _, _, err := p.check(ctx, p.landingOrder(required, required), required, nil); err != nil {
			return roundOne{}, err
		}
	}
	out := newBitset(p.n)
	moves := map[int]Move{}
	var r roundOne
	var approximate string
	for {
		candidates := pool.clone()
		candidates.andNot(out)
		chosen, parts := p.solveRound(candidates, required)
		if approximate == "" {
			approximate = p.approximation(parts)
		}
		chain, members, moved, err := p.check(ctx, p.landingOrder(chosen, required), required, moves)
		if err != nil {
			return roundOne{}, err
		}
		if len(moved) == 0 {
			r = roundOne{set: chosen, members: members, parts: parts, chain: chain, approximate: approximate}
			break
		}
		// What must land after a moved candidate cannot ride round 1 either.
		for _, i := range moved {
			out.set(i)
			out.or(p.desc[i])
		}
	}
	if err := p.repair(ctx, pool, required, &r); err != nil {
		return roundOne{}, err
	}
	for _, i := range r.repaired {
		delete(moves, p.cands[i].Number)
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
func (p *planner) check(ctx context.Context, order []int, required bitset, moves map[int]Move) (Chain, []int, []int, error) {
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
		m, err := p.link(ctx, &chain, in, i)
		if err != nil {
			return Chain{}, nil, nil, err
		}
		if !m.Clean() {
			met := p.touching(m.Conflicts, members)
			if len(met) == 0 {
				met = members
			}
			if required.has(i) {
				// Migration order can put optional members ahead of a reservation.
				// Change the optional set rather than dropping a required member.
				for _, candidates := range [][]int{met, members, order} {
					for k := len(candidates) - 1; k >= 0; k-- {
						j := candidates[k]
						if required.has(j) || movedNow.has(j) {
							continue
						}
						n := p.cands[j].Number
						moves[n] = Move{Number: n, Members: []int{c.Number}, Files: m.Conflicts,
							Reason: fmt.Sprintf("moved to keep required #%d in round 1 after a conflict in %s", c.Number, fileList(m.Conflicts))}
						return Chain{}, nil, append(moved, j), nil
					}
				}
				if len(moved) > 0 {
					return Chain{}, nil, moved, nil
				}
				numbers := append(p.numbers(met), c.Number)
				slices.Sort(numbers)
				return Chain{}, nil, nil, refuse("required pull requests %s conflict in %s when merged together",
					numberList(numbers), fileList(m.Conflicts))
			}
			numbers := p.sortedNumbers(met)
			moved = append(moved, i)
			movedNow.set(i)
			moves[c.Number] = Move{Number: c.Number, Members: numbers, Files: m.Conflicts,
				Reason: "conflicts in " + fileList(m.Conflicts) + " when merged onto round 1's chain after " + numberList(numbers)}
			continue
		}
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
		m, err := p.link(ctx, &chain, in, i)
		if err != nil {
			return Chain{}, false, err
		}
		if !m.Clean() {
			return Chain{}, false, nil
		}
	}
	return chain, true, nil
}

// link merges i onto the chain, which holds in, and where that is clean commits the merge as the
// chain's next commit and adds i to in.
func (p *planner) link(ctx context.Context, chain *Chain, in bitset, i int) (Merge, error) {
	m, err := p.chainMerge(ctx, chain.Head, p.cands[i].Head, p.mergeBase(i, in))
	if err != nil {
		return Merge{}, fmt.Errorf("merge #%d onto round 1's chain: %w", p.cands[i].Number, err)
	}
	if !m.Clean() {
		return m, nil
	}
	if err := p.extend(ctx, chain, i, m.Tree); err != nil {
		return Merge{}, err
	}
	in.set(i)
	return m, nil
}

// Keep the chain in landing order while repairing it: an insertion can change how the next
// leftover merges, and a merge that only works in append order cannot land.
func (p *planner) repair(ctx context.Context, pool, required bitset, r *roundOne) error {
	left := pool.members()
	for {
		var tries []int
		for _, i := range left {
			if !r.set.has(i) && p.anc[i].subsetOf(r.set) {
				tries = append(tries, i)
			}
		}
		merges, err := p.mergeOntoChain(ctx, r.chain.Head, tries, r.set)
		if err != nil {
			return err
		}
		added := false
		for k, i := range tries {
			r.set.set(i)
			order := p.landingOrder(r.set, required)
			if order[len(order)-1] == i && slices.Equal(order[:len(order)-1], r.members) {
				if !merges[k].Clean() {
					r.set.clear(i)
					continue
				}
				if err := p.extend(ctx, &r.chain, i, merges[k].Tree); err != nil {
					return err
				}
			} else {
				chain, clean, err := p.build(ctx, order)
				if err != nil {
					return err
				}
				if !clean {
					r.set.clear(i)
					continue
				}
				r.chain = chain
			}
			r.members = order
			r.repaired = append(r.repaired, i)
			added = true
			break
		}
		if !added {
			return nil
		}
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
	key := chainCommit{parent: chain.Head, tree: tree, number: c.Number}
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
	chain.Links = append(chain.Links, Link{Number: c.Number, Head: c.Head, HeadBranch: c.HeadBranch, Commit: commit})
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
		members := p.sortedNumbers(met.members())
		reason := "conflicts with round 1 in " + fileList(onHead.Conflicts)
		if len(members) > 0 {
			reason = "conflicts with round 1 (" + numberList(members) + ") in " + fileList(onHead.Conflicts)
		} else if touching := p.touching(onHead.Conflicts, inFirst.members()); len(touching) > 0 {
			members = p.sortedNumbers(touching)
			reason += "; " + numberList(members) + " made changes to those files or their directories"
		}
		return Status{Number: c.Number, Round: round, Class: ClassRound1Conflict, Do: DoMergeChainHead, Members: members, Files: onHead.Conflicts,
			Reason: reason + ": merge round 1's chain head"}
	}
	waits := p.anc[i].clone()
	waits.andNot(inFirst)
	w := p.sortedNumbers(waits.members())
	if onHead != nil && len(w) == 0 {
		return Status{Number: c.Number, Round: round, Class: ClassWaits, Do: DoNothing, Members: w, Files: []string{},
			Reason: "merges cleanly onto round 1's chain head"}
	}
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
