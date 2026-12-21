package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// This file holds the measurement of the walked meaning reads the server sends
// (measureWalkedReads): the issue, ask and message arms of a search of the present and of a search
// at a past time, and the related-item check's cross-project leg (relatedOtherProjectsSQL). Each
// read is the statement the server sends, timed with the reach a bound of exact reads gives it
// beside the same statement with every walked project read exactly (meaningVectorReachExactly).

// walkedArmRead is one arm read: its name, its request, its kind, the name its CTEs are written
// under (meaning_<kind> at the present, cutArmNames at a cut), and the search the server reads it
// for, whose reach the measurement reads again under each bound of exact reads.
type walkedArmRead struct {
	name, target, kind, arm string
	parameters              searchParameters
}

// walkedLegRead is one read of the cross-project leg, for a check of project.
type walkedLegRead struct{ name, project string }

// walkedReadBounds are the bounds of exact reads the walked reads are measured under: production's
// (store.MeaningVectorExactWindows), under which a project of at most that many copies of a kind is
// read exactly, and 0, under which every project whose graph is resident is walked.
var walkedReadBounds = []int64{store.MeaningVectorExactWindows, 0}

// walkedReadRow is one walked read's measurement beside its exact form.
type walkedReadRow struct {
	name                 string
	bound                int64
	walked, exact        int
	fallbacks            int
	graphScans           int
	exactRuns, walkRuns  []time.Duration
	windowsKept, keptOf  int
	resultsKept, results int
}

// measureWalkedReads builds the corpus's partition graphs, records them resident and warms them,
// then, under each of walkedReadBounds, times each read as the server sends it with the reach that
// bound gives it beside the same statement with every walked project read exactly, runs times each
// after one untimed run, in a read transaction under the meaning scan's settings. Each walked read
// logs one analyzed plan with its buffers (walkedExplain), from which its row counts the scans of a
// partition's graph and the walked projects read exactly after a short walk; the row also says how
// much of the exact read the walk keeps: of the exact read's first 100 windows, and of its listed
// results.
func measureWalkedReads(t *testing.T, ctx context.Context, database *store.Store, handler http.Handler, served *server,
	tracer *walkTwinTracer, arms []walkedArmRead, legs []walkedLegRead, vector []float32, identity string, runs int) {
	t.Helper()
	started := time.Now()
	buildWalkTwinGraphs(t, database)
	t.Logf("built the partitions' graphs and recorded them resident in %v", time.Since(started).Round(time.Second))
	warmWalkedGraphs(t, ctx, database)
	reachArguments := 2*len(meaningVectorArmKinds) + 1
	var rows []walkedReadRow
	measure := func(name string, bound int64, reach meaningVectorReach, search int, arm string, walked, exact explaintest.Statement,
		prefix func(statement string) string, listed func(explaintest.Statement) []string) {
		row := walkedReadRow{name: name, bound: bound, walked: len(reach.walked[search]), exact: len(reach.exact[search])}
		row.exactRuns = timeWalkedRead(t, ctx, served, exact, runs)
		row.walkRuns = timeWalkedRead(t, ctx, served, walked, runs)
		row.graphScans, row.fallbacks = walkedExplain(t, ctx, served, fmt.Sprintf("%s at bound %d", name, bound), walked, arm, row.walked)
		row.windowsKept, row.keptOf = walkedShare(walkedFirst(t, ctx, served, prefix(exact.SQL), exact.Args), walkedFirst(t, ctx, served, prefix(walked.SQL), walked.Args))
		row.resultsKept, row.results = walkedShare(listed(exact), listed(walked))
		rows = append(rows, row)
		t.Logf("walked %s at bound %d: %d walked, %d exact, %d fallbacks, %d graph scans", name, bound, row.walked, row.exact, row.fallbacks, row.graphScans)
	}
	for _, read := range arms {
		tracer.take()
		if response := dispatchRequest(t, handler, http.MethodGet, read.target, nil, asOfCostReader); response.Code != http.StatusOK {
			t.Fatalf("%s answered %d: %s", read.name, response.Code, response.Body.String())
		}
		sent := tracer.take()
		if len(sent) == 0 {
			t.Fatalf("%s sent no meaning statement", read.name)
		}
		statement := sent[len(sent)-1]
		// The query mode the store puts in front of a statement it binds to a cut (store's
		// boundArgs) is no argument of the statement.
		statement.Args = slices.DeleteFunc(slices.Clone(statement.Args), func(argument any) bool {
			_, mode := argument.(pgx.QueryExecMode)
			return mode
		})
		if len(statement.Args) < reachArguments {
			t.Fatalf("%s's meaning statement binds %d arguments, fewer than its reach's %d", read.name, len(statement.Args), reachArguments)
		}
		base := statement.Args[:len(statement.Args)-reachArguments]
		search := searchKindByName[read.kind]
		column := "id"
		if read.kind != "issue" {
			column = "window_id"
		}
		prefix := func(sql string) string {
			return walkedPrefix(t, sql, "\nmeaning_"+read.kind+" as (", "meaning_"+read.kind+"_candidates", column, len(statement.Args))
		}
		listed := func(statement explaintest.Statement) []string { return walkedResults(t, ctx, served, statement) }
		for _, bound := range walkedReadBounds {
			reach := testMeaningVectorReachBound(t, ctx, database, read.parameters, bound)
			walked := explaintest.Statement{SQL: statement.SQL, Args: append(slices.Clip(base), meaningVectorBindings(reach)...)}
			exact := explaintest.Statement{SQL: statement.SQL, Args: append(slices.Clip(base), meaningVectorBindings(meaningVectorReachExactly(reach))...)}
			measure(read.name, bound, reach, search, read.arm, walked, exact, prefix, listed)
		}
	}
	for _, read := range legs {
		prefix := func(sql string) string {
			return walkedPrefix(t, sql, "\nbest as (", "other_project_candidates", "window_id", 7+reachArguments)
		}
		listed := func(statement explaintest.Statement) []string { return walkedLegResults(t, ctx, served, statement) }
		for _, bound := range walkedReadBounds {
			reach := testRelatedOtherProjectsReach(t, ctx, database, read.project, everyProjectViewer, bound)
			walked := explaintest.Statement{SQL: relatedOtherProjectsSQL, Args: relatedOtherProjectsArguments(reach, vector, read.project, identity, everyProjectViewer)}
			exact := explaintest.Statement{SQL: relatedOtherProjectsSQL, Args: relatedOtherProjectsArguments(meaningVectorReachExactly(reach), vector, read.project, identity, everyProjectViewer)}
			measure(read.name, bound, reach, searchAskKind, "other_project", walked, exact, prefix, listed)
		}
	}
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintf(writer, "read\tbound\twalked\texact\tfallbacks\tgraph scans\texact p50\tp95\tp99\twalked p50\tp95\tp99\tfirst 100 windows kept\tresults kept\n")
	for _, row := range rows {
		percentile := func(runs []time.Duration, p float64) time.Duration {
			return exactReadTiming{took: runs}.percentile(p).Round(time.Millisecond)
		}
		fmt.Fprintf(writer, "%s\t%d\t%d\t%d\t%d\t%d\t%v\t%v\t%v\t%v\t%v\t%v\t%d/%d\t%d/%d\n", row.name, row.bound, row.walked, row.exact, row.fallbacks, row.graphScans,
			percentile(row.exactRuns, 0.50), percentile(row.exactRuns, 0.95), percentile(row.exactRuns, 0.99),
			percentile(row.walkRuns, 0.50), percentile(row.walkRuns, 0.95), percentile(row.walkRuns, 0.99),
			row.windowsKept, row.keptOf, row.resultsKept, row.results)
	}
	_ = writer.Flush()
	t.Logf("walked reads beside exact ones, %d timed runs each:\n%s", runs, table.String())
}

// searchKindByName is each searched kind's place in searchIndexedKinds, by its name.
var searchKindByName = map[string]int{"issue": searchIssueKind, "ask": searchAskKind, "message": searchMessageKind}

// warmWalkedGraphs reads every partition of meaning_vectors and its graph into shared buffers with
// pg_prewarm where the server has it, and logs where it has not.
func warmWalkedGraphs(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_prewarm`); err != nil {
		t.Logf("no pg_prewarm, so the graphs are warmed by each read's untimed run alone: %v", err)
		return
	}
	var blocks int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(sum(pg_prewarm(c.oid)), 0) from pg_inherits h
		join pg_class p on p.oid = h.inhrelid
		join pg_class c on c.oid = p.oid or (c.relnamespace = p.relnamespace and c.relname = p.relname || '_hnsw')
	   where h.inhparent = 'public.meaning_vectors'::regclass`).Scan(&blocks); err != nil {
		t.Fatalf("warm the partitions and their graphs: %v", err)
	}
	t.Logf("warmed %d blocks of the partitions and their graphs", blocks)
}

// timeWalkedRead runs statement once untimed, then runs times, each in a read transaction under the
// meaning scan's settings, and answers each timed run's time.
func timeWalkedRead(t *testing.T, ctx context.Context, served *server, statement explaintest.Statement, runs int) []time.Duration {
	t.Helper()
	took := make([]time.Duration, 0, runs)
	for run := 0; run <= runs; run++ {
		started := time.Now()
		walkedQuery(t, ctx, served, statement, func(pgx.Rows) {})
		if run > 0 {
			took = append(took, time.Since(started))
		}
	}
	return took
}

// walkedExplain logs, under label, one analyzed plan with its buffers of statement, a walked read
// whose arm writes its CTEs under arm, run under the meaning scan's settings, and answers from
// another analyzed plan of it how many scans of a partition's graph ran, none meaning its walks
// sorted their partitions instead, and how many of its walked projects it read exactly after a
// short walk: the projects its <arm>_short named, at a cut, or every one of them where the exact
// read in its walk's place, <arm>_walk_exact, read a partition.
func walkedExplain(t *testing.T, ctx context.Context, served *server, label string, statement explaintest.Statement, arm string, walked int) (graphScans, fallbacks int) {
	t.Helper()
	explain := func(options string) string {
		tx, err := served.beginSearchScan(ctx, searchMeaningScan, time.Minute)
		if err != nil {
			t.Fatalf("begin the explained walk's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		rows, err := tx.Query(ctx, "explain ("+options+") "+statement.SQL, statement.Args...)
		if err != nil {
			t.Fatalf("explain the walked read: %v", err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("read the walked read's plan: %v", err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("explain the walked read: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	t.Logf("the plan of %s:\n%s", label, explain("analyze, buffers"))
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, []byte(explain("analyze, format json"))))
	for at, node := range nodes {
		switch {
		case node.Loops > 0 && walkTwinPartitionGraph.MatchString(node.Index):
			graphScans++
		case node.SubplanName == "CTE "+arm+"_short":
			fallbacks += int(node.Rows * node.Loops)
		case node.SubplanName == "CTE "+arm+"_walk_exact":
			for _, under := range explaintest.Subtree(nodes, at) {
				if nodes[under].Loops > 0 && walkTwinPartition.MatchString(nodes[under].Relation) {
					fallbacks = walked
					break
				}
			}
		}
	}
	return graphScans, fallbacks
}

// walkedQuery runs statement in a read transaction under the meaning scan's settings and hands its
// rows to read.
func walkedQuery(t *testing.T, ctx context.Context, served *server, statement explaintest.Statement, read func(pgx.Rows)) {
	t.Helper()
	tx, err := served.beginSearchScan(ctx, searchMeaningScan, time.Minute)
	if err != nil {
		t.Fatalf("begin the measured read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("run the measured read: %v\n%s", err, statement.SQL)
	}
	read(rows)
	for rows.Next() {
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("run the measured read: %v\n%s", err, statement.SQL)
	}
}

// walkedPrefix is statement up to the end of its candidates CTE, the CTE before end, then a CTE
// that names each of its arguments, arguments of them, which the simple protocol walkedFirst runs
// it by refuses to leave unnamed, and a read of its first 100 candidates' column, nearest first.
func walkedPrefix(t *testing.T, statement, end, candidates, column string, arguments int) string {
	t.Helper()
	at := strings.Index(statement, end)
	if at < 0 {
		t.Fatalf("the statement holds no %q:\n%s", end, statement)
	}
	named := make([]string, arguments)
	for index := range named {
		named[index] = "$" + strconv.Itoa(index+1)
	}
	return strings.TrimRight(strings.TrimSpace(statement[:at]), ",") + ",\nwalked_probe_parameters as (select " + strings.Join(named, ", ") + ")" +
		"\nselect " + column + "::text from " + candidates + " order by distance, " + column + " limit 100"
}

// walkedFirst answers what prefix, a statement walkedPrefix wrote, reads. It runs with every
// argument substituted by the client (the simple protocol), since the prefix leaves some of them
// unread but by name.
func walkedFirst(t *testing.T, ctx context.Context, served *server, prefix string, arguments []any) []string {
	t.Helper()
	simple := []any{pgx.QueryExecModeSimpleProtocol}
	for _, argument := range arguments {
		if bytes, ok := argument.([]byte); ok {
			argument = string(bytes)
		}
		simple = append(simple, argument)
	}
	var ids []string
	walkedQuery(t, ctx, served, explaintest.Statement{SQL: prefix, Args: simple}, func(rows pgx.Rows) {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("read a candidate: %v", err)
			}
			ids = append(ids, id)
		}
	})
	return ids
}

// walkedResults is the page a search statement lists, as each result's kind and id.
func walkedResults(t *testing.T, ctx context.Context, served *server, statement explaintest.Statement) []string {
	t.Helper()
	var listed []string
	walkedQuery(t, ctx, served, statement, func(rows pgx.Rows) {
		response, err := scanSearchRows(rows, exactReadCostQuery, searchDefaultLimit, 0, false)
		if err != nil {
			t.Fatalf("read the page: %v", err)
		}
		for _, result := range response.Results {
			listed = append(listed, result.Kind+" "+result.ID)
		}
	})
	return listed
}

// walkedLegResults is the asks the cross-project leg offers, by id.
func walkedLegResults(t *testing.T, ctx context.Context, served *server, statement explaintest.Statement) []string {
	t.Helper()
	var listed []string
	walkedQuery(t, ctx, served, statement, func(rows pgx.Rows) {
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatalf("read an offer: %v", err)
			}
			listed = append(listed, fmt.Sprint(values[10]))
		}
	})
	return listed
}

// walkedShare is how many of exact the walked read also holds, and how many exact holds.
func walkedShare(exact, walked []string) (kept, of int) {
	for _, id := range exact {
		if slices.Contains(walked, id) {
			kept++
		}
	}
	return kept, len(exact)
}
