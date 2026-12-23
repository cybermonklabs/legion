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
)

// Both readable projects need enough windows to exercise the cut's walks and exact reads
// beside another project's nearer candidates.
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

// cutReadsWindowStream is the second seed of the random stream the windows' vectors take, apart
// from the streams the corpus's items, events and windows take (asOfSyntheticWindowStream).
const cutReadsWindowStream = 3 << 32

// cutReadsFilters is a status and an updated_since by which a search of project at cut keeps some
// windows of each arm the filter tests and drops others, each read as the arms' filters read it at
// the cut: status, the status most of project's issues hold at the cut (searchAsOfIssueStatus),
// and since, the median of the times project's comments, asks and messages were last written as
// they stood at the cut, the edited_at their shadow holds then (searchAsOfEditedAt), else their
// created_at. A comment or an ask is of project where its issue is, or, of no issue, where its
// document is, and a message where its issue is; a post made after the cut, and a comment or a
// message a delete marks, are left out, as the arms leave them out.
//
// It fails the test unless some of project's issues hold status at the cut and some hold another
// status, and unless, of each kind of post, some of project's posts of that kind were written at
// or after since and some before: a filter that splits no issue, or no post of a kind, keeps every
// window of an arm or none, and a search narrowed by it tests no filter there. since is read back
// from its RFC 3339 text, as the search route reads updated_since (parseSearchFilters), so the
// arguments a statement takes from it are the route's own.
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

// loadCutReadsWindows writes one row of embeddings for each window of corpus (windowKinds), as
// copyWindows writes the synthetic corpus's windows (asOfSyntheticCorpus.windowRow), but with a
// vector whose cosine with queryVector() is drawn from 0.3 to 0.95: its first component that
// cosine, and the rest a random direction of the length that makes it a unit vector.
//
// It writes them with one COPY, in that order, into embeddings truncated in the same transaction,
// then rewrites embeddings (VACUUM FULL), so that the rows lie on the same pages of embeddings on
// every server and at any time. A COPY extends a table through a bulk-insert state, by more pages
// each time, up to the buffers the backend may still pin: its share of shared_buffers over
// max_connections and the server's other processes, less the pins it holds (PostgreSQL 18's
// MaxProportionalPins and GetAdditionalPinLimit, bufmgr.c, and RelationAddBlocks, hio.c). Into a
// table whose storage the transaction did not make, once it has used the pages of one extension it
// asks the free space map for a page, which can answer an earlier page whose space is left, so
// where the COPY backfills an earlier page moves with those two settings, and with it the pages
// each walk reads (cutReadsWalk). On CI's image such a COPY of the windows of cutReadsCounts left
// the walks of the ask and message arms 3,799 and 3,981 blocks where the server allowed one
// backend 14 pins (max_connections 1,039 with shared_buffers 128MB, or 400 with 52MB), and 3,802
// and 3,977 where it allowed 34 (max_connections 400 with 128MB, or 1,039 with
// 300MB). An INSERT has no bulk-insert state, but it keeps its page in the backend's storage
// manager, which a DROP DATABASE anywhere on the server resets mid-statement (its
// PROCSIGNAL_BARRIER_SMGRRELEASE), and then asks the free space map too.
//
// The truncate gives embeddings new storage in the load's transaction, so the COPY consults no free
// space map (copyfrom.c, TABLE_INSERT_SKIP_FSM) and puts each row on the page it fills or on the
// next, keeping that page in its bulk-insert state: the rows lie in the order they were drawn,
// whatever the server allows a backend to pin. The settings decide only how many empty pages the
// last extension leaves at the end, which the rewrite drops. The truncate drops no window: the
// load fails unless embeddings is empty before it. It also fires embeddings' two TRUNCATE
// triggers, search_coverage_embeddings_truncate, which zeroes the window kinds' coverage counts
// and refreshes each issue's, and meaning_vectors_truncate, which empties meaning_vectors; the
// COPY's own insert triggers count every window again, and meaning_vectors is empty here.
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

// cutReadsCorpus is a corpus newCutReadsCorpus answers: its database, the cut, an hour after its
// newest event, the project that holds the most issues, which each test of it searches, and how
// many issues that project holds.
type cutReadsCorpus struct {
	database *store.Store
	cut      asof.Cut
	project  string
	issues   int
}

// newCutReadsCorpus answers a database of its own that holds the corpus buildCutReadsCorpus builds
// at counts and ties, cloned from a template of that corpus (cutReadsCorpusFilled).
func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, ties bool) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, ties)))
}

// cutReadsCorpusFilled is the template of the corpus buildCutReadsCorpus builds at counts and ties,
// which the first test to ask for it builds (storetest.OpenFilled), so the tests of this file and
// of search_as_of_oracle_test.go that read the same corpus share one build. t is the test that asks
// for it, which fails where its build fails.
func cutReadsCorpusFilled(t *testing.T, counts asOfSyntheticCounts, ties bool) storetest.Filled {
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, ties %t (buildCutReadsCorpus)", counts, ties),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, ties)
			return nil
		},
	}
}

// readCutReadsCorpus is the corpus buildCutReadsCorpus built in database, read back from it: no step
// of the build writes an issue's project, and corpus.events keeps the times the corpus wrote.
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

// buildCutReadsCorpus builds, in database, the corpus the tests of this file and of
// search_as_of_oracle_test.go read: the synthetic corpus (newAsOfSyntheticCorpus) at counts, its
// present tables derived from its event log, and every window of it embedded before the cut, an
// hour after the corpus's newest event, so that no item changed after the cut, under the stand-in
// embedder's identity (fakeEmbedder) and at a cosine of 0.3 to 0.95 with the query's vector
// (loadCutReadsWindows). With ties, forty windows of each meaning kind of the project with the
// most issues take one vector, nearer the query's than any other, before the vector indexes are
// built. The windows are written with the triggers that copy them into meaning_vectors turned off
// and copied there after by the boot's fill (cutReadsMirrorTriggers says why), and each project
// gets its partition. It then fills the keyword table past the cut (fillTextVersionsPast), builds
// the vector indexes again (asOfSyntheticFinish), records the embeddings project_key fill done,
// turns autovacuum off for every table of its database outside the system catalogs, then vacuums
// and analyzes every table so later vacuums cannot change index-only scans' reads.
func buildCutReadsCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, ties bool) {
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
	fillTextVersionsPast(t, database, cut)
	asOfSyntheticFinish(t, database, "128MB", 0)
	recordEmbeddingProjectKeyFill(t, database, true)
	// explainSearchSamples requires two counted runs of one statement, in one transaction, to agree
	// on their plan, so no table's planner inputs may change while a statement is sampled.
	// Autovacuum can change them. A fixture write (cutReadsChangeEvery) whose own vacuum could not
	// mark every page all-visible, because another session held the horizon, is vacuumed again
	// later, during whichever statement is sampled then. The second run then plans with the new
	// relallvisible once the sampling backend reads the invalidation, as a backend does that falls
	// behind the shared invalidation queue other tests' clones fill. So no table of this private
	// database outside the system catalogs, nor its TOAST table, is autovacuumed or autoanalyzed, as
	// storetest's embeddingsStatistics turns them off for embeddings. Each fixture write vacuums and
	// analyzes what it wrote before the next count, and main's statement and the head's are counted
	// under the same inputs.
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
	// The meaning statements also read tables inherited from the template or written while
	// deriving the corpus. Settle their visibility maps after the last write, before counting
	// blocks: a later vacuum can otherwise remove an index-only scan's heap fetches.
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the corpus database: %v", err)
	}
}

// cutReadsMirrorTriggers is the triggers on embeddings that copy a window into meaning_vectors
// (migration 20261212052521) and that buildCutReadsCorpus's writes of its windows fire: the row
// triggers of an insert and of an update of a vector, which run meaning_vectors_sync for each
// window, and the update's statement trigger. meaning_vectors_sync plans its statements again for
// each row it is called for, so with them on the copy of the corpus's windows is most of its build.
// The build turns them off for its writes of the windows and on again after
// (setEmbeddingsTriggers), then copies every window into meaning_vectors by the boot's fill, two
// hundred at a time (fillMeaningVectors), so every write after the build, a test's own, is copied as
// production copies it. The triggers write no row of embeddings, so the windows and every table a
// search at a cut reads are the same with them off.
var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

// searchStatementSent sends GET target as alice and answers the one statement, of those recorded
// from before it, that match holds of (what names such statements in a failure): at the present
// as the pool sends it and at a cut as the store binds it (asof.Bind). The query mode the store
// puts in front of a bound statement's arguments (store's boundArgs) is no argument of the
// statement, and is left out. It fails the test unless the search answers 200, names cut in
// Dispatch-As-Of where cut is not empty and none where it is, and check finds no problem in its
// answer (check answers the problem, or "" for none).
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

// cutReadsMeaningStatement is the one meaning statement the search of GET target at cut sent
// (searchStatementSent). Its callers search every kind, so meaning_message_candidates identifies
// that statement alone. It fails the test unless the search answers undegraded, with results.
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

// cutReadsVersionTables is the version relation counted for the issue meaning arm, by window kind.
// It counts its search_text_versions probe alone, not the primary document's artifacts and
// artifact_versions probes: those depend on the same filtered issue, but are separate reads, not
// additional reads of the issue's version. The ask and message arms' version reads are not counted.
var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

// explainSearch runs statement as EXPLAIN (options, FORMAT JSON) runs times, as
// explainSearchSamples runs it with runs-1 warm-up runs and one counted run, and answers the
// counted run's plan. what names the statement in a failure. A caller that counts shared buffers
// names BUFFERS in options and runs it twice: the first run warms the buffers and the backend's
// caches and takes the statement's locks, and the second counts behind explainSearchSamples'
// fence.
func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

// explainSearchStatement is the name explainSearchSamples prepares the statement it measures
// under, on the connection it holds for one measurement.
const explainSearchStatement = "explain_search_statement"

// explainOneBlockReads is the setting under which explainSearchSamples counts shared buffers: each
// read of a read stream reads one block, so that every block a counted run reads is counted
// (explainSearchSamples says why).
const explainOneBlockReads = "set local io_combine_limit = 1"

// explainSearchSamples runs statement as EXPLAIN (options, FORMAT JSON) in one transaction of its
// own, under the settings of scan (searchScanSettings) with jit off (asOfJITOff says why):
// warmups runs, whose plans it does not decode, then countedRuns counted runs. It answers the
// whole plan of the counted run whose root hit and read the fewest shared buffers, first on a
// tie, and, where options count shared buffers (explainCountsBuffers), the blocks of the catalogs
// each counted run read, in run order, which it also logs. Multiple counted runs must agree on
// their ordered nodes' plan and row work (countSpeedStatement), apart from buffer counts and
// HeapFetches, which depends on the visibility map; so that they are planned from the same
// statistics, the transaction first holds the tables still (explainHoldPlannerInputs). A sole
// counted run needs no node walk. what names the statement in a failure.
//
// It prepares statement in the transaction, under the types Postgres gives its parameters, on a
// connection it holds for the measurement, writes each argument as a literal of its type
// (statementLiterals), and sends every run as an EXPLAIN EXECUTE of the prepared statement, all
// of them in one simple-protocol message; the settings and the hold go before it as commands of
// their own. force_custom_plan plans each run from the arguments' values, as an EXPLAIN of the
// statement's text with its arguments bound plans it, however many runs there are. A prepared
// statement belongs to the connection and outlives a rollback, so it is deallocated on the same
// connection after the rollback, a failed measurement's too: pgx's Deallocate sends a protocol
// Close, which drops a statement PREPARE made and is no error where none was made.
//
// Where options count shared buffers, the message fences the counted runs from a reset of the
// backend's caches. Postgres keeps one queue of 4,096 catalog-change messages for every database
// on the server and resets a backend that falls that far behind it (SICleanupQueue, sinvaladt.c).
// The backend takes the reset at its next AcceptInvalidationMessages (ReceiveSharedInvalidMessages,
// sinval.c): it drops its catalog caches and builds again, at once, every relcache entry the
// statement holds open (RelationCacheInvalidate, relcache.c). EXPLAIN counts the catalog reads of
// that rebuild, and of each cache miss after it, in whichever plan node runs then: 3 blocks in a
// Sort's own count (its sort-support lookup, tuplesort_begin_heap), hundreds in a node that
// detoasts. A backend accepts invalidations when it reads from the client with a catch-up signal
// pending (ProcessClientReadInterrupt, postgres.c), which it does not do inside one message; at
// the parse of a statement that names a relation (relation_openrv_extended, relation.c), which the
// message's reads of the catalog blocks do not do but EXPLAIN EXECUTE does whenever the statement
// calls an SQL function whose body is stored as text and names a table: the planner parses the body
// each time it plans the statement, when it tries to inline the call (inline_function, clauses.c),
// and the executor parses it again whenever its cached plan of the function is invalidated
// (functions.c), which is why session_clause_visible and session_content_visible, which the
// search statements call, have stored bodies (migration 20261212064519); and at each lock the
// transaction does not already hold (LockRelationOid, lmgr.c). The warm-up takes the locks of the
// statement's plan, held to the end of the transaction, but a detoast opens a TOAST table and its
// index and closes both, giving the locks back (toast_fetch_datum, detoast.c;
// heap_fetch_toast_slice, heaptoast.c), so each detoast takes them again, and LOCK TABLE refuses a
// TOAST relation (RangeVarCallbackForLockTable, lockcmds.c). So the message first reads each
// TOAST table of the database through its index (explainFence): the parser locks each TOAST table
// and the planner each of its indexes, both to the end of the transaction, so a detoast in a
// counted run takes no lock. The message then answers each of those relations the backend holds
// no lock on, and the measurement fails naming them before it reads a count; that read names
// relations, so it comes before the warm-up, never between it and the last counted run. The
// message reads the blocks the transaction has read from the catalogs once before the warm-up,
// so that what such a read looks up is in the backend's caches, then before the first counted run
// and after each, a read that reads no block itself: the blocks a counted run read from the
// catalogs are the difference of the reads on either side of it, and while the fence keeps a
// detoast from taking a reset, a run that parses such an SQL function's body can still take one,
// which those reads show. The fence does not cover a reset taken during the warm-up, which takes
// the statement's locks for the first time: the first counted run, and sometimes the second, then
// reads back the catalog entries that reset dropped, mostly in its planning but a few blocks in its
// plan, and those reads show that too.
//
// Where options count shared buffers, every read of a read stream in the transaction is also one
// block (explainOneBlockReads), so that each block a counted run reads is counted. A sequential or
// bitmap heap scan reads its table through a read stream, which joins up to io_combine_limit
// neighbouring blocks into one read (read_stream.c). Each block such a read takes is pinned at
// once, and counted at once if it is a hit; a miss is counted when its read starts. Under an
// io_method other than sync, as the tests' servers run, a read that finds another backend reading
// one of its blocks stops short of that block (AsyncReadBuffers, bufmgr.c), and hands it and the
// blocks after it, still pinned, to the next read. When that other backend has made the block
// valid by then, the next read takes it as a hit without counting it, in neither the plan node's
// hits nor its reads (StartReadBuffersImpl, bufmgr.c, at PostgreSQL 18.7 and at master). So a
// scan can count fewer blocks than it read when another backend reads the same blocks of the same
// table from outside shared buffers at the same moment: on the tests' shared server, a search of
// the same database that runs beside the measurement, while other tests push its pages out of the
// 128 MB of shared buffers. The walk of a meaning arm is such a scan, a bitmap heap scan of
// embeddings, and two readings of one statement then differed there by a few blocks (INFRA-8556).
// With io_combine_limit at 1 every read is one block, which no read stops short of and none hands
// on: each block is counted when it is pinned or when its read starts, or, if another backend read
// it first, when this read finds it valid (AsyncReadBuffers). A scan that runs to its end, as each
// walk does into its sort, pins the same blocks as before, and the planner does not read the
// setting.
func explainSearchSamples(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int) (json.RawMessage, []int64) {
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
	if countedRuns > 1 {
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
	// Each answer the measurement reads is found by its place in the message: the lock check's,
	// each counted run's, and, in a fenced message, each read of the catalog blocks around the
	// counted runs, one before the first and one after each, so that run k read reads[k+1] less
	// reads[k].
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

// explainCountsBuffers is whether options, the EXPLAIN options a caller of explainSearchSamples
// names, ask for shared buffer counts: whether one of them is BUFFERS, other than BUFFERS OFF,
// FALSE or 0. A caller that leaves BUFFERS out reads a plan or a row count, which no reset moves,
// though EXPLAIN ANALYZE on PostgreSQL 18 reports buffers unasked.
func explainCountsBuffers(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if words := strings.Fields(strings.ToLower(option)); len(words) > 0 && words[0] == "buffers" {
			return len(words) == 1 || !slices.Contains([]string{"off", "false", "0"}, words[1])
		}
	}
	return false
}

// explainFence is the statements the message of explainSearchSamples sends around counted runs
// that count shared buffers: lock reads every TOAST table of the database's own tables through its
// index, so the transaction holds AccessShareLock on each and on each of its indexes to its end;
// check answers each of those relations this backend holds no granted AccessShareLock on; and
// catalogBlocks answers the blocks the transaction has read so far from every catalog relation,
// whose OIDs it takes as an array literal, so that it names no relation.
type explainFence struct {
	lock, check, catalogBlocks string
}

// explainOwnTables is the pg_class c filter for the database's own tables, none of them temporary.
const explainOwnTables = `c.relkind = 'r' and c.relpersistence <> 't'
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)`

// newExplainFence writes explainFence's statements from what tx reads of the catalog: the TOAST
// table of each of the database's own tables (explainOwnTables: none in pg_catalog,
// information_schema or pg_toast, nor a temporary table, whose TOAST table only its own session
// reads), every index of each, and the OIDs of the catalog relations, every pg_class row below
// 16384, the first OID of an object made after initdb: the catalogs with their indexes and TOAST
// tables, and initdb's few other relations, such as information_schema's, which no counted run
// reads.
//
// It reads first whether the role may name a TOAST table, which takes USAGE on schema pg_toast
// (has_schema_privilege), and where it may not it fails the test with a message of its own, before
// lock could fail on the name with `permission denied for schema pg_toast` (SQLSTATE 42501).
// legion-testpg's start grants the pods' test role that USAGE in template1, which storetest's
// databases are made from; CI's login is a superuser. Reading a TOAST table also takes owning its
// table, which the role does for every table its migrations make. It fails where the database
// holds no TOAST table, since lock would then lock nothing.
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

// explainMessageValue is the one value of result, a statement's answer in the message
// explainSearchSamples sends, failing the test unless the answer is one row of one value.
func explainMessageValue(t *testing.T, result *pgconn.Result, what string) []byte {
	t.Helper()
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatalf("a statement of the message the %s is explained in answered %d rows, want one row of one value", what, len(result.Rows))
	}
	return result.Rows[0][0]
}

// explainCatalogBlocks is the blocks of the catalogs the transaction has read so far, as result,
// the answer of explainFence's catalogBlocks in the message of explainSearchSamples, gives them.
func explainCatalogBlocks(t *testing.T, result *pgconn.Result, what string) int64 {
	t.Helper()
	blocks, err := strconv.ParseInt(string(explainMessageValue(t, result, what)), 10, 64)
	if err != nil {
		t.Fatalf("read the blocks of the catalogs around a counted run of the %s: %v", what, err)
	}
	return blocks
}

// explainHoldPlannerInputs takes SHARE UPDATE EXCLUSIVE, in tx and until it ends, on every table
// of the database's own schemas that tx's role may update, so that no VACUUM or ANALYZE changes
// what the planner reads between the runs explainSearchSamples compares.
//
// Each EXPLAIN plans its statement again, from the table's pg_class row and statistics as the
// backend holds them: an index-only scan is costed by the share of the table's pages a VACUUM
// last found all-visible (relallvisible, estimate_rel_size, plancat.c), and every other path by
// the row counts and statistics an ANALYZE last wrote. An autovacuum worker that vacuums or
// analyzes a table of the statement while the runs go on changes those inputs, and the next run
// can take another plan (a sequential scan of search_text_versions becomes an index-only scan of
// its search_text_versions_item_start once its pages are all-visible), which the agreement check
// then fails. Autovacuum takes SHARE UPDATE EXCLUSIVE on the table it works on, and an
// autovacuum that is not for wraparound skips a table it cannot lock at once (VACOPT_SKIP_LOCKED,
// table_recheck_autovac, autovacuum.c), where one for wraparound waits for the lock as a VACUUM,
// ANALYZE or CREATE INDEX of another session does, until tx ends. Rows are read and
// written as before, since ROW EXCLUSIVE does not conflict with the lock. The locks come before
// the first run, and taking each reads the invalidation messages already sent, so a VACUUM that
// ended just before is read by every run alike. A table that the role may not update stays
// unlocked: LOCK refuses it, and it is no table of the Dispatch schema the statements read. The
// lock leaves what is measured as each caller prepared it, its own VACUUM or ANALYZE included.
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

// planWorkDifferences names each node at which two counted runs' plan or row work differ, by its
// place in the walk, with every field of both nodes in Go syntax: Node.String names only the scan,
// which hides the loops, rows, conditions and removed-row counts the comparison also reads.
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

// cutReadsArmBlocks runs statement as EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) under
// the meaning scan's settings in one transaction: one warm-up run and two counted runs
// (explainSearchSamples), behind the fence explainSearchSamples puts around counted runs that
// count shared buffers. The fence makes the transaction hold a lock on each TOAST table and its
// index to its end, so a detoast in a counted run takes no fresh lock, which would let a reset of
// the backend's catalog caches land in that run. The counted runs also read each block of a read
// stream on its own (explainOneBlockReads), so that a walk's bitmap heap scan counts each block it
// reads even where another backend reads the same blocks at the same moment. It answers each
// meaning arm by its window kind (meaningArms), with every field and the reads by scan taken from
// the one counted run whose root read the fewest shared buffers, first on a tie, and with the
// blocks of the catalogs each counted run read (cutReadsArm.catalogReads): anything but zeros
// there means a reset reached a counted run all the same, as one still can where a run parses an
// SQL function's text body (explainSearchSamples says where). The second counted run is there for
// the check that both runs agree on their plan and row work. Nothing here reads a node's time, so
// the runs leave out EXPLAIN's clock reads around each row of each node (TIMING OFF): ANALYZE
// still counts each node's rows, loops and buffers, the figures every caller reads.
//
// An arm's walk is its reads of meaning_vectors' partitions, each subtree counted once, its read of
// the windows of no project's scan of embeddings (<arm>_none), and at a cut its exact read's scan
// of embeddings, which reads the windows of the projects it reads exactly in place of their copies
// (cutReadsExactTests). The windows it checked are the windows its test of a window ran on: the
// runs of its probes of a copy's source row in embeddings by the row's kind and id, one for each
// copy its walk, count or exact read hands up to its test; the runs of its exact read's test of
// each window it reads from embeddings, which stops at the read's limit; and the windows its read
// of the windows of no project handed up. windowsFound is whether the arm holds a probe or an
// exact read's test at all, which a reader of the windows checked requires (cutReadsArmOf): an arm
// with neither counts no window, rather than a default that stands for none. An arm's issue reads
// are the loops of its scans of the issues table whose alias is not present_issue's: the issues
// shadow's, which the ask and message arms read after their walks for each distinct issue that
// changed after the cut (searchAsOfKeptIssues), and the status at the cut
// (searchAsOfIssueStatus), which a search that narrows by no status does not run. Every present
// read of an issue is aliased present_issue: the issue arm's test, each project filter
// (searchAsOfIssueProject, searchAsOfProjectIssues), the read of the kept windows' issues and the
// ask and message arms' test that a window's issue exists at the cut (asof.IssueAtCut). A node
// that never ran has no loops, and so counts none. The issue arm's version reads are the loops of
// physical scans of cutReadsVersionTables' relation (tree.physicalScanOf): a bitmap heap scan and
// its index children count once. It counts its version lateral's search_text_versions scans;
// its primary-document probes are not reads of its own version and do not count. Arms absent
// from cutReadsVersionTables count no version reads.
func cutReadsArmBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	const warmups, countedRuns = 1, 2
	plan, catalogReads := explainSearchSamples(t, database, statement, searchMeaningScan, "analyze, buffers, timing off", "meaning statement", warmups, countedRuns)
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

// cutReadsArmFigures is what nodes, one meaning arm's of tree, of window kind kind, read
// (cutReadsArmBlocks says how each figure is taken).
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
	// Sum scan subtrees once: a correlated second read is already in its parent scan's
	// buffers, and a bitmap heap scan includes its index children.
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

// cutReadsSourceProbe answers whether node is a probe of a copy's source row: an index scan of
// embeddings whose condition binds the window's kind and id, its primary key.
func cutReadsSourceProbe(node explaintest.Node) bool {
	return node.Type == "Index Scan" && strings.Contains(node.IndexCond, "kind =") && strings.Contains(node.IndexCond, "id =")
}

// cutReadsExactTests finds, among nodes, the arm's nodes of tree, each test of a window an exact
// read of embeddings at a cut runs (searchMeaningVectorArmAt), by the plan's shape: a nested loop
// whose inner side is a subquery scan, the lateral the test is written as, and whose outer side
// reads embeddings by a scan that probes no copy's source row (cutReadsSourceProbe), outside any
// subplan of that side, and reads no partition of meaning_vectors, as a walk's outer side does.
// The read sorts its rows by distance and the test runs on each in turn until the read's limit is
// met, so the inner side's loops are the windows the test ran on, never the rows the scan handed
// up. It answers those scans of embeddings, each physical scan once (tree.physicalScanOf), and the
// tests. A nested loop under the read of the windows of no project (none) is not an exact read's.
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

// cutReadsRowFilterSteps finds, among nodes, the arm's nodes of tree, each step at which a window's
// test reads the window's issue at the cut with its row filters: a nested loop whose outer side
// scans a CTE whose own plan, outside any subplan of it, reads the issue's present row (the issues
// table aliased present_issue), the read whose where holds the arm's project, access, status,
// author and updated_since tests (searchAsOfIssueThen's issue_row), alone or through a subquery
// scan of it. The nested loop runs its inner side once for each row that leaves those filters, so
// it answers those inner sides, whose loops count the rows exactly where a row count is an average.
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

// cutReadsArmOf is the arm of kind in arms, failing the test unless the arm holds a probe of a
// copy's source row or an exact read's test of a window (cutReadsArm.windowsFound), and its
// blocks, walk blocks and windows checked are nonzero.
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

// cutReadsByScan is the buffers each kind of node of nodes, a subtree of tree, read itself: its
// buffers less its children's, summed over every node of that type and relation or index, with
// how often those nodes ran, one line each, the most first.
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
