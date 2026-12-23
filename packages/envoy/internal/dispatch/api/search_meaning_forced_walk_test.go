package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// forcedWalkTracer records every statement a server's pool sends, each statement of a batch
// among them, with its backend, its arguments, the SQLSTATE it ended with ("" for none) and when
// it ended. taken counts the statements take has handed out, so a statement that ends after the
// take that handed it out leaves the statements recorded since alone.
type forcedWalkTracer struct {
	mu    sync.Mutex
	sent  []forcedWalkSent
	taken int
}

// forcedWalkSent is one statement forcedWalkTracer recorded.
type forcedWalkSent struct {
	pid   uint32
	sql   string
	args  []any
	state string
	ended time.Time
}

type forcedWalkKey struct{}

func (r *forcedWalkTracer) add(sent forcedWalkSent) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sent)
	return r.taken + len(r.sent) - 1
}

func (r *forcedWalkTracer) end(at int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at -= r.taken
	if at < 0 {
		return
	}
	r.sent[at].ended = time.Now()
	if err != nil {
		r.sent[at].state = "error"
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			r.sent[at].state = pgErr.Code
		}
	}
}

func (r *forcedWalkTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, forcedWalkKey{}, r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}))
}

func (r *forcedWalkTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if at, ok := ctx.Value(forcedWalkKey{}).(int); ok {
		r.end(at, data.Err)
	}
}

func (r *forcedWalkTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *forcedWalkTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.end(r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}), data.Err)
}

func (r *forcedWalkTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// take answers the statements recorded since the last take, and forgets them.
func (r *forcedWalkTracer) take() []forcedWalkSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent, r.taken = nil, r.taken+len(sent)
	return sent
}

// forcedWalkItem is one item statement a search sent, read from its marker comment
// (/* meaning walk issue */ and so on): its kind, graph kind and project, at index at of the
// statements recorded, with the setting statements its backend sent before it in its transaction.
type forcedWalkItem struct {
	at       int
	kind     string
	graph    string
	project  string
	sent     forcedWalkSent
	settings []explaintest.Statement
}

// forcedWalkItems is every item statement of sent, each with its project, which a walk, an exact
// and a short item bind third from last (meaningQueue.itemArguments), and the settings its backend
// sent before it since its transaction began: every set local of a statement it sent alone, and
// every set_config of a batch (localSettingSQL).
func forcedWalkItems(sent []forcedWalkSent) []forcedWalkItem {
	var items []forcedWalkItem
	for at, statement := range sent {
		marker, found := strings.CutPrefix(statement.sql, "/* meaning ")
		if !found {
			continue
		}
		fields := strings.Fields(marker)
		item := forcedWalkItem{at: at, kind: fields[0], graph: fields[1], sent: statement}
		args := forcedWalkArgs(statement.args)
		if item.kind == "walk" || item.kind == "exact" || item.kind == "short" {
			offset := 3
			if item.kind != "walk" {
				offset = 1
				if item.kind == "short" {
					offset = 2
				}
			}
			if project, ok := args[len(args)-offset].(string); ok {
				item.project = project
			}
		}
		begun := 0
		for before := at - 1; before >= 0; before-- {
			if sent[before].pid == statement.pid && strings.HasPrefix(strings.ToLower(sent[before].sql), "begin") {
				begun = before
				break
			}
		}
		for _, earlier := range sent[begun:at] {
			if earlier.pid != statement.pid {
				continue
			}
			if earlier.sql == localSettingSQL {
				item.settings = append(item.settings, explaintest.Statement{SQL: earlier.sql, Args: earlier.args})
				continue
			}
			for _, part := range strings.Split(earlier.sql, "; ") {
				if strings.HasPrefix(part, "set local ") || strings.HasPrefix(part, "reset ") {
					item.settings = append(item.settings, explaintest.Statement{SQL: part})
				}
			}
		}
		items = append(items, item)
	}
	return items
}

// forcedWalkArgs is arguments without the query mode the store puts in front of a statement it
// binds to a cut, which is no argument of the statement.
func forcedWalkArgs(arguments []any) []any {
	return slices.DeleteFunc(slices.Clone(arguments), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
}

// sortsOn is settings without the walk's enable_sort = off.
func sortsOn(settings []explaintest.Statement) []explaintest.Statement {
	return slices.DeleteFunc(slices.Clone(settings), func(setting explaintest.Statement) bool {
		return setting.SQL == localSettingSQL && len(setting.Args) == 2 && setting.Args[0] == "enable_sort"
	})
}

// forcedWalkPlan is EXPLAIN (FORMAT JSON) of sql with arguments under settings, replayed in order
// in a read-only REPEATABLE READ transaction of its own that is rolled back.
func forcedWalkPlan(t testing.TB, database *store.Store, sql string, arguments []any, settings []explaintest.Statement) []explaintest.Node {
	t.Helper()
	return forcedWalkExplain(t, database, "explain (format json) ", sql, arguments, settings)
}

// forcedWalkAnalyzedPlan is forcedWalkPlan's plan executed, EXPLAIN (ANALYZE, FORMAT JSON).
func forcedWalkAnalyzedPlan(t testing.TB, database *store.Store, sql string, arguments []any, settings []explaintest.Statement) []explaintest.Node {
	t.Helper()
	return forcedWalkExplain(t, database, "explain (analyze, format json) ", sql, arguments, settings)
}

func forcedWalkExplain(t testing.TB, database *store.Store, explain, sql string, arguments []any, settings []explaintest.Statement) []explaintest.Node {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.SQL, setting.Args...); err != nil {
			t.Fatalf("replay %s %v: %v", setting.SQL, setting.Args, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, explain+sql, forcedWalkArgs(arguments)...).Scan(&raw); err != nil {
		t.Fatalf("explain %.80s: %v", sql, err)
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

// walkSubtree is the nodes under an item's walk CTE, <arm>_walk, of which an item statement writes
// one at most, or nil where nodes holds none.
func walkSubtree(nodes []explaintest.Node) []int {
	at := slices.IndexFunc(nodes, func(node explaintest.Node) bool {
		return strings.HasPrefix(node.SubplanName, "CTE ") && strings.HasSuffix(node.SubplanName, "_walk")
	})
	if at < 0 {
		return nil
	}
	return explaintest.Subtree(nodes, at)
}

// requireGraphWalk fails t unless the walk CTE in nodes, a walk of a slice of graph kind key,
// scans project's graph of that kind by its exact name, with no Sort or Incremental Sort between a
// scan of the walked partition and the CTE, and no scan of the partition's retired graph over every
// kind anywhere in the walk's subtree. A Sort under a window test's subplan, such as the read of an
// ask's state at a cut from its events, orders that read's own few rows and not the walk's.
func requireGraphWalk(t testing.TB, what string, nodes []explaintest.Node, project, key string) {
	t.Helper()
	subtree := walkSubtree(nodes)
	if subtree == nil {
		t.Errorf("%s: the plan holds no walk of the %s graph", what, key)
		return
	}
	partition := "meaning_vectors_p_" + strings.ToLower(project)
	graph := store.MeaningGraphName(partition, key)
	walked := false
	var sorts []int
	for _, at := range subtree {
		node := nodes[at]
		switch {
		case node.Index == partition+"_hnsw":
			t.Errorf("%s: the walk of %s scans the retired graph %s", what, project, node.Index)
		case node.Type == "Index Scan" && node.Index == graph:
			walked = true
		}
		if node.Relation != partition {
			continue
		}
		for above := node.Parent; above >= 0 && slices.Contains(subtree, above); above = nodes[above].Parent {
			if kind := nodes[above].Type; (kind == "Sort" || kind == "Incremental Sort") && !slices.Contains(sorts, above) {
				sorts = append(sorts, above)
			}
		}
	}
	for _, at := range sorts {
		t.Errorf("%s: the walk of %s's %s graph sorts (%s)", what, project, key, nodes[at].String())
	}
	if !walked {
		t.Errorf("%s: the walk of %s's %s slice scans no %s", what, project, key, graph)
	}
}

// requireSamePlanOutsideTheWalk fails t unless forced and sorted, the plans of one walk with sorts
// off and on, match node for node outside the walk CTE's subtree, and scan each relation inside it
// but the walked partition the same way.
func requireSamePlanOutsideTheWalk(t testing.TB, what string, forced, sorted []explaintest.Node, project, key string) {
	t.Helper()
	split := func(nodes []explaintest.Node) (outside, inside []string) {
		subtree := walkSubtree(nodes)
		for at, node := range nodes {
			described := node.Type + " " + node.Relation + " " + node.Index
			if !slices.Contains(subtree, at) {
				outside = append(outside, described)
			} else if node.Relation != "" && node.Relation != "meaning_vectors_p_"+strings.ToLower(project) {
				inside = append(inside, described)
			}
		}
		slices.Sort(inside)
		return outside, inside
	}
	forcedOutside, forcedInside := split(forced)
	sortedOutside, sortedInside := split(sorted)
	if !slices.Equal(forcedOutside, sortedOutside) {
		t.Errorf("%s: outside the walk the plan with sorts off reads %q, with sorts on %q", what, forcedOutside, sortedOutside)
	}
	if !slices.Equal(forcedInside, sortedInside) {
		t.Errorf("%s: inside the walk the plan with sorts off scans %q, with sorts on %q", what, forcedInside, sortedInside)
	}
}

// requireLockedRelations fails t where nodes scan a relation outside locked, other than a catalog
// and a partition of meaning_vectors of a project of projects.
func requireLockedRelations(t testing.TB, what string, nodes []explaintest.Node, locked, projects []string) {
	t.Helper()
	for _, node := range nodes {
		relation := node.Relation
		if relation == "" || strings.HasPrefix(relation, "pg_") || slices.Contains(locked, relation) {
			continue
		}
		if project, ok := strings.CutPrefix(relation, "meaning_vectors_p_"); ok && slices.ContainsFunc(projects, func(p string) bool { return strings.ToLower(p) == project }) {
			continue
		}
		t.Errorf("%s scans %s, outside the first helper's lock list %v", what, node.String(), locked)
	}
}

// forcedWalkWorld is a walk-twin template's database with a server whose every arm walks each
// slice of more than one copy (walkTwinServerOptions) through its graph, every graph recorded
// resident, its pool traced.
type forcedWalkWorld struct {
	database *store.Store
	handler  http.Handler
	served   *server
	tracer   *forcedWalkTracer
}

func newForcedWalkWorld(t *testing.T) *forcedWalkWorld {
	t.Helper()
	database := storetest.OpenFilled(t, walkTwinBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	handler, _, _, served := newRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer))
	return &forcedWalkWorld{database: database, handler: handler, served: served, tracer: tracer}
}

// forcedWalkTarget is a search of every kind of walkTwinQuery, which no row holds, so it answers
// the meaning lists alone; project narrows it where not "".
func forcedWalkTarget(project string) string {
	query := url.Values{"q": {walkTwinQuery}, "limit": {fmt.Sprint(searchMaxLimit)}}
	if project != "" {
		query.Set("project", project)
	}
	return "/api/v1/search/results?" + query.Encode()
}

// search answers target's response to the reader and the statements its server sent.
func (w *forcedWalkWorld) search(t *testing.T, target string) (string, []forcedWalkSent) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	response := wantStatus(t, "GET "+target, dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader), http.StatusOK)
	w.served.detached.Wait()
	return response.Body.String(), w.tracer.take()
}

// forcedWalkResults is body's results as the queue tests compare them: each one's kind, id and
// rank, in order, and its total; nothing of how long it took.
func forcedWalkResults(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		Total   int `json:"total"`
		Results []struct {
			Kind string  `json:"kind"`
			ID   string  `json:"id"`
			Rank float64 `json:"rank"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	ranked := []string{fmt.Sprintf("total=%d", response.Total)}
	for _, result := range response.Results {
		ranked = append(ranked, fmt.Sprintf("%s %s %.9f", result.Kind, result.ID, result.Rank))
	}
	return strings.Join(ranked, ", ")
}

// cause is the degraded cause the record of body's search names, "" for none.
func (w *forcedWalkWorld) cause(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		SearchID string `json:"search_id"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	var cause *string
	if err := w.database.Pool.QueryRow(t.Context(), `select degraded_cause from search_records where id = $1::uuid`, response.SearchID).Scan(&cause); err != nil {
		t.Fatalf("read the record of search %s: %v", response.SearchID, err)
	}
	return deref(cause)
}

// cut takes a cut once every write so far is in the keyword table of past text.
func (w *forcedWalkWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
	cut := databaseCut(t, w.database)
	fillTextVersionsPast(t, w.database, cut)
	return cut
}

// lockList is the relations the lock batch of a meaning queue of read locks beside the partitions
// (meaningQueue.lockRelations), as the world's server leaves them.
func (w *forcedWalkWorld) lockList(read *forcedWalkRead) []string {
	q := &meaningQueue{s: w.served, arms: read.arms}
	if read.cut {
		q.cutItems = map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement{}
	}
	return q.lockRelations()
}

// related answers bob's related-item check of HOME of walkTwinCheckTitle as a question's
// (POST /api/v1/projects/{key}/related), which runs the check's cross-project leg, and the
// statements the server sent.
func (w *forcedWalkWorld) related(t *testing.T) (*displaymodel.Suggestions, []forcedWalkSent) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	response := wantStatus(t, "the related-item check of HOME", dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	w.served.detached.Wait()
	return decodeBody[*displaymodel.Suggestions](t, response), w.tracer.take()
}

// relatedAlone is the statements the server sent for bob's related-item check of HOME alone, as the
// dashboard's form of the check runs it (GET /api/v1/projects/{key}/related), with no
// cross-project leg.
func (w *forcedWalkWorld) relatedAlone(t *testing.T) []forcedWalkSent {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	target := "/api/v1/projects/HOME/related?" + url.Values{"title": {walkTwinCheckTitle}, "text": {walkTwinCheckText}}.Encode()
	wantStatus(t, "GET "+target, dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader), http.StatusOK)
	w.served.detached.Wait()
	return w.tracer.take()
}

// legAlone is the statements the server sent for the cross-project leg of a check of HOME alone, run
// as the check of a question starts it (relatedOtherProjects), for a reader of every project.
func (w *forcedWalkWorld) legAlone(t *testing.T) []forcedWalkSent {
	t.Helper()
	w.tracer.take()
	if _, err := w.served.relatedOtherProjects(withHeldViewer(t.Context(), everyProjectViewer), queryVector(), "HOME",
		walkTwinEmbedder{}.Identity(), everyProjectViewer, nil); err != nil {
		t.Fatalf("the cross-project leg of HOME: %v", err)
	}
	return w.tracer.take()
}

// forcedWalkLeg reports whether statement is an item of the related-item check's cross-project leg,
// whose CTEs its arm names (relatedOtherProjectsArm).
func forcedWalkLeg(statement forcedWalkSent) bool {
	return strings.Contains(statement.sql, relatedOtherProjectsArm.name+"_")
}

// forcedWalkRead is one read whose items TestEveryWalkedSliceReadsItsKindsGraph holds: its name,
// the arms its meaning queue serves, whose relations its lock batch locks, and the items it sent.
type forcedWalkRead struct {
	name  string
	arms  []*meaningVectorArmKind
	cut   bool
	items []forcedWalkItem
}

// walks is r's walk items.
func (r *forcedWalkRead) walks() []forcedWalkItem {
	return slices.DeleteFunc(slices.Clone(r.items), func(item forcedWalkItem) bool { return item.kind != "walk" })
}

// relatedReads is bob's related-item check of HOME, a question's, as its two reads: the check's own
// items, and its cross-project leg's.
func (w *forcedWalkWorld) relatedReads(t *testing.T) (check, leg *forcedWalkRead) {
	t.Helper()
	_, sent := w.related(t)
	check = &forcedWalkRead{name: "the related-item check of HOME", arms: searchMeaningVectorArms}
	leg = &forcedWalkRead{name: "the check's cross-project leg", arms: []*meaningVectorArmKind{relatedOtherProjectsArm}}
	for _, item := range forcedWalkItems(sent) {
		if forcedWalkLeg(item.sent) {
			leg.items = append(leg.items, item)
		} else {
			check.items = append(check.items, item)
		}
	}
	return check, leg
}

// TestEveryWalkedSliceReadsItsKindsGraph holds every walk item a read sends to its slice's own
// graph, by name, with sorts priced off as production's walks are, and without them changing any
// read but the walk's order: a search of every project and of HOME at the present, a search of
// every project at a cut, and the related-item check of HOME, a question's, and its cross-project
// leg, on the walk-twin template, every slice of more than one copy walked and every graph recorded
// resident. Each walk is explained under the settings its backend sent before it in its
// transaction, replayed in order (plan F), and under the same settings without enable_sort = off
// (plan U). Each item is also explained under its settings, and every relation its plan scans must
// be in its queue's lock list.
//
// Controls, each for every read: (a) requireGraphWalk on U must report a sort for at least one of
// its slices; (b) a walk ordered by (distance) + 0, which no graph serves, must be reported; (c)
// once the reads are recorded, one slice's graph dropped and a graph over the partition's whole
// column built in its place, the slice's walk must be reported; (d) with embeddings left out of the
// lock list (server.meaningQueueLockLeaves), every item whose plan scans it must be reported.
func TestEveryWalkedSliceReadsItsKindsGraph(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	cut := w.cut(t)
	var reads []*forcedWalkRead
	for _, search := range []struct {
		name, target string
		cut          bool
	}{
		{"the search of every project", forcedWalkTarget(""), false},
		{"the search of HOME", forcedWalkTarget("HOME"), false},
		{"the search of every project at a cut", withAsOf(t, forcedWalkTarget(""), cut), true},
	} {
		_, sent := w.search(t, search.target)
		arms := meaningVectorArmKinds
		if search.cut {
			arms = searchMeaningVectorArms
		}
		reads = append(reads, &forcedWalkRead{name: search.name, arms: arms, cut: search.cut, items: forcedWalkItems(sent)})
	}
	check, leg := w.relatedReads(t)
	reads = append(reads, check, leg)
	walked := map[string]bool{}
	for _, read := range reads {
		if len(read.walks()) == 0 {
			t.Fatalf("%s sent no walk, so no control can run for it", read.name)
		}
		for _, walk := range read.walks() {
			walked[walk.graph] = true
		}
	}
	for _, kind := range store.MeaningGraphKinds {
		if !walked[kind.Key] {
			t.Errorf("the reads walked no %s slice: every slice of more than one copy must walk", kind.Key)
		}
	}
	for _, key := range []string{"issue", "ask", "message"} {
		if !slices.ContainsFunc(check.walks(), func(walk forcedWalkItem) bool { return walk.graph == key && walk.project == "HOME" }) {
			t.Errorf("%s walked no %s slice of HOME", check.name, key)
		}
	}
	if !slices.ContainsFunc(leg.walks(), func(walk forcedWalkItem) bool { return walk.graph == "ask" && walk.project == "SIDE" }) {
		t.Errorf("%s walked no ask slice of SIDE", leg.name)
	}
	for _, read := range reads {
		sorts := false
		for _, walk := range read.walks() {
			what := fmt.Sprintf("%s, the %s walk of %s (statement %d)", read.name, walk.graph, walk.project, walk.at)
			forced := forcedWalkPlan(t, w.database, walk.sent.sql, walk.sent.args, walk.settings)
			sorted := forcedWalkPlan(t, w.database, walk.sent.sql, walk.sent.args, sortsOn(walk.settings))
			requireGraphWalk(t, what, forced, walk.project, walk.graph)
			requireSamePlanOutsideTheWalk(t, what, forced, sorted, walk.project, walk.graph)
			failures := &forcedWalkRecorder{TB: t}
			requireGraphWalk(failures, what, sorted, walk.project, walk.graph)
			sorts = sorts || len(failures.lines) > 0
		}
		if !sorts {
			t.Errorf("control (a): with sorts on no walk of %s, of the %d recorded, sorts, so the forcing is not what walks", read.name, len(read.walks()))
		}
		locked := w.lockList(read)
		for _, item := range read.items {
			requireLockedRelations(t, fmt.Sprintf("%s, the %s item of %s's %s slice (statement %d)", read.name, item.kind, item.project, item.graph, item.at),
				forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings), locked, []string{"HOME", "SIDE"})
		}
	}
	t.Run("control (b): a walk ordered by an expression no graph serves", func(t *testing.T) {
		for _, read := range reads {
			first := read.walks()[0]
			at := strings.Index(first.sent.sql, "\n   order by ")
			if at < 0 {
				t.Fatalf("%s's walk holds no order by: %.200s", read.name, first.sent.sql)
			}
			end := strings.Index(first.sent.sql[at+1:], "\n")
			line := first.sent.sql[at+1 : at+1+end]
			distance := strings.TrimPrefix(strings.TrimSpace(line), "order by ")
			planted := strings.Replace(first.sent.sql, line, "   order by ("+distance+") + 0", 1)
			nodes := forcedWalkPlan(t, w.database, planted, first.sent.args, first.settings)
			explaintest.RequireControlFails(t, read.name+"'s walk", "ordered by (distance) + 0", "requireGraphWalk", nil, func(tb testing.TB) {
				requireGraphWalk(tb, "the planted walk", nodes, first.project, first.graph)
			})
		}
	})
	t.Run("control (e): a walk sorted above its graph scan", func(t *testing.T) {
		for _, read := range reads {
			first := read.walks()[0]
			at := strings.Index(first.sent.sql, "\n   order by ")
			end := strings.Index(first.sent.sql[at+1:], "\n")
			line := first.sent.sql[at+1 : at+1+end]
			planted := strings.Replace(first.sent.sql, line, line+", v.id", 1)
			nodes := forcedWalkPlan(t, w.database, planted, first.sent.args, first.settings)
			graph := store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(first.project), first.graph)
			if !slices.ContainsFunc(nodes, func(node explaintest.Node) bool { return node.Index == graph }) {
				t.Fatalf("control (e): %s's walk ordered by its distance and then its id scans no %s, so the control tests no sort above a graph scan", read.name, graph)
			}
			failures := &forcedWalkRecorder{TB: t}
			requireGraphWalk(failures, "the planted walk", nodes, first.project, first.graph)
			if !slices.ContainsFunc(failures.lines, func(line string) bool { return strings.Contains(line, " sorts (") }) {
				t.Errorf("control (e): %s's walk ordered by its distance and then its id keeps its graph scan and the check reported %q, want a sort",
					read.name, failures.lines)
			}
			t.Logf("control (e): the check reported %q, as the control must", failures.lines)
		}
	})
	t.Run("control (c): the slice's graph replaced by one over the whole column", func(t *testing.T) {
		// Each read's control replaces a slice no other read's has, the leg's and the check's first,
		// since each of them walks fewer slices.
		replaced := map[string]bool{}
		for _, read := range []*forcedWalkRead{leg, check, reads[0], reads[1], reads[2]} {
			at := slices.IndexFunc(read.walks(), func(walk forcedWalkItem) bool { return !replaced[walk.project+" "+walk.graph] })
			if at < 0 {
				t.Fatalf("%s walked no slice another read's control left in place", read.name)
			}
			walk := read.walks()[at]
			replaced[walk.project+" "+walk.graph] = true
			partition := "meaning_vectors_p_" + strings.ToLower(walk.project)
			kind, _ := store.MeaningGraphKindOf(walk.graph)
			seedExec(t, w.database, "drop the slice's graph", `drop index public.`+store.MeaningGraphName(partition, walk.graph))
			seedExec(t, w.database, "a graph over the whole column, as the retired one was",
				`create index if not exists `+partition+`_hnsw on public.`+partition+` using hnsw (`+kind.Column+` `+kind.OpClass+`) with (m = 16, ef_construction = 64)`)
			nodes := forcedWalkPlan(t, w.database, walk.sent.sql, walk.sent.args, walk.settings)
			explaintest.RequireControlFails(t, read.name+"'s walk", "its graph replaced by one over the whole column", "requireGraphWalk", nil, func(tb testing.TB) {
				requireGraphWalk(tb, "the walk over the replaced graph", nodes, walk.project, walk.graph)
			})
		}
	})
	t.Run("control (d): embeddings left out of the lock list", func(t *testing.T) {
		w.served.meaningQueueLockLeaves = []string{"embeddings"}
		defer func() { w.served.meaningQueueLockLeaves = nil }()
		for _, read := range reads {
			leaves := w.lockList(read)
			reported := 0
			for _, item := range read.items {
				nodes := forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings)
				scans := slices.ContainsFunc(nodes, func(node explaintest.Node) bool { return node.Relation == "embeddings" })
				failures := &forcedWalkRecorder{TB: t}
				requireLockedRelations(failures, "the item", nodes, leaves, []string{"HOME", "SIDE"})
				if scans && len(failures.lines) == 0 {
					t.Errorf("control (d): %s's %s item of %s scans embeddings and the lock list check reported nothing", read.name, item.kind, item.project)
				}
				if scans {
					reported++
				}
			}
			if reported == 0 {
				t.Errorf("control (d): no item of %s scans embeddings, so the check reads nothing of it", read.name)
			}
		}
	})
}

// forcedWalkRecorder is a testing.TB that keeps what a check reports in place of failing the test.
type forcedWalkRecorder struct {
	testing.TB
	lines []string
}

func (r *forcedWalkRecorder) Helper() {}

func (r *forcedWalkRecorder) Errorf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func (r *forcedWalkRecorder) Fatalf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

// requireKeyedReads fails t unless nodes, a candidate statement's plan, read each partition of
// meaning_vectors (at a cut, embeddings) by an Index Scan or Index Only Scan of one of its keyed
// indexes (keyed: its primary key or its (kind, id) index), with no Seq Scan, Bitmap Heap Scan or
// Hash Join over them, and name no partition outside projects.
func requireKeyedReads(t testing.TB, what string, nodes []explaintest.Node, keyed map[string][]string, projects []string) {
	t.Helper()
	read := func(relation string) bool {
		return strings.HasPrefix(relation, "meaning_vectors_p_") || relation == "embeddings"
	}
	for at, node := range nodes {
		switch {
		case node.Type == "Hash Join":
			for _, under := range explaintest.Subtree(nodes, at) {
				if read(nodes[under].Relation) {
					t.Errorf("%s joins %s by hash", what, nodes[under].String())
				}
			}
		case !read(node.Relation):
		case node.Type == "Seq Scan" || node.Type == "Bitmap Heap Scan":
			t.Errorf("%s reads %s", what, node.String())
		case (node.Type == "Index Scan" || node.Type == "Index Only Scan") && !slices.Contains(keyed[node.Relation], node.Index):
			t.Errorf("%s reads %s by %s, neither its primary key nor its (kind, id) index %v", what, node.Relation, node.Index, keyed[node.Relation])
		}
		if project, ok := strings.CutPrefix(node.Relation, "meaning_vectors_p_"); ok && !slices.ContainsFunc(projects, func(p string) bool { return strings.ToLower(p) == project }) {
			t.Errorf("%s names %s, a partition outside the walked projects %v", what, node.Relation, projects)
		}
	}
}

// requireProbesPruned fails t unless nodes, an executed candidate statement's plan, probe one
// partition of meaning_vectors for each walk row: under every Append over the partitions, the
// partitions' scans ran as many times in all as the Append did, each probe pruned at run time to
// its row's own partition, so a (kind, id) index, which does not lead with project_key, is never
// probed in another project's partition.
func requireProbesPruned(t testing.TB, what string, nodes []explaintest.Node) {
	t.Helper()
	for at, node := range nodes {
		if node.Type != "Append" || node.Loops == 0 {
			continue
		}
		partitions, loops := 0, 0.0
		for _, child := range nodes {
			if child.Parent == at && strings.HasPrefix(child.Relation, "meaning_vectors_p_") {
				partitions++
				loops += child.Loops
			}
		}
		if partitions > 0 && loops != node.Loops {
			t.Errorf("%s probes the partitions %.0f times for its %.0f walk rows' probes: a probe reads more than its row's own partition", what, loops, node.Loops)
		}
	}
}

// TestEveryKeyedReadProbesItsOwnPartitionByKey holds the candidate statement of each kind, at the
// present and at a cut, filled with up to 20 real walk keys from each of HOME's and SIDE's
// partitions (each kind's L lowered to 20, server.meaningGraphTuning), to reading each partition,
// or at a cut embeddings, through its primary key or its (kind, id) index, with no Seq Scan, Bitmap
// Heap Scan or Hash Join over them, and naming no partition but the walked projects'; and, executed
// at the present, to probing for each walk row its own partition alone, since the (kind, id) index
// does not lead with project_key. One control appends an empty string to m.id in the key test
// m.id = w.id, so no key serves the present's read; the other appends one to m.project_key in
// m.project_key = w.project_key, so no probe is pruned to its row's partition: each check must report
// its control.
func TestEveryKeyedReadProbesItsOwnPartitionByKey(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	w.served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.L, kind.D, kind.OneProjectDepth = 20, 40, 20
		return kind
	}
	keyed := map[string][]string{}
	rows, err := w.database.Pool.Query(t.Context(), `select c.relname::text, x.relname::text from pg_index i
		join pg_class c on c.oid = i.indrelid join pg_class x on x.oid = i.indexrelid
		where (c.relname like 'meaning_vectors_p_%' or c.relname = 'embeddings')
		  and (i.indisprimary or (select array_agg(a.attname::text order by k.at) from unnest(i.indkey) with ordinality k(attnum, at)
		                           join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum) = array['kind', 'id'])`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var relation, index string
		if err := rows.Scan(&relation, &index); err != nil {
			t.Fatal(err)
		}
		keyed[relation] = append(keyed[relation], index)
	}
	rows.Close()
	cut := w.cut(t)
	var present []forcedWalkItem
	kinds := map[string]bool{}
	for _, target := range []string{forcedWalkTarget(""), withAsOf(t, forcedWalkTarget(""), cut)} {
		_, sent := w.search(t, target)
		for _, item := range forcedWalkItems(sent) {
			if item.kind != "candidates" {
				continue
			}
			atCut := strings.Contains(item.sent.sql, " cut */")
			kinds[item.graph+map[bool]string{true: " cut", false: ""}[atCut]] = true
			what := fmt.Sprintf("the %s candidate statement (cut %t)", item.graph, atCut)
			requireKeyedReads(t, what, forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings), keyed, []string{"HOME", "SIDE"})
			if !atCut {
				requireProbesPruned(t, what, forcedWalkAnalyzedPlan(t, w.database, item.sent.sql, item.sent.args, item.settings))
				present = append(present, item)
			}
		}
	}
	for _, kind := range []string{"issue", "ask", "message", "document", "comment", "issue cut", "ask cut", "message cut"} {
		if !kinds[kind] {
			t.Errorf("the searches sent no %s candidate statement", kind)
		}
	}
	if len(present) == 0 {
		t.Fatal("no candidate statement of the present to plant the controls in")
	}
	control := present[0]
	planted := strings.Replace(control.sent.sql, "m.id = w.id", "m.id || '' = w.id", 1)
	if planted == control.sent.sql {
		t.Fatalf("the %s candidate statement holds no m.id = w.id", control.graph)
	}
	nodes := forcedWalkPlan(t, w.database, planted, control.sent.args, control.settings)
	explaintest.RequireControlFails(t, "the candidate statement", "with m.id || '' = w.id", "requireKeyedReads", nil, func(tb testing.TB) {
		requireKeyedReads(tb, "the planted candidate statement", nodes, keyed, []string{"HOME", "SIDE"})
	})
	unpruned := strings.Replace(control.sent.sql, "m.project_key = w.project_key", "m.project_key || '' = w.project_key", 1)
	if unpruned == control.sent.sql {
		t.Fatalf("the %s candidate statement holds no m.project_key = w.project_key", control.graph)
	}
	executed := forcedWalkAnalyzedPlan(t, w.database, unpruned, control.sent.args, control.settings)
	explaintest.RequireControlFails(t, "the candidate statement", "with m.project_key || '' = w.project_key", "requireProbesPruned", nil, func(tb testing.TB) {
		requireProbesPruned(tb, "the planted candidate statement", executed)
	})
}

// TestEachItemAtACutProbesEachWindowOnceUnderForcedIndexScans holds that each item of a search at a
// cut reads each window's source row once, by its key, and that no exact item reads a project the
// search walks: over the items of a search of every project at a cut with the
// arms on: once with the project_key fill recorded not done and once done, each on a server of
// its own, so that its read of the fill's record is its first. SIDE keeps 20 copies of asks and the
// ask kind's crossover is lowered to 40 (server.meaningGraphTuning), so the reach reads SIDE's ask
// slice exactly beside HOME's walked one of walkTwinItems asks: the reach counts a slice from the
// partition's statistics, and ANALYZE of a partition smaller than its sample (300 times
// default_statistics_target rows) reads every row, so each kind's share it records is the
// partition's exact count. The plan filler rows of another project (fillPlanEmbeddings) give
// embeddings a deployment's many rows under one model. Each item is executed under the settings its
// backend sent before it in its transaction, with sequential scans off, so each read of embeddings
// shows the index conditions it binds: an index scan's own, or those of a bitmap scan's index
// scans (cutItemProblems). Controls, each of which the check must
// report: (a) a walk item whose probe appends an empty string to e.id in e.id = v.id, so no key
// serves it; (b) an exact item whose read wraps v.project_key in coalesce, so no index serves it;
// (c) an exact item bound to a project the search walks for its kind.
func TestEachItemAtACutProbesEachWindowOnceUnderForcedIndexScans(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	seedExec(t, w.database, "SIDE's 20 copies of asks", `delete from public.meaning_vectors
		where project_key = 'SIDE' and kind = 'ask_part'
		  and id not in (select id from public.meaning_vectors where project_key = 'SIDE' and kind = 'ask_part' order by id limit 20)`)
	fillPlanEmbeddings(t, w.database, walkTwinEmbedder{}.Identity(), planOtherProject)
	cut := w.cut(t)
	forced := []explaintest.Statement{{SQL: "set local enable_seqscan = off"}}
	for _, labelled := range []bool{false, true} {
		recordEmbeddingProjectKeyFill(t, w.database, labelled)
		handler, _, _, served := newRegisteredTestServer(t, walkTwinServerOptions(t, w.database, w.tracer))
		served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			if kind.Key == "ask" {
				kind.ExactBound = 40
			}
			return kind
		}
		at := &forcedWalkWorld{database: w.database, handler: handler, served: served, tracer: w.tracer}
		_, sent := at.search(t, withAsOf(t, forcedWalkTarget(""), cut))
		var items []forcedWalkItem
		walked := map[string][]string{}
		for _, item := range forcedWalkItems(sent) {
			if !strings.Contains(item.sent.sql, " cut */") || item.kind != "walk" && item.kind != "exact" && item.kind != "short" {
				continue
			}
			items = append(items, item)
			if item.kind == "walk" {
				walked[item.graph] = append(walked[item.graph], item.project)
			}
		}
		sideAsks := slices.IndexFunc(items, func(item forcedWalkItem) bool {
			return item.kind == "exact" && item.graph == "ask" && item.project == "SIDE"
		})
		if sideAsks < 0 || !slices.Contains(walked["ask"], "HOME") {
			t.Fatalf("the fill done %t: the search at the cut read SIDE's asks exactly %t and walked HOME's %t, want both", labelled, sideAsks >= 0, slices.Contains(walked["ask"], "HOME"))
		}
		plan := func(item forcedWalkItem, sql string) []explaintest.Node {
			return forcedWalkAnalyzedPlan(t, w.database, sql, item.sent.args, append(slices.Clone(item.settings), forced...))
		}
		for _, item := range items {
			for _, problem := range cutItemProblems(item, plan(item, item.sent.sql), labelled, walked[item.graph]) {
				t.Errorf("the fill done %t: %s", labelled, problem)
			}
		}
		if !labelled {
			continue
		}
		walk := items[slices.IndexFunc(items, func(item forcedWalkItem) bool { return item.kind == "walk" })]
		unkeyed := strings.Replace(walk.sent.sql, "e.id = v.id", "e.id || '' = v.id", 1)
		if unkeyed == walk.sent.sql {
			t.Fatalf("the %s walk item of %s holds no e.id = v.id", walk.graph, walk.project)
		}
		unkeyedPlan := plan(walk, unkeyed)
		explaintest.RequireControlFails(t, "the walk item at the cut", "control (a): with e.id || '' = v.id", "cutItemProblems", nil, func(tb testing.TB) {
			for _, problem := range cutItemProblems(walk, unkeyedPlan, labelled, walked[walk.graph]) {
				tb.Errorf("%s", problem)
			}
		})
		exact := items[sideAsks]
		unbound := strings.Replace(exact.sent.sql, "where v.project_key = ", "where coalesce(v.project_key, '') = ", 1)
		if unbound == exact.sent.sql {
			t.Fatal("SIDE's exact ask item at the cut holds no where v.project_key = ")
		}
		unboundPlan := plan(exact, unbound)
		explaintest.RequireControlFails(t, "the exact item at the cut", "control (b): with coalesce(v.project_key, '')", "cutItemProblems", nil, func(tb testing.TB) {
			for _, problem := range cutItemProblems(exact, unboundPlan, labelled, walked[exact.graph]) {
				tb.Errorf("%s", problem)
			}
		})
		exactPlan := plan(exact, exact.sent.sql)
		rebound := exact
		rebound.project = "HOME"
		explaintest.RequireControlFails(t, "the exact item at the cut", "control (c): bound to HOME, which the search walks", "cutItemProblems", nil, func(tb testing.TB) {
			for _, problem := range cutItemProblems(rebound, exactPlan, labelled, walked[rebound.graph]) {
				tb.Errorf("%s", problem)
			}
		})
	}
}

// cutItemProblems is a phrase for each way item, an item of a search at a cut whose executed plan
// is nodes, reads a window's source row other than once by its key, or reads a project the search
// walks. Every read of embeddings that
// probes a copy's source row binds the window's kind and id in its index condition
// (cutReadsSourceProbe), and the probes run no more times than the item's reads of meaning_vectors
// hand up copies. A walk item reads embeddings by such probes alone. An exact or short item reads
// embeddings otherwise in one scan whose index conditions bind its kind and its project and,
// until the project_key fill is done (labelled), one more binding its kind and no project, each run
// at most once; an exact item is bound to no project of walked, the projects the search walks for
// its graph kind.
func cutItemProblems(item forcedWalkItem, nodes []explaintest.Node, labelled bool, walked []string) []string {
	what := fmt.Sprintf("the %s %s item of %s", item.kind, item.graph, item.project)
	var problems []string
	if item.kind == "exact" && slices.Contains(walked, item.project) {
		problems = append(problems, fmt.Sprintf("%s reads %s, a project the search walks for %s", what, item.project, item.graph))
	}
	var copies, probes float64
	projectScans, unlabelledScans := 0, 0
	for at, node := range nodes {
		conditions := node.IndexCond
		if node.Type == "Bitmap Heap Scan" {
			for _, under := range explaintest.Subtree(nodes, at) {
				if nodes[under].Type == "Bitmap Index Scan" {
					conditions += " " + nodes[under].IndexCond
				}
			}
		}
		bindsKind := (node.Type == "Index Scan" || node.Type == "Bitmap Heap Scan") && strings.Contains(conditions, "kind =")
		switch {
		case strings.HasPrefix(node.Relation, "meaning_vectors_p_"):
			copies += node.Rows * node.Loops
		case node.Relation != "embeddings":
		case cutReadsSourceProbe(node):
			probes += node.Loops
		case item.kind == "walk":
			problems = append(problems, fmt.Sprintf("%s reads embeddings by %s under %q, not by a probe of its primary key that binds the window's kind and id",
				what, node, node.IndexCond))
		case node.Loops > 1:
			problems = append(problems, fmt.Sprintf("%s reads embeddings by %s %.0f times, want once at most", what, node, node.Loops))
		case bindsKind && strings.Contains(conditions, "project_key ="):
			projectScans++
		case bindsKind && strings.Contains(conditions, "project_key IS NULL"):
			unlabelledScans++
		default:
			problems = append(problems, fmt.Sprintf("%s reads embeddings by %s under %q, filtered by %q, which does not bind both its kind and its project",
				what, node, conditions, node.Filter))
		}
	}
	if probes > copies {
		problems = append(problems, fmt.Sprintf("%s probes embeddings %.0f times for the %.0f copies its reads of meaning_vectors hand up, want at most one probe for each",
			what, probes, copies))
	}
	if item.kind == "walk" {
		return problems
	}
	unlabelled := 0
	if !labelled {
		unlabelled = 1
	}
	if projectScans != 1 || unlabelledScans != unlabelled {
		problems = append(problems, fmt.Sprintf("%s reads embeddings in %d scans binding its kind and its project and %d binding its kind and no project, want 1 and %d",
			what, projectScans, unlabelledScans, unlabelled))
	}
	return problems
}

// TestATimedOutItemRunsOnTheFirstHelper holds an item whose lock wait ran out on another
// connection to running on the first helper, which holds every lock an item takes: the search of
// every project is held once the first helper's lock batch has answered (afterMeaningQueueLocks),
// another connection starts a plain REINDEX of HOME's issue graph, which queues behind the first
// helper, and the search goes on with the first helper held off the shared queue
// (meaningFirstHelperOffShared), so another connection takes that slice's walk. The walk meets
// SQLSTATE 55P03, the first helper then runs the same walk on its backend, the search answers
// within its bound with the rows of the same search with no REINDEX, and the REINDEX ends only after
// the first helper's walk. The control sends a timed-out item to conn 0 and ends every helper
// (server.meaningTimeoutsToConn0): the REINDEX then ends before the walk runs again, and the check
// must report it.
func TestATimedOutItemRunsOnTheFirstHelper(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		control bool
	}{{"the first helper runs it", false}, {"the control: it goes to conn 0", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			target := forcedWalkTarget("")
			reference, _ := w.search(t, target)
			graph := "public." + store.MeaningGraphName("meaning_vectors_p_home", "issue")
			locked, proceed := make(chan struct{}), make(chan struct{})
			var once sync.Once
			w.served.afterMeaningQueueLocks = func(context.Context) {
				once.Do(func() {
					close(locked)
					<-proceed
				})
			}
			w.served.meaningFirstHelperOffShared = true
			w.served.meaningTimeoutsToConn0 = row.control
			w.served.detached.Wait()
			w.tracer.take()
			answered := make(chan string, 1)
			started := time.Now()
			go func() {
				answered <- dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader).Body.String()
			}()
			testwait.Receive(t, "the first helper's lock batch", locked)
			r := startRebuild(t, w.database, `reindex index `+graph)
			endedAt := make(chan time.Time, 1)
			go func() {
				<-r.ended
				endedAt <- time.Now()
			}()
			testwait.Until(t, "the REINDEX to queue behind the search", func() (bool, bool) {
				var waits bool
				if err := w.database.Pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1::int)) > 0`, r.pid).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			close(proceed)
			answer := testwait.Receive(t, "the search's answer", answered)
			took := time.Since(started)
			if err := r.wait(t, "the REINDEX to end"); err != nil {
				t.Fatalf("the REINDEX: %v", err)
			}
			ended := testwait.Receive(t, "the REINDEX's end time", endedAt)
			w.served.detached.Wait()
			sent := w.tracer.take()
			check := func(tb testing.TB) {
				var timedOut, rerun *forcedWalkItem
				items := forcedWalkItems(sent)
				for index := range items {
					item := &items[index]
					if item.kind != "walk" || item.graph != "issue" || item.project != "HOME" {
						continue
					}
					if item.sent.state == "55P03" && timedOut == nil {
						timedOut = item
					} else if timedOut != nil && item.sent.state == "" && rerun == nil {
						rerun = item
					}
				}
				if timedOut == nil || rerun == nil {
					tb.Errorf("the tracer recorded HOME's issue walk timing out %t and running again %t", timedOut != nil, rerun != nil)
					return
				}
				firstHelper := forcedWalkFirstHelper(sent)
				if rerun.sent.pid != firstHelper {
					tb.Errorf("HOME's issue walk ran again on backend %d, not the first helper's %d", rerun.sent.pid, firstHelper)
				}
				if ended.Before(rerun.sent.ended) {
					tb.Errorf("the REINDEX ended at %s, before the walk ran again at %s", ended.Format(time.StampMilli), rerun.sent.ended.Format(time.StampMilli))
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with a timed-out item sent to conn 0", "the first helper check", nil, check)
				return
			}
			check(t)
			if took >= searchStatementBound {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchStatementBound)
			}
			if got, want := forcedWalkResults(t, answer), forcedWalkResults(t, reference); got != want {
				t.Errorf("with the REINDEX queued the search answered\n%s\nwhere with none it answered\n%s", got, want)
			}
		})
	}
}

// forcedWalkFirstHelper is the backend of the first helper among sent: the one that sent the lock
// batch's read of meaningVectorLocksSQL.
func forcedWalkFirstHelper(sent []forcedWalkSent) uint32 {
	for _, statement := range sent {
		if statement.sql == meaningVectorLocksSQL {
			return statement.pid
		}
	}
	return 0
}

// TestAColdGraphsWalkEndsAtItsShare holds a walk of a graph built and not recorded resident to its
// share of the time left, and the cold budget's cap, on the walk-twin template with HOME's issue
// graph's residency row deleted, so the reach answers that slice cold, and one helper beside conn 0:
//   - its share: with the cap off (meaningColdBudget negative), in a search of every kind, whose
//     queue holds a walk of each kind of each project, so the cold item's share is a part of the
//     time left and not all of it (meaningQueue.coldShare), a pg_sleep of its share and a second
//     queued in the cold item's batch (beforeMeaningItem) meets SQLSTATE 57014 at its share, the
//     connection rolls back to the item's savepoint and takes its next item, and the search answers
//     within its bound with no HOME issue, marked meaning_partial with cause graph_cold. The other
//     connection is held after its current item until the cold item's connection has taken its next
//     one. Control: the cold item under the time left (meaningColdUnderTimeLeft) answers after the
//     sleep with HOME's issues and no mark;
//   - a graph not built: with HOME's issue graph dropped the reach reads the slice exactly, an exact
//     item for it is recorded, and the answer is unmarked. Control: such a slice left out
//     (meaningMissingLeftOut);
//   - the cap: with SIDE's issue graph's row deleted too, the second cold item held until the cold
//     budget has passed runs no walk statement, and the answer is marked graph_cold. Control: no
//     cap, and its walk statement is recorded.
func TestAColdGraphsWalkEndsAtItsShare(t *testing.T) {
	t.Parallel()
	forget := func(t *testing.T, w *forcedWalkWorld, project string) {
		t.Helper()
		seedExec(t, w.database, "forget "+project+"'s issue graph was read", `delete from public.meaning_vectors_residency
			where graph_oid = to_regclass('public.' || $1)`, store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(project), "issue"))
	}
	target := "/api/v1/search/results?" + url.Values{"q": {walkTwinQuery}, "kind": {"issue"}, "limit": {fmt.Sprint(searchMaxLimit)}}.Encode()
	marked := func(t *testing.T, w *forcedWalkWorld, answer string) (bool, string, string) {
		t.Helper()
		var response struct {
			Results []struct {
				ID string `json:"id"`
			} `json:"results"`
			Degraded string `json:"degraded"`
		}
		if err := json.Unmarshal([]byte(answer), &response); err != nil {
			t.Fatalf("decode the answer: %v", err)
		}
		home := slices.ContainsFunc(response.Results, func(result struct {
			ID string `json:"id"`
		}) bool {
			return strings.HasPrefix(result.ID, "HOME-")
		})
		return home, response.Degraded, w.cause(t, answer)
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"its share", false}, {"its share, the control: under the time left", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			forget(t, w, "HOME")
			w.served.meaningQueueHelpers = 1
			// The helper waits for its connection as long as the machine's load needs, so the cold
			// item's connection has one beside it to hold.
			w.served.meaningArmsAcquire = time.Minute
			w.served.meaningColdBudget = -1
			w.served.meaningColdUnderTimeLeft = row.control
			var mu sync.Mutex
			coldConn, coldTaken, coldShare := -1, false, time.Duration(0)
			next := make(chan struct{})
			w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
				mu.Lock()
				defer mu.Unlock()
				if seen.cold {
					coldConn, coldShare = seen.conn, seen.share
					return []string{fmt.Sprintf("select pg_sleep(%.3f)", (seen.share + time.Second).Seconds())}
				}
				if seen.conn == coldConn && !coldTaken {
					coldTaken = true
					close(next)
					return nil
				}
				if coldConn >= 0 && !coldTaken {
					// Held at most until the cold item's sleep is past, so a connection whose
					// item the cold connection waits on is let go.
					wait := coldShare + 2*time.Second
					mu.Unlock()
					select {
					case <-next:
					case <-time.After(wait):
					}
					mu.Lock()
				}
				return nil
			}
			started := time.Now()
			answer, sent := w.search(t, forcedWalkTarget(""))
			took := time.Since(started)
			home, degraded, cause := marked(t, w, answer)
			check := func(tb testing.TB) {
				cold := slices.IndexFunc(sent, func(statement forcedWalkSent) bool {
					return strings.HasPrefix(statement.sql, "select pg_sleep(") && statement.state == "57014"
				})
				if cold < 0 {
					tb.Errorf("no cold item's batch met SQLSTATE 57014 at its share")
					return
				}
				pid := sent[cold].pid
				undone, went := false, false
				for _, statement := range sent[cold+1:] {
					if statement.pid != pid {
						continue
					}
					if statement.sql == meaningItemUndo && statement.state == "" {
						undone = true
					}
					if undone && strings.HasPrefix(statement.sql, "/* meaning ") && statement.state == "" {
						went = true
						break
					}
				}
				if !undone || !went {
					tb.Errorf("after the cold walk its backend rolled back to the item's savepoint %t and took its next item %t", undone, went)
				}
				if home || degraded != contracts.SearchDegradedMeaningPartial || cause != searchCauseGraphCold {
					tb.Errorf("the search answered HOME's issues %t marked %q with cause %q, want none, meaning_partial and graph_cold", home, degraded, cause)
				}
			}
			if row.control {
				if !home || degraded != "" {
					t.Errorf("control: under the time left the search answered HOME's issues %t marked %q, want them and no mark", home, degraded)
				}
				explaintest.RequireControlFails(t, "the search", "with the cold walk under the time left", "the share check", nil, check)
				return
			}
			check(t)
			if took >= searchStatementBound {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchStatementBound)
			}
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"a graph not built", false}, {"a graph not built, the control: left out", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			seedExec(t, w.database, "drop HOME's issue graph", `drop index public.`+store.MeaningGraphName("meaning_vectors_p_home", "issue"))
			w.served.meaningMissingLeftOut = row.control
			answer, sent := w.search(t, target)
			home, degraded, _ := marked(t, w, answer)
			check := func(tb testing.TB) {
				exact := slices.ContainsFunc(forcedWalkItems(sent), func(item forcedWalkItem) bool {
					return item.kind == "exact" && item.graph == "issue" && item.project == "HOME"
				})
				if !exact || !home || degraded != "" {
					tb.Errorf("with HOME's issue graph not built the search read it exactly %t, answered HOME's issues %t and marked %q, want both and no mark", exact, home, degraded)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with a missing graph's slice left out", "the exact-read check", nil, check)
				return
			}
			check(t)
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"the cap", false}, {"the cap, the control: no cap", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			forget(t, w, "HOME")
			forget(t, w, "SIDE")
			if row.control {
				w.served.meaningColdBudget = -1
			}
			var mu sync.Mutex
			var colds []string
			w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
				if !seen.cold {
					return nil
				}
				mu.Lock()
				colds = append(colds, seen.project)
				second := len(colds) == 2
				mu.Unlock()
				if second {
					time.Sleep(meaningColdBudget + 200*time.Millisecond)
				}
				return nil
			}
			answer, sent := w.search(t, target)
			_, degraded, cause := marked(t, w, answer)
			mu.Lock()
			if len(colds) != 2 {
				t.Fatalf("the queue took %d cold items, %v, want HOME's and SIDE's", len(colds), colds)
			}
			second := colds[1]
			mu.Unlock()
			check := func(tb testing.TB) {
				walked := slices.ContainsFunc(forcedWalkItems(sent), func(item forcedWalkItem) bool {
					return item.kind == "walk" && item.graph == "issue" && item.project == second
				})
				if walked || degraded != contracts.SearchDegradedMeaningPartial || cause != searchCauseGraphCold {
					tb.Errorf("past the cold budget %s's cold walk ran %t, and the search marked %q with cause %q, want no walk, meaning_partial and graph_cold", second, walked, degraded, cause)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with no cap", "the cap check", nil, check)
				return
			}
			check(t)
		})
	}
}

// TestNoDocumentOrCommentItemReadsThePrefix holds every item statement of the document and comment
// arms, in every window and project scope, to reading no embedding_prefix, which is null on those
// rows: their walks order by their bits column. The control is the issue arm's walk, which reads
// the prefix, so the check can see one.
func TestNoDocumentOrCommentItemReadsThePrefix(t *testing.T) {
	t.Parallel()
	const prefix = "embedding_prefix"
	for _, arm := range meaningVectorFormArms {
		for kind := meaningWalkItem; kind <= meaningCandidatesItem; kind++ {
			if kind == meaningNoneItem && arm.none == nil {
				continue
			}
			for _, window := range []searchWindow{searchSince, searchUntil} {
				for _, projects := range []searchProjectScope{searchOneProject, searchSeveralProjects} {
					if statement := meaningItemSQL(arm, kind, window, projects); strings.Contains(statement.sql, prefix) {
						t.Errorf("the %s item of %s reads %s: %.300s", meaningItemMarker[kind], arm.name, prefix, statement.sql)
					}
				}
			}
		}
	}
	if !strings.Contains(meaningItemSQL(meaningVectorIssueArm, meaningWalkItem, searchSince, searchOneProject).sql, prefix) {
		t.Errorf("control: the issue arm's walk reads no %s, so the check cannot see a read of it", prefix)
	}
}

// TestTheSwitchOffTakesTheBeforeFillPath holds DISPATCH_MEANING_VECTOR_ARMS off, a server with no
// residency, on the walk-twin template with the fill recorded done and every graph recorded
// resident: a search of every project and a search of HOME open no helper and send no item, and send
// the set's own meaning form written for before the fill, whose issue, ask and message arms read
// every project exactly from embeddings; the related-item check of HOME, a question's, sends no
// item and its meaning statement of the form written for before the fill, and its cross-project
// leg sends no item and its read of that form; and ExplainSearch of a search of every project with
// MeaningVectorArms false answers that form and no item. The controls read the switch as on for one
// read alone - the server given a residency for one search, for the check of HOME alone (its GET
// form, which runs no leg) or for the leg alone, ExplainSearch asked with MeaningVectorArms set -
// and the check must report that read.
func TestTheSwitchOffTakesTheBeforeFillPath(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, walkTwinBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	options := walkTwinServerOptions(t, database, tracer)
	options.meaningVectors = nil
	handler, _, _, served := newRegisteredTestServer(t, options)
	w := &forcedWalkWorld{database: database, handler: handler, served: served, tracer: tracer}
	beforeFill := func(project string) string {
		parameters := searchParameters{project: project}
		statement, _ := meaningStatementFor(&parameters.statements().searchMeaningForms, project, true, false)
		return statement
	}
	checkSearch := func(tb testing.TB, what, form string, sent []forcedWalkSent) {
		for _, statement := range sent {
			switch {
			case strings.Contains(statement.sql, "set transaction snapshot"):
				tb.Errorf("%s opened a helper on backend %d", what, statement.pid)
			case strings.HasPrefix(statement.sql, "/* meaning "):
				tb.Errorf("%s sent the item %.40s", what, statement.sql)
			}
		}
		if !slices.ContainsFunc(sent, func(statement forcedWalkSent) bool { return statement.sql == form }) {
			tb.Errorf("%s sent no meaning statement of the form written for before the fill", what)
		}
	}
	for _, project := range []string{"", "HOME"} {
		what := "the search of " + cmpOr(project, "every project")
		_, sent := w.search(t, forcedWalkTarget(project))
		checkSearch(t, what, beforeFill(project), sent)
		t.Run("control: "+what+" with the switch on", func(t *testing.T) {
			served.deps.MeaningVectors = NewMeaningVectorResidency()
			_, sent := w.search(t, forcedWalkTarget(project))
			served.deps.MeaningVectors = nil
			explaintest.RequireControlFails(t, what, "with the switch on", "the before-fill check", nil, func(tb testing.TB) {
				checkSearch(tb, what, beforeFill(project), sent)
			})
		})
	}
	checkRelated := func(tb testing.TB, what string, sent []forcedWalkSent) {
		for _, statement := range sent {
			switch {
			case strings.Contains(statement.sql, "set transaction snapshot"):
				tb.Errorf("%s opened a helper on backend %d", what, statement.pid)
			case strings.HasPrefix(statement.sql, "/* meaning ") && !forcedWalkLeg(statement):
				tb.Errorf("%s sent the item %.40s", what, statement.sql)
			}
		}
		if !slices.ContainsFunc(sent, func(statement forcedWalkSent) bool {
			return statement.sql == relatedMeaningScopedBeforeFillStatement.plain || statement.sql == relatedMeaningJoinedBeforeFillStatement.plain
		}) {
			tb.Errorf("%s sent no meaning statement of the forms written for before the fill", what)
		}
	}
	checkLeg := func(tb testing.TB, what string, sent []forcedWalkSent) {
		for _, statement := range sent {
			if strings.HasPrefix(statement.sql, "/* meaning ") && forcedWalkLeg(statement) {
				tb.Errorf("%s sent the item %.40s", what, statement.sql)
			}
		}
		if !slices.ContainsFunc(sent, func(statement forcedWalkSent) bool { return statement.sql == relatedOtherProjectsBeforeFillSQL }) {
			tb.Errorf("%s sent no read of the form written for before the fill", what)
		}
	}
	_, sent := w.related(t)
	checkRelated(t, "the related-item check of HOME", sent)
	checkLeg(t, "the check's cross-project leg", sent)
	t.Run("control: the related-item check of HOME with the switch on", func(t *testing.T) {
		served.deps.MeaningVectors = NewMeaningVectorResidency()
		sent := w.relatedAlone(t)
		served.deps.MeaningVectors = nil
		explaintest.RequireControlFails(t, "the related-item check of HOME", "with the switch on", "the before-fill check", nil, func(tb testing.TB) {
			checkRelated(tb, "the related-item check of HOME", sent)
		})
	})
	t.Run("control: the cross-project leg with the switch on", func(t *testing.T) {
		served.deps.MeaningVectors = NewMeaningVectorResidency()
		sent := w.legAlone(t)
		served.deps.MeaningVectors = nil
		explaintest.RequireControlFails(t, "the cross-project leg", "with the switch on", "the before-fill check", nil, func(tb testing.TB) {
			checkLeg(tb, "the cross-project leg", sent)
		})
	})
	explain := func(arms bool) SearchPlan {
		plan, err := ExplainSearch(t.Context(), database.Pool, SearchPlanRequest{Words: walkTwinQuery, Vector: queryVector(), Embedder: walkTwinEmbedder{}.Identity(), MeaningVectorArms: arms})
		if err != nil && !errors.Is(err, errSearchPlanNoStatement) {
			t.Fatalf("ExplainSearch (arms %t): %v", arms, err)
		}
		return plan
	}
	checkExplain := func(tb testing.TB, plan SearchPlan) {
		if len(plan.Items) != 0 || plan.Statement != beforeFill("") {
			tb.Errorf("ExplainSearch answered %d items and the form written for before the fill %t, want none and that form", len(plan.Items), plan.Statement == beforeFill(""))
		}
	}
	checkExplain(t, explain(false))
	on := explain(true)
	explaintest.RequireControlFails(t, "ExplainSearch", "with MeaningVectorArms set", "the before-fill check", nil, func(tb testing.TB) { checkExplain(tb, on) })
}

// TestEveryQueueStatementRunsInsideItsBoundedTransaction holds R1 over the statements a meaning
// queue adds, with the arms on, in every shape a queue takes: a search of every project, a search
// of one project, a search of every project at a cut, and the related-item check of one project
// with its cross-project leg. Each item, on conn 0 and on every helper, the first helper's lock
// batch, and the statement that binds the queue's rows runs inside a transaction that, after its
// begin and before the statement, set a statement_timeout and the connection check
// (searchClientConnectionCheck), and that no commit or rollback ended before it; a rollback to a
// savepoint ends none. TestEverySearchStatementRunsInsideItsBoundedTransaction holds the same of a
// server with the arms off, whose searches run no queue. The control reads the search of every
// project's statements with the helpers' openings stripped of their settings, which the check must
// report.
func TestEveryQueueStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	// The search waits for its helpers' connections as long as the machine's load needs, so the
	// statements the check reads run on conn 0 and a helper.
	w.served.meaningArmsAcquire = time.Minute
	cut := w.cut(t)
	check := func(tb testing.TB, what string, sent []forcedWalkSent, helpers bool) {
		backends, checked := map[uint32]bool{}, 0
		for at, statement := range sent {
			item := strings.HasPrefix(statement.sql, "/* meaning ")
			page := !item && strings.Contains(statement.sql, "jsonb_to_recordset(")
			if !item && !page && statement.sql != meaningVectorLocksSQL {
				continue
			}
			checked++
			backends[statement.pid] = true
			timeout, check := false, false
			for earlier := at - 1; earlier >= 0; earlier-- {
				before := sent[earlier]
				if before.pid != statement.pid {
					continue
				}
				text := strings.ToLower(before.sql)
				if before.sql == localSettingSQL && len(before.args) == 2 && before.args[0] == "statement_timeout" {
					timeout = true
				}
				timeout = timeout || strings.Contains(text, "set local statement_timeout")
				check = check || strings.Contains(text, strings.ToLower(searchClientConnectionCheck))
				if searchTransactionEnds(text) {
					tb.Errorf("%s: the statement %.40s on backend %d ran after %q ended its transaction", what, statement.sql, statement.pid, text)
					break
				}
				if strings.HasPrefix(text, "begin") {
					if !timeout || !check {
						tb.Errorf("%s: the statement %.40s on backend %d ran in a transaction that set a statement_timeout %t and the connection check %t",
							what, statement.sql, statement.pid, timeout, check)
					}
					break
				}
			}
		}
		if checked == 0 {
			tb.Errorf("%s sent no queue statement, so the check read nothing of it", what)
		}
		if helpers && len(backends) < 2 {
			tb.Errorf("%s: the queue's statements ran on %d backends, want conn 0's and a helper's at least", what, len(backends))
		}
	}
	_, every := w.search(t, forcedWalkTarget(""))
	check(t, "the search of every project", every, true)
	_, one := w.search(t, forcedWalkTarget("HOME"))
	check(t, "the search of HOME", one, false)
	_, atCut := w.search(t, withAsOf(t, forcedWalkTarget(""), cut))
	check(t, "the search of every project at a cut", atCut, false)
	_, related := w.related(t)
	check(t, "the related-item check of HOME and its cross-project leg", related, false)
	stripped := slices.Clone(every)
	for at, statement := range stripped {
		if strings.Contains(statement.sql, "set transaction snapshot") {
			stripped[at].sql = statement.sql[:strings.Index(statement.sql, "; ")]
		}
	}
	explaintest.RequireControlFails(t, "the queue's statements", "with the helpers' openings stripped of their settings", "the bounded transaction check", nil, func(tb testing.TB) {
		check(tb, "the stripped search of every project", stripped, true)
	})
}
