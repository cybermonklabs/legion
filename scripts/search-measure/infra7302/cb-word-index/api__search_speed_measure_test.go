//go:build measure && speed

package api

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The settings of one run of the speed measurement, each set by the Job's driver beside
// presentIndexSubjectsEnv and presentIndexOutEnv: the arm and the round of a run; the arms, and the
// count of rounds, of them all; the files of the rounds' texts, of the fixed list, of the embedding
// delays and of the items that only a vector arm finds; and how many of the texts each form sends
// untimed before its timed requests, every one where it is not set.
const (
	speedArmEnv     = "DISPATCH_SPEED_ARM"
	speedRoundEnv   = "DISPATCH_SPEED_ROUND"
	speedArmsEnv    = "DISPATCH_SPEED_ARMS"
	speedRoundsEnv  = "DISPATCH_SPEED_ROUNDS"
	speedTextsEnv   = "DISPATCH_SPEED_TEXTS"
	speedListEnv    = "DISPATCH_SPEED_LIST"
	speedDelaysEnv  = "DISPATCH_SPEED_DELAYS"
	speedProofEnv   = "DISPATCH_SPEED_PROOF"
	speedUntimedEnv = "DISPATCH_SPEED_UNTIMED"
)

// The arms: main's build, and the head's with its vector arms on, with them on and its second
// embedding call's delay drawn on its own, and with them off (DISPATCH_MEANING_VECTOR_ARMS=off).
const (
	speedArmMain     = "main"
	speedArmHead     = "head"
	speedArmTwoDraws = "head-two-draws"
	speedArmOff      = "head-arms-off"
)

const (
	// speedVersion is the measurement's version, raised with each change of what a round sends or of
	// how a request is timed, so that two readings of one version compare.
	speedVersion = 3
	// speedTextsLeast is the fewest texts a run sends: a text's delay follows from the text, so a
	// form's p95 over a few texts would be the delay of one of them.
	speedTextsLeast = 200
	// speedVectors is how many stored vectors the texts take theirs from.
	speedVectors = 2000
	// speedProgressEvery is how often a pass over the texts prints a PROGRESS line.
	speedProgressEvery = 30 * time.Second
)

// speedVectorArms is whether arm's server runs the vector arms.
func speedVectorArms(arm string) bool { return arm == speedArmHead || arm == speedArmTwoDraws }

func speedHash(text string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(text))
	return hash.Sum64()
}

// speedDelay is how long an embedding call for text waits, by the rule of loadgen stub-embed's
// -query-delay-draw by-text-second-apart (packages/envoy/loadtest/README.md): the one of delays that
// the first eight bytes of the text's SHA-256 name, or the next eight for a second call with a draw
// of its own. So every build and round waits the same time for the same text. With a fresh draw for
// each call, a build that sends two calls and takes the first would win by chance.
func speedDelay(delays []time.Duration, text string, second bool) time.Duration {
	digest := sha256.Sum256([]byte(text))
	word := digest[:8]
	if second {
		word = digest[8:16]
	}
	return delays[binary.BigEndian.Uint64(word)%uint64(len(delays))]
}

// readSpeedDelays reads a file of delays by the rules of packages/envoy/loadtest/stubembed.go's
// readStubEmbedQueryDelays, which package main keeps to itself.
func readSpeedDelays(t *testing.T, path string) []time.Duration {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read the delays %s names: %v", speedDelaysEnv, err)
	}
	defer func() { _ = file.Close() }()
	var delays []time.Duration
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		us, err := strconv.ParseInt(line, 10, 64)
		if err != nil || us < 0 || us > math.MaxInt64/int64(time.Microsecond) {
			t.Fatalf("%s line %d: %q is not a whole number of microseconds, 0 or more", path, number, line)
		}
		delays = append(delays, time.Duration(us)*time.Microsecond)
	}
	if err := lines.Err(); err != nil || len(delays) == 0 {
		t.Fatalf("%s holds %d times: %v", path, len(delays), err)
	}
	return delays
}

// speedEmbedder answers a listed text with its vector, after speedDelay of the text
// where waits is set, or with its context's error once that ends.
type speedEmbedder struct {
	identity string
	vectors  map[string][]float32
	delays   []time.Duration
	second   bool
	waits    *atomic.Bool
}

func (e speedEmbedder) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	var wait time.Duration
	for index, text := range texts {
		vector, listed := e.vectors[text]
		if !listed {
			return nil, fmt.Errorf("the speed measurement gives %q no vector", text)
		}
		vectors[index] = vector
		if e.waits.Load() {
			wait = max(wait, speedDelay(e.delays, text, e.second))
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return vectors, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e speedEmbedder) Identity() string { return e.identity }

func (e speedEmbedder) Limits() embed.Limits { return embed.Limits{MaxBatchTexts: 96} }

// speedStoredVectors gives each of texts a stored vector of its own: the one its hash names among
// speedVectors of model's, or the next that no text before it took.
func speedStoredVectors(t *testing.T, ctx context.Context, conn *pgx.Conn, model string, texts []string) map[string][]float32 {
	t.Helper()
	// The sample sorts every row's key, which on the full seed can take longer than the role's 30 s.
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatalf("lift the statement timeout: %v", err)
	}
	rows, err := conn.Query(ctx, `
		select e.embedding::real[]
		  from (select kind, id from embeddings where embedding is not null and model = $1
		         order by md5(kind || '/' || id) limit $2) s
		  join embeddings e using (kind, id)
		 order by md5(e.kind || '/' || e.id)`, model, speedVectors)
	if err != nil {
		t.Fatalf("read the stored vectors of %s: %v", model, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[[]float32])
	if err != nil || len(stored) < len(texts) {
		t.Fatalf("read the stored vectors of %s: %d for %d texts, %v", model, len(stored), len(texts), err)
	}
	vectors := make(map[string][]float32, len(texts))
	taken := make([]bool, len(stored))
	for _, text := range texts {
		at := speedHash(text) % uint64(len(stored))
		for taken[at] {
			at = (at + 1) % uint64(len(stored))
		}
		taken[at], vectors[text] = true, stored[at]
	}
	return vectors
}

// speedForm is one form of search: keywords_only or not, with one project or none.
type speedForm struct {
	keywords bool
	scope    presentIndexScope
}

func (f speedForm) name() string {
	if f.keywords {
		return "keywords"
	}
	return "full"
}

func (f speedForm) target(text string) string {
	search := presentIndexSearch{Q: text}
	if f.keywords {
		search.Filters = map[string]string{"keywords_only": "true"}
	}
	return presentIndexTarget(search, f.scope)
}

func speedScopes(project string) []presentIndexScope {
	return []presentIndexScope{{Name: "one project", Project: project}, {Name: "every project"}}
}

// speedServer is one arm's server and the reader its searches are sent as.
type speedServer struct {
	arm     string
	handler http.Handler
	served  *server
	reader  string
}

// newSpeedServer is presentIndexServer with what arm gives the server (speedArmInput), whose
// second embedding call goes to second where the arm draws it on its own.
func newSpeedServer(t *testing.T, database *store.Store, subjects presentIndexSubjects, embedder, second embed.Embedder) speedServer {
	t.Helper()
	arm := os.Getenv(speedArmEnv)
	deps, err := NewDeps(speedArmInput(t, arm, presentIndexInput(t, database, embedder), second))
	if err != nil {
		t.Fatalf("build the server of the arm %s: %v", arm, err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, served.background().Wait)
	return speedServer{arm: arm, handler: mux, served: served, reader: subjects.Reader}
}

// speedPage is the page both search routes answer: v1 names its hits results, v2 items.
type speedPage struct {
	Results     []displaymodel.SearchResult `json:"results"`
	Items       []displaymodel.SearchResult `json:"items"`
	Total       int                         `json:"total"`
	Reachable   int                         `json:"reachable"`
	TotalCapped bool                        `json:"total_capped"`
	Degraded    string                      `json:"degraded"`
	SearchID    string                      `json:"search_id"`
}

func (p speedPage) hits() []displaymodel.SearchResult { return slices.Concat(p.Results, p.Items) }

// speedAnswer is one request: its time, its page and the record its search stored, with mark, why it
// failed or was degraded, "" where it was neither.
type speedAnswer struct {
	took   time.Duration
	page   speedPage
	record storedSearchRecord
	mark   string
}

// ask sends the search target and reads the record it stored, once that is written.
func (s speedServer) ask(t *testing.T, target string) speedAnswer {
	t.Helper()
	started := time.Now()
	response := dispatchRequest(t, s.handler, http.MethodGet, target, nil, s.reader)
	answer := speedAnswer{took: time.Since(started)}
	s.served.detached.Wait()
	if response.Code != http.StatusOK {
		answer.mark = fmt.Sprintf("failed %d", response.Code)
		t.Logf("%s answered %d %s", target, response.Code, response.Body.String())
		return answer
	}
	answer.page = decodeBody[speedPage](t, response)
	answer.record = oneSearchRecord(t, s.served.deps.Store, "id = $1::uuid", answer.page.SearchID)
	if answer.page.Degraded != "" {
		var cause string
		if err := s.served.deps.Store.Pool.QueryRow(context.Background(),
			`select coalesce(degraded_cause, fallback_reason, 'no cause') from search_records where id = $1::uuid`, answer.page.SearchID).Scan(&cause); err != nil {
			t.Fatalf("read why %s was degraded: %v", target, err)
		}
		answer.mark = fmt.Sprintf("degraded %s: %s", answer.page.Degraded, cause)
	}
	return answer
}

// problem is what shows that the arm did not answer form as it is to, "" where nothing does: the
// record of a full search names the vector arms in its shape where the arm runs them, and no other
// record does. A marked answer shows neither.
func (s speedServer) problem(form speedForm, answer speedAnswer) string {
	vectors := speedVectorArms(s.arm) && !form.keywords
	switch {
	case answer.mark != "":
		return ""
	case strings.HasSuffix(answer.record.Shape, "+vectors") != vectors:
		return fmt.Sprintf("the search record %s names the shape %q, and the arm %s runs the vector arms: %v", answer.record.ID, answer.record.Shape, s.arm, vectors)
	case !form.keywords && answer.record.EmbedUS == nil:
		return fmt.Sprintf("the search record %s holds no embedding time", answer.record.ID)
	}
	return ""
}

func readSpeedFile(t *testing.T, setting string, into any) {
	t.Helper()
	data, err := os.ReadFile(os.Getenv(setting))
	if err != nil {
		t.Fatalf("read the file %s names: %v", setting, err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode the file %s names: %v", setting, err)
	}
}

// readSpeedTexts is the texts the driver chose on the seed (speed-texts.sql), each once and at
// least speedTextsLeast of them.
func readSpeedTexts(t *testing.T) []string {
	t.Helper()
	var listed struct {
		Texts []struct {
			Text string `json:"text"`
		} `json:"texts"`
	}
	readSpeedFile(t, speedTextsEnv, &listed)
	texts := make([]string, len(listed.Texts))
	for index, one := range listed.Texts {
		texts[index] = one.Text
	}
	if distinct := len(slices.Compact(slices.Sorted(slices.Values(texts)))); distinct < speedTextsLeast || distinct != len(texts) {
		t.Fatalf("%s names %d texts, %d of them distinct; the measurement takes at least %d, each once", speedTextsEnv, len(texts), distinct, speedTextsLeast)
	}
	return texts
}

// speedForms is the four forms, with project as the one project.
func speedForms(project string) []speedForm {
	var forms []speedForm
	for _, keywords := range []bool{false, true} {
		for _, scope := range speedScopes(project) {
			forms = append(forms, speedForm{keywords: keywords, scope: scope})
		}
	}
	return forms
}

// speedRequests is every request of a round in the order each arm sends them.
func speedRequests(forms []speedForm, texts []string) []string {
	var requests []string
	for _, form := range forms {
		for _, text := range texts {
			requests = append(requests, form.target(text))
		}
	}
	return requests
}

// TestSearchSpeedStatesItsPlan prints what the rounds are to be before any runs: the measurement's
// version, the arms, the count of rounds, the rounds' requests and the fixed list's, each with its
// hash, which the results and the answers name again, and what stands in for the provider.
func TestSearchSpeedStatesItsPlan(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	texts, list := readSpeedTexts(t), readSpeedList(t)
	requests := speedRequests(speedForms(readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv)).VectorsProject), texts)
	listed := list.requests()
	for _, request := range slices.Concat(requests, listed) {
		t.Log(request)
	}
	t.Logf("cb-search-seed, measurement version %d", speedVersion)
	t.Logf("the rounds: %s of the arms %s; each arm sends in each round the first %d requests above, %d texts in 4 forms; their sha256 is %s",
		os.Getenv(speedRoundsEnv), os.Getenv(speedArmsEnv), len(requests), len(texts), presentIndexHash(strings.Join(requests, "\n")))
	t.Logf("the fixed list, whose answers are compared and not timed: the other %d lines above, %d forms of search, then the related check's items and the windows whose vectors texts have; their sha256 is %s",
		len(listed), len(list.forms()), presentIndexHash(strings.Join(listed, "\n")))
	t.Logf("every arm's embedder is one in this process: it gives each text a vector that the seed stores, under the model identity of the seed's vectors, %q, so a search by meaning finds rows. "+
		"loadgen stub-embed gives a text a hash of it for a vector, which no stored window is within the similarity floor of %v of, so it could time the arms and not show what they find",
		benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv)).Subjects().EmbeddingModel, searchMeaningFloor)
}

// speedResult is one form's requests of one arm in one round, as a PRESENT_RESULT line. Its lists
// hold one entry for each text, in the texts' order: the request's time, the time until its
// embedding was in hand or given up (the record's embed_us), the delay of the search's embedding
// call and, where it is drawn on its own, of the second, and why the answer failed or was degraded.
// Graphs is the walks of all its timed requests.
type speedResult struct {
	Arm            string         `json:"build"`
	Round          string         `json:"phase"`
	Search         string         `json:"search"`
	Scope          string         `json:"scope"`
	Shape          string         `json:"shape"`
	Version        int            `json:"version"`
	RequestsSHA256 string         `json:"requests_sha256"`
	TimesMS        []float64      `json:"times_ms"`
	EmbedMS        []*float64     `json:"embed_ms,omitempty"`
	DrawnMS        []float64      `json:"drawn_ms"`
	SecondMS       []float64      `json:"second_drawn_ms,omitempty"`
	Marks          []string       `json:"marks"`
	Problems       int            `json:"problems"`
	Shapes         map[string]int `json:"shapes"`
	Graphs         speedWalks     `json:"graphs"`
}

// speedAnswers is what one arm answered one form of one set, the fixed list or a round, for
// speed_answers.py to compare with main's: a line of the set's file (openSpeedAnswers).
type speedAnswers struct {
	Arm            string       `json:"build"`
	Set            string       `json:"phase"`
	Search         string       `json:"search"`
	Scope          string       `json:"scope"`
	RequestsSHA256 string       `json:"requests_sha256"`
	Answers        []speedGiven `json:"answers"`
}

// speedGiven is one answer: the text it answers and whether that is one no item holds a word of, why
// it failed or was degraded, the shape its record names, and its hits in order, each its kind, id
// and score and any further columns to compare.
type speedGiven struct {
	Text        string  `json:"text"`
	Wordless    bool    `json:"wordless"`
	Mark        string  `json:"mark,omitempty"`
	Shape       string  `json:"shape,omitempty"`
	Total       int     `json:"total"`
	Reachable   int     `json:"reachable"`
	TotalCapped bool    `json:"total_capped"`
	Hits        [][]any `json:"hits"`
	// Graphs is the walks of this one request, in the fixed list alone.
	Graphs speedWalks `json:"graphs,omitempty"`
}

func (a speedAnswer) given(text string, wordless bool) speedGiven {
	hits := [][]any{}
	for _, hit := range a.page.hits() {
		hits = append(hits, []any{hit.Kind, hit.ID, hit.Rank})
	}
	return speedGiven{Text: text, Wordless: wordless, Mark: a.mark, Shape: a.record.Shape,
		Total: a.page.Total, Reachable: a.page.Reachable, TotalCapped: a.page.TotalCapped, Hits: hits}
}

// openSpeedAnswers is the writer of arm's answers to set, speed-answers-<set>-<arm>.jsonl of
// presentIndexOutEnv.
func openSpeedAnswers(t *testing.T, set, arm string) func(speedAnswers) {
	t.Helper()
	file, err := os.Create(filepath.Join(os.Getenv(presentIndexOutEnv), "speed-answers-"+set+"-"+arm+".jsonl"))
	if err != nil {
		t.Fatalf("create the file of the answers: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	lines := json.NewEncoder(file)
	return func(answers speedAnswers) {
		t.Helper()
		if err := lines.Encode(answers); err != nil {
			t.Fatalf("write the answers: %v", err)
		}
	}
}

// speedUntimed is the texts a form sends before its timed requests (speedUntimedEnv).
func speedUntimed(t *testing.T, texts []string) []string {
	t.Helper()
	value := os.Getenv(speedUntimedEnv)
	if value == "" {
		return texts
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 0 || count > len(texts) {
		t.Fatalf("%s is %q, not a count of the %d texts", speedUntimedEnv, value, len(texts))
	}
	return texts[:count]
}

// speedWalkedGraphs is the graph of embeddings that main's statement can walk for each of its three kinds,
// with the kind of the windows it holds.
var speedWalkedGraphs = map[string]struct{ index, window string }{
	"issue":   {"embeddings_cosine_issue", "issue"},
	"ask":     {"embeddings_cosine_ask_part", "ask_part"},
	"message": {"embeddings_cosine_message_block", "message_block"},
}

// speedWalks is how often each kind's graph (speedWalkedGraphs) was scanned.
type speedWalks map[string]int64

// speedScans reads the scans of one arm's requests, which are sent one at a time. conn reads the
// counts; a backend else reports its scans up to ten seconds late, so each idle connection of
// database's pool, and rerun where the test has one, is made to report them first.
type speedScans struct {
	database    *store.Store
	conn, rerun *pgx.Conn
}

func (s speedScans) settle(t *testing.T) {
	t.Helper()
	const flush = `select pg_stat_force_next_flush()`
	ctx := context.Background()
	for _, idle := range s.database.Pool.AcquireAllIdle(ctx) {
		_, err := idle.Exec(ctx, flush)
		idle.Release()
		if err != nil {
			t.Fatalf("make a connection of the server report its scans: %v", err)
		}
	}
	if s.rerun != nil {
		if _, err := s.rerun.Exec(ctx, flush); err != nil {
			t.Fatalf("make the connection that runs statements again report its scans: %v", err)
		}
	}
}

// walked is how often send scanned each kind's graph.
func (s speedScans) walked(t *testing.T, send func()) speedWalks {
	t.Helper()
	s.settle(t)
	before := speedIndexScans(t, s.conn)
	send()
	s.settle(t)
	after, walks := speedIndexScans(t, s.conn), speedWalks{}
	for kind, graph := range speedWalkedGraphs {
		walks[kind] = after[graph.index] - before[graph.index]
	}
	return walks
}

// sees fails the test where the counts miss a walk of a graph that it forces on rerun, so that a
// request's count of 0 is the planner's choice and no fault of the counting.
func (s speedScans) sees(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for kind, graph := range speedWalkedGraphs {
		walks := s.walked(t, func() {
			if err := pgx.BeginFunc(ctx, s.rerun, func(tx pgx.Tx) error {
				var vector, id string
				if err := tx.QueryRow(ctx, `select embedding::text from embeddings where kind = $1 and embedding is not null limit 1`, graph.window).Scan(&vector); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_bitmapscan = off; set local enable_sort = off`); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select id from embeddings where kind = '`+graph.window+`' and embedding is not null order by embedding <=> $1::vector limit 1`, vector).Scan(&id)
			}); err != nil {
				t.Fatalf("walk the graph of the kind %s: %v", kind, err)
			}
		})
		for other, scans := range walks {
			if (scans > 0) != (other == kind) {
				t.Fatalf("after one forced walk of the graph of the kind %s the counts say %v", kind, walks)
			}
		}
	}
	t.Logf("the counts see a forced walk of each kind's graph and of no other")
}

// speedIndexScans is the scans of each index of embeddings and of meaning_vectors' partitions, the
// partitions' own under one name for all of them.
func speedIndexScans(t *testing.T, conn *pgx.Conn) map[string]int64 {
	t.Helper()
	rows, err := conn.Query(context.Background(), `
		select regexp_replace(indexrelname, '^meaning_vectors_(p_[a-z0-9]+|default)', 'meaning_vectors_*'), sum(idx_scan)::bigint
		  from pg_stat_user_indexes
		 where relid = 'public.embeddings'::regclass
		    or relid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass)
		 group by 1`)
	if err != nil {
		t.Fatalf("read the scans of the vectors' indexes: %v", err)
	}
	scans := map[string]int64{}
	var name string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &count}, func() error { scans[name] = count; return nil }); err != nil {
		t.Fatalf("read the scans of the vectors' indexes: %v", err)
	}
	return scans
}

// writeSpeedScans writes which of those indexes arm scanned in set since before, and how often, as
// speed-scans-<set>-<arm>.json of presentIndexOutEnv, which speed-indexes.sql reads.
func writeSpeedScans(t *testing.T, conn *pgx.Conn, set, arm string, before map[string]int64) {
	t.Helper()
	scanned := map[string]int64{}
	for name, count := range speedIndexScans(t, conn) {
		if more := count - before[name]; more != 0 {
			scanned[name] = more
		}
	}
	line, err := json.Marshal(map[string]any{"build": arm, "scans": scanned})
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Getenv(presentIndexOutEnv), "speed-scans-"+set+"-"+arm+".json"), append(line, '\n'), 0o644)
	}
	if err != nil {
		t.Fatalf("write the scans of the vectors' indexes: %v", err)
	}
	t.Logf("%s scanned these indexes of embeddings and meaning_vectors: %v", arm, scanned)
}

// TestSearchSpeedOnTheSeededDatabase times one arm's searches (GET /api/v1/search) in one round, on
// the restored seed with no load: each text in each form, full and keywords_only, each in the
// largest project and in every project. The embedder waits as production's provider does
// (speedDelay). Before a form's timed requests it sends the untimed ones (speedUntimed), with no
// embedding wait, so that every arm is timed on read pages and open connections. It fails where a
// timed answer shows that the arm did not run as it is to (speedServer.ask).
func TestSearchSpeedOnTheSeededDatabase(t *testing.T) {
	// Not parallel: its times are read against another arm's, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	texts, forms := readSpeedTexts(t), speedForms(subjects.VectorsProject)
	requestsSHA256 := presentIndexHash(strings.Join(speedRequests(forms, texts), "\n"))
	delays := readSpeedDelays(t, os.Getenv(speedDelaysEnv))

	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	embedder := speedEmbedder{identity: runner.Subjects().EmbeddingModel, delays: delays, waits: &atomic.Bool{}}
	embedder.vectors = speedStoredVectors(t, context.Background(), runner.Conn(), embedder.identity, texts)
	second := embedder
	second.second = true
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	server, scans := newSpeedServer(t, database, subjects, embedder, second), speedScans{database: database, conn: runner.Conn()}
	round, scansBefore := os.Getenv(speedRoundEnv), speedIndexScans(t, runner.Conn())

	drawn, secondDrawn := make([]time.Duration, len(texts)), make([]time.Duration, len(texts))
	for index, text := range texts {
		drawn[index], secondDrawn[index] = speedDelay(delays, text, false), speedDelay(delays, text, true)
	}
	untimed, write := speedUntimed(t, texts), openSpeedAnswers(t, round, server.arm)
	pass := func(form speedForm, texts []string, each func(text string, answer speedAnswer)) {
		said := time.Now()
		for index, text := range texts {
			each(text, server.ask(t, form.target(text)))
			if time.Since(said) >= speedProgressEvery {
				said = time.Now()
				t.Logf("PROGRESS %d of %d texts", index+1, len(texts))
			}
		}
	}
	for _, form := range forms {
		t.Logf("PHASE %s in %s: untimed", form.name(), form.scope.Name)
		embedder.waits.Store(false)
		pass(form, untimed, func(string, speedAnswer) {})

		t.Logf("PHASE %s in %s: timed", form.name(), form.scope.Name)
		embedder.waits.Store(true)
		result := speedResult{Arm: server.arm, Round: round, Search: form.name(), Scope: form.scope.Name, Shape: "request",
			Version: speedVersion, RequestsSHA256: requestsSHA256, DrawnMS: presentIndexMillis(drawn), Shapes: map[string]int{}}
		if server.arm == speedArmTwoDraws {
			result.SecondMS = presentIndexMillis(secondDrawn)
		}
		answers := speedAnswers{Arm: server.arm, Set: round, Search: result.Search, Scope: result.Scope, RequestsSHA256: requestsSHA256}
		var times []time.Duration
		marked := 0
		timed := func(text string, answer speedAnswer) {
			times = append(times, answer.took)
			answers.Answers = append(answers.Answers, answer.given(text, false))
			if !form.keywords {
				var inHand *float64
				if us := answer.record.EmbedUS; us != nil {
					ms := float64(*us) / 1000
					inHand = &ms
				}
				result.EmbedMS = append(result.EmbedMS, inHand)
			}
			result.Marks = append(result.Marks, answer.mark)
			if answer.mark != "" {
				marked++
			}
			result.Shapes[cmp.Or(answer.record.Shape, "no record")]++
			if problem := server.problem(form, answer); problem != "" {
				result.Problems++
				t.Errorf("%s: %s", form.target(text), problem)
			}
		}
		result.Graphs = scans.walked(t, func() { pass(form, texts, timed) })
		result.TimesMS = presentIndexMillis(times)
		line, err := json.Marshal(result)
		if err != nil {
			t.Fatalf("encode a result: %v", err)
		}
		t.Logf("PRESENT_RESULT %s", line)
		write(answers)
		t.Logf("%s, %s in %s: p50 %v and p95 %v as measured, %d failed or degraded, %d problems; the search records name the shapes %v; the graphs' scans %v",
			server.arm, form.name(), form.scope.Name, speedQuantile(times, 0.5), speedQuantile(times, 0.95), marked, result.Problems, result.Shapes, result.Graphs)
	}
	writeSpeedScans(t, runner.Conn(), round, server.arm, scansBefore)
	past := 0
	for _, delay := range drawn {
		if delay > speedEmbedBound {
			past++
		}
	}
	t.Logf("the %d texts draw delays of p50 %v and p95 %v; the file's %d delays have p50 %v and p95 %v; %d of the texts draw one past the %v this build gives a query embedding",
		len(texts), speedQuantile(drawn, 0.5), speedQuantile(drawn, 0.95), len(delays), speedQuantile(delays, 0.5), speedQuantile(delays, 0.95), past, speedEmbedBound)
}

// speedQuantile is the nearest-rank quantile, as compare.py's percentile reads it.
func speedQuantile(times []time.Duration, share float64) time.Duration {
	ordered := slices.Sorted(slices.Values(times))
	return ordered[max(1, int(math.Ceil(share*float64(len(ordered)))))-1]
}

// speedProof is what the driver chose on the filled seed (speed-proof.sql): a text no item holds a
// word of, and a comment and a document, each with the window whose vector the text is given.
type speedProof struct {
	Text  string `json:"text"`
	Items []struct {
		Kind   string `json:"kind"`
		ItemID string `json:"id"`
		speedWindow
	} `json:"items"`
}

// TestSearchSpeedArmsFindByMeaningAlone holds an arm that runs the vector arms to finding a comment
// and a document that share no word with the query, whose own window's vector the query has, in one
// project and in every project; and the arm that does not, and main, to finding neither, since
// their statement reads the meaning of keyword candidates' windows alone for those two kinds.
func TestSearchSpeedArmsFindByMeaningAlone(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	var proof speedProof
	readSpeedFile(t, speedProofEnv, &proof)
	if len(proof.Items) != 2 {
		t.Fatalf("%s names %d items, not a comment and a document", speedProofEnv, len(proof.Items))
	}
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	embedder := speedEmbedder{identity: runner.Subjects().EmbeddingModel, vectors: map[string][]float32{}, waits: &atomic.Bool{}}
	server := newSpeedServer(t, benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv)), subjects, embedder, embedder)
	for _, item := range proof.Items {
		embedder.vectors[proof.Text] = speedWindowVector(t, runner.Conn(), embedder.identity, item.speedWindow)
		for _, scope := range speedScopes(subjects.VectorsProject) {
			form := speedForm{scope: scope}
			answer := server.ask(t, form.target(proof.Text))
			hits, problem := answer.page.hits(), cmp.Or(answer.mark, server.problem(form, answer))
			at := slices.IndexFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.Kind == item.Kind && hit.ID == item.ItemID })
			t.Logf("%s, %q in %s: the %s %s, which shares no word with it, is hit %d of %d (0: not found); the search record names the shape %q",
				server.arm, proof.Text, scope.Name, item.Kind, item.ItemID, at+1, len(hits), answer.record.Shape)
			if problem != "" {
				t.Errorf("%s in %s: %s", server.arm, scope.Name, problem)
			}
			if found := at >= 0; found != speedVectorArms(server.arm) {
				t.Errorf("%s in %s: the %s %s was found: %v, want %v, since only a vector arm finds it", server.arm, scope.Name, item.Kind, item.ItemID, found, !found)
			}
		}
	}
}
