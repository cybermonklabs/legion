//go:build testhooks

// The times of a search on a copy of the database, before and after a change. One process serves the
// release's own search (GET /api/v1/search/results through the server's handler) on a unix socket, with read-only
// sessions; a driver asks the servers of two builds in turn. The output holds ids, times and counts alone.
package timesearch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	timedCountStart = "select count(*) from (select 1 from search_items s"
	timedDelay      = 50 * time.Millisecond
	timedDelayed    = 60
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	if os.Getenv("TIMED_ROLE") == "seed" {
		os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
	}
	os.Exit(m.Run())
}

type noVisits struct{ auth.PeopleStore }

func (noVisits) Record(context.Context, string) error { return nil }

type givenVector struct {
	mu       sync.Mutex
	vector   []float32
	identity string
}

func (e *givenVector) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.vector == nil {
		return nil, errors.New("timesearch: this search has no vector")
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = e.vector
	}
	return out, nil
}
func (e *givenVector) Identity() string { return e.identity }
func (e *givenVector) Limits() embed.Limits {
	return embed.Limits{MaxBatchTexts: 96, MaxBatchBytes: 1 << 20, BackgroundTokensPerMinute: 1 << 30}
}
func (e *givenVector) set(vector []float32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.vector = vector
}

type statementTimes struct {
	mu                          sync.Mutex
	began                       time.Time
	delay                       time.Duration
	page, count, read, pageDone time.Duration
	pages, counts               int
	readText                    string
	failed                      map[string]int
}

type timedStatement struct {
	kind string
	at   time.Time
}
type timedKey struct{}

func statementKind(sql string) string {
	switch {
	case strings.Contains(sql, searchkit.SearchHeadlineSelectSQLForTest):
		return "page"
	case strings.HasPrefix(sql, timedCountStart):
		return "count"
	case strings.Contains(sql, "<@>"):
		return "read"
	}
	return ""
}

func (s *statementTimes) start(ctx context.Context, kind string) context.Context {
	s.mu.Lock()
	delay := s.delay
	s.mu.Unlock()
	at := time.Now()
	if kind == "count" && delay > 0 {
		time.Sleep(delay)
	}
	return context.WithValue(ctx, timedKey{}, timedStatement{kind, at})
}

func (s *statementTimes) end(ctx context.Context, err error) {
	one, _ := ctx.Value(timedKey{}).(timedStatement)
	s.mu.Lock()
	defer s.mu.Unlock()
	var refused *pgconn.PgError
	if errors.As(err, &refused) && s.failed != nil {
		s.failed[refused.Code]++
	}
	took := time.Since(one.at)
	switch one.kind {
	case "page":
		s.page, s.pageDone, s.pages = s.page+took, time.Since(s.began), s.pages+1
	case "count":
		s.count, s.counts = s.count+took, s.counts+1
	case "read":
		s.read += took
	}
}

func (s *statementTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	kind := statementKind(data.SQL)
	if kind == "read" {
		s.mu.Lock()
		s.readText += data.SQL + "\n"
		s.mu.Unlock()
	}
	return s.start(ctx, kind)
}
func (s *statementTimes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s.end(ctx, data.Err)
}
func (s *statementTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	kind := ""
	for _, queued := range data.Batch.QueuedQueries {
		if one := statementKind(queued.SQL); one != "" {
			if kind != "" {
				one = "two in one batch"
			}
			kind = one
		}
		if statementKind(queued.SQL) == "read" {
			s.mu.Lock()
			s.readText += queued.SQL + "\n"
			s.mu.Unlock()
		}
	}
	return s.start(ctx, kind)
}
func (*statementTimes) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (s *statementTimes) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	s.end(ctx, data.Err)
}

type asked struct {
	Query  string    `json:"query"`
	Vector []float32 `json:"vector"`
	Delay  bool      `json:"delay"`
}

type answered struct {
	Code        int            `json:"code"`
	MS          float64        `json:"ms"`
	PageReadyMS float64        `json:"page_ready_ms"`
	PageMS      float64        `json:"page_ms"`
	CountMS     float64        `json:"count_ms"`
	ReadMS      float64        `json:"read_ms"`
	Pages       int            `json:"pages"`
	Counts      int            `json:"counts"`
	Failed      map[string]int `json:"failed"`
	Total       int            `json:"total"`
	Reachable   int            `json:"reachable"`
	Capped      bool           `json:"capped"`
	Degraded    string         `json:"degraded"`
	Hits        int            `json:"hits"`
	HitsHash    string         `json:"hits_hash"`
	RanksHash   string         `json:"ranks_hash"`
	ReadText    string         `json:"read_text"`
}

func shortHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:12] }

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func quiet() {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	accesslog.SetOutput(io.Discard)
}

func TestTimedServer(t *testing.T) {
	if os.Getenv("TIMED_ROLE") != "serve" {
		t.Skip("TIMED_ROLE is not serve")
	}
	quiet()
	ctx := t.Context()
	opened, err := store.Open(ctx, os.Getenv("TIMED_DSN"))
	if err != nil {
		t.Fatalf("open: %T", err)
	}
	defer opened.Pool.Close()
	times := &statementTimes{}
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = "timesearch"
		config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
		config.ConnConfig.Tracer = times
	})
	var readOnly, model string
	if err := database.Pool.QueryRow(ctx, "show transaction_read_only").Scan(&readOnly); err != nil || readOnly != "on" {
		t.Fatal("the sessions are not read only")
	}
	if err := database.Pool.QueryRow(ctx, "select coalesce((select model from embeddings where kind = 'document_block' and embedding is not null order by embedded_at desc nulls last limit 1), (select model from embeddings where embedding is not null limit 1), 'none')").Scan(&model); err != nil {
		t.Fatalf("the model: %T", err)
	}
	apitest.SeedPeopleOff = true
	embedder := &givenVector{identity: model}
	options := testserver.TestServerOptions{Store: database}
	options.Embedder = embedder
	options.SearchItemsWorkerRuns = true
	options.SearchOneKeywordList = os.Getenv("TIMED_LIST") == "one"
	options.SearchOneListRestricted = options.SearchOneKeywordList
	options.Identity = identity.HeaderIdentity{People: noVisits{}}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	var person, versions string
	if err := database.Pool.QueryRow(ctx, `select coalesce((select email from people where email = 'alice' and member_kind = 'full'),
		(select email from people where member_kind = 'full' and email ~ '^[a-z0-9._-]{1,40}@[a-z0-9.-]{1,38}$' order by email limit 1), ''),
		(select count(*)::text || ' ' || max(version)::text from schema_migrations)`).Scan(&person, &versions); err != nil || person == "" {
		t.Fatalf("no full member to ask as: %T", err)
	}

	stopped := make(chan struct{})
	var once sync.Once
	serve := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stop":
			once.Do(func() { close(stopped) })
			return
		case "/about":
			_ = json.NewEncoder(w).Encode(map[string]string{"versions": versions, "model": shortHash(model), "list": os.Getenv("TIMED_LIST")})
			return
		}
		var ask asked
		if json.NewDecoder(r.Body).Decode(&ask) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		embedder.set(ask.Vector)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/search/results?"+ask.Query, nil)
		request.Header.Set("X-Dispatch-User", person)
		recorder := httptest.NewRecorder()
		times.mu.Lock()
		times.began, times.delay, times.failed = time.Now(), 0, map[string]int{}
		times.page, times.count, times.read, times.pageDone, times.pages, times.counts, times.readText = 0, 0, 0, 0, 0, 0, ""
		if ask.Delay {
			times.delay = timedDelay
		}
		began := times.began
		times.mu.Unlock()
		handler.ServeHTTP(recorder, request.WithContext(ctx))
		took := time.Since(began)
		var page struct {
			Results []struct {
				Kind string          `json:"kind"`
				ID   string          `json:"id"`
				Rank json.RawMessage `json:"rank"`
			} `json:"results"`
			Total       int    `json:"total"`
			Reachable   int    `json:"reachable"`
			TotalCapped bool   `json:"total_capped"`
			Degraded    string `json:"degraded"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &page)
		var rows, ranks strings.Builder
		for _, row := range page.Results {
			fmt.Fprintf(&rows, "%s/%s\n", row.Kind, row.ID)
			fmt.Fprintf(&ranks, "%s\n", row.Rank)
		}
		times.mu.Lock()
		answer := answered{Code: recorder.Code, MS: millis(took), PageReadyMS: millis(times.pageDone), PageMS: millis(times.page),
			CountMS: millis(times.count), ReadMS: millis(times.read), Pages: times.pages, Counts: times.counts, Failed: times.failed,
			Total: page.Total, Reachable: page.Reachable, Capped: page.TotalCapped, Degraded: page.Degraded, Hits: len(page.Results),
			HitsHash: shortHash(rows.String()), RanksHash: shortHash(ranks.String()), ReadText: shortHash(times.readText)}
		times.mu.Unlock()
		_ = json.NewEncoder(w).Encode(answer)
	}
	listener, err := net.Listen("unix", os.Getenv("TIMED_SOCKET"))
	if err != nil {
		t.Fatalf("listen: %T", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(serve), ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	select {
	case <-stopped:
	case <-ctx.Done():
	}
	_ = server.Close()
}

type timedSearch struct {
	ID, Group, Text, Project, Author, Since string
	Kinds                                   []string
	Vector                                  []float32
	Delayed, WordsOnly                      bool
}

func jsonLines(t *testing.T, path string, each func(raw []byte) error) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("a file is missing: %s", filepath.Base(path))
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<26)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		if err := each(lines.Bytes()); err != nil {
			t.Fatalf("a line of %s does not parse", filepath.Base(path))
		}
	}
	if lines.Err() != nil {
		t.Fatalf("%s does not read to its end", filepath.Base(path))
	}
}

func textsOf(value any) []string {
	out := []string{}
	switch held := value.(type) {
	case string:
		for _, one := range strings.Split(held, ",") {
			if one = strings.TrimSpace(one); one != "" {
				out = append(out, one)
			}
		}
	case []any:
		for _, one := range held {
			out = append(out, textsOf(one)...)
		}
	}
	return out
}

func firstText(line map[string]any, names ...string) string {
	for _, name := range names {
		if texts := textsOf(line[name]); len(texts) > 0 && name != "q" {
			return texts[0]
		}
		if text, held := line[name].(string); held && text != "" {
			return text
		}
	}
	return ""
}

func timedSearches(t *testing.T) []timedSearch {
	t.Helper()
	words, vectors := map[string]string{}, map[string][]float32{}
	jsonLines(t, os.Getenv("TIMED_SEARCHES")+"/searches.jsonl", func(raw []byte) error {
		var one struct{ ID, Text, Q, Query string }
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		for _, text := range []string{one.Query, one.Q, one.Text} {
			if text != "" {
				words[one.ID] = text
			}
		}
		return nil
	})
	jsonLines(t, os.Getenv("TIMED_VECTORS"), func(raw []byte) error {
		var one struct {
			ID     string
			Vector []float32
		}
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		vectors[one.ID] = one.Vector
		return nil
	})
	var out []timedSearch
	jsonLines(t, os.Getenv("TIMED_SEARCHES")+"/args.jsonl", func(raw []byte) error {
		var one struct{ ID, Project, Ranked string }
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		if one.Ranked == "" {
			return nil
		}
		if words[one.ID] == "" || vectors[one.ID] == nil {
			return errors.New("no words or no vector")
		}
		out = append(out, timedSearch{ID: one.ID, Group: "saved", Text: words[one.ID], Project: one.Project, Vector: vectors[one.ID], Delayed: len(out) < timedDelayed})
		return nil
	})
	saved := len(out)
	if saved == 0 {
		t.Fatal("UNKNOWN: no saved search was read")
	}
	if path := os.Getenv("TIMED_AUTHORS"); path != "" {
		jsonLines(t, path, func(raw []byte) error {
			var line map[string]any
			if err := json.Unmarshal(raw, &line); err != nil {
				return err
			}
			one := timedSearch{ID: firstText(line, "id"), Group: "author", Text: firstText(line, "q"), Author: firstText(line, "author"),
				Project: firstText(line, "project"), Since: firstText(line, "updated_since", "since"), Vector: out[len(out)%saved].Vector,
				Delayed: len(out)-saved < timedDelayed}
			for _, name := range []string{"kinds", "kind"} {
				if one.Kinds = textsOf(line[name]); len(one.Kinds) > 0 {
					break
				}
			}
			one.WordsOnly = line["keywords_only"] == true || line["keywords_only"] == "true"
			if one.ID == "" || one.Text == "" || one.Author == "" {
				return errors.New("no id, words or author")
			}
			if vectors[one.ID] != nil {
				one.Vector = vectors[one.ID]
			}
			out = append(out, one)
			return nil
		})
	}
	if os.Getenv("TIMED_GROUP") == "author" {
		out = out[saved:]
	} else {
		out = out[:saved]
	}
	if len(out) == 0 {
		t.Fatal("UNKNOWN: no search of this group was read")
	}
	return out
}

func (s timedSearch) query(keywordsOnly bool) string {
	query := url.Values{"q": {s.Text}, "keywords_only": {strconv.FormatBool(keywordsOnly)}}
	for name, value := range map[string]string{"project": s.Project, "author": s.Author, "updated_since": s.Since} {
		if value != "" {
			query.Set(name, value)
		}
	}
	for _, kind := range s.Kinds {
		query.Add("kind", kind)
	}
	return query.Encode()
}

func TestTimedDriver(t *testing.T) {
	if os.Getenv("TIMED_ROLE") != "drive" {
		t.Skip("TIMED_ROLE is not drive")
	}
	quiet()
	file, err := os.OpenFile(os.Getenv("TIMED_OUT"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal("no output file")
	}
	defer file.Close()
	say := func(line map[string]any) {
		text, _ := json.Marshal(line)
		_, _ = file.Write(append(text, '\n'))
	}
	end, err := time.Parse(time.RFC3339, os.Getenv("TIMED_END"))
	if err != nil {
		t.Fatal("TIMED_END is no time")
	}
	rounds, err := strconv.Atoi(os.Getenv("TIMED_ROUNDS"))
	if err != nil || rounds < 1 {
		t.Fatal("TIMED_ROUNDS is no number")
	}
	searches := timedSearches(t)
	plainID := regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,80}$`)
	groups := map[string]int{}
	for _, one := range searches {
		groups[one.Group]++
		if !plainID.MatchString(one.ID) {
			t.Fatal("an id of a search is not plain")
		}
	}
	clients := map[string]*http.Client{}
	for _, arm := range strings.Split(os.Getenv("TIMED_ARMS"), ",") {
		socket := filepath.Join(os.Getenv("TIMED_SOCKETS"), arm)
		clients[arm] = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		}}}
	}
	ask := func(arm string, one timedSearch, keywordsOnly, delay bool) (answered, error) {
		body, _ := json.Marshal(asked{Query: one.query(keywordsOnly), Vector: one.Vector, Delay: delay})
		response, err := clients[arm].Post("http://timed/ask", "application/json", bytes.NewReader(body))
		if err != nil {
			return answered{}, err
		}
		defer response.Body.Close()
		var got answered
		return got, json.NewDecoder(response.Body).Decode(&got)
	}
	defer func() {
		for _, client := range clients {
			if response, err := client.Post("http://timed/stop", "", nil); err == nil {
				response.Body.Close()
			}
		}
	}()
	for arm, client := range clients {
		response, err := client.Get("http://timed/about")
		if err != nil {
			say(map[string]any{"stopped": "a server does not answer", "arm": arm})
			t.Fatalf("a server does not answer: %T", err)
		}
		about := map[string]string{}
		_ = json.NewDecoder(response.Body).Decode(&about)
		response.Body.Close()
		say(map[string]any{"server": arm, "about": about})
		for _, keywordsOnly := range []bool{true, false} {
			got, err := ask(arm, searches[0], keywordsOnly, false)
			say(map[string]any{"first_answer_of": arm, "keywords_only": keywordsOnly, "got": got})
			if err != nil || got.Code != http.StatusOK && len(got.Failed) == 0 || got.Failed["42703"]+got.Failed["42P01"]+got.Failed["42883"]+got.Failed["25006"] > 0 && got.Code != http.StatusOK {
				say(map[string]any{"stopped": "the first search of a server failed", "arm": arm})
				t.Fatal("the first search of a server failed")
			}
		}
	}
	say(map[string]any{"about": "timesearch", "at": time.Now().UTC().Format(time.RFC3339), "searches": groups, "rounds": rounds,
		"end": end.Format(time.RFC3339), "delay_ms": timedDelay.Milliseconds()})
	chance := rand.New(rand.NewPCG(20201, 4896))
	chance.Shuffle(len(searches), func(i, j int) { searches[i], searches[j] = searches[j], searches[i] })
	var longest time.Duration
	for round := 1; round <= rounds; round++ {
		began := time.Now()
		if round > 1 && round%2 == 1 && began.Add(2*longest).After(end) {
			say(map[string]any{"stopped": "no time for two more rounds", "before_round": round, "at": began.UTC().Format(time.RFC3339)})
			break
		}
		for n, one := range searches {
			for _, mode := range []string{"full", "words"} {
				keywordsOnly := mode == "words"
				if one.WordsOnly && !keywordsOnly {
					continue
				}
				if time.Now().After(end) {
					say(map[string]any{"stopped": "the end", "round": round, "n": n, "at": time.Now().UTC().Format(time.RFC3339)})
					return
				}
				lists := []string{"kinds", "one"}
				if chance.IntN(2) == 1 {
					lists = []string{"one", "kinds"}
				}
				for place, list := range lists {
					arms := []string{"before", "after"}
					if (n+round)%2 == 1 {
						arms = []string{"after", "before"}
					}
					if one.Group == "author" {
						arms = []string{"after"}
					}
					if list == "kinds" && round == 1 && (mode == "full" || one.WordsOnly) && one.Delayed {
						at := n % (len(arms) + 1)
						arms = append(arms[:at:at], append([]string{"delayed"}, arms[at:]...)...)
					}
					for turn, side := range arms {
						arm, delay := side+"-"+list, side == "delayed"
						if delay {
							arm = "after-" + list
						}
						got, err := ask(arm, one, keywordsOnly, delay)
						if err != nil {
							say(map[string]any{"stopped": "a server does not answer", "arm": arm, "search": one.ID})
							t.Fatalf("a server does not answer: %T", err)
						}
						say(map[string]any{"round": round, "n": n, "search": one.ID, "group": one.Group, "project": one.Project != "", "kinds": len(one.Kinds), "since": one.Since != "", "mode": mode,
							"list": list, "side": side, "list_place": place, "turn": turn, "got": got})
					}
				}
			}
		}
		longest = max(longest, time.Since(began))
		say(map[string]any{"round_ended": round, "seconds": int(time.Since(began).Seconds())})
	}
	say(map[string]any{"ended": time.Now().UTC().Format(time.RFC3339)})
}
