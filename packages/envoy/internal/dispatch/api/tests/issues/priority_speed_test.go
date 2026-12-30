//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const speedCustomPlans = 5

const speedAdvancesRatio = 2.0

const speedPriorityFullName = "the whole priorities body"

const (
	speedBodyCustomBuffers     = 7000
	speedBodyGenericBuffers    = 7000
	speedSummaryCustomBuffers  = 1000
	speedSummaryGenericBuffers = 2000
)

type speedReadings struct {
	advancesRead   apitest.SpeedWork
	advancesUnread apitest.SpeedWork
	scanRead       speedScan
	scanUnread     speedScan
	pagedIssues    speedRequestWork
	prioritiesFull speedRequestWork
	prioritiesLite speedRequestWork
	priorityGrowth speedPriorityGrowth
}

const speedScanRuns = 5

const (
	speedScanAllocsPerID  = 1
	speedScanAllocsPerRow = 3
)

const (
	speedBodyAllocsPerRelation    = 13.5
	speedSummaryAllocsPerRelation = 9.5
)

//nolint:paralleltest // it counts allocations with testing.AllocsPerRun, which counts every goroutine of the process.
func TestAdvancesListingSpeed(t *testing.T) {
	readings := measureSpeedCorpus(t)
	work, reference := readings.advancesRead, readings.advancesUnread
	t.Log(reference.String())
	t.Log(work.String())
	rows, buffers := work.Rows/reference.Rows, work.Buffers/reference.Buffers
	t.Logf("the relation read costs %.2fx the rows and %.2fx the buffer accesses of the same page without it, at most %.2fx each",
		rows, buffers, speedAdvancesRatio)
	if rows > speedAdvancesRatio || buffers > speedAdvancesRatio {
		t.Errorf("%s reads its advances relations in %.0f rows and %.0f buffer accesses against %.0f rows and %.0f buffer accesses without them (%.2fx and %.2fx), want each at most %.2fx",
			work.Name, work.Rows, work.Buffers, reference.Rows, reference.Buffers, rows, buffers, speedAdvancesRatio)
	}
	read, unread := readings.scanRead, readings.scanUnread
	extra, allowed := read.allocs-unread.allocs, float64(speedScanAllocsPerID*read.ids+speedScanAllocsPerRow*speedCorpusPage)
	t.Logf("its Go side allocates %.0f objects for the page against %.0f without the relation (%.2fx): %.0f more for %d ids over %d rows, at most %.0f",
		read.allocs, unread.allocs, read.allocs/unread.allocs, extra, read.ids, speedCorpusPage, allowed)
	if extra > allowed {
		t.Errorf("scanning a page of %d issues with its advances relations allocates %.0f objects against %.0f without them, %.0f more for %d ids, want at most %d an id and %d a row more, %.0f",
			speedCorpusPage, read.allocs, unread.allocs, extra, read.ids, speedScanAllocsPerID, speedScanAllocsPerRow, allowed)
	}
}

//nolint:paralleltest // it counts allocations with testing.AllocsPerRun, which counts every goroutine of the process.
func TestPrioritiesReadSpeed(t *testing.T) {
	readings := measureSpeedCorpus(t)
	paged := readings.pagedIssues
	for _, read := range []speedRequestWork{paged, readings.prioritiesFull, readings.prioritiesLite} {
		t.Log(read.String())
		for _, work := range slices.Concat(read.custom, read.generic) {
			t.Log("  " + work.String())
		}
		t.Log("  " + read.gate())
	}
	for _, held := range []struct {
		read                          speedRequestWork
		customBuffers, genericBuffers float64
	}{
		{readings.prioritiesFull, speedBodyCustomBuffers, speedBodyGenericBuffers},
		{readings.prioritiesLite, speedSummaryCustomBuffers, speedSummaryGenericBuffers},
	} {
		read := held.read
		for _, generic := range []bool{false, true} {
			work, reference := read.total(generic), paged.total(generic)
			ceiling := held.customBuffers
			if generic {
				ceiling = held.genericBuffers
			}
			t.Logf("%s reads %.0f buffer accesses, at most %.0f; that is %.2fx the buffer accesses and %.2fx the rows of %s",
				work.Name, work.Buffers, ceiling, work.Buffers/reference.Buffers, work.Rows/reference.Rows, reference.Name)
			if work.Buffers > ceiling {
				t.Errorf("%s reads %.0f buffer accesses, want at most %.0f", work.Name, work.Buffers, ceiling)
			}
		}
	}
	growth := readings.priorityGrowth
	for _, held := range []struct {
		name    string
		summary bool
		bound   float64
	}{
		{speedPriorityFullName, false, speedBodyAllocsPerRelation},
		{"the priorities summary", true, speedSummaryAllocsPerRelation},
	} {
		fewer, more := growth.allocs(held.summary)
		perRelation := growth.perRelation(held.summary)
		t.Logf("%s allocates %.0f objects in Go over %d relations and %.0f over %d, %.2f for each relation more, at most %.2f",
			held.name, fewer, speedCorpusRelations, more, speedCorpusRelations+speedCorpusMoreRelations, perRelation, held.bound)
		if perRelation > held.bound {
			t.Errorf("%s allocates %.0f objects in Go over %d relations and %.0f over %d, %.2f for each relation more, want at most %.2f",
				held.name, fewer, speedCorpusRelations, more, speedCorpusRelations+speedCorpusMoreRelations, perRelation, held.bound)
		}
	}
}

func measureSpeedCorpus(t *testing.T) speedReadings {
	t.Helper()
	corpus := seedSpeedCorpus(t)
	keys := speedPageKeys(t, corpus)
	assertSpeedPriorities(t, corpus)

	readings := speedReadings{
		advancesRead:   countSpeedPage(t, corpus, "a page's 250 issues with the advances relation read", api.IssueFactsQueryForTest, keys),
		advancesUnread: countSpeedPage(t, corpus, "the same issues with the relation read taken out", factsWithoutAdvances(t), keys),
		scanRead:       speedScanAllocs(t, corpus, keys, true),
		scanUnread:     speedScanAllocs(t, corpus, keys, false),
		pagedIssues:    countSpeedRequest(t, corpus, "the paged listing of every open issue", speedPagedListingTarget, 2),
		prioritiesFull: countSpeedRequest(t, corpus, speedPriorityFullName, "/api/v1/priorities", 1),
		prioritiesLite: countSpeedRequest(t, corpus, "the priorities summary", "/api/v1/priorities?summary=true", 1),
	}
	if read, unread := readings.advancesRead.Answered, readings.advancesUnread.Answered; read != unread+2 {
		t.Fatalf("a run answers %.0f kinds of value with the advances relation read and %.0f without it, want the relation's two more", read, unread)
	}
	readings.priorityGrowth = growSpeedPriorities(t, corpus)
	return readings
}

func speedPriorityAllocs(t *testing.T, corpus speedCorpusShape, summary bool) float64 {
	t.Helper()
	ctx := testserver.AsRequest(corpus.server)
	var failed error
	allocs := testing.AllocsPerRun(speedScanRuns, func() {
		if _, _, err := api.ServerReadPrioritiesForTest(corpus.server, ctx, []string{}, summary); err != nil {
			failed = err
		}
	})
	if failed != nil {
		t.Fatalf("read the priorities: %v", failed)
	}
	if allocs < speedCorpusRelations {
		t.Fatalf("reading the priorities over %d relations allocated %.0f objects: fewer than one a relation, so the read was not counted", speedCorpusRelations, allocs)
	}
	return allocs
}

type speedPriorityGrowth struct {
	body, summary [2]float64
}

func (g speedPriorityGrowth) allocs(summary bool) (float64, float64) {
	if summary {
		return g.summary[0], g.summary[1]
	}
	return g.body[0], g.body[1]
}

func (g speedPriorityGrowth) perRelation(summary bool) float64 {
	fewer, more := g.allocs(summary)
	return (more - fewer) / speedCorpusMoreRelations
}

func growSpeedPriorities(t *testing.T, corpus speedCorpusShape) speedPriorityGrowth {
	t.Helper()
	ctx := testserver.AsRequest(corpus.server)
	faults := func() string {
		body, _, err := api.ServerReadPrioritiesForTest(corpus.server, ctx, []string{}, false)
		if err != nil {
			t.Fatalf("read the priorities: %v", err)
		}
		parts := []string{fmt.Sprintf("%d priorities, %d unplaced, %d parked:", len(body.Priorities),
			body.WorkUnderNoPriority.Count, body.PriorityWorkParked.Count)}
		for _, issue := range body.WorkUnderNoPriority.Issues {
			parts = append(parts, issue.Key)
		}
		for _, issue := range body.PriorityWorkParked.Issues {
			parts = append(parts, fmt.Sprintf("%s(%d)", issue.Key, len(issue.Advances)))
		}
		return strings.Join(parts, " ")
	}
	growth := speedPriorityGrowth{}
	before := faults()
	growth.body[0], growth.summary[0] = speedPriorityAllocs(t, corpus, false), speedPriorityAllocs(t, corpus, true)

	apitest.CopySeededRows(t, corpus.database, "priority_tuples", apitest.SeededTupleColumns, corpus.moreRelations)
	keys, _ := priorityCorpusSeed(t, corpus.database, corpus.priorities)
	if len(keys) != speedCorpusRelations+speedCorpusMoreRelations {
		t.Fatalf("the store answers %d advances relations once %d more are written, want %d",
			len(keys), speedCorpusMoreRelations, speedCorpusRelations+speedCorpusMoreRelations)
	}
	if after := faults(); after != before {
		t.Fatalf("the faults differ once %d relations more are written, so the readings are not of the relations alone:\nbefore %s\nafter  %s",
			speedCorpusMoreRelations, before, after)
	}
	growth.body[1], growth.summary[1] = speedPriorityAllocs(t, corpus, false), speedPriorityAllocs(t, corpus, true)
	return growth
}

var speedPagedListingTarget = fmt.Sprintf("/api/v1/issues?open=true&limit=%d", speedCorpusPage)

func speedPageKeys(t *testing.T, corpus speedCorpusShape) []string {
	t.Helper()
	filters := []any{
		"", []string{}, "", (*time.Time)(nil), []string{}, true, []int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, false, false, "", "",
	}
	issues, total, err := api.ServerReadIssuePageForTest(corpus.server, testserver.AsRequest(corpus.server), (*api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))), filters, api.NewIssuePageForTest(api.IssuePageFieldsForTest{Limit: speedCorpusPage}), false)
	if err != nil {
		t.Fatalf("read a page of the listing: %v", err)
	}
	if len(issues) != speedCorpusPage || total != speedCorpusIssues {
		t.Fatalf("the page holds %d issues of %d, want %d of %d", len(issues), total, speedCorpusPage, speedCorpusIssues)
	}
	return summaryKeys(issues)
}

func beginCounting(t *testing.T, served *api.ServerForTest, name string) pgx.Tx {
	t.Helper()
	tx, err := beginAsRequest(served)
	if err != nil {
		t.Fatalf("take a request's connection to count %s: %v", name, err)
	}
	if _, err := tx.Exec(context.Background(), "set local stats_fetch_consistency = none"); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("read each count of %s's tables afresh: %v", name, err)
	}
	return tx
}

func factsWithoutAdvances(t *testing.T) string {
	t.Helper()
	const between = "\n\tunion all"
	facts := strings.Split(api.IssueFactsQueryForTest, between)
	if len(facts) != int(api.IssueFactCountForTest) || api.IssueFactAdvanceRevisionForTest != api.IssueFactAdvanceForTest+1 {
		t.Fatalf("a run's statement holds %d reads, want one for each of its %d kinds of value, the two of the relation beside each other", len(facts), api.IssueFactCountForTest)
	}
	return strings.Join(slices.Delete(facts, int(api.IssueFactAdvanceForTest), int(api.IssueFactAdvanceRevisionForTest)+1), between)
}

func countSpeedPage(t *testing.T, corpus speedCorpusShape, name, factsQuery string, keys []string) apitest.SpeedWork {
	t.Helper()
	request := beginCounting(t, corpus.server, name)
	defer func() { _ = request.Rollback(context.Background()) }()
	facts := countSpeedStatement(t, store.ConnForTest(request), name, factsQuery, []any{keys}, false)
	rows := countSpeedStatement(t, store.ConnForTest(request), name, api.IssueRowsQueryForTest, []any{keys, false}, false)
	if rows.Answered != float64(len(keys)) {
		t.Fatalf("%s answered %.0f rows over %d plan nodes, want the page's %d rows answered: the plan was not read, so nothing was measured",
			name, rows.Answered, rows.Nodes, len(keys))
	}
	return apitest.SpeedWork{Name: name, Nodes: facts.Nodes + rows.Nodes, Answered: facts.Answered, Rows: facts.Rows + rows.Rows, Buffers: facts.Buffers + rows.Buffers}
}

func countSpeedStatement(t *testing.T, connection *pgx.Conn, name, query string, arguments []any, generic bool) apitest.SpeedWork {
	t.Helper()
	ctx := context.Background()
	const analyze = "explain (analyze, buffers, timing off, format json) "
	statement, bound := analyze+query, arguments
	if generic {
		for _, setup := range []string{"set plan_cache_mode = force_generic_plan", "prepare speed_statement as " + query} {
			if _, err := connection.Exec(ctx, setup); err != nil {
				t.Fatalf("prepare %s: %v", name, err)
			}
		}
		defer func() {
			for _, teardown := range []string{"deallocate speed_statement", "reset plan_cache_mode"} {
				if _, err := connection.Exec(ctx, teardown); err != nil {
					t.Errorf("%s after counting %s: %v", teardown, name, err)
				}
			}
		}()
		statement, bound = analyze+"execute speed_statement"+speedLiterals(t, arguments), nil
	}
	stateBefore := speedCorpusState(t, connection)
	var plansRead []apitest.AnalyzedNode
	explain := func() apitest.SpeedWork {
		var raw []byte
		if err := connection.QueryRow(ctx, statement, bound...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", name, err)
		}
		var plans []struct {
			Plan apitest.AnalyzedNode `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("read the plan of %s: %d plans, %v", name, len(plans), err)
		}
		top := plans[0].Plan
		plansRead = append(plansRead, top)
		work := apitest.SpeedWork{Name: name, Answered: top.Rows}
		work.Buffers, _ = scanBuffers(top)
		for _, node := range top.EveryNode() {
			if node.RelationName != "" && !slices.Contains(apitest.SpeedCountedTables, node.RelationName) {
				t.Fatalf("%s reads %s, which is not among the tables a settle holds still (speedCountedTables), so a count of it can move with what autovacuum does to that table",
					name, node.RelationName)
			}
			work.Nodes++
			if node.NodeType == "Recursive Union" {
				work.Walks++
			}
			work.Rows += node.Loops * (node.Rows + node.RemovedByFilter + node.RemovedByJoin + node.RemovedByRecheck)
		}
		return work
	}
	explain()
	first, second := explain(), explain()
	if stateAfter := speedCorpusState(t, connection); stateAfter != stateBefore {
		t.Fatalf("the counted tables changed while %s was counted: %s before and %s after", name, stateBefore, stateAfter)
	}
	if second.Rows != first.Rows || second.Answered != first.Answered || second.Nodes != first.Nodes || second.Walks != first.Walks {
		t.Fatalf("two counts of %s answer different work, %.0f rows answering %.0f over %d nodes and %d walks and then %.0f rows answering %.0f over %d nodes and %d walks: one is a count of a different plan",
			name, first.Rows, first.Answered, first.Nodes, first.Walks, second.Rows, second.Answered, second.Nodes, second.Walks)
	}
	if second.Buffers != first.Buffers {
		_, firstOther := scanBuffers(plansRead[1])
		_, secondOther := scanBuffers(plansRead[2])
		t.Fatalf("two counts of %s differ: %.0f buffer accesses of its scans and then %.0f (and %.0f and then %.0f of its other nodes); each node's own accesses, warm-up, first and second: %s",
			name, first.Buffers, second.Buffers, firstOther, secondOther, nodeBuffers(plansRead))
	}
	if first.Rows == 0 || first.Buffers == 0 {
		t.Fatalf("%s counted %.0f rows and %.0f buffer accesses of its scans over %d plan nodes: the plan was not read, so nothing was measured",
			name, first.Rows, first.Buffers, first.Nodes)
	}
	return first
}

func scanBuffers(plan apitest.AnalyzedNode) (scans, other float64) {
	for _, node := range plan.EveryNode() {
		own := ownBuffers(node)
		if strings.HasSuffix(node.NodeType, "Scan") && (node.RelationName != "" || node.IndexName != "") {
			scans += own
		} else {
			other += own
		}
	}
	return scans, other
}

func ownBuffers(node apitest.AnalyzedNode) float64 {
	own := node.SharedHitBlocks + node.SharedReadBlocks
	for _, child := range node.Plans {
		own -= child.SharedHitBlocks + child.SharedReadBlocks
	}
	return own
}

func nodeBuffers(reads []apitest.AnalyzedNode) string {
	nodes := make([][]apitest.AnalyzedNode, len(reads))
	for i, read := range reads {
		nodes[i] = read.EveryNode()
	}
	var out []string
	for i, node := range nodes[0] {
		counts := make([]string, len(reads))
		for r := range reads {
			if i < len(nodes[r]) {
				counts[r] = fmt.Sprintf("%.0f", ownBuffers(nodes[r][i]))
			}
		}
		out = append(out, fmt.Sprintf("%d %s=%s", i, node.Name(), strings.Join(counts, "/")))
	}
	return strings.Join(out, "; ")
}

func speedCorpusState(t *testing.T, connection *pgx.Conn) string {
	t.Helper()
	var state string
	if err := connection.QueryRow(context.Background(), speedCorpusStateQuery, apitest.SpeedCountedTables).Scan(&state); err != nil {
		t.Fatalf("read the counted tables' rows and counters: %v", err)
	}
	return state
}

var speedCorpusStateQuery = func() string {
	branches := make([]string, len(apitest.SpeedCountedTables))
	for at, table := range apitest.SpeedCountedTables {
		branches[at] = fmt.Sprintf(`select %d as at, format('%%s rows=%%s newest_xmin=%%s', '%s', count(*), coalesce(max(xmin::text::bigint), 0)) as line from public.%s`,
			at, table, pgx.Identifier{table}.Sanitize())
	}
	return `
		select (select string_agg(line, '; ' order by at) from (` + strings.Join(branches, " union all ") + `) as counted) || '; ' || (
			select coalesce(string_agg(format('%s vac=%s avac=%s an=%s aan=%s allvisible=%s',
				s.relname, s.vacuum_count, s.autovacuum_count, s.analyze_count, s.autoanalyze_count,
				c.relallvisible), '; ' order by s.relname), '')
			from pg_stat_all_tables s join pg_class c on c.oid = s.relid
			where s.schemaname = 'public' and s.relname = any($1))`
}()

type speedRequestWork struct {
	name       string
	sent       []string
	roundTrips int
	custom     []apitest.SpeedWork
	generic    []apitest.SpeedWork
	resolve    [2]apitest.SpeedWork
}

func (w speedRequestWork) String() string {
	custom, generic := w.total(false), w.total(true)
	return fmt.Sprintf("%s: %d statements of its own and the sight gate's resolve in %d round trips, %.0f rows and %.0f buffer accesses under the plans made for their arguments, %.0f rows and %.0f buffer accesses under the generic plans",
		w.name, len(w.custom), w.roundTrips, custom.Rows, custom.Buffers, generic.Rows, generic.Buffers)
}

func (w speedRequestWork) gate() string {
	return fmt.Sprintf("the sight gate's resolve of what the caller sees (access.Resolve) beside %s: %s; %s",
		w.name, w.resolve[0], w.resolve[1])
}

func (w speedRequestWork) total(generic bool) apitest.SpeedWork {
	works, plans := w.custom, "the plans made for their arguments"
	if generic {
		works, plans = w.generic, "the generic plans"
	}
	total := apitest.SpeedWork{Name: w.name + " under " + plans}
	for _, work := range works {
		total.Nodes += work.Nodes
		total.Walks += work.Walks
		total.Answered += work.Answered
		total.Rows += work.Rows
		total.Buffers += work.Buffers
	}
	return total
}

func countSpeedRequest(t *testing.T, corpus speedCorpusShape, name, target string, resolves int) speedRequestWork {
	t.Helper()
	ctx := context.Background()
	corpus.trace.Take()
	speedRequest(t, context.WithValue(ctx, apitest.CountedRead{}, true), corpus, target)
	sent, roundTrips := corpus.trace.Take()
	if len(sent) == 0 {
		t.Fatalf("%s sent no statement the trace saw, so nothing was counted", name)
	}
	texts := make([]storetest.SentStatement, len(sent))
	for index, statement := range sent {
		texts[index].SQL = statement.Sql
	}
	apitest.WithoutViewerResolves(t, texts, resolves)
	system, err := corpus.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a system connection to count %s: %v", name, err)
	}
	defer system.Release()
	request := beginCounting(t, corpus.server, name)
	defer func() { _ = request.Rollback(ctx) }()
	work := speedRequestWork{name: name, roundTrips: roundTrips}
	for index, statement := range sent {
		described := fmt.Sprintf("statement %d of %s (%.60s…)", index+1, name, strings.Join(strings.Fields(statement.Sql), " "))
		connection, resolve := store.ConnForTest(request), apitest.IsViewerResolve(statement.Sql)
		if resolve {
			connection = system.Conn()
			described += ", the sight gate's resolve of what the caller sees (access.Resolve)"
		}
		work.sent = append(work.sent, described)
		custom := countSpeedStatement(t, connection,
			described+" under the plan made for its arguments", statement.Sql, statement.Arguments, false)
		generic := countSpeedStatement(t, connection,
			described+" under the generic plan", statement.Sql, statement.Arguments, true)
		if resolve {
			work.resolve = [2]apitest.SpeedWork{custom, generic}
			continue
		}
		work.custom = append(work.custom, custom)
		work.generic = append(work.generic, generic)
	}
	return work
}

type speedScan struct {
	allocs float64
	ids    int
}

func speedScanAllocs(t *testing.T, corpus speedCorpusShape, keys []string, readsRelation bool) speedScan {
	t.Helper()
	ctx := testserver.AsRequest(corpus.server)
	tx, err := corpus.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reads of a page's issues: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !readsRelation {
		for _, table := range []string{"priority_members", "priority_tuples"} {
			if _, err := tx.Exec(ctx, "create temp table "+table+" (like public."+table+") on commit drop"); err != nil {
				t.Fatalf("put an empty table before %s: %v", table, err)
			}
		}
	}
	issues, err := readIssuesByKey(ctx, tx, keys, false)
	if err != nil {
		t.Fatalf("read a page's issues: %v", err)
	}
	assertSpeedPage(t, corpus, issues, readsRelation)
	scan := speedScan{}
	for _, issue := range issues {
		scan.ids += len(issue.Advances)
	}
	var failed error
	scan.allocs = testing.AllocsPerRun(speedScanRuns, func() {
		if _, err := readIssuesByKey(ctx, tx, keys, false); err != nil {
			failed = err
		}
	})
	if failed != nil {
		t.Fatalf("read a page's issues: %v", failed)
	}
	if scan.allocs < speedCorpusPage {
		t.Fatalf("reading a page of %d issues allocated %.0f objects: fewer than one a row, so the scan was not counted", speedCorpusPage, scan.allocs)
	}
	return scan
}

func speedLiterals(t *testing.T, arguments []any) string {
	t.Helper()
	if len(arguments) == 0 {
		return ""
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	literals := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		if raw, ok := argument.(json.RawMessage); ok {
			argument = []byte(raw)
		}
		switch value := argument.(type) {
		case string:
			literals = append(literals, quote(value))
		case bool:
			literals = append(literals, strconv.FormatBool(value))
		case int:
			literals = append(literals, strconv.Itoa(value))
		case []string:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			if len(value) == 0 {
				literals = append(literals, "'{}'")
				continue
			}
			elements := make([]string, 0, len(value))
			for _, element := range value {
				elements = append(elements, quote(element))
			}
			literals = append(literals, "array["+strings.Join(elements, ", ")+"]")
		case []int16:
			elements := make([]string, 0, len(value))
			for _, element := range value {
				elements = append(elements, strconv.Itoa(int(element)))
			}
			literals = append(literals, "'{"+strings.Join(elements, ",")+"}'")
		case *string:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			literals = append(literals, quote(*value))
		case []byte:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			if !json.Valid(value) {
				t.Fatalf("write %q as a literal: only a JSON document is written", value)
			}
			literals = append(literals, quote(string(value)))
		case *time.Time:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			literals = append(literals, quote(value.Format(time.RFC3339Nano)))
		case time.Time:
			literals = append(literals, quote(value.Format(time.RFC3339Nano)))
		default:
			t.Fatalf("write a %T as a literal: no literal is written for it", argument)
		}
	}
	return "(" + strings.Join(literals, ", ") + ")"
}

func assertSpeedPage(t *testing.T, corpus speedCorpusShape, issues []displaymodel.IssueSummary, readsRelation bool) {
	t.Helper()
	rows := make(map[string]displaymodel.IssueSummary, len(issues))
	for _, issue := range issues {
		rows[issue.Key] = issue
	}
	heaviest, drawn := rows[corpus.heaviest]
	if !drawn {
		t.Fatalf("the page does not hold %s, the issue the measurement is of", corpus.heaviest)
	}
	deepest, drawn := rows[corpus.chain[len(corpus.chain)-1]]
	if !drawn {
		t.Fatalf("the page does not hold %s, the deepest issue of the chain", corpus.chain[len(corpus.chain)-1])
	}
	want := 0
	if readsRelation {
		want = contracts.MaxIssueAdvances
	}
	if len(heaviest.Advances) != want {
		t.Fatalf("%s advances %d priorities on this page, want %d",
			corpus.heaviest, len(heaviest.Advances), want)
	}
	if len(deepest.Advances) != want {
		t.Fatalf("%s, %d links below its root, advances %d priorities on this page, want %d",
			deepest.Key, speedCorpusChain-1, len(deepest.Advances), want)
	}
	if readsRelation && !deepest.Advances[0].Inherited {
		t.Fatalf("%s states its relation to %s, want it inherited from the chain's root",
			deepest.Key, deepest.Advances[0].ID)
	}
}

func assertSpeedPriorities(t *testing.T, corpus speedCorpusShape) {
	t.Helper()
	ctx := context.Background()
	page := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, speedRequest(t, ctx, corpus, speedPagedListingTarget))
	if len(page.Issues) != speedCorpusPage || page.Total != speedCorpusIssues {
		t.Fatalf("the paged listing holds %d issues of %d, want %d of %d",
			len(page.Issues), page.Total, speedCorpusPage, speedCorpusIssues)
	}
	body := apitest.DecodeBody[displaymodel.Priorities](t, speedRequest(t, ctx, corpus, "/api/v1/priorities"))
	if len(body.Priorities) != speedCorpusPriorities {
		t.Fatalf("the priorities body draws %d priorities, want the corpus's %d",
			len(body.Priorities), speedCorpusPriorities)
	}
	advanced := 0
	for _, row := range body.Priorities {
		for _, count := range row.Work.ByStatus {
			advanced += count
		}
	}
	if advanced == 0 {
		t.Fatal("the priorities body counts no work at all; a measurement of it measures an empty read")
	}
	summary := apitest.DecodeBody[displaymodel.Priorities](t, speedRequest(t, ctx, corpus, "/api/v1/priorities?summary=true"))
	if len(summary.Priorities) != 0 || summary.WorkUnderNoPriority.Count != body.WorkUnderNoPriority.Count {
		t.Fatalf("the summary draws %d priorities and counts %d work under none, want none and the body's %d",
			len(summary.Priorities), summary.WorkUnderNoPriority.Count, body.WorkUnderNoPriority.Count)
	}
}

func speedRequest(t *testing.T, ctx context.Context, corpus speedCorpusShape, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, bytes.NewReader(nil))
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	corpus.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response
}
