package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	// walkTwinItems is how many readable items of each kind HOME holds, and how many hidden items
	// of each kind the fixture adds to PRIV: several times the tuples a lowered walk reads
	// (walkTwinLowered), so a walk at those settings reads part of a partition.
	walkTwinItems = 120
)

// walkTwinLowered are the settings under which a walk of the walk-twin fixtures is approximate: a
// walk that keeps 10 candidates in its graph search and reads about 40 tuples of a partition that
// holds more than a hundred of the arm's kind, with the plan settings that keep the planner on the
// graph walk for a table that small (searchPlanSettings).
var walkTwinLowered = append([]string{
	"set local hnsw.ef_search = 10",
	"set local hnsw.max_scan_tuples = 40",
}, searchPlanSettings...)

// walkTwinVector is the vector walkTwinEmbedder answers for a document text: a unit vector at a
// cosine with queryVector, on an axis of its own drawn from the text's hash, below the 1,024 that
// meaning_vectors' graphs index, so the graphs order the rows as the full vectors do. A numbered
// text, as each readable item of writeWalkTwinBase's is, sits at 0.40 + 0.003 n: halfvec(1536)
// rounds a cosine by less than that step, so no two windows of a kind tie and the window a walk's
// limit cuts off is the same in the fixture and its twin. Any other text's cosine is drawn from
// its hash (0.40 to 0.80). A text that holds walkTwinMarker sits nearer the query (0.85 to 0.95)
// than every other text, so a hidden row a walk met would lead its list.
func walkTwinVector(text string) []float32 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(text))
	sum := hash.Sum64()
	axis := 2 + int(sum%1000)
	similarity := 0.40 + float64((sum>>16)%400)/1000
	if number := walkTwinNumber.FindString(text); number != "" {
		n, _ := strconv.Atoi(number)
		similarity = 0.40 + 0.003*float64(n%walkTwinItems)
	}
	if strings.Contains(strings.ToLower(text), walkTwinMarker) {
		similarity = 0.85 + float64((sum>>16)%100)/1000
	}
	return angledVector(similarity, axis)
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
// walkTwinEmbedder, the tracer that records its statements, settings set before each related-item
// check's meaning statement (server.meaningStatementSettings), and the arms on
// (DISPATCH_MEANING_VECTOR_ARMS: a residency), so its searches run their meaning queue.
func walkTwinServerOptions(t *testing.T, database *store.Store, tracer pgx.QueryTracer, settings []string) testServerOptions {
	t.Helper()
	options := hiddenRowsServerOptions(t, database)
	options.embedder, options.tracer, options.meaningStatementSettings = walkTwinEmbedder{}, tracer, settings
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
// documents and comments; PRIV, private to alice, its host issue alone. Every window is embedded,
// every project has its partition of meaning_vectors with its graphs built, and the embeddings
// project_key fill reads done.
func walkTwinBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "the readable rows of five kinds every walk-twin fixture and its twin copy (writeWalkTwinBase)",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := walkTwinServerOptions(t, database, nil, nil)
			options.searchItemsWorkerRuns = false
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer stop()
			writeWalkTwinBase(t, handler, database, deps, served)
			t.Logf("wrote the walk-twin template in %v", time.Since(started).Round(time.Millisecond))
			return nil
		},
	}
}

func writeWalkTwinBase(t *testing.T, handler http.Handler, database *store.Store, deps Deps, served *server) {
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
}

// buildWalkTwinGraphs gives each project its partition of meaning_vectors, builds the partitions'
// graphs, as the boot's passes do once the vector fill is done, and records each graph read into
// shared buffers (markMeaningVectorGraphsResident), and fails t unless each of projects has a
// valid graph of every kind.
func buildWalkTwinGraphs(t *testing.T, database *store.Store, projects ...string) {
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
func markMeaningVectorGraphsResident(t *testing.T, database *store.Store) {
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

// walkTwinTracer records each meaning statement a server sends: a statement of the present, of the
// related-item check or at a cut that holds a meaning arm's candidates, and the cross-project leg.
type walkTwinTracer struct {
	mu   sync.Mutex
	sent []explaintest.Statement
}

var walkTwinTraced = regexp.MustCompile(`meaning_(issue|ask|message)_candidates|other_project_candidates`)

func (r *walkTwinTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if walkTwinTraced.MatchString(data.SQL) && !strings.HasPrefix(data.SQL, "explain") {
		r.mu.Lock()
		r.sent = append(r.sent, explaintest.Statement{SQL: data.SQL, Args: slices.Clone(data.Args)})
		r.mu.Unlock()
	}
	return ctx
}

func (r *walkTwinTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the statements recorded since the last take, and forgets them.
func (r *walkTwinTracer) take() []explaintest.Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

// walkTwinWorld is one database of a walk-twin check, the fixture or its twin, with a server at
// production's meaning settings and one at the lowered settings, both recording every statement
// they send. Both walk each kind's slices to walkTwinWalkDepth and merge walkTwinMergeDepth of their
// rows (server.meaningGraphTuning); the lowered server's walks run under walkTwinWalkLowered, queued
// in each walk's batch (server.meaningWalkSettings), and its related-item check under
// walkTwinFullWalkLowered (server.meaningStatementSettings).
type walkTwinWorld struct {
	side       string
	database   *store.Store
	deps       Deps
	served     *server
	production http.Handler
	lowered    http.Handler
	tracer     *forcedWalkTracer
	cut        asof.Cut
	// hidden is each item the fixture wrote that its readers may not read, as "<kind> <id>".
	hidden []string
}

// walkTwinCarol is a restricted member named on HOME's access list alone, the reader of one
// project the walk-twin checks compare beside bob.
const walkTwinCarol = "carol"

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

func newWalkTwinWorld(t *testing.T, side string, filled storetest.Filled) *walkTwinWorld {
	t.Helper()
	database := storetest.OpenFilled(t, filled)
	database.TextVersionsReachMargin = asOfReachMargin
	// The residency record is in unlogged tables, which a copy of the template starts empty, so each
	// copy records its own graphs, which the copy keeps under the template's files.
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	tuning := func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.L, kind.D, kind.OneProjectDepth = walkTwinWalkDepth, walkTwinMergeDepth, walkTwinWalkDepth
		return kind
	}
	production, _, deps, served := newRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer, nil))
	lowered, _, _, loweredServer := newRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer, walkTwinFullWalkLowered))
	served.meaningGraphTuning, loweredServer.meaningGraphTuning = tuning, tuning
	loweredServer.meaningWalkSettings = walkTwinWalkLowered
	seedMember(t, database, deps, walkTwinCarol, "restricted", "HOME")
	return &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: production, lowered: lowered, tracer: tracer}
}

func (w *walkTwinWorld) handler(lowered bool) http.Handler {
	if lowered {
		return w.lowered
	}
	return w.production
}

// settle brings the windows and the embeddings up to date with every write so far, and the
// search items worker with them.
func (w *walkTwinWorld) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, walkTwinEmbedder{})
	drainSearchItems(t, t.Context(), w.database)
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

// addHiddenRows writes, as alice, walkTwinItems issues, answered questions, messages, documents and
// comments in PRIV, which the readers may not read, each nearer the query than any readable row,
// and a comment of no project on another session's conversation file, whose windows are nearer
// still.
func (w *walkTwinWorld) addHiddenRows(t *testing.T) {
	t.Helper()
	var host string
	if err := w.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = 'PRIV' and title = 'Private thread'`).Scan(&host); err != nil {
		t.Fatalf("%s: find PRIV's host issue: %v", w.side, err)
	}
	for n := range walkTwinItems {
		w.hidden = append(w.hidden, "issue "+createSearchIssue(t, w.production, "PRIV", fmt.Sprintf("Concealed meridian ledger %d", n+1), ""))
		ask := createSearchAsk(t, w.production, host, fmt.Sprintf("Concealed meridian valve %d?", n+1), "Yes", "No")
		answerSearchAsk(t, w.production, ask, map[string]any{"text": fmt.Sprintf("Concealed valve %d is in the vault.", n+1)})
		w.hidden = append(w.hidden, "ask "+ask)
		message := createIssueMessage(t, w.production, host, map[string]any{"body": fmt.Sprintf("Concealed meridian log %d.", n+1)}, "alice")
		w.hidden = append(w.hidden, "message "+message.ID)
		document := uploadIssueDocument(t, w.production, host, fmt.Sprintf("concealed-%d.md", n+1), fmt.Sprintf("# Concealed chart %d\n\nConcealed chart %d of the vault.\n", n+1, n+1))
		w.hidden = append(w.hidden, "document "+document.ID)
		comment := decodeBody[model.Comment](t, asOfWrite(t, w.production, http.MethodPost, "/api/v1/issues/"+host+"/comments",
			map[string]any{"body": fmt.Sprintf("Concealed remark %d.", n+1)}, "alice")).ID
		w.hidden = append(w.hidden, "comment "+comment)
	}
	w.settle(t)
	file := seedConversationFileComment(t, w.database)
	seedExec(t, w.database, "embed the conversation file's comment, nearer the query than every readable window",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
		 select 'comment_block', 'comment/' || $1 || '#b1~' || g, 'Concealed wording.', 'h', 'h', $2::vector, $3, now(), array['b1']
		   from generate_series(1, $4::int) g`, file, embed.Literal(angledVector(0.99, 5)), walkTwinEmbedder{}.Identity(), searchWindowCandidates+1)
	w.hidden = append(w.hidden, "comment "+file)
}

// walkTwinAnswer is one meaning answer as the walk-twin checks compare it: exact must equal the
// twin's, and named is each item it names, as "<kind> <id>".
type walkTwinAnswer struct {
	exact string
	named []string
}

// meaningList is bob's answer to the search target, with the statements its server sent.
func (w *walkTwinWorld) meaningList(t *testing.T, target string, lowered bool) (walkTwinAnswer, []forcedWalkSent) {
	t.Helper()
	return w.meaningListAs(t, target, lowered, walkTwinReader)
}

// meaningListAs is reader's answer to the search target, with the statements its server sent.
func (w *walkTwinWorld) meaningListAs(t *testing.T, target string, lowered bool, reader string) (walkTwinAnswer, []forcedWalkSent) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	what := fmt.Sprintf("%s: GET %s as %s (lowered settings %t)", w.side, target, reader, lowered)
	response := wantStatus(t, what, dispatchRequest(t, w.handler(lowered), http.MethodGet, target, nil, reader), http.StatusOK)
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
	if degraded != "" {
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
	w.served.detached.Wait()
	return answer, w.tracer.take()
}

// related is the related-item check's answer to a check of HOME of walkTwinCheckTitle, which picks
// no term, so its related items are its meaning arms' alone, with the statements its server sent.
func (w *walkTwinWorld) related(t *testing.T, lowered bool) (walkTwinAnswer, []explaintest.Statement) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	what := fmt.Sprintf("%s: the related-item check of HOME as %s (lowered settings %t)", w.side, walkTwinReader, lowered)
	response := wantStatus(t, what, dispatchRequest(t, w.handler(lowered), http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	offered := decodeBody[displaymodel.Suggestions](t, response)
	var answer walkTwinAnswer
	var related, others []string
	for _, item := range offered.Related {
		related = append(related, item.Kind+" "+item.ID)
	}
	for _, item := range offered.OtherProjects {
		others = append(others, item.Kind+" "+item.ID)
	}
	if len(related) == 0 || len(others) == 0 {
		t.Errorf("%s offers related %v and other projects' %v (%s), want both, so both legs are compared", what, related, others, offered.Search)
	}
	answer.named = append(slices.Clone(related), others...)
	answer.exact = fmt.Sprintf("outcome=%s search=%s missing=%q related=%v other_projects=%v", offered.Outcome, offered.Search, offered.Missing, related, others)
	w.served.detached.Wait()
	var sent []explaintest.Statement
	for _, statement := range w.tracer.take() {
		if walkTwinTraced.MatchString(statement.sql) && !strings.HasPrefix(statement.sql, "explain") && !strings.HasPrefix(statement.sql, "/* meaning ") {
			sent = append(sent, explaintest.Statement{SQL: statement.sql, Args: statement.args})
		}
	}
	return answer, sent
}

// walkRows is what item, a walk, hands up run under its batch's settings on w's database, as its
// rows' ids in order of distance, and with exact the same walk with every HNSW index of the database
// dropped in its transaction (searchWithoutApproximateIndexes), so the same slice is sorted by the
// same distance.
func (w *walkTwinWorld) walkRows(t *testing.T, item forcedWalkItem, exact bool) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the walk's transaction: %v", w.side, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	settings := slices.Clone(item.settings)
	if exact {
		settings = append(settings, explaintest.Statement{SQL: searchWithoutApproximateIndexes})
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.SQL, setting.Args...); err != nil {
			t.Fatalf("%s: %.80s: %v", w.side, setting.SQL, err)
		}
	}
	var current bool
	var answer string
	if err := tx.QueryRow(ctx, item.sent.sql, forcedWalkArgs(item.sent.args)...).Scan(&current, &answer); err != nil {
		t.Fatalf("%s: run the %s walk of %s (exact %t): %v", w.side, item.graph, item.project, exact, err)
	}
	var rows []meaningRow
	if err := json.Unmarshal([]byte(answer), &rows); err != nil {
		t.Fatalf("%s: read the walk's rows: %v", w.side, err)
	}
	slices.SortStableFunc(rows, func(a, b meaningRow) int { return cmp.Compare(a.Distance, b.Distance) })
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.ID
	}
	return ids
}

// requireNoPartitionOutside fails t where nodes, a plan explained without running it, name a graph
// of every project's vectors or a partition of a project other than readable's, counting nodes that
// never ran.
func requireNoPartitionOutside(t testing.TB, what string, nodes []explaintest.Node, readable ...string) {
	t.Helper()
	for _, node := range nodes {
		if walkTwinSharedGraph(node.Index) {
			t.Errorf("%s names %s, a graph of every project's vectors", what, node.String())
		}
		if match := walkTwinPartition.FindStringSubmatch(node.Relation); match != nil && !slices.Contains(readable, match[1]) {
			t.Errorf("%s names %s, a partition of a project its reader may not read", what, node.String())
		}
	}
}

// plan is EXPLAIN (ANALYZE) of statement, run as its search ran it: in a read-only REPEATABLE READ
// transaction with searchMeaningScan's settings, and walkTwinLowered's after them where lowered.
func (w *walkTwinWorld) plan(t *testing.T, statement explaintest.Statement, lowered bool) []explaintest.Node {
	t.Helper()
	ctx := t.Context()
	tx, err := w.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the plan's transaction: %v", w.side, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	settings := searchScanSettings(searchMeaningScan, time.Minute)
	if lowered {
		settings = append(settings, walkTwinLowered...)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %s: %v", w.side, setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) "+statement.SQL, statement.Args...).Scan(&raw); err != nil {
		t.Fatalf("%s: explain a meaning statement: %v", w.side, err)
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

// walked answers the windows the walk named walk (an arm's <name>_walk CTE) in statement hands up
// at walkTwinLowered, in order of distance, each as its row's text: the walk itself, or with exact
// its exact read, the same statement with every HNSW index of the database dropped in its own
// transaction (searchWithoutApproximateIndexes), so the same partitions are sorted by the same
// distance. The statement is cut before its kinds CTE, or the cross-project leg's before its best
// CTE, and sent by the simple protocol, which binds the parameters the rest of it named as
// literals no part of the cut statement reads.
func (w *walkTwinWorld) walked(t *testing.T, statement explaintest.Statement, walk string, exact bool) string {
	t.Helper()
	ctx := t.Context()
	before, _, found := strings.Cut(statement.SQL, "kinds as (select * from (")
	if !found {
		if before, _, found = strings.Cut(statement.SQL, "best as ("); !found {
			t.Fatalf("%s: the meaning statement has no kinds CTE and no best CTE", w.side)
		}
	}
	// The simple protocol refuses an argument the text names nowhere, so walk_probe names each. The
	// query mode the store puts in front of a statement it binds to a cut (store's boundArgs) is no
	// argument of the statement, and is left out.
	statementArgs := slices.DeleteFunc(slices.Clone(statement.Args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	arguments, named := []any{pgx.QueryExecModeSimpleProtocol}, make([]string, len(statementArgs))
	for at, argument := range statementArgs {
		if raw, ok := argument.([]byte); ok {
			argument = string(raw)
		}
		arguments, named[at] = append(arguments, argument), "$"+strconv.Itoa(at+1)
	}
	probe := before + "walk_probe as (select " + strings.Join(named, ", ") + ")\nselect coalesce(string_agg(w::text, '|' order by w.distance, w::text), '') from " + walk + " w"
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the walk's transaction: %v", w.side, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	settings := append(searchScanSettings(searchMeaningScan, time.Minute), walkTwinLowered...)
	if exact {
		settings = append(settings, searchWithoutApproximateIndexes)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %.80s: %v", w.side, setting, err)
		}
	}
	var rows string
	if err := tx.QueryRow(ctx, probe, arguments...).Scan(&rows); err != nil {
		t.Fatalf("%s: read the walk %s (exact %t): %v", w.side, walk, exact, err)
	}
	return rows
}

// walkTwinGraph matches the name of a graph: a partition's of meaning_vectors, or one of the
// HNSW indexes of embeddings, each over every project's vectors of its kind.
var (
	walkTwinPartitionGraph = regexp.MustCompile(`^meaning_vectors_p_[a-z0-9_]+_hnsw$`)
	walkTwinPartition      = regexp.MustCompile(`^meaning_vectors_p_([a-z0-9_]+)$`)
)

func walkTwinSharedGraph(index string) bool {
	return strings.HasPrefix(index, "embeddings_cosine")
}

// requireNoSharedGraph fails t where nodes walk a graph of every project's vectors, or read a
// partition of a project other than readable's.
func requireNoSharedGraph(t *testing.T, what string, nodes []explaintest.Node, readable ...string) {
	t.Helper()
	for _, node := range nodes {
		if node.Loops == 0 {
			continue
		}
		if walkTwinSharedGraph(node.Index) {
			t.Errorf("%s walked %s, a graph of every project's vectors", what, node.String())
		}
		if match := walkTwinPartition.FindStringSubmatch(node.Relation); match != nil && !slices.Contains(readable, match[1]) {
			t.Errorf("%s read %s, a partition of a project its reader may not read", what, node.String())
		}
	}
}

// requireWalkedPartition fails t unless the arm whose CTEs are named arm (searchMeaningVectorArmAt)
// read a partition of meaning_vectors of a readable project, and, where walked, ran a partition's
// graph in its walk.
func requireWalkedPartition(t *testing.T, what, arm string, nodes []explaintest.Node, walked bool, readable ...string) {
	t.Helper()
	requireNoSharedGraph(t, what, nodes, readable...)
	read, graph := false, false
	for at, node := range nodes {
		if node.SubplanName != "CTE "+arm+"_walk" && node.SubplanName != "CTE "+arm+"_exact" {
			continue
		}
		for _, under := range explaintest.Subtree(nodes, at) {
			child := nodes[under]
			if child.Loops == 0 {
				continue
			}
			if walkTwinPartition.MatchString(child.Relation) {
				read = true
			}
			if walkTwinPartitionGraph.MatchString(child.Index) {
				read, graph = true, true
			}
		}
	}
	if !read {
		t.Errorf("%s: the arm %s read no partition of meaning_vectors", what, arm)
	}
	if walked && !graph {
		t.Errorf("%s: the arm %s walked no partition's graph", what, arm)
	}
}

// requireExactRead fails t where nodes walk any graph: a read that must be exact.
func requireExactRead(t *testing.T, what string, nodes []explaintest.Node) {
	t.Helper()
	for _, node := range nodes {
		if node.Loops > 0 && (walkTwinSharedGraph(node.Index) || walkTwinPartitionGraph.MatchString(node.Index)) {
			t.Errorf("%s walked %s, where the Design reads exactly", what, node.String())
		}
	}
}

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

// TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk holds the readers, bob, who reads HOME
// and SIDE, and carol, a restricted member named on HOME's access list alone, to the meaning answers
// of a twin that never held the rows they may not read, where a walk of the fixture is approximate
// and the merge cuts: cb-hidden-rows' control (e). The fixture and its twin are copies of one
// template (walkTwinBaseFilled), so they share every HNSW graph; the fixture alone then gets
// walkTwinItems issues, answered questions, messages, documents and comments in PRIV, a project
// neither may read, each nearer the query than any row they may read, and a comment of no project
// on another session's conversation file nearer still. Each kind's slices of more than one copy
// walk (walkTwinServerOptions), every walk hands up walkTwinWalkDepth rows, and a search of HOME and
// SIDE keeps walkTwinMergeDepth of them. Every meaning read runs at production's settings and at the
// lowered ones, under which each walk's batch keeps one candidate and reads up to 20 tuples
// (walkTwinWalkLowered), and is compared with the twin's:
//   - present search, the meaning list of each of the five arms in each meaning statement
//     meaningStatementFor and meaningStatementForSeveral choose (walkTwinPresentForms), item for item,
//     in order and rank, with the counts, for bob and for carol;
//   - the related-item check of HOME, its related items and its cross-project offers exactly;
//   - search at a past time, at a cut taken after the hidden rows were written, the meaning list of
//     each of the issue, ask and message arms, of every project and of HOME.
//
// For each compared read of a search the test explains every item its server sent, counting nodes
// that never ran: each names no partition but those its reader may read and no graph of every
// project's vectors, and each walk scans its own slice's graph (requireGraphWalk). For each kind, the
// walk of at least one slice at the lowered settings hands up other rows than an exact read of the
// same slice (walkTwinWorld.walkRows), and in at least one search the walks hand up more rows than
// the merge keeps, so no arm passes on an exact read or a merge that keeps every row. The control
// makes PRIV public on the fixture at the end: a hidden row then leads each arm's list of every
// project, at the present and at the cut, and the check offers a hidden question.
func TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk(t *testing.T) {
	// Not parallel: it swaps walkTwinLowered, which the related-item check's plans read.
	savedLowered := walkTwinLowered
	walkTwinLowered = walkTwinFullWalkLowered
	t.Cleanup(func() { walkTwinLowered = savedLowered })
	filled := walkTwinBaseFilled(t)
	fixture, twin := newWalkTwinWorld(t, "fixture", filled), newWalkTwinWorld(t, "twin", filled)
	fixture.addHiddenRows(t)
	twin.settle(t)
	var copies string
	if err := fixture.database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(project_key || ' ' || kind, n), '{}')::text
		from (select project_key, kind, count(*) as n from public.meaning_vectors group by 1, 2) c`).Scan(&copies); err != nil {
		t.Fatalf("count the fixture's copies: %v", err)
	}
	t.Logf("the fixture's copies by project and kind: %s", copies)
	worlds := []*walkTwinWorld{fixture, twin}
	for _, w := range worlds {
		w.takeCut(t)
	}
	// checkItems explains every item of sent, a read of the fixture, and answers how many rows its
	// walks of kind handed up, and whether one of them, at the lowered settings, handed up other
	// rows than an exact read of the same slice.
	checkItems := func(t *testing.T, what, key string, sent []forcedWalkSent, lowered bool, readable ...string) (int, bool) {
		t.Helper()
		handed, approximate := 0, false
		for _, item := range forcedWalkItems(sent) {
			nodes := forcedWalkPlan(t, fixture.database, item.sent.sql, item.sent.args, item.settings)
			itemWhat := fmt.Sprintf("%s, the %s item of %s's %s slice", what, item.kind, item.project, item.graph)
			requireNoPartitionOutside(t, itemWhat, nodes, readable...)
			if item.kind != "walk" || item.graph != key {
				continue
			}
			requireGraphWalk(t, itemWhat, nodes, item.project, item.graph)
			rows := fixture.walkRows(t, item, false)
			handed += len(rows)
			if lowered && !slices.Equal(rows, fixture.walkRows(t, item, true)) {
				approximate = true
			}
		}
		return handed, approximate
	}

	t.Run("present search", func(t *testing.T) {
		for _, kind := range store.MeaningGraphKinds {
			search := strings.TrimSuffix(strings.TrimSuffix(kind.Key, "_part"), "_block")
			approximate, cut := false, false
			for _, form := range walkTwinPresentForms(search) {
				for _, reader := range []struct {
					login    string
					readable []string
				}{{walkTwinReader, []string{"home", "side"}}, {walkTwinCarol, []string{"home"}}} {
					for _, settings := range walkTwinSettings {
						what := fmt.Sprintf("the %s arm, %s, as %s, at %s", kind.Key, form.name, reader.login, settings.name)
						got, sent := fixture.meaningListAs(t, form.target, settings.lowered, reader.login)
						want, _ := twin.meaningListAs(t, form.target, settings.lowered, reader.login)
						if got.exact != want.exact {
							t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
						}
						handed, walked := checkItems(t, what, kind.Key, sent, settings.lowered, reader.readable...)
						approximate = approximate || walked
						cut = cut || handed > walkTwinMergeDepth
					}
				}
			}
			if !approximate {
				t.Errorf("the %s arm's walks at the lowered settings handed up the rows an exact read of the same slices hands up in every form, so no compared read walked approximately", kind.Key)
			}
			if !cut {
				t.Errorf("the %s arm's walks handed up no more rows than the merge keeps (%d) in any form, so no compared read's merge cut", kind.Key, walkTwinMergeDepth)
			}
		}
	})

	t.Run("the related-item check", func(t *testing.T) {
		approximate := false
		for _, statement := range []struct {
			name   string
			filled bool
		}{{"scoped", true}, {"joined", false}} {
			for _, w := range worlds {
				recordEmbeddingProjectKeyFill(t, w.database, statement.filled)
			}
			for _, settings := range walkTwinSettings {
				what := fmt.Sprintf("the check's %s statement at %s", statement.name, settings.name)
				got, sent := fixture.related(t, settings.lowered)
				want, _ := twin.related(t, settings.lowered)
				if got.exact != want.exact {
					t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
				}
				legs := 0
				for _, sql := range sent {
					nodes := fixture.plan(t, sql, settings.lowered)
					if strings.Contains(sql.SQL, "other_project_candidates") {
						legs++
						requireWalkedPartition(t, what+", the cross-project leg", "other_project", nodes, settings.lowered, "side")
						if settings.lowered && fixture.walked(t, sql, "other_project_walk", false) != fixture.walked(t, sql, "other_project_walk", true) {
							approximate = true
						}
						continue
					}
					for _, kind := range []string{"issue", "ask", "message"} {
						requireWalkedPartition(t, what, "meaning_"+kind, nodes, settings.lowered, "home")
					}
				}
				if legs != 1 || len(sent) != 2 {
					t.Errorf("%s sent %d statements, %d of them the cross-project leg, want its meaning statement and the leg", what, len(sent), legs)
				}
			}
		}
		if !approximate {
			t.Errorf("the cross-project leg's walk at the lowered settings handed up the windows an exact read of the same partitions hands up in every statement, so no compared read walked approximately")
		}
		for _, w := range worlds {
			recordEmbeddingProjectKeyFill(t, w.database, true)
		}
	})

	t.Run("search at a past time", func(t *testing.T) {
		for _, kind := range []string{"issue", "ask", "message"} {
			approximate := false
			query := "/api/v1/search/results?q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", searchMaxLimit)
			for _, form := range []struct {
				name, target string
				readable     []string
			}{{"no project", query, []string{"home", "side"}}, {"one project", query + "&project=HOME", []string{"home"}}} {
				for _, settings := range walkTwinSettings {
					what := fmt.Sprintf("the %s arm at the cut, %s, at %s", kind, form.name, settings.name)
					got, sent := fixture.meaningList(t, withAsOf(t, form.target, fixture.cut), settings.lowered)
					want, _ := twin.meaningList(t, withAsOf(t, form.target, twin.cut), settings.lowered)
					if got.exact != want.exact {
						t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
					}
					if _, walked := checkItems(t, what, kind, sent, settings.lowered, form.readable...); walked {
						approximate = true
					}
				}
			}
			if !approximate {
				t.Errorf("the %s arm's walks at the cut at the lowered settings handed up the rows an exact read of the same slices hands up in every form, so no compared read walked approximately", kind)
			}
		}
	})

	t.Run("control: the hidden rows made readable appear in each reader's answer", func(t *testing.T) {
		accessWrite(t, fixture.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, fixture.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		holdsHidden := func(answer walkTwinAnswer) bool {
			return slices.ContainsFunc(answer.named, func(item string) bool { return slices.Contains(fixture.hidden, item) })
		}
		for _, kind := range store.MeaningGraphKinds {
			target := walkTwinPresentForms(kind.Key)[0].target
			if answer, _ := fixture.meaningList(t, target, false); !holdsHidden(answer) {
				t.Errorf("the %s arm answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
			}
			if kind.Key == "document" || kind.Key == "comment" {
				continue
			}
			if answer, _ := fixture.meaningList(t, withAsOf(t, target, fixture.cut), false); !holdsHidden(answer) {
				t.Errorf("the %s arm at the cut answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
			}
		}
		if answer, _ := fixture.related(t, false); !holdsHidden(answer) {
			t.Errorf("the related-item check offers %v once PRIV is public, want an answered question of PRIV among them", answer.named)
		}
	})
}

// walkTwinFullWalkLowered are the related-item check's lowered settings on a walk-twin world's
// lowered server: a graph search that keeps one candidate and reads up to 20 tuples of a partition,
// with the plan settings that keep the planner on the graph walk for a table that small.
var walkTwinFullWalkLowered = append([]string{
	"set local hnsw.ef_search = 1",
	"set local hnsw.max_scan_tuples = 20",
}, searchPlanSettings...)
