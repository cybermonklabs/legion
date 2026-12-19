package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fillCounts fills the coverage counts as the counts loop's first run does (FillCoverage),
// failing the test on an error.
func fillCounts(t *testing.T, database *store.Store) {
	t.Helper()
	if err := FillCoverage(context.Background(), database); err != nil {
		t.Fatalf("fill the coverage counts: %v", err)
	}
}

// foldCounts runs one fold (CountsDeps.fold) on the real clock, failing the test on an error.
func foldCounts(t *testing.T, database *store.Store) {
	t.Helper()
	if err := (CountsDeps{Store: database}).fold(context.Background()); err != nil {
		t.Fatalf("fold the coverage counts: %v", err)
	}
}

// failFill runs a fill that fails at its last group, after every group before it has written its
// base rows: search_coverage_filled refuses the row the fill records itself with, and takes it
// again once the fill has failed. The counts are then filled in every group but the record that
// says so, the state a fill a stop or a database error cut off at its end leaves.
func failFill(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `alter table search_coverage_filled add constraint fill_refused check (false)`)
	if err := FillCoverage(context.Background(), database); err == nil {
		t.Fatal("a fill whose record of its end is refused succeeded")
	}
	mustExec(t, database.Pool, `alter table search_coverage_filled drop constraint fill_refused`)
}

// topUpDeltas adds delta rows until search_coverage_deltas holds total, each of the component's
// one class and summing to nothing (+1 and -1 in turn, and a 0 last for an odd count), so the
// counts answer what they answered and the report reads exactly total delta rows.
func topUpDeltas(t *testing.T, database *store.Store, total int) {
	t.Helper()
	ctx := context.Background()
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_coverage_deltas`).Scan(&held); err != nil {
		t.Fatalf("count the delta rows: %v", err)
	}
	if held > total {
		t.Fatalf("the database holds %d delta rows already, more than the %d the test reads", held, total)
	}
	mustExec(t, database.Pool, `
		insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'component', '', false, false,
		       case when g = $1 and $1 % 2 = 1 then 0 when g % 2 = 0 then 1 else -1 end
		from generate_series(1, $1) g`, total-held)
}

func topUpMarks(t *testing.T, database *store.Store, total int) {
	t.Helper()
	var held int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_upkeep_marks where source = any($1)`,
		upkeep.OwnSources).Scan(&held); err != nil || held > total {
		t.Fatalf("head has %d marks, want at most %d: %v", held, total, err)
	}
	mustExec(t, database.Pool, `insert into search_upkeep_marks (source,kind,items)
		select 'count','component',0 from generate_series(1,$1::int)`, total-held)
}

// seedRowsCorpus writes items numbered from to to of every kind the report counts under project,
// each kind in every class main's statement tells apart: issues waiting for a vector, current,
// embedded by another identity and dead; windows of each window kind the same, and white space
// alone; components, versions of a project document, results and handoffs. Each kind is written in
// one statement over generate_series, so a corpus of twice the items differs from one of the items
// in its rows alone, and its triggers keep the counts as any write does. The first call (from 1)
// writes what the rest hang from: the project, an architecture source and snapshot
// (seedComponentsArchitecture), and the document.
func seedRowsCorpus(t *testing.T, database *store.Store, project string, from, to int) {
	t.Helper()
	q := database.Pool
	vector, foreign := embed.Literal(oneVector()), foreignIdentity
	if from == 1 {
		seedComponentsArchitecture(t, q, project, 900)
		mustExec(t, q, `insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
			values ($1, 'rows-md', 'rows.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/rows-md')`, project)
	}
	mustExec(t, q, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || g, $1, g, 'An issue of the rows corpus ' || g, '{"kind":"user","id":"alice"}', 'A'
		from generate_series($2::int, $3::int) g`, project, from, to)
	issues := `kind = 'issue' and id in (select $1 || '-' || g from generate_series($2::int, $3::int) g where g % 4 = `
	mustExec(t, q, `update embeddings set embedding = $4::vector, model = $5, embedded_hash = content_hash, embedded_at = now()
		where `+issues+`1)`, project, from, to, vector, configuredIdentity)
	mustExec(t, q, `update embeddings set embedding = $4::vector, model = $5, embedded_hash = content_hash, embedded_at = now()
		where `+issues+`2)`, project, from, to, vector, foreign)
	mustExec(t, q, `update embeddings set dead = true, confirmed_failures = 10, dead_model = $4
		where `+issues+`3)`, project, from, to, configuredIdentity)
	for _, kind := range windowCoverageKinds {
		mustExec(t, q, `
			select embeddings_enqueue_window($1, $2 || '/' || $1 || '#' || g,
			                                 case when g % 5 = 4 then ' ' else 'A window of the rows corpus ' || g end, array['b1'])
			from generate_series($3::int, $4::int) g`, kind, project, from, to)
		windows := `kind = $1 and id in (select $2 || '/' || $1 || '#' || g from generate_series($3::int, $4::int) g where g % 5 = `
		mustExec(t, q, `update embeddings set embedding = $5::vector, model = $6, embedded_hash = content_hash, embedded_at = now()
			where `+windows+`1)`, kind, project, from, to, vector, configuredIdentity)
		mustExec(t, q, `update embeddings set embedding = $5::vector, model = $6, embedded_hash = content_hash, embedded_at = now()
			where `+windows+`2)`, kind, project, from, to, vector, foreign)
		mustExec(t, q, `update embeddings set dead = true, confirmed_failures = 10, dead_model = $5
			where `+windows+`3)`, kind, project, from, to, configuredIdentity)
	}
	mustExec(t, q, `
		insert into components (project_key, id, title, prose, snapshot_id, source_id)
		select $1, 'component-' || g, 'Component ' || g, '', 900, 1 from generate_series($2::int, $3::int) g`, project, from, to)
	mustExec(t, q, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select (select id from artifacts where ref_key = $1 || '/rows-md'), g, '# Version ' || g, '[]'
		from generate_series($2::int, $3::int) g`, project, from, to)
	mustExec(t, q, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		                           check_version, check_sha256, role, commit_sha, verdict, actor)
		select $1 || '-' || g, $1 || '-' || g, (select id from artifacts where ref_key = $1 || '/rows-md'), 'k' || g,
		       1, 'a-check-sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'::jsonb
		from generate_series($2::int, $3::int) g`, project, from, to)
	mustExec(t, q, `
		insert into handoffs (issue_key, phase, version, body, author)
		select $1 || '-' || g, 'implement', 1, '{}', '{"kind":"user","id":"alice"}'::jsonb
		from generate_series($2::int, $3::int) g`, project, from, to)
}

// Each route state specifies its fill and backlog and the resulting route error, if any.
type coverageRouteState struct {
	name    string
	prepare func(t *testing.T, database *store.Store)
	deltas  int
	answers error
	head    bool
}

// Cover the kept fill states and the head's mark bound with a queue of newer window texts.
var coverageRouteStates = []coverageRouteState{
	{"filled", func(t *testing.T, database *store.Store) { fillCounts(t, database); foldCounts(t, database) }, coverageDeltaBound, nil, false},
	{"not filled", func(*testing.T, *store.Store) {}, coverageDeltaBound, ErrCoverageNotFilled, false},
	{"after a failed fill", failFill, coverageDeltaBound, ErrCoverageNotFilled, false},
	{"at the delta bound", fillCounts, coverageDeltaBound, nil, false},
	{"above the delta bound", fillCounts, coverageDeltaBound + 1, ErrCoverageFoldBehind, false},
	{name: "head at the mark bound with shadowed foreign windows", deltas: coverageDeltaBound, head: true},
	{name: "head above the mark bound", deltas: coverageDeltaBound + 1, head: true, answers: ErrCoverageFoldBehind},
}

// seedRouteState writes the rows corpus of size items of every kind to a database of its own,
// brings it to state and tops up the mark or delta backlog.
func seedRouteState(t *testing.T, state coverageRouteState, size int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedRowsCorpus(t, database, "ROWS", 1, size)
	if state.head {
		stop := headCoverageWorker(t, database, nil)()
		waitForHeadCoverage(t, database)
		stop()
		mustExec(t, database.Pool, kepttriggers.DropSQL)
		headWindowVector(t, database.Pool, "rows-foreign#alone", foreignIdentity, "still stored", "2025-01-02")
		// These older stored vectors never enter an age-index probe. Their current texts
		// wait in the queue, ahead of the first stored window with no queued text.
		mustExec(t, database.Pool, `insert into embeddings
			(kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
			select 'document_block','rows-shadowed#'||g,'old','old','old',$2,$3::vector,'2025-01-01'
			from generate_series(1,$1::int) g`, size, foreignIdentity, embed.Literal(oneVector()))
		mustExec(t, database.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
			select 'document_block','rows-shadowed#'||g,'new','new','2025-01-03'
			from generate_series(1,$1::int) g`, size)
		topUpMarks(t, database, state.deltas)
		return database
	}
	state.prepare(t, database)
	topUpDeltas(t, database, state.deltas)
	return database
}

// beginCoverageRead begins a read-only transaction set as Coverage sets its own: under its
// statement_timeout and the settings planCoverage sets, and with useUpkeep those planUpkeepCoverage
// sets for the head's statement. The caller rolls it back; a cleanup rolls it back as well, so a
// failure inside this helper leaves no transaction open.
func beginCoverageRead(t *testing.T, ctx context.Context, database *store.Store, useUpkeep bool) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin a read as Coverage does: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	mustExec(t, tx, store.StatementTimeoutSetting(coverageStatementTimeout))
	if err := planCoverage(ctx, tx); err != nil {
		t.Fatalf("plan the statement as Coverage does: %v", err)
	}
	if useUpkeep {
		if err := planUpkeepCoverage(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	return tx
}

// explainRead explains the report's statement for identity as Coverage runs it
// (beginCoverageRead), with ANALYZE and BUFFERS when analyze, and answers its plan.
func explainRead(t *testing.T, database *store.Store, statement string, args []any, useUpkeep, analyze bool) []byte {
	t.Helper()
	ctx := testwait.Context(t)
	tx := beginCoverageRead(t, ctx, database, useUpkeep)
	defer func() { _ = tx.Rollback(ctx) }()
	options := "format json"
	if analyze {
		options = "analyze, buffers, format json"
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") "+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

// rowsRead is what plan, an analyzed plan, read: the sum over every scan node - every node that
// reads a table or an index - of the rows it read, its actual rows plus the rows its Filter removed
// (RowsRemovedByFilter) and the rows its index recheck removed (RowsRemovedByIndexRecheck), times
// the times it ran; and those of them that read search_coverage_deltas. A probe that walked an
// index's entries and threw them away by a Filter, or a bitmap heap scan whose recheck threw away
// the rows of pages its bitmap held lossily, counts every row it read, not only the rows it
// answered.
func rowsRead(t *testing.T, plan []byte) (read, deltas float64, scans []string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "" && node.Index == "" {
			continue
		}
		rows := node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		read += rows
		if node.Relation == "search_coverage_deltas" || node.Relation == "search_upkeep_marks" {
			deltas += rows
		}
		scans = append(scans, fmt.Sprintf("%s: %v x (%v answered + %v removed by its Filter + %v by its recheck)",
			node, node.Loops, node.Rows, node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck))
	}
	return read, deltas, scans
}

// requireAnswers fails the test unless Coverage answers want for identity: no error when want is
// nil, and otherwise an error that is want.
func requireAnswers(t *testing.T, database *store.Store, identity string, want error, stage string) {
	t.Helper()
	_, err := Coverage(context.Background(), database, identity)
	if want == nil && err != nil || want != nil && !errors.Is(err, want) {
		t.Errorf("%s: Coverage answers %v, want %v", stage, err, want)
	}
}

func (s coverageRouteState) reportStatement(identity string) (string, []any) {
	if s.head {
		return upkeepCoverageReadStatement, []any{identity, upkeep.OwnSources}
	}
	return coverageReadStatement, []any{identity}
}

// TestCoverageReadsTheSameRowsAtTwiceTheCorpus holds R7a: the route reads a number of rows that
// does not grow with the corpus, in every state it reads in (coverageRouteStates). In each, at N
// and at 2N items of every kind (seedRowsCorpus), the report's one statement is explained with
// ANALYZE for the configured identity and for none, and the rows every scan node read - the rows
// it answered, its Filter removed and its index recheck removed, times the times it ran (rowsRead)
// - add up to the same at both sizes; each reads every mark or delta up to the bound plus one.
// Each state runs on databases of its own,
// beside the others.
func TestCoverageReadsTheSameRowsAtTwiceTheCorpus(t *testing.T) {
	t.Parallel()
	const n = 20
	for _, state := range coverageRouteStates {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			read := map[string]float64{}
			scans := map[string][]string{}
			for _, size := range []int{n, 2 * n} {
				database := seedRouteState(t, state, size)
				for _, identity := range []string{configuredIdentity, ""} {
					stage := fmt.Sprintf("%d items of every kind, identity %q", size, identity)
					requireAnswers(t, database, identity, state.answers, stage)
					statement, args := state.reportStatement(identity)
					rows, deltas, named := rowsRead(t, explainRead(t, database, statement, args, state.head, true))
					if deltas > coverageDeltaBound+1 || deltas != float64(min(state.deltas, coverageDeltaBound+1)) {
						t.Errorf("%s: the report read %v delta rows of the %d it holds, want them all and at most %d",
							stage, deltas, state.deltas, coverageDeltaBound+1)
					}
					key := identity + "@" + fmt.Sprint(size)
					read[key], scans[key] = rows, named
				}
			}
			for _, identity := range []string{configuredIdentity, ""} {
				small, large := identity+"@"+fmt.Sprint(n), identity+"@"+fmt.Sprint(2*n)
				if read[small] != read[large] {
					t.Errorf("identity %q: the report read %v rows at %d items of every kind and %v at %d:\n  at %d: %s\n  at %d: %s",
						identity, read[small], n, read[large], 2*n,
						n, strings.Join(scans[small], "; "), 2*n, strings.Join(scans[large], "; "))
				}
			}
		})
	}
}

// coverageReadUnkeyedTables are the tables the report may read with no index condition: the base
// rows and the delta rows, which it reads whole (the delta rows up to coverageDeltaBound + 1), and
// the two tables of one row. Every other table it reads grows with the corpus and is read through
// an index condition.
var coverageReadUnkeyedTables = []string{"search_coverage_counts", "search_coverage_deltas", "search_coverage_filled", "search_upkeep_counts", "route_roster"}

// indexTables is every index of the database's public schema, with the table it is on.
func indexTables(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select indexname, tablename from pg_indexes where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	tables := map[string]string{}
	for rows.Next() {
		var index, table string
		if err := rows.Scan(&index, &table); err != nil {
			t.Fatalf("read an index: %v", err)
		}
		tables[index] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	return tables
}

// unkeyedScansOfGrowingTables is every scan of plan with no index condition
// (explaintest.ScansWithoutIndexCond) of a table other than coverageReadUnkeyedTables; a Bitmap
// Index Scan, which names its index alone, is judged by its index's table.
func unkeyedScansOfGrowingTables(t *testing.T, plan []byte, tables map[string]string) []string {
	t.Helper()
	var growing []string
	for _, scan := range explaintest.ScansWithoutIndexCond(t, plan) {
		table := ""
		if _, on, found := strings.Cut(scan, " on "); found {
			table, _, _ = strings.Cut(on, " ")
		} else if _, index, found := strings.Cut(scan, " using "); found {
			table = tables[index]
		}
		if !slices.Contains(coverageReadUnkeyedTables, table) {
			growing = append(growing, scan)
		}
	}
	return growing
}

// TestTheCoverageReadScansNoTableWithoutAnIndexCondition holds R7b's plan: in every state the
// route reads in, the state's report statement (reportStatement) reads every table but the base
// rows, the delta rows and the two tables of one row through an index condition
// (explaintest.ScansWithoutIndexCond), in both plans Postgres can run it by as Coverage runs it: the
// plan for its values (explainRead), made for the configured identity and for none, and the
// generic plan a prepared statement settles on (explaintest.GenericPlan, with the state's arguments
// for the configured identity written in as literals, benchtime.PreparedArguments), read in a
// transaction set as Coverage's is (beginCoverageRead). The generic plan is made with no value
// bound, so one identity reads it. Each state runs on a database of its own, whose statistics alone
// its plans are made from, beside the others.
func TestTheCoverageReadScansNoTableWithoutAnIndexCondition(t *testing.T) {
	t.Parallel()
	for _, state := range coverageRouteStates {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := seedRouteState(t, state, 10)
			tables := indexTables(t, database)
			check := func(plan []byte, which string) {
				t.Helper()
				if growing := unkeyedScansOfGrowingTables(t, plan, tables); len(growing) > 0 {
					t.Errorf("%s: the report's statement reads a table that grows with the corpus by a scan with no index condition: %s",
						which, strings.Join(growing, "; "))
				}
			}
			for _, identity := range []string{configuredIdentity, ""} {
				statement, args := state.reportStatement(identity)
				check(explainRead(t, database, statement, args, state.head, false),
					fmt.Sprintf("identity %q, the plan for its values", identity))
			}
			tx := beginCoverageRead(t, ctx, database, state.head)
			defer func() { _ = tx.Rollback(ctx) }()
			statement, args := state.reportStatement(configuredIdentity)
			parameters, literals := benchtime.PreparedArguments(t, "the report's statement", args...)
			check(explaintest.GenericPlan(t, ctx, tx, "coverage_read", statement,
				parameters, literals), "the generic plan")
		})
	}
}

// sentStatement is one statement a traced pool sent, with its arguments.
type sentStatement struct {
	sql  string
	args []any
}

// sentRecorder records every statement started on the pool it traces (storetest.Traced), with its
// arguments, so a test can explain each one as it was sent.
type sentRecorder struct {
	mu   sync.Mutex
	sent []sentStatement
}

func (r *sentRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sentStatement{data.SQL, data.Args})
	return ctx
}

func (r *sentRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the statements recorded since the last take, and forgets them.
func (r *sentRecorder) take() []sentStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

// TestTheCoverageRouteSendsNoStatementOfMains holds R7b's statements: a tracer records every
// statement Coverage sends in every state the route reads in, for the configured identity and for
// none. None is main's coverage statement, neither the one main's route ran
// (mainRouteCoverageStatement) nor the one before it (mainCoverageQuery); every statement but the
// transaction's own (its begin, its bound, planCoverage's settings, its rollback) reads, and each
// such read, explained with the arguments it was sent with, reads no table that grows with the
// corpus by a scan with no index condition. Coverage answers each state's answer. Each state runs
// on a database of its own, beside the others.
func TestTheCoverageRouteSendsNoStatementOfMains(t *testing.T) {
	t.Parallel()
	for _, state := range coverageRouteStates {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := seedRouteState(t, state, 10)
			tables := indexTables(t, database)
			recorder := &sentRecorder{}
			traced := &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}
			for _, identity := range []string{configuredIdentity, ""} {
				requireAnswers(t, traced, identity, state.answers, fmt.Sprintf("identity %q", identity))
				reads := 0
				for _, sent := range recorder.take() {
					text := strings.ToLower(strings.TrimSpace(sent.sql))
					switch {
					case sent.sql == mainCoverageQuery || sent.sql == mainRouteCoverageStatement:
						t.Errorf("identity %q: the route sent main's coverage statement", identity)
					case strings.HasPrefix(text, "begin"), strings.HasPrefix(text, "set local"), text == "rollback":
					case strings.Contains(text, "from search_upkeep_state where id"), strings.Contains(text, "from server_processes"):
						// Fleet metadata chooses the statement; it never reads the corpus.
					case strings.HasPrefix(text, "select"), strings.HasPrefix(text, "with"):
						reads++
						plan := explainRead(t, database, sent.sql, sent.args, state.head, false)
						if growing := unkeyedScansOfGrowingTables(t, plan, tables); len(growing) > 0 {
							t.Errorf("identity %q: a statement the route sent reads a table that grows with the corpus by a scan with no index condition: %s\n%s",
								identity, strings.Join(growing, "; "), sent.sql)
						}
					default:
						t.Errorf("identity %q: the route sent a statement that is neither a read nor its transaction's: %s", identity, sent.sql)
					}
				}
				if reads != 1 {
					t.Errorf("identity %q: the route sent %d reads, want its one statement", identity, reads)
				}
			}
		})
	}
}

// At the bound, both the kept and the head's report match their source; with one more row,
// Coverage answers ErrCoverageFoldBehind.
func TestCoverageReadsAtMostTheDeltaBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	fillCounts(t, database)
	topUpDeltas(t, database, coverageDeltaBound)

	requireMainsAnswer(t, database, "100,000 delta rows unfolded")
	for _, identity := range []string{configuredIdentity, "", foreignIdentity} {
		requireAnswers(t, database, identity, nil, fmt.Sprintf("100,000 delta rows unfolded, identity %q", identity))
	}

	topUpDeltas(t, database, coverageDeltaBound+1)
	if _, err := Coverage(context.Background(), database, configuredIdentity); !errors.Is(err, ErrCoverageFoldBehind) {
		t.Fatalf("with 100,001 delta rows unfolded Coverage answers %v, want ErrCoverageFoldBehind", err)
	}
	if coverageDeltaBound != 100000 {
		t.Errorf("the bound the route names is %d, want 100,000", coverageDeltaBound)
	}
	t.Run("after-commit marks", func(t *testing.T) {
		db := openHeadCoverage(t)
		seedIssue(t, db, "MRKS", "MRKS-1", "One marked issue")
		mustExec(t, db.Pool, `insert into search_upkeep_marks (source)
			select 'keyword' from generate_series(1,$1::int)`, coverageDeltaBound+1)
		topUpMarks(t, db, coverageDeltaBound)
		requireHeadAnswer(t, db, "at the mark bound", false)
		topUpMarks(t, db, coverageDeltaBound+1)
		requireAnswers(t, db, configuredIdentity, ErrCoverageFoldBehind, "above the mark bound")
		_, n, scans := rowsRead(t, explainRead(t, db, upkeepCoverageReadStatement, []any{configuredIdentity, upkeep.OwnSources}, true, true))
		if n != coverageDeltaBound+1 {
			t.Errorf("read %v marks, want the bound plus one: %v", n, scans)
		}
	})
}

func TestOneAppendReadsOneMarkWhateverItsOwnersSize(t *testing.T) {
	t.Parallel()
	var previous float64
	for _, n := range []int{10, 100001} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			db := storetest.Open(t)
			mustExec(t, db.Pool, kepttriggers.DropSQL)
			mustExec(t, db.Pool, `insert into projects (key,name,default_assignee) values ('MARK','Marked versions','alice')`)
			var id string
			err := db.Pool.QueryRow(t.Context(), `insert into artifacts
				(project_key,slug,name,kind,created_by) values ('MARK','versions','versions.md','doc','{"kind":"user","id":"alice"}')
				returning id::text`).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			withTableTriggersOff(t, db, "artifact_versions", func(q querier) {
				mustExec(t, q, `insert into artifact_versions (artifact_id,number,markdown,authors)
					select $1, g, 'seed', '[]' from generate_series(1,$2::int) g`, id, n)
			})
			stop := headCoverageWorker(t, db, nil)()
			waitForHeadCoverage(t, db)
			stop()
			addVersion(t, db.Pool, id, n+1, "One appended version")
			requireHeadAnswer(t, db, "after one append", true)
			read, marks, scans := rowsRead(t, explainRead(t, db, upkeepCoverageReadStatement, []any{"", upkeep.OwnSources}, true, true))
			if marks != 1 || previous != 0 && read != previous {
				t.Errorf("%d versions: read %v marks and %v rows, want one and %v rows: %v", n, marks, read, previous, scans)
			}
			previous = read
		})
	}
}
