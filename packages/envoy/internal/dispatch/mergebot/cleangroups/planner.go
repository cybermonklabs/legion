package cleangroups

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
)

type planner struct {
	git          Git
	in           Input
	opts         Options
	cands        []Candidate // in tie order: rank, then number
	n            int
	index        map[int]int // by number
	after        [][]int     // after[i]: the candidates i's After names, and the one whose branch it is based on
	baseOf       []int
	depth        []int
	landed       map[int]Landed
	landedByHead map[string][]Landed
	landedBelow  [][]Landed
	stackRefusal []*Status

	// forks[i]: i's merge bases with what it is based on: Main, or baseOf's head. Once i is
	// probed, the first is the merge base it merges over, empty for git's own over several.
	forks     [][]string
	merged    []Merge    // each candidate merged onto the base with its active lower layers
	paths     [][]string // the paths each candidate merged onto the base changes
	adds      [][]string // the paths it adds
	stacked   [][]int    // stacked[i]: the candidates whose heads i's head holds
	unlanded  [][]int    // unlanded[i]: the open pull requests, no candidates, whose heads i's head holds
	stackBase []string   // merge base including the lower layers

	// mainFork[i]: i's fork from Main, over which its squash onto the default branch merges, for a
	// stacked layer once the layers below it have landed and it targets the default branch.
	mainFork []string
	// tangled[i]: for a candidate that merges over git's virtual base of the two forks it shares
	// with a synthetic base, the files the two forks conflict in where it wrote nothing of its own.
	tangled []map[string]bool
	// squashDiffers[i]: i's probe gave a tree its squash onto the default branch would not give.
	squashDiffers []bool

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
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Number, b.Number))
	})
	n := len(cands)
	p := &planner{
		git: git, in: in, opts: opts, cands: cands, n: n, index: make(map[int]int, n), after: make([][]int, n),
		baseOf: make([]int, n), depth: make([]int, n),
		landed: make(map[int]Landed, len(in.Landed)), landedBelow: make([][]Landed, n),
		landedByHead: make(map[string][]Landed, len(in.Landed)), stackRefusal: make([]*Status, n),
		forks: make([][]string, n), merged: make([]Merge, n), paths: make([][]string, n), adds: make([][]string, n),
		stacked: make([][]int, n), unlanded: make([][]int, n), stackBase: make([]string, n),
		mainFork: make([]string, n), tangled: make([]map[string]bool, n), squashDiffers: make([]bool, n),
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
		if !objectID(landed.Commit) {
			return nil, refuse("cleangroups: #%d's squash commit %q is not a whole commit ID", landed.Number, landed.Commit)
		}
		if _, ok := p.landed[landed.Number]; ok {
			return nil, refuse("cleangroups: landed pull request #%d is listed twice", landed.Number)
		}
		if _, ok := p.index[landed.Number]; ok {
			return nil, refuse("cleangroups: #%d is both landed and a candidate", landed.Number)
		}
		p.landed[landed.Number] = landed
		p.landedByHead[landed.Head] = append(p.landedByHead[landed.Head], landed)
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
		switch {
		case p.stackRefusal[i] != nil:
			statuses[i] = *p.stackRefusal[i]
		case len(p.forks[i]) != 1:
			statuses[i] = p.forkPointStatus(i, len(p.forks[i]), lower)
		case p.squashDiffers[i]:
			statuses[i] = Status{Number: c.Number, Class: ClassBaseConflict, Do: DoMergeBase, Members: []int{}, Files: p.merged[i].Conflicts,
				Reason: "its squash onto the default branch, merged over its fork from that branch, would not make the tree the plan tests, in " +
					fileList(p.merged[i].Conflicts) + ": merge the current base once it has landed on the default branch"}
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

	required, unmet := p.roundOneRequirements(pool)
	first, err := p.firstRound(ctx, pool, required)
	if err != nil {
		return Grouping{}, err
	}
	grouping.Chain, grouping.Moved, grouping.Repaired = first.chain, first.moved, p.numbers(first.repaired)
	newest := maps.Clone(p.newest)
	from := map[string]int{}
	round := make([]int, p.n)
	if len(first.members) > 0 || len(unmet) > 0 {
		// An empty first round still has to report its unavailable reservations.
		grouping.Rounds = append(grouping.Rounds, Round{Round: 1, Members: p.numbers(first.members), Parts: first.parts,
			Renumbers: p.renumbers(first.members, newest, from), Approximate: first.approximate, UnmetRequired: unmet})
	}
	for _, i := range first.members {
		round[i] = 1
		statuses[i] = Status{Number: p.cands[i].Number, Round: 1, Class: ClassRound1, Do: DoNothing, Members: []int{}, Files: []string{}, Reason: "rides round 1"}
	}
	rest := pool.clone()
	rest.andNot(first.set)
	later := rest.members()
	promoted := p.roundTwoRequirements(rest, first.moved)
	for !rest.empty() {
		chosen, parts := p.solveRound(rest, promoted)
		order := p.landingOrder(chosen, promoted)
		promoted = nil
		number := len(grouping.Rounds) + 1
		for _, i := range order {
			round[i] = number
		}
		grouping.Rounds = append(grouping.Rounds, Round{Round: number, Members: p.numbers(order), Parts: parts,
			Renumbers: p.renumbers(order, newest, from), Approximate: p.approximation(parts)})
		rest.andNot(chosen)
	}

	// The chain head is a useful test of the upper layer only after it includes all active lowers.
	var probe []int
	for _, i := range later {
		if p.stackAnc[i].subsetOf(first.set) {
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

// Each layer can use the measured bases from the preceding depths. A failed lower's
// dependents are not probed, so no fold can read a base that was refused.
func (p *planner) probeHeads(ctx context.Context, riding []int) (bitset, error) {
	layers := make([][]int, 1)
	tried, clean := newBitset(p.n), newBitset(p.n)
	for _, i := range riding {
		if p.refuseMixedStack(i) {
			tried.set(i)
			continue
		}
		for len(layers) <= p.depth[i] {
			layers = append(layers, nil)
		}
		layers[p.depth[i]] = append(layers[p.depth[i]], i)
	}
	for _, layer := range layers {
		layer = slices.DeleteFunc(layer, func(i int) bool { return !p.stackAnc[i].subsetOf(clean) })
		if err := p.each(ctx, len(layer), func(ctx context.Context, k int) error {
			return p.probeHead(ctx, layer[k])
		}); err != nil {
			return nil, err
		}
		for _, i := range layer {
			tried.set(i)
			if len(p.forks[i]) == 1 && p.merged[i].Tree != "" && p.merged[i].Clean() {
				clean.set(i)
			}
		}
	}
	return tried, nil
}

func (p *planner) lower(i int) Landed {
	if p.baseOf[i] == onLanded {
		return p.landedBelow[i][0]
	}
	if j := p.below[i]; j >= 0 {
		return p.activeLower(j)
	}
	if len(p.landedBelow[i]) != 0 {
		return p.landedBelow[i][0]
	}
	return Landed{}
}

func (p *planner) activeLower(j int) Landed {
	c := p.cands[j]
	return Landed{Number: c.Number, Head: c.Head, HeadBranch: c.HeadBranch}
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
		p.mainFork[i] = mergeBase
		bf, shared, err := p.syntheticFork(ctx, i, mergeBase)
		if err != nil {
			return err
		}
		switch {
		case bf != "":
			mergeBase, p.forks[i][0] = bf, bf
		case len(shared) > 1:
			mergeBase, p.forks[i][0] = "", ""
			if err := p.readTangle(ctx, i, shared); err != nil {
				return err
			}
		}
	} else {
		m, err := p.stackMergeBase(ctx, i, lower, mergeBase)
		if err != nil {
			return err
		}
		if p.stackRefusal[i] != nil {
			return nil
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
		m, err = p.stackOnBase(ctx, i)
		if err != nil {
			return err
		}
		if !m.Clean() {
			p.merged[i] = m
			return nil
		}
		onto = m.Tree
	}
	if p.merged[i], p.squashDiffers[i], err = p.mergeHead(ctx, onto, i, mergeBase); err != nil {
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
	if onto != p.in.Base {
		changes, err = p.git.Changes(ctx, onto, p.merged[i].Tree)
		if err != nil {
			return fmt.Errorf("list the paths #%d changes over its lower layers: %w", c.Number, err)
		}
	}
	for _, change := range changes {
		if change.Added {
			p.adds[i] = append(p.adds[i], change.Path)
		}
	}
	return nil
}

func (p *planner) stackOnBase(ctx context.Context, i int) (Merge, error) {
	chain := Chain{Head: p.in.Base}
	b := p.below[i]
	if p.stackAnc[i].empty() {
		return Merge{Tree: chain.Head}, nil
	}
	if b >= 0 && p.stackAnc[i].count() == p.stackAnc[b].count()+1 {
		if err := p.extend(ctx, &chain, b, p.merged[b].Tree); err != nil {
			return Merge{}, err
		}
		return Merge{Tree: chain.Head}, nil
	}
	in := newBitset(p.n)
	for _, j := range p.landingOrder(p.stackAnc[i], nil) {
		m, err := p.link(ctx, &chain, in, j)
		if err != nil || !m.Clean() {
			return m, err
		}
	}
	return Merge{Tree: chain.Head}, nil
}

// syntheticFork answers the candidate's one shared fork with a synthetic base where it is newer
// than the candidate's main fork, else its shared forks where it has several.
func (p *planner) syntheticFork(ctx context.Context, i int, mainFork string) (string, []string, error) {
	if p.in.Base == p.in.Main {
		return "", nil, nil
	}
	c := p.cands[i]
	forks, err := p.git.ForkPoints(ctx, p.in.Base, c.Head)
	if err != nil {
		return "", nil, fmt.Errorf("find #%d's fork point from the synthetic base: %w", c.Number, err)
	}
	if len(forks) == 1 {
		if forks[0] == mainFork {
			return "", nil, nil
		}
		holds, err := p.git.Contains(ctx, forks[0], mainFork)
		if err != nil {
			return "", nil, fmt.Errorf("check #%d's synthetic fork point against its main fork point: %w", c.Number, err)
		}
		if holds {
			return forks[0], nil, nil
		}
	}
	if landed := p.landedBelow[i]; len(landed) != 0 {
		p.refuseLandedStack(i, landed[0].Number, "has no single shared fork with the base at or after its default-branch fork")
		return "", nil, nil
	}
	if len(forks) > 1 {
		return "", forks, nil
	}
	return "", nil, nil
}

// A candidate that merged chain commits is credited over its main fork with every change of the
// chains it merged, so it merges over git's virtual base of its shared forks instead. Two forks
// that resolved the same lines apart leave conflict markers in that virtual base, and git reports
// a conflict there whatever either side holds. readTangle lists those files where the candidate
// holds one fork's version and no commit of its own since the forks changed them, but for a merge
// that kept one parent's version: it wrote nothing of its own in them. git folds more than two
// forks into its virtual base one after another; such a candidate gets no list.
func (p *planner) readTangle(ctx context.Context, i int, forks []string) error {
	if len(forks) != 2 {
		return nil
	}
	c := p.cands[i]
	m, err := p.chainMerge(ctx, forks[0], forks[1], "")
	if err != nil {
		return fmt.Errorf("merge #%d's shared forks with each other: %w", c.Number, err)
	}
	if m.Clean() {
		return nil
	}
	var changed [2]map[string]bool
	for k, fork := range forks {
		changes, err := p.git.Changes(ctx, fork, c.Head)
		if err != nil {
			return fmt.Errorf("list the paths #%d changes over its shared fork %s: %w", c.Number, fork, err)
		}
		changed[k] = make(map[string]bool, len(changes))
		for _, change := range changes {
			changed[k][change.Path] = true
		}
	}
	tangled := map[string]bool{}
	for _, file := range m.Conflicts {
		if changed[0][file] && changed[1][file] {
			continue
		}
		edited, err := p.git.Edited(ctx, c.Head, forks, file)
		if err != nil {
			return fmt.Errorf("read whether #%d edited %s after its shared forks: %w", c.Number, file, err)
		}
		if !edited {
			tangled[file] = true
		}
	}
	p.tangled[i] = tangled
	return nil
}

// mergeHead merges i's head onto onto over mergeBase, for its probe, round 1's chain and the later
// rounds alike. It also answers whether the merge, though clean, is not what i's squash onto the
// default branch would make, and then the files where they differ as conflicts.
func (p *planner) mergeHead(ctx context.Context, onto string, i int, mergeBase string) (Merge, bool, error) {
	head, mainFork := p.cands[i].Head, p.mainFork[i]
	m, err := p.chainMerge(ctx, onto, head, mergeBase)
	if err != nil {
		return Merge{}, false, err
	}
	used := mergeBase
	if !m.Clean() && len(p.tangled[i]) > 0 {
		alt, err := p.untangle(ctx, onto, i, m)
		if err != nil {
			return Merge{}, false, err
		}
		if alt.Clean() {
			m, used = alt, mainFork
		}
	}
	if p.in.Base == p.in.Main || mainFork == "" || used == mainFork || !m.Clean() {
		return m, false, nil
	}
	squash, err := p.chainMerge(ctx, onto, head, mainFork)
	switch {
	case err != nil:
		return Merge{}, false, err
	case !squash.Clean():
		return squash, true, nil
	case squash.Tree == m.Tree:
		return m, false, nil
	}
	changes, err := p.git.Changes(ctx, m.Tree, squash.Tree)
	if err != nil {
		return Merge{}, false, err
	}
	files := make([]string, 0, len(changes))
	for _, change := range changes {
		files = append(files, change.Path)
	}
	slices.Sort(files)
	return Merge{Conflicts: slices.Compact(files)}, true, nil
}

// untangle answers the merge over i's main fork in place of m, git's conflicted merge over i's two
// shared forks, only where m conflicts in tangled files alone, and the merge over the main fork is
// clean, keeps onto's version of each of those files and equals m in every other file. Over the
// main fork a change i holds from a shared fork is no change, so it would drop a revert of i's own
// that git's merge keeps.
func (p *planner) untangle(ctx context.Context, onto string, i int, m Merge) (Merge, error) {
	conflicted := make(map[string]bool, len(m.Conflicts))
	for _, file := range m.Conflicts {
		if !p.tangled[i][file] {
			return m, nil
		}
		conflicted[file] = true
	}
	if m.Marked == "" {
		return m, nil
	}
	alt, err := p.chainMerge(ctx, onto, p.cands[i].Head, p.mainFork[i])
	if err != nil || !alt.Clean() {
		return m, err
	}
	others, err := p.git.Changes(ctx, m.Marked, alt.Tree)
	if err != nil {
		return Merge{}, err
	}
	for _, change := range others {
		if !conflicted[change.Path] {
			return m, nil
		}
	}
	kept, err := p.git.Changes(ctx, onto, alt.Tree)
	if err != nil {
		return Merge{}, err
	}
	for _, change := range kept {
		if conflicted[change.Path] {
			return m, nil
		}
	}
	return alt, nil
}

func (p *planner) refuseLandedStack(i, lower int, why string) {
	p.stackRefusal[i] = &Status{Number: p.cands[i].Number, Class: ClassBaseConflict, Do: DoMergeBase, Members: []int{lower}, Files: []string{},
		Reason: why + ": merge the current base once it has landed on the default branch"}
}

func (p *planner) forkPointStatus(i, count int, lower Landed) Status {
	status := Status{Number: p.cands[i].Number, Class: ClassForkPoints, Do: DoMergeMain, Members: []int{}, Files: []string{}}
	from, target := "the default branch", "the default branch"
	if lower.Number != 0 {
		status.Do, status.Members = DoMergeBaseBranch, []int{lower.Number}
		from, target = fmt.Sprintf("#%d's head", lower.Number), branchToMerge(lower)
		if lower.HeadBranch != "" {
			from += " (" + target + ")"
		}
	} else if p.in.DefaultBranch != "" {
		target += " (" + p.in.DefaultBranch + ")"
	}
	status.Reason = fmt.Sprintf("has %d merge bases with %s: merge %s", count, from, target)
	return status
}

// Fold the lower fork points rather than crediting the upper with their changes. If that
// cannot be done cleanly, a different base could silently discard an approved edit.
func (p *planner) stackMergeBase(ctx context.Context, i int, lower Landed, fork string) (Merge, error) {
	c := p.cands[i]
	mainForks, err := p.git.ForkPoints(ctx, p.in.Main, c.Head)
	if err != nil {
		return Merge{}, fmt.Errorf("find #%d's fork point from the default branch: %w", c.Number, err)
	}
	if len(mainForks) != 1 {
		status := p.forkPointStatus(i, len(mainForks), Landed{})
		p.stackRefusal[i] = &status
		return Merge{}, nil
	}
	mainFork := mainForks[0]
	p.mainFork[i] = mainFork
	bf, _, err := p.syntheticFork(ctx, i, mainFork)
	if err != nil || p.stackRefusal[i] != nil {
		return Merge{}, err
	}
	start, err := p.landedStackStart(ctx, i, mainFork, bf)
	if err != nil || p.stackRefusal[i] != nil {
		return Merge{}, err
	}
	if start != "" {
		return p.foldActiveStack(ctx, i, start, fork)
	}
	olderBase := ""
	if j := p.baseOf[i]; j >= 0 && fork != lower.Head {
		older := lower
		older.Head = fork
		olderBase, err = p.olderActiveBase(ctx, i, j, older)
		if err != nil || olderBase == "" {
			return Merge{}, err
		}
	}
	tips, err := p.stackTips(ctx, i, lower, fork)
	if err != nil {
		return Merge{}, err
	}
	tipFork := func(tip Landed) (string, error) {
		if olderBase != "" && tip.Number == lower.Number {
			return olderBase, nil
		}
		points, err := p.git.ForkPoints(ctx, mainFork, tip.Head)
		if err != nil || len(points) != 1 {
			return "", err
		}
		return points[0], nil
	}
	if len(tips) == 1 {
		holds, err := p.git.Contains(ctx, tips[0].Head, mainFork)
		if err != nil {
			return Merge{}, fmt.Errorf("check #%d's lower fork point: %w", c.Number, err)
		}
		if holds {
			return Merge{Tree: tips[0].Head}, nil
		}
		base, err := tipFork(tips[0])
		if err != nil {
			return Merge{}, fmt.Errorf("find #%d's lower fork point from upstream: %w", c.Number, err)
		}
		if base == "" {
			return Merge{}, nil
		}
		m, err := p.chainMerge(ctx, mainFork, tips[0].Head, base)
		if err != nil {
			return Merge{}, fmt.Errorf("merge #%d's lower layer onto its upstream fork: %w", c.Number, err)
		}
		return m, nil
	}
	bases := make([]string, len(tips))
	foldBase := ""
	for k, tip := range tips {
		base, err := tipFork(tip)
		if err != nil {
			return Merge{}, fmt.Errorf("find #%d's lower layer #%d fork point from main: %w", c.Number, tip.Number, err)
		}
		if base == "" {
			return Merge{}, nil
		}
		bases[k] = base
		switch {
		case foldBase == "":
			foldBase = base
		case foldBase == base || foldBase == mainFork:
		default:
			holds, err := p.git.Contains(ctx, base, foldBase)
			if err != nil {
				return Merge{}, fmt.Errorf("order #%d's lower fork points: %w", c.Number, err)
			}
			if holds {
				foldBase = base
			} else if holds, err := p.git.Contains(ctx, foldBase, base); err != nil {
				return Merge{}, fmt.Errorf("order #%d's lower fork points: %w", c.Number, err)
			} else if !holds {
				// The upper's main fork contains both sides of the default branch.
				foldBase = mainFork
			}
		}
	}
	merged, err := p.foldLowers(ctx, c.Number, foldBase, tips, bases)
	if err != nil || !merged.Clean() || foldBase == mainFork {
		return merged, err
	}
	merged, err = p.git.MergeTrees(ctx, foldBase, mainFork, merged.Tree)
	if err != nil {
		return Merge{}, fmt.Errorf("normalize #%d's folded lower layers onto its main fork: %w", c.Number, err)
	}
	return merged, nil
}

func (p *planner) foldLowers(ctx context.Context, number int, onto string, tips []Landed, bases []string) (Merge, error) {
	merged := Merge{Tree: onto}
	for k, tip := range tips {
		var err error
		merged, err = p.chainMerge(ctx, onto, tip.Head, bases[k])
		if err != nil {
			return Merge{}, fmt.Errorf("fold lower layer #%d into #%d's merge base: %w", tip.Number, number, err)
		}
		if !merged.Clean() {
			return merged, nil
		}
		if k+1 < len(tips) {
			onto, err = p.git.Commit(ctx, onto, merged.Tree, tip.Number, tip.Head)
			if err != nil {
				return Merge{}, fmt.Errorf("commit lower layer #%d for #%d's merge base: %w", tip.Number, number, err)
			}
		}
	}
	return merged, nil
}

func (p *planner) stackTips(ctx context.Context, i int, lower Landed, fork string) ([]Landed, error) {
	lower.Head = fork
	heads := []Landed{lower}
	for _, j := range p.stacked[i] {
		if p.cands[j].Number != lower.Number {
			heads = append(heads, p.activeLower(j))
		}
	}
	if len(heads) <= 1 {
		return heads, nil
	}
	slices.SortFunc(heads, func(a, b Landed) int { return cmp.Compare(a.Number, b.Number) })
	tips := heads[:0]
nextHead:
	for _, head := range heads {
		for k := 0; k < len(tips); {
			other := tips[k]
			if head.Head == other.Head {
				continue nextHead
			}
			covered, err := p.git.Contains(ctx, other.Head, head.Head)
			if err != nil {
				return nil, fmt.Errorf("compare lower layers #%d and #%d: %w", other.Number, head.Number, err)
			}
			if covered {
				continue nextHead
			}
			covers, err := p.git.Contains(ctx, head.Head, other.Head)
			if err != nil {
				return nil, fmt.Errorf("compare lower layers #%d and #%d: %w", head.Number, other.Number, err)
			}
			if covers {
				tips = slices.Delete(tips, k, k+1)
			} else {
				k++
			}
		}
		tips = append(tips, head)
	}
	return tips, nil
}

// A landed lower must be present at the measured fork. Folding its original head could
// restore changes reverted by a later squash or hide an edit approved in the upper.
func (p *planner) landedStackStart(ctx context.Context, i int, mainFork, chainFork string) (string, error) {
	start := chainFork
	if start == "" {
		if len(p.landedBelow[i]) == 0 {
			return "", nil
		}
		start = mainFork
	}
nextHead:
	for _, lower := range p.landedBelow[i] {
		for _, record := range p.landedByHead[lower.Head] {
			holds, err := p.git.Contains(ctx, start, record.Commit)
			if err != nil {
				return "", fmt.Errorf("check #%d's fork for #%d's squash: %w", p.cands[i].Number, record.Number, err)
			}
			if holds {
				continue nextHead
			}
		}
		p.refuseLandedStack(i, lower.Number, fmt.Sprintf("does not hold #%d's squash", lower.Number))
		return "", nil
	}
	return start, nil
}

func (p *planner) refuseMixedStack(i int) bool {
	if len(p.in.Landed) == 0 || p.depth[i] == 0 {
		return false
	}
	for k, word := range p.stackAnc[i] {
		for ; word != 0; word &= word - 1 {
			j := k<<6 + bits.TrailingZeros64(word)
			landed := p.landedBelow[j]
			if len(landed) == 0 {
				continue
			}
			lower := p.cands[j].Number
			p.stackRefusal[i] = &Status{Number: p.cands[i].Number, Class: ClassBaseConflict, Do: DoMergeMain, Members: []int{lower}, Files: []string{},
				Reason: fmt.Sprintf("its lower layer #%d is itself on landed #%d: once #%d has landed on the default branch, merge the default branch",
					lower, landed[0].Number, lower)}
			return true
		}
	}
	return false
}

func branchToMerge(lower Landed) string {
	if lower.HeadBranch != "" {
		return "branch " + lower.HeadBranch
	}
	return fmt.Sprintf("#%d's branch", lower.Number)
}

func (p *planner) refuseOlderActive(i int, lower Landed, why string) {
	p.stackRefusal[i] = &Status{Number: p.cands[i].Number, Class: ClassBaseConflict, Do: DoMergeBaseBranch, Members: []int{lower.Number}, Files: []string{},
		Reason: fmt.Sprintf("branched from an older revision of #%d (%s): merge %s", lower.Number, why, branchToMerge(lower))}
}

func (p *planner) olderActiveBase(ctx context.Context, i, j int, older Landed) (string, error) {
	if p.stackBase[j] != "" {
		p.refuseOlderActive(i, older, "its current head is stacked")
		return "", nil
	}
	// An old revision can contain earlier squashes absent from Main.
	if p.in.Base != p.in.Main {
		p.refuseOlderActive(i, older, "the base is a synthetic chain")
		return "", nil
	}
	// The current head's base can include upstream changes the old revision never merged.
	points, err := p.git.ForkPoints(ctx, p.in.Main, older.Head)
	if err != nil {
		return "", fmt.Errorf("find the historical fork of lower layer #%d for #%d: %w", older.Number, p.cands[i].Number, err)
	}
	if len(points) != 1 {
		p.refuseOlderActive(i, older, fmt.Sprintf("the older revision has %d merge bases with the default branch", len(points)))
		return "", nil
	}
	return points[0], nil
}

func (p *planner) foldActiveStack(ctx context.Context, i int, fork, branchFork string) (Merge, error) {
	lowers := p.stackAnc[i].members()
	slices.SortFunc(lowers, func(a, b int) int {
		return cmp.Or(cmp.Compare(p.depth[a], p.depth[b]), cmp.Compare(p.cands[a].Number, p.cands[b].Number))
	})
	c := p.cands[i]
	var pending []Landed
	var bases []string
	for _, j := range lowers {
		tip := p.activeLower(j)
		if j == p.baseOf[i] {
			tip.Head = branchFork
		} else if _, held := slices.BinarySearch(p.stacked[i], j); !held {
			points, err := p.git.ForkPoints(ctx, c.Head, tip.Head)
			if err != nil {
				return Merge{}, fmt.Errorf("find #%d's shared point with lower layer #%d: %w", c.Number, tip.Number, err)
			}
			if len(points) != 1 {
				status := p.forkPointStatus(i, len(points), tip)
				p.stackRefusal[i] = &status
				return Merge{}, nil
			}
			tip.Head = points[0]
		}
		base := p.stackBase[j]
		switch {
		case tip.Head != p.cands[j].Head:
			var err error
			base, err = p.olderActiveBase(ctx, i, j, tip)
			if err != nil || base == "" {
				return Merge{}, err
			}
		case base == "":
			base = p.forks[j][0]
		}
		holds, err := p.git.Contains(ctx, fork, tip.Head)
		if err != nil {
			return Merge{}, fmt.Errorf("check #%d's fork against lower layer #%d: %w", c.Number, tip.Number, err)
		}
		if holds {
			continue
		}
		pending = append(pending, tip)
		bases = append(bases, base)
	}
	return p.foldLowers(ctx, c.Number, fork, pending, bases)
}
