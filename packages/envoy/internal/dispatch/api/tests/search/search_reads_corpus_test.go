//go:build testhooks

package search_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// TestSearchReadsOnCorpus prints the shared buffers, hit and read, that each of the two statements
// that can answer a full search of the present reads on a corpus database: the fused statement, which
// answers it with its meaning half (it holds an embedding distance, `<=>`), and the keyword
// statement that runHedgedMeaningSearch starts beside it when the meaning half is slow, read from a
// keywords_only search, which runs that same statement every time. It is the measurement of check
// ce-placement-reads of dispatch://INFRA-5540 (root R10 with no reranker set):
// scripts/search-reads-compare.sh copies this file into a base checkout, runs it from the base and
// from this one against the same database, and compares the two builds' numbers. It sets no bound of
// its own and is env-gated, so CI never runs it.
//
// It names no statement builder, so it compiles on a base whose builders differ: it records the
// SQL and arguments of every statement the server runs (storetest.TracedStore), takes the search
// statement each request ran by a marker both builds share (`fused_lists as (`), and runs it again
// under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE), once to warm and once to read. Each replay runs in a
// transaction of the kind the server opens (repeatable read, read only) with the settings the
// server sent on that statement's connection after it began its transaction (searchScanSettings
// of searchMeaningScan or searchKeywordScan, and what readScan adds), recorded as sent, less the
// statement timeout, which bounds the time and reads no block. Before each fused replay the test
// reads back every setting of this build's own searchMeaningScan, and of searchKeywordScan before
// each keyword replay, and stops on one that does not hold, so a replay at Postgres's or
// pgvector's defaults cannot be measured.
//
// The query embedder answers every query with one vector stored in the corpus, under the identity
// most stored vectors carry, so the meaning half reads the stored vectors; all five queries read
// the same nearest vectors, which serves a comparison of two builds, not a measure of meaning
// search itself.
//
// It prints only numbers and each query's class and salted SHA-256 (DISPATCH_READS_QUERY_SALT,
// which the script gives both builds), never a query's words, an item's text, a statement or a
// plan, so its output is safe to carry out of a copy of production.
func TestSearchReadsOnCorpus(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_BENCH_DATABASE_URL must point at a disposable corpus database, seeded or restored")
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

	recorder := &searchStatementRecorder{settings: map[*pgx.Conn][]string{}}
	traced := storetest.TracedStore(t, database, recorder)
	handler := newCorpusReadsHandler(t, traced, corpusQueryEmbedder(t, database))
	if response := apitest.SearchRequest(t, handler, url.Values{"q": {"reads"}, "keywords_only": {"true"}}.Encode()); response.Code != http.StatusOK {
		t.Fatalf("the search that drains the queue: status=%d", response.Code)
	}
	if os.Getenv("DISPATCH_READS_ANALYZED") == "" {
		if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
			t.Fatalf("analyze the corpus database: %v", err)
		}
	}

	for _, query := range corpusReadsQueries(t, database) {
		for _, form := range []struct {
			statement, keywordsOnly string
			scan                    []string
		}{{"fused", "false", (*searchkit.SearchMeaningScanForTest)}, {"keyword", "true", (*searchkit.SearchKeywordScanForTest)}} {
			recorder.reset()
			response := apitest.SearchRequest(t, handler, url.Values{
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
			blocks := explainedBlocks(t, database, captured, form.statement, form.scan)
			t.Logf("reads: statement=%s query=%s class=%s shared_hit=%d shared_read=%d total=%d rows=%d",
				form.statement, query.hash, query.class, blocks.hit, blocks.read, blocks.hit+blocks.read, blocks.rows)
		}
	}
}

type searchStatementRecorder struct {
	mu       sync.Mutex
	settings map[*pgx.Conn][]string
	captured []corpusReadStatement
}

type corpusReadStatement struct {
	sql      string
	args     []any
	settings []string
}

func (r *searchStatementRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(strings.TrimSpace(data.SQL))
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.HasPrefix(sql, "begin"):
		r.settings[conn] = nil
	case strings.HasPrefix(sql, "set ") || strings.HasPrefix(sql, "reset "):
		r.settings[conn] = append(r.settings[conn], data.SQL)
	case strings.Contains(data.SQL, "fused_lists as ("):
		r.captured = append(r.captured, corpusReadStatement{
			sql:      data.SQL,
			args:     append([]any(nil), data.Args...),
			settings: append([]string(nil), r.settings[conn]...),
		})
	}
	return ctx
}

func (r *searchStatementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *searchStatementRecorder) reset() {
	r.mu.Lock()
	r.captured = nil
	r.mu.Unlock()
}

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

func explainedBlocks(t *testing.T, database *store.Store, statement corpusReadStatement, name string, scan []string) readBlocks {
	t.Helper()
	var blocks readBlocks
	for range 2 {
		reading, err := explainOnce(database, statement, scan)
		if err != nil {
			t.Fatalf("the %s statement's replay: %v", name, err)
		}
		blocks = reading
	}
	if blocks.hit+blocks.read == 0 {
		t.Fatalf("the %s statement's plan read no shared block, so it was not read", name)
	}
	return blocks
}

func explainOnce(database *store.Store, statement corpusReadStatement, scan []string) (readBlocks, error) {
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return readBlocks{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range replayedSettings(statement.settings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return readBlocks{}, fmt.Errorf("send the recorded settings: %w", err)
		}
	}
	if err := requireScanSettings(ctx, tx, scan); err != nil {
		return readBlocks{}, err
	}
	if err := requireBM25PlanReset(ctx, tx, scan); err != nil {
		return readBlocks{}, err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, serialize, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return readBlocks{}, fmt.Errorf("explain failed: SQLSTATE %s", pgErr.Code)
		}
		return readBlocks{}, errors.New("explain failed")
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
		return readBlocks{}, fmt.Errorf("read the plan: %v (%d plans)", err, len(plans))
	}
	top := plans[0]
	return readBlocks{
		hit:  int64(top.Plan.Hit + top.Serialization.Hit),
		read: int64(top.Plan.Read + top.Serialization.Read),
		rows: int64(top.Plan.Rows),
	}, nil
}

func replayedSettings(recorded []string) []string {
	var replayed []string
	for _, sent := range recorded {
		var kept []string
		for _, part := range strings.Split(sent, ";") {
			if part = strings.TrimSpace(part); part != "" && !strings.Contains(strings.ToLower(part), "statement_timeout") {
				kept = append(kept, part)
			}
		}
		if len(kept) > 0 {
			replayed = append(replayed, strings.Join(kept, "; "))
		}
	}
	return replayed
}

func requireScanSettings(ctx context.Context, tx pgx.Tx, scan []string) error {
	for _, setting := range scan {
		key, want, err := settingKeyValue(setting)
		if err != nil {
			return err
		}
		var got string
		if err := tx.QueryRow(ctx, "select current_setting($1)", key).Scan(&got); err != nil {
			return fmt.Errorf("read %s: %w", key, err)
		}
		if got != want {
			return fmt.Errorf("runs with %s = %s, not the %s its scan sets, so it would not measure what the server runs", key, got, want)
		}
	}
	return nil
}

func settingKeyValue(setting string) (string, string, error) {
	assignment, ok := strings.CutPrefix(strings.TrimSpace(setting), "set local ")
	if !ok {
		return "", "", fmt.Errorf("a scan setting is not `set local`, so its value cannot be proven: %q", setting)
	}
	key, value, ok := strings.Cut(assignment, "=")
	if !ok {
		if key, value, ok = strings.Cut(assignment, " to "); !ok {
			return "", "", fmt.Errorf("a scan setting names no value: %q", setting)
		}
	}
	return strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), "'"), nil
}

func requireBM25PlanReset(ctx context.Context, tx pgx.Tx, scan []string) error {
	for _, setting := range searchkit.SearchBM25PlanSettingsForTest {
		if slices.ContainsFunc(scan, func(set string) bool {
			key, _, err := settingKeyValue(set)
			return err == nil && key == searchkit.SearchBM25PlanSettingsNameForTest(&setting)
		}) {
			continue
		}
		var got, reset string
		if err := tx.QueryRow(ctx, "select current_setting($1), reset_val from pg_settings where name = $1", searchkit.SearchBM25PlanSettingsNameForTest(&setting)).Scan(&got, &reset); err != nil {
			return fmt.Errorf("read %s: %w", searchkit.SearchBM25PlanSettingsNameForTest(&setting), err)
		}
		if got != reset {
			return fmt.Errorf("the page statement runs with %s = %s, not reset to %s, so the BM25 read's plan settings were not cleared before it", searchkit.SearchBM25PlanSettingsNameForTest(&setting), got, reset)
		}
	}
	return nil
}

func newCorpusReadsHandler(t *testing.T, database *store.Store, embedder embed.Embedder) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: time.Hour,
	})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		Embedder:    embedder,
	})
	if err != nil {
		t.Fatalf("create corpus API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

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

func corpusReadsQueries(t *testing.T, database *store.Store) []corpusReadsQuery {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select word, ndoc from ts_stat($$
		  select to_tsvector('simple', left(text, 2000)) from search_items tablesample system (1) repeatable (42)
		$$)
		 where length(word) between 4 and 20 and word ~ '^[a-z]+$'
		   and numnode(plainto_tsquery('english', word)) > 0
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
	shared := 0
	for shared < len(words) && words[shared].ndoc >= 2 {
		shared++
	}
	if shared < 3 || shared == len(words) {
		t.Fatalf("the sample holds %d words in two or more items and %d in one, too few to choose a medium and a rare word",
			shared, len(words)-shared)
	}
	common, medium, rare := words[0].word, words[shared/2].word, words[shared].word
	sentence := make([]string, 0, 30)
	for index := 0; len(sentence) < 30; index++ {
		sentence = append(sentence, words[(len(words)/4+index*7)%len(words)].word)
	}
	chosen := []corpusReadsQuery{
		{class: "common", text: common},
		{class: "medium", text: medium},
		{class: "rare", text: rare},
		{class: "question", text: fmt.Sprintf("how does %s %s work", common, words[shared/3].word)},
		{class: "sentence", text: strings.Join(sentence, " ")},
	}
	salt := os.Getenv("DISPATCH_READS_QUERY_SALT")
	if salt == "" {
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			t.Fatalf("draw a salt for the query hashes: %v", err)
		}
		salt = hex.EncodeToString(random)
	}
	for index := range chosen {
		sum := sha256.Sum256([]byte(salt + "\x00" + chosen[index].text))
		chosen[index].hash = hex.EncodeToString(sum[:])[:12]
	}
	return chosen
}
