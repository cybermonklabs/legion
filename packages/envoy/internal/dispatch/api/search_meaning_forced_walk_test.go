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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// forcedWalkTracer records every statement a server's pool sends, each statement of a batch
// among them, with its backend, its arguments, the SQLSTATE it ended with ("" for none) and when
// it ended.
type forcedWalkTracer struct {
	mu   sync.Mutex
	sent []forcedWalkSent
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
	return len(r.sent) - 1
}

func (r *forcedWalkTracer) end(at int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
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
	r.sent = nil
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
	if err := tx.QueryRow(ctx, "explain (format json) "+sql, forcedWalkArgs(arguments)...).Scan(&raw); err != nil {
		t.Fatalf("explain %.80s: %v", sql, err)
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

// walkSubtree is the nodes under the walk CTE of graph kind key, or nil where nodes holds none.
func walkSubtree(nodes []explaintest.Node, key string) []int {
	at := slices.IndexFunc(nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE meaning_"+key+"_walk" })
	if at < 0 {
		return nil
	}
	return explaintest.Subtree(nodes, at)
}

// requireGraphWalk fails t unless the walk CTE of graph kind key in nodes scans project's graph of
// that kind by its exact name, with no Sort or Incremental Sort in the walk's subtree and no scan of
// the partition's retired graph over every kind.
func requireGraphWalk(t testing.TB, what string, nodes []explaintest.Node, project, key string) {
	t.Helper()
	subtree := walkSubtree(nodes, key)
	if subtree == nil {
		t.Errorf("%s: the plan holds no walk of the %s graph", what, key)
		return
	}
	partition := "meaning_vectors_p_" + strings.ToLower(project)
	graph := store.MeaningGraphName(partition, key)
	walked := false
	for _, at := range subtree {
		node := nodes[at]
		switch {
		case node.Type == "Sort" || node.Type == "Incremental Sort":
			t.Errorf("%s: the walk of %s's %s graph sorts (%s)", what, project, key, node.String())
		case node.Index == partition+"_hnsw":
			t.Errorf("%s: the walk of %s scans the retired graph %s", what, project, node.Index)
		case node.Type == "Index Scan" && node.Index == graph:
			walked = true
		}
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
		subtree := walkSubtree(nodes, key)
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
	handler, _, _, served := newRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer, nil))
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

// lockList is the relations the first helper's lock batch locks beside the partitions
// (meaningQueue.lockRelations), as the world's server leaves them.
func (w *forcedWalkWorld) lockList() []string {
	return (&meaningQueue{s: w.served, arms: meaningVectorArmKinds}).lockRelations()
}

// TestEveryWalkedSliceReadsItsKindsGraph holds every walk item a search sends to its slice's own
// graph, by name, with sorts priced off as production's walks are, and without them changing any
// read but the walk's order: a search of every project and of HOME at the present, and of every
// project at a cut, on the walk-twin template, every slice of more than one copy walked and every
// graph recorded resident. Each walk is explained under the settings its backend sent before it in
// its transaction, replayed in order (plan F), and under the same settings without enable_sort = off
// (plan U). Each item is also explained under its settings, and every relation its plan scans must
// be in the first helper's lock list.
//
// Controls: (a) requireGraphWalk on U must report a sort for at least one slice; (b) a walk ordered
// by (distance) + 0, which no graph serves, must be reported; (c) once the reads are recorded, one
// slice's graph dropped and a graph over the partition's whole prefix built in its place, the
// slice's walk must be reported; (d) with embeddings left out of the lock list
// (server.meaningQueueLockLeaves), every item whose plan scans it must be reported.
func TestEveryWalkedSliceReadsItsKindsGraph(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	cut := w.cut(t)
	var walks, items []forcedWalkItem
	for _, target := range []string{forcedWalkTarget(""), forcedWalkTarget("HOME"), withAsOf(t, forcedWalkTarget(""), cut)} {
		_, sent := w.search(t, target)
		for _, item := range forcedWalkItems(sent) {
			items = append(items, item)
			if item.kind == "walk" {
				walks = append(walks, item)
			}
		}
	}
	walked := map[string]bool{}
	for _, walk := range walks {
		walked[walk.graph] = true
	}
	for _, kind := range store.MeaningGraphKinds {
		if !walked[kind.Key] {
			t.Errorf("the searches walked no %s slice: every slice of more than one copy must walk", kind.Key)
		}
	}
	sorts := false
	for _, walk := range walks {
		what := fmt.Sprintf("the %s walk of %s (statement %d)", walk.graph, walk.project, walk.at)
		forced := forcedWalkPlan(t, w.database, walk.sent.sql, walk.sent.args, walk.settings)
		sorted := forcedWalkPlan(t, w.database, walk.sent.sql, walk.sent.args, sortsOn(walk.settings))
		requireGraphWalk(t, what, forced, walk.project, walk.graph)
		requireSamePlanOutsideTheWalk(t, what, forced, sorted, walk.project, walk.graph)
		failures := &forcedWalkRecorder{TB: t}
		requireGraphWalk(failures, what, sorted, walk.project, walk.graph)
		sorts = sorts || len(failures.lines) > 0
	}
	if !sorts {
		t.Errorf("control (a): with sorts on no walk of the %d recorded sorts, so the forcing is not what walks", len(walks))
	}
	locked := w.lockList()
	for _, item := range items {
		requireLockedRelations(t, fmt.Sprintf("the %s item of %s's %s slice (statement %d)", item.kind, item.project, item.graph, item.at),
			forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings), locked, []string{"HOME", "SIDE"})
	}
	if len(walks) == 0 {
		t.Fatal("the searches sent no walk, so no control can run")
	}
	first := walks[0]
	t.Run("control (b): a walk ordered by an expression no graph serves", func(t *testing.T) {
		at := strings.Index(first.sent.sql, "\n   order by ")
		if at < 0 {
			t.Fatalf("the walk holds no order by: %.200s", first.sent.sql)
		}
		end := strings.Index(first.sent.sql[at+1:], "\n")
		line := first.sent.sql[at+1 : at+1+end]
		distance := strings.TrimPrefix(strings.TrimSpace(line), "order by ")
		planted := strings.Replace(first.sent.sql, line, "   order by ("+distance+") + 0", 1)
		nodes := forcedWalkPlan(t, w.database, planted, first.sent.args, first.settings)
		explaintest.RequireControlFails(t, "the walk", "ordered by (distance) + 0", "requireGraphWalk", nil, func(tb testing.TB) {
			requireGraphWalk(tb, "the planted walk", nodes, first.project, first.graph)
		})
	})
	t.Run("control (c): the slice's graph replaced by one over the whole prefix", func(t *testing.T) {
		partition := "meaning_vectors_p_" + strings.ToLower(first.project)
		kind, _ := store.MeaningGraphKindOf(first.graph)
		column := kind.Column
		seedExec(t, w.database, "drop the slice's graph", `drop index public.`+store.MeaningGraphName(partition, first.graph))
		seedExec(t, w.database, "a graph over the whole column, as the retired one was",
			`create index `+partition+`_hnsw on public.`+partition+` using hnsw (`+column+` `+kind.OpClass+`) with (m = 16, ef_construction = 64)`)
		nodes := forcedWalkPlan(t, w.database, first.sent.sql, first.sent.args, first.settings)
		explaintest.RequireControlFails(t, "the walk", "its graph replaced by one over the whole column", "requireGraphWalk", nil, func(tb testing.TB) {
			requireGraphWalk(tb, "the walk over the replaced graph", nodes, first.project, first.graph)
		})
	})
	t.Run("control (d): embeddings left out of the lock list", func(t *testing.T) {
		w.served.meaningQueueLockLeaves = []string{"embeddings"}
		defer func() { w.served.meaningQueueLockLeaves = nil }()
		leaves := w.lockList()
		reported := 0
		for _, item := range items {
			nodes := forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings)
			scans := slices.ContainsFunc(nodes, func(node explaintest.Node) bool { return node.Relation == "embeddings" })
			failures := &forcedWalkRecorder{TB: t}
			requireLockedRelations(failures, "the item", nodes, leaves, []string{"HOME", "SIDE"})
			if scans && len(failures.lines) == 0 {
				t.Errorf("control (d): the %s item of %s scans embeddings and the lock list check reported nothing", item.kind, item.project)
			}
			if scans {
				reported++
			}
		}
		if reported == 0 {
			t.Errorf("control (d): no item scans embeddings, so the check reads nothing")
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
// meaning_vectors (at a cut, embeddings) by an Index Scan or Index Only Scan of its primary key, with
// no Seq Scan, Bitmap Heap Scan or Hash Join over them, and name no partition outside projects.
func requireKeyedReads(t testing.TB, what string, nodes []explaintest.Node, primary map[string]string, projects []string) {
	t.Helper()
	keyed := func(relation string) bool {
		return strings.HasPrefix(relation, "meaning_vectors_p_") || relation == "embeddings"
	}
	for at, node := range nodes {
		switch {
		case node.Type == "Hash Join":
			for _, under := range explaintest.Subtree(nodes, at) {
				if keyed(nodes[under].Relation) {
					t.Errorf("%s joins %s by hash", what, nodes[under].String())
				}
			}
		case !keyed(node.Relation):
		case node.Type == "Seq Scan" || node.Type == "Bitmap Heap Scan":
			t.Errorf("%s reads %s", what, node.String())
		case (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index != primary[node.Relation]:
			t.Errorf("%s reads %s by %s, not its primary key %s", what, node.Relation, node.Index, primary[node.Relation])
		}
		if project, ok := strings.CutPrefix(node.Relation, "meaning_vectors_p_"); ok && !slices.ContainsFunc(projects, func(p string) bool { return strings.ToLower(p) == project }) {
			t.Errorf("%s names %s, a partition outside the walked projects %v", what, node.Relation, projects)
		}
	}
}

// TestEveryKeyedReadProbesItsPartitionsPrimaryKey holds the candidate statement of each kind, at
// the present and at a cut, filled with up to 20 real walk keys from each of HOME's and SIDE's
// partitions (each kind's L lowered to 20, server.meaningGraphTuning), to reading each partition,
// or at a cut embeddings, through its primary key, with no Seq Scan, Bitmap Heap Scan or Hash Join
// over them, and naming no partition but the walked projects'. The control appends an empty string
// to m.id in the key test m.id = w.id, so no key serves the present's read: the check must report it.
func TestEveryKeyedReadProbesItsPartitionsPrimaryKey(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	w.served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.L, kind.D, kind.OneProjectDepth = 20, 40, 20
		return kind
	}
	primary := map[string]string{}
	rows, err := w.database.Pool.Query(t.Context(), `select c.relname::text, x.relname::text from pg_index i
		join pg_class c on c.oid = i.indrelid join pg_class x on x.oid = i.indexrelid
		where i.indisprimary and (c.relname like 'meaning_vectors_p_%' or c.relname = 'embeddings')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var relation, index string
		if err := rows.Scan(&relation, &index); err != nil {
			t.Fatal(err)
		}
		primary[relation] = index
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
			requireKeyedReads(t, what, forcedWalkPlan(t, w.database, item.sent.sql, item.sent.args, item.settings), primary, []string{"HOME", "SIDE"})
			if !atCut {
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
		t.Fatal("no candidate statement of the present to plant the control in")
	}
	control := present[0]
	planted := strings.Replace(control.sent.sql, "m.id = w.id", "m.id || '' = w.id", 1)
	if planted == control.sent.sql {
		t.Fatalf("the %s candidate statement holds no m.id = w.id", control.graph)
	}
	nodes := forcedWalkPlan(t, w.database, planted, control.sent.args, control.settings)
	explaintest.RequireControlFails(t, "the candidate statement", "with m.id || '' = w.id", "requireKeyedReads", nil, func(tb testing.TB) {
		requireKeyedReads(tb, "the planted candidate statement", nodes, primary, []string{"HOME", "SIDE"})
	})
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
//   - its share: with the cap off (meaningColdBudget negative), a pg_sleep of its share and a second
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
			answer, sent := w.search(t, target)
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
// every project exactly from embeddings; and ExplainSearch of a search of every project with
// MeaningVectorArms false answers that form and no item. The controls read the switch as on for one
// read alone - the server given a residency for one search, ExplainSearch asked with
// MeaningVectorArms set - and the check must report that read.
func TestTheSwitchOffTakesTheBeforeFillPath(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, walkTwinBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	options := walkTwinServerOptions(t, database, tracer, nil)
	options.meaningVectors = nil
	handler, _, _, served := newRegisteredTestServer(t, options)
	w := &forcedWalkWorld{database: database, handler: handler, served: served, tracer: tracer}
	beforeFill := func(project string) string {
		parameters := searchParameters{project: project, meaningVectorsBeforeFill: true}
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
// queue adds, with the arms on: each item, on conn 0 and on every helper, and the first helper's
// lock batch, runs inside a transaction that, after its begin and before the statement, set a
// statement_timeout and the connection check (searchClientConnectionCheck), and that no commit or
// rollback ended before it; a rollback to a savepoint ends none.
// TestEverySearchStatementRunsInsideItsBoundedTransaction holds the same of a server with the arms
// off, whose searches run no queue. The control reads the same statements with the helpers'
// openings stripped of their settings, which the check must report.
func TestEveryQueueStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	_, sent := w.search(t, forcedWalkTarget(""))
	check := func(tb testing.TB, sent []forcedWalkSent) {
		backends := map[uint32]bool{}
		for at, statement := range sent {
			if !strings.HasPrefix(statement.sql, "/* meaning ") && statement.sql != meaningVectorLocksSQL {
				continue
			}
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
					tb.Errorf("the statement %.40s on backend %d ran after %q ended its transaction", statement.sql, statement.pid, text)
					break
				}
				if strings.HasPrefix(text, "begin") {
					if !timeout || !check {
						tb.Errorf("the statement %.40s on backend %d ran in a transaction that set a statement_timeout %t and the connection check %t", statement.sql, statement.pid, timeout, check)
					}
					break
				}
			}
		}
		if len(backends) < 2 {
			tb.Errorf("the queue's statements ran on %d backends, want conn 0's and a helper's at least", len(backends))
		}
	}
	check(t, sent)
	stripped := slices.Clone(sent)
	for at, statement := range stripped {
		if strings.Contains(statement.sql, "set transaction snapshot") {
			stripped[at].sql = statement.sql[:strings.Index(statement.sql, "; ")]
		}
	}
	explaintest.RequireControlFails(t, "the queue's statements", "with the helpers' openings stripped of their settings", "the bounded transaction check", nil, func(tb testing.TB) {
		check(tb, stripped)
	})
}
