//go:build measure && keywordequal

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The settings of one pass, each set by job.sh: the file of queries (replace.py), the file its
// answers go to (compare.py), the exported snapshot that each read's transaction imports, and "on"
// where the server is to run with DISPATCH_SEARCH_ADDED_ISSUES on.
const (
	keywordEqualQueriesEnv  = "KEYWORD_EQUAL_QUERIES"
	keywordEqualAnswersEnv  = "KEYWORD_EQUAL_ANSWERS"
	keywordEqualSnapshotEnv = "KEYWORD_EQUAL_SNAPSHOT"
	keywordEqualAddedEnv    = "KEYWORD_EQUAL_ADDED_ISSUES"
)

const (
	keywordEqualImport = "set transaction snapshot "
	keywordEqualPerson = "keyword-equal@dispatch.invalid"
	// keywordEqualProgressEvery is how often a pass prints a PROGRESS line, which keeps the Job's
	// step from being stopped as hung.
	keywordEqualProgressEvery = 30 * time.Second
)

// The outcomes of a read. Only keywordEqualOK can pass.
const (
	keywordEqualOK        = "ok"
	keywordEqualNoImport  = "import"
	keywordEqualCancelled = "cancelled"
	keywordEqualFailed    = "failed"
)

type keywordEqualQuery struct {
	Text          string     `json:"text"`
	Project       string     `json:"project"`
	Projects      []string   `json:"projects"`
	NumberProject string     `json:"number_project"`
	Kinds         []string   `json:"kinds"`
	Status        string     `json:"status"`
	Author        string     `json:"author"`
	Since         *time.Time `json:"since"`
	Until         *time.Time `json:"until"`
	Limit         int        `json:"limit"`
	Offset        int        `json:"offset"`
	Reader        struct {
		Restricted bool     `json:"restricted"`
		Sees       []string `json:"sees"`
	} `json:"reader"`
	// Names is the issues of the seed that the text names by key.
	Names []string `json:"names"`
}

// keywordEqualRecord is one record of the sample with the queries drawn for it. A pass over the
// chosen queries has one draw a record. Wants.Key is whether production's page held an issue that
// the query names, null where the record does not say.
type keywordEqualRecord struct {
	ID    string `json:"id"`
	Wants struct {
		Key    *bool `json:"key"`
		Capped bool  `json:"capped"`
	} `json:"wants"`
	Draws []keywordEqualQuery `json:"draws"`
}

type keywordEqualRow struct {
	Kind  string  `json:"kind"`
	ID    string  `json:"id"`
	Score float64 `json:"score"`
}

type keywordEqualAnswer struct {
	ID      string `json:"id"`
	Draw    int    `json:"draw"`
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
	// Path is the read's own choice, wide or narrow.
	Path string `json:"path"`
	// Rows is the page; Read is every row of the BM25 read, "list kind id", in the read's order.
	Rows      []keywordEqualRow `json:"rows"`
	Read      []string          `json:"read"`
	Total     int               `json:"total"`
	Capped    bool              `json:"total_capped"`
	Reachable int               `json:"reachable"`
	Broadened bool              `json:"broadened"`
	// Words and Conditions are whether the build read words to rank by and conditions in the
	// query, and Negated whether a condition excludes.
	Words      bool `json:"words"`
	Conditions bool `json:"conditions"`
	Negated    bool `json:"negated"`
	// KeyTested is whether the page statement holds a named issue to the query's own match
	// (searchNamedKeyMeets), which it does for a query with a quote, an exclusion or an OR.
	KeyTested bool  `json:"key_tested"`
	TookUS    int64 `json:"took_us"`
}

func (a keywordEqualAnswer) names(keys []string) bool {
	return slices.ContainsFunc(a.Rows, func(row keywordEqualRow) bool {
		return row.Kind == "issue" && slices.Contains(keys, row.ID)
	})
}

// keywordEqualSeen is what the statements of one search showed: the values its page statement
// bound, whether its transaction imported the snapshot, and whether a statement was cancelled. A
// broadened second read that is cancelled gives the search no error (readBM25Broadened), so only
// this shows it.
type keywordEqualSeen struct {
	page                string
	arguments           []any
	imported, cancelled bool
}

type (
	keywordEqualSeenKey struct{}
	keywordEqualSQLKey  struct{}
	keywordEqualTracer  struct{}
)

func (keywordEqualTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if seen, ok := ctx.Value(keywordEqualSeenKey{}).(*keywordEqualSeen); ok && data.SQL == seen.page {
		seen.arguments = data.Args
	}
	return context.WithValue(ctx, keywordEqualSQLKey{}, data.SQL)
}

func (keywordEqualTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	seen, ok := ctx.Value(keywordEqualSeenKey{}).(*keywordEqualSeen)
	if !ok {
		return
	}
	sql, _ := ctx.Value(keywordEqualSQLKey{}).(string)
	if data.Err == nil && strings.Contains(sql, keywordEqualImport) {
		seen.imported = true
	}
	if searchStatementEnded(data.Err) {
		seen.cancelled = true
	}
}

type keywordEqualReader struct {
	served *server
	read   store.SearchRead
}

// TestKeywordEqualReadsTheQueries runs one pass of cb-keyword-equal with this build: it answers each
// record's query with the build's own runKeywordSearch, the search that keywords_only=true runs, so
// the reading of the query, the path, the second read, the count and the page statement are all the
// build's. Each read is a transaction of its own, READ ONLY and REPEATABLE READ as the build begins
// it, that imports the snapshot job.sh holds open.
//
// Where a record has several draws, they run in turn until one finds a row and takes the paths the
// record wants. If none does, the first that found a row stands, else the last. A read that fails,
// is cancelled or imports no snapshot stands as it is, so that no draw hides it.
func TestKeywordEqualReadsTheQueries(t *testing.T) {
	// Not parallel: it changes searchKeywordScan.
	records := readKeywordEqualRecords(t, os.Getenv(keywordEqualQueriesEnv))
	snapshot := os.Getenv(keywordEqualSnapshotEnv)
	if snapshot == "" {
		t.Fatalf("set %s to the exported snapshot", keywordEqualSnapshotEnv)
	}
	searchKeywordScan = append(slices.Clip(searchKeywordScan), keywordEqualImport+store.QuoteLiteral(snapshot))

	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Fatalf("set %s to the seed", benchtime.DatabaseURLEnv)
	}
	database := storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, keywordEqualTracer{})
	})
	ctx := context.Background()
	read, err := database.SearchRead(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read how search ranks on this database: %v", err)
	}
	if read.Builtin || read.Missing != 0 {
		t.Fatalf("this build misses a search index on this database, so its reads would not be production's: %+v", read)
	}
	reader := keywordEqualReader{
		served: directServer(Deps{Store: database, SearchAddedIssues: os.Getenv(keywordEqualAddedEnv) == "on"}),
		read:   read,
	}

	file, err := os.Create(os.Getenv(keywordEqualAnswersEnv))
	if err != nil {
		t.Fatalf("create the file %s names: %v", keywordEqualAnswersEnv, err)
	}
	answers := json.NewEncoder(file)
	t.Logf("PHASE read %d records", len(records))
	outcomes, said := map[string]int{}, time.Now()
	for index, record := range records {
		answer := reader.settle(t, ctx, record)
		outcomes[answer.Outcome]++
		if err := answers.Encode(answer); err != nil {
			t.Fatalf("write the answer of %s: %v", record.ID, err)
		}
		if time.Since(said) >= keywordEqualProgressEvery {
			said = time.Now()
			t.Logf("PROGRESS %d of %d records", index+1, len(records))
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close the answers: %v", err)
	}
	t.Logf("read %d records, by outcome %v", len(records), outcomes)
}

func (k keywordEqualReader) settle(t *testing.T, ctx context.Context, record keywordEqualRecord) keywordEqualAnswer {
	t.Helper()
	var kept keywordEqualAnswer
	for draw, query := range record.Draws {
		answer := k.ask(t, ctx, query)
		answer.ID, answer.Draw = record.ID, draw
		switch {
		case answer.Outcome != keywordEqualOK:
			return answer
		case len(answer.Rows) == 0:
			if len(kept.Rows) == 0 {
				kept = answer
			}
			continue
		case (record.Wants.Key == nil || *record.Wants.Key == answer.names(query.Names)) && (!record.Wants.Capped || answer.Capped):
			return answer
		}
		if len(kept.Rows) == 0 {
			kept = answer
		}
	}
	return kept
}

func (k keywordEqualReader) ask(t *testing.T, ctx context.Context, query keywordEqualQuery) keywordEqualAnswer {
	t.Helper()
	parameters := k.parameters(t, query)
	seen := &keywordEqualSeen{page: parameters.keywordStatement()}
	trace := newSearchTrace()
	trace.startStatement(searchStepStatement)
	ctx = withSearchTrace(context.WithValue(withHeldViewer(ctx, parameters.viewer), keywordEqualSeenKey{}, seen), trace)

	started := time.Now()
	response, err := k.served.runKeywordSearch(ctx, parameters, k.served.statementBound())
	answer := keywordEqualAnswer{TookUS: time.Since(started).Microseconds(), Outcome: keywordEqualOK, Rows: []keywordEqualRow{}, Read: []string{}}
	for _, step := range trace.steps {
		if step.Name == searchStepBM25Read {
			answer.Path = step.Path
		}
	}
	switch {
	case !seen.imported:
		answer.Outcome, answer.Error = keywordEqualNoImport, "the transaction imported no snapshot"
	case seen.cancelled:
		answer.Outcome, answer.Error = keywordEqualCancelled, "a statement of the search was cancelled"
	case err != nil:
		answer.Outcome = keywordEqualFailed
	}
	if err != nil {
		answer.Error = err.Error()
	}
	if answer.Outcome != keywordEqualOK {
		return answer
	}
	for _, result := range response.Results {
		answer.Rows = append(answer.Rows, keywordEqualRow{Kind: result.Kind, ID: result.ID, Score: result.Rank})
	}
	answer.Total, answer.Capped, answer.Reachable = response.Total, response.TotalCapped, response.Reachable
	answer.Broadened = response.Query.Broadened
	answer.note(t, parameters, seen.arguments)
	return answer
}

// note reads the BM25 read from the values the page statement bound, at the places
// searchBM25ParamsFor gives them.
func (a *keywordEqualAnswer) note(t *testing.T, parameters searchParameters, arguments []any) {
	t.Helper()
	window, first := searchSince, searchSeenParam
	if parameters.until != nil {
		window, first = searchUntil, searchSeenParamUntil
	}
	p := searchBM25ParamsFor(9, first, window)
	if len(arguments) < p.addIssue {
		t.Fatalf("the page statement bound %d values, fewer than the %d of the BM25 read", len(arguments), p.addIssue)
	}
	text, words, conditions := arguments[0].(string), arguments[p.words-1].(string), arguments[p.must-1].(string)
	lists, kinds, ids := arguments[p.top-1].([]string), arguments[p.top].([]string), arguments[p.top+1].([]string)
	for index := range lists {
		a.Read = append(a.Read, lists[index]+" "+kinds[index]+" "+ids[index])
	}
	a.Words, a.Conditions, a.Negated = words != "", conditions != "", strings.Contains(conditions, "!")
	a.KeyTested = strings.Contains(text, `"`) || a.Negated || strings.Contains(conditions, " | ")
}

// parameters is query as the search route reads it (server.search), for a reader with the reach the
// query gives.
func (k keywordEqualReader) parameters(t *testing.T, query keywordEqualQuery) searchParameters {
	t.Helper()
	kinds, known := parseSearchKinds(query.Kinds)
	if problem := searchTextProblem(query.Text); !known || problem != nil {
		t.Fatalf("the search route refuses the query %+v: %v", query, problem)
	}
	reading := readSearchQuery(query.Text)
	return searchParameters{
		text: query.Text, project: query.Project, projects: query.Projects, numberProject: query.NumberProject,
		status: query.Status, author: query.Author, since: query.Since, until: query.Until, kinds: kinds,
		limit: query.Limit, offset: query.Offset, keywordsOnly: true, reading: &reading,
		builtin: k.read.Builtin, missingIndexes: k.read.Missing,
		who: model.Actor{Kind: "user", ID: keywordEqualPerson},
		viewer: model.Viewer{Person: keywordEqualPerson, Open: !query.Reader.Restricted, Restricted: query.Reader.Restricted,
			Sees: query.Reader.Sees, AnyPrivate: true},
	}
}

func readKeywordEqualRecords(t *testing.T, path string) []keywordEqualRecord {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the queries %s names: %v", keywordEqualQueriesEnv, err)
	}
	defer func() { _ = file.Close() }()
	var records []keywordEqualRecord
	for decoder := json.NewDecoder(bufio.NewReader(file)); decoder.More(); {
		var record keywordEqualRecord
		if err := decoder.Decode(&record); err != nil || len(record.Draws) == 0 {
			t.Fatalf("record %d of %s has %d queries: %v", len(records)+1, path, len(record.Draws), err)
		}
		records = append(records, record)
	}
	if len(records) == 0 {
		t.Fatalf("%s holds no record", path)
	}
	return records
}
