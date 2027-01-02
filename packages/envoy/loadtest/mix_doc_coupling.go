package main

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"sync/atomic"
)

const mixDocBasis = "a chosen reconstruction from the day's route-wide owner and slug marginals over the copy's held documents, not the day's recorded joint distribution"

const (
	mixDocTop           = "top"
	mixDocTail          = "tail"
	mixDocUnrepresented = "unrepresented"
)

type mixDocClass struct {
	kind   string
	source string
	image  string
	weight float64
}

type mixDocPair struct {
	owner, slug, doc int
}

type mixDocShare struct {
	Class    string  `json:"class"`
	Source   string  `json:"source,omitempty"`
	Weight   float64 `json:"weight"`
	Feasible float64 `json:"feasible"`
	Offered  int64   `json:"offered"`
	Sent     int64   `json:"sent"`
}

type mixDocReport struct {
	Entry    string        `json:"entry"`
	Basis    string        `json:"basis"`
	Feasible float64       `json:"feasible_mass"`
	Deficit  float64       `json:"deficit"`
	Offered  int64         `json:"offered"`
	Sent     int64         `json:"sent"`
	Owners   []mixDocShare `json:"owners"`
	Slugs    []mixDocShare `json:"slugs"`
}

type mixDocCoupling struct {
	owners, slugs         []mixDocClass
	pairs                 []mixDocPair
	pairCum               []float64
	sent                  float64
	ownerRest, slugRest   []float64
	ownerRows, slugRows   []mixDocShare
	ownerRowOf, slugRowOf map[string]int
}

const (
	mixDocUnits     = int64(1) << 40
	mixDocSweeps    = 10000
	mixDocTolerance = 1e-10
	mixDocSettled   = 1000
	mixDocNear      = 1e-3
	mixDocRoundoff  = 1e-9
)

func mixDocClasses(spread mixKeySpread, tail []string, image func(key string) string) []mixDocClass {
	var out []mixDocClass
	cum := 0.0
	for _, kw := range spread.Top {
		from := min(cum, 1)
		cum += kw.Weight
		if w := min(cum, 1) - from; w > 0 {
			out = append(out, mixDocClass{kind: mixDocTop, source: kw.Key, image: image(kw.Key), weight: w})
		}
	}
	rest := 1 - min(cum, 1)
	switch {
	case rest <= mixDocRoundoff:
	case len(tail) == 0:
		out = append(out, mixDocClass{kind: mixDocUnrepresented, weight: rest})
	default:
		for _, key := range tail {
			out = append(out, mixDocClass{kind: mixDocTail, source: key, image: key, weight: rest / float64(len(tail))})
		}
	}
	return out
}

func newMixDocCoupling(owners, slugs []mixDocClass, docs map[string][]mixDoc) (*mixDocCoupling, error) {
	c := &mixDocCoupling{owners: owners, slugs: slugs}
	ownerUnits, slugUnits := apportionMixDocUnits(owners), apportionMixDocUnits(slugs)
	slugOf := make(map[string]int, len(slugs))
	for j, class := range slugs {
		if class.image != "" && slugUnits[j] > 0 {
			slugOf[class.image] = j
		}
	}
	slugNode := func(j int) int { return 1 + len(owners) + j }
	source, sink := 0, 1+len(owners)+len(slugs)
	flow := newMixFlow(sink + 1)
	type edge struct {
		pair mixDocPair
		id   int
	}
	var edges []edge
	for i, class := range owners {
		flow.add(source, 1+i, ownerUnits[i])
		if ownerUnits[i] == 0 {
			continue
		}
		for k, doc := range docs[class.image] {
			if j, ok := slugOf[doc.slug]; ok {
				edges = append(edges, edge{pair: mixDocPair{owner: i, slug: j, doc: k}, id: flow.add(1+i, slugNode(j), mixDocUnits)})
			}
		}
	}
	for j := range slugs {
		flow.add(slugNode(j), sink, slugUnits[j])
	}
	flow.max(source, sink)
	reached := slices.Clone(flow.level)
	component := flow.components()
	p, q := make([]float64, len(owners)), make([]float64, len(slugs))
	for i := range owners {
		p[i] = float64(ownerUnits[i]) / float64(mixDocUnits)
	}
	for j := range slugs {
		q[j] = float64(slugUnits[j]) / float64(mixDocUnits)
	}
	var usable []mixDocPair
	for _, e := range edges {
		if flow.edges[e.id^1].cap > 0 || component[1+e.pair.owner] == component[slugNode(e.pair.slug)] {
			usable = append(usable, e.pair)
		}
	}
	rowEqual := func(i int) bool { return reached[1+i] < 0 }
	colEqual := func(j int) bool { return reached[slugNode(j)] >= 0 }
	byOwner, bySlug := make([][]int, len(owners)), make([][]int, len(slugs))
	for at, pair := range usable {
		byOwner[pair.owner] = append(byOwner[pair.owner], at)
		bySlug[pair.slug] = append(bySlug[pair.slug], at)
	}
	a, b := make([]float64, len(owners)), make([]float64, len(slugs))
	for i := range a {
		a[i] = 1
	}
	for j := range b {
		b[j] = 1
	}
	kernel := func(pair mixDocPair) float64 { return p[pair.owner] * q[pair.slug] }
	for sweep := 0; ; sweep++ {
		for i, ats := range byOwner {
			if len(ats) == 0 {
				continue
			}
			row := 0.0
			for _, at := range ats {
				row += kernel(usable[at]) * b[usable[at].slug]
			}
			if a[i] = p[i] / row; !rowEqual(i) {
				a[i] = min(1, a[i])
			}
		}
		for j, ats := range bySlug {
			if len(ats) == 0 {
				continue
			}
			col := 0.0
			for _, at := range ats {
				col += kernel(usable[at]) * a[usable[at].owner]
			}
			if b[j] = q[j] / col; !colEqual(j) {
				b[j] = min(1, b[j])
			}
		}
		worst := 0.0
		for i, ats := range byOwner {
			if len(ats) == 0 {
				continue
			}
			row := 0.0
			for _, at := range ats {
				row += kernel(usable[at]) * a[i] * b[usable[at].slug]
			}
			gap := row/p[i] - 1
			if !rowEqual(i) && a[i] >= 1 {
				gap = max(gap, 0)
			}
			worst = max(worst, math.Abs(gap))
		}
		if worst <= mixDocTolerance || sweep >= mixDocSettled && worst <= mixDocNear {
			break
		}
		if sweep == mixDocSweeps {
			return nil, fmt.Errorf("the chosen owner/slug coupling is %.3g from its marginals after %d sweeps", worst, mixDocSweeps)
		}
	}
	rows, cols := make([]float64, len(owners)), make([]float64, len(slugs))
	for _, pair := range usable {
		mass := kernel(pair) * a[pair.owner] * b[pair.slug]
		if mass <= 0 {
			continue
		}
		c.sent += mass
		rows[pair.owner] += mass
		cols[pair.slug] += mass
		c.pairs = append(c.pairs, pair)
		c.pairCum = append(c.pairCum, c.sent)
	}
	ownerRest, slugRest := 0.0, 0.0
	for i := range owners {
		if !rowEqual(i) {
			ownerRest += max(0, p[i]-rows[i])
		}
		c.ownerRest = append(c.ownerRest, ownerRest)
	}
	for j := range slugs {
		if !colEqual(j) {
			slugRest += max(0, q[j]-cols[j])
		}
		c.slugRest = append(c.slugRest, slugRest)
	}
	c.ownerRows, c.ownerRowOf = mixDocRowsOf(owners, p, rows)
	c.slugRows, c.slugRowOf = mixDocRowsOf(slugs, q, cols)
	if (ownerRest <= mixDocRoundoff || slugRest <= mixDocRoundoff) && c.sent > 0 {
		for at := range c.pairCum {
			c.pairCum[at] /= c.sent
		}
		c.sent, c.ownerRest, c.slugRest = 1, nil, nil
	}
	return c, nil
}

func (c *mixDocCoupling) draw(r *rand.Rand) (mixDocPair, bool) {
	u := r.Float64()
	if u < c.sent {
		return c.pairs[min(sort.Search(len(c.pairCum), func(i int) bool { return u < c.pairCum[i] }), len(c.pairCum)-1)], true
	}
	return mixDocPair{owner: mixDocSearch(c.ownerRest, (u-c.sent)/(1-c.sent)), slug: mixDocSearch(c.slugRest, r.Float64()), doc: -1}, false
}

func mixDocSearch(cum []float64, u float64) int {
	x := u * cum[len(cum)-1]
	return min(sort.Search(len(cum), func(i int) bool { return x < cum[i] }), len(cum)-1)
}

func mixDocRowsOf(classes []mixDocClass, weight, feasible []float64) ([]mixDocShare, map[string]int) {
	var rows []mixDocShare
	rowOf := make(map[string]int, len(classes))
	shared := map[string]int{}
	for i, class := range classes {
		at, ok := shared[class.kind]
		if class.kind == mixDocTop || !ok {
			at = len(rows)
			rows = append(rows, mixDocShare{Class: class.kind})
			if class.kind == mixDocTop {
				rows[at].Source = class.source
			} else {
				shared[class.kind] = at
			}
		}
		rows[at].Weight += weight[i]
		rows[at].Feasible += feasible[i]
		rowOf[class.source] = at
	}
	return rows, rowOf
}

type mixDocTally struct {
	entry        string
	coupling     *mixDocCoupling
	offered      atomic.Int64
	sent         atomic.Int64
	ownerOffered []atomic.Int64
	ownerSent    []atomic.Int64
	slugOffered  []atomic.Int64
	slugSent     []atomic.Int64
}

func newMixDocTally(entry string, c *mixDocCoupling) *mixDocTally {
	return &mixDocTally{entry: entry, coupling: c,
		ownerOffered: make([]atomic.Int64, len(c.ownerRows)), ownerSent: make([]atomic.Int64, len(c.ownerRows)),
		slugOffered: make([]atomic.Int64, len(c.slugRows)), slugSent: make([]atomic.Int64, len(c.slugRows))}
}

func (t *mixDocTally) offer(req mixRequest) {
	t.offered.Add(1)
	t.count(req, t.ownerOffered, t.slugOffered)
}

func (t *mixDocTally) send(req mixRequest) {
	t.sent.Add(1)
	t.count(req, t.ownerSent, t.slugSent)
}

func (t *mixDocTally) count(req mixRequest, owners, slugs []atomic.Int64) {
	if len(req.sources) < 2 {
		return
	}
	if at, ok := t.coupling.ownerRowOf[req.sources[0]]; ok {
		owners[at].Add(1)
	}
	if at, ok := t.coupling.slugRowOf[req.sources[1]]; ok {
		slugs[at].Add(1)
	}
}

func (t *mixDocTally) report() mixDocReport {
	c := t.coupling
	r := mixDocReport{Entry: t.entry, Basis: mixDocBasis, Feasible: c.sent, Deficit: max(0, 1-c.sent), Offered: t.offered.Load(), Sent: t.sent.Load()}
	for _, side := range []struct {
		rows          []mixDocShare
		offered, sent []atomic.Int64
		out           *[]mixDocShare
	}{{c.ownerRows, t.ownerOffered, t.ownerSent, &r.Owners}, {c.slugRows, t.slugOffered, t.slugSent, &r.Slugs}} {
		for at, row := range side.rows {
			row.Offered, row.Sent = side.offered[at].Load(), side.sent[at].Load()
			*side.out = append(*side.out, row)
		}
	}
	return r
}

func (s *mixSetup) docTallies() map[string]*mixDocTally {
	out := map[string]*mixDocTally{}
	for _, e := range s.recorded() {
		if c := s.pools.docJoint[e.Route]; e.correlation == correlateDoc && e.items == nil && c != nil {
			out[e.Name] = newMixDocTally(e.Name, c)
		}
	}
	return out
}

func (s *mixSetup) docReports(tallies map[string]*mixDocTally) []mixDocReport {
	var out []mixDocReport
	for _, e := range s.recorded() {
		if t := tallies[e.Name]; t != nil {
			out = append(out, t.report())
		}
	}
	return out
}

func apportionMixDocUnits(classes []mixDocClass) []int64 {
	total := 0.0
	for _, class := range classes {
		total += class.weight
	}
	units := make([]int64, len(classes))
	if total <= 0 {
		return units
	}
	order := make([]int, len(classes))
	frac := make([]float64, len(classes))
	left := mixDocUnits
	for i, class := range classes {
		exact := class.weight / total * float64(mixDocUnits)
		units[i] = int64(exact)
		frac[i] = exact - float64(units[i])
		left -= units[i]
		order[i] = i
	}
	slices.SortStableFunc(order, func(x, y int) int { return cmp.Compare(frac[y], frac[x]) })
	for k := 0; left > 0; k++ {
		units[order[k%len(order)]]++
		left--
	}
	for k := len(order) - 1; left < 0; k-- {
		if units[order[k]] > 0 {
			units[order[k]]--
			left++
		}
	}
	return units
}

type mixFlowEdge struct {
	to  int
	cap int64
}

type mixFlow struct {
	edges []mixFlowEdge
	adj   [][]int
	level []int
	next  []int
}

func newMixFlow(n int) *mixFlow {
	return &mixFlow{adj: make([][]int, n), level: make([]int, n), next: make([]int, n)}
}

func (f *mixFlow) add(from, to int, capacity int64) int {
	f.adj[from] = append(f.adj[from], len(f.edges))
	f.edges = append(f.edges, mixFlowEdge{to: to, cap: capacity})
	f.adj[to] = append(f.adj[to], len(f.edges))
	f.edges = append(f.edges, mixFlowEdge{to: from})
	return len(f.edges) - 2
}

func (f *mixFlow) levels(source, sink int) bool {
	for v := range f.level {
		f.level[v] = -1
	}
	f.level[source] = 0
	queue := []int{source}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, id := range f.adj[v] {
			if e := f.edges[id]; e.cap > 0 && f.level[e.to] < 0 {
				f.level[e.to] = f.level[v] + 1
				queue = append(queue, e.to)
			}
		}
	}
	return f.level[sink] >= 0
}

func (f *mixFlow) push(v, sink int, limit int64) int64 {
	if v == sink {
		return limit
	}
	for ; f.next[v] < len(f.adj[v]); f.next[v]++ {
		id := f.adj[v][f.next[v]]
		e := f.edges[id]
		if e.cap <= 0 || f.level[e.to] != f.level[v]+1 {
			continue
		}
		if pushed := f.push(e.to, sink, min(limit, e.cap)); pushed > 0 {
			f.edges[id].cap -= pushed
			f.edges[id^1].cap += pushed
			return pushed
		}
	}
	return 0
}

func (f *mixFlow) max(source, sink int) int64 {
	var total int64
	for f.levels(source, sink) {
		clear(f.next)
		for pushed := f.push(source, sink, math.MaxInt64); pushed > 0; pushed = f.push(source, sink, math.MaxInt64) {
			total += pushed
		}
	}
	return total
}

func (f *mixFlow) components() []int {
	n := len(f.adj)
	index, low, component := make([]int, n), make([]int, n), make([]int, n)
	for v := range index {
		index[v], component[v] = -1, -1
	}
	onStack := make([]bool, n)
	var stack []int
	type frame struct{ v, at int }
	counter, components := 0, 0
	for root := range n {
		if index[root] >= 0 {
			continue
		}
		index[root], low[root] = counter, counter
		counter++
		stack, onStack[root] = append(stack, root), true
		calls := []frame{{v: root}}
		for len(calls) > 0 {
			top := &calls[len(calls)-1]
			v := top.v
			if top.at < len(f.adj[v]) {
				e := f.edges[f.adj[v][top.at]]
				top.at++
				switch {
				case e.cap <= 0:
				case index[e.to] < 0:
					index[e.to], low[e.to] = counter, counter
					counter++
					stack, onStack[e.to] = append(stack, e.to), true
					calls = append(calls, frame{v: e.to})
				case onStack[e.to]:
					low[v] = min(low[v], index[e.to])
				}
				continue
			}
			if low[v] == index[v] {
				for {
					w := stack[len(stack)-1]
					stack, onStack[w], component[w] = stack[:len(stack)-1], false, components
					if w == v {
						break
					}
				}
				components++
			}
			calls = calls[:len(calls)-1]
			if len(calls) > 0 {
				u := calls[len(calls)-1].v
				low[u] = min(low[u], low[v])
			}
		}
	}
	return component
}
