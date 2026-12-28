//go:build measure && speed && speedhead

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	// speedKeptRun is a run at which a connection can hold a prepared statement's generic plan, which
	// PostgreSQL considers from the sixth run on.
	speedKeptRun = 7
	// speedLongComment is one id for both arms, so that the second arm finds the comment that the
	// first one added.
	speedLongComment = "5eed5000-0000-4000-8000-000000000001"
	speedLongWindows = 5000
	// speedLongRepeats makes the comment score above any comment of the seed's prose: BM25 gives a
	// text more for each repeat of a word, and less for each other word in it.
	speedLongRepeats = 50
	// speedNoBound stands in the control for each bound of the walk that counts windows.
	speedNoBound = "1000000000"
)

// speedPlanSearches is the subjects' searches (subjects.sql) whose plans are read.
var speedPlanSearches = []string{"commonest word", "rare word", "two middling words"}

// speedGrowing is the tables that grow with the data, where a whole read grows with it.
var speedGrowing = []string{
	"search_items", "issues", "comments", "asks", "messages", "artifacts", "artifact_versions", "document_search",
	"embeddings", "meaning_vectors", "meaning_vectors_default", "search_items_queue", "events",
}

func speedGrows(relation string) bool {
	return slices.Contains(speedGrowing, relation) || strings.HasPrefix(relation, "meaning_vectors_p_")
}

// speedPlan is one plan auto_explain reported: the statement as PostgreSQL received it, its time,
// its plan, and the whole report.
type speedPlan struct {
	text string
	ms   float64
	plan json.RawMessage
	full json.RawMessage
}

// speedPlans keeps the plan of each statement that ran on the connections it reports on. A notice
// it cannot read is a fault that take fails the test on, since a notice's handler runs inside pgx's
// read of the connection.
type speedPlans struct {
	mu     sync.Mutex
	plans  []speedPlan
	faults []string
}

// report has each connection that config opens send its plans. The nodes carry no time: reading the
// clock at every node would lengthen the statements' own times.
func (p *speedPlans) report(config *pgxpool.Config) {
	connected, noticed := config.AfterConnect, config.ConnConfig.OnNotice
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if connected != nil {
			if err := connected(ctx, conn); err != nil {
				return err
			}
		}
		for _, statement := range []string{
			"load 'auto_explain'",
			"set auto_explain.log_min_duration = 0",
			"set auto_explain.log_analyze = on",
			"set auto_explain.log_buffers = on",
			"set auto_explain.log_settings = on",
			"set auto_explain.log_timing = off",
			"set auto_explain.log_format = json",
			"set auto_explain.log_level = notice",
			"set auto_explain.log_parameter_max_length = 200",
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}
	config.ConnConfig.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		p.notice(notice.Message)
		if noticed != nil {
			noticed(conn, notice)
		}
	}
}

func (p *speedPlans) notice(message string) {
	report, found := strings.CutPrefix(message, "duration: ")
	if !found {
		return
	}
	took, full, found := strings.Cut(report, " ms  plan:\n")
	if !found {
		return
	}
	var explained struct {
		Text string          `json:"Query Text"`
		Plan json.RawMessage `json:"Plan"`
	}
	ms, err := strconv.ParseFloat(took, 64)
	if err == nil {
		err = json.Unmarshal([]byte(full), &explained)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.faults = append(p.faults, fmt.Sprintf("%v: %.200s", err, message))
		return
	}
	p.plans = append(p.plans, speedPlan{text: explained.Text, ms: ms, plan: explained.Plan, full: json.RawMessage(full)})
}

// take is the plans reported since the last take.
func (p *speedPlans) take(t *testing.T) []speedPlan {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) > 0 {
		t.Fatalf("auto_explain sent plans that could not be read: %q", p.faults)
	}
	plans := p.plans
	p.plans = nil
	return plans
}

// speedRan is the plans of ran whose statement is sql. The candidate read reaches PostgreSQL with
// its values in place of its parameters (pgx's simple protocol), so only the text between the
// parameters is compared.
func speedRan(ran []speedPlan, sql string) []speedPlan {
	between := speedParameter.Split(sql, -1)
	return slices.DeleteFunc(slices.Clone(ran), func(plan speedPlan) bool {
		rest, found := strings.CutPrefix(plan.text, between[0])
		for _, piece := range between[1:] {
			if !found {
				break
			}
			_, rest, found = strings.Cut(rest, piece)
		}
		return !found
	})
}

func speedSearchNamed(t *testing.T, subjects presentIndexSubjects, name string) presentIndexSearch {
	t.Helper()
	at := slices.IndexFunc(subjects.Searches, func(search presentIndexSearch) bool { return search.Name == name })
	if at < 0 {
		t.Fatalf("%s names no search %q", presentIndexSubjectsEnv, name)
	}
	return subjects.Searches[at]
}

// speedReadsEveryProject lists reader on each private project, which the seed's largest project's
// assignee is not on, and holds what he then sees to every project.
func speedReadsEveryProject(t *testing.T, ctx context.Context, database *store.Store, reader string) {
	t.Helper()
	seedExec(t, database, "the reader's access to the private projects", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $1::text, jsonb_build_object('kind', 'user', 'id', $1::text) from projects where visibility = 'private'
		on conflict do nothing`, model.CanonicalLogin(reader))
	viewer, err := access.RecordedViewer(ctx, database.Pool, model.Actor{Kind: "user", ID: reader})
	if err != nil {
		t.Fatalf("read what %s sees: %v", reader, err)
	}
	if projects := speedCount(t, ctx, database, "projects", `select count(*) from projects`); int64(len(viewer.Sees)) != projects {
		t.Fatalf("%s reads %d of the %d projects, not every one", reader, len(viewer.Sees), projects)
	}
	t.Logf("%s, whom this step listed on the private projects, reads every project", reader)
}

// speedKeywordParts is the statements of a search by keywords alone whose plans are read.
var speedKeywordParts = []string{"read", "count", "page"}

// speedKeywordStatement is the text the head sends for one of speedKeywordParts; the candidate read
// has one for each path.
type speedKeywordStatement struct{ part, path, sql string }

func speedKeywordStatements(project string) []speedKeywordStatement {
	parameters := searchParameters{project: project, keywordsOnly: true}
	var statements []speedKeywordStatement
	for path := range searchBM25Paths {
		read, _ := parameters.bm25Read(path)
		statements = append(statements, speedKeywordStatement{part: "read", path: path.String(), sql: read})
	}
	return append(statements, speedKeywordStatement{part: "count", sql: parameters.bm25Count()},
		speedKeywordStatement{part: "page", sql: parameters.keywordStatement()})
}

// speedGenericRuns is how many runs of each prepared statement took its generic plan, on the one
// connection of database's pool.
func speedGenericRuns(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select statement, sum(generic_plans)::bigint from pg_prepared_statements group by 1`)
	if err != nil {
		t.Fatalf("read the runs of the prepared statements: %v", err)
	}
	runs := map[string]int64{}
	var statement string
	var generic int64
	if _, err := pgx.ForEachRow(rows, []any{&statement, &generic}, func() error { runs[statement] = generic; return nil }); err != nil {
		t.Fatalf("read the runs of the prepared statements: %v", err)
	}
	return runs
}

// speedPlanKind names the plan that sql ran by between two answers of speedGenericRuns.
func speedPlanKind(before, after map[string]int64, sql string) string {
	if after[sql] > before[sql] {
		return "generic"
	}
	return "for its values"
}

// speedPlanReport counts what add printed. Its wholes are the WHOLE lines by statement and scan,
// each with the most rows one read, and its others the whole reads of tables out of speedGrowing.
type speedPlanReport struct {
	plans, lines, ordered int
	wholes                map[string]*speedWhole
	others                map[string]int
}

type speedWhole struct {
	lines int
	most  float64
}

// add prints the scans of one plan of the statement part, with a WHOLE line for each that read a
// table of speedGrowing with no condition, and answers the plan's time and buffers in short. A
// graph's or a bm25 index's scan has no condition either but an Order By, which its line says.
func (r *speedPlanReport) add(t *testing.T, what, part string, plan speedPlan) string {
	t.Helper()
	r.plans++
	top := explaintest.Nodes(t, plan.plan)[0]
	cost := fmt.Sprintf("%.1f ms, %.0f buffers", plan.ms, top.SharedHitBlocks+top.SharedReadBlocks)
	scans, wholes, unrun, unrunWholes := []string{what + ": " + cost}, []string(nil), 0, []string(nil)
	for _, read := range explaintest.ScanReads(t, plan.plan) {
		node := read.Node
		scan := read.Relation + ": " + node.Type
		if node.Index != "" {
			scan += " of " + node.Index
		}
		whole := node.Type == "Seq Scan" || strings.Contains(node.Type, "Index") && node.IndexCond == ""
		if whole && node.OrderBy != "" {
			scan += ", with an Order By"
		}
		if node.Loops == 0 {
			unrun++
			if whole && speedGrows(read.Relation) {
				unrunWholes = append(unrunWholes, scan)
			}
			continue
		}
		scans = append(scans, fmt.Sprintf("  %s: loops %v, rows %v, removed %v, buffers %v", scan, node.Loops, node.Rows,
			node.RowsRemovedByFilter+node.RowsRemovedByIndexRecheck, node.SharedHitBlocks+node.SharedReadBlocks))
		switch {
		case !whole:
		case !speedGrows(read.Relation):
			r.others[read.Relation]++
		default:
			r.lines++
			if node.OrderBy != "" {
				r.ordered++
			}
			wholes = append(wholes, fmt.Sprintf("WHOLE %s, %.0f rows read", scan, read.RowsRead))
			seen := r.wholes[part+", "+scan]
			if seen == nil {
				seen = &speedWhole{}
				r.wholes[part+", "+scan] = seen
			}
			seen.lines++
			seen.most = max(seen.most, read.RowsRead)
		}
	}
	never := fmt.Sprintf("  %d scan nodes more never ran", unrun)
	if len(unrunWholes) > 0 {
		never += ", with these whole reads among them: " + strings.Join(unrunWholes, "; ")
	}
	t.Log(strings.Join(slices.Concat(scans, []string{never}, wholes), "\n"))
	return fmt.Sprintf("%s, %d WHOLE", cost, len(wholes))
}

// TestSearchSpeedReadsTheKeywordPlans prints the plans PostgreSQL ran for the three statements of a
// search by keywords alone (speedKeywordParts), which auto_explain reports from the server's own
// connection. Each text is searched in the largest project and in every project, for a reader of
// them all, speedKeptRun times on a connection of its own: the first run's plans are for its values,
// and the last run's are those that a connection in use has, where the count and the page can have
// kept a generic plan. It fails only where a statement's plan was not reported.
func TestSearchSpeedReadsTheKeywordPlans(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	ctx, databaseURL := context.Background(), os.Getenv(benchtime.DatabaseURLEnv)
	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	plain := benchtime.OpenStore(t, databaseURL)
	speedReadsEveryProject(t, ctx, plain, subjects.Reader)

	plans := &speedPlans{}
	database := storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		plans.report(config)
	})
	embedder := speedEmbedder{identity: benchtime.Open(t, databaseURL).Subjects().EmbeddingModel, waits: &atomic.Bool{}}
	server := newSpeedServer(t, database, subjects, embedder, embedder)
	// auto_explain reports no plan of a statement that its timeout ended.
	server.served.searchBound = speedListBound
	files := openPresentIndexPlans(t, filepath.Join(os.Getenv(presentIndexOutEnv), "search-plans.jsonl"))
	report := &speedPlanReport{wholes: map[string]*speedWhole{}, others: map[string]int{}}
	t.Log("a scan's rows and removed rows are for each of its loops; its buffers are the shared ones of all its loops, with those of the nodes under it")

	var closing []string
	for _, scope := range speedScopes(subjects.VectorsProject) {
		statements := speedKeywordStatements(scope.Project)
		form := speedForm{keywords: true, scope: scope}
		for _, name := range speedPlanSearches {
			text := speedSearchNamed(t, subjects, name).Q
			t.Logf("PHASE the plans of the %s in %s", name, scope.Name)
			database.Pool.Reset()
			for run := 1; run <= speedKeptRun; run++ {
				before := speedGenericRuns(t, database)
				plans.take(t)
				answer := server.ask(t, form.target(text))
				ran, after := plans.take(t), speedGenericRuns(t, database)
				what := fmt.Sprintf("%s %q in %s, run %d", name, text, scope.Name, run)
				if answer.mark != "" {
					t.Errorf("%s: the search %s", what, answer.mark)
				}
				if run != 1 && run != speedKeptRun {
					continue
				}
				short := map[string]string{}
				for _, statement := range statements {
					for _, plan := range speedRan(ran, statement.sql) {
						kind := cmp.Or(statement.path, speedPlanKind(before, after, statement.sql))
						if _, twice := short[statement.part]; twice {
							t.Errorf("%s: PostgreSQL reported more than one plan of the %s", what, statement.part)
						}
						short[statement.part] = report.add(t, fmt.Sprintf("%s: the %s (%s)", what, statement.part, kind), statement.part, plan)
						files.write(t, map[string]any{"search": name, "text": text, "scope": scope.Name, "project": scope.Project, "run": run,
							"statement": statement.part, "plan": kind, "ms": plan.ms, "explained": plan.full})
						short[statement.part] = statement.part + " (" + kind + ") " + short[statement.part]
					}
				}
				line := what + ":"
				for _, part := range speedKeywordParts {
					if short[part] == "" {
						t.Errorf("%s: PostgreSQL reported no plan of the %s among the %d statements it ran", what, part, len(ran))
					}
					line += " " + cmp.Or(short[part], part+" NOT CAPTURED") + ";"
				}
				closing = append(closing, strings.TrimSuffix(line, ";"))
			}
		}
	}
	for _, scan := range slices.Sorted(maps.Keys(report.wholes)) {
		closing = append(closing, fmt.Sprintf("%d WHOLE lines of the %s, at most %.0f rows read", report.wholes[scan].lines, scan, report.wholes[scan].most))
	}
	if len(report.others) > 0 {
		closing = append(closing, fmt.Sprintf("not counted, whole reads of other tables, by table: %v", report.others))
	}
	closing = append(closing, fmt.Sprintf("SUMMARY: %d plans read, %d WHOLE lines, %d of them of an index scan with no condition but an Order By",
		report.plans, report.lines, report.ordered))
	t.Log("the plans in short:\n" + strings.Join(closing, "\n"))
}

const (
	// speedCountWarm is past the runs in which a connection chooses between a statement's plans.
	speedCountWarm  = speedKeptRun
	speedCountRuns  = 21
	speedCountLimit = 100 * time.Millisecond
	// speedRestrictedReader is a person the seed does not hold.
	speedRestrictedReader = "one-small-project@dispatch.invalid"
)

// speedHolder is the project with the fewest rows of search_items of those that hold a word: its
// rows, those of them that hold the word, and the rows of every project that do.
type speedHolder struct {
	project                   string
	rows, matches, everywhere int64
}

func speedSmallestHolder(t *testing.T, ctx context.Context, database *store.Store, word string) speedHolder {
	t.Helper()
	var holder speedHolder
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			with held as (
			  select project_key, count(*) as items, count(*) filter (where search @@ plainto_tsquery('english', $1)) as matches
			    from search_items where project_key is not null group by 1
			)
			select project_key, items, matches, (select sum(matches) from held)::bigint
			  from held where matches > 0 order by items, project_key limit 1`, word).
			Scan(&holder.project, &holder.rows, &holder.matches, &holder.everywhere)
	}); err != nil {
		t.Fatalf("find the smallest project that holds %q: %v", word, err)
	}
	return holder
}

// speedReadsOneProject makes speedRestrictedReader a restricted member listed on project, and holds
// what he then sees to that project alone.
func speedReadsOneProject(t *testing.T, ctx context.Context, database *store.Store, project string) {
	t.Helper()
	seedExec(t, database, "the restricted reader", `
		insert into people (email, member_kind) values ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, speedRestrictedReader)
	seedExec(t, database, "the restricted reader's access to one project", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2::text, jsonb_build_object('kind', 'user', 'id', $2::text))
		on conflict do nothing`, project, speedRestrictedReader)
	viewer, err := access.RecordedViewer(ctx, database.Pool, model.Actor{Kind: "user", ID: speedRestrictedReader})
	if err != nil || !viewer.Restricted || !slices.Equal(viewer.Sees, []string{project}) {
		t.Fatalf("%s is restricted: %v, and reads %v, not %s alone: %v", speedRestrictedReader, viewer.Restricted, viewer.Sees, project, err)
	}
}

// TestSearchSpeedTimesTheCountInNoProject times a search by keywords alone that names no project,
// and its count apart, for a restricted reader of one small project and then for a reader of every
// project. The count finds its rows by the word and tests each one's project after that, so a
// restricted reader's can walk the rows of every project he may not read.
//
// A search that names no project sends its count alone in a batch (searchParameters.countScan), so
// the tracer's time of the batch is the count's. The timed connection has no auto_explain, which
// would add its own work, so each reader's plan is of the same search on a second connection, at a
// run where that one too has settled on its plan. The verdict never fails the test.
func TestSearchSpeedTimesTheCountInNoProject(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	ctx, databaseURL := context.Background(), os.Getenv(benchtime.DatabaseURLEnv)
	rule := fmt.Sprintf("RULE, fixed before any number: the median of the %d warm runs of the count statement alone, for reader (a), is judged: over %v = to be repaired before the run at ten times; at or under = nothing to do",
		speedCountRuns, speedCountLimit)
	t.Log(rule)
	parameters := searchParameters{keywordsOnly: true}
	if settings := parameters.countScan(); len(settings) != 0 {
		t.Fatalf("the count goes in one batch with the settings %q, so the batch's time is not its own", settings)
	}
	count := parameters.bm25Count()

	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	word := speedSearchNamed(t, subjects, "commonest word").Q
	plain := benchtime.OpenStore(t, databaseURL)
	t.Logf("PHASE the smallest project that holds %q", word)
	holder := speedSmallestHolder(t, ctx, plain, word)
	speedReadsOneProject(t, ctx, plain, holder.project)
	speedReadsEveryProject(t, ctx, plain, subjects.Reader)

	tracer, plans := &presentIndexTracer{settings: map[*pgx.Conn][]presentIndexSent{}}, &speedPlans{}
	timed := storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		tracer.next = config.ConnConfig.Tracer
		config.ConnConfig.Tracer = tracer
	})
	explained := storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		plans.report(config)
	})
	embedder := speedEmbedder{identity: benchtime.Open(t, databaseURL).Subjects().EmbeddingModel, waits: &atomic.Bool{}}
	server, explainer := newSpeedServer(t, timed, subjects, embedder, embedder), newSpeedServer(t, explained, subjects, embedder, embedder)
	server.served.searchBound, explainer.served.searchBound = speedListBound, speedListBound
	files := openPresentIndexPlans(t, filepath.Join(os.Getenv(presentIndexOutEnv), "count-in-no-project.jsonl"))
	report := &speedPlanReport{wholes: map[string]*speedWhole{}, others: map[string]int{}}

	form := speedForm{keywords: true, scope: speedScopes("")[1]}
	ask := func(server speedServer) speedAnswer {
		t.Helper()
		answer := server.ask(t, form.target(word))
		if problem := cmp.Or(answer.mark, server.problem(form, answer)); problem != "" {
			t.Fatalf("the search of %q by %s did not run as it is to: %s", word, server.reader, problem)
		}
		return answer
	}
	closing := []string{
		fmt.Sprintf("the word: %q, the lexeme that the most rows of search_items hold, of those of four letters or more that the English parser keeps as they are and does not stop (subjects.sql): %d rows of every project",
			word, holder.everywhere),
		fmt.Sprintf("the small project: %s, which has the fewest rows of search_items of the projects that hold the word: %d of its %d rows hold it",
			holder.project, holder.matches, holder.rows),
	}
	var judged time.Duration
	for index, reader := range []struct{ name, login string }{
		{"reader (a), restricted to " + holder.project, speedRestrictedReader},
		{"reader (b), of every project", subjects.Reader},
	} {
		server.reader, explainer.reader = reader.login, reader.login
		timed.Pool.Reset()
		explained.Pool.Reset()
		t.Logf("PHASE %s: untimed", reader.name)
		for range speedCountWarm {
			ask(server)
		}
		t.Logf("PHASE %s: timed", reader.name)
		before := speedGenericRuns(t, timed)
		var counts, searches []time.Duration
		var answer speedAnswer
		for range speedCountRuns {
			tracer.begin()
			answer = ask(server)
			tracer.awaitQuiet(presentIndexQuiet)
			sent, err := speedSent(tracer.end(), count)
			if err != nil {
				t.Fatalf("%s: the count: %v", reader.name, err)
			}
			counts, searches = append(counts, sent.took), append(searches, answer.took)
		}
		generic := speedGenericRuns(t, timed)[count] - before[count]

		t.Logf("PHASE %s: the plan", reader.name)
		var ran []speedPlan
		var kind string
		for range speedKeptRun {
			before := speedGenericRuns(t, explained)
			plans.take(t)
			ask(explainer)
			ran = speedRan(plans.take(t), count)
			kind = speedPlanKind(before, speedGenericRuns(t, explained), count)
		}
		if len(ran) != 1 {
			t.Fatalf("%s: PostgreSQL reported %d plans of the count, not one", reader.name, len(ran))
		}
		plan := report.add(t, fmt.Sprintf("%s: the count (%s)", reader.name, kind), "count", ran[0])
		files.write(t, map[string]any{"reader": reader.name, "word": word, "project": holder.project, "count_ms": presentIndexMillis(counts),
			"search_ms": presentIndexMillis(searches), "generic_runs": generic, "plan": kind, "ms": ran[0].ms, "explained": ran[0].full})

		median := speedQuantile(counts, 0.5)
		if index == 0 {
			judged = median
		}
		closing = append(closing, fmt.Sprintf("%s: the count alone: median %v, slowest %v; the whole search: median %v, slowest %v; %d warm runs after %d untimed, %d of them by the count's generic plan; it counts %d (capped: %v); the plan read (%s): %s",
			reader.name, median, slices.Max(counts), speedQuantile(searches, 0.5), slices.Max(searches), speedCountRuns, speedCountWarm, generic,
			answer.page.Total, answer.page.TotalCapped, kind, plan))
	}
	verdict := fmt.Sprintf("the median %v is at or under %v: nothing to do", judged, speedCountLimit)
	if judged > speedCountLimit {
		verdict = fmt.Sprintf("the median %v is over %v: to be repaired before the run at ten times", judged, speedCountLimit)
	}
	if os.Getenv(speedSmokeEnv) == "1" {
		verdict += " (a smoke's database, too small to decide it)"
	}
	t.Log("the count of a search that names no project:\n" + strings.Join(append(closing, rule, "VERDICT, reader (a)'s count: "+verdict), "\n"))
}

// speedAddLongComment adds the comment speedLongComment to the reader's largest project, with
// speedLongWindows windows and a text that leads a search of word, unless the other arm's run did.
//
// A window here has the seed's model and no vector. The head's trigger meaning_vectors_insert
// copies a window that has one in the same statement, and with the vector arms on the walk counts
// no window of a comment the arm has a copy of, so the bound would not be read. Neither the walk
// nor the leg tests the vector.
func speedAddLongComment(t *testing.T, ctx context.Context, database *store.Store, subjects presentIndexSubjects, word, identity string) {
	t.Helper()
	kind, owner := refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(speedLongComment)
	if speedCount(t, ctx, database, "windows of the added comment, before this run",
		`select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, kind, owner) == speedLongWindows {
		t.Logf("an earlier step of this Job added the comment %s", speedLongComment)
		return
	}
	speedCount(t, ctx, database, "windows of the seed's comment that has the most",
		`select coalesce(max(n), 0) from (select count(*) as n from embeddings where kind = $1 group by split_part(id, '#', 1)) windows`, kind)
	seedExec(t, database, "the comment of many windows", `
		insert into comments (id, issue_key, author, body)
		select $1::uuid, min(key), jsonb_build_object('kind', 'user', 'id', $2::text), $3::text from issues where project_key = $4`,
		speedLongComment, subjects.Reader, strings.TrimSpace(strings.Repeat(word+" ", speedLongRepeats)), subjects.VectorsProject)
	seedExec(t, database, "the comment's windows", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers, project_key, embedded_at)
		select $1::text, $2::text || '#b' || n, 'Window ' || n, hash, hash, $3::text, array['b' || n], $4::text, now()
		  from generate_series(1, $5::int) n
		 cross join lateral encode(sha256(convert_to('Window ' || n, 'UTF8')), 'hex') hash`,
		kind, owner, identity, subjects.VectorsProject, speedLongWindows)
	drained, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
	if err != nil {
		t.Fatalf("drain the search items queue: %v", err)
	}
	t.Logf("ADDED to the database, which this Job discards: the comment %s of %s, whose text is %q %d times, with %d windows that have the model %s and no vector; the search items worker took %d queue rows",
		speedLongComment, subjects.VectorsProject, word, speedLongRepeats, speedLongWindows, identity, drained)
}

// speedKeywordComments is the comments that the words found, in keyword order, as page's search
// bound them to its statement.
func speedKeywordComments(t *testing.T, page presentIndexSent) []string {
	t.Helper()
	_, p, _ := searchMeaningForm{window: searchSince}.opening()
	if len(page.args) < p.top+2 {
		t.Fatalf("the page's statement was sent %d values, and its lists of candidates begin at $%d", len(page.args), p.top)
	}
	lists, isLists := page.args[p.top-1].([]string)
	kinds, isKinds := page.args[p.top].([]string)
	ids, isIDs := page.args[p.top+1].([]string)
	if !isLists || !isKinds || !isIDs || len(lists) != len(ids) || len(kinds) != len(ids) {
		t.Fatalf("the page's values from $%d on are %T, %T and %T, not its lists of candidates", p.top, page.args[p.top-1], page.args[p.top], page.args[p.top+1])
	}
	var comments []string
	for index, id := range ids {
		if lists[index] == searchListKeyword && kinds[index] == searchIndexedKinds[searchCommentKind] {
			comments = append(comments, id)
		}
	}
	return comments
}

// speedWindowRead is what a plan's scans of the comments' windows read: the rows they answered and
// those their filters removed, over all loops, and the index entries where a bitmap found the rows.
type speedWindowRead struct {
	scans                     int
	answered, removed, bitmap float64
}

func (r *speedWindowRead) add(node explaintest.Node) {
	r.scans++
	if node.Type == "Bitmap Index Scan" {
		r.bitmap += node.Loops * node.Rows
		return
	}
	r.answered += node.Loops * node.Rows
	r.removed += node.Loops * (node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
}

// windows is how many windows were read. A bitmap reads every entry of its key before the limit
// above it stops the heap's scan, so its entries count where they are more.
func (r speedWindowRead) windows() float64 { return math.Round(max(r.answered+r.removed, r.bitmap)) }

func (r speedWindowRead) String() string {
	return fmt.Sprintf("%.0f windows (rows x loops %.0f, removed by filters %.0f, entries of a bitmap %.0f; %d scan nodes)",
		r.windows(), r.answered, r.removed, r.bitmap, r.scans)
}

// speedCommentWindows is what the page's plan read of the comments' windows: in the walk that
// counts them, the recursive part of own_window_comment_fit, and in the leg that ranks them. A scan
// for either finds a comment's windows by split_part of their id; the vector arms' probe of a copy's
// source finds one window by its whole id, and is neither.
func speedCommentWindows(t *testing.T, what string, plan json.RawMessage) (counted, ranked speedWindowRead) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	for at, node := range nodes {
		tests := node.IndexCond + node.RecheckCond + node.Filter
		if node.Relation != "embeddings" && node.Type != "Bitmap Index Scan" ||
			!strings.Contains(tests, "split_part(") || !strings.Contains(tests, "'"+refs.ItemComment.WindowKind()+"'") {
			continue
		}
		above := at
		for above >= 0 && nodes[above].SubplanName != "CTE walk" {
			above = nodes[above].Parent
		}
		if above >= 0 {
			counted.add(node)
		} else {
			ranked.add(node)
		}
	}
	if counted.scans == 0 || ranked.scans == 0 {
		t.Fatalf("%s: the plan holds %d scans of the comments' windows in the walk that counts and %d in the leg that ranks, and each has one:\n%s",
			what, counted.scans, ranked.scans, explaintest.Outline(t, plan))
	}
	return counted, ranked
}

// speedUnboundedComments is the page's statement sql with each bound of the walk that counts the
// comments' windows (searchOwnWindowLeg) at speedNoBound.
func speedUnboundedComments(t *testing.T, sql string) string {
	t.Helper()
	leg := searchOwnWindowLegName(searchOwnWindowComment)
	before, rest, opens := strings.Cut(sql, leg+"_fit as (")
	fit, after, closes := strings.Cut(rest, leg+" as (")
	limit, reach := "limit "+strconv.Itoa(searchOwnWindowCommentWindows+1), "w.reach <= "+strconv.Itoa(searchOwnWindowCommentWindows)
	if limits, reaches := strings.Count(fit, limit), strings.Count(fit, reach); !opens || !closes || limits != 2 || reaches != 2 {
		t.Fatalf("the walk that counts the comments' windows holds %q %d times and %q %d times, not twice each, so the control cannot take its bound out",
			limit, limits, reach, reaches)
	}
	fit = strings.NewReplacer(limit, "limit "+speedNoBound, reach, "w.reach <= "+speedNoBound).Replace(fit)
	return before + leg + "_fit as (" + fit + leg + " as (" + after
}

// TestSearchSpeedCountsTheCommentWindows reads, from the plan PostgreSQL ran for the page of one
// full search, how many of the comments' windows the walk counted and the leg ranked, where the
// first comment in keyword order has speedLongWindows of them, against the head's budget of
// searchOwnWindowCommentWindows. Its control runs the same statement with the same values and the
// bound taken out, and must read far more, or the reading could not show an overrun. The verdict
// never fails it.
func TestSearchSpeedCountsTheCommentWindows(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	ctx, databaseURL := context.Background(), os.Getenv(benchtime.DatabaseURLEnv)
	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	word := speedSearchNamed(t, subjects, "word of about 500 items").Q
	runner := benchtime.Open(t, databaseURL)
	identity := runner.Subjects().EmbeddingModel
	plain := benchtime.OpenStore(t, databaseURL)
	t.Log("PHASE the comment of many windows")
	speedAddLongComment(t, ctx, plain, subjects, word, identity)

	tracer, plans := &presentIndexTracer{settings: map[*pgx.Conn][]presentIndexSent{}}, &speedPlans{}
	database := storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		tracer.next = config.ConnConfig.Tracer
		config.ConnConfig.Tracer = tracer
		plans.report(config)
	})
	embedder := speedEmbedder{identity: identity, waits: &atomic.Bool{}}
	embedder.vectors = speedStoredVectors(t, ctx, runner.Conn(), identity, []string{word})
	server := newSpeedServer(t, database, subjects, embedder, embedder)
	server.served.searchBound, server.served.meaningBound = speedListBound, speedListBound
	files := openPresentIndexPlans(t, filepath.Join(os.Getenv(presentIndexOutEnv), "comment-windows-"+server.arm+".jsonl"))

	form := speedForm{scope: speedScopes(subjects.VectorsProject)[0]}
	t.Logf("PHASE the full search of %q in %s", word, form.scope.Project)
	tracer.begin()
	answer := server.ask(t, form.target(word))
	tracer.awaitQuiet(presentIndexQuiet)
	page, err := speedSent(tracer.end(), searchOwnWindowLegName(searchOwnWindowComment)+"_fit as (")
	if problem := cmp.Or(answer.mark, server.problem(form, answer)); problem != "" || err != nil {
		t.Fatalf("the search did not run as the arm %s is to: %s, %v", server.arm, problem, err)
	}
	ran := speedRan(plans.take(t), page.sql)
	if len(ran) != 1 {
		t.Fatalf("PostgreSQL reported %d plans of the page's statement, not one", len(ran))
	}
	files.write(t, map[string]any{"statement": "the search", "ms": ran[0].ms, "explained": ran[0].full})
	comments := speedKeywordComments(t, page)
	if len(comments) == 0 || comments[0] != speedLongComment {
		t.Fatalf("the words found the comments %v, and the first is not %s, which has the %d windows", comments, speedLongComment, speedLongWindows)
	}
	counted, ranked := speedCommentWindows(t, "the search", ran[0].plan)

	t.Log("PHASE the control")
	unbounded := page
	unbounded.sql = speedUnboundedComments(t, page.sql)
	explained := presentIndexExplain(t, ctx, presentIndexExplainer(t, ctx, databaseURL), unbounded,
		"explain (analyze, buffers, timing off, settings, format json) ", page.args)
	files.write(t, map[string]any{"statement": "the control", "explained": explained})
	controlCounted, controlRanked := speedCommentWindows(t, "the control", explaintest.OnePlan(t, explained))
	if least := float64(speedLongWindows / 2); controlCounted.windows() < least || controlRanked.windows() < least {
		t.Errorf("with the bound taken out the walk read %.0f windows and the leg %.0f, not the first comment's %d, so this reading cannot show an overrun",
			controlCounted.windows(), controlRanked.windows(), speedLongWindows)
	}

	reaches := "the vector arms are off, so the walk counts the windows of each comment the words found"
	if speedVectorArms(server.arm) {
		reaches = "the vector arms are on and meaning_vectors has no copy of the first comment's windows, so the walk counts them; " +
			"of a comment with a copy it counts none, so this shows no bound of what the arms read of meaning_vectors"
	}
	verdict := "within"
	if counted.windows() > searchOwnWindowCommentWindows+1 || ranked.windows() > searchOwnWindowCommentWindows {
		verdict = "OVER"
	}
	t.Logf("%s, the page of the full search of %q in %s, %.1f ms: the words found %d comments, the first with %d windows\n"+
		"%s\ncounted by the walk: %s\nread by the leg that ranks: %s\ncontrol, no bound, counted: %s\ncontrol, no bound, read: %s\n"+
		"VERDICT %s: counted %.0f windows against %d, read %.0f against %d: %s",
		server.arm, word, form.scope.Project, ran[0].ms, len(comments), speedLongWindows,
		reaches, counted, ranked, controlCounted, controlRanked,
		server.arm, counted.windows(), searchOwnWindowCommentWindows+1, ranked.windows(), searchOwnWindowCommentWindows, verdict)
}
