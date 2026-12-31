//go:build testhooks

// The reranker's paired comparison on a copy of the database: the release's own search (GET /api/v1/search through the
// server's handler) asked with saved searches in four arms. Every session is read only and nothing of the server's
// background work runs. The embedder answers the saved vector of the search asked. The build's own Azure rerank client
// talks to a stand-in in this process, which records each request (record) or replays Azure's scores (replay). The
// output holds ids, places, counts and times alone; texts stay in COMPARE_STAY, and only seal's ciphertext may leave.
package rerankcopy

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const comparedLimit = "50"

//go:embed build.txt
var comparedCommit string

const (
	armPlain           = "plain"
	armPlainReranked   = "plain_reranked"
	armMeaning         = "meaning"
	armMeaningReranked = "meaning_reranked"
	rerankEndpoint     = "https://rerank.invalid"
)

var allArms = []string{armPlain, armPlainReranked, armMeaning, armMeaningReranked}

type failedStatements struct {
	mu   sync.Mutex
	seen map[string]int
}

func (f *failedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (f *failedStatements) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	var refused *pgconn.PgError
	if !errors.As(data.Err, &refused) {
		return
	}
	name := refused.Code
	if name == "42P01" || name == "42703" || name == "42883" {
		name += " " + refused.Message
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[name]++
}
func (f *failedStatements) take() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := f.seen
	f.seen = map[string]int{}
	return seen
}

func bareError(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return fmt.Sprintf("%T", err)
}

func comparedLines[T any](t *testing.T, path string) []T {
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("a file of the set is missing: %T", err)
	}
	defer file.Close()
	lines, out := bufio.NewScanner(file), []T{}
	lines.Buffer(nil, 1<<26)
	for lines.Scan() {
		var one T
		if json.Unmarshal(lines.Bytes(), &one) != nil {
			t.Fatal("a line of the set does not parse")
		}
		out = append(out, one)
	}
	return out
}

func armOrder(arms []string, n int) []string {
	out := make([]string, len(arms))
	for i := range arms {
		out[i] = arms[(i+n)%len(arms)]
	}
	return out
}

func armHeaders(arm string) map[string]string {
	headers := map[string]string{}
	if arm == armPlainReranked || arm == armMeaningReranked {
		headers[core.RerankerHeader] = "on"
	}
	if arm == armMeaning || arm == armMeaningReranked {
		headers[core.MeaningVectorArmsHeader] = "on"
	}
	return headers
}

type comparedSearch struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Q       string `json:"q"`
	Query   string `json:"query"`
	Project string `json:"project"`
	Ranked  string `json:"ranked"`
}

func TestRerankCopy(t *testing.T) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	accesslog.SetOutput(io.Discard)
	ctx, mode, commit := t.Context(), os.Getenv("COMPARE_MODE"), strings.TrimSpace(comparedCommit)
	if mode == "" {
		t.Skip("COMPARE_MODE is unset")
	}
	stay := os.Getenv("COMPARE_STAY")
	for _, kept := range keptFiles {
		if stay != "" && filepath.Clean(os.Getenv("COMPARE_OUT")) == filepath.Join(stay, kept) {
			t.Fatalf("COMPARE_OUT names %s, a file the program keeps in COMPARE_STAY", kept)
		}
	}
	file, err := os.OpenFile(os.Getenv("COMPARE_OUT"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal("no output file")
	}
	defer file.Close()
	say := func(line map[string]any) {
		line["mode"], line["commit"] = mode, commit
		text, _ := json.Marshal(line)
		_, _ = file.Write(append(text, '\n'))
	}
	stop := func(why string) { say(map[string]any{"STOPPED": why}); t.Fatal("stopped") }
	provider := regexp.MustCompile(`(?i)(api_?key|azure|openai|anthropic|cohere|bedrock|aws_|gemini|embed)`)
	for _, pair := range os.Environ() {
		if name, _, _ := strings.Cut(pair, "="); provider.MatchString(name) {
			stop("the environment has a name of a provider or key")
		}
	}
	if stay == "" {
		stop("COMPARE_STAY names no directory")
	}
	switch mode {
	case "seal":
		sealRecord(t, say, stop, stay)
		return
	case "count", "record", "replay":
	default:
		stop("COMPARE_MODE is not count, record, seal or replay")
	}
	if os.Getenv("COMPARE_LIMIT") != comparedLimit || strconv.Itoa(core.SearchRerankDepth) != comparedLimit {
		stop("COMPARE_LIMIT and the build's rerank depth must both be " + comparedLimit + ", so that every text sent to the reranker is in an answer the program counts")
	}

	opened, err := store.Open(ctx, os.Getenv("COMPARE_DSN"))
	if err != nil {
		stop("open: " + bareError(err))
	}
	defer opened.Pool.Close()
	statements := &failedStatements{seen: map[string]int{}}
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = "rerank-copy"
		config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
		config.ConnConfig.Tracer = statements
	})
	about := map[string]any{"at": time.Now().UTC().Format(time.RFC3339)}
	read := func(name, query string) string {
		var value string
		if err := database.Pool.QueryRow(ctx, query).Scan(&value); err != nil {
			stop(name + ": " + bareError(err))
		}
		about[name] = value
		return value
	}
	if read("read_only", "show transaction_read_only") != "on" {
		stop("the sessions are not read only")
	}
	read("versions", "select count(*)::text || ' ' || max(version)::text from schema_migrations")
	read("values_of_the_column", "select atttypmod::text from pg_attribute where attrelid = 'embeddings'::regclass and attname = 'embedding'")
	person := os.Getenv("COMPARE_PERSON")
	if !regexp.MustCompile(`^[a-z0-9.@_-]{1,80}$`).MatchString(person) {
		stop("COMPARE_PERSON is not a plain address")
	}
	if read("person_is_there", "select (count(*) = 1)::text from people where email = '"+person+"'") != "true" {
		stop("the person who asks is not in the database")
	}
	embedder := &savedVector{}
	embedder.identity = read("model", "select coalesce((select model from embeddings where kind = 'document_block' and embedding is not null order by embedded_at desc nulls last limit 1), 'none')")

	leftOut := map[string]bool{}
	for _, key := range strings.Split(os.Getenv("COMPARE_LEFT_OUT"), ",") {
		if key = strings.TrimSpace(key); key != "" {
			leftOut[key] = true
		}
	}
	if len(leftOut) == 0 {
		stop("COMPARE_LEFT_OUT names no project")
	}
	forbidden := map[string]bool{}
	if path := os.Getenv("COMPARE_FORBIDDEN_SQL"); path != "" {
		statement, err := os.ReadFile(path)
		if err != nil {
			stop("the forbidden items' statement is missing")
		}
		keys := make([]string, 0, len(leftOut))
		for key := range leftOut {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		rows, err := database.Pool.Query(ctx, string(statement), keys)
		if err != nil {
			stop("forbidden items: " + bareError(err))
		}
		for rows.Next() {
			var kind, id string
			if err := rows.Scan(&kind, &id); err != nil {
				stop("forbidden items: " + bareError(err))
			}
			forbidden[kind+"/"+id] = true
		}
		if rows.Err() != nil {
			stop("forbidden items: " + bareError(rows.Err()))
		}
		rows.Close()
	} else if mode != "count" {
		stop("COMPARE_FORBIDDEN_SQL names no statement")
	}
	about["forbidden_items"], about["left_out_projects"] = len(forbidden), len(leftOut)
	var candidates, gone map[string]bool
	if mode == "record" {
		var why string
		if candidates, gone, why = readGone(filepath.Join(stay, "candidates.txt"), os.Getenv("COMPARE_GONE")); why != "" {
			stop("UNKNOWN: " + why)
		}
		about["candidates"], about["gone_items"] = len(candidates), len(gone)
	}
	answered := map[string]bool{}

	words := map[string]string{}
	for _, one := range comparedLines[comparedSearch](t, os.Getenv("COMPARE_SEARCHES")+"/searches.jsonl") {
		switch {
		case one.Text != "":
			words[one.ID] = one.Text
		case one.Q != "":
			words[one.ID] = one.Q
		default:
			words[one.ID] = one.Query
		}
	}
	searches := []comparedSearch{}
	for _, one := range comparedLines[comparedSearch](t, os.Getenv("COMPARE_SEARCHES")+"/args.jsonl") {
		if one.Ranked == "" {
			continue
		}
		if one.Text = words[one.ID]; one.Text == "" {
			stop("a search has no text")
		}
		searches = append(searches, one)
	}
	vectors := map[string][]float32{}
	for _, one := range comparedLines[struct {
		ID     string    `json:"id"`
		Model  string    `json:"model"`
		Vector []float32 `json:"vector"`
	}](t, os.Getenv("COMPARE_VECTORS")) {
		if one.Model != embedder.identity {
			stop("a vector's model is not the one stored in embeddings")
		}
		if strconv.Itoa(len(one.Vector)) != about["values_of_the_column"] {
			stop("a vector has another number of values than the column")
		}
		vectors[one.ID] = one.Vector
	}
	for _, one := range searches {
		if vectors[one.ID] == nil {
			stop("a search has no vector")
		}
	}

	stand := &standIn{bodies: map[string][]byte{}}
	arms := []string{armPlain, armMeaning}
	readings := 1
	skipped := map[string]bool{}
	switch mode {
	case "record":
		arms = []string{armPlainReranked, armMeaningReranked}
	case "replay":
		arms = allArms
		readings = 2
		scores, answered, failed, err := replayScores(os.Getenv("COMPARE_ANSWERS"), filepath.Join(stay, "index.jsonl"))
		if err != nil {
			stop("the answers do not read: " + bareError(err))
		}
		stand.replay = scores
		about["answers"], about["answers_failed"], about["texts_scored"] = answered, failed, len(scores)
		for _, name := range []string{"flagged.json", "gone.json"} {
			var left []string
			raw, err := os.ReadFile(filepath.Join(stay, name))
			if err != nil || json.Unmarshal(raw, &left) != nil {
				stop("the list of searches left out in " + name + " does not read")
			}
			for _, id := range left {
				skipped[id] = true
			}
		}
	}
	if n, err := strconv.Atoi(os.Getenv("COMPARE_READINGS")); err == nil && n > 0 {
		readings = n
	}
	about["searches"], about["vectors"], about["readings"], about["arms"] = len(searches), len(vectors), readings, len(arms)
	about["left_out_by_scan"], about["rows_asked"] = len(skipped), os.Getenv("COMPARE_LIMIT")
	say(about)

	apitest.SeedPeopleOff = true
	statements.take()
	handler, served := comparedServer(t, database, embedder)
	timeout := time.Second
	if raw := os.Getenv("COMPARE_RERANK_TIMEOUT"); raw != "" {
		if timeout, err = time.ParseDuration(raw); err != nil {
			stop("COMPARE_RERANK_TIMEOUT is no duration")
		}
	}
	client, err := rerank.NewAzure(rerank.AzureConfig{Endpoint: rerankEndpoint, Deployment: os.Getenv("COMPARE_DEPLOYMENT"), Tokens: fixedToken{}, HTTPClient: &http.Client{Transport: stand}})
	if err != nil {
		stop("the rerank client: " + bareError(err))
	}
	guard := &guarded{inner: client, leftOut: leftOut}
	if mode != "count" {
		api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{Client: guard, Timeout: timeout}
	}
	say(map[string]any{"statements_that_failed_while_the_server_was_made": statements.take()})

	began := time.Now()
	total := map[string]int{}
	missing := map[string]int{}
	goneSearches := map[string]bool{}
	for reading := 1; reading <= readings; reading++ {
		for n, one := range searches {
			if skipped[one.ID] {
				continue
			}
			for _, arm := range armOrder(arms, n+reading) {
				query := url.Values{"q": {one.Text}, "limit": {os.Getenv("COMPARE_LIMIT")}}
				if one.Project != "" {
					query.Set("project", one.Project)
				}
				request := httptest.NewRequest(http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
				request.Header.Set("X-Dispatch-User", person)
				for name, value := range armHeaders(arm) {
					request.Header.Set(name, value)
				}
				response := httptest.NewRecorder()
				embedder.take(vectors[one.ID])
				stand.at(one.ID, arm)
				guard.take()
				at := time.Now()
				handler.ServeHTTP(response, request.WithContext(ctx))
				ms := float64(time.Since(at).Microseconds()) / 1000
				calls, broken := embedder.take(nil), statements.take()
				rerankCalls, rerankMissing := stand.at("", "")
				blocked := guard.take()
				for name, times := range broken {
					missing[name] += times
				}
				var page struct {
					Results []struct {
						Kind  string `json:"kind"`
						ID    string `json:"id"`
						Issue *struct {
							Key string `json:"key"`
						} `json:"issue"`
						Artifact *struct {
							ID string `json:"id"`
						} `json:"artifact"`
						Rank float64 `json:"rank"`
					} `json:"results"`
					Total          int    `json:"total"`
					Reachable      int    `json:"reachable"`
					TotalCapped    bool   `json:"total_capped"`
					Degraded       string `json:"degraded"`
					RerankFallback string `json:"rerank_fallback"`
				}
				line := map[string]any{"search": one.ID, "arm": arm, "n": n, "reading": reading, "http": response.Code, "ms": ms,
					"statements_that_failed": broken, "embedder_calls": calls, "rerank_calls": rerankCalls, "rerank_missing": rerankMissing,
					"rerank_blocked": blocked}
				total["blocked"] += blocked
				total["rerank_calls"] += rerankCalls
				total["rerank_missing"] += rerankMissing
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil {
					total["failed"]++
					line["FAILED"] = true
					say(line)
					continue
				}
				rows, bad := make([][]any, 0, len(page.Results)), 0
				for place, row := range page.Results {
					var issue, artifact any
					if row.Issue != nil {
						issue = row.Issue.Key
						if leftOut[projectOf(row.Issue.Key)] {
							bad++
						}
					}
					if row.Artifact != nil {
						artifact = row.Artifact.ID
					}
					if forbidden[row.Kind+"/"+row.ID] {
						bad++
					}
					item := row.Kind + "/" + row.ID
					answered[item] = true
					if candidates != nil && !candidates[item] {
						total["unchecked_rows"]++
						goneSearches[one.ID] = true
					}
					if gone[item] {
						total["gone_rows"]++
						goneSearches[one.ID] = true
					}
					rows = append(rows, []any{place + 1, row.Kind, row.ID, issue, artifact, row.Rank})
				}
				total["forbidden_rows"] += bad
				if page.RerankFallback != "" {
					total["fallback_"+page.RerankFallback]++
				}
				line["total"], line["reachable"], line["total_capped"], line["degraded"] = page.Total, page.Reachable, page.TotalCapped, page.Degraded != ""
				line["rerank_fallback"], line["forbidden_rows"], line["rows"] = page.RerankFallback, bad, rows
				say(line)
			}
		}
	}
	ended := map[string]any{"ended": time.Now().UTC().Format(time.RFC3339), "seconds": int(time.Since(began).Seconds()),
		"statements_that_failed": missing, "totals": total, "columns_of_rows": []string{"place", "kind", "id", "issue", "document", "rank"}}
	if mode == "record" {
		switch {
		case total["forbidden_rows"] > 0 || total["blocked"] > 0:
			ended["recorded"] = 0
			say(ended)
			stop("an answer or a rerank request held an item of a left-out project, of a hidden conversation or of no project")
		case total["failed"] > 0:
			ended["recorded"] = 0
			say(ended)
			stop("a search failed, so the record would be incomplete")
		}
		left := slices.Sorted(maps.Keys(goneSearches))
		raw, _ := json.Marshal(left)
		if err := os.WriteFile(filepath.Join(stay, "gone.json"), raw, 0o600); err != nil {
			stop("the list of searches left out as gone was not written")
		}
		written, err := writeRecord(filepath.Join(stay, "record.jsonl"), stand, goneSearches)
		if err != nil {
			stop("the record was not written: " + bareError(err))
		}
		ended["recorded"], ended["searches_left_out_as_gone"] = written, len(left)
	}
	if mode == "count" && os.Getenv("COMPARE_WRITE_CANDIDATES") == "1" {
		if why := writeCandidates(stay, os.Getenv("COMPARE_GONE_SQL"), answered, leftOut); why != "" {
			stop(why)
		}
		ended["candidates_written"] = len(answered)
	}
	say(ended)
}

var keptFiles = []string{"record.jsonl", "index.jsonl", "flagged.json", "gone.json", "candidates.txt", "gone_query.sql", "requests.dxrr"}

var candidateShape = regexp.MustCompile(`^(issue|document|comment|ask|message)/[A-Za-z0-9-]{1,80}$`)

const goneSentinel = "comment/00000000-0000-4000-8000-000000000000"

func writeCandidates(stay, template string, answered, leftOut map[string]bool) string {
	query, err := os.ReadFile(template)
	if err != nil || len(answered) == 0 {
		return "COMPARE_GONE_SQL does not read, or no answer held an item"
	}
	items := slices.Sorted(maps.Keys(answered))
	for _, item := range items {
		if !candidateShape.MatchString(item) {
			return "an answer's kind and id do not have the shape of an id"
		}
	}
	keys := slices.Sorted(maps.Keys(leftOut))
	for _, key := range keys {
		if !regexp.MustCompile(`^[A-Z][A-Z0-9]{0,15}$`).MatchString(key) {
			return "a left-out key does not have the shape of a project key"
		}
	}
	if os.WriteFile(filepath.Join(stay, "candidates.txt"), []byte(strings.Join(items, "\n")+"\n"), 0o600) != nil {
		return "the candidates were not written"
	}
	head := "\\set ids '{" + strings.Join(append(slices.Clone(items), goneSentinel), ",") + "}'\n\\set left_out '{" + strings.Join(keys, ",") + "}'\n"
	if os.WriteFile(filepath.Join(stay, "gone_query.sql"), append([]byte(head), query...), 0o600) != nil {
		return "the query was not written"
	}
	return ""
}

func readGone(candidatesPath, gonePath string) (candidates, gone map[string]bool, why string) {
	candidates, gone = map[string]bool{}, map[string]bool{}
	if err := eachLine(candidatesPath, false, func(raw []byte) error {
		if item := strings.TrimSpace(string(raw)); candidateShape.MatchString(item) {
			candidates[item] = true
			return nil
		}
		return errors.New("a candidate does not have the shape of an id")
	}); err != nil || len(candidates) == 0 {
		return nil, nil, "the candidates of the reader's count do not read"
	}
	var lines [][]string
	if err := eachLine(gonePath, false, func(raw []byte) error {
		lines = append(lines, strings.Split(strings.TrimRight(string(raw), "\r\n"), "\t"))
		return nil
	}); err != nil || len(lines) == 0 {
		return nil, nil, "the gone list does not read or is empty"
	}
	last := lines[len(lines)-1]
	if len(last) != 3 || last[0] != "checked" {
		return nil, nil, "the gone list does not end with its checked line, so it may be cut"
	}
	read, readErr := strconv.Atoi(last[1])
	said, saidErr := strconv.Atoi(last[2])
	if readErr != nil || saidErr != nil || said != len(lines)-1 {
		return nil, nil, "the gone list's checked line does not match its lines"
	}
	if read != len(candidates)+1 {
		return nil, nil, fmt.Sprintf("the gone list checked %d ids, and the reader's count gave %d and the control id", read, len(candidates))
	}
	sentinel := false
	for _, fields := range lines[:len(lines)-1] {
		if len(fields) != 3 || fields[0] != "gone" || !candidateShape.MatchString(fields[1]+"/"+fields[2]) {
			return nil, nil, "a line of the gone list is not a gone line"
		}
		if item := fields[1] + "/" + fields[2]; item == goneSentinel {
			sentinel = true
		} else {
			gone[item] = true
		}
	}
	if !sentinel {
		return nil, nil, "the gone list does not name the control id that cannot exist, so the query could not report an item gone"
	}
	if len(gone) >= len(candidates) {
		return nil, nil, "the gone list names every candidate, so the query could not see the items that are there"
	}
	return candidates, gone, ""
}

func writeRecord(path string, stand *standIn, leftOut map[string]bool) (int, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	written := 0
	for _, use := range stand.uses {
		if leftOut[use.Search] {
			continue
		}
		written++
		line, _ := json.Marshal(recordLine{Search: use.Search, Arm: use.Arm, Hash: use.Hash, Body: string(stand.bodies[use.Hash])})
		if _, err := file.Write(append(line, '\n')); err != nil {
			return 0, err
		}
	}
	return written, file.Sync()
}

func sealRecord(t *testing.T, say func(map[string]any), stop func(string), stay string) {
	lines := []recordLine{}
	if err := eachLine(filepath.Join(stay, "record.jsonl"), false, func(raw []byte) error {
		var line recordLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return err
		}
		if hexHash([]byte(line.Body)) != line.Hash {
			return errors.New("a recorded body does not match its hash")
		}
		lines = append(lines, line)
		return nil
	}); err != nil {
		stop("the record does not read: " + bareError(err))
	}
	texts := map[string][]string{}
	longestDocument, longestText, textCount := 0, 0, 0
	for _, line := range lines {
		var body rerankBody
		if err := json.Unmarshal([]byte(line.Body), &body); err != nil {
			stop("a recorded body does not parse")
		}
		if len(texts[line.Search]) == 0 {
			texts[line.Search] = append(texts[line.Search], body.Query)
		}
		for _, document := range body.Documents {
			texts[line.Search] = append(texts[line.Search], document)
			textCount++
			longestDocument = max(longestDocument, len([]rune(document)))
			if _, text, found := strings.Cut(document, "\n"); found {
				longestText = max(longestText, len([]rune(text)))
			}
		}
	}
	flagged, scanned, err := scanForSecrets(os.Getenv("COMPARE_GITLEAKS"), stay, texts)
	if err != nil {
		stop("the credential scan did not run: " + bareError(err))
	}
	rules := map[string]int{}
	skip := map[string]bool{}
	left := []string{}
	for search, found := range flagged {
		skip[search] = true
		left = append(left, search)
		for _, rule := range found {
			rules[rule]++
		}
	}
	sort.Strings(left)
	requests, err := unions(lines, skip)
	if err != nil {
		stop("the requests do not join: " + bareError(err))
	}
	public, err := readPublicKey(os.Getenv("COMPARE_PUBLIC_KEY"))
	if err != nil {
		stop("the public key does not read: " + bareError(err))
	}
	flaggedJSON, _ := json.Marshal(left)
	if err := os.WriteFile(filepath.Join(stay, "flagged.json"), flaggedJSON, 0o600); err != nil {
		stop("the scan's list was not written")
	}
	index, err := os.OpenFile(filepath.Join(stay, "index.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		stop("the index was not written")
	}
	for _, request := range requests {
		line, _ := json.Marshal(indexLine{Search: request.search, Hash: hexHash(request.body), Keys: request.keys})
		_, _ = index.Write(append(line, '\n'))
	}
	if index.Close() != nil {
		stop("the index was not written")
	}
	sealed, err := os.OpenFile(filepath.Join(stay, "requests.dxrr"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		stop("the ciphertext file was not made")
	}
	documents, err := seal(public, requests, sealed)
	if err != nil || sealed.Close() != nil {
		stop("the ciphertext was not written")
	}
	most := 0
	for _, request := range requests {
		most = max(most, len(request.keys))
	}
	say(map[string]any{"searches_recorded": len(texts), "texts_recorded": textCount, "texts_scanned": scanned, "searches_left_out_by_scan": len(left),
		"findings_by_rule": rules, "requests_sealed": len(requests), "documents_sealed": documents, "most_documents_in_a_request": most,
		"longest_document_characters": longestDocument, "longest_text_characters": longestText})
	_ = t
}

func TestRerankCopyRefusesAnotherLimit(t *testing.T) {
	for _, form := range []struct{ limit, want string }{
		{"49", "COMPARE_LIMIT"},
		{"51", "COMPARE_LIMIT"},
		{"", "COMPARE_LIMIT"},
		{"50", "open: "},
	} {
		dir := t.TempDir()
		out := filepath.Join(dir, "out.jsonl")
		command := exec.Command(os.Args[0], "-test.run", "^TestRerankCopy$", "-test.count=1")
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "COMPARE_MODE=record", "COMPARE_OUT=" + out, "COMPARE_STAY=" + dir,
			"COMPARE_LIMIT=" + form.limit, "COMPARE_DSN=postgres://nobody@127.0.0.1:1/none?connect_timeout=2"}
		_ = command.Run()
		text, _ := os.ReadFile(out)
		var line struct {
			Stopped string `json:"STOPPED"`
		}
		_ = json.Unmarshal(bytes.TrimSpace(text), &line)
		if !strings.HasPrefix(line.Stopped, form.want) {
			t.Errorf("with COMPARE_LIMIT=%q the program stopped with %q, want a stop that starts with %q", form.limit, line.Stopped, form.want)
		}
	}
}

func TestRerankCopyKeepsItsOwnFiles(t *testing.T) {
	for _, kept := range keptFiles {
		dir := t.TempDir()
		path := filepath.Join(dir, kept)
		if err := os.WriteFile(path, []byte("kept\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(os.Args[0], "-test.run", "^TestRerankCopy$", "-test.count=1")
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "COMPARE_MODE=record", "COMPARE_OUT=" + filepath.Join(dir, ".", kept), "COMPARE_STAY=" + dir,
			"COMPARE_LIMIT=50", "COMPARE_DSN=postgres://nobody@127.0.0.1:1/none?connect_timeout=2"}
		err := command.Run()
		text, _ := os.ReadFile(path)
		if err == nil || string(text) != "kept\n" {
			t.Errorf("with COMPARE_OUT on %s the program exited with %v and left %q, want a failure that leaves the file as it was", kept, err, text)
		}
	}
}
