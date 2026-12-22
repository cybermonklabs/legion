package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
)

// What baseOf holds for a candidate that is not a layer on another candidate's branch.
const (
	onDefault = -1 // based on the default branch
	otherBase = -2 // based on another branch
)

// readBranches fills baseOf and depth from the candidates' base and head branches, and adds to
// each layer's After the candidate whose branch it is based on. It refuses a head branch two
// candidates name or that is the candidate's own base branch, a base branch without the default
// branch's name to tell it by, and a cycle of base branches.
func (p *planner) readBranches() error {
	heads := map[string]int{}
	for i, c := range p.cands {
		if c.BaseBranch != "" && p.in.DefaultBranch == "" {
			return fmt.Errorf("cleangroups: #%d names the base branch %s, and the input names no default branch", c.Number, c.BaseBranch)
		}
		if c.HeadBranch == "" {
			continue
		}
		if c.HeadBranch == c.BaseBranch {
			return fmt.Errorf("cleangroups: #%d's head branch %s is its own base branch", c.Number, c.HeadBranch)
		}
		if j, ok := heads[c.HeadBranch]; ok {
			return fmt.Errorf("cleangroups: #%d and #%d both name the head branch %s", p.cands[j].Number, c.Number, c.HeadBranch)
		}
		heads[c.HeadBranch] = i
	}
	for i, c := range p.cands {
		j, ok := heads[c.BaseBranch]
		switch {
		case c.BaseBranch == "" || c.BaseBranch == p.in.DefaultBranch:
			p.baseOf[i] = onDefault
		case ok:
			p.baseOf[i] = j
			p.after[i] = append(p.after[i], j)
		default:
			p.baseOf[i] = otherBase
		}
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, p.n)
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case visiting:
			return fmt.Errorf("cleangroups: #%d is based on its own head branch through the base branches below it", p.cands[i].Number)
		case done:
			return nil
		}
		state[i] = visiting
		if j := p.baseOf[i]; j >= 0 {
			if err := visit(j); err != nil {
				return err
			}
			p.depth[i] = p.depth[j] + 1
		}
		state[i] = done
		return nil
	}
	for i := range p.n {
		if err := visit(i); err != nil {
			return err
		}
	}
	return nil
}

// findStacks records, for each candidate of riding, the open pull requests whose heads its head
// holds that the base lacks: the candidates among them in stacked, the others in unlanded. A pull
// request whose head is the candidate's own is no layer below it.
func (p *planner) findStacks(riding []int, unique [][]string) {
	owners := map[string][]int{}
	for number, head := range p.in.Open {
		owners[head] = append(owners[head], number)
	}
	for _, c := range p.cands {
		if _, ok := p.in.Open[c.Number]; !ok {
			owners[c.Head] = append(owners[c.Head], c.Number)
		}
	}
	for _, i := range riding {
		own := p.cands[i]
		stacked, unlanded := map[int]bool{}, map[int]bool{}
		for _, commit := range unique[i] {
			if commit == own.Head {
				continue
			}
			for _, number := range owners[commit] {
				if j, ok := p.index[number]; ok {
					stacked[j] = true
				} else {
					unlanded[number] = true
				}
			}
		}
		p.stacked[i] = slices.Sorted(maps.Keys(stacked))
		p.unlanded[i] = slices.Sorted(maps.Keys(unlanded))
	}
}

// closeAfter fills anc and desc from each candidate's After and the candidates its head holds,
// and refuses a cycle.
func (p *planner) closeAfter() error {
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, p.n)
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case visiting:
			return fmt.Errorf("cleangroups: #%d must land after itself, through its After and the heads it holds", p.cands[i].Number)
		case done:
			return nil
		}
		state[i] = visiting
		p.anc[i] = newBitset(p.n)
		for _, j := range slices.Concat(p.after[i], p.stacked[i]) {
			if err := visit(j); err != nil {
				return err
			}
			p.anc[i].set(j)
			p.anc[i].or(p.anc[j])
		}
		state[i] = done
		return nil
	}
	for i := range p.n {
		if err := visit(i); err != nil {
			return err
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

// findBelow records, for each candidate of pool that is a layer of a stack, the layer right below
// it and its merge base over that layer (stackBase, stackMergeBase): for a candidate based on
// another's branch, that candidate, with the merge base its probe found; otherwise, of the
// candidates whose heads its head holds, the one that must land after the most others (the first
// in tie order on a tie), from whose head it is measured, as the merge bot's staging merges a
// stacked member over its lower head.
func (p *planner) findBelow(ctx context.Context, pool bitset) error {
	var held []int
	for _, i := range pool.members() {
		if j := p.baseOf[i]; j >= 0 {
			p.below[i] = j
			continue
		}
		for _, j := range p.stacked[i] {
			if b := p.below[i]; b < 0 || p.anc[j].count() > p.anc[b].count() {
				p.below[i] = j
			}
		}
		if p.below[i] >= 0 {
			held = append(held, i)
		}
	}
	return p.each(ctx, len(held), func(ctx context.Context, k int) error {
		i := held[k]
		var err error
		p.stackBase[i], err = p.stackMergeBase(ctx, i, p.cands[p.below[i]].Head)
		return err
	})
}

// mergeBase is the merge base of i's merge onto a chain that holds in: i's stack merge base where
// in holds the layer below it, else i's fork point.
func (p *planner) mergeBase(i int, in bitset) string {
	if b := p.below[i]; b >= 0 && in.has(b) {
		return p.stackBase[i]
	}
	return p.forks[i][0]
}

// readMigrations records the migration stamps each candidate of pool adds itself, by directory,
// and the newest stamp the base holds in each such directory. A layer's merged tree holds what
// the layers below it add, which are theirs.
func (p *planner) readMigrations(ctx context.Context, pool bitset) error {
	dirs := map[string]bool{}
	for _, i := range pool.members() {
		below := map[string]bool{}
		for _, a := range p.anc[i].members() {
			for _, file := range p.adds[a] {
				below[file] = true
			}
		}
		byDir := map[string][]string{}
		for _, file := range p.adds[i] {
			if m := p.opts.Migrations.FindStringSubmatch(file); m != nil && !below[file] {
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
		if earlier, later, ok := p.ordered(pair); ok {
			if _, ok := p.mergeBaseOver(later, earlier); !ok {
				continue
			}
		}
		pairs = append(pairs, pair)
	}

	// The merged commit on the base of each candidate that another of a probed pair lands after.
	onBase := map[int]string{}
	for _, pair := range pairs {
		if earlier, _, ok := p.ordered(pair); ok {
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
		if earlier, later, ok := p.ordered(pair); ok {
			mergeBase, _ := p.mergeBaseOver(later, earlier)
			m, err = p.git.Merge(ctx, onBase[earlier], p.cands[later].Head, mergeBase)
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

// mergeBaseOver is the merge base of later's merge onto earlier's merged commit: later's stack
// merge base where earlier is the layer below it, earlier's head where later's head holds it,
// and later's fork point where later is based on the default branch. A layer based on another
// candidate's branch has no merge base over a candidate further below (ok false): its fork point
// is from the branch it is based on.
func (p *planner) mergeBaseOver(later, earlier int) (string, bool) {
	switch {
	case p.below[later] == earlier:
		return p.stackBase[later], true
	case slices.Contains(p.stacked[later], earlier):
		return p.cands[earlier].Head, true
	case p.baseOf[later] == onDefault:
		return p.forks[later][0], true
	}
	return "", false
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
