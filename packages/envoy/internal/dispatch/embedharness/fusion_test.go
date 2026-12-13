package embedharness

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// world is a small Dispatch the head's own server serves: a database of its own, the API over it
// with one current embedder, embed.DevClient, and the document service whose block-index tick
// windows what is written.
type world struct {
	rig      harnessRig
	handler  http.Handler
	sets     *vectorsets.Sets
	embedder embed.Embedder
}

const worldURL = "https://dispatch.example"

// worldAgentToken is the world's shared agent token, the credential every search of the test asks
// with, as a copy run's runner asks with its deployment's (copyRunViewer).
const worldAgentToken = "the-worlds-agents"

// newWorld is a world whose server's current embedder is the dev embedder at dimension floats and
// text version version: at text version 1 and 1,536 floats its set is the embeddings store's, as
// main's is, and at any other it is a set of the new store.
func newWorld(t *testing.T, version itemblocks.TextVersion, dimension int) *world {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	embedder := embed.NewDev(dimension)
	sets, err := vectorsets.Register(ctx, database, vectorsets.Setup{Current: &vectorsets.Key{
		Identity: embedder.Identity(), TextVersion: version, Dimension: dimension, Embedder: embedder, Floor: vectorsets.DefaultFloor,
	}})
	if err != nil {
		t.Fatalf("register the world's embedder: %v", err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins(worldURL), Settle: time.Hour})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	people := store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("the world's signing key"), nil)
	if err := people.Record(ctx, "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	agents, err := auth.ParseSharedAgentTokens(worldAgentToken)
	if err != nil {
		t.Fatalf("parse the agents' bearer: %v", err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people}, AgentTokens: agents,
		ServerURL: worldURL, Docs: documents, Events: broker, VectorSets: sets,
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	return &world{rig: harnessRig{database: database, documents: documents}, handler: mux, sets: sets, embedder: embedder}
}

// request sends one request to the world's server as alice, fails the test unless it answers
// want, and decodes the answer into a T.
func request[T any](t *testing.T, w *world, method, target string, body any, want int) T {
	t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			t.Fatalf("encode %s %s: %v", method, target, err)
		}
	}
	sent := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	sent.Header.Set("Content-Type", "application/json")
	sent.Header.Set("X-Dispatch-User", "alice")
	return send[T](t, w, sent, want)
}

// send serves sent on the world's server, fails the test unless it answers want, and decodes the
// answer into a T.
func send[T any](t *testing.T, w *world, sent *http.Request, want int) T {
	t.Helper()
	answer := httptest.NewRecorder()
	w.handler.ServeHTTP(answer, sent)
	if answer.Code != want {
		t.Fatalf("%s %s: status=%d body=%s, want %d", sent.Method, sent.URL, answer.Code, answer.Body.String(), want)
	}
	var value T
	if err := json.Unmarshal(answer.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode the answer of %s %s: %v", sent.Method, sent.URL, err)
	}
	return value
}

// written is what the test reads of a write route's answer: an issue's key, and the id of a
// document, which the upload of a project's document answers under artifact.
type written struct {
	Key      string `json:"key"`
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
}

// The corpus of a world: two projects, whose issues, documents, comments, asks and messages share
// some words with the queries below and not others, so each list of a search holds rows the other
// does not. Every text differs from every other, so no two rows of a list score the same.
func (w *world) seed(t *testing.T) {
	t.Helper()
	post := func(target string, body any) written {
		return request[written](t, w, http.MethodPost, target, body, http.StatusCreated)
	}
	issue := func(project, title, spec string) string {
		return post("/api/v1/issues", map[string]any{"project": project, "title": title, "spec": spec, "force": true}).Key
	}
	for _, project := range []string{"HARN", "OTHR"} {
		post("/api/v1/projects", map[string]string{"key": project, "name": project + " project"})
	}
	lamp := issue("HARN", "Lighthouse lamp rotation schedule",
		"# Rotation\n\nThe lamp turns every twelve seconds through the night.\n\n# Fuel\n\nParaffin is delivered each month by the tender.\n")
	pilots := issue("HARN", "Harbour pilot rota",
		"The pilots rotate weekly. The lamp at the pier head is checked by the duty pilot.\n")
	fog := issue("HARN", "Fog signal maintenance",
		"The fog horn compressor is serviced each spring.\n")
	orchard := issue("OTHR", "Orchard pruning plan",
		"Prune the apple trees in winter. The lamp in the shed needs a new wick.\n")
	post("/api/v1/issues/"+lamp+"/comments", map[string]any{"body": "The lamp rotation gear was oiled today."})
	post("/api/v1/issues/"+fog+"/comments", map[string]any{"body": "Compressor belts replaced, and the fog horn sounds clean."})
	post("/api/v1/issues/"+orchard+"/comments", map[string]any{"body": "A new lamp wick is on order for the shed."})
	post("/api/v1/issues/"+pilots+"/messages", map[string]any{"body": "The duty pilot swapped shifts for the weekend."})
	post("/api/v1/issues/"+fog+"/messages", map[string]any{"body": "Spring service of the compressor is booked."})
	post("/api/v1/issues/"+lamp+"/asks", map[string]any{
		"question": "Which paraffin grade for the lamp?",
		"options":  []map[string]string{{"label": "Standard"}, {"label": "Low sulphur"}},
	})
	handbook := post("/api/v1/projects/HARN/artifacts", map[string]string{
		"name":    "Keeper handbook",
		"content": "# Night watch\n\nThe keeper logs the lamp rotation hourly.\n\n# Storm\n\nIn a storm the fog signal sounds every thirty seconds.\n",
	})
	post("/api/v1/artifacts/"+handbook.Artifact.ID+"/comments", map[string]any{"body": "The storm section should name the fog signal interval."})

	// The walk's two documents, each of 130 sections and so of 130 windows, a heading starting
	// each: either fits the document window budget alone, and the two together do not. The
	// ledger's name holds both words of the walk's query, so the title list holds it, and its text
	// holds them in its first section alone; the register's text holds them in every section, so
	// the body list places it first.
	sections := func(first int, heading, line string) string {
		var text strings.Builder
		for n := first; n < 130; n++ {
			code := string(rune('a'+n/26)) + string(rune('a'+n%26))
			text.WriteString("# " + heading + " " + code + "\n\n" + line + " " + code + " at slack water.\n\n")
		}
		return text.String()
	}
	post("/api/v1/projects/HARN/artifacts", map[string]string{
		"name":    "Beacon ledger",
		"content": "# Beacon ledger\n\nThe beacon ledger opens the watch.\n\n" + sections(1, "Tide", "The gauge read"),
	})
	post("/api/v1/projects/HARN/artifacts", map[string]string{
		"name":    "Tide register",
		"content": sections(0, "Register", "Beacon ledger entry"),
	})

	// The lift's issue, whose spec is its own document, and the 55 comments of the lift's word
	// that rank above both, more than the 50 results a search answers. The spec holds the word in
	// one short section of a long text, so the document's keyword place and the issue's, whose
	// text holds the spec's, fall below every comment's, each comment holding the word once in a
	// shorter text of a length of its own; that section is the document's nearest window, near the
	// word, and the issue's text and the comments' windows hold too many other words to be near it.
	word := func(n int) string { return "k" + string(rune('a'+n/26)) + string(rune('a'+n%26)) }
	var spec strings.Builder
	for n := range 40 {
		spec.WriteString("# Line " + word(n) + "\n\nSurvey line " + word(n) + " climbed ridge " + word(n) + " near camp " + word(n) + ".\n\n")
	}
	spec.WriteString("# Quartz\n\nQuartz seam.\n")
	survey := issue("HARN", "Mineral survey", spec.String())
	for n := range 55 {
		var body strings.Builder
		body.WriteString("Quartz")
		for at := range 20 + n {
			body.WriteString(" " + word(at))
		}
		post("/api/v1/issues/"+survey+"/comments", map[string]any{"body": body.String() + "."})
	}
}

// index gives every owner of the world its windows, as the block-index tick's window arm writes
// them, has the world's embedder embed every row of its server's set through the embedding
// queue, and then settles the world's search_items: it drains their queue and spills every bm25
// index of the database, so that each read of the test after it, the head's searches and the
// harness's reads alike, scores on one state of those indexes. pg_textsearch scores a row still
// in an index's memtable with its exact length and a spilled row with a rounded one (api's
// searchBM25ReadSQL), and a spill can come between two reads with no write between them: the
// lift's comments, whose lengths past 40 tokens differ by one, change places across it.
func (w *world) index(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for pass := 0; ; pass++ {
		tick, err := w.rig.documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("a tick of the block-index reconciliation: %v", err)
		}
		if tick.Windows == 0 && !tick.Full {
			break
		}
		if pass == 30 {
			t.Fatal("thirty ticks of the block-index reconciliation still had work")
		}
	}
	deps := embedqueue.Deps{Store: w.rig.database, Embedder: w.embedder, Set: *w.sets.State().Current}
	for {
		succeeded, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps)
		if err != nil {
			t.Fatalf("embed the world's rows: %v", err)
		}
		if failed > 0 {
			t.Fatalf("the embedding queue failed %d rows", failed)
		}
		if succeeded == 0 || blocked {
			break
		}
	}
	for {
		taken, err := w.rig.database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain the world's search items queue: %v", err)
		}
		if taken < store.SearchItemsQueueBatch {
			break
		}
	}
	if _, err := w.rig.database.Pool.Exec(ctx, `select bm25_spill_index(c.oid::regclass::text)
  from pg_class c join pg_am a on a.oid = c.relam
 where a.amname = 'bm25'`); err != nil {
		t.Fatalf("spill the world's bm25 indexes: %v", err)
	}
}

// searchAnswer is what the test reads of GET /api/v1/search/results.
type searchAnswer struct {
	Results []struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"`
		Owner struct {
			Key     string `json:"key"`
			Project string `json:"project"`
		} `json:"owner"`
		Rank    float64 `json:"rank"`
		BlockID *string `json:"block_id"`
	} `json:"results"`
	Degraded string `json:"degraded"`
}

// search is the world's server's answer to query, as score_set.py's runner asks for it in a copy
// run: with the shared agent token, the query's words and its project, fifty results, and keywords
// alone where keywordsOnly is set.
func (w *world) search(t *testing.T, query Query, keywordsOnly bool) searchAnswer {
	t.Helper()
	parameters := url.Values{"q": {query.Text}, "limit": {"50"}}
	if query.Project != "" {
		parameters.Set("project", query.Project)
	}
	if keywordsOnly {
		parameters.Set("keywords_only", "true")
	}
	sent := httptest.NewRequest(http.MethodGet, "/api/v1/search/results?"+parameters.Encode(), nil)
	sent.Header.Set("Authorization", "Bearer "+worldAgentToken)
	return send[searchAnswer](t, w, sent, http.StatusOK)
}

// results is answer's results as a saved run holds them, as score_set.py's runner writes each
// (quality_run.py's _result): the owner is the issue's key, or a document's project.
func (a searchAnswer) results() []RunResult {
	results := make([]RunResult, len(a.Results))
	for index, hit := range a.Results {
		score := hit.Rank
		result := RunResult{ID: hit.ID, Kind: hit.Kind, Rank: index + 1, Score: &score, BlockID: hit.BlockID}
		if owner := hit.Owner.Key; owner != "" {
			result.Owner = &owner
		} else if owner := hit.Owner.Project; owner != "" && hit.Kind == KindDocument {
			result.Owner = &owner
		}
		results[index] = result
	}
	return results
}

// items is the items of results, in order.
func items(results []RunResult) []Item {
	listed := make([]Item, len(results))
	for index, result := range results {
		listed[index] = result.Item()
	}
	return listed
}

// writeSetDump writes queries as embed-harness.sh's dump-set mode writes a set, and answers the
// file's path.
func writeSetDump(t *testing.T, queries []Query) string {
	t.Helper()
	var dump bytes.Buffer
	lines := json.NewEncoder(&dump)
	if err := lines.Encode(map[string]any{"set": map[string]int{"version": 1, "queries": len(queries)}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range queries {
		filters := map[string]string{}
		if query.Project != "" {
			filters["project"] = query.Project
		}
		if err := lines.Encode(map[string]any{
			"id": query.ID, "text": query.Text, "part": query.Part, "class": query.Class,
			"held_out": query.HeldOut, "filters": filters, "pool": query.Pool,
		}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "set-dump.jsonl")
	if err := os.WriteFile(path, dump.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// storeDigest is a digest of every row of the embeddings store with the vector it holds, which a
// harness run must leave as it found it.
func storeDigest(t *testing.T, database *store.Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::text || ' rows ' || coalesce(md5(string_agg(
			kind || ' ' || id || ' ' || content_hash || ' ' || coalesce(embedded_hash, '') || ' ' || coalesce(model, '') || ' ' || coalesce(embedding::text, ''),
			'|' order by kind, id)), '')
		from embeddings`).Scan(&digest); err != nil {
		t.Fatalf("digest the embeddings store: %v", err)
	}
	return digest
}

// exactRanking is, for each of queries, every item of kinds by set's own vectors, nearest first:
// every row of the set at its cosine similarity as pgvector computes it, an item at its nearest
// row, of the items randomItems draws from, and a query narrowed to a project held to that
// project's items as itemFacts reads them. vectors are the queries' vectors by set's embedder,
// and set names its identity. It reads the set row by row for each query, as no reader of the
// harness does.
func exactRanking(t *testing.T, ctx context.Context, database *store.Store, set vectorsets.Set, queries []Query, vectors [][]float32, kinds []string) [][]Row {
	t.Helper()
	corpus, err := randomItems(ctx, database, defaultSeed, math.MaxInt32)
	if err != nil {
		t.Fatal(err)
	}
	facts, _, err := itemFacts(ctx, database.Pool, corpus)
	if err != nil {
		t.Fatal(err)
	}
	table, match, at := "embeddings", "e.model = $2", any(set.Identity)
	if set.Store == vectorsets.SetRowsStore {
		table, match, at = "embedding_set_rows", "e.set_id = $2 and e.embedded_hash is not null", any(set.ID)
	}
	itemKinds := map[string]string{"issue": KindIssue, "document_block": KindDocument, "comment_block": KindComment, "ask_part": KindAsk, "message_block": KindMessage}
	ranked := make([][]Row, len(queries))
	for index, query := range queries {
		found, err := database.Pool.Query(ctx, `
			select e.kind, split_part(e.id, '#', 1), 1 - (`+vectorsets.OrderExpression(set, "e.embedding", "$1::vector")+`)
			from `+table+` e where e.embedding is not null and `+match, embed.Literal(vectors[index]), at)
		if err != nil {
			t.Fatalf("query %s: read the set's rows: %v", query.ID, err)
		}
		best := map[Item]float64{}
		var rowKind, owner string
		var similarity float64
		if _, err := pgx.ForEachRow(found, []any{&rowKind, &owner, &similarity}, func() error {
			item := Item{Kind: itemKinds[rowKind], ID: owner[strings.LastIndex(owner, "/")+1:]}
			fact, stands := facts[item]
			if !stands || !slices.Contains(kinds, item.Kind) || (query.Project != "" && fact.Project != query.Project) {
				return nil
			}
			if nearer, seen := best[item]; !seen || similarity > nearer {
				best[item] = similarity
			}
			return nil
		}); err != nil {
			t.Fatalf("query %s: read the set's rows: %v", query.ID, err)
		}
		for item, similarity := range best {
			ranked[index] = append(ranked[index], Row{Item: item, Similarity: similarity})
		}
		slices.SortFunc(ranked[index], func(a, b Row) int {
			return cmp.Or(cmp.Compare(b.Similarity, a.Similarity), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
		})
	}
	return ranked
}

// rankingTie is how far apart two cosine similarities may be and still be one: pgvector and the
// harness compute a similarity each in their own float arithmetic, so two items whose similarity
// is the same may come in either order.
const rankingTie = 1e-5

// topOf reports whether got is the count nearest items of exact, a full ranking (exactRanking):
// as many items, each once, each at its place's similarity, so that only items of one similarity
// may stand in each other's places.
func topOf(got []Item, exact []Row, count int) bool {
	want := exact[:min(len(exact), count)]
	if len(got) != len(want) {
		return false
	}
	similarity := make(map[Item]float64, len(exact))
	for _, row := range exact {
		similarity[row.Item] = row.Similarity
	}
	seen := make(map[Item]bool, len(got))
	for index, item := range got {
		at, ranked := similarity[item]
		if !ranked || seen[item] || math.Abs(at-want[index].Similarity) > rankingTie {
			return false
		}
		seen[item] = true
	}
	return true
}

// The queries of the test, each a query of the tuning half but the last:
//
//   - words: words that several items hold, so both lists answer and some rows are in both;
//   - key: an issue's key, which leads the page by the own-key lead;
//   - project: a query narrowed to the other project;
//   - sentence: a question whose words several items hold beside common words, so its keyword-only
//     answer has results, while its meaning list holds items near it by the common words alone,
//     which no keyword list holds: its full answer holds rows its keyword-only answer does not;
//   - unmatched: words no item holds beside common words, so the keywords alone answer nothing,
//     and the full search answers its meaning list alone, place by place;
//   - exclusion: a word and the exclusion of another, whose conditions leave out a row the meaning
//     arms rank near the two words, which takes no place in the full answer;
//   - walk: the words of the walk's two documents (seed), whose keyword-only answer places the one
//     the title list holds ahead of the one the body list places first, so the head's walk of the
//     body list gives the second its meaning and the first none;
//   - lift: the word of the lift's comments, issue and document (seed), whose keyword-only answer
//     is 50 comments, past which the issue and its document stand; the own-window walk gives the
//     document a meaning place that brings it onto the full page, and the head lifts the issue,
//     which has none, right above it;
//   - nothing: a word no item holds;
//   - held: a query of the held-out half, which the harness leaves out.
func worldQueries() []Query {
	return []Query{
		{ID: "words", Text: "lamp rotation", Part: "a", Class: "short", Pool: map[string]int{"issue:HARN-1": 3}},
		{ID: "horn", Text: "fog horn compressor", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "key", Text: "HARN-3", Part: "a", Class: "key", Pool: map[string]int{}},
		{ID: "project", Text: "lamp wick", Part: "a", Class: "short", Project: "OTHR", Pool: map[string]int{}},
		{ID: "sentence", Text: "how often does the keeper sound the fog signal during storms at night", Part: "b", Class: "question", Pool: map[string]int{}},
		{ID: "unmatched", Text: "the zebra crossing at the corner", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "exclusion", Text: "lamp -fog", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "walk", Text: "beacon ledger", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "lift", Text: "quartz", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "nothing", Text: "xylophone", Part: "a", Class: "short", Pool: map[string]int{}},
		{ID: "held", Text: "pilot rota", Part: "a", Class: "short", HeldOut: true, Pool: map[string]int{}},
	}
}

// TestHarnessFusionIsTheHeadsFusion holds the harness's fusion to the head's own search
// (dispatch://INFRA-5538, RC7), on a small database in every run of the suite: for each query,
// the harness's fused list at the set's floor equals the head's full search, hit for hit.
//
// The head's server answers each query twice, by keywords alone and in full, each asked with the
// world's shared agent token, as a copy run's runner asks them. The keyword-only answers go into a
// saved run, as a copy run of main collects them. The harness then runs as it runs on a copy
// (runHarness), as that caller (copyRunViewer): it reads each query's keyword lists and conditions
// once through the head's own bm25 read, with its candidates' times and owners (keywordAnswerOf),
// samples the corpus, reads each item's texts through the head's own window writer and SQL
// functions, embeds them through the candidate's client, ranks each query's meaning list and fuses
// it with the keyword-only answers at each floor. Its fused run at the floor 0.25 must be the
// head's full answers. So must the keyword-only answers fused with the meaning list read through
// the meaning-only rendering of the head's arms, the reading the two controls on a copy make
// (fusedThroughTheArms); and the harness's top 10 must hold the whole of that rendering's as the
// sample control reads it (sampleShare), since here the sample is the corpus.
//
// The sample holds every kind, and the setup's two lists rank it: its meaning run holds only the
// kinds main's meaning statement holds an arm for (meaningListKinds), and its run of documents
// and comments is the exact cosine ranking of those two kinds over the world's set, whose vectors
// are the setup's own. The nearest part of a sample (nearestItems) must be the exact cosine
// ranking over the set of every kind, for the query narrowed to a project too.
//
// It runs in two worlds. In the first the server's set is the embeddings store's, at main's text,
// so the statement read is main's own and the harness's setup is the candidate at text version 1,
// the one candidate of the run, which is also the model of the world's current vectors. In the
// second the server's set is a set of the new store at text version 2 and another size, so the
// rendering is the one of such a set and the harness's setup is the candidate at text version 2,
// with each issue's text at the length the head's own function cuts it at: its texts are then the
// texts the head's writers queued for that set, or the lists would differ. Its candidates are a
// gate run's: the model of the current vectors, which is measured at no step, and the chosen one.
func TestHarnessFusionIsTheHeadsFusion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		version    itemblocks.TextVersion
		dimension  int
		steps      Steps
		candidates string
		setup      func(specRunes int) string
	}{
		{"the embeddings store's set at text version 1", itemblocks.TextOne, embed.DefaultDimension, StepsAll,
			"name=dev,kind=dev,size=1536,current=true",
			func(int) string { return TextOneLabel("dev") }},
		{"a set of the new store at text version 2", itemblocks.TextTwo, 1024, StepsNew,
			"name=production,kind=dev,size=1536,current=true,steps=none\nname=dev,kind=dev,size=1024,steps=new",
			func(specRunes int) string { return LengthLabel("dev", specRunes) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newWorld(t, row.version, row.dimension)
			w.seed(t)
			w.index(t)
			read := *w.sets.State().Current
			identity := w.embedder.Identity()

			set, err := ReadSet(writeSetDump(t, worldQueries()))
			if err != nil {
				t.Fatal(err)
			}
			queries := set.Tuning()
			keywordAnswers, fullAnswers := make([]searchAnswer, len(queries)), make([]searchAnswer, len(queries))
			answered := 200
			keywords := SavedRun{Header: RunHeader{Label: "main", SetVersion: set.Version, Mode: ModeKeywordsOnly, ProgramVersion: "1", Limit: 50}}
			for index, query := range queries {
				keywordAnswers[index], fullAnswers[index] = w.search(t, query, true), w.search(t, query, false)
				if fullAnswers[index].Degraded != "" || keywordAnswers[index].Degraded != "" {
					t.Fatalf("query %s: the head answered degraded (%q, %q)", query.ID, keywordAnswers[index].Degraded, fullAnswers[index].Degraded)
				}
				keywords.Lines = append(keywords.Lines, RunLine{ID: query.ID, Requests: []RunRequest{{At: runTime(time.Now()), Status: &answered}}, Results: keywordAnswers[index].results()})
			}
			keywordsPath := filepath.Join(t.TempDir(), "keywords_only.jsonl.gz")
			if err := WriteSavedRun(keywordsPath, keywords); err != nil {
				t.Fatal(err)
			}
			if keywords, err = ReadSavedRun(keywordsPath); err != nil {
				t.Fatal(err)
			}

			// The scenes the queries stand for, so that a corpus that stopped staging one fails here.
			by := map[string]int{}
			for index, query := range queries {
				by[query.ID] = index
			}
			if answer := fullAnswers[by["key"]]; len(answer.Results) == 0 || answer.Results[0].ID != "HARN-3" || answer.Results[0].Rank < OwnKeyLead {
				t.Fatalf("the query that names HARN-3 answers %+v, want that issue first, at the own-key lead", answer.Results)
			}
			sentence := items(keywordAnswers[by["sentence"]].results())
			added := 0
			for _, item := range items(fullAnswers[by["sentence"]].results()) {
				if !slices.Contains(sentence, item) {
					added++
				}
			}
			if len(sentence) == 0 || added == 0 {
				t.Fatalf("the sentence answers %d results by keywords alone, and %d its keyword-only answer does not hold in full; want some of each", len(sentence), added)
			}
			unmatched := fullAnswers[by["unmatched"]]
			if len(keywordAnswers[by["unmatched"]].Results) != 0 || len(unmatched.Results) == 0 {
				t.Fatalf("the words no item holds answer %d results by keywords alone and %d in full; want none and some", len(keywordAnswers[by["unmatched"]].Results), len(unmatched.Results))
			}
			for place, hit := range unmatched.Results {
				if math.Abs(hit.Rank-1/float64(FusionK+place+1)) > fusionTie {
					t.Fatalf("the words no item holds answer\n%s\nin full; want the meaning list alone, the result at each place p scoring 1/(%d + p)", describe(unmatched.results()), FusionK)
				}
			}
			if len(fullAnswers[by["nothing"]].Results) != 0 {
				t.Fatalf("the word no item holds answers %+v", fullAnswers[by["nothing"]].Results)
			}
			both, meaningOnly := 0, 0
			for index := range queries {
				keywordItems := items(keywordAnswers[index].results())
				for _, item := range items(fullAnswers[index].results()) {
					if slices.Contains(keywordItems, item) {
						both++
					} else {
						meaningOnly++
					}
				}
			}
			if both == 0 || meaningOnly == 0 {
				t.Fatalf("the full answers hold %d rows the keyword-only answers hold too and %d they do not; want some of each", both, meaningOnly)
			}

			// The last two scenes are read through the head's own reads, each as the copy run's
			// caller, who asked every search here.
			viewer, err := copyRunViewer(ctx, w.rig.database)
			if err != nil {
				t.Fatal(err)
			}
			floor, err := FloorOf(vectorsets.DefaultFloor)
			if err != nil {
				t.Fatal(err)
			}
			vectors, err := EmbedTexts(ctx, w.embedder, row.dimension, queryTexts(queries), embed.InputQuery, NewPace(w.embedder.Limits()), 1)
			if err != nil {
				t.Fatal(err)
			}
			statements := meaningOnlyStatements(t, read)
			// The exclusion's full answer holds fewer results than the 50 asked for, and so every
			// hit, and the head's meaning arms rank a row at or above the floor that it does not
			// hold: the query's conditions left that row out of the meaning list.
			exclusion := by["exclusion"]
			armRows, err := meaningOnlyRows(ctx, w.rig.database, statements[false], vectors[exclusion], floor.Value(), identity, "", viewer)
			if err != nil {
				t.Fatalf("query exclusion: %v", err)
			}
			excluded, left := items(fullAnswers[exclusion].results()), 0
			for _, arm := range armRows {
				if !slices.Contains(excluded, arm.Item) {
					left++
				}
			}
			if len(excluded) == 0 || len(excluded) >= 50 || left == 0 {
				t.Fatalf("the exclusion answers\n%s\nin full, and the head's meaning arms rank %v; want fewer than 50 results, and a row of the arms the answer does not hold", describe(fullAnswers[exclusion].results()), armRows)
			}
			// The walk's keyword-only answer is its two documents, the one the title list holds
			// first; its body list places the other first; each has a window at or above the floor
			// and fits the document window budget alone, and the two together do not; and the
			// head's full search gives the body list's first a meaning place and the other none.
			walk := by["walk"]
			page := items(keywordAnswers[walk].results())
			if len(page) != 2 || page[0].Kind != KindDocument || page[1].Kind != KindDocument {
				t.Fatalf("the walk answers %v by keywords alone; want its two documents", page)
			}
			titled, first := page[0], page[1]
			walkLine, _ := keywords.Line(queries[walk].ID)
			lists, _, err := keywordAnswerOf(ctx, w.rig.database, viewer, queries[walk], walkLine)
			if err != nil {
				t.Fatal(err)
			}
			if want := []Item{first, titled}; !slices.Equal(lists.Body, want) {
				t.Fatalf("the walk's body list is %v; want %v, the second of its keyword-only answer first", lists.Body, want)
			}
			windows, err := ownWindowsOf(ctx, w.rig.database, read, identity, vectors[walk], page)
			if err != nil {
				t.Fatal(err)
			}
			budget := contracts.SearchOwnWindowDocumentWindows
			for _, item := range page {
				if nearest, held := windows.Nearest[item]; !held || nearest.Similarity < floor.Value() || windows.Windows[item] > budget {
					t.Fatalf("the walk's document %s has %d windows and its nearest is %+v; want at most %d, and the nearest at or above the floor %s", item.ID, windows.Windows[item], nearest, budget, floor)
				}
			}
			if together := windows.Windows[titled] + windows.Windows[first]; together <= budget {
				t.Fatalf("the walk's documents have %d windows together, which fit the document window budget of %d", together, budget)
			}
			scores := func(answer searchAnswer) map[Item]float64 {
				scored := map[Item]float64{}
				for _, result := range answer.results() {
					scored[result.Item()] = *result.Score
				}
				return scored
			}
			alone, full := scores(keywordAnswers[walk]), scores(fullAnswers[walk])
			if full[first] <= alone[first]+fusionTie || math.Abs(full[titled]-alone[titled]) > fusionTie {
				t.Fatalf("the walk's documents score %v by keywords alone and %v in full; want the body list's first to take a meaning place and the other none", alone, full)
			}
			// The lift's keyword-only answer is a full page of 50 results. Its full answer holds,
			// right above a document of its own, an issue that is neither on that page nor in the
			// head's meaning list but is a candidate of the keyword lists, at exactly the
			// document's score and issueAboveItsDocument; the document is not on that page either,
			// is in the body list the own-window walk takes, has a window at or above the floor and
			// fits the document window budget, and scores above its own keyword places in full.
			lift := by["lift"]
			liftPage := items(keywordAnswers[lift].results())
			liftFull := fullAnswers[lift].results()
			lifted := -1
			for place := 0; place+1 < len(liftFull) && lifted < 0; place++ {
				issue, document := liftFull[place], liftFull[place+1]
				if issue.Kind == KindIssue && document.Kind == KindDocument && document.Owner != nil && *document.Owner == issue.ID &&
					!slices.Contains(liftPage, issue.Item()) && !slices.Contains(liftPage, document.Item()) {
					lifted = place
				}
			}
			if len(liftPage) != 50 || lifted < 0 {
				t.Fatalf("the lift answers %d results by keywords alone, and\n%s\nin full; want 50, and in full an issue right above a document of its own, neither of them among the 50", len(liftPage), describe(liftFull))
			}
			issue, document := liftFull[lifted], liftFull[lifted+1]
			liftLine, _ := keywords.Line(queries[lift].ID)
			liftLists, _, err := keywordAnswerOf(ctx, w.rig.database, viewer, queries[lift], liftLine)
			if err != nil {
				t.Fatal(err)
			}
			liftArms, err := meaningOnlyRows(ctx, w.rig.database, statements[false], vectors[lift], floor.Value(), identity, "", viewer)
			if err != nil {
				t.Fatalf("query lift: %v", err)
			}
			liftWindows, err := ownWindowsOf(ctx, w.rig.database, read, identity, vectors[lift], []Item{document.Item()})
			if err != nil {
				t.Fatal(err)
			}
			_, candidate := liftLists.Own[issue.Item()]
			meant := slices.ContainsFunc(liftArms, func(arm Row) bool { return arm.Item == issue.Item() })
			window, near := liftWindows.Nearest[document.Item()]
			if !candidate || meant || !slices.Contains(liftLists.Body, document.Item()) || !near || window.Similarity < floor.Value() ||
				liftWindows.Windows[document.Item()] > budget || *document.Score <= liftLists.Own[document.Item()]+fusionTie ||
				math.Abs(*issue.Score-*document.Score-issueAboveItsDocument) > fusionTie {
				t.Fatalf("the lift's issue %s scores %v in full, a candidate of the keyword lists %t, in the head's meaning list %t; its document %s scores %v in full and %v by its keyword places, in the body list %t, with %d windows and the nearest %+v; want the issue a candidate outside the meaning list at the document's score and %v, and the document walked, near and raised",
					issue.ID, *issue.Score, candidate, meant, document.ID, *document.Score, liftLists.Own[document.Item()], slices.Contains(liftLists.Body, document.Item()), liftWindows.Windows[document.Item()], window, issueAboveItsDocument)
			}

			var specRunes int
			if err := w.rig.database.Pool.QueryRow(ctx, `select embedding_issue_spec_runes()`).Scan(&specRunes); err != nil {
				t.Fatalf("read the length the head cuts an issue's spec at: %v", err)
			}
			candidates, err := ParseCandidates(row.candidates)
			if err != nil {
				t.Fatal(err)
			}
			before := storeDigest(t, w.rig.database)
			cfg := harnessConfig{
				set: set, out: t.TempDir(), candidates: candidates, specRunes: []int{specRunes},
				sampleSize: 1000, seed: defaultSeed, limit: defaultLimit, keywords: &keywords, viewer: viewer, concurrency: 2,
			}
			runs := runHarness(t, ctx, w.rig, cfg)
			if after := storeDigest(t, w.rig.database); after != before {
				t.Errorf("the harness changed the embeddings store: it held %s, and holds %s", before, after)
			}
			var live int
			if err := w.rig.database.Pool.QueryRow(ctx, `select count(*) from embedding_sets where identity = $1 and dropped_at is null`, harnessSetIdentity).Scan(&live); err != nil || live != 0 {
				t.Errorf("the harness left %d of its vector sets live (%v), want each recorded dropped", live, err)
			}

			setup := row.setup(specRunes)
			wantRuns := 2 + len(FittedFloors()) + 1
			if row.steps == StepsAll {
				wantRuns *= 3
			}
			if len(runs) != wantRuns {
				t.Errorf("the harness wrote %d saved runs, want %d: each setup's meaning list, its list of documents and comments, and its meaning list fused at each fitted floor and the control floor", len(runs), wantRuns)
			}
			fusedRun, err := ReadSavedRun(runs[FloorLabel(setup, floor)])
			if err != nil {
				t.Fatalf("the harness's fused run of %s at the floor %s: %v", setup, floor, err)
			}
			meaningRun, err := ReadSavedRun(runs[setup])
			if err != nil {
				t.Fatalf("the harness's meaning run of %s: %v", setup, err)
			}
			documentsComments, err := ReadSavedRun(runs[DocumentsCommentsLabel(setup)])
			if err != nil {
				t.Fatalf("the harness's run of %s's documents and comments: %v", setup, err)
			}
			if len(fusedRun.Lines) != len(queries) || len(meaningRun.Lines) != len(queries) {
				t.Fatalf("the harness's runs answer %d and %d queries, want the tuning half's %d", len(fusedRun.Lines), len(meaningRun.Lines), len(queries))
			}
			if _, held := fusedRun.Line("held"); held {
				t.Error("the harness answered a query of the held-out half")
			}

			arms := fusedThroughTheArms(t, ctx, w.rig.database, read, identity, viewer, floor.Value(), queries, vectors, keywords)
			head := make([][]Row, len(queries))
			for index, query := range queries {
				want := items(fullAnswers[index].results())
				line, _ := fusedRun.Line(query.ID)
				if got := items(line.Results); !slices.Equal(got, want) {
					t.Errorf("query %s: the harness's fused list at the floor %s is\n%s\nand the head's full search answers\n%s", query.ID, floor, describe(line.Results), describe(fullAnswers[index].results()))
				}
				if got := items(FusedResults(arms[index], defaultLimit)); !slices.Equal(got, want) {
					t.Errorf("query %s: the keyword-only answer fused with the meaning-only rendering of the head's arms is\n%s\nand the head's full search answers\n%s",
						query.ID, describe(FusedResults(arms[index], defaultLimit)), describe(fullAnswers[index].results()))
				}
				if head[index], err = meaningOnlyRows(ctx, w.rig.database, statements[query.Project != ""], vectors[index], floor.Value(), identity, query.Project, *model.ServerViewer); err != nil {
					t.Fatalf("query %s: %v", query.ID, err)
				}
			}
			if mean, counted := sampleShare(queries, head, meaningRun); counted == 0 || mean != 1 {
				t.Errorf("the harness's top %d holds a mean share of %v of the head's meaning top %d over %d queries; want all of it, since the sample is the whole corpus", controlTop, mean, controlTop, counted)
			}

			// The set's rows name the identity of the embedder that wrote them, which the server's
			// state leaves out of the embeddings store's set and copyCurrentSet reads from
			// embedder_active: it is the world's embedder's, in both worlds.
			vectorSet := read
			vectorSet.Identity = identity
			listed, held := meaningListKinds(t), map[string]bool{}
			exact := exactRanking(t, ctx, w.rig.database, vectorSet, queries, vectors, documentCommentKinds)
			for index, query := range queries {
				line, _ := meaningRun.Line(query.ID)
				for _, result := range line.Results {
					held[result.Kind] = true
					if !slices.Contains(listed, result.Kind) {
						t.Errorf("query %s: the harness's meaning run of %s holds the %s %s, and main's meaning statement holds arms for %v alone", query.ID, setup, result.Kind, result.ID, listed)
					}
				}
				line, _ = documentsComments.Line(query.ID)
				for _, result := range line.Results {
					held[result.Kind] = true
				}
				if !topOf(items(line.Results), exact[index], defaultLimit) {
					t.Errorf("query %s: the harness's run of %s's documents and comments is\n%s\nand the exact cosine ranking of the set's documents and comments is %v", query.ID, setup, describe(line.Results), exact[index])
				}
			}
			if len(held) != len(Kinds) {
				t.Errorf("the harness's meaning run and its run of documents and comments of %s hold the kinds %v together, want every kind %v: the sample is the whole corpus", setup, slices.Sorted(maps.Keys(held)), Kinds)
			}

			ranked := make([]RankedQuery, len(queries))
			for index, query := range queries {
				ranked[index] = RankedQuery{Vector: vectors[index], Project: query.Project}
			}
			nearest, _, err := nearestItems(ctx, w.rig.database, vectorSet, ranked, nearestPerQuery)
			if err != nil {
				t.Fatal(err)
			}
			every, ranks := exactRanking(t, ctx, w.rig.database, vectorSet, queries, vectors, Kinds[:]), map[string]bool{}
			for index, query := range queries {
				if !topOf(nearest[index], every[index], nearestPerQuery) {
					t.Errorf("query %s: its %d nearest items by the set's vectors read as\n%v\nand the exact cosine ranking of the set is\n%v", query.ID, nearestPerQuery, nearest[index], every[index])
				}
				for _, row := range every[index] {
					ranks[row.Kind] = true
				}
			}
			if len(ranks) != len(Kinds) || len(every[by["project"]]) == 0 {
				t.Errorf("the exact cosine rankings of the set hold the kinds %v, and %d items for the query narrowed to OTHR; want every kind %v and some: the world no longer stages what the nearest items are held to",
					slices.Sorted(maps.Keys(ranks)), len(every[by["project"]]), Kinds)
			}
			if t.Failed() {
				t.Logf("the world's set is %s; the harness's setup is %s; its runs are in %s", read, setup, strings.TrimSuffix(runs[setup], setup+".jsonl.gz"))
			}
		})
	}
}

func TestHarnessLeavesDeletedDocumentsOutOfItsCorpus(t *testing.T) {
	t.Parallel()
	w := newWorld(t, itemblocks.TextTwo, 1024)
	request[written](t, w, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "DELS", "name": "Document corpus"}, http.StatusCreated)
	document := request[written](t, w, http.MethodPost, "/api/v1/projects/DELS/artifacts",
		map[string]string{"name": "Field notes", "content": "# Field notes\n\nThe keeper counts the burrows.\n"}, http.StatusCreated)
	w.index(t)
	item := Item{Kind: KindDocument, ID: document.Artifact.ID}
	set := *w.sets.State().Current
	set.Identity = w.embedder.Identity()
	vectors, err := w.embedder.Embed(t.Context(), []string{"keeper"}, embed.InputQuery)
	if err != nil {
		t.Fatal(err)
	}
	read := func(when string, want bool) {
		t.Helper()
		sample, err := randomItems(t.Context(), w.rig.database, defaultSeed, 10)
		if err != nil {
			t.Fatal(err)
		}
		if found := slices.Contains(sample, item); found != want {
			t.Errorf("%s: random sample holds the document %t, want %t: %v", when, found, want, sample)
		}
		nearest, _, err := nearestItems(t.Context(), w.rig.database, set, []RankedQuery{{Vector: vectors[0]}}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if found := slices.Contains(nearest[0], item); found != want {
			t.Errorf("%s: nearest items hold the document %t, want %t: %v", when, found, want, nearest[0])
		}
		facts, times, err := itemFacts(t.Context(), w.rig.database.Pool, []Item{item})
		if err != nil {
			t.Fatal(err)
		}
		if _, found := facts[item]; found != want {
			t.Errorf("%s: item facts hold the document %t, want %t: %v", when, found, want, facts)
		}
		if _, found := times[item]; found != want {
			t.Errorf("%s: item times hold the document %t, want %t: %v", when, found, want, times)
		}
	}
	read("before the delete", true)
	sent := httptest.NewRequest(http.MethodDelete, "/api/v1/artifacts/"+item.ID, nil)
	sent.Header.Set("X-Dispatch-User", "alice")
	deleted := httptest.NewRecorder()
	w.handler.ServeHTTP(deleted, sent)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete the document: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	read("after the delete", false)
	request[model.Artifact](t, w, http.MethodPost, "/api/v1/artifacts/"+item.ID+"/restores", nil, http.StatusOK)
	read("after the restore without reindexing", true)
}
