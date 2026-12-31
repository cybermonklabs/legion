package advisorystore

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Edge is a take of To while From is held.
type Edge struct{ From, To string }

func (e Edge) String() string { return e.From + " -> " + e.To }

// EdgeSite is one pair of writes that made an edge: where the held class was taken, and where the
// class taken after it was.
type EdgeSite struct{ Held, Took string }

// Graph is every edge of a set of records, with the writes that made it.
type Graph map[Edge][]EdgeSite

const maxSites = 8

// NewGraph is the graph of records, whose classes are rows: a take that CreatedOwner or
// CreatedRoom marked is a take of its row at either end of an edge, as any other take of the row
// is, and the records keep the class they recorded. An edge from a class to itself is not judged:
// one statement takes the keys of one row in the order of their hashes, and the dependency locks
// of several projects, or of several issue trees, are taken in hash order on purpose. A statement
// that takes several classes takes their keys in the order of their hashes, so it adds edges both ways
// between them. A try never waits, so it adds no edge into what it took, as lockdep's trylock
// does not; a class it took orders the takes after it as any held class does.
func NewGraph(records []Record) Graph {
	g := Graph{}
	add := func(from, to Taken) {
		e := Edge{strings.TrimSuffix(from.Class, createdSuffix), strings.TrimSuffix(to.Class, createdSuffix)}
		if e.From == e.To {
			return
		}
		site := EdgeSite{from.Site, to.Site}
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

// Cycles is each cycle of g that known does not hold: one cycle through each strongly connected
// set of two or more classes of g with known's exempt edges taken out, and then each elementary
// cycle through an exempt edge that is not a cycle of known. An exempt edge stays out of the sort
// that gives Order, but not out of this check: a cycle that runs through it and is not its listed
// cycle is a cycle of its own.
func (g Graph) Cycles(known []KnownCycle) []Cycle {
	skip := exemptEdges(known)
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
	cycles = append(cycles, g.unlistedThrough(skip, known)...)
	slices.SortFunc(cycles, func(a, b Cycle) int { return slices.Compare(a.Classes, b.Classes) })
	return cycles
}

const maxCyclesThroughAnEdge = 256

func (g Graph) unlistedThrough(skip map[Edge]bool, known []KnownCycle) []Cycle {
	all := map[string][]string{}
	into := map[string][]string{}
	for e := range g {
		all[e.From] = append(all[e.From], e.To)
		into[e.To] = append(into[e.To], e.From)
	}
	for from := range all {
		slices.Sort(all[from])
	}
	var cycles []Cycle
	seen := map[string]bool{}
	for _, e := range slices.SortedFunc(maps.Keys(skip), func(a, b Edge) int {
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	}) {
		if _, recorded := g[e]; !recorded || !skip[e] {
			continue
		}
		reach := map[string]bool{e.From: true}
		for queue := []string{e.From}; len(queue) > 0; queue = queue[1:] {
			for _, w := range into[queue[0]] {
				if !reach[w] {
					reach[w] = true
					queue = append(queue, w)
				}
			}
		}
		path := []string{e.From, e.To}
		onPath := map[string]bool{e.From: true, e.To: true}
		walked := 0
		var walk func(string)
		walk = func(v string) {
			for _, w := range all[v] {
				if walked >= maxCyclesThroughAnEdge {
					return
				}
				if w == e.From {
					walked++
					classes := slices.Clone(path)
					if key := rotationKey(classes); !seen[key] && !listed(classes, known) {
						seen[key] = true
						cycles = append(cycles, g.cycle(classes))
					}
					continue
				}
				if onPath[w] || !reach[w] {
					continue
				}
				onPath[w], path = true, append(path, w)
				walk(w)
				onPath[w], path = false, path[:len(path)-1]
			}
		}
		if e.To == e.From {
			continue
		}
		walk(e.To)
	}
	return cycles
}

func listed(classes []string, known []KnownCycle) bool {
	for _, c := range known {
		if rotationKey(c.Classes) == rotationKey(classes) {
			return true
		}
	}
	return false
}

func rotationKey(classes []string) string {
	if len(classes) == 0 {
		return ""
	}
	least := slices.Index(classes, slices.Min(classes))
	return strings.Join(append(slices.Clone(classes[least:]), classes[:least]...), "\x00")
}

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
	return g.cycle(classes)
}

func (g Graph) cycle(classes []string) Cycle {
	c := Cycle{Classes: classes}
	for i, from := range classes {
		e := Edge{from, classes[(i+1)%len(classes)]}
		c.Edges = append(c.Edges, e)
		c.Sites = append(c.Sites, g[e])
	}
	return c
}

// KnownCycle is a cycle of the order that the graph finds and that a later change, which it
// names, removes.
type KnownCycle struct {
	Classes   []string
	Writes    []string
	KeysMeet  string
	Exempt    []Edge
	RemovedBy string
}

// KnownCycles is every cycle of the order that a later change removes. A create and a board PATCH
// take issue-rank before their owner locks, so no cycle is known.
var KnownCycles []KnownCycle

func exemptEdges(cycles []KnownCycle) map[Edge]bool {
	exempt := map[Edge]bool{}
	for _, c := range cycles {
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

// Order is the published lock order, every row of the registry once each: a transaction takes a
// row only after each row it holds that comes before it here, but for a known cycle's exempt
// edges. The recorded edges decide where a row that they name stands; a
// row that no recorded edge names stands where the code of its writers takes it: an access write
// takes the approval lock of the person it removes, a group's name and then that group's owner
// before a project's owner lock (access.LockForAccessWrite, access.PutGroup), and the session
// owners' lock last (accessrule.RecordReachedProjects); a pull request's head write takes its
// repository's default-branch lock, shared, and then its link-read lock, before any owner lock
// (delivery.UpsertPullRequestHead), as the walk of stored merged pull requests takes its
// repositories' and then its pull requests' (delivery.AttributePullRequests), and a write of a
// repository's default branch takes that lock exclusive before the owner locks of the finalized
// pull requests it corrects (delivery's refreshRepositoryBranches); the lens catalogue's add
// takes a kind's lock first in its own transaction (graphstore.AddLensKind); the meaning vectors'
// owner lock comes after every lock a writer of embeddings holds, since the triggers of that write
// take it, shared, and the fill's batch, a move of a project's vectors, which holds the partition
// attach's lock, the stale sweep, the owner repair, which has locked its queue entry before, and the
// marking of repeats, which can have deleted its queue rows before, only try it; a merge bot
// staging's start, the snippet
// cache's publication, the write of a merged head's kept CI runs, a session move's reservation,
// consumption and assignment, a CI lane control's apply, a receipt debt's claim, the push waits'
// comparison and an enrollment's seed of them (pushstore.LockWaits), a storetest binary's claim of
// its run and a sweep's try of an ended run's key (storetest's claimRun, sweepOrphans), the display
// tree partitions' ensure and repair, the meaning vector index build, the index retirement, the
// optional index builds and the ClickHouse migration runner take their lock with no other; a step of
// a meaning vector partition only tries the partition attach's lock, and the step that attaches takes
// the project's owner lock before it; the kept backlink counts' worker tries the expansion's key, or the
// keys of the asks it
// counts, with no other lock; an HNSW freeze pass tries its work guard under its duty lease, on a
// connection of its own; a move between equal neighbours tries its issue rank keys after its owner
// locks (boardrank.TryRankKeys),
// which a try may do, since it waits for nothing; and the priority members' lock comes after every
// lock a transaction takes, since the deferred triggers of priority_members and issue_resolved take
// it at the commit and each boot fill's batch takes no other, but for the meaning vectors' owner
// lock that a hiding trigger of the same commit takes after it (below). A duty lease comes first: a pass
// holds its duty lease on its lease connection across every lock it takes there and only ever
// tries it, as a unit of a duty that tries it for its transaction alone does first
// (duty.TryTransactionLease). The migration runner's key comes next: the runner holds it,
// session-level, on the connection that applies each migration (store's inMigrationLockTx),
// where a migration's own statements, and the triggers its writes fire, take other classes, as
// the fill of legion_current takes the observations' lock (migration 20261222194310);
// and it only ever tries the key, polling on a connection that holds
// nothing (store's pollSessionKey). A boot raises the event ids after its migrations, in a
// transaction that takes no other lock and only tries the raise's key (events.RaiseIDs). A GitHub
// installation's GraphQL slot comes last: a query holds it on a connection of its lane's pool
// across its send and the record of GitHub's answer, and takes no other lock while it does
// (store.Pool.TakeGraphQLSlot). A command-bar run's claim and renewal take its worker instance's
// lock before the lock of a person's runs, which a create takes first in a transaction of its own
// (goingrun). A run's reversal takes its reviewed writes' lock
// (api.lockGoingWrites, through goingRouteMutation.prepareIssueWrite) before its deploy,
// dependency, rank and owner locks; an approved call holds it in a separate guard transaction
// around its canonical write route (api.callApprovedRow). A deploy write takes its repository's
// program set, shared, and then its program's lock, first in its own transaction
// (delivery.RecordDeploy, delivery.RecordProductionDeploys); a close takes the program set
// exclusive, or the locks of the programs it checks shared, after a reversal's reviewed writes'
// lock (delivery.LockCheckedDeploys). An issue's PATCH of a status or a
// parent takes its project's proven-sessions lock, shared, after a reversal's reviewed writes'
// lock, and a write of the setting takes it exclusive first in its transaction
// (api.lockProvenSessions). An issue's create
// and PATCH take the link lock of each GitHub issue they link, in the order of the links' keys,
// after those and before their dependency, rank and owner locks (api.lockGitHubIssueLinks). A write
// of the wait graph takes the deployment's dependency lock and then, before its rank and owner
// locks, the locks of the issue trees that it reads and changes. A batch of the key fill or of the
// session tuples fill holds its turn's key first in its transaction, and only tries the migration
// key, shared, after it (store's takeBatchTurn); a batch of the key fill then tries the first-use
// keys of the sessions it fills (store's tryLockFirstUses); a session's first use takes its
// first-use lock last in its transaction (store.RecordSessionUse).
// The owed index build and the search upkeep's recount take their key with no other. A raise of a
// Legion fence takes the fence's activation lock, shared, and then its project's gate
// (legion.RaiseFence); the registration of a process of a build that does not check the fence takes
// the activation lock exclusive, in SQL, after the process registry's lock; and a daemon write takes
// its project's gate shared in the step before its commit (legion.TransactionStep), after every lock
// it took while it wrote. The meaning vectors' owner lock is among those: a write that deletes an
// item's embedding windows, as the delete of a post does (refs.TombstoneItem), takes it shared in the
// trigger of that delete (meaning_vectors_embedding_delete_stmt). Only the deferred triggers of the
// write's commit take an advisory lock after the gate: the priority members' lock, and the owner lock
// of each item that the write hid, which meaning_vectors_owner_hidden takes exclusive to delete the
// item's copies (meaning_vectors_delete_copies). Postgres fires the deferred triggers in the order of
// their row events, and those of one row in name order, so that owner take can come after the
// priority members' lock too: an issue's delete fires issues_priority_members_delete, which takes the
// priority members' lock shared, before meaning_vectors_issue_hidden_delete. So the exclusive owner
// take runs against this order twice, and neither edge can deadlock. Every daemon write holds the gate
// shared, and a raise holds it exclusive and takes no owner lock. So a write that holds an owner lock
// waits for the gate only behind a raise: a raise that holds the gate and waits for no owner lock, or
// a raise that waits, behind which the write's shared request is queued. Where that wait closes a
// cycle, Postgres moves the write's request ahead of the raise after deadlock_timeout; otherwise the
// write waits for the raise to commit, and the raise's own lock_timeout (legion.RaiseLockTimeout)
// bounds that wait. Every transaction that holds an owner lock and then takes the priority members'
// lock at its commit is a write of that owner's item, which first takes the owner lock of the item's
// issue or document (as lockedComment does), and so does the hiding write; so the two take turns
// before either commits. The embed worker, the block index's window arm (docs' windowItem), the fill,
// the owner repair, the repeat pass, the stale sweep, the marking of repeats and a move of a
// project's vectors hold owner locks and take no priority members' lock, and a boot fill's batch
// takes the priority members' lock with no other.
// This package's README.md states it between its order markers
// (TestTheREADMEStatesThePublishedOrder).
var Order = []string{
	DutyLease.Name,
	Migration.Name,
	KeyFillBatchTurn.Name,
	WorkflowTaskAttemptKeysFill.Name,
	EventIDsRaise.Name,
	LensKind.Name,
	GoingAgent.Name,
	GoingRuns.Name,
	GoingPlanWrites.Name,
	DeployProgramSet.Name,
	DeployProgram.Name,
	ProvenSessions.Name,
	IssueCreateExternal.Name,
	ExternalLink.Name,
	ProjectIssueDependencies.Name,
	DeploymentIssueDependencies.Name,
	DependencyTree.Name,
	PersonMarks.Name,
	MachineLoginApprovals.Name,
	AccessGroupName.Name,
	GroupOwner.Name,
	ProjectArtifacts.Name,
	AgentArtifacts.Name,
	RepositoryDefaultBranch.Name,
	PullRequestLinkRead.Name,
	IssueRank.Name,
	OwnerArtifact.Name,
	OwnerIssue.Name,
	OwnerProject.Name,
	ProjectCopies.Name,
	DecisionStep.Name,
	DecisionRestore.Name,
	DocumentRoom.Name,
	SpecTerms.Name,
	PriorityRank.Name,
	SlackChannels.Name,
	SessionOwner.Name,
	SessionTie.Name,
	SessionFirstUse.Name,
	TestHook.Name,
	StoretestTemplateHold.Name,
	StoretestTemplateBuild.Name,
	StoretestRun.Name,
	DashboardAssets.Name,
	DeliverySessionGroups.Name,
	DeliveryChangeLog.Name,
	LegionObservations.Name,
	SearchItems.Name,
	RecipientsCatchUp.Name,
	GitHubSnippetCache.Name,
	OwedIndexBuild.Name,
	SearchIndexBuild.Name,
	MeaningVectorIndexBuild.Name,
	MeaningGraphBuilds.Name,
	IndexRetirement.Name,
	MeaningVectorPartition.Name,
	TextTreePartition.Name,
	MergeWindowPostBudget.Name,
	MergeBotStagingStart.Name,
	CIMergedHead.Name,
	SessionMoves.Name,
	CILaneControls.Name,
	CILoss.Name,
	MergeWindowBase.Name,
	MergeWindowReadinessPolicy.Name,
	MergeWindowReadinessCheck.Name,
	PushWaits.Name,
	BacklinkCountsExpansion.Name,
	BacklinkCountsAsk.Name,
	SearchUpkeepRecount.Name,
	SearchCoverageCounts.Name,
	FilesBackfill.Name,
	HNSWFreezeWork.Name,
	ProcessRegistry.Name,
	BuildAnnounce.Name,
	MeaningVectorsOwner.Name,
	LegionFenceActivation.Name,
	LegionFenceGate.Name,
	PriorityMembers.Name,
	ClickHouseMigration.Name,
	DeferredIndexBuild.Name,
	GitHubGraphQLSlot.Name,
}
