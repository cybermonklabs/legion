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
	git         Git
	in          Input
	opts        Options
	cands       []Candidate // in tie order: priority, then rank, then number
	n           int
	index       map[int]int // by number
	after       [][]int     // after[i]: the candidates i's After names, and the one whose branch it is based on
	baseOf      []int
	depth       []int
	landed      map[int]Landed
	landedBelow []Landed

	forks     [][]string // forks[i]: i's merge bases with what it is based on: Main, or baseOf's head
	merged    []Merge    // each candidate merged onto the base, or onto baseOf's merge, over its fork point
	paths     [][]string // the paths each candidate merged onto the base changes
	adds      [][]string // the paths it adds
	stacked   [][]int    // stacked[i]: the candidates whose heads i's head holds
	unlanded  [][]int    // unlanded[i]: the open pull requests, no candidates, whose heads i's head holds
	stackBase []string   // stackBase[i]: i's merge base over the layer below it, where it has one

	anc      []bitset
	desc     []bitset
	stackAnc []bitset
	below    []int // the active stack layer immediately below, -1 for none

	migrations []map[string][]string // migrations[i]: the stamps i adds, sorted, by directory
	newest     map[string]string     // the newest stamp of each migrations directory in the base

	adj   []bitset
	edges map[[2]int][]string // by index pair, the lower number first

	mu      sync.Mutex
	merges  map[[3]string]Merge // chain merges by onto, head and merge base
	commits map[chainCommit]string
}

type chainCommit struct {
	parent, tree string
	number       int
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
		landed: make(map[int]Landed, len(in.Landed)), landedBelow: make([]Landed, n),
		forks: make([][]string, n), merged: make([]Merge, n), paths: make([][]string, n), adds: make([][]string, n),
		stacked: make([][]int, n), unlanded: make([][]int, n), stackBase: make([]string, n),
		anc: make([]bitset, n), desc: make([]bitset, n), stackAnc: make([]bitset, n), below: make([]int, n),
		migrations: make([]map[string][]string, n), newest: map[string]string{},
		adj: make([]bitset, n), edges: map[[2]int][]string{},
		merges: map[[3]string]Merge{}, commits: map[chainCommit]string{},
	}
	for i, c := range cands {
		switch {
		case c.Number <= 0:
			return nil, refuse("cleangroups: candidate number %d is not positive", c.Number)
		case c.Head == "":
			return nil, refuse("cleangroups: #%d has no head", c.Number)
		case c.Priority < 0:
			return nil, refuse("cleangroups: #%d has the negative priority %d", c.Number, c.Priority)
		}
		if _, ok := p.index[c.Number]; ok {
			return nil, refuse("cleangroups: #%d is listed twice", c.Number)
		}
		p.index[c.Number] = i
		p.below[i] = -1
		p.adj[i] = newBitset(n)
	}
	for _, landed := range in.Landed {
		if landed.Number <= 0 || landed.Head == "" {
			return nil, refuse("cleangroups: landed pull request #%d needs a positive number and a head", landed.Number)
		}
		if _, ok := p.landed[landed.Number]; ok {
			return nil, refuse("cleangroups: landed pull request #%d is listed twice", landed.Number)
		}
		if _, ok := p.index[landed.Number]; ok {
			return nil, refuse("cleangroups: #%d is both landed and a candidate", landed.Number)
		}
		p.landed[landed.Number] = landed
	}
	if err := p.readBranches(); err != nil {
		return nil, err
	}
	for i, c := range cands {
		for _, a := range c.After {
			j, ok := p.index[a]
			switch {
			case a == c.Number:
				return nil, refuse("cleangroups: #%d must land after itself", c.Number)
			case p.landed[a].Number != 0:
				continue
			case !ok:
				return nil, refuse("cleangroups: #%d must land after #%d, which is no candidate", c.Number, a)
			}
			p.after[i] = append(p.after[i], j)
		}
	}
	for number, head := range in.Open {
		if _, landed := p.landed[number]; landed {
			continue
		}
		if head == "" {
			return nil, refuse("cleangroups: open pull request #%d has no head", number)
		}
		if i, ok := p.index[number]; ok && cands[i].Head != head {
			return nil, refuse("cleangroups: #%d's head is %s as a candidate and %s as an open pull request", number, cands[i].Head, head)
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
				Reason: "its base branch " + c.BaseBranch + " is neither the default branch nor the head branch of a candidate or landed pull request"}
		default:
			riding.set(i)
		}
	}
	members := riding.members()
	unique := make([][]string, p.n)
	if err := p.each(ctx, len(members), func(ctx context.Context, k int) error {
		i := members[k]
		c := p.cands[i]
		var err error
		unique[i], err = p.git.Unique(ctx, c.Head, p.in.Base)
		if err != nil {
			return fmt.Errorf("list the commits #%d's head adds to the base: %w", c.Number, err)
		}
		return nil
	}); err != nil {
		return Grouping{}, err
	}
	p.findStacks(members, unique)
	if err := p.closeAfter(); err != nil {
		return Grouping{}, err
	}
	tried, err := p.probeHeads(ctx, members)
	if err != nil {
		return Grouping{}, err
	}

	// A candidate not tried is a layer on one whose merge failed or that rides no round; the
	// waits below take it.
	for _, i := range tried.members() {
		c := p.cands[i]
		lower := p.lower(i)
		forkBranch := "the default branch"
		if lower.Number != 0 {
			forkBranch = fmt.Sprintf("#%d's head", lower.Number)
		}
		switch {
		case len(p.forks[i]) != 1:
			statuses[i] = Status{Number: c.Number, Class: ClassForkPoints, Do: DoMergeBaseBranch, Members: []int{}, Files: []string{},
				Reason: fmt.Sprintf("has %d merge bases with %s, so no merge base names what it changes: merge its base branch", len(p.forks[i]), forkBranch)}
		case !p.merged[i].Clean():
			status := Status{Number: c.Number, Class: ClassBaseConflict, Do: DoMergeBase, Members: []int{}, Files: p.merged[i].Conflicts,
				Reason: "conflicts with the base in " + fileList(p.merged[i].Conflicts)}
			if c.BaseBranch != "" && c.BaseBranch != p.in.DefaultBranch {
				status.Do, status.Members = DoMergeBaseBranch, []int{lower.Number}
				status.Reason = fmt.Sprintf("conflicts with #%d merged onto the base in %s: merge %s",
					lower.Number, fileList(status.Files), c.BaseBranch)
			}
			statuses[i] = status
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
		Edges: []Edge{}, Rounds: []Round{},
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
	merges, err := p.mergeOntoChain(ctx, grouping.Chain.Head, probe, first.set)
	if err != nil {
		return Grouping{}, err
	}
	onHead := make(map[int]*Merge, len(probe))
	for k, i := range probe {
		onHead[i] = &merges[k]
	}
	for _, i := range later {
		statuses[i] = p.laterStatus(i, round[i], first.set, onHead[i])
	}
	grouping.Candidates = statuses
	slices.SortFunc(grouping.Candidates, func(x, y Status) int { return cmp.Compare(x.Number, y.Number) })
	return grouping, nil
}

func (p *planner) probeHeads(ctx context.Context, riding []int) (bitset, error) {
	layers := make([][]int, 1)
	for _, i := range riding {
		for len(layers) <= p.depth[i] {
			layers = append(layers, nil)
		}
		layers[p.depth[i]] = append(layers[p.depth[i]], i)
	}
	tried, clean := newBitset(p.n), newBitset(p.n)
	for _, layer := range layers {
		layer = slices.DeleteFunc(layer, func(i int) bool { return p.below[i] >= 0 && !clean.has(p.below[i]) })
		if err := p.each(ctx, len(layer), func(ctx context.Context, k int) error {
			return p.probeHead(ctx, layer[k])
		}); err != nil {
			return nil, err
		}
		for _, i := range layer {
			tried.set(i)
			if len(p.forks[i]) == 1 && p.merged[i].Clean() {
				clean.set(i)
			}
		}
	}
	return tried, nil
}

func (p *planner) lower(i int) Landed {
	if j := p.below[i]; j >= 0 {
		c := p.cands[j]
		return Landed{Number: c.Number, Head: c.Head, HeadBranch: c.HeadBranch}
	}
	return p.landedBelow[i]
}

func (p *planner) probeHead(ctx context.Context, i int) error {
	c, lower := p.cands[i], p.lower(i)
	onto, from := p.in.Base, p.in.Main
	if lower.Number != 0 {
		from = lower.Head
	}
	forks, err := p.git.ForkPoints(ctx, from, c.Head)
	if err != nil {
		return fmt.Errorf("find #%d's fork point: %w", c.Number, err)
	}
	p.forks[i] = forks
	if len(forks) != 1 {
		return nil
	}
	mergeBase := forks[0]
	if lower.Number == 0 {
		if p.forks[i][0], err = p.syntheticFork(ctx, c, mergeBase); err != nil {
			return err
		}
		mergeBase = p.forks[i][0]
	} else {
		if b := p.below[i]; b >= 0 {
			if onto, err = p.onBase(ctx, b); err != nil {
				return err
			}
		}
		m, err := p.stackMergeBase(ctx, i, mergeBase)
		if err != nil {
			return err
		}
		if !m.Clean() {
			p.merged[i] = m
			return nil
		}
		if m.Tree == "" {
			p.forks[i] = nil
			return nil
		}
		mergeBase, p.stackBase[i] = m.Tree, m.Tree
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
	}
	if b := p.below[i]; b >= 0 {
		changes, err = p.git.Changes(ctx, p.merged[b].Tree, p.merged[i].Tree)
		if err != nil {
			return fmt.Errorf("list the paths #%d changes over #%d: %w", c.Number, p.cands[b].Number, err)
		}
	}
	for _, change := range changes {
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

func (p *planner) syntheticFork(ctx context.Context, c Candidate, mainFork string) (string, error) {
	if p.in.Base == p.in.Main {
		return mainFork, nil
	}
	forks, err := p.git.ForkPoints(ctx, p.in.Base, c.Head)
	if err != nil {
		return "", fmt.Errorf("find #%d's fork point from the synthetic base: %w", c.Number, err)
	}
	if len(forks) == 1 && forks[0] != mainFork {
		holds, err := p.git.Contains(ctx, forks[0], mainFork)
		if err != nil {
			return "", fmt.Errorf("check #%d's synthetic fork point against its main fork point: %w", c.Number, err)
		}
		if holds {
			return forks[0], nil
		}
	}
	return mainFork, nil
}

// If the upper layer merged newer upstream commits, include those in its merge base so the
// upper layer does not appear to change those files again. If Git cannot compute that base
// cleanly, a different base could silently discard an approved change.
func (p *planner) stackMergeBase(ctx context.Context, i int, fork string) (Merge, error) {
	c := p.cands[i]
	mainForks, err := p.git.ForkPoints(ctx, p.in.Main, c.Head)
	if err != nil {
		return Merge{}, fmt.Errorf("find #%d's fork point from the default branch: %w", c.Number, err)
	}
	if len(mainForks) != 1 {
		return Merge{}, nil
	}
	upstream, err := p.syntheticFork(ctx, c, mainForks[0])
	if err != nil {
		return Merge{}, err
	}
	// The entire synthetic base already represents a landed lower layer. Recreating that
	// layer on top of this base would reintroduce changes the upper may have resolved.
	if p.below[i] < 0 && upstream == p.in.Base && p.in.Base != p.in.Main {
		return Merge{Tree: upstream}, nil
	}
	holds, err := p.git.Contains(ctx, fork, upstream)
	if err != nil {
		return Merge{}, fmt.Errorf("check #%d's lower fork point: %w", c.Number, err)
	}
	if holds {
		return Merge{Tree: fork}, nil
	}
	forkForks, err := p.git.ForkPoints(ctx, upstream, fork)
	if err != nil {
		return Merge{}, fmt.Errorf("find the upstream fork point of #%d's lower fork point: %w", c.Number, err)
	}
	if len(forkForks) != 1 {
		return Merge{}, nil
	}
	m, err := p.git.Merge(ctx, upstream, fork, forkForks[0])
	if err != nil {
		return Merge{}, fmt.Errorf("merge #%d's lower fork point onto the upstream commits it merged: %w", c.Number, err)
	}
	return m, nil
}
