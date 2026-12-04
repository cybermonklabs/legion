package advisorystore

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The lock order (dispatch://INFRA-7303/spec#b-r-order), by the method of the Linux kernel's lock
// validator, lockdep: the order between lock classes is learned from what runs, and a cycle is
// refused. The recorder (recorder.go) writes what each statement took while its connection held
// what; Graph turns those records into the graph of "taken after" between classes; the server's
// concurrent write tests, run with the recorder on (CI's dispatch-lock-order job), must leave a
// graph whose only cycles are KnownCycles, each of which must still occur; and every edge but a
// known cycle's exempt ones follows Order, which .dispatch/architecture/dispatch-store.md states.

// Edge is a take of To while From is held.
type Edge struct{ From, To string }

func (e Edge) String() string { return e.From + " -> " + e.To }

// EdgeSite is one pair of writes that made an edge: where the held class was taken, and where the
// class taken after it was.
type EdgeSite struct{ Held, Took string }

// Graph is every edge of a set of records, with the writes that made it.
type Graph map[Edge][]EdgeSite

// maxSites bounds the writes a graph keeps for one edge.
const maxSites = 8

// NewGraph is the graph of records. An edge from a class to itself is not judged: one statement
// takes the keys of one row in the order of their hashes, and the dependency locks of several
// projects are taken in hash order on purpose (api/issue_parent.go). A statement that takes
// several classes takes their keys in the order of their hashes, so it adds edges both ways
// between them. A try never waits, so it adds no edge into what it took, as lockdep's trylock
// does not; a class it took orders the takes after it as any held class does.
func NewGraph(records []Record) Graph {
	g := Graph{}
	add := func(from, to Taken) {
		if from.Class == to.Class {
			return
		}
		e, site := Edge{from.Class, to.Class}, EdgeSite{from.Site, to.Site}
		if sites := g[e]; len(sites) < maxSites && !slices.Contains(sites, site) {
			g[e] = append(sites, site)
		}
	}
	for _, r := range records {
		if r.Tried {
			continue
		}
		for _, took := range r.Takes {
			for _, held := range r.Held {
				add(held, took)
			}
			for _, other := range r.Takes {
				add(other, took)
			}
		}
	}
	return g
}

// Cycle is one cycle of a graph: its classes in the order the cycle runs, and each edge with the
// writes that made it.
type Cycle struct {
	Classes []string
	Edges   []Edge
	Sites   [][]EdgeSite
}

func (c Cycle) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s -> %s", strings.Join(c.Classes, " -> "), c.Classes[0])
	for i, e := range c.Edges {
		fmt.Fprintf(&b, "\n  %s, taken by:", e)
		for _, s := range c.Sites[i] {
			fmt.Fprintf(&b, "\n    %s held, taken at %s, then %s taken at %s", e.From, s.Held, e.To, s.Took)
		}
	}
	return b.String()
}

// Cycles is one cycle through each strongly connected set of two or more classes of g, with the
// edges of skip taken out.
func (g Graph) Cycles(skip map[Edge]bool) []Cycle {
	next := map[string][]string{}
	for e := range g {
		if !skip[e] {
			next[e.From] = append(next[e.From], e.To)
		}
	}
	nodes := slices.Sorted(maps.Keys(next))
	for _, from := range nodes {
		slices.Sort(next[from])
	}
	// Tarjan's strongly connected components.
	index, low, onStack := map[string]int{}, map[string]int{}, map[string]bool{}
	var stack []string
	var sets [][]string
	var visit func(string)
	visit = func(v string) {
		index[v], low[v] = len(index), len(index)
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range next[v] {
			if _, seen := index[w]; !seen {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var set []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				set = append(set, w)
				if w == v {
					break
				}
			}
			if len(set) > 1 {
				slices.Sort(set)
				sets = append(sets, set)
			}
		}
	}
	for _, v := range nodes {
		if _, seen := index[v]; !seen {
			visit(v)
		}
	}
	var cycles []Cycle
	for _, set := range sets {
		cycles = append(cycles, g.cycleIn(set, next))
	}
	slices.SortFunc(cycles, func(a, b Cycle) int { return slices.Compare(a.Classes, b.Classes) })
	return cycles
}

// cycleIn is the shortest cycle through the first class of a strongly connected set.
func (g Graph) cycleIn(set []string, next map[string][]string) Cycle {
	in := map[string]bool{}
	for _, v := range set {
		in[v] = true
	}
	start := set[0]
	parent := map[string]string{start: ""}
	queue := []string{start}
	var last string
	for len(queue) > 0 && last == "" {
		v := queue[0]
		queue = queue[1:]
		for _, w := range next[v] {
			if !in[w] {
				continue
			}
			if w == start {
				last = v
				break
			}
			if _, seen := parent[w]; !seen {
				parent[w] = v
				queue = append(queue, w)
			}
		}
	}
	var classes []string
	for v := last; v != ""; v = parent[v] {
		classes = append(classes, v)
	}
	slices.Reverse(classes)
	var c Cycle
	c.Classes = classes
	for i, from := range classes {
		e := Edge{from, classes[(i+1)%len(classes)]}
		c.Edges = append(c.Edges, e)
		c.Sites = append(c.Sites, g[e])
	}
	return c
}

// KnownCycle is a cycle of the order that the graph finds at INFRA-7303's base and that the child
// of dispatch://INFRA-7166 it names removes. Of that child's pull request and this registry's, the
// one that merges second deletes the entry, and INFRA-7166's own check at its head requires the
// list to be empty, so the list weakens no check once the tree ends.
type KnownCycle struct {
	// Classes are the cycle's rows, in the order it runs.
	Classes []string
	// Writes are the writes that close it, each with the order it takes its two rows in.
	Writes []string
	// KeysMeet says whether real keys meet, so that the cycle can deadlock.
	KeysMeet string
	// Exempt are the edges that close it: Order and the checks take them out.
	Exempt []Edge
	// RemovedBy is the child of dispatch://INFRA-7166 whose pull request removes it.
	RemovedBy string
}

// KnownCycles is every cycle of the order that its own child removes (dispatch://INFRA-7303/comment/55c860f1-651d-499f-a01f-326bf8e0e518, D1).
var KnownCycles = []KnownCycle{{
	Classes: []string{OwnerProject.Name, IssueRank.Name, OwnerIssue.Name},
	Writes: []string{
		"a create (api.createIssueFrom) takes owner-lock/project, then issue-rank",
		"a board PATCH that moves an issue (api.writeIssue) takes issue-rank, then owner-lock/issue",
		"an /api/v1 read mark (api.moveThreadReadIn) takes owner-lock/issue, then owner-lock/project",
	},
	KeysMeet:  "yes: one project and one issue of it meet all three writes",
	Exempt:    []Edge{{IssueRank.Name, OwnerIssue.Name}},
	RemovedBy: "dispatch://INFRA-7306, at the board PATCH",
}}

// exemptEdges is the edges of KnownCycles that Order and the checks take out.
func exemptEdges() map[Edge]bool {
	exempt := map[Edge]bool{}
	for _, c := range KnownCycles {
		for _, e := range c.Exempt {
			exempt[e] = true
		}
	}
	return exempt
}

// Inversions is each edge of g, but an exempt one, that order does not follow: a class that order
// does not place, or one it places before the class held when it was taken.
func (g Graph) Inversions(order []string, skip map[Edge]bool) []string {
	place := map[string]int{}
	for i, class := range order {
		place[class] = i
	}
	var problems []string
	for _, e := range slices.SortedFunc(maps.Keys(g), func(a, b Edge) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	}) {
		if skip[e] {
			continue
		}
		from, fromPlaced := place[e.From]
		to, toPlaced := place[e.To]
		switch {
		case !fromPlaced || !toPlaced:
			problems = append(problems, fmt.Sprintf("the order places no %s, which edge %s names (%s)", missing(fromPlaced, e.From, e.To), e, sitesText(g[e])))
		case to < from:
			problems = append(problems, fmt.Sprintf("edge %s runs against the order, which puts %s first (%s)", e, e.To, sitesText(g[e])))
		}
	}
	return problems
}

func missing(fromPlaced bool, from, to string) string {
	if !fromPlaced {
		return from
	}
	return to
}

func sitesText(sites []EdgeSite) string {
	var parts []string
	for _, s := range sites {
		parts = append(parts, s.Held+" then "+s.Took)
	}
	return strings.Join(parts, "; ")
}

// TopologicalOrder is an order of classes that every edge of g but skip's follows, each class
// once, ties broken by the order of classes; false where g holds a cycle without skip's edges.
func (g Graph) TopologicalOrder(classes []string, skip map[Edge]bool) ([]string, bool) {
	rank := map[string]int{}
	for i, c := range classes {
		rank[c] = i
	}
	all := slices.Clone(classes)
	for e := range g {
		for _, c := range []string{e.From, e.To} {
			if _, ok := rank[c]; !ok {
				rank[c] = len(all)
				all = append(all, c)
			}
		}
	}
	indegree := map[string]int{}
	next := map[string][]string{}
	for e := range g {
		if skip[e] {
			continue
		}
		next[e.From] = append(next[e.From], e.To)
		indegree[e.To]++
	}
	byRank := func(a, b string) int { return cmp.Compare(rank[a], rank[b]) }
	var ready, order []string
	for _, c := range all {
		if indegree[c] == 0 {
			ready = append(ready, c)
		}
	}
	for len(ready) > 0 {
		slices.SortFunc(ready, byRank)
		c := ready[0]
		ready = ready[1:]
		order = append(order, c)
		for _, w := range next[c] {
			if indegree[w]--; indegree[w] == 0 {
				ready = append(ready, w)
			}
		}
	}
	return order, len(order) == len(all)
}

// ReadRecords reads every record file (*.jsonl) of dir, and names the test binaries that wrote one
// (the base name before the -<pid> of each file).
func ReadRecords(dir string) ([]Record, map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	var records []Record
	binaries := map[string]bool{}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if i := strings.LastIndexByte(name, '-'); i > 0 {
			binaries[name[:i]] = true
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		for n := 1; scanner.Scan(); n++ {
			var r Record
			if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
				_ = f.Close()
				return nil, nil, fmt.Errorf("%s:%d: %w", path, n, err)
			}
			records = append(records, r)
		}
		err = scanner.Err()
		_ = f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return records, binaries, nil
}

// Order is the published lock order, every row of the registry and the created classes once each:
// a transaction takes a class only after each class it holds that comes before it here, but for
// a known cycle's exempt edges. The recorded edges decide where a class that they name stands; a
// row that no recorded edge names stands where the code of its writers takes it: an access write
// takes the approval lock of the person it removes, a group's name and then that group's owner
// before a project's owner lock (access.LockForAccessWrite, access.PutGroup), and the session
// owners' lock last (store.RecordReachedProjects); a pull request's head write takes its link-read
// lock before any owner lock (delivery.UpsertPullRequestHead). dispatch-store.md states it
// between its order markers (TestTheStoreNoteStatesThePublishedOrder).
var Order = []string{
	DependencyLockGate.Name,
	ProjectIssueDependencies.Name,
	DeploymentIssueDependencies.Name,
	DependencyTree.Name,
	PersonMarks.Name,
	MachineLoginApprovals.Name,
	AccessGroupName.Name,
	GroupOwner.Name,
	ProjectArtifacts.Name,
	AgentArtifacts.Name,
	PullRequestLinkRead.Name,
	OwnerLockGate.Name,
	OwnerArtifact.Name,
	OwnerIssue.Name,
	OwnerProject.Name,
	SpecTerms.Name,
	ConditionalEditQueue.Name,
	ProjectCopies.Name,
	DecisionStep.Name,
	DocumentRoom.Name,
	IssueRank.Name,
	OwnerIssue.Name + createdSuffix,
	OwnerArtifact.Name + createdSuffix,
	PriorityRank.Name,
	SlackChannels.Name,
	SessionOwner.Name,
	TestHook.Name,
	DashboardAssets.Name,
	DeployRepository.Name,
	DeliverySessionGroups.Name,
	DeliveryChangeLog.Name,
	LegionObservations.Name,
	SearchItems.Name,
	MergeWindowPostBudget.Name,
	SearchCoverageCounts.Name,
	FilesBackfill.Name,
	DutyLease.Name,
	ProcessRegistry.Name,
	BuildAnnounce.Name,
	RepoRename.Name,
	Migration.Name,
}
