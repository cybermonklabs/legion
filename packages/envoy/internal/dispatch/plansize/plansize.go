// Package plansize estimates the tokens of each task of a plan and proposes one cut of the plan's
// tasks into two parts.
//
// A task's estimate is the byte length of its whole plan_task block over 3.75, rounded, which
// matches the o200k tokenization of the plans Dispatch holds.
//
// The cut splits the tasks into a part A that holds everything each of its tasks needs, and a part
// B. Each part holds between one third and two thirds of the plan's tokens, and the cut has the
// fewest needs of a task in B on a task in A. Among cuts with that many needs it takes the one whose
// parts are nearest in size that its search reaches. A need of a task on itself, or on something
// that is no task of the plan, is no edge of the graph.
//
// The search walks the sets that are closed under needs in a topological order, and drops a branch
// that cannot beat the best cut found. It starts from the best of these closed sets: each prefix of
// that order, each task with everything it needs, and everything but a task and what needs it. A
// first pass finds the fewest needs and a second the nearest sizes among cuts with that many. On a
// plan of at most ExhaustiveTasks tasks each pass runs to its end. On a larger plan the first pass
// stops after SearchSteps steps, where a step is a set or a need the search visits, about 15 ms
// for 200 tasks, and the second after a quarter of that; where the first pass stops early, the cut
// is the best found and Proved is false.
package plansize

import (
	"cmp"
	"math"
	"slices"
)

const (
	// ExhaustiveTasks is the most tasks of a plan whose search always runs to its end.
	ExhaustiveTasks = 20
	// SearchSteps is the most steps the first pass of the search takes on a larger plan: each set
	// and each need it visits is a step.
	SearchSteps = 1 << 20
	// CutTasks is the most tasks of a plan that gets a cut. The closure seeds and the order take
	// time that grows with the square of the tasks, so a larger plan gets its estimates and no cut.
	CutTasks = 1000
)

// Task is one plan_task block: its id, the byte length of the whole block, and the ids of the
// blocks it needs.
type Task struct {
	ID    string
	Bytes int
	Needs []string
}

// Size is the estimate of each task in document order, their total, and the proposed cut, nil
// where the plan has fewer than two tasks or more than CutTasks, or no split keeps each part
// within the bounds.
type Size struct {
	Tasks  []TaskSize
	Tokens int
	Cut    *Cut
}

// TaskSize is one task's estimated tokens.
type TaskSize struct {
	ID     string
	Tokens int
}

// Cut is a split of the tasks: A holds every task that a task of A needs, Needs counts the needs of
// tasks in B on tasks in A, and Proved says that no split within the bounds has fewer.
type Cut struct {
	Needs  int
	Proved bool
	A, B   Part
}

// Part is one side of a cut: its task ids in document order and their tokens.
type Part struct {
	Tasks  []string
	Tokens int
}

// Tokens is the estimate for a block of the given byte length: bytes / 3.75, rounded. The
// quotient never ends in exactly one half, so the rounding has no tie.
func Tokens(bytes int) int {
	return (8*bytes + 15) / 30
}

// Measure estimates each task and proposes the cut.
func Measure(tasks []Task) Size {
	size := Size{Tasks: make([]TaskSize, len(tasks))}
	weights := make([]int, len(tasks))
	for index, task := range tasks {
		weights[index] = Tokens(task.Bytes)
		size.Tasks[index] = TaskSize{ID: task.ID, Tokens: weights[index]}
		size.Tokens += weights[index]
	}
	if len(tasks) > CutTasks {
		return size
	}
	inA, needs, proved, found := bestCut(weights, edgesOf(tasks))
	if !found {
		return size
	}
	cut := &Cut{Needs: needs, Proved: proved, A: Part{Tasks: []string{}}, B: Part{Tasks: []string{}}}
	for index, task := range tasks {
		part := &cut.B
		if inA[index] {
			part = &cut.A
		}
		part.Tasks = append(part.Tasks, task.ID)
		part.Tokens += weights[index]
	}
	size.Cut = cut
	return size
}

type edge struct{ from, to int }

func edgesOf(tasks []Task) []edge {
	index := make(map[string]int, len(tasks))
	for i, task := range tasks {
		if _, held := index[task.ID]; !held {
			index[task.ID] = i
		}
	}
	seen := make(map[edge]bool)
	var edges []edge
	for to, task := range tasks {
		for _, need := range task.Needs {
			from, held := index[need]
			if !held || from == to || seen[edge{from, to}] {
				continue
			}
			seen[edge{from, to}] = true
			edges = append(edges, edge{from, to})
		}
	}
	return edges
}

type arc struct{ to, count int }

type search struct {
	weight   []int
	succs    [][]arc
	incoming []int
	suffix   []int
	total    int
	low      int
	high     int
	inA      []bool
	fromA    []int
	fromB    []int
	pending  int
	barred   int
	steps    int
	limit    int
	spent    bool
	balance  bool

	found    bool
	bestCut  int
	bestGap  int
	bestSide []bool
}

func bestCut(weights []int, edges []edge) (inA []bool, needs int, proved, found bool) {
	if len(weights) < 2 {
		return nil, 0, false, false
	}
	total := 0
	for _, weight := range weights {
		total += weight
	}
	group, groups := components(len(weights), edges)
	order, s := layout(weights, edges, group, groups)
	s.total, s.low, s.high = total, (total+2)/3, 2*total/3
	if s.low > s.high {
		return nil, 0, false, false
	}
	first, second := SearchSteps, SearchSteps/4
	if len(weights) <= ExhaustiveTasks {
		first, second = math.MaxInt, math.MaxInt
	}
	s.prefixCuts()
	s.closureCuts()
	s.run(first)
	proved = !s.spent
	s.balance = true
	s.run(second)
	if !s.found {
		return nil, 0, false, false
	}
	position := make([]int, groups)
	for at, g := range order {
		position[g] = at
	}
	inA = make([]bool, len(weights))
	for task, g := range group {
		inA[task] = s.bestSide[position[g]]
	}
	return inA, s.bestCut, proved || s.bestCut == 0, true
}

func components(n int, edges []edge) ([]int, int) {
	out := make([][]int, n)
	for _, e := range edges {
		out[e.from] = append(out[e.from], e.to)
	}
	group := make([]int, n)
	low := make([]int, n)
	seen := make([]int, n)
	onStack := make([]bool, n)
	var stack []int
	counter, groups := 0, 0
	var visit func(int)
	visit = func(v int) {
		counter++
		seen[v], low[v] = counter, counter
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range out[v] {
			if seen[w] == 0 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], seen[w])
			}
		}
		if low[v] == seen[v] {
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				group[w] = groups
				if w == v {
					break
				}
			}
			groups++
		}
	}
	for v := range n {
		if seen[v] == 0 {
			visit(v)
		}
	}
	return group, groups
}

func layout(weights []int, edges []edge, group []int, groups int) ([]int, *search) {
	weight := make([]int, groups)
	first := make([]int, groups)
	for g := range first {
		first[g] = len(weights)
	}
	for task, g := range group {
		weight[g] += weights[task]
		first[g] = min(first[g], task)
	}
	counts := make(map[edge]int)
	for _, e := range edges {
		if from, to := group[e.from], group[e.to]; from != to {
			counts[edge{from, to}]++
		}
	}
	indegree := make([]int, groups)
	out := make([][]int, groups)
	for e := range counts {
		indegree[e.to]++
		out[e.from] = append(out[e.from], e.to)
	}
	var ready, order []int
	for g := range groups {
		if indegree[g] == 0 {
			ready = append(ready, g)
		}
	}
	for len(ready) > 0 {
		next := slices.MinFunc(ready, func(a, b int) int {
			return cmp.Or(cmp.Compare(weight[b], weight[a]), cmp.Compare(first[a], first[b]))
		})
		ready = slices.DeleteFunc(ready, func(g int) bool { return g == next })
		order = append(order, next)
		for _, g := range out[next] {
			if indegree[g]--; indegree[g] == 0 {
				ready = append(ready, g)
			}
		}
	}
	position := make([]int, groups)
	for at, g := range order {
		position[g] = at
	}
	s := &search{
		weight:   make([]int, groups),
		succs:    make([][]arc, groups),
		incoming: make([]int, groups),
		suffix:   make([]int, groups+1),
		inA:      make([]bool, groups),
		fromA:    make([]int, groups),
		fromB:    make([]int, groups),
	}
	for at, g := range order {
		s.weight[at] = weight[g]
	}
	for e, count := range counts {
		s.succs[position[e.from]] = append(s.succs[position[e.from]], arc{to: position[e.to], count: count})
		s.incoming[position[e.to]] += count
	}
	for at := range s.succs {
		slices.SortFunc(s.succs[at], func(a, b arc) int { return cmp.Compare(a.to, b.to) })
	}
	for at := groups - 1; at >= 0; at-- {
		s.suffix[at] = s.suffix[at+1] + s.weight[at]
	}
	return order, s
}

func (s *search) prefixCuts() {
	cut, weight := 0, 0
	for at := range len(s.weight) - 1 {
		s.inA[at] = true
		weight += s.weight[at]
		cut -= s.incoming[at]
		for _, a := range s.succs[at] {
			cut += a.count
		}
		if weight >= s.low && weight <= s.high {
			s.record(weight, cut)
		}
	}
	clear(s.inA)
}

func (s *search) closureCuts() {
	n := len(s.weight)
	needs, needers := make([][]int, n), make([][]int, n)
	for at, arcs := range s.succs {
		for _, a := range arcs {
			needs[a.to] = append(needs[a.to], at)
			needers[at] = append(needers[at], a.to)
		}
	}
	reached := make([]bool, n)
	var stack []int
	reach := func(from int, next [][]int) {
		clear(reached)
		reached[from] = true
		stack = append(stack[:0], from)
		for len(stack) > 0 {
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, to := range next[at] {
				if !reached[to] {
					reached[to] = true
					stack = append(stack, to)
				}
			}
		}
	}
	for at := range n {
		reach(at, needs)
		s.closedCut(reached, false)
		reach(at, needers)
		s.closedCut(reached, true)
	}
}

func (s *search) closedCut(reached []bool, outside bool) {
	weight, cut := 0, 0
	for at := range s.inA {
		s.inA[at] = reached[at] != outside
	}
	for at, in := range s.inA {
		if !in {
			continue
		}
		weight += s.weight[at]
		for _, a := range s.succs[at] {
			if !s.inA[a.to] {
				cut += a.count
			}
		}
	}
	if weight >= s.low && weight <= s.high {
		s.record(weight, cut)
	}
	clear(s.inA)
}

func (s *search) run(limit int) {
	s.steps, s.limit, s.spent = 0, limit, false
	s.walk(0, 0, 0)
}

func (s *search) walk(at, weight, cut int) {
	if s.spent {
		return
	}
	if s.steps++; s.steps > s.limit {
		s.spent = true
		return
	}
	if weight > s.high || weight+s.suffix[at]-s.barred < s.low {
		return
	}
	if s.found {
		bound := cut + s.pending
		if !s.balance && bound >= s.bestCut {
			return
		}
		if s.balance && (bound > s.bestCut || bound == s.bestCut && s.gapBound(weight, s.suffix[at]-s.barred) >= s.bestGap) {
			return
		}
	}
	if at == len(s.weight) {
		s.record(weight, cut)
		return
	}
	barred := s.fromB[at] > 0
	if barred {
		s.pending -= s.fromA[at]
		s.barred -= s.weight[at]
	}
	joinFirst := 2*weight < s.total
	for _, joins := range [2]bool{joinFirst, !joinFirst} {
		switch {
		case joins && !barred:
			s.join(at, weight, cut)
		case !joins:
			s.leave(at, weight, cut, barred)
		}
	}
	if barred {
		s.pending += s.fromA[at]
		s.barred += s.weight[at]
	}
}

func (s *search) join(at, weight, cut int) {
	s.steps += len(s.succs[at])
	s.inA[at] = true
	for _, a := range s.succs[at] {
		s.fromA[a.to] += a.count
		if s.fromB[a.to] > 0 {
			s.pending += a.count
		}
	}
	s.walk(at+1, weight+s.weight[at], cut)
	for _, a := range s.succs[at] {
		s.fromA[a.to] -= a.count
		if s.fromB[a.to] > 0 {
			s.pending -= a.count
		}
	}
	s.inA[at] = false
}

func (s *search) leave(at, weight, cut int, barred bool) {
	if !barred {
		s.barSuccessors(at)
	}
	s.walk(at+1, weight, cut+s.fromA[at])
	if !barred {
		s.unbarSuccessors(at)
	}
}

func (s *search) barSuccessors(at int) {
	s.steps += len(s.succs[at])
	for _, a := range s.succs[at] {
		if s.fromB[a.to]++; s.fromB[a.to] == 1 {
			s.pending += s.fromA[a.to]
			s.barred += s.weight[a.to]
			s.barSuccessors(a.to)
		}
	}
}

func (s *search) unbarSuccessors(at int) {
	for _, a := range s.succs[at] {
		if s.fromB[a.to]--; s.fromB[a.to] == 0 {
			s.unbarSuccessors(a.to)
			s.pending -= s.fromA[a.to]
			s.barred -= s.weight[a.to]
		}
	}
}

func (s *search) gapBound(weight, rest int) int {
	switch {
	case 2*weight >= s.total:
		return 2*weight - s.total
	case 2*(weight+rest) <= s.total:
		return s.total - 2*(weight+rest)
	default:
		return s.total % 2
	}
}

func (s *search) record(weight, cut int) {
	gap := max(2*weight-s.total, s.total-2*weight)
	if s.found && (cut > s.bestCut || cut == s.bestCut && gap >= s.bestGap) {
		return
	}
	s.found, s.bestCut, s.bestGap = true, cut, gap
	s.bestSide = slices.Clone(s.inA)
}
