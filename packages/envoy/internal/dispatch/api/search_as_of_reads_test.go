package api

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var cutReadsCounts = asOfSyntheticCounts{
	projects: 2, issues: 1_600,
	documents: 1_400, files: 1, images: 1, versions: 1, versionedDocuments: 1,
	issueComments: 1_500, documentComments: 20,
	messages: 900, messageAnswers: 50,
	asks: 600, askAnswers: 100, askEdits: 50, askResolutions: 50,
	issueUpdates: 500, issueCloses: 100, issueClaims: 50, issueReleases: 20,
	results: 50, childStatuses: 20, handoffs: 20,
	issueWindows: 1_600, documentWindows: 3_000, commentWindows: 3_000,
	messageWindows: 1_800, askWindows: 1_800,
}

const cutReadsWindowStream = 3 << 32

func cutReadsFilters(t *testing.T, database *store.Store, project string, cut asof.Cut) (status string, since time.Time) {
	t.Helper()
	ctx := t.Context()
	at := cut.Literal()
	statuses, err := asof.Bind(`
		with issue_status as (
		  select `+searchAsOfIssueStatus("present_issue", at)+` as status
		    from public.issues present_issue
		   where present_issue.project_key = $1
		), most as (
		  select status from issue_status where status is not null group by 1 order by count(*) desc, 1 limit 1
		)
		select most.status, count(*) filter (where s.status = most.status), count(*) filter (where s.status <> most.status)
		  from most, issue_status s
		 group by most.status`, cut)
	if err != nil {
		t.Fatalf("bind the read of the statuses of %s's issues to the cut: %v", project, err)
	}
	var holding, other int
	if err := database.Pool.QueryRow(ctx, statuses, project).Scan(&status, &holding, &other); err != nil {
		t.Fatalf("read the status most issues of %s hold at the cut: %v", project, err)
	}
	if other == 0 {
		t.Fatalf("%d issues of %s hold the status %s at the cut and none holds another, want some: a search narrowed by it would drop no issue's windows",
			holding, project, status)
	}
	written, err := asof.Bind(`
		with written as (
		  select 'comment' as kind, coalesce(`+searchAsOfEditedAt("comments", "c.id")+`, c.created_at) as at
		    from public.comments c
		    left join public.issues i on i.key = c.issue_key
		    left join public.artifacts a on a.id = c.artifact_id
		   where c.deleted_at is null and c.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'ask', coalesce(`+searchAsOfEditedAt("asks", "k.id")+`, k.created_at)
		    from public.asks k
		    left join public.issues i on i.key = k.issue_key
		    left join public.artifacts a on a.id = k.artifact_id
		   where k.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'message', coalesce(`+searchAsOfEditedAt("messages", "m.id")+`, m.created_at)
		    from public.messages m join public.issues i on i.key = m.issue_key
		   where m.deleted_at is null and m.created_at <= `+at+` and i.project_key = $1
		), median as (
		  select percentile_disc(0.5) within group (order by at) as at from written
		)
		select written.kind, median.at, count(*) filter (where written.at >= median.at), count(*) filter (where written.at < median.at)
		  from median, written
		 group by written.kind, median.at
		 order by written.kind`, cut)
	if err != nil {
		t.Fatalf("bind the read of the times the posts of %s were last written to the cut: %v", project, err)
	}
	rows, err := database.Pool.Query(ctx, written, project)
	if err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	defer rows.Close()
	var median time.Time
	split := map[string]bool{}
	for rows.Next() {
		var kind string
		var after, before int
		if err := rows.Scan(&kind, &median, &after, &before); err != nil {
			t.Fatalf("scan the times the posts of %s were last written at the cut: %v", project, err)
		}
		if after == 0 || before == 0 {
			t.Fatalf("%d %ss of %s were last written at or after %s at the cut and %d before it, want some of each: a search narrowed by it would keep every %s window or none",
				after, kind, project, median, before, kind)
		}
		split[kind] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	for _, kind := range []string{"comment", "ask", "message"} {
		if !split[kind] {
			t.Fatalf("%s holds no %s at the cut, want some written at or after the median of its posts' times and some before", project, kind)
		}
	}
	since, err = time.Parse(time.RFC3339, median.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("read %s back as the search route reads updated_since: %v", median, err)
	}
	return status, since
}

func loadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string) {
	t.Helper()
	ctx := t.Context()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	kind, index := 0, 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		for kind < len(kinds) && index == kinds[kind].count {
			kind, index = kind+1, 0
		}
		if kind == len(kinds) {
			return nil, nil
		}
		of := kinds[kind]
		window := of.window(index%of.owners, index/of.owners+1, random)
		index++
		similarity := 0.3 + 0.65*random.Float64()
		asOfSyntheticUnit(random, components)
		binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
		rest := math.Sqrt(1 - similarity*similarity)
		for component, value := range components {
			binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
		}
		return corpus.windowRow(random, of.kind, window, identity, vector), nil
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the load of the windows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
		t.Fatalf("count the rows of embeddings before the load of the windows: %v", err)
	}
	if before != 0 {
		t.Fatalf("embeddings holds %d rows before the load of the windows, want none, so that truncating it drops nothing", before)
	}
	if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
		t.Fatalf("truncate embeddings before the load of the windows: %v", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the load of the windows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum full public.embeddings`); err != nil {
		t.Fatalf("rewrite embeddings after the load of the windows: %v", err)
	}
}

type cutReadsCorpus struct {
	database *store.Store
	cut      asof.Cut
	project  string
	issues   int
}

func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, ties bool) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, ties, true)))
}

func cutReadsCorpusFilled(t *testing.T, counts asOfSyntheticCounts, ties, indexed bool) storetest.Filled {
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, ties %t, indexed %t (buildCutReadsCorpus)", counts, ties, indexed),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, ties, indexed)
			return nil
		},
	}
}

func readCutReadsCorpus(t *testing.T, database *store.Store) cutReadsCorpus {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	var project string
	var issues int
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select project_key, count(*), (select max(created_at) from corpus.events)
		from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project, &issues, &newest); err != nil {
		t.Fatalf("read the project with the most issues and the newest event: %v", err)
	}
	return cutReadsCorpus{database: database, cut: asof.CutAt(newest.Add(time.Hour)), project: project, issues: issues}
}

func buildCutReadsCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, ties, indexed bool) {
	t.Helper()
	ctx := t.Context()
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, counts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		t.Fatalf("read the project with the most issues: %v", err)
	}
	cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
	dropAsOfSyntheticVectorIndexes(t, database)
	setEmbeddingsTriggers(t, ctx, database, "disable", cutReadsMirrorTriggers...)
	loadCutReadsWindows(t, database, corpus, (&fakeEmbedder{}).Identity())
	if ties {
		for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
			if _, err := database.Pool.Exec(t.Context(), `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`,
				searchMeaningArmKinds[kind], embed.Literal(angledVector(0.99, 2)), project); err != nil {
				t.Fatal(err)
			}
		}
	}
	setEmbeddingsTriggers(t, ctx, database, "enable", cutReadsMirrorTriggers...)
	fillMeaningVectors(t, ctx, database)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the corpus's meaning_vectors partitions: %v", err)
	}
	fillOfflineTextVersionsPast(t, database, cut)
	if indexed {
		asOfSyntheticFinish(t, database, "128MB", 0)
	}
	var retiredGraphPresent bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_index
		where indexrelid = to_regclass('public.embeddings_cosine') and indrelid = 'public.embeddings'::regclass)`).Scan(&retiredGraphPresent); err != nil {
		t.Fatalf("read whether the retired embeddings_cosine index exists: %v", err)
	}
	if retiredGraphPresent {
		t.Fatal("the historical corpus rebuilt the retired embeddings_cosine index")
	}
	recordEmbeddingProjectKeyFill(t, database, true)
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		t.Fatalf("turn autovacuum off for the corpus database's tables: %v", err)
	}
	maintenance := "vacuum analyze"
	if !indexed {
		maintenance += " public.embeddings, public.search_text_versions"
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, maintenance); err != nil {
		t.Fatalf("vacuum the corpus database: %v", err)
	}
}

var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

func searchStatementSent(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
	t.Helper()
	mark := statements.mark()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(decodeBody[displaymodel.SearchResponse](t, response)); problem != "" {
		t.Fatalf("GET %s %s", target, problem)
	}
	statements.mu.Lock()
	defer statements.mu.Unlock()
	var matched []sentStatement
	for _, sent := range statements.sent[mark:] {
		if match(sent.sql) {
			matched = append(matched, sent)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("GET %s sent %d %s, want 1", target, len(matched), what)
	}
	args := slices.DeleteFunc(slices.Clone(matched[0].args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: matched[0].sql, Args: args}
}

func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
		cutRoutedPageCheck(0))
}

type cutReadsArm struct {
	blocks, rows              float64
	walk, checked             float64
	windowsFound              bool
	issueReads, versionReads  float64
	filtered, exactTested     float64
	filterFound, versionFound bool
	reads                     string
	catalogReads              []int64
}

var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

const explainSearchStatement = "explain_search_statement"

const explainOneBlockReads = "set local io_combine_limit = 1"

func explainSearchSamples(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int) (json.RawMessage, []int64) {
	t.Helper()
	return explainSearchSamplesWithPlannerFence(t, database, statement, scan, options, what, warmups, countedRuns, false)
}

func explainSearchSamplesWithPlannerFence(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int, inputsHeld bool) (json.RawMessage, []int64) {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection the %s is explained on: %v", what, err)
	}
	defer connection.Release()
	types, literals := statementLiterals(t, connection, statement.SQL, statement.Args)
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the %s is explained in: %v", what, err)
	}
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		_ = tx.Rollback(cleanup)
		if err := connection.Conn().Deallocate(cleanup, explainSearchStatement); err != nil {
			t.Errorf("deallocate the %s: %v", what, err)
		}
	}()
	fenced := explainCountsBuffers(options)
	settings := append(searchScanSettings(scan, time.Minute), "set local jit = off", "set local plan_cache_mode = force_custom_plan")
	if fenced {
		settings = append(settings, explainOneBlockReads)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if countedRuns > 1 && !inputsHeld {
		explainHoldPlannerInputs(t, tx, what)
	}
	var fence explainFence
	if fenced {
		fence = newExplainFence(t, tx, what)
	}
	prepare, execute := "prepare "+explainSearchStatement, "execute "+explainSearchStatement
	if len(types) > 0 {
		prepare += "(" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if _, err := tx.Exec(ctx, prepare+" as "+statement.SQL); err != nil {
		t.Fatalf("prepare the %s: %v", what, err)
	}
	explain := "explain (" + options + ", format json) " + execute
	var message []string
	send := func(statement string) int {
		message = append(message, statement)
		return len(message) - 1
	}
	var checkAt int
	var explained, reads []int
	if fenced {
		send(fence.lock)
		checkAt = send(fence.check)
		send(fence.catalogBlocks)
	}
	for range warmups {
		send(explain)
	}
	if fenced {
		reads = append(reads, send(fence.catalogBlocks))
	}
	for range countedRuns {
		explained = append(explained, send(explain))
		if fenced {
			reads = append(reads, send(fence.catalogBlocks))
		}
	}
	results, err := tx.Conn().PgConn().Exec(ctx, strings.Join(message, ";\n")).ReadAll()
	if err != nil {
		t.Fatalf("run the message the %s is explained in: %v", what, err)
	}
	if len(results) != len(message) {
		t.Fatalf("the message the %s is explained in answered %d of its %d statements", what, len(results), len(message))
	}
	var catalogReads []int64
	if fenced {
		if unlocked := results[checkAt].Rows; len(unlocked) > 0 {
			names := make([]string, len(unlocked))
			for at, row := range unlocked {
				names[at] = string(row[0])
			}
			t.Fatalf("the transaction the %s is explained in holds no AccessShareLock on %s after it read every TOAST table, so a reset of the backend's caches could land in a counted run",
				what, strings.Join(names, ", "))
		}
		for run := range countedRuns {
			catalogReads = append(catalogReads, explainCatalogBlocks(t, results[reads[run+1]], what)-explainCatalogBlocks(t, results[reads[run]], what))
		}
	}
	var chosen json.RawMessage
	var work []explaintest.Node
	fewest := math.Inf(1)
	for _, answer := range explained {
		plan := explaintest.OnePlan(t, explainMessageValue(t, results[answer], what))
		if countedRuns == 1 {
			chosen = plan
			continue
		}
		nodes := explaintest.Nodes(t, plan)
		blocks := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
		for at := range nodes {
			nodes[at].SharedHitBlocks = 0
			nodes[at].SharedReadBlocks = 0
			nodes[at].HeapFetches = 0
		}
		if work == nil {
			work = nodes
		} else if !reflect.DeepEqual(work, nodes) {
			t.Fatalf("two counts of the %s answer different plan or row work:\n%s", what, planWorkDifferences(work, nodes))
		}
		if blocks < fewest {
			chosen, fewest = plan, blocks
		}
	}
	if fenced {
		t.Logf("the counted runs of the %s read %v blocks of the catalogs", what, catalogReads)
	}
	return chosen, catalogReads
}

func explainCountsBuffers(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if words := strings.Fields(strings.ToLower(option)); len(words) > 0 && words[0] == "buffers" {
			return len(words) == 1 || !slices.Contains([]string{"off", "false", "0"}, words[1])
		}
	}
	return false
}

type explainFence struct {
	lock, check, catalogBlocks string
}

const explainOwnTables = `c.relkind = 'r' and c.relpersistence <> 't'
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)`

func newExplainFence(t *testing.T, tx pgx.Tx, what string) explainFence {
	t.Helper()
	var role, catalogs, held string
	var usage bool
	var toast []string
	if err := tx.QueryRow(t.Context(), `
		with toast as (
			select t.oid, t.oid::regclass::text as qualified
			  from pg_class c join pg_class t on t.oid = c.reltoastrelid
			 where `+explainOwnTables+`)
		select quote_ident(current_user), has_schema_privilege('pg_toast', 'USAGE'),
		       (select array_agg(oid order by oid)::text from pg_class where oid < 16384),
		       coalesce((select array_agg(qualified order by oid) from toast), '{}'),
		       coalesce((select array_agg(relation order by relation)::text
		                   from (select oid from toast
		                         union all
		                         select i.indexrelid from pg_index i join toast on toast.oid = i.indrelid) held(relation)), '{}')`,
	).Scan(&role, &usage, &catalogs, &toast, &held); err != nil {
		t.Fatalf("read the TOAST tables and the catalogs that fence the counted runs of the %s: %v", what, err)
	}
	if !usage {
		t.Fatalf("%[1]s is no superuser and holds no USAGE on schema pg_toast, so it may not name a TOAST table, and the counted runs of the %[2]s cannot hold a lock on each: a reset of the backend's catalog caches could land in a count. "+
			"packages/daemon/docker/legion-testpg grants that USAGE in template1 on every start (`grant usage on schema pg_toast to %[1]s`), so a pod that fails here runs a worker image built before that grant: "+
			"the fix is a newer worker image, built from a commit that carries the grant; a person moves that pin, and no edit in this tree does. CI's login is a superuser",
			role, what)
	}
	if len(toast) == 0 {
		t.Fatalf("the database the %s is explained in holds no TOAST table of its own tables, so nothing fences its counted runs", what)
	}
	reads := make([]string, len(toast))
	for at, table := range toast {
		reads[at] = "select 1 from " + table + " where chunk_id = 0"
	}
	return explainFence{
		lock: strings.Join(reads, " union all "),
		check: `select held.relation::regclass::text from unnest('` + held + `'::oid[]) as held(relation)
			 where not exists (select from pg_locks l
			                    where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode = 'AccessShareLock'
			                      and l.granted and l.relation = held.relation)
			 order by held.relation`,
		catalogBlocks: `select sum(pg_stat_get_xact_blocks_fetched(catalogs.relation))::bigint from unnest('` + catalogs + `'::oid[]) as catalogs(relation)`,
	}
}

func explainMessageValue(t *testing.T, result *pgconn.Result, what string) []byte {
	t.Helper()
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatalf("a statement of the message the %s is explained in answered %d rows, want one row of one value", what, len(result.Rows))
	}
	return result.Rows[0][0]
}

func explainCatalogBlocks(t *testing.T, result *pgconn.Result, what string) int64 {
	t.Helper()
	blocks, err := strconv.ParseInt(string(explainMessageValue(t, result, what)), 10, 64)
	if err != nil {
		t.Fatalf("read the blocks of the catalogs around a counted run of the %s: %v", what, err)
	}
	return blocks
}

func explainHoldPlannerInputs(t *testing.T, tx pgx.Tx, what string) {
	t.Helper()
	ctx := t.Context()
	rows, err := tx.Query(ctx, `
		select c.oid::regclass::text
		  from pg_class c
		 where `+explainOwnTables+`
		   and has_schema_privilege(c.relnamespace, 'USAGE') and has_table_privilege(c.oid, 'UPDATE')
		 order by c.oid`)
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	if len(tables) == 0 {
		t.Fatalf("the transaction the %s is explained in may lock no table, so nothing holds its statistics still between the counted runs", what)
	}
	if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share update exclusive mode"); err != nil {
		t.Fatalf("hold the tables still for the counted runs of the %s: %v", what, err)
	}
}

func planWorkDifferences(first, second []explaintest.Node) string {
	var b strings.Builder
	if len(first) != len(second) {
		fmt.Fprintf(&b, "the first count has %d nodes and the second %d\n", len(first), len(second))
	}
	for at := range max(len(first), len(second)) {
		switch {
		case at >= len(first):
			fmt.Fprintf(&b, "node %d: only in the second count: %#v\n", at, second[at])
		case at >= len(second):
			fmt.Fprintf(&b, "node %d: only in the first count: %#v\n", at, first[at])
		case !reflect.DeepEqual(first[at], second[at]):
			fmt.Fprintf(&b, "node %d:\nfirst:  %#v\nsecond: %#v\n", at, first[at], second[at])
		}
	}
	return b.String()
}

func cutReadsArmBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	return (cutReadsSampler{database: database}).armBlocks(t, statement)
}

type cutReadsSampler struct {
	database   *store.Store
	inputsHeld bool
}

func (sampler cutReadsSampler) armBlocks(t *testing.T, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	const warmups, countedRuns = 1, 2
	database := sampler.database
	plan, catalogReads := explainSearchSamplesWithPlannerFence(t, database, statement, searchMeaningScan, "analyze, buffers, timing off", "meaning statement", warmups, countedRuns, sampler.inputsHeld)
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	read := make(map[string]cutReadsArm, len(arms))
	for kind, nodes := range arms {
		read[kind] = cutReadsArmFigures(t, tree, catalog, kind, nodes, catalogReads)
	}
	return read
}

func cutReadsArmFigures(t *testing.T, tree searchPlanTree, catalog *planIndexCatalog, kind string, nodes []int, catalogReads []int64) cutReadsArm {
	t.Helper()
	none := func(at int) bool {
		return strings.HasSuffix(tree.nodes[at].SubplanName, "_none") || tree.above(at, func(above int) bool {
			return strings.HasSuffix(tree.nodes[above].SubplanName, "_none")
		})
	}
	root := tree.nodes[nodes[0]]
	arm := cutReadsArm{blocks: root.SharedHitBlocks + root.SharedReadBlocks, rows: root.Rows * root.Loops,
		reads: cutReadsByScan(tree, nodes), catalogReads: catalogReads}
	versions, counted := cutReadsVersionTables[kind]
	partition := func(at int) bool { return meaningVectorCopies(tree.relationOf(t, at, catalog)) }
	exactScans, exactTests := cutReadsExactTests(t, tree, catalog, nodes, none)
	for _, test := range exactTests {
		arm.checked += tree.nodes[test].Loops
		arm.exactTested += tree.nodes[test].Loops
		arm.windowsFound = true
	}
	for _, inner := range cutReadsRowFilterSteps(t, tree, catalog, nodes) {
		arm.filtered += tree.nodes[inner].Loops
		arm.filterFound = true
	}
	for _, at := range nodes {
		node := tree.nodes[at]
		relation := tree.relationOf(t, at, catalog)
		switch {
		case partition(at) && !tree.above(at, partition):
			arm.walk += node.SharedHitBlocks + node.SharedReadBlocks
		case relation != "embeddings" || !tree.physicalScanOf(t, at, "embeddings", catalog):
		case none(at):
			arm.walk += node.SharedHitBlocks + node.SharedReadBlocks
			arm.checked += node.Rows * node.Loops
		case exactScans[at]:
			arm.walk += node.SharedHitBlocks + node.SharedReadBlocks
		case cutReadsSourceProbe(node):
			arm.checked += node.Loops
			arm.windowsFound = true
		}
	}
	for _, at := range nodes {
		node := tree.nodes[at]
		relation := tree.relationOf(t, at, catalog)
		if relation == "issues" && !strings.HasPrefix(node.Alias, "present_issue") {
			arm.issueReads += node.Loops
		}
		if counted && relation == versions && tree.physicalScanOf(t, at, relation, catalog) {
			arm.versionReads += node.Loops
			arm.versionFound = true
		}
	}
	return arm
}

func cutReadsSourceProbe(node explaintest.Node) bool {
	return node.Type == "Index Scan" && strings.Contains(node.IndexCond, "kind =") && strings.Contains(node.IndexCond, "id =")
}

func cutReadsExactTests(t *testing.T, tree searchPlanTree, catalog *planIndexCatalog, nodes []int, none func(int) bool) (map[int]bool, []int) {
	t.Helper()
	scans := map[int]bool{}
	var tests []int
	for _, at := range nodes {
		if tree.nodes[at].Type != "Nested Loop" || none(at) {
			continue
		}
		var sides []int
		for _, child := range tree.children[at] {
			if tree.nodes[child].SubplanName == "" {
				sides = append(sides, child)
			}
		}
		if len(sides) != 2 || tree.nodes[sides[1]].Type != "Subquery Scan" {
			continue
		}
		outer := tree.nodes[sides[0]]
		var read []int
		copies := false
		for _, under := range explaintest.Subtree(tree.nodes, sides[0]) {
			node := tree.nodes[under]
			if node.Subplan != outer.Subplan {
				continue
			}
			relation := tree.relationOf(t, under, catalog)
			copies = copies || meaningVectorCopies(relation)
			if relation == "embeddings" && tree.physicalScanOf(t, under, "embeddings", catalog) && !cutReadsSourceProbe(node) {
				read = append(read, under)
			}
		}
		if len(read) == 0 || copies {
			continue
		}
		tests = append(tests, sides[1])
		for _, scan := range read {
			scans[scan] = true
		}
	}
	return scans, tests
}

func cutReadsRowFilterSteps(t *testing.T, tree searchPlanTree, catalog *planIndexCatalog, nodes []int) []int {
	t.Helper()
	issueRows := map[string]bool{}
	for _, at := range nodes {
		name, isCTE := strings.CutPrefix(tree.nodes[at].SubplanName, "CTE ")
		if !isCTE {
			continue
		}
		own := func(under int) bool {
			for ; under != at; under = tree.nodes[under].Parent {
				if tree.nodes[under].SubplanName != "" {
					return false
				}
			}
			return true
		}
		for _, under := range explaintest.Subtree(tree.nodes, at) {
			if own(under) && tree.relationOf(t, under, catalog) == "issues" && strings.HasPrefix(tree.nodes[under].Alias, "present_issue") {
				issueRows[name] = true
				break
			}
		}
	}
	scansIssueRow := func(at int) bool {
		node := tree.nodes[at]
		if node.Type == "Subquery Scan" {
			var under []int
			for _, child := range tree.children[at] {
				if tree.nodes[child].SubplanName == "" {
					under = append(under, child)
				}
			}
			if len(under) != 1 {
				return false
			}
			node = tree.nodes[under[0]]
		}
		return node.Type == "CTE Scan" && issueRows[node.CTE]
	}
	var inners []int
	for _, at := range nodes {
		if tree.nodes[at].Type != "Nested Loop" {
			continue
		}
		var sides []int
		for _, child := range tree.children[at] {
			if tree.nodes[child].SubplanName == "" {
				sides = append(sides, child)
			}
		}
		if len(sides) == 2 && scansIssueRow(sides[0]) {
			inners = append(inners, sides[1])
		}
	}
	return inners
}

func cutReadsArmOf(t *testing.T, arms map[string]cutReadsArm, kind string) cutReadsArm {
	t.Helper()
	arm := arms[searchMeaningArmKinds[kind]]
	if !arm.windowsFound {
		t.Fatalf("the %s arm holds neither a probe of a copy's source row nor an exact read's test of a window, so the windows it checked cannot be counted:\n%s", kind, arm.reads)
	}
	if arm.blocks == 0 || arm.walk == 0 || arm.checked == 0 {
		t.Fatalf("at the cut the %s arm reads %.0f blocks, its walk reads %.0f blocks and its test checks %.0f windows: an arm the plan lacks says nothing of its reads", kind, arm.blocks, arm.walk, arm.checked)
	}
	return arm
}

func cutReadsByScan(tree searchPlanTree, nodes []int) string {
	type scan struct {
		name          string
		blocks, loops float64
	}
	byName := map[string]*scan{}
	for _, at := range nodes {
		node := tree.nodes[at]
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range tree.children[at] {
			own -= tree.nodes[child].SharedHitBlocks + tree.nodes[child].SharedReadBlocks
		}
		name := node.String()
		if node.Subplan != "" {
			name += " [" + node.Subplan + "]"
		}
		if byName[name] == nil {
			byName[name] = &scan{name: name}
		}
		byName[name].blocks += own
		byName[name].loops += node.Loops
	}
	scans := slices.SortedFunc(maps.Values(byName), func(a, b *scan) int { return cmp.Compare(b.blocks, a.blocks) })
	var lines strings.Builder
	for _, scan := range scans {
		if scan.blocks > 0 {
			fmt.Fprintf(&lines, "  %8.0f blocks %8.0f loops  %s\n", scan.blocks, scan.loops, scan.name)
		}
	}
	return lines.String()
}
