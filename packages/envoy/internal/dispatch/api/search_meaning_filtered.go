package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search filtered by status, author or written time reads each document or comment slice above
// its kind's exact-read bound through one count pass per kind, shared by every such slice of the
// search (its dependent slices): a walk with the filter inside it can end long before its limit
// where few windows pass, and no copy of a filter field sits on meaning_vectors for a graph to
// serve. The pass reads search_items, as present keyword search does, through an index led by the
// project for the one filter it leads with, and counts the windows of the passing items that pass
// every test of the walk. A complete count of at most T windows for a slice chooses an exact read
// of those windows' codes, whatever the state of the slice's graph; a larger count, a pass stopped
// at R live rows, or a pass index not ready chooses a walk with the filter before its limit at
// hnsw.max_scan_tuples 1, whose short answer is marked filter_budget unless the complete count
// proves it holds every passing window (meaningQueue.markFiltered). The pass and each dependent
// slice run within the kind's allowance A_f and the search's share of its time left: the pass
// within f of it, each slice within what the pass left of A_f, one deadline each that only
// tightens (filteredTimeout). A pass that times out leaves each slice a fallback walk, marked
// whatever it finds; a slice whose own deadline ends is left out, marked (filteredTimedOut). The
// passes run only in the search that holds the process's one extended-budget place (meaningSlots);
// a search refused it gives each such slice a first-search walk within its share of the time left,
// marked whatever it finds, or leaves it out marked (queueFirstSearches).

// Each kind's filtered allowance A_f, the fraction f of it the shared pass takes, and the largest
// warm measured costs, rounded up, of a live row the pass reads and of a window the code read
// ranks. They size R and T (meaningFilteredSizing) for searches of one project and of every project
// alike.
const (
	meaningFilteredDocumentAllowance    = time.Second
	meaningFilteredDocumentPassFraction = 3.0 / 4
	meaningFilteredDocumentRowCost      = 404 * time.Microsecond
	meaningFilteredDocumentWindowCost   = 5 * time.Microsecond
	meaningFilteredCommentAllowance     = 4 * time.Second
	meaningFilteredCommentPassFraction  = 7.0 / 8
	meaningFilteredCommentRowCost       = 108 * time.Microsecond
	meaningFilteredCommentWindowCost    = 7 * time.Microsecond
)

// meaningFilteredBudget is one kind's limits on its filtered slices.
type meaningFilteredBudget struct {
	allowance    time.Duration // A_f
	passFraction float64       // f
	passRows     int64         // R: live rows the pass may read
	exactWindows int64         // T: windows a code read may rank
}

// meaningFilteredSizing is a kind's budget from its allowance, its pass's fraction of it and the
// costs of a pass's live row and a code read's window: R = ⌊f·A_f/c_pass⌋ and
// T = ⌊(1−f)·A_f/c_code⌋, so a pass of R rows and a code read of T windows each fit their part of
// the allowance at those costs. Each fraction is exact in binary, so the floors are the exact ones.
func meaningFilteredSizing(allowance time.Duration, passFraction float64, rowCost, windowCost time.Duration) meaningFilteredBudget {
	return meaningFilteredBudget{
		allowance:    allowance,
		passFraction: passFraction,
		passRows:     int64(passFraction * float64(allowance) / float64(rowCost)),
		exactWindows: int64((1 - passFraction) * float64(allowance) / float64(windowCost)),
	}
}

// meaningFilteredBudgets is each filtered kind's budget by its graph kind's key
// (store.MeaningGraphKind.Key).
var meaningFilteredBudgets = map[string]meaningFilteredBudget{
	"document": meaningFilteredSizing(meaningFilteredDocumentAllowance, meaningFilteredDocumentPassFraction,
		meaningFilteredDocumentRowCost, meaningFilteredDocumentWindowCost),
	"comment": meaningFilteredSizing(meaningFilteredCommentAllowance, meaningFilteredCommentPassFraction,
		meaningFilteredCommentRowCost, meaningFilteredCommentWindowCost),
}

// meaningFilteredBudgetOf is arm's budget as this server runs it: a test's tuning
// (meaningFilteredTuning) applied to the kind's.
func (s *server) meaningFilteredBudgetOf(arm *meaningVectorArmKind) meaningFilteredBudget {
	budget := meaningFilteredBudgets[arm.graph.Key]
	if s.meaningFilteredTuning != nil {
		budget = s.meaningFilteredTuning(arm.graph.Key, budget)
	}
	return budget
}

// meaningFilteredPath is the work a filtered statement does: the pass, or a dependent slice's read.
type meaningFilteredPath int

const (
	meaningFilteredPass        meaningFilteredPath = iota + 1
	meaningFilteredCode                            // complete count at or below T
	meaningFilteredWalk                            // count above T, or the pass stopped at R, or a pass index missing
	meaningFilteredFallback                        // the pass timed out
	meaningFilteredFirstSearch                     // the search was refused the place
)

// meaningFilteredOutcome is how a kind's pass ended.
type meaningFilteredOutcome int

const (
	meaningFilteredComplete meaningFilteredOutcome = iota + 1
	meaningFilteredRowBound
	meaningFilteredTimedOut
	meaningFilteredIndexesMissing
)

// String is the outcome as the search record's filtered_pass step names it.
func (outcome meaningFilteredOutcome) String() string {
	switch outcome {
	case meaningFilteredComplete:
		return searchOutcomeOK
	case meaningFilteredRowBound:
		return searchOutcomeRowBound
	case meaningFilteredTimedOut:
		return searchOutcomeTimedOut
	case meaningFilteredIndexesMissing:
		return searchOutcomeIndexesMissing
	}
	return ""
}

// meaningFilteredEvent is what a test's hook reads of filtered work (server.meaningFilteredSeen):
// a statement that starts under its allowance, seen with no lock held just before its batch is
// sent, or the end of a kind's pass, seen under its queue's lock before any dependent slice's item
// is queued, so a hook must not wait there.
type meaningFilteredEvent struct {
	graph       string
	project     string // empty for the pass
	path        meaningFilteredPath
	started     bool          // a statement starts under allowance; false: the pass ended
	allowance   time.Duration // started: the bound the statement runs under
	preparation time.Duration // pass ended: P
	outcome     meaningFilteredOutcome
}

// meaningFilteredPassState is one kind's pass in a search's queue and what it found: its dependent
// slices by project, when its first statement started (zero where none started), the one deadline
// every statement of it runs to, its time P and its outcome, each recorded once.
type meaningFilteredPassState struct {
	graph       string
	budget      meaningFilteredBudget
	slices      map[string]*meaningFilteredSlice // by project
	started     time.Time
	deadline    time.Time
	preparation time.Duration
	outcome     meaningFilteredOutcome
}

// projects is the pass's dependent slices' projects, sorted: the projects it counts.
func (pass *meaningFilteredPassState) projects() []string {
	return slices.Sorted(maps.Keys(pass.slices))
}

// meaningFilteredSlice is one dependent slice: the reach of its graph, the path its pass chose, the
// one deadline every statement of its work runs to, and what the complete pass counted of it.
type meaningFilteredSlice struct {
	pass     *meaningFilteredPassState // nil when the search was refused the place
	reach    store.MeaningReach
	path     meaningFilteredPath
	deadline time.Time // zero until its first statement starts
	count    int64
	counted  map[string]bool // window ids the complete pass counted, kept where count <= max(T, walk depth)
}

// filteredSearch reports whether the queue's document and comment slices above their bound take the
// count pass: a search of the present that sets status, author or a written time and ranks one of
// those kinds.
func (q *meaningQueue) filteredSearch() bool {
	return q.cutItems == nil && q.parameters.filtered() && slices.ContainsFunc(q.arms, meaningFilteredArm)
}

// meaningFilteredArm reports whether arm's slices above its bound take the count pass in a filtered
// search: the document and comment arms.
func meaningFilteredArm(arm *meaningVectorArmKind) bool {
	return slices.Contains(meaningVectorFormArms, arm)
}

// markFiltered reports whether a filtered walk that completed with rows read leaves its slice
// marked filter_budget: a fallback or a first-search walk always does; a walk the pass chose does
// where it came back short and the pass proved no complete count, or the count it proved holds a
// window the walk did not hand up. Equal counts prove no equal rows, so it compares ids.
func (q *meaningQueue) markFiltered(item *meaningItem, read []meaningRow) bool {
	slice := item.filtered
	if slice.path != meaningFilteredWalk {
		return true
	}
	if len(read) >= q.walkDepth(item.arm) {
		return false
	}
	if slice.pass.outcome != meaningFilteredComplete || slice.counted == nil {
		return true
	}
	walked := make(map[string]bool, len(read))
	for _, row := range read {
		walked[row.ID] = true
	}
	for id := range slice.counted {
		if !walked[id] {
			return true
		}
	}
	return false
}

// filteredPath is the filtered work item does, 0 for none.
func (item *meaningItem) filteredPath() meaningFilteredPath {
	switch {
	case item.kind == meaningPassItem:
		return meaningFilteredPass
	case item.filtered != nil:
		return item.filtered.path
	}
	return 0
}

// meaningPassAnswer is a pass's answer past its gate (meaningItemArm.passStatement): whether its
// read of the passing items passed R, and each project's window count, with the counted ids where
// the count is at most the bound the pass was given.
type meaningPassAnswer struct {
	Bounded  bool `json:"bounded"`
	Projects []struct {
		Project string   `json:"project"`
		Count   int64    `json:"count"`
		IDs     []string `json:"ids"`
	} `json:"projects"`
}

// recordPass keeps a pass's answer under q's lock: its outcome, and each dependent slice's count
// and counted ids where the count was complete; then the pass ends (endPass). A project the
// complete pass found no window of counts none.
func (q *meaningQueue) recordPass(item *meaningItem, answer meaningItemAnswer) error {
	var read meaningPassAnswer
	if err := json.Unmarshal([]byte(answer.rows), &read); err != nil {
		return fmt.Errorf("read the answer of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	pass := item.pass
	switch {
	case !answer.flag:
		pass.outcome = meaningFilteredIndexesMissing
	case read.Bounded:
		pass.outcome = meaningFilteredRowBound
	default:
		pass.outcome = meaningFilteredComplete
		for _, slice := range pass.slices {
			slice.counted = map[string]bool{}
		}
		for _, project := range read.Projects {
			slice := pass.slices[project.Project]
			if slice == nil {
				return fmt.Errorf("a meaning %s item of %s counted project %q, which it was not given", meaningItemMarker[item.kind], pass.graph, project.Project)
			}
			slice.count, slice.counted = project.Count, nil
			if project.IDs != nil {
				slice.counted = make(map[string]bool, len(project.IDs))
				for _, id := range project.IDs {
					slice.counted[id] = true
				}
			}
		}
	}
	q.endPass(item.arm, pass)
	return nil
}

// filteredTimeout is the bound of filtered work starting now, and false where none is left, so it
// starts nothing. It reads the share of the time left (shareLocked) at every start:
//   - a pass's statements all run to one deadline, fixed at its first start at f × min(A_f, share)
//     from then and tightened, never moved later, by the share at each retry; its time P counts
//     from the first statement it starts;
//   - a dependent slice's statements, a retry, a hand-off to another connection and a fallback
//     among them, all run to the slice's one deadline, fixed at its first start at
//     max(0, min(A_f − P, share)) from then, so the pass's time counts once against it, or at
//     max(0, share) for a first-search walk, which no pass precedes, and tightened, never
//     refreshed, by the share at each later start.
func (q *meaningQueue) filteredTimeout(item *meaningItem) (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock.Now()
	share := q.shareLocked(now)
	var deadline *time.Time
	if pass := item.pass; pass != nil {
		deadline = &pass.deadline
		if deadline.IsZero() {
			*deadline = now.Add(time.Duration(pass.budget.passFraction * float64(min(pass.budget.allowance, share))))
			if deadline.After(now) {
				pass.started = now
			}
		}
	} else {
		slice := item.filtered
		deadline = &slice.deadline
		if deadline.IsZero() {
			allowance := share
			if slice.pass != nil {
				allowance = min(slice.pass.budget.allowance-slice.pass.preparation, share)
			}
			*deadline = now.Add(max(0, allowance))
		}
	}
	if bound := now.Add(share); bound.Before(*deadline) {
		*deadline = bound
	}
	timeout := deadline.Sub(now)
	return timeout, timeout > 0
}

// filteredTimedOut is item's filtered work run out of its time, under q's lock: a statement its
// deadline ended, or a start that found no allowance left. A pass's partial count is discarded:
// it ends timed out (endPass), and each dependent slice takes a fallback, which starts only where
// the slice finds allowance left. A dependent slice's partial rows are discarded and the slice is
// left out, marked filter_budget, and starts no fallback.
func (q *meaningQueue) filteredTimedOut(item *meaningItem) {
	if item.pass == nil {
		q.causes = append(q.causes, searchCauseFilterBudget)
		return
	}
	item.pass.outcome = meaningFilteredTimedOut
	q.endPass(item.arm, item.pass)
}

// endPass ends pass, under q's lock, once its outcome is kept: it records its time P once, none
// where no statement of it started, lets a test see its end, and queues each dependent slice's item
// (queueDependents).
func (q *meaningQueue) endPass(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	if !pass.started.IsZero() {
		pass.preparation = q.clock.Now().Sub(pass.started)
	}
	if hook := q.s.meaningFilteredSeen; hook != nil {
		hook(meaningFilteredEvent{graph: pass.graph, path: meaningFilteredPass, preparation: pass.preparation, outcome: pass.outcome})
	}
	q.queueDependents(arm, pass)
}

// queueDependents queues, once pass has ended, each of its dependent slices' items: an exact read
// of the counted codes where the complete count is at most T, whatever the graph's state;
// otherwise a filtered walk, a fallback after a pass that timed out (queueFilteredWalk).
func (q *meaningQueue) queueDependents(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	for _, project := range pass.projects() {
		slice := pass.slices[project]
		if pass.outcome == meaningFilteredComplete && slice.count <= pass.budget.exactWindows {
			slice.path = meaningFilteredCode
			q.queue(&meaningItem{kind: meaningCodeItem, arm: arm, project: project, copies: slice.reach.Copies, filtered: slice})
			continue
		}
		slice.path = meaningFilteredWalk
		if pass.outcome == meaningFilteredTimedOut {
			slice.path = meaningFilteredFallback
		}
		q.queueFilteredWalk(arm, project, slice)
	}
}

// queueFirstSearches queues, in a search refused the extended-budget place, each of pass's
// dependent slices' first-search walk (queueFilteredWalk), within the slice's share of the time
// left alone (filteredTimeout). The pass never runs: it answers nothing a test sees and the record
// holds no step of it.
func (q *meaningQueue) queueFirstSearches(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	for _, project := range pass.projects() {
		slice := pass.slices[project]
		slice.pass, slice.path = nil, meaningFilteredFirstSearch
		q.queueFilteredWalk(arm, project, slice)
	}
}

// queueFilteredWalk queues slice's walk on its path where its graph is recorded warm, and marks the
// graph's own cause, graph_cold or graph_missing, where it cannot be walked.
func (q *meaningQueue) queueFilteredWalk(arm *meaningVectorArmKind, project string, slice *meaningFilteredSlice) {
	switch slice.reach.State {
	case store.MeaningReachWalked:
		q.queue(&meaningItem{kind: meaningWalkItem, arm: arm, project: project, copies: slice.reach.Copies, filtered: slice})
	case store.MeaningReachCold:
		q.causes = append(q.causes, searchCauseGraphCold)
	default:
		q.causes = append(q.causes, searchCauseGraphMissing)
	}
}

// meaningFilteredScanTuples is hnsw.max_scan_tuples in a filtered walk's batch: the walk keeps what
// its first graph search finds that passes the filter and scans no further, so its time bound, not
// a visit cap, limits it. meaningScanTuplesRestored is pgvector's default, which no production
// setting changes (searchMeaningScan), set back after the walk.
const (
	meaningFilteredScanTuples = "1"
	meaningScanTuplesRestored = "20000"
)

// meaningFilters is the set of q's filters a search sets, for which alone the pass writes its read
// of the passing items.
type meaningFilters uint8

const (
	meaningFilterStatus meaningFilters = 1 << iota
	meaningFilterAuthor
	meaningFilterSince
	meaningFilterUntil
)

func meaningFiltersOf(parameters searchParameters) meaningFilters {
	var filters meaningFilters
	if parameters.status != "" {
		filters |= meaningFilterStatus
	}
	if parameters.author != "" {
		filters |= meaningFilterAuthor
	}
	if parameters.since != nil {
		filters |= meaningFilterSince
	}
	if parameters.until != nil {
		filters |= meaningFilterUntil
	}
	return filters
}

// meaningFilteredFormKey is what a pass or code statement of the present is written over.
type meaningFilteredFormKey struct {
	arm      *meaningVectorArmKind
	kind     meaningItemKind
	window   searchWindow
	projects searchProjectScope
	filters  meaningFilters
}

// meaningFilteredForms keeps each pass and code statement for the process, written on its first
// use, as meaningItemForms keeps the other items'.
var meaningFilteredForms sync.Map

// meaningFilteredSQL is the pass (meaningPassItem) or code read (meaningCodeItem) of arm in a search
// of the present over window, projects and filters, kept in meaningFilteredForms. A code read
// reads no filter, so its form is one for every filter set.
func meaningFilteredSQL(arm *meaningVectorArmKind, kind meaningItemKind, window searchWindow, projects searchProjectScope, filters meaningFilters) meaningItemStatement {
	if kind == meaningCodeItem {
		filters = 0
	}
	key := meaningFilteredFormKey{arm: arm, kind: kind, window: window, projects: projects, filters: filters}
	if built, ok := meaningFilteredForms.Load(key); ok {
		return built.(meaningItemStatement)
	}
	a := meaningItemArmOf(arm, window, projects)
	statement := a.codeStatement()
	if kind == meaningPassItem {
		statement = a.passStatement(filters)
	}
	built, _ := meaningFilteredForms.LoadOrStore(key, statement)
	return built.(meaningItemStatement)
}

// passStatement is the count pass of a's kind (own: the dependent projects, R, and the count up to
// which it answers a project's window ids). Its gate reads whether every pass index is valid,
// ready and live on the statement's own snapshot, and every later CTE runs only under it. The
// passing items are the kind's search_items rows of those projects that pass every filter set,
// read through the index of the first of status (the issues of that status first, each read as a
// row), author and written time, the other filters tested on each row, and kept where the item's
// owner is live as the arm tests it; the read stops at R + 1 such rows. Under R, the windows are
// each passing item's copies of the kind with a code, by meaning_vectors_owner_idx, kept where
// they pass every test of the walk, so the count holds the windows a walk could hand up. It
// answers its gate and one jsonb object: whether the read passed R, and each project's window
// count with its ids where the count is at most the bound.
func (a meaningItemArm) passStatement(filters meaningFilters) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	projects, rows, bound := param(0)+"::text[]", param(1)+"::bigint", param(2)+"::bigint"
	credential := searchParam(a.seen)
	name := k.name + "_pass"
	gate := "(select current from " + name + "_gate)"
	itemKind := searchIndexedKinds[k.search]

	written := func(lead bool) string {
		var tests []string
		if filters&meaningFilterSince != 0 {
			tests = append(tests, "s.written_at >= q.updated_since")
		}
		if filters&meaningFilterUntil != 0 {
			tests = append(tests, "s.written_at < q.updated_to")
		}
		out := ""
		for _, test := range tests {
			if !lead {
				test = meaningVectorTestNeutral(test)
			}
			out += "\n     and " + test
		}
		return out
	}
	author := func(lead bool) string {
		if filters&meaningFilterAuthor == 0 {
			return ""
		}
		test := "(s.author ->> 'id') = q.author_filter"
		if !lead {
			test = meaningVectorTestNeutral(test)
		}
		return "\n     and " + test
	}

	body := name + `_gate as materialized (
  select ` + store.FilteredPassIndexesCurrentSQL + ` as current
),
`
	counted := "select count(*) as n from " + name + "_items"
	if filters&meaningFilterStatus != 0 {
		body += name + `_issues as materialized (
  select i.project_key, i.key
    from issues i, q
   where ` + gate + ` and i.project_key = any(` + projects + `) and i.status = q.status_filter
   limit ` + rows + ` + 1
),
` + name + `_items as materialized (
  select s.project_key, s.id
    from ` + name + `_issues i
    join search_items s on s.project_key = i.project_key and s.kind = '` + itemKind + `' and s.issue_key = i.key` + k.itemLive + `, q
   where true` + author(false) + written(false) + `
   limit ` + rows + ` + 1 - (select count(*) from ` + name + `_issues)
),
`
		counted = "select (select count(*) from " + name + "_issues) + (select count(*) from " + name + "_items) as n"
	} else {
		body += name + `_items as materialized (
  select s.project_key, s.id
    from search_items s` + k.itemLive + `, q
   where ` + gate + ` and s.project_key = any(` + projects + `) and s.kind = '` + itemKind + `'` + author(true) + written(filters&meaningFilterAuthor == 0) + `
   limit ` + rows + ` + 1
),
`
	}
	body += name + `_counted as materialized (
  ` + counted + `
),
` + name + `_windows as materialized (
  select v.project_key, v.id
    from ` + name + `_items s
    join meaning_vectors v on v.kind = '` + k.kind + `' and v.owner_id = s.id and v.project_key = any(` + projects + `)` + k.reads + meaningVectorSourceRead(k.kind, "$11", "") + `, q
   where (select n from ` + name + `_counted) <= ` + rows + ` and v.` + k.graph.Column + ` is not null and v.model = $11
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(a.window) + `
),
` + name + `_counts as materialized (
  select w.project_key as project, count(*) as count,
         case when count(*) <= ` + bound + ` then array_agg(w.id order by w.id) end as ids
    from ` + name + `_windows w
   group by w.project_key
),
`
	answer := "select " + gate + ", jsonb_build_object('bounded', (select n from " + name + "_counted) > " + rows +
		", 'projects', coalesce((select jsonb_agg(to_jsonb(x) order by x.project) from " + name + "_counts x), '[]'::jsonb))::text"
	text := "/* meaning " + meaningItemMarker[meaningPassItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+2)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}

// codeStatement is the exact read of a dependent slice's counted windows by their codes (own: the
// project, the query's bits, the window ids, the walk's depth): each window by the partition's
// primary key, the walk's depth of them nearest the query's bits by Hamming distance, in the walk's
// row shape. It tests nothing again, since the pass tested every window on the same snapshot. It
// orders by the distance plus 0, an expression no graph serves, so the read stays exact.
func (a meaningItemArm) codeStatement() meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	order := k.walkOrder(param(1))
	body := k.name + `_code as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, (` + order + `)::float8 as meaning_distance
    from meaning_vectors v
   where v.project_key = ` + param(0) + ` and v.kind = '` + k.kind + `' and v.id = any(` + param(2) + `::text[])
   order by (` + order + `) + 0, v.id
   limit ` + param(3) + `
),
`
	answer := "select true, " + meaningItemRows(k.name+"_code")
	text := "/* meaning " + meaningItemMarker[meaningCodeItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+3)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}
