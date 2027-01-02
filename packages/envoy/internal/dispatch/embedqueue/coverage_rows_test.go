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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func seedRowsCorpus(t *testing.T, database *store.Store, project string, from, to int) {
	t.Helper()
	q := database.Pool
	vector := embed.Literal(oneVector())
	if from == 1 {
		seedComponentsArchitecture(t, q, project, 900)
		mustExec(t, q, `insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
			values ($1, 'rows-md', 'rows.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/rows-md')`, project)
	}
	mustExec(t, q, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || g, $1, g, 'An issue of the rows corpus ' || g, '{"kind":"user","id":"alice"}', 'A'
		from generate_series($2::int, $3::int) g`, project, from, to)
	corpusIssue := ` from generate_series($2::int, $3::int) g join issues i on i.key = $1 || '-' || g
		cross join lateral (select ` + issueText + ` as text) t where g % 4 `
	mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, project_key, embedding, model, embedded_at)
		select 'issue', i.key, t.text, `+contentHash("t.text")+`, `+contentHash("t.text")+`, $1, $4::vector,
			case g % 4 when 1 then $5 else $6 end, now()`+corpusIssue+`in (1, 2)`, project, from, to, vector, configuredIdentity, foreignIdentity)
	mustExec(t, q, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, dead, confirmed_failures, dead_model)
		select 'issue', i.key, t.text, `+contentHash("t.text")+`, $1, g % 4 = 3, case g % 4 when 3 then 10 else 0 end,
			case g % 4 when 3 then $4 end`+corpusIssue+`in (0, 3)`, project, from, to, configuredIdentity)
	for _, kind := range windowCoverageKinds {
		owner := project + "/" + kind
		mustExec(t, q, `select embedding_windows_enqueue($1, $2, jsonb_agg(jsonb_build_object('suffix', g::text,
				'text', case when g % 5 = 4 then ' ' else 'A window of the rows corpus ' || g end, 'covers', array['b1'])))
			from generate_series($3::int, $4::int) g`, kind, owner, from, to)
		of := map[int][]string{}
		for g := from; g <= to; g++ {
			of[g%5] = append(of[g%5], fmt.Sprintf("%s#%d", owner, g))
		}
		embedWindowsAs(t, q, kind, of[1], configuredIdentity)
		embedWindowsAs(t, q, kind, of[2], foreignIdentity)
		mustExec(t, q, `update embedding_queue set dead = true, confirmed_failures = 10, dead_model = $3
			where kind = $1 and id = any($2)`, kind, of[3], configuredIdentity)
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

type coverageRouteState struct {
	name    string
	marks   int
	answers error
}

var coverageRouteStates = []coverageRouteState{
	{name: "at the mark bound with shadowed foreign windows", marks: waitingMarksBound},
	{name: "above the mark bound", marks: waitingMarksBound + 1, answers: ErrCoverageFoldBehind},
}

func seedRouteState(t *testing.T, state coverageRouteState, size int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedRowsCorpus(t, database, "ROWS", 1, size)
	applyMarks(t, database)
	headWindowVector(t, database.Pool, "rows-foreign#alone", foreignIdentity, "still stored", "2025-01-02")
	mustExec(t, database.Pool, `insert into embeddings
		(kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
		select 'document_block','rows-shadowed#'||g,'old','old','old',$2,$3::vector,'2025-01-01'
		from generate_series(1,$1::int) g`, size, foreignIdentity, embed.Literal(oneVector()))
	mustExec(t, database.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
		select 'document_block','rows-shadowed#'||g,'new','new','2025-01-03'
		from generate_series(1,$1::int) g`, size)
	topUpMarks(t, database, state.marks)
	return database
}

func beginCoverageRead(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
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
	return tx
}

func explainRead(t *testing.T, database *store.Store, statement string, args []any, analyze bool) []byte {
	t.Helper()
	ctx := testwait.Context(t)
	tx := beginCoverageRead(t, ctx, database)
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

func rowsRead(t *testing.T, plan []byte) (read, marks float64, scans []string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "" && node.Index == "" {
			continue
		}
		rows := node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		read += rows
		if node.Relation == "search_upkeep_marks" {
			marks += rows
		}
		scans = append(scans, fmt.Sprintf("%s: %v x (%v answered + %v removed by its Filter + %v by its recheck)",
			node, node.Loops, node.Rows, node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck))
	}
	return read, marks, scans
}

func requireAnswers(t *testing.T, database *store.Store, identity string, want error, stage string) {
	t.Helper()
	_, err := Coverage(context.Background(), database, identity)
	if want == nil && err != nil || want != nil && !errors.Is(err, want) {
		t.Errorf("%s: Coverage answers %v, want %v", stage, err, want)
	}
}

func reportArguments(identity string) []any { return []any{identity, upkeep.OwnSources} }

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
					rows, marks, named := rowsRead(t, explainRead(t, database, coverageReadStatement, reportArguments(identity), true))
					if marks > waitingMarksBound+1 || marks != float64(min(state.marks, waitingMarksBound+1)) {
						t.Errorf("%s: the report read %v marks of the %d it holds, want them all and at most %d",
							stage, marks, state.marks, waitingMarksBound+1)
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

var coverageReadUnkeyedTables = []string{"search_upkeep_counts", "route_roster"}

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
				check(explainRead(t, database, coverageReadStatement, reportArguments(identity), false),
					fmt.Sprintf("identity %q, the plan for its values", identity))
			}
			tx := beginCoverageRead(t, ctx, database)
			defer func() { _ = tx.Rollback(ctx) }()
			parameters, literals := benchtime.PreparedArguments(t, "the report's statement", reportArguments(configuredIdentity)...)
			check(explaintest.GenericPlan(t, ctx, tx, "coverage_read", coverageReadStatement,
				parameters, literals), "the generic plan")
		})
	}
}

type sentStatement struct {
	sql  string
	args []any
}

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

func (r *sentRecorder) take() []sentStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func TestTheCoverageRouteReadsTheReportInOneStatementByItsIndexes(t *testing.T) {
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
					case strings.HasPrefix(text, "begin"), strings.HasPrefix(text, "set local"), text == "rollback":
					case strings.Contains(text, "from search_upkeep_state where id"), strings.Contains(text, "from server_processes"):
					case strings.HasPrefix(text, "select"), strings.HasPrefix(text, "with"):
						reads++
						plan := explainRead(t, database, sent.sql, sent.args, false)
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

func TestCoverageReadsAtMostTheDeltaBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	applyMarks(t, database)
	seedIssue(t, database, "MRKS", "MRKS-1", "One marked issue")
	mustExec(t, database.Pool, `insert into search_upkeep_marks (source)
		select 'keyword' from generate_series(1,$1::int)`, waitingMarksBound+1)
	topUpMarks(t, database, waitingMarksBound)
	requireHeadAnswer(t, database, "100,000 marks unapplied")
	for _, identity := range []string{configuredIdentity, "", foreignIdentity} {
		requireAnswers(t, database, identity, nil, fmt.Sprintf("100,000 marks unapplied, identity %q", identity))
	}

	topUpMarks(t, database, waitingMarksBound+1)
	requireAnswers(t, database, configuredIdentity, ErrCoverageFoldBehind, "100,001 marks unapplied")
	_, n, scans := rowsRead(t, explainRead(t, database, coverageReadStatement, reportArguments(configuredIdentity), true))
	if n != waitingMarksBound+1 {
		t.Errorf("read %v marks, want the bound plus one: %v", n, scans)
	}
	if waitingMarksBound != 100000 {
		t.Errorf("the bound the route names is %d, want 100,000", waitingMarksBound)
	}
}

func TestOneAppendReadsOneMarkWhateverItsOwnersSize(t *testing.T) {
	t.Parallel()
	var previous float64
	for _, n := range []int{10, 100001} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			db := storetest.Open(t)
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
			recountCoverage(t, db)
			applyMarks(t, db)
			addVersion(t, db.Pool, id, n+1, "One appended version")
			requireHeadAnswer(t, db, "after one append")
			read, marks, scans := rowsRead(t, explainRead(t, db, coverageReadStatement, reportArguments(""), true))
			if marks != 1 || previous != 0 && read != previous {
				t.Errorf("%d versions: read %v marks and %v rows, want one and %v rows: %v", n, marks, read, previous, scans)
			}
			previous = read
		})
	}
}
