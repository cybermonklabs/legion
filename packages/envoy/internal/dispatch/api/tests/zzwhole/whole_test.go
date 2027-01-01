//go:build testhooks

// Package whole_test measures whole searches of this build on a database that exists: one search at a
// time, with the one keyword list, by a server whose sessions are read only. It writes times and counts alone.
package whole_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const wholeApplication = "i7302-whole"
const wholeTrial = "the trial's own"

func TestMain(m *testing.M) {
	if os.Getenv("WHOLE_DATABASE_URL") == "" {
		os.Exit(testserver.RunTests(m))
	}
	accesslog.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// storedVectors gives each text the next stored vector: the model itself is no part of this measure.
type storedVectors struct {
	identity string
	vectors  [][]float32
	next     int
}

func (v *storedVectors) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = v.vectors[v.next%len(v.vectors)]
		v.next++
	}
	return out, nil
}
func (v *storedVectors) Identity() string     { return v.identity }
func (v *storedVectors) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type wholeSearch struct{ words, project string }

// everyone is the reader of the measure of the keyword read alone too: one that sees every row.
var everyone = model.Viewer{Open: true, All: true}

type used struct{ sessions, server float64 }

// processors reads how long the sessions of the server ran on a processor, and how long the whole database server did.
func processors(ctx context.Context, watch *pgx.Conn) (used, error) {
	var ran float64
	var group string
	err := watch.QueryRow(ctx, `select coalesce((select sum(split_part(coalesce(nullif(pg_read_file('/proc/' || pid || '/schedstat', true), ''), '0'), ' ', 1)::numeric) from pg_stat_activity where application_name like $1 || '%'), 0)::float8 / 1e6,
		coalesce(pg_read_file('/sys/fs/cgroup/cpu.stat', true), '')`, wholeApplication).Scan(&ran, &group)
	u := used{sessions: ran}
	if m := regexp.MustCompile(`usage_usec (\d+)`).FindStringSubmatch(group); m != nil {
		n, _ := strconv.ParseFloat(m[1], 64)
		u.server = n / 1000
	}
	return u, err
}

// code is all that a log may hold of an error: its text can name a table of one project, or a word of a search.
func code(err error) string {
	if err == nil {
		return "no error"
	}
	if os.Getenv("WHOLE_DATABASE_URL") == wholeTrial { // made-up rows alone
		return err.Error()
	}
	return strings.TrimSpace(regexp.MustCompile(`SQLSTATE \w+`).FindString(err.Error()) + fmt.Sprintf(" %T", err))
}

func median(v []float64) string {
	if len(v) == 0 {
		return "-"
	}
	s := slices.Sorted(slices.Values(v))
	m := len(s) / 2
	x := s[m]
	if len(s)%2 == 0 {
		x = (s[m-1] + s[m]) / 2
	}
	return strconv.FormatFloat(max(0, x), 'f', 1, 64)
}

var wholeForms = []string{"whole", "words"}

// measure sends each search twice over: with the search by meaning, and by keywords alone.
func measure(t *testing.T, databaseURL, out string, searches []wholeSearch, rounds int, until time.Time) {
	ctx := context.Background()
	at, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the database's address cannot be read")
	}
	query := at.Query()
	query.Set("application_name", wholeApplication)
	query.Set("default_transaction_read_only", "on")
	query.Set("max_parallel_workers_per_gather", "0")
	// The count of a search with conditions asks for 4 workers by itself (searchConditionScan). The time of a worker that ended is in no session's count, so none may start: the plan stays, and the session does the work alone.
	query.Set("max_parallel_workers", "0")
	at.RawQuery = query.Encode()
	database, err := store.Open(ctx, at.String())
	if err != nil {
		t.Fatalf("open the store: %s", code(err))
	}
	defer database.Pool.Close()
	watch, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the watching session: %s", code(err))
	}
	defer func() { _ = watch.Close(ctx) }()
	embedder := &storedVectors{}
	rows, err := watch.Query(ctx, `select model, embedding::text from embeddings where kind = 'issue' and embedding is not null and vector_norm(embedding) > 0 and model = (select model from embeddings where kind = 'issue' and embedding is not null limit 1) limit 300`)
	if err != nil {
		t.Fatalf("read a stored vector: %s", code(err))
	}
	for rows.Next() {
		var text string
		if err := rows.Scan(&embedder.identity, &text); err != nil {
			t.Fatalf("read a stored vector: %s", code(err))
		}
		var vector []float32
		if err := json.Unmarshal([]byte(text), &vector); err != nil {
			t.Fatalf("read a stored vector: %s", code(err))
		}
		embedder.vectors = append(embedder.vectors, vector)
	}
	if err := rows.Err(); err != nil || len(embedder.vectors) == 0 {
		t.Fatalf("%d stored vectors, %s", len(embedder.vectors), code(err))
	}
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database,
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, SearchOneKeywordList: true, SearchItemsWorkerRuns: true, MeaningVectorArms: os.Getenv("WHOLE_ARMS") == "on"}})
	// As the dispatch command sets them: a worker of its own takes the queue of search items, so a search writes nothing there, and a search may take a second connection. The test server would read its halves one after the other.
	*api.ServerSearchBesideWaitForTest(served) = 0
	*api.ServerEmbedBudgetForTest(served) = 0
	origin := searchorigin.FromRoute(httptest.NewRequest(http.MethodGet, searchorigin.V1Search.String(), nil), searchorigin.V1Search)
	took := make([]map[string][3][]float64, len(searches))
	told, failed, late := make([]string, len(searches)), map[int]bool{}, 0
	marks := map[string]int{}
	started := time.Now()
	for round := 0; round <= rounds; round++ {
		for i, search := range searches {
			if failed[i] {
				continue
			}
			if time.Now().After(until) {
				late++
				continue
			}
			if took[i] == nil {
				took[i] = map[string][3][]float64{}
			}
			for turn := range wholeForms {
				form := wholeForms[(turn+i+round)%len(wholeForms)]
				parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: search.words, Project: search.project, Limit: 20, KeywordsOnly: form == "words", Viewer: everyone, Who: model.Actor{Kind: "user", ID: "i7302-nobody"}})
				before, err := processors(ctx, watch)
				if err != nil {
					t.Fatalf("read the processor time: %s", code(err))
				}
				began := time.Now()
				response, err := api.ServerRunSearchForTest(served, core.WithHeldViewerForTest(ctx, *searchkit.SearchParametersViewerForTest(&parameters)), origin, parameters)
				ms := float64(time.Since(began).Microseconds()) / 1000
				api.ServerDetachedForTest(served).Wait()
				if err != nil {
					failed[i] = true
					t.Logf("search %03d failed in round %d: %s", i+1, round, code(err))
					break
				}
				after, err := processors(ctx, watch)
				if err != nil {
					t.Fatalf("read the processor time: %s", code(err))
				}
				marks[form+":"+string(response.Degraded)]++
				if round == 0 {
					if form == "whole" {
						told[i] = fmt.Sprintf("total=%d listed=%d marked=%d", response.Total, len(response.Results), map[bool]int{true: 1}[response.Degraded != ""])
					}
					continue
				}
				v := took[i][form]
				v[0], v[1], v[2] = append(v[0], ms), append(v[1], after.sessions-before.sessions), append(v[2], after.server-before.server)
				took[i][form] = v
			}
		}
	}
	lines := []string{fmt.Sprintf("head searches=%d rounds=%d arms=%d", len(searches), rounds, map[bool]int{true: 1}[os.Getenv("WHOLE_ARMS") == "on"])}
	timed := 0
	for i := range searches {
		state := "timed"
		if failed[i] {
			state = "failed"
		} else if len(took[i]["whole"][0]) == 0 {
			state = "not_reached"
		} else {
			timed++
		}
		line := fmt.Sprintf("search %03d state=%s", i+1, state)
		for _, form := range wholeForms {
			v := took[i][form]
			line += fmt.Sprintf(" %[1]s_ms=%[2]s %[1]s_cpu=%[3]s %[1]s_server=%[4]s", form, median(v[0]), median(v[1]), median(v[2]))
		}
		if told[i] == "" {
			told[i] = "total=0 listed=0 marked=0"
		}
		lines = append(lines, line+" "+told[i])
	}
	lines = append(lines, fmt.Sprintf("end searches=%d timed=%d failed=%d not_reached=%d seconds=%d", len(searches), timed, len(failed), late, int(time.Since(started).Seconds())))
	number, count := `(?:-|\d{1,7}\.\d)`, `\d{1,9}`
	form := regexp.MustCompile(`^(?:head searches=` + count + ` rounds=\d arms=[01]|search \d{3} state=(?:timed|failed|not_reached)(?: (?:whole|words)_(?:ms|cpu|server)=` + number + `){6} total=` + count + ` listed=` + count + ` marked=[01]|end searches=` + count + ` timed=` + count + ` failed=` + count + ` not_reached=` + count + ` seconds=` + count + `)$`)
	for i, line := range lines {
		if !form.MatchString(line) {
			t.Fatalf("STAYS: line %d has another form", i+1)
		}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("may leave: %s, %d lines, %d timed, %d failed, marks %v\n", filepath.Base(out), len(lines), timed, len(failed), marks)
}

func linesOf[T any](t *testing.T, path string) (out []T) {
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("a file of the searches is not there")
	}
	defer file.Close()
	scan := bufio.NewScanner(file)
	scan.Buffer(nil, 1<<24)
	for scan.Scan() {
		if strings.TrimSpace(scan.Text()) == "" {
			continue
		}
		var one T
		if err := json.Unmarshal(scan.Bytes(), &one); err != nil {
			t.Fatal("a line of the searches cannot be read")
		}
		out = append(out, one)
	}
	return out
}

// storedSearches reads the searches as the visit keeps them: those with a word to rank by, in the file's order.
func storedSearches(t *testing.T, folder string) (searches []wholeSearch) {
	type text struct{ ID, Text, Q, Query string }
	type asked struct{ ID, Project, Ranked string }
	said := map[string]string{}
	for _, x := range linesOf[text](t, folder+"/searches.jsonl") {
		said[x.ID] = cmp.Or(x.Text, x.Q, x.Query)
	}
	for _, x := range linesOf[asked](t, folder+"/args.jsonl") {
		if x.Ranked == "" {
			continue
		}
		words := said[x.ID]
		if words == "" {
			words = x.Ranked
		}
		searches = append(searches, wholeSearch{words, x.Project})
	}
	return searches
}

func TestWholeSearchesOnADatabaseThatExists(t *testing.T) {
	databaseURL := os.Getenv("WHOLE_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("no database was named")
	}
	searches := storedSearches(t, os.Getenv("SLOT_SEARCHES"))
	if most, err := strconv.Atoi(os.Getenv("WHOLE_MOST")); err == nil && most < len(searches) {
		searches = searches[:most]
	}
	minutes, err := strconv.Atoi(os.Getenv("WHOLE_MINUTES"))
	if err != nil {
		t.Fatal("WHOLE_MINUTES is no number")
	}
	measure(t, databaseURL, os.Getenv("WHOLE_OUT"), searches, 2, time.Now().Add(time.Duration(minutes)*time.Minute))
}

// TestTheMeasureRunsOnADatabaseOfItsOwn is the trial of the measure.
func TestTheMeasureRunsOnADatabaseOfItsOwn(t *testing.T) {
	embedder := &apitest.FakeEmbedder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	home := apitest.CreateInteractionIssue(t, handler, "HOME", "Aurora over the harbour", "The lamp stands at the quay.").Key
	side := apitest.CreateInteractionIssue(t, handler, "SIDE", "Fog on the river", "The boat waits for the run of the tide.").Key
	for n := range 12 {
		apitest.SearchComment(t, handler, []string{home, side}[n%2], "alice", fmt.Sprintf("The aurora stands over the harbour in run %d.", 20260731+n))
	}
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.ProcessAllPending(t, database, embedder)
	out := filepath.Join(t.TempDir(), "whole.txt")
	folder := t.TempDir()
	for name, lines := range map[string]string{
		"searches.jsonl": `{"id":"a","text":"aurora harbour"}
{"id":"b","q":"\"lamp\" quay"}
{"id":"c","query":"run 20260733"}
{"id":"d","text":"of the"}
{"id":"e","text":"nothingness"}
`,
		"args.jsonl": `{"id":"a","n":1,"project":"","ranked":"aurora harbour"}
{"id":"b","n":2,"project":"HOME","ranked":"lamp quay"}
{"id":"c","n":3,"project":"SIDE","ranked":"run 20260733"}
{"id":"d","n":4,"project":"","ranked":""}
{"id":"e","n":5,"project":"","ranked":"nothingness"}
`,
	} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	searches := storedSearches(t, folder)
	if len(searches) != 4 || searches[1] != (wholeSearch{`"lamp" quay`, "HOME"}) {
		t.Fatalf("the stored searches were read as %+v", searches)
	}
	t.Setenv("WHOLE_DATABASE_URL", wholeTrial)
	measure(t, database.Pool.Config().ConnString(), out, searches, 2, time.Now().Add(time.Minute))
	wrote, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("\n%s", wrote)
	if n := strings.Count(string(wrote), "state=timed"); n != len(searches) {
		t.Fatalf("%d searches were timed, want %d", n, len(searches))
	}
	// The three times are read apart: the clock, the sessions' processor time, and the whole server's.
	same, none := 0, 0
	for _, m := range regexp.MustCompile(`_ms=(\S+) \w+_cpu=(\S+) \w+_server=(\S+)`).FindAllStringSubmatch(string(wrote), -1) {
		if m[1] == m[2] && m[2] == m[3] {
			same++
		}
		if m[2] == "0.0" || m[2] == "-" {
			none++
		}
	}
	if same > 1 || none > 0 {
		t.Fatalf("in %d of the lines' halves the three times are one number, and %d have no processor time", same, none)
	}
}
