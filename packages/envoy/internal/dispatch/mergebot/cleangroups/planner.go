package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
)

type planner struct {
	git   Git
	in    Input
	opts  Options
	cands []Candidate // in tie order: priority, then rank, then number
	n     int
	index map[int]int // by number
	after [][]int     // after[i]: the candidates i's After names, and the one whose branch it is based on
	// baseOf[i] is the candidate whose head branch i is based on, onDefault for the default
	// branch and otherBase for any other branch; depth[i] is how many candidates lie below i
	// that way.
	baseOf []int
	depth  []int

	forks     [][]string // forks[i]: i's merge bases with what it is based on: Main, or baseOf's head
	merged    []Merge    // each candidate merged onto the base, or onto baseOf's merge, over its fork point
	paths     [][]string // the paths each candidate merged onto the base changes
	adds      [][]string // the paths it adds
	stacked   [][]int    // stacked[i]: the candidates whose heads i's head holds
	unlanded  [][]int    // unlanded[i]: the open pull requests, no candidates, whose heads i's head holds
	stackBase []string   // stackBase[i]: i's merge base over the layer below it, where it has one

	anc   []bitset // anc[i]: every candidate i must land after, transitively
	desc  []bitset
	below []int // the stack layer right below each candidate, -1 for none

	migrations []map[string][]string // migrations[i]: the stamps i adds, sorted, by directory
	newest     map[string]string     // the newest stamp of each migrations directory in the base

	adj   []bitset
	edges map[[2]int][]string // by index pair, the lower number first

	mu      sync.Mutex
	merges  map[[3]string]Merge // chain merges by onto, head and merge base
	commits map[[3]string]string
}

func newPlanner(git Git, in Input, opts Options) (*planner, error) {
	cands := slices.Clone(in.Candidates)
	slices.SortFunc(cands, func(a, b Candidate) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Number, b.Number))
	})
	n := len(cands)
	p := &planner{
		git: git, in: in, opts: opts, cands: cands, n: n, index: make(map[int]int, n), after: make([][]int, n),
		baseOf: make([]int, n), depth: make([]int, n),
		forks: make([][]string, n), merged: make([]Merge, n), paths: make([][]string, n), adds: make([][]string, n),
		stacked: make([][]int, n), unlanded: make([][]int, n), stackBase: make([]string, n),
		anc: make([]bitset, n), desc: make([]bitset, n), below: make([]int, n),
		migrations: make([]map[string][]string, n), newest: map[string]string{},
		adj: make([]bitset, n), edges: map[[2]int][]string{},
		merges: map[[3]string]Merge{}, commits: map[[3]string]string{},
	}
	for i, c := range cands {
		switch {
		case c.Number <= 0:
			return nil, fmt.Errorf("cleangroups: candidate number %d is not positive", c.Number)
		case c.Head == "":
			return nil, fmt.Errorf("cleangroups: #%d has no head", c.Number)
		case c.Priority < 0:
			return nil, fmt.Errorf("cleangroups: #%d has the negative priority %d", c.Number, c.Priority)
		}
		if _, ok := p.index[c.Number]; ok {
			return nil, fmt.Errorf("cleangroups: #%d is listed twice", c.Number)
		}
		p.index[c.Number] = i
		p.below[i] = -1
		p.adj[i] = newBitset(n)
	}
	if err := p.readBranches(); err != nil {
		return nil, err
	}
	for i, c := range cands {
		for _, a := range c.After {
			j, ok := p.index[a]
			switch {
			case a == c.Number:
				return nil, fmt.Errorf("cleangroups: #%d must land after itself", c.Number)
			case !ok:
				return nil, fmt.Errorf("cleangroups: #%d must land after #%d, which is no candidate", c.Number, a)
			}
			p.after[i] = append(p.after[i], j)
		}
	}
	for number, head := range in.Open {
		if head == "" {
			return nil, fmt.Errorf("cleangroups: open pull request #%d has no head", number)
		}
		if i, ok := p.index[number]; ok && cands[i].Head != head {
			return nil, fmt.Errorf("cleangroups: #%d's head is %s as a candidate and %s as an open pull request", number, cands[i].Head, head)
		}
	}
	return p, nil
}

// each runs fn for 0..n-1 on at most Workers goroutines, and answers the first error.
func (p *planner) each(ctx context.Context, n int, fn func(ctx context.Context, i int) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(p.opts.Workers)
	for i := range n {
		g.Go(func() error { return fn(ctx, i) })
	}
	return g.Wait()
}

func (p *planner) plan(ctx context.Context) (Grouping, error) {
	statuses := make([]Status, p.n)
	riding := newBitset(p.n)
	for i, c := range p.cands {
		switch {
		case c.Hold != "":
			statuses[i] = Status{Number: c.Number, Class: ClassHeld, Do: DoWait, Members: []int{}, Files: []string{}, Reason: "held: " + c.Hold}
		case p.baseOf[i] == otherBase:
			statuses[i] = Status{Number: c.Number, Class: ClassOtherBase, Do: DoWait, Members: []int{}, Files: []string{},
				Reason: "its base branch " + c.BaseBranch + " is neither the default branch nor a candidate's head branch"}
		default:
			riding.set(i)
		}
	}
	unique, tried, err := p.probeHeads(ctx, riding)
	if err != nil {
		return Grouping{}, err
	}
	p.findStacks(tried.members(), unique)
	if err := p.closeAfter(); err != nil {
		return Grouping{}, err
	}

	// A candidate not tried is a layer on one whose merge failed or that rides no round; the
	// waits below take it.
	for _, i := range tried.members() {
		c := p.cands[i]
		below, belowWords := "the default branch", "the default branch"
		if j := p.baseOf[i]; j >= 0 {
			below, belowWords = fmt.Sprintf("#%d's head", p.cands[j].Number), fmt.Sprintf("#%d merged onto the base", p.cands[j].Number)
		}
		switch {
		case len(p.forks[i]) != 1:
			statuses[i] = Status{Number: c.Number, Class: ClassForkPoints, Do: DoMergeBaseBranch, Members: []int{}, Files: []string{},
				Reason: fmt.Sprintf("has %d merge bases with %s, so no merge base names what it changes: merge its base branch", len(p.forks[i]), below)}
		case !p.merged[i].Clean():
			words := "conflicts with the base in "
			if p.baseOf[i] >= 0 {
				words = "conflicts with " + belowWords + " in "
			}
			statuses[i] = Status{Number: c.Number, Class: ClassBaseConflict, Do: DoMergeBase, Members: []int{}, Files: p.merged[i].Conflicts,
				Reason: words + fileList(p.merged[i].Conflicts)}
		case len(p.unlanded[i]) > 0:
			words := "holds the head of " + numberList(p.unlanded[i]) + ", an open pull request that is no candidate: it lands after it"
			if len(p.unlanded[i]) > 1 {
				words = "holds the heads of " + numberList(p.unlanded[i]) + ", open pull requests that are no candidates: it lands after them"
			}
			statuses[i] = Status{Number: c.Number, Class: ClassHoldsUnlanded, Do: DoWait, Members: p.unlanded[i], Files: []string{}, Reason: words}
		default:
			continue
		}
		riding.clear(i)
	}
	out := newBitset(p.n) // held, on another base, or with a fault of its own
	for i := range p.n {
		if !riding.has(i) {
			out.set(i)
		}
	}
	for _, i := range riding.members() {
		blockers := p.anc[i].clone()
		blockers.and(out)
		if blockers.empty() {
			continue
		}
		riding.clear(i)
		waits := p.sortedNumbers(blockers.members())
		statuses[i] = Status{Number: p.cands[i].Number, Class: ClassWaits, Do: DoWait, Members: waits, Files: []string{},
			Reason: "must land after " + numberList(waits) + ", which rides no round on this base"}
	}
	pool := riding

	if err := p.findBelow(ctx, pool); err != nil {
		return Grouping{}, err
	}
	if err := p.readMigrations(ctx, pool); err != nil {
		return Grouping{}, err
	}
	probed, err := p.probePairs(ctx, pool)
	if err != nil {
		return Grouping{}, err
	}
	size := pool.count()
	grouping := Grouping{
		Main: p.in.Main, Base: p.in.Base, Pairs: Pairs{Total: size * (size - 1) / 2, Probed: probed},
		Edges: []Edge{}, Rounds: []Round{}, Repaired: []int{},
	}
	for pair, files := range p.edges {
		grouping.Edges = append(grouping.Edges, Edge{A: p.cands[pair[0]].Number, B: p.cands[pair[1]].Number, Files: files})
	}
	slices.SortFunc(grouping.Edges, func(x, y Edge) int { return cmp.Or(cmp.Compare(x.A, y.A), cmp.Compare(x.B, y.B)) })

	first, err := p.firstRound(ctx, pool)
	if err != nil {
		return Grouping{}, err
	}
	grouping.Chain, grouping.Moved, grouping.Repaired = first.chain, first.moved, p.numbers(first.repaired)
	newest := maps.Clone(p.newest)
	from := map[string]int{}
	round := make([]int, p.n)
	if len(first.members) > 0 {
		grouping.Rounds = append(grouping.Rounds, Round{Round: 1, Members: p.numbers(first.members), Parts: first.parts,
			Renumbers: p.renumbers(first.members, newest, from)})
	}
	for _, i := range first.members {
		round[i] = 1
		statuses[i] = Status{Number: p.cands[i].Number, Round: 1, Class: ClassRound1, Do: DoNothing, Members: []int{}, Files: []string{}, Reason: "rides round 1"}
	}
	rest := pool.clone()
	rest.andNot(first.set)
	later := rest.members()
	for !rest.empty() {
		chosen, parts := p.solveRound(rest)
		order := p.landingOrder(chosen)
		number := len(grouping.Rounds) + 1
		for _, i := range order {
			round[i] = number
		}
		grouping.Rounds = append(grouping.Rounds, Round{Round: number, Members: p.numbers(order), Parts: parts, Renumbers: p.renumbers(order, newest, from)})
		rest.andNot(chosen)
	}

	// A layer whose layer below is not in round 1 has no merge base on round 1's chain head: it
	// waits for that layer.
	var probe []int
	for _, i := range later {
		if b := p.below[i]; b < 0 || first.set.has(b) {
			probe = append(probe, i)
		}
	}
	onHead, err := p.mergeOntoChain(ctx, grouping.Chain.Head, probe, first.set)
	if err != nil {
		return Grouping{}, err
	}
	for _, i := range later {
		var m *Merge
		if k := slices.Index(probe, i); k >= 0 {
			m = &onHead[k]
		}
		statuses[i] = p.laterStatus(i, round[i], first.set, m)
	}
	grouping.Candidates = statuses
	slices.SortFunc(grouping.Candidates, func(x, y Status) int { return cmp.Compare(x.Number, y.Number) })
	return grouping, nil
}

// probeHeads reads, for each candidate of riding, the commits its head reaches that the base does
// not, its fork points, its merge over its one fork point onto the base (or onto the merge of the
// candidate whose branch it is based on), and the paths that merge changes from the base. It goes
// up the stacks of base branches one layer at a time, and tries no layer on a candidate whose own
// merge failed or that it did not try. It answers the commits and the candidates it tried.
func (p *planner) probeHeads(ctx context.Context, riding bitset) ([][]string, bitset, error) {
	unique := make([][]string, p.n)
	tried, clean := newBitset(p.n), newBitset(p.n)
	deepest := 0
	for _, depth := range p.depth {
		deepest = max(deepest, depth)
	}
	for depth := 0; depth <= deepest; depth++ {
		var layer []int
		for _, i := range riding.members() {
			if j := p.baseOf[i]; p.depth[i] == depth && (j < 0 || clean.has(j)) {
				layer = append(layer, i)
			}
		}
		if err := p.each(ctx, len(layer), func(ctx context.Context, k int) error {
			return p.probeHead(ctx, layer[k], unique)
		}); err != nil {
			return nil, nil, err
		}
		for _, i := range layer {
			tried.set(i)
			if len(p.forks[i]) == 1 && p.merged[i].Clean() {
				clean.set(i)
			}
		}
	}
	return unique, tried, nil
}

func (p *planner) probeHead(ctx context.Context, i int, unique [][]string) error {
	c := p.cands[i]
	var err error
	if unique[i], err = p.git.Unique(ctx, c.Head, p.in.Base); err != nil {
		return fmt.Errorf("list the commits #%d's head adds to the base: %w", c.Number, err)
	}
	onto, from := p.in.Base, p.in.Main
	if j := p.baseOf[i]; j >= 0 {
		from = p.cands[j].Head
		if onto, err = p.onBase(ctx, j); err != nil {
			return err
		}
	}
	if p.forks[i], err = p.git.ForkPoints(ctx, from, c.Head); err != nil {
		return fmt.Errorf("find #%d's fork point: %w", c.Number, err)
	}
	if len(p.forks[i]) != 1 {
		return nil
	}
	mergeBase := p.forks[i][0]
	if p.baseOf[i] >= 0 {
		if mergeBase, err = p.stackMergeBase(ctx, i, mergeBase); err != nil {
			return err
		}
		p.stackBase[i] = mergeBase
	}
	if p.merged[i], err = p.git.Merge(ctx, onto, c.Head, mergeBase); err != nil {
		return fmt.Errorf("merge #%d onto the base: %w", c.Number, err)
	}
	if !p.merged[i].Clean() {
		return nil
	}
	changes, err := p.git.Changes(ctx, p.in.Base, p.merged[i].Tree)
	if err != nil {
		return fmt.Errorf("list the paths #%d changes: %w", c.Number, err)
	}
	for _, change := range changes {
		p.paths[i] = append(p.paths[i], change.Path)
		if change.Added {
			p.adds[i] = append(p.adds[i], change.Path)
		}
	}
	return nil
}

// onBase is the commit of i's merge onto the base: one commit on the base, as a chain starting
// with i holds.
func (p *planner) onBase(ctx context.Context, i int) (string, error) {
	chain := Chain{Head: p.in.Base}
	if err := p.extend(ctx, &chain, i, p.merged[i].Tree); err != nil {
		return "", err
	}
	return chain.Head, nil
}

// stackMergeBase is the merge base of i's merge over the layer below it, given fork, i's fork
// point from that layer's head. Where fork holds i's fork point from the default branch, it is
// fork. Where i has merged commits of the default branch that fork lacks, fork alone as the merge
// base would make those commits i's own change, which conflicts wherever another member changed
// what they changed; so it is fork merged onto i's fork point from the default branch, over
// fork's own fork point from it: the lower layer with the default branch i merged, from which
// i's own change is measured. Where a fork point is not one commit or that merge conflicts, it is
// i's fork point from the default branch.
func (p *planner) stackMergeBase(ctx context.Context, i int, fork string) (string, error) {
	c := p.cands[i]
	mainForks, err := p.git.ForkPoints(ctx, p.in.Main, c.Head)
	if err != nil {
		return "", fmt.Errorf("find #%d's fork point from the default branch: %w", c.Number, err)
	}
	if len(mainForks) != 1 {
		return fork, nil
	}
	if holds, err := p.git.Contains(ctx, fork, mainForks[0]); err != nil || holds {
		return fork, err
	}
	forkForks, err := p.git.ForkPoints(ctx, p.in.Main, fork)
	if err != nil {
		return "", fmt.Errorf("find the fork point from the default branch of #%d's fork point: %w", c.Number, err)
	}
	if len(forkForks) != 1 {
		return mainForks[0], nil
	}
	m, err := p.git.Merge(ctx, mainForks[0], fork, forkForks[0])
	if err != nil {
		return "", fmt.Errorf("merge #%d's fork point onto the default branch it merged: %w", c.Number, err)
	}
	if !m.Clean() {
		return mainForks[0], nil
	}
	return m.Tree, nil
}
