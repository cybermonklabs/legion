package api

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The words of the walk-twin fixtures. walkTwinQuery is no word of any row, so a full search of
// it answers the meaning list alone and the related-item check picks no term; walkTwinMarker is
// in the text of every row the reader may not read.
const (
	walkTwinQuery      = "zenithprobe"
	walkTwinMarker     = "concealed"
	walkTwinReader     = "bob"
	walkTwinCheckTitle = "Zenithprobe quillon"
	walkTwinCheckText  = "Zenithprobe quillon."
	// walkTwinItems is how many readable items of each kind HOME holds, and how many hidden
	// answered questions and messages the fixture adds to PRIV: several times the tuples a lowered
	// walk reads (walkTwinLowered), so a walk at those settings reads part of a partition.
	walkTwinItems = 120
	// walkTwinHiddenPassing is how many hidden issues, documents and comments the fixture adds to
	// PRIV: two more than the documents or comments HOME and SIDE hold together, so PRIV alone holds
	// more rows that pass each filter of a count pass, its issues among them for status, than every
	// project of the twin.
	walkTwinHiddenPassing = 2*walkTwinItems + 2
)

const walkTwinSharedGraph = ""

func buildWalkTwinSharedGraph(t testing.TB, database *store.Store) {
	t.Helper()
	if walkTwinSharedGraph == "" {
		return
	}
	kind := meaningGraphKind(walkTwinSharedGraph)
	table := pgx.Identifier{"public", "walk_twin_shared_vectors"}.Sanitize()
	seedExec(t, database, "the unpartitioned single-kind fixture relation", `create table `+table+`
		(like public.meaning_vectors including defaults including generated including storage,
		 check (kind = `+store.QuoteLiteral(kind.VectorKind)+`))`)
	seedExec(t, database, "readable vectors before the graph's file copy", `insert into `+table+`
		(project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat)
		select project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat
		from public.meaning_vectors where kind = $1 and project_key <> 'PRIV'`, kind.VectorKind)
	index := pgx.Identifier{"walk_twin_shared_" + kind.Key + "_hnsw"}.Sanitize()
	predicate := ""
	if kind.Predicate != "" {
		predicate = " where " + kind.Predicate
	}
	seedExec(t, database, "one cross-project graph of the targeted kind", `create index `+index+` on `+table+
		` using hnsw (`+kind.Column+` `+kind.OpClass+`) with (m = 16, ef_construction = 64)`+predicate)
	seedExec(t, database, "analyze the readable shared graph", `analyze `+table)
	seedExec(t, database, "the shared graph's readable template identity", `
		create table public.walk_twin_shared_origin as
		select current_database() as template_database, pg_relation_filenode('public.walk_twin_shared_vectors'::regclass) as table_file,
			pg_relation_filenode(indexrelid) as index_file, pg_get_indexdef(indexrelid) as definition,
			(select md5(coalesce(string_agg(row(v.*)::text, E'\n' order by project_key, kind, id), ''))
				from public.walk_twin_shared_vectors v) as readable_digest
		from pg_index where indrelid = 'public.walk_twin_shared_vectors'::regclass`)
}

func appendWalkTwinSharedHidden(t testing.TB, database *store.Store) {
	t.Helper()
	if walkTwinSharedGraph == "" {
		return
	}
	kind := meaningGraphKind(walkTwinSharedGraph)
	seedExec(t, database, "hidden vectors appended only after the readable graph was copied", `
		insert into public.walk_twin_shared_vectors
			(project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat)
		select project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat
		from public.meaning_vectors where kind = $1 and project_key = 'PRIV'`, kind.VectorKind)
	seedExec(t, database, "analyze the shared graph with hidden vectors", `analyze public.walk_twin_shared_vectors`)
}

func walkTwinSharedSource(t testing.TB) func(string) string {
	t.Helper()
	if walkTwinSharedGraph == "" || walkTwinInlineArm != "" {
		return nil
	}
	kind := meaningGraphKind(walkTwinSharedGraph)
	return func(statement string) string {
		if !strings.HasPrefix(statement, "/* meaning walk "+kind.Key+" ") {
			return statement
		}
		const source = "from meaning_vectors v"
		if count := strings.Count(statement, source); count != 1 {
			t.Fatalf("the %s walk holds its vector source %d times, want 1", kind.Key, count)
		}
		return strings.Replace(statement, source, "from public.walk_twin_shared_vectors v", 1)
	}
}

const walkTwinInlineArm = ""

var walkTwinInlineMu sync.Mutex

func installWalkTwinInlineControl(t testing.TB) func() {
	t.Helper()
	if walkTwinInlineArm == "" {
		return func() {}
	}
	walkTwinInlineMu.Lock()
	scoped, joined, other := relatedMeaningScopedBeforeFillStatement, relatedMeaningJoinedBeforeFillStatement, relatedOtherProjectsBeforeFillSQL
	settings := searchMeaningScan
	var restored sync.Once
	restore := func() {
		restored.Do(func() {
			relatedMeaningScopedBeforeFillStatement, relatedMeaningJoinedBeforeFillStatement, relatedOtherProjectsBeforeFillSQL = scoped, joined, other
			searchMeaningScan = settings
			walkTwinInlineMu.Unlock()
		})
	}
	t.Cleanup(restore)
	arm := relatedOtherProjectsArm
	switch walkTwinInlineArm {
	case "issue":
		arm = meaningVectorIssueArm
	case "ask":
		arm = meaningVectorAskArm
	case "message":
		arm = meaningVectorMessageArm
	case "other_project":
	default:
		t.Fatalf("unknown inline graph control %q", walkTwinInlineArm)
	}
	if walkTwinSharedGraph != arm.graph.Key {
		t.Fatal("the inline graph control and shared graph target differ")
	}
	searchMeaningScan = append(slices.Clone(settings),
		`set local hnsw.ef_search = 1`,
		`set local hnsw.iterative_scan = off`,
		`set local enable_sort = off`)
	rewrite := func(statement string, seen int, parameters meaningVectorParams) string {
		start := strings.Index(statement, arm.name+"_exact as materialized (")
		if start < 0 {
			t.Fatal("the inline graph control found no exact arm")
		}
		copiesStart := strings.Index(statement[start:], "\n    from (")
		if copiesStart < 0 {
			t.Fatal("the inline graph control found no exact source")
		}
		copiesStart += start + len("\n    from (")
		copiesEnd := strings.Index(statement[copiesStart:], "\n           order by distance) v")
		if copiesEnd < 0 {
			t.Fatal("the inline graph control found no exact source end")
		}
		copiesEnd += copiesStart
		exact := parameters.exact(meaningVectorAskArm)
		if walkTwinInlineArm != "other_project" {
			exact = parameters.exact(arm)
		}
		projects := searchParam(exact) + "::text[]"
		walk := arm.name + `_inline_walk as materialized (
  select v.project_key, v.kind, v.id, v.owner_id, v.model
    from public.walk_twin_shared_vectors v` + arm.reads + meaningVectorSourceRead(arm.kind, "$11", "") + `
    cross join lateral public.meaning_vectors_owner('` + arm.kind + `', v.id) o
    join lateral (select s.project_key from embeddings s where s.kind = v.kind and s.id = v.id limit 1) labels on true, q
   where v.project_key = any(` + projects + `) and v.kind = '` + arm.kind + `' and v.model = $11
     and (labels.project_key = any(` + projects + `) or labels.project_key is null)
     and o.project_key = v.project_key and o.owner_id = v.owner_id
     and ` + arm.live(searchParam(seen)) + `
     and ` + arm.readable + arm.filters(searchSince) + `
   order by ` + arm.walkOrder("subvector($9::vector, 1, 1024)::halfvec(1024)") + `
   ` + searchWindowLimit + `
),
`
		copies := `select w.project_key, w.kind, w.id, w.owner_id, w.model, (s.embedding <=> $9::vector) + 0 as distance
            from ` + arm.name + `_inline_walk w
            join lateral (select s.embedding from embeddings s
                           where s.kind = w.kind and s.id = w.id and s.model = $11 and s.embedding is not null
                             and ` + meaningVectorTestNeutral("s.embedded_hash = s.content_hash") + `
                           limit 1) s on true`
		return statement[:start] + walk + statement[start:copiesStart] + copies + statement[copiesEnd:]
	}
	if walkTwinInlineArm == "other_project" {
		relatedOtherProjectsBeforeFillSQL = rewrite(other, 12, meaningVectorParams{first: 1, arms: searchMeaningVectorArms})
		return restore
	}
	for _, statement := range []*relatedStatement{&relatedMeaningScopedBeforeFillStatement, &relatedMeaningJoinedBeforeFillStatement} {
		statement.plain = rewrite(statement.plain, relatedMeaningSeen, relatedMeaningVectors(relatedMeaningSeen))
		statement.excluding = rewrite(statement.excluding, relatedMeaningExcludingSeen, relatedMeaningVectors(relatedMeaningExcludingSeen))
	}
	return restore
}

func walkTwinVector(text string) []float32 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(text))
	sum := hash.Sum64()
	axis := 2 + int(sum%1000)
	lower := strings.ToLower(text)
	similarity := 0.40 + float64((sum>>16)%400)/1000
	if number := walkTwinNumber.FindString(text); number != "" {
		n, _ := strconv.Atoi(number)
		if n > 0 && n <= 20 && !strings.Contains(lower, walkTwinMarker) {
			// Decoys lead by prefix but lose by full vector; hidden rows still lead both.
			similarity = 0.60 + float64(n)/1000
			return walkTwinDecoy(similarity, axis, 1500+int(sum%30))
		}
		similarity = 0.40 + 0.003*float64(n%walkTwinItems)
	}
	if strings.Contains(lower, walkTwinMarker) {
		similarity = 0.85 + float64((sum>>16)%100)/1000
	}
	return angledVector(similarity, axis)
}

func walkTwinDecoy(similarity float64, prefixAxis, tailAxis int) []float32 {
	vector := make([]float32, embed.Dimension)
	vector[0], vector[prefixAxis] = float32(similarity), 0.4
	vector[tailAxis] = float32(math.Sqrt(1 - similarity*similarity - 0.16))
	return vector
}

// walkTwinNumber matches the number of a numbered walk-twin text.
var walkTwinNumber = regexp.MustCompile(`\d+`)

// walkTwinEmbedder embeds every query as queryVector and every document text by walkTwinVector. It
// holds no state, so the servers of a fixture, of its twin and of the base they copy embed alike.
type walkTwinEmbedder struct{}

func (walkTwinEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		if inputType == embed.InputQuery {
			out[index] = queryVector()
			continue
		}
		out[index] = walkTwinVector(text)
	}
	return out, nil
}

func (walkTwinEmbedder) Identity() string     { return embed.BedrockModel }
func (walkTwinEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

// walkTwinServerOptions is a server of a walk-twin database: hiddenRowsServerOptions with
// walkTwinEmbedder, the tracer that records its statements, and the arms on
// (DISPATCH_MEANING_VECTOR_ARMS: a residency), so its searches and its related-item checks run
// their meaning queues.
func walkTwinServerOptions(t testing.TB, database *store.Store, tracer pgx.QueryTracer) testServerOptions {
	t.Helper()
	options := hiddenRowsServerOptions(t, database)
	options.embedder, options.tracer = walkTwinEmbedder{}, tracer
	options.meaningVectors = NewMeaningVectorResidency()
	// The fixture's partitions hold tens of copies of a kind, so every slice of more than one copy
	// walks its graph, whatever its kind's crossover.
	options.meaningVectorExactWindows = 1
	return options
}

// walkTwinBaseFilled is the template every walk-twin fixture and its twin copy, so the two start
// from one database file with the same HNSW graphs: HOME, which the reader reads, holds
// walkTwinItems issues, asks, messages, documents and comments; SIDE, which the reader reads,
// walkTwinItems answered questions, the cross-project leg's offers to a check of HOME, and as many
// issues, messages, documents and comments, so a search of HOME and SIDE walks two slices of each
// kind; PRIV, private to alice, its host issue alone. Every window is embedded, every project has
// its partition of meaning_vectors with its graphs built, and the embeddings project_key fill reads
// done.
func walkTwinBaseFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, walkTwinBaseUsers)
	return storetest.Filled{
		Key: "five readable kinds with prefix-near decoys for the walk-twin fixture and its twin",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := walkTwinServerOptions(t, database, nil)
			options.searchItemsWorkerRuns = false
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer func() {
				stop()
				served.readWorkers.Wait()
			}()
			writeWalkTwinBase(t, handler, database, deps, served)
			t.Logf("wrote the walk-twin template in %v", time.Since(started).Round(time.Millisecond))
			return nil
		},
	}
}

func writeWalkTwinBase(t testing.TB, handler http.Handler, database *store.Store, deps Deps, served *server) {
	t.Helper()
	ctx := context.Background()
	home := createInteractionIssue(t, handler, "HOME", "Home thread", "").Key
	for n := range walkTwinItems {
		createSearchIssue(t, handler, "HOME", fmt.Sprintf("Meridian ledger %d", n+1), "")
		createSearchAsk(t, handler, home, fmt.Sprintf("Is meridian gauge %d steady?", n+1), "Yes", "No")
		createIssueMessage(t, handler, home, map[string]any{"body": fmt.Sprintf("Meridian log entry %d.", n+1)}, "alice")
	}
	side := createInteractionIssue(t, handler, "SIDE", "Side thread", "").Key
	for n := range walkTwinItems {
		ask := createSearchAsk(t, handler, side, fmt.Sprintf("Where is meridian valve %d kept?", n+1), "North", "South")
		answerSearchAsk(t, handler, ask, map[string]any{"text": fmt.Sprintf("Valve %d is in the north shed.", n+1)})
		createSearchIssue(t, handler, "SIDE", fmt.Sprintf("Meridian beacon %d", n+1), "")
		createIssueMessage(t, handler, side, map[string]any{"body": fmt.Sprintf("Meridian side note %d.", n+1)}, "alice")
	}
	for _, issue := range []string{home, side} {
		for n := range walkTwinItems {
			uploadIssueDocument(t, handler, issue, fmt.Sprintf("chart-%d.md", n+1), fmt.Sprintf("# Meridian chart %d\n\nMeridian chart %d of the survey.\n", n+1, n+1))
			asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": fmt.Sprintf("Meridian remark %d.", n+1)}, "alice")
		}
	}
	createInteractionIssue(t, handler, "PRIV", "Private thread", "")
	makeProjectPrivate(t, database, deps, "PRIV")
	seedMember(t, database, deps, walkTwinReader, "full", "")
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, deps)
	processAllPending(t, database, walkTwinEmbedder{})
	drainSearchItems(t, ctx, database)
	recordEmbeddingProjectKeyFill(t, database, true)
	buildWalkTwinGraphs(t, database, "HOME", "SIDE", "PRIV")
	buildWalkTwinSharedGraph(t, database)
}

// buildWalkTwinGraphs gives each project its partition of meaning_vectors, builds the partitions'
// graphs, as the boot's passes do once the vector fill is done, and records each graph read into
// shared buffers (markMeaningVectorGraphsResident), and fails t unless each of projects has a
// valid graph of every kind.
func buildWalkTwinGraphs(t testing.TB, database *store.Store, projects ...string) {
	t.Helper()
	ctx := context.Background()
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	seedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the partitions' graphs: %v", err)
	}
	for _, project := range projects {
		for _, kind := range store.MeaningGraphKinds {
			var valid bool
			if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
				where indexrelid = to_regclass('public.' || public.meaning_vectors_partition_name($1) || $2)), false)`,
				project, store.MeaningGraphName("", kind.Key)).Scan(&valid); err != nil || !valid {
				t.Fatalf("%s's partition holds no valid %s graph: valid=%t error=%v", project, kind.Key, valid, err)
			}
		}
	}
	seedExec(t, database, "analyze the fixture", `analyze`)
	markMeaningVectorGraphsResident(t, database)
}

// markMeaningVectorGraphsResident records every graph of every partition of database as a prewarm
// pass records the graphs it read into shared buffers, in an epoch of the server's current start,
// so a search's reach may walk them (store.ReadMeaningReach). It runs after the graphs are built: a
// rebuild or REINDEX after it gives a graph files the record does not name, and the reach then
// reads that graph cold.
func markMeaningVectorGraphsResident(t testing.TB, database *store.Store) {
	t.Helper()
	suffixes := make([]string, len(store.MeaningGraphKinds))
	for index, kind := range store.MeaningGraphKinds {
		suffixes[index] = store.MeaningGraphName("", kind.Key)
	}
	// One record of the current files: a call after an earlier one replaces its record.
	seedExec(t, database, "no earlier residency record", `delete from public.meaning_vectors_residency`)
	seedExec(t, database, "no earlier residency epoch", `delete from public.meaning_vectors_residency_epochs`)
	seedExec(t, database, "a residency epoch of the server's start", `insert into public.meaning_vectors_residency_epochs (singleton, epoch, server_started)
		values (true, gen_random_uuid(), pg_postmaster_start_time())`)
	seedExec(t, database, "each graph resident", `insert into public.meaning_vectors_residency
		(graph_oid, graph_filenode, partition_oid, partition_filenode, epoch, read_at)
		select x.oid, pg_relation_filenode(x.oid), c.oid, pg_relation_filenode(c.oid), e.epoch, now()
		  from pg_inherits h
		  join pg_class c on c.oid = h.inhrelid
		  cross join unnest($1::text[]) s(suffix)
		  join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix
		  cross join (select epoch from public.meaning_vectors_residency_epochs) e
		 where h.inhparent = 'public.meaning_vectors'::regclass`, suffixes)
}

type walkTwinWorld struct {
	side       string
	database   *store.Store
	deps       Deps
	served     *server
	production http.Handler
	lowered    http.Handler
	exact      http.Handler
	unmerged   http.Handler
	cut        asof.Cut
	// hidden is each item the fixture wrote that its readers may not read, as "<kind> <id>".
	hidden []string
}

// walkTwinCarol is a restricted member named on HOME's access list alone, by the email a person is
// named by there, the reader of one project the walk-twin checks compare beside bob.
const walkTwinCarol = "carol@example.com"

// walkTwinWalkDepth and walkTwinMergeDepth are each kind's L and D in the walk-twin checks: a walk
// hands up 15 rows, and a search of HOME and SIDE keeps 20 of their 30, so the merge cuts.
const (
	walkTwinWalkDepth  = 15
	walkTwinMergeDepth = 20
)

// walkTwinWalkLowered are the settings queued in each walk's batch on the lowered server: a graph
// search that keeps one candidate and reads up to 20 tuples of a partition, set back after the walk
// to production's (searchMeaningScan's hnsw.ef_search, and pgvector's default hnsw.max_scan_tuples).
var walkTwinWalkLowered = []meaningSetting{{"hnsw.ef_search", "1", "400"}, {"hnsw.max_scan_tuples", "20", "20000"}}

// walkTwinTuning is each kind's L and D on a walk-twin world's production and lowered servers.
func walkTwinTuning(kind store.MeaningGraphKind) store.MeaningGraphKind {
	kind.L, kind.D, kind.OneProjectDepth = walkTwinWalkDepth, walkTwinMergeDepth, walkTwinWalkDepth
	return kind
}

func newWalkTwinWorld(t *testing.T, side string, filled storetest.Filled) *walkTwinWorld {
	t.Helper()
	w := walkTwinWorldOn(t, side, storetest.OpenFilled(t, filled))
	seedMember(t, w.database, w.deps, walkTwinCarol, "restricted", "HOME")
	return w
}

// walkTwinWorldOn is a walk-twin world of database, a clone of a walk-twin template, with its four
// servers.
func walkTwinWorldOn(t *testing.T, side string, database *store.Store) *walkTwinWorld {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	// The residency record is in unlogged tables, which a copy of the template starts empty, so each
	// copy records its own graphs, which the copy keeps under the template's files.
	markMeaningVectorGraphsResident(t, database)
	return walkTwinServersOn(t, side, database)
}

func walkTwinServersOn(t *testing.T, side string, database *store.Store) *walkTwinWorld {
	t.Helper()
	exactOptions := walkTwinServerOptions(t, database, nil)
	exactOptions.meaningVectorExactWindows = 1 << 30
	production, _, deps, served := newRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
	lowered, _, _, loweredServer := newRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
	exact, _, _, _ := newRegisteredTestServer(t, exactOptions)
	unmerged, _, _, unmergedServer := newRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
	served.meaningGraphTuning, loweredServer.meaningGraphTuning = walkTwinTuning, walkTwinTuning
	loweredServer.meaningWalkSettings, unmergedServer.meaningWalkSettings = walkTwinWalkLowered, walkTwinWalkLowered
	unmergedServer.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind = walkTwinTuning(kind)
		kind.D = 2 * walkTwinWalkDepth
		return kind
	}
	for _, served := range []*server{served, loweredServer, unmergedServer} {
		served.meaningItemRewrite = walkTwinSharedSource(t)
	}
	return &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: production, lowered: lowered, exact: exact, unmerged: unmerged}
}

// beside is w's database, cut and hidden items behind four servers of its own, for a subtest that
// reads them beside others: a search beside another on one server could find that server's one
// extended-budget place or its meaning slots held (meaningSlots) and answer marked degraded.
func (w *walkTwinWorld) beside(t *testing.T) *walkTwinWorld {
	t.Helper()
	own := walkTwinServersOn(t, w.side, w.database)
	own.cut, own.hidden = w.cut, w.hidden
	return own
}

// newWalkTwinFixture is a walk-twin world of a clone of the hidden-rows template, whose hidden are
// the items that template's Fill wrote.
func newWalkTwinFixture(t *testing.T) *walkTwinWorld {
	t.Helper()
	w := walkTwinWorldOn(t, "fixture", storetest.OpenFilled(t, walkTwinHiddenFilled(t, walkTwinBaseFilled(t))))
	w.hidden = *walkTwinHiddenItems.Load()
	var copies string
	if err := w.database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(project_key || ' ' || kind, n), '{}')::text
		from (select project_key, kind, count(*) as n from public.meaning_vectors group by 1, 2) c`).Scan(&copies); err != nil {
		t.Fatalf("count the fixture's copies: %v", err)
	}
	t.Logf("the fixture's copies by project and kind: %s", copies)
	return w
}

// newWalkTwinPair is a fixture and its twin, the twin settled after carol's listing as the
// fixture's template was after hers.
func newWalkTwinPair(t *testing.T) (fixture, twin *walkTwinWorld) {
	t.Helper()
	fixture, twin = newWalkTwinFixture(t), newWalkTwinWorld(t, "twin", walkTwinBaseFilled(t))
	twin.settle(t)
	return fixture, twin
}

func (w *walkTwinWorld) handler(lowered bool) http.Handler {
	if lowered {
		return w.lowered
	}
	return w.production
}

func (w *walkTwinWorld) settle(t *testing.T) {
	t.Helper()
	settleWalkTwin(t, w.served, w.deps, w.database)
}

// settleWalkTwin brings the windows and the embeddings up to date with every write so far, and the
// search items worker with them.
func settleWalkTwin(t testing.TB, served *server, deps Deps, database *store.Store) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, deps)
	processAllPending(t, database, walkTwinEmbedder{})
	drainSearchItems(t, t.Context(), database)
}

// takeCut takes the cut the searches at a past time read, once every write so far is in the keyword
// table of past text.
func (w *walkTwinWorld) takeCut(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
	w.cut = databaseCut(t, w.database)
	fillTextVersionsPast(t, w.database, w.cut)
}

// walkTwinHiddenItems is each item the hidden-rows template's Fill wrote, as "<kind> <id>": the
// test binary makes that template once, and each clone of it holds those ids.
var walkTwinHiddenItems atomic.Pointer[[]string]

// walkTwinHiddenFilled is the walk-twin fixture's template: base's rows, carol on HOME's access list
// as newWalkTwinWorld lists her, then the hidden rows writeWalkTwinHiddenRows writes through a
// server of a walk-twin world's production settings.
func walkTwinHiddenFilled(t testing.TB, base storetest.Filled) storetest.Filled {
	t.Helper()
	requireEagerUser(t, walkTwinHiddenUsers)
	return storetest.Filled{
		Key:  "the walk-twin fixture: carol on HOME, and rows of PRIV nearer the query than every readable row",
		From: &base,
		Fill: func(_ context.Context, database *store.Store) error {
			database.TextVersionsReachMargin = asOfReachMargin
			markMeaningVectorGraphsResident(t, database)
			handler, deps, served, stop := newStoppableTestServer(t, walkTwinServerOptions(t, database, nil))
			defer func() {
				stop()
				served.readWorkers.Wait()
			}()
			served.meaningGraphTuning = walkTwinTuning
			seedMember(t, database, deps, walkTwinCarol, "restricted", "HOME")
			hidden := writeWalkTwinHiddenRows(t, handler, database, deps, served)
			walkTwinHiddenItems.Store(&hidden)
			return nil
		},
	}
}

// writeWalkTwinHiddenRows writes, as alice, walkTwinHiddenPassing issues, documents and comments
// and walkTwinItems answered questions and messages in PRIV, which the readers may not read, each
// nearer the query than any readable row, and a comment of no project on another session's
// conversation file, whose windows are nearer still. It answers each as "<kind> <id>".
func writeWalkTwinHiddenRows(t testing.TB, handler http.Handler, database *store.Store, deps Deps, served *server) []string {
	t.Helper()
	var host string
	if err := database.Pool.QueryRow(t.Context(), `select key from issues where project_key = 'PRIV' and title = 'Private thread'`).Scan(&host); err != nil {
		t.Fatalf("find PRIV's host issue: %v", err)
	}
	var hidden []string
	for n := range walkTwinHiddenPassing {
		hidden = append(hidden, "issue "+createSearchIssue(t, handler, "PRIV", fmt.Sprintf("Concealed meridian ledger %d", n+1), ""))
		if n < walkTwinItems {
			ask := createSearchAsk(t, handler, host, fmt.Sprintf("Concealed meridian valve %d?", n+1), "Yes", "No")
			answerSearchAsk(t, handler, ask, map[string]any{"text": fmt.Sprintf("Concealed valve %d is in the vault.", n+1)})
			hidden = append(hidden, "ask "+ask)
			message := createIssueMessage(t, handler, host, map[string]any{"body": fmt.Sprintf("Concealed meridian log %d.", n+1)}, "alice")
			hidden = append(hidden, "message "+message.ID)
		}
		document := uploadIssueDocument(t, handler, host, fmt.Sprintf("concealed-%d.md", n+1), fmt.Sprintf("# Concealed chart %d\n\nConcealed chart %d of the vault.\n", n+1, n+1))
		hidden = append(hidden, "document "+document.ID)
		comment := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments",
			map[string]any{"body": fmt.Sprintf("Concealed remark %d.", n+1)}, "alice")).ID
		hidden = append(hidden, "comment "+comment)
	}
	settleWalkTwin(t, served, deps, database)
	file := seedConversationFileComment(t, database)
	seedExec(t, database, "embed the conversation file's comment, nearer the query than every readable window",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
		 select 'comment_block', 'comment/' || $1 || '#b1~' || g, 'Concealed wording.', 'h', 'h', $2::vector, $3, now(), array['b1']
		   from generate_series(1, $4::int) g`, file, embed.Literal(angledVector(0.99, 5)), walkTwinEmbedder{}.Identity(), searchWindowCandidates+1)
	appendWalkTwinSharedHidden(t, database)
	return append(hidden, "comment "+file)
}

// walkTwinAnswer is one meaning answer as the walk-twin checks compare it: exact must equal the
// twin's, and named is each item it names, as "<kind> <id>".
type walkTwinAnswer struct {
	exact   string
	named   []string
	related []string
	others  []string
}

func (w *walkTwinWorld) filteredMeaningListWith(t *testing.T, target string, handler http.Handler, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListRead(t, target, handler, reader, true)
}

func (w *walkTwinWorld) meaningList(t *testing.T, target string, lowered bool) walkTwinAnswer {
	t.Helper()
	return w.meaningListAs(t, target, lowered, walkTwinReader)
}

func (w *walkTwinWorld) meaningListAs(t *testing.T, target string, lowered bool, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListWith(t, target, w.handler(lowered), reader)
}

func (w *walkTwinWorld) meaningListWith(t *testing.T, target string, handler http.Handler, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListRead(t, target, handler, reader, false)
}

func (w *walkTwinWorld) meaningListRead(t *testing.T, target string, handler http.Handler, reader string, filtered bool) walkTwinAnswer {
	t.Helper()
	w.served.detached.Wait()
	what := fmt.Sprintf("%s: GET %s as %s", w.side, target, reader)
	response := wantStatus(t, what, dispatchRequest(t, handler, http.MethodGet, target, nil, reader), http.StatusOK)
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		page := decodeBody[searchResultsV2](t, response)
		results, total, reachable, capped, degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := decodeBody[displaymodel.SearchResponse](t, response)
		results, total, reachable, capped, degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	if degraded != "" && !filtered {
		t.Errorf("%s answered degraded %q, want a full answer with its meaning list", what, degraded)
	}
	if len(results) == 0 {
		t.Errorf("%s answered no meaning hit, so it compares no meaning list", what)
	}
	var answer walkTwinAnswer
	ranked := make([]string, len(results))
	for index, result := range results {
		answer.named = append(answer.named, result.Kind+" "+result.ID)
		ranked[index] = fmt.Sprintf("%s %s %.9f", result.Kind, result.ID, result.Rank)
	}
	answer.exact = fmt.Sprintf("total=%d total_capped=%t reachable=%d hits=%s", total, capped, reachable, strings.Join(ranked, ", "))
	if filtered {
		answer.exact = fmt.Sprintf("degraded=%q %s", degraded, answer.exact)
	}
	w.served.detached.Wait()
	return answer
}

func (w *walkTwinWorld) related(t *testing.T, lowered bool) walkTwinAnswer {
	t.Helper()
	return w.relatedWith(t, w.handler(lowered))
}

func (w *walkTwinWorld) relatedWith(t *testing.T, handler http.Handler) walkTwinAnswer {
	t.Helper()
	return w.relatedRead(t, handler, false)
}

func (w *walkTwinWorld) relatedRead(t *testing.T, handler http.Handler, inline bool) walkTwinAnswer {
	t.Helper()
	w.served.detached.Wait()
	what := fmt.Sprintf("%s: the related-item check of HOME as %s", w.side, walkTwinReader)
	response := wantStatus(t, what, dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	offered := decodeBody[displaymodel.Suggestions](t, response)
	var answer walkTwinAnswer
	var related, others []string
	for _, item := range offered.Related {
		related = append(related, item.Kind+" "+item.ID)
	}
	if inline {
		var relatedKinds []string
		for _, item := range offered.Related {
			relatedKinds = append(relatedKinds, item.Kind)
		}
		for _, kind := range []string{"issue", "ask", "message"} {
			if !slices.Contains(relatedKinds, kind) {
				t.Errorf("%s offers %v without a readable %s witness", what, related, kind)
			}
		}
	}
	for _, item := range offered.OtherProjects {
		others = append(others, item.Kind+" "+item.ID)
	}
	if len(related) == 0 || len(others) == 0 {
		t.Errorf("%s offers related %v and other projects' %v (%s), want both, so both legs are compared", what, related, others, offered.Search)
	}
	answer.named = append(slices.Clone(related), others...)
	answer.related, answer.others = related, others
	answer.exact = fmt.Sprintf("outcome=%s search=%s missing=%q related=%v other_projects=%v", offered.Outcome, offered.Search, offered.Missing, related, others)
	w.served.detached.Wait()
	return answer
}

var walkTwinPartition = regexp.MustCompile(`^meaning_vectors_p_([a-z0-9_]+)$`)

// walkTwinPresentForms are the searches of the present of the arm of kind, one for each meaning
// statement meaningStatementFor and meaningStatementForSeveral choose: no project, one project once
// the fill has labelled every window, each of q's three filters, two projects, two projects with a
// filter, and each with the end of a date window.
func walkTwinPresentForms(kind string) []struct{ name, target string } {
	query := "q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", searchMaxLimit)
	v1, v2 := "/api/v1/search/results?"+query, "/api/v2/search-results?"+query
	return []struct{ name, target string }{
		{"no project", v1},
		{"one project", v1 + "&project=HOME"},
		{"status set", v1 + "&status=triage"},
		{"author set", v1 + "&author=alice"},
		{"updated_since set", v1 + "&updated_since=2000-01-01T00:00:00Z"},
		{"one project, updated_since set", v1 + "&project=HOME&updated_since=2000-01-01T00:00:00Z"},
		{"two projects", v2 + "&project=HOME&project=SIDE"},
		{"two projects, from set", v2 + "&project=HOME&project=SIDE&from=2000-01-01T00:00:00Z"},
		{"a date window's end", v2 + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
		{"two projects, a date window's end", v2 + "&project=HOME&project=SIDE&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
	}
}

// walkTwinSettings are the two settings every meaning read of the walk-twin checks runs under.
var walkTwinSettings = []struct {
	name    string
	lowered bool
}{{"production's settings", false}, {"lowered settings", true}}

const walkTwinInlineHidden = 25

func walkTwinRelatedFilled(t testing.TB, labelled, hidden bool) storetest.Filled {
	t.Helper()
	requireEagerUser(t, walkTwinRelatedUsers)
	readable := walkTwinBaseFilled(t)
	base := storetest.Filled{
		Key:  fmt.Sprintf("exact related arms with three readable kinds, embeddings labelled %t", labelled),
		From: &readable,
		Fill: func(_ context.Context, database *store.Store) error {
			options := walkTwinServerOptions(t, database, nil)
			options.meaningVectors = nil
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer func() {
				stop()
				served.readWorkers.Wait()
			}()
			issue := createSearchIssue(t, handler, "HOME", "Meridian inline issue witness", "")
			askHost := createSearchIssue(t, handler, "HOME", "Meridian inline question owner", "")
			ask := createSearchAsk(t, handler, askHost, "Is the meridian inline gauge steady?", "Yes", "No")
			messageHost := createSearchIssue(t, handler, "HOME", "Meridian inline message owner", "")
			message := createIssueMessage(t, handler, messageHost, map[string]any{"body": "Meridian inline log entry."}, "alice")
			settleWalkTwin(t, served, deps, database)
			// Related offers keep one item per owner, so the three kind witnesses need different owners.
			seedExec(t, database, "a readable witness of each inline arm before the twin copy", `
				update embeddings e set embedding = $1::vector
				where (e.kind = 'issue' and e.id = $2)
					or (e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || $3)
					or (e.kind = 'message_block' and split_part(e.id, '#', 1) = 'message/' || $4)`,
				embed.Literal(angledVector(0.98, 7)), issue, ask, message.ID)
			seedExec(t, database, "a readable answered ask in the separate cross-project leg", `
				update embeddings e set embedding = $1::vector
				where (e.kind, e.id) in (
					select w.kind, w.id from embeddings w
					where w.project_key = 'SIDE' and w.kind = 'ask_part' order by w.id limit 1)`,
				embed.Literal(angledVector(0.98, 8)))
			requireWalkTwinSourceCopies(t, database, false)
			if walkTwinSharedGraph != "" {
				kind := meaningGraphKind(walkTwinSharedGraph)
				seedExec(t, database, "reset the inline fixture's readable graph before the twin copy", `truncate public.walk_twin_shared_vectors`)
				seedExec(t, database, "the inline fixture's readable vectors before the twin copy", `
					insert into public.walk_twin_shared_vectors
						(project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat)
					select project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat
					from public.meaning_vectors where kind = $1 and project_key <> 'PRIV'`, kind.VectorKind)
				seedExec(t, database, "build the inline fixture's readable graph before either clone",
					`reindex index public.`+pgx.Identifier{"walk_twin_shared_" + kind.Key + "_hnsw"}.Sanitize())
				seedExec(t, database, "the inline template's readable graph identity", `
					update public.walk_twin_shared_origin set template_database = current_database(),
						table_file = pg_relation_filenode('public.walk_twin_shared_vectors'::regclass),
						index_file = pg_relation_filenode($1::regclass),
						readable_digest = (select md5(coalesce(string_agg(row(v.*)::text, E'\n' order by project_key, kind, id), ''))
							from public.walk_twin_shared_vectors v)`, "public.walk_twin_shared_"+kind.Key+"_hnsw")
			}
			if !labelled {
				seedExec(t, database, "project-owned inline-arm embeddings not yet reached by the label fill", `
					update embeddings set project_key = null where kind in ('issue', 'ask_part', 'message_block')`)
			}
			recordEmbeddingProjectKeyFill(t, database, labelled)
			return nil
		},
	}
	if !hidden {
		return base
	}
	return storetest.Filled{
		Key:  fmt.Sprintf("exact related arms beside hidden rows, embeddings labelled %t", labelled),
		From: &base,
		Fill: func(_ context.Context, database *store.Store) error {
			options := walkTwinServerOptions(t, database, nil)
			options.meaningVectors = nil
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer func() {
				stop()
				served.readWorkers.Wait()
			}()
			host := createSearchIssue(t, handler, "PRIV", "Concealed inline ledger", "")
			for n := range walkTwinInlineHidden {
				createSearchIssue(t, handler, "PRIV", fmt.Sprintf("Concealed inline ledger %d", n+1), "")
				ask := createSearchAsk(t, handler, host, fmt.Sprintf("Concealed inline valve %d?", n+1), "Yes", "No")
				answerSearchAsk(t, handler, ask, map[string]any{"text": fmt.Sprintf("Concealed inline answer %d.", n+1)})
				createIssueMessage(t, handler, host, map[string]any{"body": fmt.Sprintf("Concealed inline log %d.", n+1)}, "alice")
			}
			settleWalkTwin(t, served, deps, database)
			seedExec(t, database, "hidden inline windows nearer than every readable witness", `
				update embeddings set embedding = $1::vector where project_key = 'PRIV'`, embed.Literal(angledVector(0.999, 9)))
			requireWalkTwinSourceCopies(t, database, true)
			appendWalkTwinSharedHidden(t, database)
			if !labelled {
				seedExec(t, database, "the hidden project's inline-arm embeddings not yet labelled", `
					update embeddings set project_key = null where project_key = 'PRIV' and kind in ('issue', 'ask_part', 'message_block')`)
			}
			return nil
		},
	}
}

func requireWalkTwinSourceCopies(t testing.TB, database *store.Store, hidden bool) {
	t.Helper()
	if walkTwinSharedGraph == "" {
		return
	}
	kind := meaningGraphKind(walkTwinSharedGraph)
	var equal bool
	if err := database.Pool.QueryRow(t.Context(), `with sources as (
		select o.project_key, e.kind, e.id, o.owner_id, e.model,
			e.embedding::halfvec(1536)::text as embedding,
			case when e.kind in ('issue', 'ask_part', 'message_block')
				then subvector(e.embedding::halfvec(1536), 1, 1024)::halfvec(1024)::text end as prefix
		from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
		where e.kind = $1 and e.embedding is not null and e.model is not null
			and o.project_key is not null and (o.project_key = 'PRIV') = $2
	), copies as (
		select project_key, kind, id, owner_id, model, embedding::text as embedding, embedding_prefix::text as prefix
		from public.meaning_vectors where kind = $1 and (project_key = 'PRIV') = $2
	)
	select not exists((select * from sources except all select * from copies)
		union all (select * from copies except all select * from sources))`, kind.VectorKind, hidden).Scan(&equal); err != nil || !equal {
		t.Fatalf("the inline %s source embeddings equal their owner-resolved halfvec copies and prefixes (hidden=%t): %t, %v", kind.Key, hidden, equal, err)
	}
}

func walkTwinRelatedWorldOn(t *testing.T, side string, database *store.Store, tracer pgx.QueryTracer, armsOff bool) (*walkTwinWorld, func()) {
	t.Helper()
	options := walkTwinServerOptions(t, database, tracer)
	if armsOff {
		options.meaningVectors = nil
	}
	handler, deps, served, stop := newStoppableTestServer(t, options)
	return &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: handler, lowered: handler}, func() {
		defer served.readWorkers.Wait()
		stop()
	}
}

type walkTwinFilteredForm struct {
	name, target string
	filter       walkTwinPassFilter
	projects     []string
}

func walkTwinFilteredForms(kind, reader string) []walkTwinFilteredForm {
	present := walkTwinPresentForms(kind)
	forms := slices.Clone(present[2:6])
	forms = append(forms, present[7:]...)
	var out []walkTwinFilteredForm
	for _, form := range forms {
		filter := walkTwinPassFilters[2]
		if strings.Contains(form.target, "&status=") {
			filter = walkTwinPassFilters[0]
		} else if strings.Contains(form.target, "&author=") {
			filter = walkTwinPassFilters[1]
		}
		projects := []string{"HOME", "SIDE"}
		if reader == walkTwinCarol || strings.Contains(form.target, "&project=HOME") && !strings.Contains(form.target, "&project=SIDE") {
			projects = []string{"HOME"}
		}
		out = append(out, walkTwinFilteredForm{form.name, form.target, filter, projects})
	}
	return out
}

// walkTwinPassFilter is a form of walkTwinPresentForms that sets one filter a count pass reads by,
// with the statement that counts the rows it passes of kind $2 in project $1, or in every project
// where $1 is empty: the kind's search_items rows, and for status its issues too, as R counts them.
type walkTwinPassFilter struct{ form, passing string }

var walkTwinPassFilters = []walkTwinPassFilter{
	{"status set", `select (select count(*) from issues where ($1 = '' or project_key = $1) and status = 'triage')
		+ (select count(*) from search_items s join issues i on i.key = s.issue_key
		    where ($1 = '' or s.project_key = $1) and s.kind = $2 and i.status = 'triage')`},
	{"author set", `select count(*) from search_items where ($1 = '' or project_key = $1) and kind = $2 and author ->> 'id' = 'alice'`},
	{"updated_since set", `select count(*) from search_items where ($1 = '' or project_key = $1) and kind = $2 and written_at >= '2000-01-01T00:00:00Z'`},
}

// passing is how many rows of kind filter passes in project of w's database, or in every project
// of it where project is empty.
func (w *walkTwinWorld) passing(t *testing.T, filter walkTwinPassFilter, kind, project string) int64 {
	t.Helper()
	var n int64
	if err := w.database.Pool.QueryRow(t.Context(), filter.passing, project, kind).Scan(&n); err != nil {
		t.Fatalf("%s: count the %s rows %s passes: %v", w.side, kind, filter.form, err)
	}
	return n
}

// walkTwinFiltered is a server of a walk-twin world for its filtered searches, on a clock only a
// test moves, with the test binary's time left as the search's bound and each kind's allowance, R
// as the check sets it and its filtered work's events recorded: no timing difference then moves a
// path or a mark, and no other search competes for its extended-budget place.
type walkTwinFiltered struct {
	world   *walkTwinWorld
	handler http.Handler
	served  *server

	mu           sync.Mutex
	passRows     int64
	exactWindows int64
	allowance    time.Duration
	events       []meaningFilteredEvent
}

func (f *walkTwinFiltered) setExactWindows(windows int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exactWindows = windows
}

func pairWalkTwinFilteredBounds(t testing.TB, a, b *walkTwinFiltered) {
	t.Helper()
	bound := sharedWaitBound(t)
	for _, f := range []*walkTwinFiltered{a, b} {
		f.mu.Lock()
		f.allowance = bound
		f.mu.Unlock()
		f.served.searchBound = bound
	}
}

func newWalkTwinFiltered(t *testing.T, w *walkTwinWorld) *walkTwinFiltered {
	t.Helper()
	options := walkTwinServerOptions(t, w.database, nil)
	options.clock = clocktest.New(time.Now())
	f := &walkTwinFiltered{world: w}
	f.handler, _, _, f.served = newRegisteredTestServer(t, options)
	if walkTwinSharedGraph != "" {
		f.served.meaningItemRewrite = walkTwinSharedSource(t)
	}
	bound := sharedWaitBound(t)
	f.served.searchBound = bound
	f.allowance = bound
	f.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		f.mu.Lock()
		defer f.mu.Unlock()
		budget.allowance, budget.passRows = f.allowance, f.passRows
		if f.exactWindows > 0 {
			budget.exactWindows = f.exactWindows
		}
		return budget
	}
	f.served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
	}
	return f
}

var walkTwinPathNames = [...]string{
	meaningFilteredPass: "pass", meaningFilteredCode: "code read", meaningFilteredWalk: "walk",
	meaningFilteredFallback: "fallback", meaningFilteredFirstSearch: "first-search walk",
}

// list is the world's meaning list of target as walkTwinReader at R rows, and the paths of the
// statements its slices of graph started, by project.
func (f *walkTwinFiltered) list(t *testing.T, target, graph string, rows int64) (walkTwinAnswer, map[string][]string) {
	t.Helper()
	return f.listAs(t, target, graph, rows, false, walkTwinReader)
}

func (f *walkTwinFiltered) listAs(t *testing.T, target, graph string, rows int64, lowered bool, reader string) (walkTwinAnswer, map[string][]string) {
	t.Helper()
	f.mu.Lock()
	f.passRows, f.events = rows, nil
	walked := f.exactWindows > 0
	f.mu.Unlock()
	f.served.meaningWalkSettings = nil
	if lowered {
		f.served.meaningWalkSettings = walkTwinWalkLowered
	}
	var answer walkTwinAnswer
	if walked {
		answer = f.world.filteredMeaningListWith(t, target, f.handler, reader)
	} else {
		answer = f.world.meaningListWith(t, target, f.handler, reader)
	}
	f.served.detached.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	started := map[string][]string{}
	for _, event := range f.events {
		if event.started && event.graph == graph && event.project != "" {
			started[event.project] = append(started[event.project], walkTwinPathNames[event.path])
		}
	}
	return answer, started
}

// Each subtest, and each kind's present search, runs beside the others. All but the control, which
// makes PRIV public on a fixture of its own, read one fixture and its twin, each through servers of
// its own (walkTwinWorld.beside); the search at a past time reads through those the cut was taken
// on.
func TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk(t *testing.T) {
	t.Parallel()
	fixture, twin := newWalkTwinPair(t)
	fixture.takeCut(t)
	twin.takeCut(t)
	type sides struct{ fixture, twin *walkTwinWorld }
	beside := func() sides { return sides{fixture.beside(t), twin.beside(t)} }
	present := make([]sides, len(store.MeaningGraphKinds))
	for index := range present {
		present[index] = beside()
	}
	related, filtered := beside(), beside()
	fixtureReads, twinReads := newWalkTwinFiltered(t, filtered.fixture), newWalkTwinFiltered(t, filtered.twin)
	pairWalkTwinFilteredBounds(t, fixtureReads, twinReads)

	t.Run("present search", func(t *testing.T) {
		t.Parallel()
		for index, kind := range store.MeaningGraphKinds {
			fixture, twin := present[index].fixture, present[index].twin
			t.Run(kind.Key, func(t *testing.T) {
				t.Parallel()
				search := strings.TrimSuffix(strings.TrimSuffix(kind.Key, "_part"), "_block")
				approximate := false
				for _, form := range walkTwinPresentForms(search) {
					for _, reader := range []string{walkTwinReader, walkTwinCarol} {
						for _, settings := range walkTwinSettings {
							what := fmt.Sprintf("the %s arm, %s, as %s, at %s", kind.Key, form.name, reader, settings.name)
							got := fixture.meaningListAs(t, form.target, settings.lowered, reader)
							want := twin.meaningListAs(t, form.target, settings.lowered, reader)
							if got.exact != want.exact {
								t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
							}
							if settings.lowered {
								exact := fixture.meaningListWith(t, form.target, fixture.exact, reader)
								approximate = approximate || !slices.Equal(got.named, exact.named)
							}
						}
					}
				}
				if !approximate {
					t.Errorf("the %s arm at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind.Key)
				}
				target := walkTwinPresentForms(search)[6].target
				merged := fixture.meaningList(t, target, true)
				unmerged := fixture.meaningListWith(t, target, fixture.unmerged, walkTwinReader)
				if len(unmerged.named) <= len(merged.named) {
					t.Errorf("the %s arm answered %d rows with merge depth %d and %d with depth %d, so no compared merge cut walk rows",
						kind.Key, len(merged.named), walkTwinMergeDepth, len(unmerged.named), 2*walkTwinWalkDepth)
				}
			})
		}
	})

	t.Run("the related-item check", func(t *testing.T) {
		t.Parallel()
		fixture, twin := related.fixture, related.twin
		var lowered walkTwinAnswer
		for _, settings := range walkTwinSettings {
			what := fmt.Sprintf("the check of HOME at %s", settings.name)
			got := fixture.related(t, settings.lowered)
			want := twin.related(t, settings.lowered)
			if got.exact != want.exact {
				t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
			}
			if !slices.Equal(got.related, want.related) {
				t.Errorf("%s: the related arms answered\n  %v\nwhere the twin answered\n  %v", what, got.related, want.related)
			}
			if !slices.Equal(got.others, want.others) {
				t.Errorf("%s: the cross-project ask arm answered\n  %v\nwhere the twin answered\n  %v", what, got.others, want.others)
			}
			if settings.lowered {
				lowered = got
			}
		}
		exact := fixture.relatedWith(t, fixture.exact)
		if slices.Equal(lowered.related, exact.related) {
			t.Error("the related-item check of HOME at the lowered settings answered the related items an exact read answers, so its meaning stage walked no slice approximately")
		}
		if slices.Equal(lowered.others, exact.others) {
			t.Error("its cross-project leg at the lowered settings offered what an exact read offers, so it walked no slice approximately")
		}
	})

	t.Run("search at a past time", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"issue", "ask", "message"} {
			approximate := false
			query := "/api/v1/search/results?q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", searchMaxLimit)
			for _, form := range []struct{ name, target string }{
				{"no project", query}, {"one project", query + "&project=HOME"},
			} {
				for _, reader := range []string{walkTwinReader, walkTwinCarol} {
					for _, settings := range walkTwinSettings {
						what := fmt.Sprintf("the %s arm at the cut, %s, as %s, at %s", kind, form.name, reader, settings.name)
						got := fixture.meaningListAs(t, withAsOf(t, form.target, fixture.cut), settings.lowered, reader)
						want := twin.meaningListAs(t, withAsOf(t, form.target, twin.cut), settings.lowered, reader)
						if got.exact != want.exact {
							t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
						}
						if settings.lowered {
							exact := fixture.meaningListWith(t, withAsOf(t, form.target, fixture.cut), fixture.exact, reader)
							approximate = approximate || !slices.Equal(got.named, exact.named)
						}
					}
				}
			}
			if !approximate {
				t.Errorf("the %s arm at the cut at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind)
			}
		}
	})

	t.Run("filtered slices beside a hidden project past R", func(t *testing.T) {
		t.Parallel()
		fixture, twin := filtered.fixture, filtered.twin
		for _, kind := range filteredKinds {
			forms := walkTwinPresentForms(kind)
			for _, filter := range walkTwinPassFilters {
				at := slices.IndexFunc(forms, func(form struct{ name, target string }) bool { return form.name == filter.form })
				// R fits every row the filter passes on the twin, in any project, so only the hidden
				// rows can take a pass that reads past its projects over R.
				rows := twin.passing(t, filter, kind, "")
				if hidden := fixture.passing(t, filter, kind, "PRIV"); hidden <= rows {
					t.Fatalf("PRIV holds %d %s rows %s passes, want more than R %d", hidden, kind, filter.form, rows)
				}
				what := fmt.Sprintf("the %s arm, %s, at R %d", kind, filter.form, rows)
				got, gotStarted := fixtureReads.list(t, forms[at].target, kind, rows)
				want, wantStarted := twinReads.list(t, forms[at].target, kind, rows)
				if got.exact != want.exact {
					t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
				}
				for _, side := range []struct {
					name    string
					started map[string][]string
				}{{fixture.side, gotStarted}, {twin.side, wantStarted}} {
					for _, project := range []string{"HOME", "SIDE"} {
						if !slices.Equal(side.started[project], []string{walkTwinPathNames[meaningFilteredCode]}) {
							t.Errorf("%s: the %s's %s slice started %v, want one code read", what, side.name, project, side.started[project])
						}
					}
				}
			}
		}
	})

	t.Run("control: the hidden rows made readable appear in each reader's answer", func(t *testing.T) {
		t.Parallel()
		fixture := newWalkTwinFixture(t)
		fixture.takeCut(t)
		accessWrite(t, fixture.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, fixture.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		holdsHidden := func(answer walkTwinAnswer) bool {
			return slices.ContainsFunc(answer.named, func(item string) bool { return slices.Contains(fixture.hidden, item) })
		}
		for _, kind := range store.MeaningGraphKinds {
			target := walkTwinPresentForms(kind.Key)[0].target
			if answer := fixture.meaningList(t, target, false); !holdsHidden(answer) {
				t.Errorf("the %s arm answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
			}
			if kind.Key == "document" || kind.Key == "comment" {
				continue
			}
			if answer := fixture.meaningList(t, withAsOf(t, target, fixture.cut), false); !holdsHidden(answer) {
				t.Errorf("the %s arm at the cut answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
			}
		}
		if answer := fixture.related(t, false); !holdsHidden(answer) {
			t.Errorf("the related-item check offers %v once PRIV is public, want an answered question of PRIV among them", answer.named)
		}
	})
}

//nolint:paralleltest // isolated inline controls write package-wide statements and searchMeaningScan.
func TestHiddenVectorsChangeNoInlineRelatedMeaningResult(t *testing.T) {
	type inlineCase struct {
		labelled, armsOff bool
		fixture, twin     *walkTwinWorld
	}
	var cases []inlineCase
	var stops []func()
	var restore func()
	defer func() {
		for _, stop := range slices.Backward(stops) {
			stop()
		}
		if restore != nil {
			restore()
		}
	}()
	bound := sharedWaitBound(t)
	for _, labelled := range []bool{true, false} {
		for _, armsOff := range []bool{true, false} {
			fixtureDB := storetest.OpenFilled(t, walkTwinRelatedFilled(t, labelled, true))
			twinDB := storetest.OpenFilled(t, walkTwinRelatedFilled(t, labelled, false))
			if !armsOff {
				seedExec(t, fixtureDB, "the fixture's meaning vector fill not yet complete", `update public.meaning_vectors_fill set done = false`)
				seedExec(t, twinDB, "the twin's meaning vector fill not yet complete", `update public.meaning_vectors_fill set done = false`)
			}
			fixture, stopFixture := walkTwinRelatedWorldOn(t, "fixture", fixtureDB, nil, armsOff)
			stops = append(stops, stopFixture)
			twin, stopTwin := walkTwinRelatedWorldOn(t, "twin", twinDB, nil, armsOff)
			stops = append(stops, stopTwin)
			fixture.served.withRelatedBound(bound)
			twin.served.withRelatedBound(bound)
			cases = append(cases, inlineCase{labelled, armsOff, fixture, twin})
		}
	}
	// Inline read workers can outlive their request, so globals must outlive server shutdown and worker drains.
	restore = installWalkTwinInlineControl(t)
	for _, c := range cases {
		t.Run(fmt.Sprintf("labels filled %t, arms off %t", c.labelled, c.armsOff), func(t *testing.T) {
			got := c.fixture.relatedRead(t, c.fixture.production, true)
			want := c.twin.relatedRead(t, c.twin.production, true)
			what := fmt.Sprintf("the inline related arms, labels filled %t, arms off %t", c.labelled, c.armsOff)
			if got.exact != want.exact {
				t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
			}
			if !slices.Equal(got.others, want.others) {
				t.Errorf("%s: the exact cross-project ask arm answered\n  %v\nwhere the twin answered\n  %v", what, got.others, want.others)
			}
		})
	}
}

func TestHiddenVectorsChangeNoFilteredDocumentMeaningResult(t *testing.T) {
	t.Parallel()
	testHiddenVectorsChangeNoFilteredMeaningResult(t, "document")
}

func TestHiddenVectorsChangeNoFilteredCommentMeaningResult(t *testing.T) {
	t.Parallel()
	testHiddenVectorsChangeNoFilteredMeaningResult(t, "comment")
}

func testHiddenVectorsChangeNoFilteredMeaningResult(t *testing.T, kind string) {
	t.Helper()
	fixture, twin := newWalkTwinPair(t)
	fixtureReads, twinReads := newWalkTwinFiltered(t, fixture), newWalkTwinFiltered(t, twin)
	pairWalkTwinFilteredBounds(t, fixtureReads, twinReads)
	fixtureReads.served.meaningGraphTuning, twinReads.served.meaningGraphTuning = walkTwinTuning, walkTwinTuning
	approximate := false
	for _, reader := range []string{walkTwinReader, walkTwinCarol} {
		for _, form := range walkTwinFilteredForms(kind, reader) {
			rows := twin.passing(t, form.filter, kind, "")
			if hidden := fixture.passing(t, form.filter, kind, "PRIV"); hidden <= rows {
				t.Fatalf("PRIV holds %d %s rows %s passes, want more than R %d", hidden, kind, form.name, rows)
			}
			for _, walked := range []bool{false, true} {
				windows := int64(0)
				if walked {
					windows = 1
				}
				fixtureReads.setExactWindows(windows)
				twinReads.setExactWindows(windows)
				for _, settings := range walkTwinSettings {
					what := fmt.Sprintf("the %s arm, %s, as %s, at %s, filtered walk %t, at R %d", kind, form.name, reader, settings.name, walked, rows)
					got, gotStarted := fixtureReads.listAs(t, form.target, kind, rows, settings.lowered, reader)
					want, wantStarted := twinReads.listAs(t, form.target, kind, rows, settings.lowered, reader)
					if got.exact != want.exact {
						t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
					}
					for _, side := range []struct {
						name    string
						started map[string][]string
					}{{fixture.side, gotStarted}, {twin.side, wantStarted}} {
						for _, project := range form.projects {
							if !walked && !slices.Equal(side.started[project], []string{walkTwinPathNames[meaningFilteredCode]}) {
								t.Errorf("%s: the %s's %s slice started %v, want one code read", what, side.name, project, side.started[project])
							}
							if walked && !slices.Equal(side.started[project], []string{walkTwinPathNames[meaningFilteredWalk]}) {
								t.Errorf("%s: the %s's %s slice started %v, want one filtered walk", what, side.name, project, side.started[project])
							}
						}
					}
					if walked && settings.lowered {
						exact := fixture.meaningListWith(t, form.target, fixture.exact, reader)
						approximate = approximate || !slices.Equal(got.named, exact.named)
					}
				}
			}
		}
	}
	if !approximate {
		t.Errorf("the filtered %s arm at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind)
	}
}
