package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestSearchReadsOnCorpus prints the shared buffers, hit and read, that each of the two statements
// that can answer a full search of the present reads on a corpus copy: the fused statement, which
// answers it with its meaning half (it holds an embedding distance, `<=>`), and the keyword
// statement that runHedgedMeaningSearch starts beside it when the meaning half is slow, read from a
// keywords_only search, which runs that same statement every time. It is the measurement of check
// ce-placement-reads of dispatch://INFRA-5540 (root R10 with no reranker set):
// scripts/search-reads-compare.sh copies this file into a base checkout, runs it from the base and
// from this one against the same copy, and compares the two builds' numbers. It sets no bound of
// its own and is env-gated, so CI never runs it. The search read split (search_split_test.go)
// measures the weighted statements of a search at a cut and the related-item check, not these.
//
// It names no statement builder, so it compiles on a base whose builders differ: it records the
// SQL and arguments of every statement the server runs (storetest.TracedStore), takes the search
// statement each request ran by a marker both builds share (`fused_lists as (`), and runs it again
// under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) on a connection of its own, once to warm and once to
// read. The query embedder answers every query with one vector stored in the corpus, under the
// identity most stored vectors carry, so the meaning half reads the stored vectors as a production
// search does.
//
// It prints only numbers and each query's class and SHA-256, never a query's words, an item's
// text, a statement or a plan, so its output is safe to carry out of a copy of production.
func TestSearchReadsOnCorpus(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_BENCH_DATABASE_URL must point at a restored corpus copy")
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes on the corpus database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze the corpus database: %v", err)
	}

	recorder := &searchStatementRecorder{}
	traced := storetest.TracedStore(t, database, recorder)
	handler := newCorpusReadsHandler(t, traced, corpusQueryEmbedder(t, database))

	for _, query := range corpusReadsQueries(t, database) {
		// The fused statement answers a full search. The keyword statement is the one
		// runHedgedMeaningSearch starts only when the meaning half is slow, so a full search need
		// not run it; a keywords_only search runs that same statement (runKeywordSearch) every time.
		for _, form := range []struct{ statement, keywordsOnly string }{{"fused", "false"}, {"keyword", "true"}} {
			recorder.reset()
			response := searchRequest(t, handler, url.Values{
				"q": {query.text}, "limit": {"20"}, "keywords_only": {form.keywordsOnly},
			}.Encode())
			if response.Code != http.StatusOK {
				t.Fatalf("the %s search of the %s query: status=%d", form.statement, query.class, response.Code)
			}
			var body struct {
				Degraded string `json:"degraded"`
				Results  []any  `json:"results"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode the %s search of the %s query: %v", form.statement, query.class, err)
			}
			if body.Degraded != "" {
				t.Fatalf("the %s search of the %s query degraded (%s), so it did not run its own statement",
					form.statement, query.class, body.Degraded)
			}
			if len(body.Results) == 0 {
				t.Fatalf("the %s query has no hit on this database, so it measures no read", query.class)
			}
			statements, err := recorder.searchStatements()
			if err != nil {
				t.Fatalf("the %s search of the %s query: %v", form.statement, query.class, err)
			}
			captured, ok := statements[form.statement]
			if !ok {
				t.Fatalf("the %s search of the %s query ran no %s statement; it ran %d search statements",
					form.statement, query.class, form.statement, len(statements))
			}
			blocks := explainedBlocks(t, database, captured)
			t.Logf("reads: statement=%s query=%s class=%s shared_hit=%d shared_read=%d total=%d rows=%d",
				form.statement, query.hash, query.class, blocks.hit, blocks.read, blocks.hit+blocks.read, blocks.rows)
		}
	}
}

// searchStatementRecorder keeps the SQL and arguments of every statement that holds
// `fused_lists as (`, which both the fused statement and the keyword statement of every build of
// the BM25 read hold.
type searchStatementRecorder struct {
	mu       sync.Mutex
	captured []corpusReadStatement
}

type corpusReadStatement struct {
	sql  string
	args []any
}

func (r *searchStatementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "fused_lists as (") {
		r.mu.Lock()
		r.captured = append(r.captured, corpusReadStatement{sql: data.SQL, args: append([]any(nil), data.Args...)})
		r.mu.Unlock()
	}
	return ctx
}

func (r *searchStatementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *searchStatementRecorder) reset() {
	r.mu.Lock()
	r.captured = nil
	r.mu.Unlock()
}

// searchStatements answers the request's statements by name: "fused" for the one that holds an
// embedding distance and "keyword" for the one that does not. A request that ran two of one kind
// is refused, so a statement cannot be measured in place of another.
func (r *searchStatementRecorder) searchStatements() (map[string]corpusReadStatement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	named := map[string]corpusReadStatement{}
	for _, statement := range r.captured {
		name := "keyword"
		if strings.Contains(statement.sql, "<=>") {
			name = "fused"
		}
		if _, twice := named[name]; twice {
			return nil, fmt.Errorf("the request ran two %s statements", name)
		}
		named[name] = statement
	}
	return named, nil
}

type readBlocks struct{ hit, read, rows int64 }

// explainedBlocks runs statement under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE, FORMAT JSON) twice on
// an untraced connection and answers the second reading: the shared blocks its top node hit and
// read, which count every node below it, plus those that sending its rows read, and its rows.
func explainedBlocks(t *testing.T, database *store.Store, statement corpusReadStatement) readBlocks {
	t.Helper()
	var blocks readBlocks
	for range 2 {
		var raw []byte
		if err := database.Pool.QueryRow(context.Background(),
			"explain (analyze, buffers, serialize, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
			t.Fatalf("explain a search statement: %v", err)
		}
		var plans []struct {
			Plan struct {
				Rows float64 `json:"Actual Rows"`
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Plan"`
			Serialization struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Serialization"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("read a search statement's plan: %v (%d plans)", err, len(plans))
		}
		top := plans[0]
		blocks = readBlocks{
			hit:  int64(top.Plan.Hit + top.Serialization.Hit),
			read: int64(top.Plan.Read + top.Serialization.Read),
			rows: int64(top.Plan.Rows),
		}
	}
	if blocks.hit+blocks.read == 0 {
		t.Fatal("a search statement's plan read no shared block, so it was not read")
	}
	return blocks
}

func newCorpusReadsHandler(t *testing.T, database *store.Store, embedder embed.Embedder) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: testOrigins, Settle: time.Hour,
	})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		Embedder:    embedder,
	})
	if err != nil {
		t.Fatalf("create corpus API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

// corpusEmbedder answers every query with one vector the corpus stores, under the identity most
// stored vectors carry.
type corpusEmbedder struct {
	identity string
	vector   []float32
}

func (e corpusEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for index := range texts {
		vectors[index] = e.vector
	}
	return vectors, nil
}

func (e corpusEmbedder) Identity() string     { return e.identity }
func (e corpusEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func corpusQueryEmbedder(t *testing.T, database *store.Store) embed.Embedder {
	t.Helper()
	ctx := context.Background()
	var identity, text string
	if err := database.Pool.QueryRow(ctx, `
		select model from embeddings where embedding is not null
		 group by model order by count(*) desc, model limit 1`).Scan(&identity); err != nil {
		t.Fatalf("read the corpus's embedder identity: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select embedding::text from embeddings where embedding is not null and model = $1
		 order by kind, id limit 1`, identity).Scan(&text); err != nil {
		t.Fatalf("read a stored vector: %v", err)
	}
	fields := strings.Split(strings.Trim(text, "[]"), ",")
	vector := make([]float32, len(fields))
	for index, field := range fields {
		value, err := strconv.ParseFloat(strings.TrimSpace(field), 32)
		if err != nil {
			t.Fatalf("read a stored vector's value %d: %v", index, err)
		}
		vector[index] = float32(value)
	}
	return corpusEmbedder{identity: identity, vector: vector}
}

type corpusReadsQuery struct{ class, text, hash string }

// corpusReadsQueries answers the five queries of ce-reads, chosen from the corpus's own words so
// each has hits: a common, a medium and a rare word, a five-word question that holds the common
// word, and a sentence of 30 words. The words come from a repeatable 1% sample of search_items,
// so two builds reading one copy choose the same queries; each query prints only its SHA-256.
func corpusReadsQueries(t *testing.T, database *store.Store) []corpusReadsQuery {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select word, ndoc from ts_stat($$
		  select to_tsvector('simple', left(text, 2000)) from search_items tablesample system (1) repeatable (42)
		$$)
		 where length(word) between 4 and 20 and word ~ '^[a-z]+$'
		 order by ndoc desc, word`)
	if err != nil {
		t.Fatalf("read the corpus's words: %v", err)
	}
	type counted struct {
		word string
		ndoc int64
	}
	words, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (counted, error) {
		var c counted
		return c, row.Scan(&c.word, &c.ndoc)
	})
	if err != nil {
		t.Fatalf("read the corpus's words: %v", err)
	}
	if len(words) < 40 {
		t.Fatalf("the sample holds %d words, too few to choose five queries", len(words))
	}
	common, medium := words[0].word, words[len(words)/2].word
	rare := ""
	for index := len(words) - 1; index >= 0 && rare == ""; index-- {
		if words[index].ndoc >= 2 {
			rare = words[index].word
		}
	}
	if rare == "" {
		rare = words[len(words)-1].word
	}
	sentence := make([]string, 0, 30)
	for index := 0; len(sentence) < 30; index++ {
		sentence = append(sentence, words[(len(words)/4+index*7)%len(words)].word)
	}
	chosen := []corpusReadsQuery{
		{class: "common", text: common},
		{class: "medium", text: medium},
		{class: "rare", text: rare},
		{class: "question", text: fmt.Sprintf("how does %s %s work", common, words[len(words)/3].word)},
		{class: "sentence", text: strings.Join(sentence, " ")},
	}
	for index := range chosen {
		sum := sha256.Sum256([]byte(chosen[index].text))
		chosen[index].hash = hex.EncodeToString(sum[:])[:12]
	}
	return chosen
}
