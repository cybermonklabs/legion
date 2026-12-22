package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
)

const (
	onDefault = -1
	otherBase = -2
	onLanded  = -3
)

// Read explicit branch links separately from held heads so a branch cycle can name the error.
func (p *planner) readBranches() error {
	heads := map[string]int{}
	for i, c := range p.cands {
		if c.BaseBranch != "" && p.in.DefaultBranch == "" {
			return refuse("cleangroups: #%d names the base branch %s, and the input names no default branch", c.Number, c.BaseBranch)
		}
		if c.HeadBranch == "" {
			continue
		}
		if c.HeadBranch == c.BaseBranch {
			return refuse("cleangroups: #%d's head branch %s is its own base branch", c.Number, c.HeadBranch)
		}
		if j, ok := heads[c.HeadBranch]; ok {
			return refuse("cleangroups: #%d and #%d both name the head branch %s", p.cands[j].Number, c.Number, c.HeadBranch)
		}
		heads[c.HeadBranch] = i
	}
	landed := make(map[string]Landed, len(p.in.Landed))
	for _, l := range p.in.Landed {
		if l.HeadBranch != "" {
			landed[l.HeadBranch] = l
		}
	}
	for i, c := range p.cands {
		j, ok := heads[c.BaseBranch]
		switch {
		case c.BaseBranch == "" || c.BaseBranch == p.in.DefaultBranch:
			p.baseOf[i] = onDefault
		case ok:
			p.baseOf[i] = j
			p.after[i] = append(p.after[i], j)
		case landed[c.BaseBranch].Number != 0:
			p.baseOf[i], p.landedBelow[i] = onLanded, landed[c.BaseBranch]
		default:
			p.baseOf[i] = otherBase
		}
	}
	below := make([][]int, p.n)
	for i, j := range p.baseOf {
		if j >= 0 {
			below[i] = []int{j}
		}
	}
	_, err := p.belowFirst(below, func(i int) error {
		return refuse("cleangroups: #%d is based on its own head branch through the base branches below it", p.cands[i].Number)
	})
	return err
}

// belowFirst lists every candidate after those below[i] names for it, and refuses a cycle with
// the error cycle makes for a candidate on it.
func (p *planner) belowFirst(below [][]int, cycle func(i int) error) ([]int, error) {
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, p.n)
	order := make([]int, 0, p.n)
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case visiting:
			return cycle(i)
		case done:
			return nil
		}
		state[i] = visiting
		for _, j := range below[i] {
			if err := visit(j); err != nil {
				return err
			}
		}
		state[i] = done
		order = append(order, i)
		return nil
	}
	for i := range p.n {
		if err := visit(i); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// A different open number at a candidate's own head still blocks it when not ready, but two
// candidates at the same head cannot be treated as stack layers: each would depend on the other.
func (p *planner) findStacks(riding []int, unique [][]string) {
	owners := map[string][]int{}
	for number, head := range p.in.Open {
		if _, landed := p.landed[number]; landed {
			continue
		}
		owners[head] = append(owners[head], number)
	}
	for _, c := range p.cands {
		if _, ok := p.in.Open[c.Number]; !ok {
			owners[c.Head] = append(owners[c.Head], c.Number)
		}
	}
	landedHeads := make(map[string]int, len(p.in.Landed))
	for k, l := range p.in.Landed {
		landedHeads[l.Head] = k
	}
	for _, i := range riding {
		own := p.cands[i]
		stacked, unlanded := map[int]bool{}, map[int]bool{}
		landed := -1
		for _, commit := range unique[i] {
			if k, ok := landedHeads[commit]; ok {
				landed = max(landed, k)
			}
			for _, number := range owners[commit] {
				if number == own.Number {
					continue
				}
				if j, ok := p.index[number]; ok {
					if commit != own.Head {
						stacked[j] = true
					}
				} else {
					unlanded[number] = true
				}
			}
		}
		if p.baseOf[i] == onDefault && landed >= 0 {
			p.landedBelow[i] = p.in.Landed[landed]
		}
		p.stacked[i] = slices.Sorted(maps.Keys(stacked))
		p.unlanded[i] = slices.Sorted(maps.Keys(unlanded))
	}
}

// closeAfter fills anc and desc from each candidate's After and the candidates its head holds,
// and refuses a cycle.
func (p *planner) closeAfter() error {
	lands := make([][]int, p.n) // what each candidate lands right after
	for i := range lands {
		lands[i] = slices.Concat(p.after[i], p.stacked[i])
	}
	order, err := p.belowFirst(lands, func(i int) error {
		return refuse("cleangroups: #%d must land after itself, through its After and the heads it holds", p.cands[i].Number)
	})
	if err != nil {
		return err
	}
	for _, i := range order {
		p.anc[i] = newBitset(p.n)
		for _, j := range lands[i] {
			p.anc[i].set(j)
			p.anc[i].or(p.anc[j])
		}
		stack := newBitset(p.n)
		for _, j := range p.stacked[i] {
			stack.set(j)
			stack.or(p.stackAnc[j])
		}
		switch b := p.baseOf[i]; {
		case b >= 0:
			p.below[i] = b
			stack.set(b)
			stack.or(p.stackAnc[b])
		case b == onDefault:
			for _, j := range p.stacked[i] {
				if below := p.below[i]; below < 0 || p.depth[j] > p.depth[below] {
					p.below[i] = j
				}
			}
		}
		p.stackAnc[i] = stack
		if b := p.below[i]; b >= 0 {
			p.depth[i] = p.depth[b] + 1
		}
	}
	for i := range p.n {
		p.desc[i] = newBitset(p.n)
	}
	for i := range p.n {
		for _, a := range p.anc[i].members() {
			p.desc[a].set(i)
		}
	}
	return nil
}

// mergeBase is the merge base of i's merge onto a chain that holds in: i's stack merge base where
// in holds the layer below it, else i's fork point.
func (p *planner) mergeBase(i int, in bitset) string {
	if b := p.below[i]; b >= 0 && in.has(b) {
		return p.stackBase[i]
	}
	if p.landedBelow[i].Number != 0 && p.below[i] < 0 {
		return p.stackBase[i]
	}
	return p.forks[i][0]
}

// Compare each migration to the tree of the layer immediately below it. An older ancestor
// could have added the same path before an intermediate layer removed it.
func (p *planner) readMigrations(ctx context.Context, pool bitset) error {
	dirs := map[string]bool{}
	for _, i := range pool.members() {
		byDir := map[string][]string{}
		for _, file := range p.adds[i] {
			if m := p.opts.Migrations.FindStringSubmatch(file); m != nil {
				byDir[m[1]] = append(byDir[m[1]], m[2])
				dirs[m[1]] = true
			}
		}
		for dir, stamps := range byDir {
			slices.Sort(stamps)
			byDir[dir] = slices.Compact(stamps)
		}
		p.migrations[i] = byDir
	}
	list := slices.Sorted(maps.Keys(dirs))
	newest := make([]string, len(list))
	if err := p.each(ctx, len(list), func(ctx context.Context, k int) error {
		files, err := p.git.Files(ctx, p.in.Base, list[k])
		if err != nil {
			return fmt.Errorf("list the base's migrations in %s: %w", list[k], err)
		}
		for _, file := range files {
			if m := p.opts.Migrations.FindStringSubmatch(file); m != nil && m[1] == list[k] && m[2] > newest[k] {
				newest[k] = m[2]
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for k, dir := range list {
		p.newest[dir] = newest[k]
	}
	return nil
}

// probePairs adds an edge for each pair of pool that conflicts (Plan, step 2), and answers how
// many pairs it merged.
func (p *planner) probePairs(ctx context.Context, pool bitset) (int, error) {
	members := pool.members()
	pathOwners := map[string][]int{}
	dirOwners := map[string][]int{}
	for _, i := range members {
		dirs := map[string]bool{}
		for _, file := range p.paths[i] {
			pathOwners[file] = append(pathOwners[file], i)
			for dir := path.Dir(file); dir != "." && dir != "/" && !dirs[dir]; dir = path.Dir(dir) {
				dirs[dir] = true
				dirOwners[dir] = append(dirOwners[dir], i)
			}
		}
	}
	pairSet := map[[2]int]bool{}
	for _, i := range members {
		for _, file := range p.paths[i] {
			for _, owners := range [][]int{pathOwners[file], dirOwners[file]} {
				for _, j := range owners {
					if j != i {
						pairSet[[2]int{min(i, j), max(i, j)}] = true
					}
				}
			}
		}
	}
	var pairs [][2]int
	for _, pair := range slices.SortedFunc(maps.Keys(pairSet), func(x, y [2]int) int {
		return cmp.Or(cmp.Compare(x[0], y[0]), cmp.Compare(x[1], y[1]))
	}) {
		if earlier, later, ok := p.ordered(pair); ok && p.stackAnc[later].has(earlier) && p.below[later] != earlier {
			continue
		}
		pairs = append(pairs, pair)
	}

	// The merged commit on the base of each candidate that another of a probed pair lands after.
	onBase := map[int]string{}
	for _, pair := range pairs {
		if earlier, later, ok := p.ordered(pair); ok && p.below[later] == earlier {
			onBase[earlier] = ""
		}
	}
	earliers := slices.Sorted(maps.Keys(onBase))
	commits := make([]string, len(earliers))
	if err := p.each(ctx, len(earliers), func(ctx context.Context, k int) error {
		var err error
		commits[k], err = p.onBase(ctx, earliers[k])
		return err
	}); err != nil {
		return 0, err
	}
	for k, i := range earliers {
		onBase[i] = commits[k]
	}

	results := make([]Merge, len(pairs))
	if err := p.each(ctx, len(pairs), func(ctx context.Context, k int) error {
		pair := pairs[k]
		var m Merge
		var err error
		if earlier, later, ok := p.ordered(pair); ok && p.below[later] == earlier {
			m, err = p.git.Merge(ctx, onBase[earlier], p.cands[later].Head, p.stackBase[later])
		} else {
			m, err = p.git.MergeTrees(ctx, p.in.Base, p.merged[pair[0]].Tree, p.merged[pair[1]].Tree)
		}
		if err != nil {
			return fmt.Errorf("merge #%d with #%d: %w", p.cands[pair[0]].Number, p.cands[pair[1]].Number, err)
		}
		results[k] = m
		return nil
	}); err != nil {
		return 0, err
	}
	for k, pair := range pairs {
		if m := results[k]; !m.Clean() {
			lo, hi := pair[0], pair[1]
			if p.cands[hi].Number < p.cands[lo].Number {
				lo, hi = hi, lo
			}
			p.edges[[2]int{lo, hi}] = m.Conflicts
			p.adj[lo].set(hi)
			p.adj[hi].set(lo)
		}
	}
	return len(pairs), nil
}

// ordered answers which of the pair must land after the other, if either must.
func (p *planner) ordered(pair [2]int) (earlier, later int, ok bool) {
	switch {
	case p.anc[pair[1]].has(pair[0]):
		return pair[0], pair[1], true
	case p.anc[pair[0]].has(pair[1]):
		return pair[1], pair[0], true
	}
	return 0, 0, false
}
