package main

import (
	"go/ast"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	apiPackageDir   = "../internal/dispatch/api/search/searchkit"
	graphPackageDir = "../internal/dispatch/api/graph/graphkit"
)

func TestEachSearchStatementOfTheServerHasItsKind(t *testing.T) {
	t.Parallel()
	pkg := readGoPackage(t, apiPackageDir)
	literals := map[string][]string{}
	collect := func(name string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				literals[name] = append(literals[name], strings.Join(strings.Fields(text), " "))
			}
			return true
		})
	}
	for _, file := range slices.Concat(pkg.files, readGoPackage(t, graphPackageDir).files) {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				collect(d.Name.Name, d)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range vs.Names {
							collect(name.Name, vs)
						}
					}
				}
			}
		}
	}
	inSource := map[string]bool{}
	for _, s := range []struct{ builder, literal, marker string }{
		{"searchAsOfVersions", "text_matched as materialized (", "text_matched as materialized ("},
		{"duplicateScoreQuery", "quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf", "quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf"},
		{"relatedTermWeights", "term_weights as materialized (", "term_weights as materialized ("},
		{"relatedTermsSQL", "text_lexemes as (", "text_lexemes as ("},
		{"relatedTermCountsSQL", "s.search @@ quote_literal(l.lexeme)::tsquery", "s.search @@ quote_literal(l.lexeme)::tsquery"},
		{"relatedOtherProjectsProjection", "from other_project_candidates", "from other_project_candidates"},
		{"statement", "/* meaning", "/* meaning "},
		{"codeStatement", "/* meaning", "/* meaning "},
		{"passStatement", "/* meaning", "/* meaning "},
		{"searchMeaningIssueArm", "<=> $9::vector", "<=> $9::vector"},
		{"candidateProject", "and e.project_key = $2", "and e.project_key = $2"},
		{"of", "= any($2::text[])", "e.project_key = any($2::text[])"},
		{"searchMeaningIssueArm", "meaning_issue_unlabelled as materialized (", "meaning_issue_unlabelled as materialized ("},
		{"searchMeaningCommentArm", "meaning_comment_candidates as ( select e.id as window_id", "meaning_comment_candidates as ( select e.id as window_id"},
		{"searchMeaningIssueArmJoined", "select i.key as issue_key, i.key as id, i.title as issue_title", "select i.key as issue_key, i.key as id, i.title as issue_title"},
		{"searchMeaningCommentArmJoined", "meaning_comment_candidates as ( select c.issue_key, c.artifact_id", "meaning_comment_candidates as ( select c.issue_key, c.artifact_id"},
		{"searchBM25Top", "keyword_top as (", "keyword_top as ("},
		{"searchBM25RescoredScan", "row_number() over (order by b.score, b.written_at desc, b.id)", "row_number() over (order by b.score, b.written_at desc, b.id)"},
		{"searchBM25BodyScan", "<@> to_bm25query(", "<@> to_bm25query("},
		{"searchBuiltinWords", "builtin_words as materialized (", "builtin_words as materialized ("},
		{"searchBM25CountSQL", "select count(*) from (", "select count(*) from (select "},
		{"searchBM25CountSQL", "from search_items s where", " from search_items s where "},
		{"searchEngineReadingSQL", "querytree(q.full)", "querytree(q.full)"},
		{"runSearchStages", "select numnode(websearch_to_tsquery(", "select numnode(websearch_to_tsquery("},
		{"searchBM25ProjectShares", "coalesce(sum(m.frequency),", "coalesce(sum(m.frequency), "},
	} {
		inSource[s.marker] = true
		if !slices.ContainsFunc(literals[s.builder], func(text string) bool { return strings.Contains(text, s.literal) }) {
			t.Errorf("the server's %s writes no %q, by which loadgen knows its statement", s.builder, s.literal)
		}
		if !strings.Contains(s.marker, s.literal) {
			t.Errorf("the marker %q holds no %q", s.marker, s.literal)
		}
	}
	shapes := map[string]bool{}
	for name, value := range pkg.consts {
		if strings.HasPrefix(name, "searchShape") && value != "none" {
			shapes[value] = false
		}
	}
	for _, kind := range searchStatementKinds {
		for _, marker := range slices.Concat(kind.Markers...) {
			if !inSource[marker] {
				t.Errorf("%s's marker %q is held to no text of the server's", kind.Name, marker)
			}
		}
		for _, shape := range kind.Shapes {
			if _, served := shapes[shape]; !served {
				t.Errorf("%s names the search shape %q, which the server writes on no line", kind.Name, shape)
			}
			shapes[shape] = true
		}
	}
	for shape, named := range shapes {
		if !named {
			t.Errorf("no kind of search takes its p95 from the server's search shape %q", shape)
		}
	}
}

func TestASearchStatementIsKnownByItsWholeText(t *testing.T) {
	t.Parallel()
	long := "with probe as (select " + strings.Repeat("x, ", pgStatementTextMax) + "1)\n"
	for _, c := range []struct{ query, want string }{
		{long + "select row_number() over (order by b.score,\n   b.written_at desc, b.id) from search_items b order by s.text <@> to_bm25query($1, $2)", "keyword-read"},
		{"with keyword_top as (select 1) select * from ranked where s.search @@ $1::tsquery", "keyword-page"},
		{"with keyword_top as (select 1), meaning_issue_unlabelled as materialized (select e.embedding <=> $9::vector) select 1", "meaning-every"},
		{"with keyword_top as (select 1), a as (select e.embedding <=> $9::vector from embeddings e where e.model = $11 and e.project_key = $2) select 1", "meaning-scoped"},
		{"with keyword_top as (select 1) select e.embedding <=> $9::vector from embeddings e", searchKindUnmapped},
		{"/* meaning walk issue */ with issue_walk as (select 1 from meaning_vectors v order by v.embedding <=> $9::vector::halfvec(1536)) select 1", "meaning-vectors"},
		{"select count(*) from (select $5 from search_items s where s.search @@ $1::tsquery limit $6) matched", "keyword-count"},
		{"select key from issues where search @@ plainto_tsquery($2, $1)", searchKindUnmapped},
		{"select key from issues where project_key = $1", ""},
	} {
		r := pgStatementReading{Query: c.query}.classified()
		if r.SearchKind != c.want || len(r.Query) > pgStatementTextMax {
			t.Errorf("%.60s… of %d characters is kept as %q in %d characters, want %q in at most %d", c.query, len(c.query), r.SearchKind, len(r.Query), c.want, pgStatementTextMax)
		}
	}
}

func searchReadings() (start, end []pgStatementReading, lockMs map[int64]float64) {
	start = []pgStatementReading{{QueryID: 1, Calls: 10, TotalExecTime: 1000, IOTime: 100, SearchKind: "keyword-page"},
		{QueryID: 5, Calls: 7, TotalExecTime: 10, SearchKind: searchKindUnmapped, Query: "select before the window"}}
	end = []pgStatementReading{
		{QueryID: 1, Calls: 110, TotalExecTime: 2000, IOTime: 300, SearchKind: "keyword-page"},
		{QueryID: 2, Calls: 50, TotalExecTime: 5000, IOTime: 1000, ParallelWorkers: 6, SearchKind: "meaning-every"},
		{QueryID: 3, Calls: 50, TotalExecTime: 1000, SearchKind: "meaning-every"},
		{QueryID: 4, Calls: 900, TotalExecTime: 9000, Query: "select no search"},
		{QueryID: 5, Calls: 7, TotalExecTime: 10, SearchKind: searchKindUnmapped, Query: "select before the window"},
	}
	return start, end, map[int64]float64{1: 50, 4: 1000}
}

func TestTheProcessorTimeOfASearchIsItsExecutionLessIOAndLocks(t *testing.T) {
	t.Parallel()
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	start, end, lockMs := searchReadings()
	for _, c := range []struct {
		name  string
		more  *pgStatementReading
		fault string
	}{
		{"two kinds", nil, ""},
		{"a search of no known kind", &pgStatementReading{QueryID: 9, Calls: 3, TotalExecTime: 400, SearchKind: searchKindUnmapped, Query: "select a new search"}, "select a new search"},
		{"more I/O than execution", &pgStatementReading{QueryID: 9, Calls: 3, TotalExecTime: 100, IOTime: 150, SearchKind: "keyword-count"}, "keyword-count"},
	} {
		after := end
		if c.more != nil {
			after = append(slices.Clone(end), *c.more)
		}
		costs, err := searchCosts(start, after, lockMs, 100*time.Second)
		if (err == nil) != (c.fault == "") || err != nil && !strings.Contains(err.Error(), c.fault) {
			t.Errorf("%s: the error is %v, want one naming %q", c.name, err, c.fault)
		}
		if len(costs) != 2 {
			t.Fatalf("%s: the costs are %+v, want the two kinds that can be told", c.name, costs)
		}
		every, page := costs[0], costs[1]
		if page.Kind != "keyword-page" || page.Calls != 100 || !near(page.ProcessorMs, 7.5) || !near(page.PerSecond, 1) || !near(page.Cores, 0.0075) {
			t.Errorf("%s: the keyword page costs %+v, want (1000 - 200 - 50) / 100 = 7.5 ms, once a second", c.name, page)
		}
		if every.Kind != "meaning-every" || every.Calls != 100 || every.ParallelWorkers != 6 || !near(every.ProcessorMs, 50) || !near(every.Cores, 0.05) {
			t.Errorf("%s: the meaning search costs %+v, want (6000 - 1000) / 100 = 50 ms over its two statements", c.name, every)
		}
	}
	locked := map[int64]float64{1: 900}
	if costs, err := searchCosts(start, end, locked, 100*time.Second); err == nil || slices.ContainsFunc(costs, func(c searchCost) bool { return c.Kind == "keyword-page" }) {
		t.Errorf("with 900 ms of locks and 200 ms of I/O in 1000 ms of execution the costs are %+v (%v), want the keyword page refused", costs, err)
	}
	reset := []pgStatementReading{{QueryID: 1, Calls: 4, TotalExecTime: 10, SearchKind: "keyword-page"}}
	if costs, err := searchCosts(start, reset, nil, 100*time.Second); err == nil || len(costs) != 0 {
		t.Errorf("after a reset of the statistics the costs are %+v (%v), want none and an error", costs, err)
	}
}

func TestTheReportGivesTheCostOfEachKindOfSearch(t *testing.T) {
	t.Parallel()
	start, end, lockMs := searchReadings()
	judged := func(t *testing.T, change func(*pgStatementsOut)) ([]measure, int) {
		t.Helper()
		dir := judgeInputFixture(t)
		f := pgStatementsOut{Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{}, StatementsStart: start, StatementsEnd: end,
			WindowS: 100, IOTimed: true, ParallelWorkersCounted: true, LockMsByQueryID: lockMs, LockIntervalS: 2}
		change(&f)
		writeJudgeStepJSON(t, dir, pgStatementsFileName, f)
		log, err := os.OpenFile(filepath.Join(dir, "final-metrics-pod.log"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []struct{ shape, ms string }{{"keyword", "400"}, {"keyword", "900"}, {"meaning-scoped", "5000"},
			{"meaning-every", "1000"}, {"meaning-every", "2000"}, {"meaning-every+vectors", "7000"}} {
			if _, err := log.WriteString(`time=2026-12-01T12:00:05Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search caller_kind=shared-token caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=` +
				line.ms + ` bytes=10 db_ms=21 db_calls=13 db_wait_ms=0 roster_wait_ms=0 search_shape=` + line.shape + "\n"); err != nil {
				t.Fatal(err)
			}
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		readAssembledInput(t, dir)
		rep, _, code := judgeStep(t, dir)
		return rep.Measures, code
	}
	ms, code := judged(t, func(*pgStatementsOut) {})
	page := measureByID(t, ms, "search.keyword-page.cores")
	if page.Gated || page.Value == nil || math.Abs(*page.Value-0.0075) > 1e-9 {
		t.Errorf("the keyword page's line is %+v, want 0.0075 cores, reported", page)
	}
	for _, want := range []string{"7.500 ms", "1 a second", "p95 0.900 s", "no parallel worker"} {
		if !strings.Contains(page.Reason, want) {
			t.Errorf("the keyword page's line says %q, want %q", page.Reason, want)
		}
	}
	if m := measureByID(t, ms, "search.meaning-every.cores"); !strings.Contains(m.Reason, "6 parallel workers") || !strings.Contains(m.Reason, "p95 7.000 s") {
		t.Errorf("the meaning search's line says %q, want its 6 parallel workers and the p95 over its three requests, of which the slowest also read meaning_vectors", m.Reason)
	}
	if m := measureByID(t, ms, measureSearchCosts); m.Gated || m.State != measurePass {
		t.Errorf("the line of the method is %+v, want a pass that gates nothing", m)
	}
	vectors, _ := judged(t, func(f *pgStatementsOut) {
		f.StatementsEnd = append(slices.Clone(end), pgStatementReading{QueryID: 11, Calls: 4, TotalExecTime: 100, SearchKind: "meaning-vectors"})
	})
	if m := measureByID(t, vectors, "search.meaning-vectors.cores"); !strings.Contains(m.Reason, "25.000 ms") || !strings.Contains(m.Reason, "p95 7.000 s") {
		t.Errorf("the line of the statements that read meaning_vectors says %q, want 100 / 4 = 25 ms and the p95 of the one request that ran them", m.Reason)
	}
	if m := measureByID(t, vectors, measureSearchCosts); m.State != measurePass {
		t.Errorf("with those statements the line of the method is %+v, want a pass", m)
	}
	unmapped, faultCode := judged(t, func(f *pgStatementsOut) {
		f.StatementsEnd = append(slices.Clone(end), pgStatementReading{QueryID: 9, Calls: 3, TotalExecTime: 400, SearchKind: searchKindUnmapped, Query: "select a new search"})
	})
	if m := measureByID(t, unmapped, measureSearchCosts); m.Gated || m.State != measureFail || !strings.Contains(m.Reason, "select a new search") || faultCode != code {
		t.Errorf("with a search of no known kind the line is %+v and the judge exits %d, want a reported fail naming it and the exit %d as before", m, faultCode, code)
	}
	untimed, _ := judged(t, func(f *pgStatementsOut) { f.IOTimed = false })
	if m := measureByID(t, untimed, measureSearchCosts); m.State != measureFail || hasMeasure(untimed, "search.keyword-page.cores") {
		t.Errorf("with track_io_timing off the line is %+v, want a fail and no kind's cost", m)
	}
}

//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsCountsEachSampleOfALockWaitByItsStatement(t *testing.T) {
	db := newFakePGStats()
	db.lockSamples = [][]pgLockObservation{{{LockType: "tuple", QueryID: 2}, {LockType: "tuple"}}}
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int64]float64{2: 20 * float64(f.LockSamples)}; f.LockSamples == 0 || len(f.LockMsByQueryID) != 1 || f.LockMsByQueryID[2] != want[2] || !f.IOTimed {
		t.Errorf("over %d samples 20 ms apart the file holds %v (I/O timed %t), want %v", f.LockSamples, f.LockMsByQueryID, f.IOTimed, want)
	}
}

func TestTheStatementsQueryReadsTheIOTimeOfItsServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		columns []string
		want    []string
	}{
		{"PostgreSQL 16", []string{"calls", "blk_read_time", "blk_write_time", "temp_blk_read_time"}, []string{"sum(blk_read_time + blk_write_time + temp_blk_read_time) as io_time", "0::bigint as parallel_workers"}},
		{"PostgreSQL 18", []string{"shared_blk_read_time", "local_blk_write_time", "parallel_workers_launched"}, []string{"sum(shared_blk_read_time + local_blk_write_time) as io_time", "sum(parallel_workers_launched) as parallel_workers"}},
	} {
		query := pgStatementsWindowQuery(c.columns)
		for _, want := range c.want {
			if !strings.Contains(query, want) {
				t.Errorf("%s: the statements' query holds no %q:\n%s", c.name, want, query)
			}
		}
	}
}
