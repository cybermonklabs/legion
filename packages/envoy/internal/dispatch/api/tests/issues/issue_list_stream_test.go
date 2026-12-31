//go:build testhooks

package issues_test

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func isCursorFetch(sql string) bool {
	upper := strings.ToUpper(strings.TrimSpace(sql))
	return strings.HasPrefix(upper, "FETCH FORWARD ")
}

func countIdleInTransaction(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database()
		  and state in ('idle in transaction', 'idle in transaction (aborted)')`).Scan(&n); err != nil {
		t.Fatalf("count idle in transaction backends: %v", err)
	}
	return n
}

func requireStreamPoolClean(t *testing.T, database *store.Store, baseAcquired int32) {
	t.Helper()
	testwait.Until(t, "pool acquired connections to return to baseline", func() (struct{}, bool) {
		return struct{}{}, database.Pool.Stat().AcquiredConns() <= baseAcquired
	})
	testwait.Until(t, "no backend idle in transaction", func() (struct{}, bool) {
		return struct{}{}, countIdleInTransaction(t, database.Pool) == 0
	})
}

type pausingWriter struct {
	*httptest.ResponseRecorder
	once    sync.Once
	wrote   chan struct{}
	release chan struct{}
}

func newPausingWriter() *pausingWriter {
	return &pausingWriter{
		ResponseRecorder: httptest.NewRecorder(),
		wrote:            make(chan struct{}),
		release:          make(chan struct{}),
	}
}

func (w *pausingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if len(p) > 0 {
		w.once.Do(func() {
			close(w.wrote)
			<-w.release
		})
	}
	return n, err
}

func (w *pausingWriter) FlushError() error { return nil }

type failingStreamWriter struct {
	*httptest.ResponseRecorder
	mu          sync.Mutex
	writes      int
	failAfterN  int
	failWriteAt func(n int, body []byte) bool
	writeErr    error
	failFlush   atomic.Bool
	flushErr    error
	onWrite     func(n int, body []byte)
}

func (w *failingStreamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	n := w.writes
	shouldFail := (w.failAfterN > 0 && n > w.failAfterN) || (w.failWriteAt != nil && w.failWriteAt(n, p))
	cb := w.onWrite
	w.mu.Unlock()
	if shouldFail {
		return 0, w.writeErr
	}
	written, err := w.ResponseRecorder.Write(p)
	if cb != nil {
		cb(n, p)
	}
	return written, err
}

func (w *failingStreamWriter) FlushError() error {
	if w.failFlush.Load() {
		return w.flushErr
	}
	return nil
}

func streamFakeListener(t *testing.T, roster *apitest.FakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.Lookups.Add(1)
		if roster.Down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.Refilling.Load() {
			testserver.AnswerListRefilling(w, "7")
			return
		}
		roster.Mu.Lock()
		rows := make([]map[string]any, 0, len(roster.Sessions))
		for id, roles := range roster.Sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles, "last_seen": issuelistseed.Epoch.UnixMilli()})
		}
		roster.Mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func seedSmallStreamIssues(t *testing.T, database *store.Store, project string, count int) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, $2, 'alice') on conflict (key) do nothing`,
		project, project+" Stream"); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	padding := strings.Repeat("stream-payload-segment-", 15)
	keys := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		key := fmt.Sprintf("%s-%d", project, i)
		rank := fmt.Sprintf("%08d", i)
		title := fmt.Sprintf("Issue %d %s", i, padding)
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, rank, created_by, assignee)
			values ($1, $2, $3, $4, 'todo', $5, '{"kind":"user","id":"alice"}', 'alice')`,
			key, project, i, title, rank); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
		keys = append(keys, key)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`, project, count+1); err != nil {
		t.Fatalf("update next_number: %v", err)
	}
	return keys
}

const issueListScaleTestsEnv = "DISPATCH_ISSUE_LIST_SCALE_TESTS"

func requireIssueListScaleTests(t *testing.T) {
	t.Helper()
	if os.Getenv(issueListScaleTestsEnv) != "1" {
		t.Skip(issueListScaleTestsEnv + " is unset: this test reads a corpus of production's size or larger, and runs where api_issue_list_stream_test, " +
			"api_norace_test or the Job's check-stream or scale-tests mode (packages/envoy/loadtest/job/issue-list-run.sh) sets it to 1")
	}
}

func requireIssueListScales(t *testing.T) [2]int {
	t.Helper()
	requireIssueListScaleTests(t)
	scales, err := apitest.IssueListScales()
	if err != nil {
		t.Fatal(err)
	}
	return scales
}

var scaleCorpusReader = issuelistseed.Login(0)

func openScaleCorpus(t *testing.T, n int) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	from := apitest.ScaleCorpus(n)
	database := storetest.OpenFrom(t, from.Key, from.Migrate)
	apitest.ScaleCorpora.Lock()
	defer apitest.ScaleCorpora.Unlock()
	return database, apitest.ScaleCorpora.ByIssues[n]
}

const issueStreamTestBlockEnv = "DISPATCH_ISSUE_STREAM_TEST_BLOCK"

func setIssueStreamTestBlock(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	raw := os.Getenv(issueStreamTestBlockEnv)
	if raw == "" {
		return
	}
	block, err := strconv.Atoi(raw)
	if err != nil || block <= 0 {
		t.Fatalf("%s=%q is not a positive count of rows", issueStreamTestBlockEnv, raw)
	}
	setIssueStreamBlockSize(served, block)
}

// TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast proves R6's first term over
// Scale(7558) and the large scale through a real HTTP server, with identity and with gzip: a test
// hook holds the stream before its second fetch; the client decodes the first issue and reads on
// while the stream is held, SentStatements shows the cursor's DECLARE and first fetch alone, and
// after release the body equals the answer of one block that holds every issue byte for byte. Beside the
// project's list it reads that of a priority every issue advances and, where it takes more than one
// block, the largest priority's (scaleListingFilters). One block of either equals the answer of main's
// text for it (mainEf59383ePriorityList).
//
// The large scale is Scale(75580) unless DISPATCH_ISSUE_LIST_LARGE_SCALE names another count of
// issues. api_issue_list_stream_test names 30,000, about production's size: the making of a corpus of
// 75,580 issues takes most of its time limit on a slow machine.
//
// Scale test: api_issue_list_stream_test and the Job's check-stream mode run it with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests). Where
// DISPATCH_ISSUE_STREAM_TEST_BLOCK is set, its stream fetches that many rows at a time
// (setIssueStreamTestBlock), as the Job's measurement of the block reads it.
func TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast(t *testing.T) {
	t.Parallel()
	for _, n := range requireIssueListScales(t) {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			rawDB, corpus := openScaleCorpus(t, n)
			sent := &storetest.SentStatements{}
			sentDB := storetest.SentStore(t, rawDB, sent)
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store:    sentDB,
				Identity: apitest.HeaderIdentity(sentDB),
			})
			ts := httptest.NewServer(handler)
			testcleanup.Add(t, ts.Close)

			for _, filter := range scaleListingFilters(corpus) {
				t.Run(filter, func(t *testing.T) {
					target := "/api/v1/issues?" + filter
					setIssueStreamBlockSize(served, n+1)
					refResp := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, scaleCorpusReader)
					if refResp.Code != http.StatusOK {
						t.Fatalf("reference of one block: status=%d body=%.200s", refResp.Code, refResp.Body.String())
					}
					wantBytes := refResp.Body.Bytes()
					if priority, named := strings.CutPrefix(filter, "advances="); named {
						request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
						main := mainPriorityAnswer(t, served, priority, request, scaleCorpusReader).Body.Bytes()
						if len(main) < n || !bytes.Equal(wantBytes, main) {
							t.Fatalf("the list of %s in one block (%d bytes) differs from main's (%d bytes)", priority, len(wantBytes), len(main))
						}
					}
					setIssueStreamBlockSize(served, 0)
					setIssueStreamTestBlock(t, served)

					for _, encoding := range []string{"identity", "gzip"} {
						t.Run(encoding, func(t *testing.T) {
							before := len(sent.Statements())
							held := make(chan struct{})
							release := make(chan struct{})
							var holdOnce sync.Once
							setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
								if fetch == 2 {
									holdOnce.Do(func() { close(held) })
									select {
									case <-release:
									case <-ctx.Done():
										return ctx.Err()
									}
								}
								return nil
							})
							testcleanup.Add(t, func() {
								select {
								case <-release:
								default:
									close(release)
								}
								setIssueStreamBeforeFetch(served, nil)
							})

							req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+target, nil)
							if err != nil {
								t.Fatalf("new request: %v", err)
							}
							req.Header.Set("X-Dispatch-User", scaleCorpusReader)
							if encoding == "gzip" {
								req.Header.Set("Accept-Encoding", "gzip")
							}
							client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
							resp, err := client.Do(req)
							if err != nil {
								t.Fatalf("GET %s (%s): %v", target, encoding, err)
							}
							defer func() { _ = resp.Body.Close() }()
							if resp.StatusCode != http.StatusOK {
								body, _ := io.ReadAll(resp.Body)
								t.Fatalf("GET %s (%s): status=%d body=%.200s", target, encoding, resp.StatusCode, body)
							}
							if encoding == "gzip" && resp.Header.Get("Content-Encoding") != "gzip" {
								t.Fatalf("gzip request answered Content-Encoding=%q, want gzip", resp.Header.Get("Content-Encoding"))
							}

							var fullBuf bytes.Buffer
							var streamReader io.Reader = resp.Body
							if encoding == "gzip" {
								gz, err := gzip.NewReader(resp.Body)
								if err != nil {
									t.Fatalf("open gzip reader before the second fetch: %v", err)
								}
								defer func() { _ = gz.Close() }()
								streamReader = gz
							}
							tee := io.TeeReader(streamReader, &fullBuf)
							dec := json.NewDecoder(tee)
							tok, err := dec.Token()
							if err != nil || tok != json.Delim('[') {
								t.Fatalf("read opening '[': tok=%v err=%v", tok, err)
							}
							if !dec.More() {
								t.Fatalf("expected at least one issue before fetch 2")
							}
							var first displaymodel.IssueSummary
							if err := dec.Decode(&first); err != nil {
								t.Fatalf("decode the first issue before fetch 2: %v", err)
							}
							if first.Key == "" {
								t.Fatalf("decoded empty issue key")
							}

							drained := make(chan error, 1)
							go func() {
								_, err := io.Copy(io.Discard, tee)
								drained <- err
							}()
							select {
							case <-held:
							case <-time.After(30 * time.Second):
								t.Fatalf("stream never reached fetch 2 hold (base does not stream with a cursor)")
							}

							if blind := sent.Blind(); len(blind) > 0 {
								t.Fatalf("SentStatements blind: %v", blind)
							}
							whileHeld := sent.Statements()[before:]
							declares, fetches := 0, 0
							for _, st := range whileHeld {
								if _, ok := apitest.SplitCursorDeclare(st.SQL); ok {
									declares++
								}
								if isCursorFetch(st.SQL) {
									fetches++
								}
							}
							if declares != 1 || fetches != 1 {
								t.Fatalf("while held before fetch 2: declares=%d fetches=%d, want 1 and 1", declares, fetches)
							}

							close(release)
							if err := <-drained; err != nil {
								t.Fatalf("drain remainder of body: %v", err)
							}
							afterRelease := sent.Statements()[before:]
							totalFetches := 0
							for _, st := range afterRelease {
								if isCursorFetch(st.SQL) {
									totalFetches++
								}
							}
							if totalFetches <= 1 {
								t.Fatalf("after release: totalFetches=%d, want > 1", totalFetches)
							}
							if !bytes.Equal(fullBuf.Bytes(), wantBytes) {
								t.Fatalf("streamed (%s) body (%d bytes) differs from one block's (%d bytes)", encoding, fullBuf.Len(), len(wantBytes))
							}
						})
					}
				})
			}
		})
	}
}

func scaleListingFilters(corpus issuelistseed.Corpus) []string {
	longerThanOneBlock := []string{"project=" + corpus.LargestProject, "advances=" + apitest.ScaleEveryPriority}
	if largest := corpus.Priorities[0]; largest.Issues > api.DefaultIssueStreamBlockCapForTest {
		longerThanOneBlock = append(longerThanOneBlock, "advances="+largest.ID)
	}
	return longerThanOneBlock
}

//go:embed testdata/priority-list-main-ef59383e.sql
var mainEf59383ePriorityList string

const readPlanSettings = "select unnest(array[current_setting('work_mem'), current_setting('plan_cache_mode'), current_setting('random_page_cost'), current_setting('cursor_tuple_fraction'), current_setting('enable_material')])"

func planSettings(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
}) ([]string, error) {
	rows, err := q.Query(ctx, readPlanSettings)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func usualPlanSettings(t *testing.T, database *store.Store) []string {
	t.Helper()
	usual, err := planSettings(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	return usual
}

func requireOwnPlanSettings(t *testing.T, usual []string, read string, got, own []string) {
	t.Helper()
	want := slices.Clone(usual)
	for at, value := range own {
		if value == usual[at] {
			t.Fatalf("the server already runs under %v, so the test cannot see %s leave out %s", usual, read, value)
		}
		if value != "" {
			want[at] = value
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s runs under %v, want %v", read, got, want)
	}
}

func TestAStreamedListingPlansUnderItsOwnSettings(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seedSmallStreamIssues(t, database, "MEMORY", 3)
	var settings []string
	setIssueStreamBeforeFetch(served, func(ctx context.Context, _ int, tx pgx.Tx) (err error) {
		settings, err = planSettings(ctx, tx)
		return err
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=MEMORY", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response); len(got) != 3 {
		t.Fatalf("got %d issues, want 3", len(got))
	}
	requireOwnPlanSettings(t, usualPlanSettings(t, database), "the stream", settings, []string{"16MB", "force_custom_plan", "1.1", "1", ""})
}

func TestAPageOfIssuesPlansUnderItsOwnSettings(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var settings []string
	if _, err := api.ServerReadIssuePageByKeysForTest(served, t.Context(), readPlanSettings, nil, false, func(_ *pgx.Batch, read []string) []string {
		settings = read
		return nil
	}); err != nil {
		t.Fatalf("read a page: %v", err)
	}
	requireOwnPlanSettings(t, usualPlanSettings(t, database), "a page", settings, []string{core.PlainReadWorkMemForTest, "force_custom_plan", "1.1", "", ""})
}

func TestAListingAtACutAloneRunsWithoutMaterialize(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	usual := usualPlanSettings(t, database)
	var settings []string
	cut := asof.WithCut(t.Context(), asof.CutAt(time.Now()))
	if err := api.ServerQueryListingAtCutForTest(served, cut, readPlanSettings, nil, func(rows pgx.Rows) (err error) {
		settings, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("read a listing at a cut: %v", err)
	}
	requireOwnPlanSettings(t, usual, "a listing at a cut", settings, []string{"", "force_custom_plan", "", "", "off"})
	idle := database.Pool.AcquireAllIdle(t.Context())
	defer func() {
		for _, conn := range idle {
			conn.Release()
		}
	}()
	if len(idle) == 0 {
		t.Fatal("the pool holds no connection to read the settings of")
	}
	for _, conn := range idle {
		after, err := planSettings(t.Context(), conn)
		if err != nil {
			t.Fatalf("read the settings after the listing: %v", err)
		}
		requireOwnPlanSettings(t, usual, "the next statement on the listing's connection", after, make([]string, len(usual)))
	}
}

type deadlineOfStatement struct {
	sql   string
	mu    sync.Mutex
	runs  int
	until time.Time
}

func (d *deadlineOfStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == d.sql {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.runs++
		d.until, _ = ctx.Deadline()
	}
	return ctx
}

func (*deadlineOfStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAListingByRouteStatusStartsItsBoundBeforeItAsksForTheSessions(t *testing.T) {
	t.Parallel()
	asked := make(chan time.Time, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case asked <- time.Now():
		default:
		}
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
	}))
	testcleanup.Add(t, listener.Close)
	existence := &deadlineOfStatement{sql: api.ListingTextNeedsRosterOfForTest(api.ListingTextPairPickForTest(*api.ListingTextsNowForTest(&api.ListingTextsV1ForTest), false))}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Tracer: existence})
	const bound = 30 * time.Second
	setIssueStreamBound(served, bound)
	var ends time.Time
	setIssueStreamBeforeFetch(served, func(ctx context.Context, _ int, _ pgx.Tx) error {
		ends, _ = ctx.Deadline()
		return nil
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?route_status=no_holder", nil, "alice")
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "[]" {
		t.Fatalf("status=%d body=%s, want 200 and no issue", response.Code, response.Body.String())
	}
	existence.mu.Lock()
	defer existence.mu.Unlock()
	if existence.runs != 1 {
		t.Fatalf("the listing asked %d times whether an issue needs the sessions, want once", existence.runs)
	}
	latest := (<-asked).Add(bound)
	for read, until := range map[string]time.Time{"the existence test": existence.until, "the stream": ends} {
		if until.IsZero() || until.After(latest) {
			t.Errorf("%s ends at %v, want no later than %v, its bound after the listing asked for the sessions", read, until, latest)
		}
	}
}

// TestAStreamedListingReadsTheListOnce proves R6's first term (c-stream's fifth term) over
// Scale(7558) and the large scale: every statement the streamed listing sends, run under
// EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) with its binds (the declared statement standing for its
// fetches, each run's statement with its keys and each block's with its own), accesses at most 1.2x the
// shared buffers of the base's unpaged text for the same request (mainListing, and
// mainEf59383ePriorityList for one priority's list: main's texts frozen in testdata, not this tree's
// builder, so a head whose text reads more than the base's fails). The statements of the stream's
// transaction run under the settings the stream gives it (issueStreamPlanSettings). The base runs under
// the server's own, as does the project's offset-pages control (main's paged text at 250/page), which exceeds 1.2x. At 7,558 issues
// no statement of the stream sorts on disk or writes a temporary file, so its time does not follow the
// disk's. A full run reads its keys once for each kind of value: keys read again for each row cost no
// buffer and grow with the square of the run.
//
// Scale test: api_issue_list_stream_test and the Job's check-stream mode run it with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests).
func TestAStreamedListingReadsTheListOnce(t *testing.T) {
	t.Parallel()
	for _, n := range requireIssueListScales(t) {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			rawDB, corpus := openScaleCorpus(t, n)
			sent := &storetest.SentStatements{}
			sentDB := storetest.SentStore(t, rawDB, sent)
			trace := &testserver.SpeedTrace{}
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store:    sentDB,
				Tracer:   trace,
				Identity: apitest.HeaderIdentity(sentDB),
			})
			longerThanOneRun := scaleListingFilters(corpus)
			for _, filter := range append(slices.Clone(longerThanOneRun), "open=true") {
				t.Run(filter, func(t *testing.T) {
					long := slices.Contains(longerThanOneRun, filter)
					target := "/api/v1/issues?" + filter
					before := len(sent.Statements())
					trace.Take()
					req := httptest.NewRequestWithContext(context.WithValue(context.Background(), apitest.CountedRead{}, true), http.MethodGet, target, nil)
					req.Header.Set("X-Dispatch-User", scaleCorpusReader)
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("GET %s: status=%d body=%.200s", target, rec.Code, rec.Body.String())
					}
					if blind := sent.Blind(); len(blind) > 0 {
						t.Fatalf("SentStatements blind: %v", blind)
					}
					wireStmts := sent.Statements()[before:]
					tracedStmts, _ := trace.Take()

					declares, fetches, declared := 0, 0, ""
					for _, ws := range wireStmts {
						if query, ok := apitest.SplitCursorDeclare(ws.SQL); ok {
							declares++
							declared = query
						}
						if isCursorFetch(ws.SQL) {
							fetches++
						}
					}
					if declares != 1 || long && fetches < 2 {
						t.Fatalf("stream statements: declares=%d fetches=%d, want 1 declare and >= 2 fetches of a list longer than one", declares, fetches)
					}

					conn, err := rawDB.Pool.Acquire(t.Context())
					if err != nil {
						t.Fatalf("acquire explain conn: %v", err)
					}
					defer conn.Release()

					explain := func(sql string, args []any, settings []string) json.RawMessage {
						t.Helper()
						return explaintest.AnalyzedPlanUnder(t, t.Context(), conn, sql, settings, args...)
					}
					buffers := func(plan json.RawMessage) float64 {
						root := explaintest.Nodes(t, plan)[0]
						return root.SharedHitBlocks + root.SharedReadBlocks
					}
					streamSettings := []string{"select " + api.IssueStreamPlanSettingsForTest}

					var streamBuffers float64
					var listing *apitest.SpeedStatement
					runs, runKeys, blocks, blockKeys, inStreamTransaction := 0, 0, 0, 0, false
					for _, st := range tracedStmts {
						text := strings.TrimSpace(st.Sql)
						upper := strings.ToUpper(text)
						switch {
						case strings.HasPrefix(upper, "BEGIN"), strings.HasPrefix(upper, "COMMIT"), strings.HasPrefix(upper, "ROLLBACK"):
							inStreamTransaction = false
							continue
						case strings.HasPrefix(upper, "SET "), strings.HasPrefix(upper, "FETCH "),
							strings.HasPrefix(upper, "CLOSE "), text == storetest.PoolPing:
							continue
						}
						if st.Sql == declared {
							inStreamTransaction = true
						}
						var settings []string
						if inStreamTransaction {
							settings = streamSettings
						}
						plan := explain(st.Sql, st.Arguments, settings)
						streamBuffers += buffers(plan)
						if st.Sql == declared {
							listing = &st
						}
						if inStreamTransaction {
							if tempWritten, diskSorts := planSpills(t, plan); n == 7558 && (tempWritten > 0 || diskSorts > 0) {
								t.Errorf("Scale(%d): under %v a statement of the stream writes %.0f temporary blocks and sorts on disk %d times, want none:\n%s", n, streamSettings, tempWritten, diskSorts, st.Sql)
							}
						}
						switch st.Sql {
						case api.IssueFactsQueryForTest:
							runs++
							runKeys += len(st.Arguments[0].([]string))
							for _, node := range explaintest.Nodes(t, plan) {
								if runs > 1 && node.CTE != "" && node.Loops > 1 {
									t.Errorf("Scale(%d): run %d reads %s %.0f times for one kind of value, want once", n, runs, node.CTE, node.Loops)
								}
							}
						case api.IssueRowsQueryForTest:
							blocks++
							blockKeys += len(st.Arguments[0].([]string))
						}
					}
					if listing == nil {
						t.Fatalf("no DECLARE listing statement found in trace")
					}
					if runs < 1 || long && runs < 2 || blocks < runs || runKeys != blockKeys {
						t.Fatalf("the trace holds the values of %d keys in %d runs and the rows of %d in %d blocks, want the same keys in as many blocks as runs or more, and a long list in at least 2 runs", runKeys, runs, blockKeys, blocks)
					}
					base := mainListing(t, *listing)
					if listing.Sql == api.PriorityListingTextsKeysForTest(&api.PriorityListingsForTest) {
						base = apitest.SpeedStatement{Sql: mainEf59383ePriorityList, Arguments: listing.Arguments}
					}
					baseBuffers := buffers(explain(base.Sql, base.Arguments, nil))
					ratio := streamBuffers / baseBuffers
					t.Logf("Scale(%d) %s: stream=%.0f buffers, base=%.0f buffers, ratio=%.3fx (limit 1.20x)", n, filter, streamBuffers, baseBuffers, ratio)
					if ratio > 1.2 {
						t.Errorf("Scale(%d): streamed listing read %.0f buffers vs base %.0f (%.3fx), want <= 1.20x", n, streamBuffers, baseBuffers, ratio)
					}

					if n == 7558 && listing.Sql != api.PriorityListingTextsKeysForTest(&api.PriorityListingsForTest) {
						var offsetBuffers float64
						const pageSize = 250
						for offset := 0; offset < n; offset += pageSize {
							pageArgs := append(slices.Clone(listing.Arguments), pageSize, offset)
							offsetBuffers += buffers(explain(main8d354c25PagedListing, pageArgs, nil))
						}
						controlRatio := offsetBuffers / baseBuffers
						t.Logf("Scale(%d) control (offset pages of %d): %.0f buffers vs base %.0f (%.2fx)", n, pageSize, offsetBuffers, baseBuffers, controlRatio)
						if controlRatio <= 1.2 {
							t.Fatalf("control: offset pages ratio %.2fx is not above 1.20x, so the check cannot tell them apart", controlRatio)
						}
					}
				})
			}
		})
	}
}

// TestAStreamPlansEachBlockForItsKeys holds the plan that ran, on the one connection of a pool whose
// sessions force the generic plan: a plan made for no keys expects 10 rows of any run or block, and
// joins each of a run's sets once for each row.
func TestAStreamPlansEachBlockForItsKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSmallStreamIssues(t, database, "PLANNED", 40)
	forced := apitest.PlanCacheStore(t, database, "force_generic_plan", 1)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: forced, Identity: apitest.HeaderIdentity(database)})
	setIssueStreamBlocks(served, 5, 5)
	setIssueStreamRun(served, 15)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=PLANNED", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the listing: status=%d body=%s", response.Code, response.Body.String())
	}
	if got := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response); len(got) != 40 {
		t.Fatalf("got %d issues, want 40", len(got))
	}
	for _, read := range []struct {
		what, statement string
		times           int64
	}{
		{"runs", api.IssueFactsQueryForTest, 4},
		{"blocks", api.IssueRowsQueryForTest, 8},
	} {
		generic, custom := plannedRuns(t, forced.Pool, apitest.SpeedStatement{Sent: read.statement})
		if generic != 0 || custom != read.times {
			t.Errorf("the statement of the stream's %d %s ran %d times under the generic plan and %d times under a plan made for its keys, want 0 and %d",
				read.times, read.what, generic, custom, read.times)
		}
	}
}

// TestAStreamReachesTheRowsOfItsLargestBlockByKey reads the plans that the stream's own session ran
// (auto_explain) for a list longer than the largest run, over a table that is vacuumed: no block, the
// largest among them, reads an issue's row but through its key, and no run scans the issues' heap for
// their children. The control runs the same statements with index scans off.
func TestAStreamReachesTheRowsOfItsLargestBlockByKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const list = api.DefaultIssueStreamBlockSizeForTest + api.DefaultIssueStreamRunForTest + 1000
	seedLongStreamIssues(t, database, "LONG", list)
	seedSmallStreamIssues(t, database, "SHORT", 5)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum (analyze)"); err != nil {
		t.Fatalf("vacuum and analyze the issues: %v", err)
	}
	plans := &explainedStatements{}
	explaining, _ := explainingConnection(t, database, plans, "set auto_explain.log_parameter_max_length = 0")
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: explaining, Identity: apitest.HeaderIdentity(database)})
	plansOf := func(project string, issues int) map[string][]json.RawMessage {
		t.Helper()
		plans.Take(t)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project="+project, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%.300s", project, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response); len(got) != issues {
			t.Fatalf("%s answers %d issues, want %d", project, len(got), issues)
		}
		ran := map[string][]json.RawMessage{}
		for _, statement := range plans.Take(t) {
			ran[statement.text] = append(ran[statement.text], statement.plan)
		}
		return ran
	}
	indexes := explaintest.NewIndexKeys(database.Pool)
	reachesRowsByKey := func(t testing.TB, plan json.RawMessage) {
		t.Helper()
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "issues"); len(unkeyed) > 0 {
			t.Errorf("a block reads issues by %v, want it by its keys:\n%s", unkeyed, explaintest.Outline(t, plan))
		}
		indexes.RequireIndexKeyed(t, plan, "issues_pkey", "a block", explaintest.CondRequired)
	}
	scansNoHeap := func(t testing.TB, plan json.RawMessage) {
		t.Helper()
		if explaintest.SeqScansRelation(t, plan, "issues") {
			t.Errorf("a run scans the issues' heap for their children:\n%s", explaintest.Outline(t, plan))
		}
	}

	ran := plansOf("LONG", list)
	var runs, blocks []int
	for _, plan := range ran[api.IssueFactsQueryForTest] {
		scansNoHeap(t, plan)
		for _, node := range explaintest.Nodes(t, plan) {
			if node.SubplanName == "CTE listed" {
				runs = append(runs, int(node.Rows*node.Loops))
			}
		}
	}
	for _, plan := range ran[api.IssueRowsQueryForTest] {
		reachesRowsByKey(t, plan)
		blocks = append(blocks, int(explaintest.Nodes(t, plan)[0].Rows))
	}
	if want := []int{api.DefaultIssueStreamBlockSizeForTest, api.DefaultIssueStreamRunForTest, 1000}; !slices.Equal(runs, want) {
		t.Errorf("the stream's session ran its values' statement for runs of %v issues, want %v", runs, want)
	}
	if len(blocks) != 12 || slices.Max(blocks) != api.DefaultIssueStreamBlockCapForTest {
		t.Errorf("the stream's session ran its rows' statement for blocks of %v issues, want 12 of at most %d", blocks, api.DefaultIssueStreamBlockCapForTest)
	}

	setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, tx pgx.Tx) error {
		if fetch != 1 {
			return nil
		}
		_, err := tx.Exec(ctx, "select set_config(name, 'off', true) from unnest(array['enable_indexscan', 'enable_indexonlyscan', 'enable_bitmapscan']) name")
		return err
	})
	control := plansOf("SHORT", 5)
	if len(control[api.IssueFactsQueryForTest]) != 1 || len(control[api.IssueRowsQueryForTest]) != 1 {
		t.Fatalf("the control ran %d statements of values and %d of rows, want one each", len(control[api.IssueFactsQueryForTest]), len(control[api.IssueRowsQueryForTest]))
	}
	explaintest.RequireControlFails(t, "a block's rows", "index scans off", "a read by key from a scan", control[api.IssueRowsQueryForTest][0],
		func(t testing.TB) { reachesRowsByKey(t, control[api.IssueRowsQueryForTest][0]) })
	explaintest.RequireControlFails(t, "a run's children", "index scans off", "an index's read from the heap's", control[api.IssueFactsQueryForTest][0],
		func(t testing.TB) { scansNoHeap(t, control[api.IssueFactsQueryForTest][0]) })
}

func seedLongStreamIssues(t *testing.T, database *store.Store, project string, count int) {
	t.Helper()
	ctx := context.Background()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []struct {
			sql       string
			arguments []any
		}{
			{`set local session_replication_role = replica`, nil},
			{`insert into projects (key, name, default_assignee, next_number) values ($1, $1, 'alice', $2::int + 1)`, []any{project, count}},
			{`insert into issues (key, project_key, number, title, status, rank, created_by, assignee, parent_key)
				select $1::text || '-' || n, $1, n, 'Issue ' || n || repeat(' of a long list', 8), 'todo', lpad(n::text, 8, '0'),
				       '{"kind":"user","id":"alice"}', 'alice', case when n % 4 = 0 then $1 || '-' || n / 4 end
				from generate_series(1, $2::int) n`, []any{project, count}},
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.arguments...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %d issues of %s: %v", count, project, err)
	}
	recomputePriorityProjections(t, database)
}

func planSpills(t *testing.T, plan json.RawMessage) (float64, int) {
	t.Helper()
	type node struct {
		TempWrittenBlocks float64 `json:"Temp Written Blocks"`
		SortSpaceType     string  `json:"Sort Space Type"`
		Plans             []node  `json:"Plans"`
	}
	var root node
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan: %v", err)
	}
	diskSorts := 0
	var walk func(node)
	walk = func(n node) {
		if n.SortSpaceType == "Disk" {
			diskSorts++
		}
		for _, child := range n.Plans {
			walk(child)
		}
	}
	walk(root)
	return root.TempWrittenBlocks, diskSorts
}

func heapBytes(name string) uint64 {
	samples := []metrics.Sample{{Name: name}}
	metrics.Read(samples)
	return samples[0].Value.Uint64()
}

func liveHeap() uint64 {
	runtime.GC()
	return heapBytes("/gc/heap/live:bytes")
}

type liveHeapAtWrites struct {
	http.ResponseWriter
	read func()
}

func (w liveHeapAtWrites) Write(p []byte) (int, error) {
	if w.Header().Get("Content-Encoding") == "" {
		w.read()
	}
	return w.ResponseWriter.Write(p)
}

func (w liveHeapAtWrites) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// TestTheUnpagedListingsHeapDoesNotGrowWithTheProject proves R6's first term over Scale(7558) and
// the large scale, for the project's list and for the list of a priority that as many issues advance: the
// live heap that one streamed listing adds, and the most that it allocates from one block to the next,
// are at the large scale at most twice what they are at 7,558, answered as it is and compressed, while
// both grow past twice for a control whose one block holds every issue. The allocations
// (/gc/heap/allocs:bytes, which only rises) hold what a block reads and drops before the next reading.
// The live heap is what a collection forced at fixed points leaves (/gc/heap/live:bytes), so
// the reading does not depend on when the runtime collects: before each block of a stream, when the
// handler and the writers below it still hold what they keep of the blocks before, and at each write
// of an answer that is not compressed. A compressed
// answer has no reading at its writes, a few hundred bytes each.
//
// Scale test: api_issue_list_stream_test and the Job's check-stream mode run it with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests). Where
// DISPATCH_ISSUE_STREAM_TEST_BLOCK is set, its streams fetch that many rows at a time
// (setIssueStreamTestBlock), as the Job's measurement of the block reads it: loadtest/job/issue-list-run.sh
// takes its two heaps from the line "streamed heap delta: Scale(7558)=".
//
//nolint:paralleltest // it measures the process's live heap (runtime.GC, metrics.Read of /gc/heap/live:bytes).
func TestTheUnpagedListingsHeapDoesNotGrowWithTheProject(t *testing.T) {
	scales := requireIssueListScales(t)
	var peak, allocated, largestStep atomic.Uint64
	read := func() { peak.Store(max(peak.Load(), liveHeap())) }
	step := func() {
		now := heapBytes("/gc/heap/allocs:bytes")
		largestStep.Store(max(largestStep.Load(), now-allocated.Swap(now)))
	}
	measure := func(t *testing.T, tsURL, target, user, coding string) (liveDelta, largest uint64) {
		t.Helper()
		runtime.GC()
		idle := liveHeap()
		peak.Store(idle)
		step()
		largestStep.Store(0)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tsURL+target, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("X-Dispatch-User", user)
		req.Header.Set("Accept-Encoding", coding)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		_, copyErr := io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		step()
		if resp.StatusCode != http.StatusOK || copyErr != nil {
			t.Fatalf("GET %s: status=%d copyErr=%v", target, resp.StatusCode, copyErr)
		}
		if got := cmp.Or(resp.Header.Get("Content-Encoding"), "identity"); got != coding {
			t.Fatalf("GET %s answered as %s, want %s", target, got, coding)
		}
		if peak.Load() == idle {
			t.Fatalf("GET %s as %s: no reading of the live heap was above the idle one, so its growth proves nothing", target, coding)
		}
		return peak.Load() - idle, largestStep.Load()
	}

	type scaleRig struct {
		n      int
		ts     *httptest.Server
		served *api.ServerForTest
		corpus issuelistseed.Corpus
	}
	rigs := make([]scaleRig, 0, 2)
	for _, n := range scales {
		db, corpus := openScaleCorpus(t, n)
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store:    db,
			Identity: apitest.HeaderIdentity(db),
		})
		setIssueStreamTestBlock(t, served)
		setIssueStreamBeforeFetch(served, func(context.Context, int, pgx.Tx) error {
			read()
			step()
			return nil
		})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(liveHeapAtWrites{w, read}, r)
		}))
		testcleanup.Add(t, ts.Close)
		rigs = append(rigs, scaleRig{
			n:      n,
			ts:     ts,
			served: served,
			corpus: corpus,
		})
	}

	for _, list := range []struct{ filter, words string }{
		{"project=" + rigs[1].corpus.LargestProject, ""},
		{"advances=" + apitest.ScaleEveryPriority, " of one priority's list"},
	} {
		target := "/api/v1/issues?" + list.filter
		for _, answer := range []struct{ coding, words string }{{"identity", ""}, {"gzip", " as gzip"}} {
			smallLive, smallStep := measure(t, rigs[0].ts.URL, target, scaleCorpusReader, answer.coding)
			largeLive, largeStep := measure(t, rigs[1].ts.URL, target, scaleCorpusReader, answer.coding)
			for _, grown := range []struct {
				what         string
				small, large uint64
			}{
				{"streamed heap delta" + list.words + answer.words, smallLive, largeLive},
				{"streamed allocations between two blocks" + list.words + answer.words, smallStep, largeStep},
			} {
				t.Logf("%s: Scale(%d)=%d bytes, Scale(%d)=%d bytes, ratio=%.2fx",
					grown.what, scales[0], grown.small, scales[1], grown.large, float64(grown.large)/float64(grown.small))
				if grown.large > 2*grown.small {
					t.Errorf("%s grew past 2x: Scale(%d)=%d vs Scale(%d)=%d", grown.what, scales[1], grown.large, scales[0], grown.small)
				}
			}
		}
	}

	for _, rig := range rigs {
		setIssueStreamBlockSize(rig.served, rig.n+1)
	}
	target := "/api/v1/issues?project=" + rigs[1].corpus.LargestProject
	smallLive, smallStep := measure(t, rigs[0].ts.URL, target, scaleCorpusReader, "identity")
	largeLive, largeStep := measure(t, rigs[1].ts.URL, target, scaleCorpusReader, "identity")
	t.Logf("one-block control heap delta: Scale(%d)=%d bytes, Scale(%d)=%d bytes, ratio=%.2fx; its allocations: %d, %d, ratio=%.2fx",
		scales[0], smallLive, scales[1], largeLive, float64(largeLive)/float64(smallLive), smallStep, largeStep, float64(largeStep)/float64(smallStep))
	if largeLive <= 2*smallLive || largeStep <= 2*smallStep {
		t.Fatalf("control: the heap delta of one block that holds every issue (%d, then %d) and allocations (%d, then %d) did not both grow past 2x", smallLive, largeLive, smallStep, largeStep)
	}
}

// TestAStalledReaderEndsAtTheStreamsBound proves the stalled-reader row of the state table over
// Scale(7558) (a body larger than OS socket buffers): a client stays connected and stops reading
// after the first bytes; at the stream's bound (2 s), the connection's write deadline ends the
// blocked write (which also cancels r.Context()), the body is cut, the line records aborted=true
// and stream_end=timeout (never 499), and the connection returns to the pool.
//
// Scale test: api_issue_list_stream_test and the Job's check-stream mode run it with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests).
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAStalledReaderEndsAtTheStreamsBound(t *testing.T) {
	requireIssueListScaleTests(t)
	db, corpus := openScaleCorpus(t, 7558)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    db,
		Identity: apitest.HeaderIdentity(db),
	})
	setIssueStreamBound(served, 2*time.Second)
	logged := apitest.CaptureLog(t)

	ts := httptest.NewServer(handler)
	testcleanup.Add(t, ts.Close)

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer func() { _ = conn.Close() }()

	target := "/api/v1/issues?project=" + corpus.LargestProject
	reqText := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nX-Dispatch-User: %s\r\n\r\n",
		target, ts.Listener.Addr().String(), scaleCorpusReader)
	if _, err := io.WriteString(conn, reqText); err != nil {
		t.Fatalf("send request: %v", err)
	}
	reader := bufio.NewReaderSize(conn, 256)
	statusLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("status line = %q (%v), want 200", statusLine, err)
	}
	for {
		headerLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if headerLine == "\r\n" {
			break
		}
	}
	first := make([]byte, 1)
	if _, err := io.ReadFull(reader, first); err != nil {
		t.Fatalf("read first body byte: %v", err)
	}

	var line string
	testwait.Eventually(t, "the server's access-log line after the 2 s stream bound", func() bool {
		lines := accesslogtest.Lines(logged.String())
		if len(lines) == 0 {
			return false
		}
		line = lines[0]
		return true
	})

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	rest, _ := io.ReadAll(reader)
	received := append(slices.Clone(first), rest...)
	if bytes.HasSuffix(received, []byte("0\r\n\r\n")) {
		t.Errorf("stalled reader received a body ended with its terminal chunk (%d bytes), want a body cut before its end", len(received))
	}

	if status, _ := horizontest.Field(line, "status"); status == "499" {
		t.Errorf("stalled reader logged status=499 (client close), want server timeout fault: %s", line)
	}
	if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
		t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
	}
	if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "timeout" {
		t.Errorf("line %q: stream_end=%q (%v), want timeout", line, end, ok)
	}
	requireStreamPoolClean(t, db, 0)
}

//nolint:paralleltest // it captures the default access logger.
func TestListStreamsReleaseTheirConnectionsAtTheRequestDeadline(t *testing.T) {
	for _, name := range []string{"issues", "artifacts"} {
		t.Run(name, func(t *testing.T) {
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			const project = "SBDY"
			target := "/api/v1/issues?project=" + project
			if name == "issues" {
				seedSmallStreamIssues(t, database, project, 6)
				setIssueStreamBlockSize(served, 2)
			} else {
				seedProjectArtifactStreamHistory(t, handler, database, project)
				target = "/api/v1/projects/" + project + "/artifacts"
			}
			const bound = 2 * time.Second
			setIssueStreamBound(served, bound)
			requireStreamPoolClean(t, database, 0)
			logged := apitest.CaptureLog(t)
			ts := httptest.NewServer(handler)
			defer ts.Close()

			conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
			if err != nil {
				t.Fatalf("dial the list server: %v", err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(bound + 3*time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nX-Dispatch-User: alice\r\nContent-Length: 1\r\n\r\n",
				target, ts.Listener.Addr().String()); err != nil {
				t.Fatalf("write the list request: %v", err)
			}

			testwait.Eventually(t, "the stream to hold its database connection", func() bool {
				return database.Pool.Stat().AcquiredConns() > 0 && countIdleInTransaction(t, database.Pool) == 1
			})
			if _, err := io.Copy(io.Discard, conn); err != nil {
				t.Fatalf("the server did not end the list before the client deadline: %v (acquired=%d)", err, database.Pool.Stat().AcquiredConns())
			}
			requireStreamPoolClean(t, database, 0)

			path, _, _ := strings.Cut(target, "?")
			line := testwait.Until(t, "the stream deadline in the request log", func() (string, bool) {
				for _, candidate := range accesslogtest.Lines(logged.String()) {
					if loggedPath, _ := horizontest.Field(candidate, "path"); loggedPath == path {
						return candidate, true
					}
				}
				return "", false
			})
			end, _ := horizontest.Field(line, "stream_end")
			aborted, _ := horizontest.Field(line, "aborted")
			if end != "timeout" || aborted != "true" {
				t.Errorf("list request log = %s, want stream_end=timeout and aborted=true", line)
			}
			hold, _ := horizontest.Field(line, "stream_hold_ms")
			ms, err := strconv.ParseInt(hold, 10, 64)
			if err != nil || ms <= 0 || ms > (bound+time.Second).Milliseconds() {
				t.Errorf("list request held its connection for %q ms, want a hold within one second of the %s bound: %s", hold, bound, line)
			}
		})
	}
}

// TestABrokenScaleStreamEndsBeforeItsLastByte proves c-stream's third term over Scale(7558) and
// the large scale, on the unpaged listing of the corpus's largest project: a database error (its
// backend ended), a statement timeout and a write error that is not the client's close, each made
// to happen before the stream's middle fetch, end the body before its last byte and log the
// request's line with aborted=true and its stream_end, a line the access-log judge counts as a 5xx
// (loadtest's TestTheAccessLogJudgeCountsAnAbortedStreamAsAFault); a client that closes there is
// logged 499, with no early end. After each, the pooled connection is back and no backend stands
// idle in transaction.
//
// Scale test: api_issue_list_stream_test and the Job's check-stream mode run it with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests).
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestABrokenScaleStreamEndsBeforeItsLastByte(t *testing.T) {
	const block = 500
	for _, n := range requireIssueListScales(t) {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			database, corpus := openScaleCorpus(t, n)
			target := "/api/v1/issues?project=" + corpus.LargestProject
			middle := n/block/2 + 1
			newRequest := func(ctx context.Context) *http.Request {
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
				req.Header.Set("X-Dispatch-User", scaleCorpusReader)
				return req
			}
			serve := func(t *testing.T, w http.ResponseWriter, req *http.Request, prepare func(served *api.ServerForTest)) (string, any, *apitest.LogBuffer) {
				t.Helper()
				handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Identity: apitest.HeaderIdentity(database)})
				setIssueStreamBlockSize(served, block)
				prepare(served)
				logged := apitest.CaptureLog(t)
				line, panicked := apitest.ServeWith(t, handler, logged, w, req)
				return line, panicked, logged
			}
			endsEarly := func(t *testing.T, line string, panicked any, body []byte, end string) {
				t.Helper()
				if panicked != http.ErrAbortHandler {
					t.Fatalf("panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
				}
				requireCutListing(t, body, n, block)
				if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
					t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
				}
				if got, ok := horizontest.Field(line, "stream_end"); !ok || got != end {
					t.Errorf("line %q: stream_end=%q (%v), want %s", line, got, ok, end)
				}
				requireStreamPoolClean(t, database, 0)
			}

			t.Run("database error", func(t *testing.T) {
				rec := httptest.NewRecorder()
				line, panicked, _ := serve(t, rec, newRequest(context.Background()), func(served *api.ServerForTest) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
						if fetch == middle {
							if _, err := database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID()); err != nil {
								t.Errorf("terminate backend: %v", err)
							}
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, rec.Body.Bytes(), "database")
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != strconv.Itoa(middle) {
					t.Errorf("line %q: stream_fetches=%q (%v), want %d", line, fetches, ok, middle)
				}
			})

			t.Run("statement timeout", func(t *testing.T) {
				rec := httptest.NewRecorder()
				line, panicked, logged := serve(t, rec, newRequest(context.Background()), func(served *api.ServerForTest) {
					setIssueStreamStatementTimeout(served, 20*time.Second)
					setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, tx pgx.Tx) error {
						if fetch != middle {
							return nil
						}
						var bound string
						if err := tx.QueryRow(ctx, "select current_setting('statement_timeout')").Scan(&bound); err != nil {
							return err
						}
						if bound != "20s" {
							t.Errorf("statement_timeout at fetch %d is %s, want the stream's own 20s", fetch, bound)
						}
						for _, statement := range []string{
							"close issue_list_stream",
							"declare issue_list_stream no scroll cursor for select pg_sleep(120)",
							"set local statement_timeout = '1s'",
						} {
							if _, err := tx.Exec(ctx, statement); err != nil {
								return err
							}
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, rec.Body.Bytes(), "database")
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != strconv.Itoa(middle) {
					t.Errorf("line %q: stream_fetches=%q (%v), want %d", line, fetches, ok, middle)
				}
				if !store.TextNamesSQLState(logged.String(), pgerrcode.QueryCanceled) {
					t.Errorf("the stream's warning names no statement timeout (SQLSTATE %s):\n%s", pgerrcode.QueryCanceled, logged.String())
				}
			})

			t.Run("write error with live context", func(t *testing.T) {
				var armed atomic.Bool
				sink := &failingStreamWriter{
					ResponseRecorder: httptest.NewRecorder(),
					writeErr:         errors.New("write reset by peer"),
					failWriteAt:      func(int, []byte) bool { return armed.Load() },
				}
				line, panicked, _ := serve(t, sink, newRequest(context.Background()), func(served *api.ServerForTest) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
						if fetch == middle {
							armed.Store(true)
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, sink.Body.Bytes(), "write")
			})

			t.Run("client closes", func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				rec := httptest.NewRecorder()
				line, panicked, _ := serve(t, rec, newRequest(ctx), func(served *api.ServerForTest) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
						if fetch == middle {
							cancel()
						}
						return nil
					})
				})
				if panicked != http.ErrAbortHandler {
					t.Fatalf("client close: panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
				}
				requireCutListing(t, rec.Body.Bytes(), n, block)
				if status, _ := horizontest.Field(line, "status"); status != "499" {
					t.Errorf("line %q: status=%q, want 499", line, status)
				}
				if _, ok := horizontest.Field(line, "aborted"); ok {
					t.Errorf("line %q: unexpected aborted on client close", line)
				}
				if _, ok := horizontest.Field(line, "stream_end"); ok {
					t.Errorf("line %q: unexpected stream_end on client close", line)
				}
				requireStreamPoolClean(t, database, 0)
			})
		})
	}
}

func requireCutListing(t *testing.T, body []byte, n, block int) {
	t.Helper()
	if bytes.HasSuffix(body, []byte("]\n")) {
		t.Errorf("the body of %d bytes closes its array, want it cut before its last byte", len(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		t.Fatalf("the body of %d bytes starts with %v (%v), want the listing's [", len(body), tok, err)
	}
	whole := 0
	for dec.More() {
		var issue displaymodel.IssueSummary
		if err := dec.Decode(&issue); err != nil {
			break
		}
		whole++
	}
	if whole < block || whole >= n {
		t.Errorf("the cut body holds %d whole issues, want at least the first block's %d and fewer than the listing's %d", whole, block, n)
	}
}

// TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault covers every row of the plan's stream state
// table (except the stalled-reader row, which is TestAStalledReaderEndsAtTheStreamsBound) on small
// fixtures with B set small so a short list spans several blocks, and verifies after every row
// that the pooled connection returned and no backend stands idle in transaction.
//
//nolint:paralleltest // its rows swap the default logger (captureLog, logtest.SetDefault).
func TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault(t *testing.T) {
	t.Run("before first write: database error", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "ERR1", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
			if fetch == 1 {
				_, _ = database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID())
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=ERR1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("pre-write database error panicked with %v, want writeHandlerError 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d body=%s, want 500", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted=%q on pre-write failure", line, aborted)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("first block before first write: chain past IssueDepthCap", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		if _, err := database.Pool.Exec(t.Context(), `
			insert into projects (key, name, default_assignee) values ('CAP1', 'Cap1', 'alice');
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select 'CAP1-' || n, 'CAP1', n, 'Chain ' || n,
			       case when n = 41 then 'triage' else 'todo' end,
			       case when n = 1 then null else 'CAP1-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}',
			       case when n = 41 then '00000001' else lpad((n+10)::text, 8, '0') end
			from generate_series(1, 41) n order by n;
			update projects set next_number = 42 where key = 'CAP1'`); err != nil {
			t.Fatalf("seed 41-issue chain: %v", err)
		}
		wantRec := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CAP1", nil, "alice")
		if wantRec.Code != http.StatusInternalServerError {
			t.Fatalf("chain-past-cap in one block: status=%d body=%s, want 500", wantRec.Code, wantRec.Body.String())
		}
		setIssueStreamBlockSize(served, 2)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CAP1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("first-block chain-past-cap panicked with %v, want 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError || !bytes.Equal(rec.Body.Bytes(), wantRec.Body.Bytes()) {
			t.Fatalf("status=%d body=%q, want 500 %q", rec.Code, rec.Body.String(), wantRec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on first-block refusal", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("first block before first write: malformed claim", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		keys := seedSmallStreamIssues(t, database, "CLM1", 4)
		if _, err := database.Pool.Exec(t.Context(),
			`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[0]); err != nil {
			t.Fatalf("write malformed claim: %v", err)
		}
		wantRec := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CLM1", nil, "alice")
		if wantRec.Code != http.StatusInternalServerError {
			t.Fatalf("malformed claim in one block: status=%d body=%s, want 500", wantRec.Code, wantRec.Body.String())
		}
		setIssueStreamBlockSize(served, 2)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CLM1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("first-block malformed claim panicked with %v, want 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError || !bytes.Equal(rec.Body.Bytes(), wantRec.Body.Bytes()) {
			t.Fatalf("status=%d body=%q, want 500 %q", rec.Code, rec.Body.String(), wantRec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on first-block refusal", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after first write: chain past IssueDepthCap", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		if _, err := database.Pool.Exec(t.Context(), `
			insert into projects (key, name, default_assignee) values ('CAP2', 'Cap2', 'alice');
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select 'CAP2-' || n, 'CAP2', n, 'Chain ' || n,
			       case when n <= 33 then 'triage' else 'done' end,
			       case when n = 1 then null else 'CAP2-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}',
			       lpad(n::text, 8, '0')
			from generate_series(1, 41) n order by n;
			update projects set next_number = 42 where key = 'CAP2'`); err != nil {
			t.Fatalf("seed 41-issue chain: %v", err)
		}
		setIssueStreamBlockSize(served, 2)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CAP2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("late chain-past-cap: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after first write: malformed claim", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		keys := seedSmallStreamIssues(t, database, "CLM2", 6)
		if _, err := database.Pool.Exec(t.Context(),
			`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[4]); err != nil {
			t.Fatalf("write malformed claim: %v", err)
		}
		setIssueStreamBlockSize(served, 2)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CLM2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("late malformed claim: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	for _, lost := range []struct {
		name, statement string
		place           int
		query           string
		written         int
	}{
		{"first block before first write: an issue without its resolved values", `delete from issue_resolved where issue_key = $1`, 0, "project=LOST", 0},
		{"after first write: an issue of a later run without its resolved values", `delete from issue_resolved where issue_key = $1`, 5, "project=LOST", 2},
		{"a page: an issue without its resolved values", `delete from issue_resolved where issue_key = $1`, 5, "project=LOST&limit=6", 0},
		{"first block before first write: a key without its issue's row", `delete from issues where key = $1`, 0, "advances=lost", 0},
		{"after first write: a key of a run's later block without its issue's row", `delete from issues where key = $1`, 5, "advances=lost", 4},
		{"a page: a key without its issue's row", `delete from issues where key = $1`, 5, "advances=lost&limit=6", 0},
	} {
		t.Run(lost.name, func(t *testing.T) {
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			keys := seedSmallStreamIssues(t, database, "LOST", 6)
			priority := apitest.CreateTestPriority(t, handler, map[string]any{"id": "lost", "title": "What loses a row"}, "alice").ID
			var tuples [][]any
			for _, key := range keys {
				tuples = append(tuples, apitest.SeededAdvancesTuple(key, priority, time.Now()))
			}
			apitest.CopySeededRows(t, database, "priority_tuples", apitest.SeededTupleColumns, tuples)
			setIssueStreamBlocks(served, 2, 2)
			setIssueStreamRun(served, 4)
			target := "/api/v1/issues?" + lost.query
			if whole := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); whole.Code != http.StatusOK || strings.Count(whole.Body.String(), `"key":`) != 6 {
				t.Fatalf("before the loss GET %s: status=%d body=%s, want 200 and the 6 issues", target, whole.Code, whole.Body.String())
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), lost.statement, keys[lost.place])
				return err
			}); err != nil {
				t.Fatalf("lose the row of %s: %v", keys[lost.place], err)
			}

			logged := apitest.CaptureLog(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
			wantStatus, wantFields := "500", map[string]string{}
			if lost.written == 0 {
				if panicked != nil || rec.Code != http.StatusInternalServerError || strings.HasPrefix(rec.Body.String(), "[") {
					t.Fatalf("panic=%v status=%d body=%s, want 500 and nothing of the list", panicked, rec.Code, rec.Body.String())
				}
			} else {
				if panicked != http.ErrAbortHandler {
					t.Fatalf("panic=%v status=%d, want http.ErrAbortHandler, which cuts the body", panicked, rec.Code)
				}
				requireCutListing(t, rec.Body.Bytes(), lost.written+1, lost.written)
				wantStatus, wantFields = "200", map[string]string{"aborted": "true", "stream_end": "database"}
			}
			if status, _ := horizontest.Field(line, "status"); status != wantStatus {
				t.Errorf("line %q: status=%q, want %s", line, status, wantStatus)
			}
			for _, field := range []string{"aborted", "stream_end"} {
				if got, _ := horizontest.Field(line, field); got != wantFields[field] {
					t.Errorf("line %q: %s=%q, want %q", line, field, got, wantFields[field])
				}
			}
			requireStreamPoolClean(t, database, 0)
		})
	}

	t.Run("before its stream: judged route_status, no roster, routed issue listed", func(t *testing.T) {
		roster := &apitest.FakeRoster{}
		roster.Down.Store(true)
		handler, database := testserver.RouteStatusServer(t, roster)
		apitest.RoutedIssueKey(t, handler, "role:sre")
		logged := apitest.CaptureLog(t)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=TEST&route_status=live", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "ENVOY_UNAVAILABLE") {
			t.Fatalf("status=%d body=%s, want 503 ENVOY_UNAVAILABLE", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "503" {
			t.Errorf("line %q: status=%q, want 503", line, status)
		}
		if _, ok := horizontest.Field(line, "stream_fetches"); ok {
			t.Errorf("a refusal that starts no stream wrote a line with stream_fetches: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("judged route_status, no roster, no routed issue listed", func(t *testing.T) {
		roster := &apitest.FakeRoster{}
		roster.Down.Store(true)
		handler, database := testserver.RouteStatusServer(t, roster)
		seedSmallStreamIssues(t, database, "UNRT", 2)
		logged := apitest.CaptureLog(t)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=UNRT&route_status=live", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
			t.Fatalf("status=%d body=%q, want 200 \"[]\\n\"", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "200" {
			t.Errorf("line %q: status=%q, want 200", line, status)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after first fetch between fetches: pg_terminate_backend", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "TERM", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
			if fetch == 2 {
				if _, err := database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID()); err != nil {
					t.Errorf("terminate backend: %v", err)
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=TERM", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("terminated backend: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if status, _ := horizontest.Field(line, "status"); status != "200" {
			t.Errorf("line %q: status=%q, want 200", line, status)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("between fetches: statement_timeout", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "STMT", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamStatementTimeout(served, 2*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, tx pgx.Tx) error {
			if fetch != 2 {
				return nil
			}
			for _, statement := range []string{
				"close issue_list_stream",
				"declare issue_list_stream no scroll cursor for select pg_sleep(5)",
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=STMT", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		mark := logged.Len()
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("statement_timeout: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != "2" {
			t.Errorf("line %q: stream_fetches=%q (%v), want 2", line, fetches, ok)
		}
		if logs := logged.String()[mark:]; !store.TextNamesSQLState(logs, pgerrcode.QueryCanceled) {
			t.Errorf("the stream's warning names no statement timeout (SQLSTATE %s):\n%s", pgerrcode.QueryCanceled, logs)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("between fetches slow reader: stream bound passes", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "BND1", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBound(served, 2*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 2 {
				select {
				case <-ctx.Done():
				case <-time.After(20 * time.Second):
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=BND1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("stream bound passed: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "timeout" {
			t.Errorf("line %q: stream_end=%q (%v), want timeout", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("write error with live context", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "WERR", 6)
		setIssueStreamBlockSize(served, 2)
		logged := apitest.CaptureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			failAfterN:       1,
			writeErr:         errors.New("write reset by peer"),
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=WERR", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("write error: panic=%v, want http.ErrAbortHandler", panicked)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(sink.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after handler returns gzipped: trailer fails with live context", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "GZT1", 6)
		setIssueStreamBlockSize(served, 2)
		logged := apitest.CaptureLog(t)

		var trailerArmed atomic.Bool
		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         errors.New("broken pipe on gzip trailer"),
			failWriteAt: func(_ int, _ []byte) bool {
				return trailerArmed.Load()
			},
		}
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 4 {
				trailerArmed.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=GZT1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := apitest.ServeWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("gzip trailer failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if gz, err := gzip.NewReader(bytes.NewReader(sink.Body.Bytes())); err == nil {
			_, readErr := io.ReadAll(gz)
			closeErr := gz.Close()
			if readErr == nil && closeErr == nil {
				t.Errorf("expected incomplete gzip body without trailer, but gunzip succeeded")
			}
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after handler returns gzipped: trailer fails with client closed", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "GZT2", 6)
		setIssueStreamBlockSize(served, 2)
		logged := apitest.CaptureLog(t)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var trailerArmed atomic.Bool
		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         errors.New("broken pipe on gzip trailer after client close"),
			failWriteAt: func(_ int, _ []byte) bool {
				if trailerArmed.Load() {
					cancel()
					return true
				}
				return false
			},
		}
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 4 {
				trailerArmed.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=GZT2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := apitest.ServeWith(t, handler, logged, sink, req)
		if panicked != nil {
			t.Fatalf("gzip trailer with client closed: panic=%v, want nil", panicked)
		}
		if status, _ := horizontest.Field(line, "status"); status != "499" {
			t.Errorf("line %q: status=%q, want 499", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on client close", line)
		}
		if _, ok := horizontest.Field(line, "stream_end"); ok {
			t.Errorf("line %q: unexpected stream_end on client close", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after handler returns identity: last flush fails", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "FLS1", 6)
		setIssueStreamBlockSize(served, 2)
		logged := apitest.CaptureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         errors.New("last flush failed"),
		}
		sink.onWrite = func(_ int, body []byte) {
			if bytes.HasSuffix(body, []byte("]\n")) {
				sink.failFlush.Store(true)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=FLS1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("identity last flush failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after handler returns gzipped: trailer succeeded and last flush fails", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "FLS2", 6)
		setIssueStreamBlockSize(served, 2)
		logged := apitest.CaptureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         errors.New("last flush failed after gzip trailer"),
		}
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 4 {
				sink.failFlush.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=FLS2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := apitest.ServeWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("gzip last flush failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after first write before bound: client closes", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		seedSmallStreamIssues(t, database, "CLS1", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBound(served, 30*time.Second)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 2 {
				cancel()
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := apitest.CaptureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=CLS1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("client close after the first write: panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil || rec.Body.Len() == 0 {
			t.Errorf("the client's close left a body of %d bytes that is a whole array (%v), want the first block alone, cut", rec.Body.Len(), err)
		}
		if status, _ := horizontest.Field(line, "status"); status != "499" {
			t.Errorf("line %q: status=%q, want 499", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on client close", line)
		}
		if _, ok := horizontest.Field(line, "stream_end"); ok {
			t.Errorf("line %q: unexpected stream_end on client close", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("complete streams: empty, B-1, B, B+1 and route_status=unknown", func(t *testing.T) {
		roster := &apitest.FakeRoster{}
		roster.Set("ses-sre", "sre")
		handler, database, served := testserver.CachedRouteStatusServer(t, roster)
		(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
		setIssueStreamBlockSize(served, 2)

		seedSmallStreamIssues(t, database, "ZERO", 0)
		seedSmallStreamIssues(t, database, "ONE", 1)
		seedSmallStreamIssues(t, database, "TWO", 2)
		seedSmallStreamIssues(t, database, "THREE", 3)

		unkKeys := seedSmallStreamIssues(t, database, "UNK0", 4)
		for _, k := range unkKeys {
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, k); err != nil {
				t.Fatalf("route %s: %v", k, err)
			}
		}

		logged := apitest.CaptureLog(t)
		for _, tc := range []struct {
			name          string
			target        string
			wantCount     int
			wantFetches   string
			wantFirstByte bool
		}{
			{"empty", "/api/v1/issues?project=ZERO", 0, "1", false},
			{"B-1 rows", "/api/v1/issues?project=ONE", 1, "1", false},
			{"B rows", "/api/v1/issues?project=TWO", 2, "2", false},
			{"B+1 rows", "/api/v1/issues?project=THREE", 3, "2", true},
			{"route_status=unknown keeping no issue", "/api/v1/issues?project=UNK0&route_status=unknown", 0, "1", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, tc.target, nil)
				req.Header.Set("X-Dispatch-User", "alice")
				line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
				if panicked != nil {
					t.Fatalf("unexpected panic: %v", panicked)
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
				}
				if !bytes.HasSuffix(rec.Body.Bytes(), []byte("]\n")) {
					t.Errorf("body does not end with ]\\n: %q", rec.Body.String())
				}
				got := apitest.DecodeBody[[]displaymodel.IssueSummary](t, rec)
				if len(got) != tc.wantCount {
					t.Fatalf("got %d issues, want %d", len(got), tc.wantCount)
				}
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != tc.wantFetches {
					t.Errorf("line %q: stream_fetches=%q (%v), want %s", line, fetches, ok, tc.wantFetches)
				}
				if _, ok := horizontest.Field(line, "stream_hold_start_ms"); !ok {
					t.Errorf("line %q: missing stream_hold_start_ms", line)
				}
				if _, ok := horizontest.Field(line, "stream_hold_ms"); !ok {
					t.Errorf("line %q: missing stream_hold_ms", line)
				}
				_, hasFirstByte := horizontest.Field(line, "first_byte_ms")
				if hasFirstByte != tc.wantFirstByte {
					t.Errorf("line %q: has first_byte_ms=%v, want %v", line, hasFirstByte, tc.wantFirstByte)
				}
				if _, ok := horizontest.Field(line, "aborted"); ok {
					t.Errorf("line %q: unexpected aborted", line)
				}
				if _, ok := horizontest.Field(line, "stream_end"); ok {
					t.Errorf("line %q: unexpected stream_end", line)
				}
				requireStreamPoolClean(t, database, 0)
			})
		}
	})

	t.Run("a stream whose first flush follows its last fetch with rows, identity and gzip", func(t *testing.T) {
		roster := &apitest.FakeRoster{}
		roster.Down.Store(true)
		handler, database, served := testserver.CachedRouteStatusServer(t, roster)
		(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
		for _, key := range seedSmallStreamIssues(t, database, "LATE", 2) {
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:sre', title = key where key = $1`, key); err != nil {
				t.Fatalf("route %s: %v", key, err)
			}
		}
		seedSmallStreamIssues(t, database, "DENSE", 3)

		logged := apitest.CaptureLog(t)
		for _, tc := range []struct {
			name, target, encoding string
			block, wantCount       int
			wantFetches            string
			wantFirstByte          bool
		}{
			{"two blocks of one issue, identity", "/api/v1/issues?project=LATE", "", 1, 2, "3", false},
			{"two blocks of one issue, gzip", "/api/v1/issues?project=LATE", "gzip", 1, 2, "3", false},
			{"B+1 rows, gzip", "/api/v1/issues?project=DENSE", "gzip", 2, 3, "2", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setIssueStreamBlockSize(served, tc.block)
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, tc.target, nil)
				req.Header.Set("X-Dispatch-User", "alice")
				if tc.encoding != "" {
					req.Header.Set("Accept-Encoding", tc.encoding)
				}
				line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
				if panicked != nil {
					t.Fatalf("unexpected panic: %v", panicked)
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
				}
				body := rec.Body.Bytes()
				if tc.encoding == "gzip" {
					if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
						t.Fatalf("Content-Encoding %q, want gzip", got)
					}
					body = apitest.Gunzip(t, body)
				}
				var got []displaymodel.IssueSummary
				if err := json.Unmarshal(body, &got); err != nil || len(got) != tc.wantCount {
					t.Fatalf("body %q: %d issues (%v), want %d", body, len(got), err, tc.wantCount)
				}
				if tc.wantCount == 2 && (len(body) < core.CompressibleMinimumForTest || len(body) >= 2*core.CompressibleMinimumForTest) {
					t.Fatalf("the listing's body is %d bytes: its two issues must cross the stream's first flush at %d bytes together and not alone", len(body), core.CompressibleMinimumForTest)
				}
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != tc.wantFetches {
					t.Errorf("line %q: stream_fetches=%q (%v), want %s", line, fetches, ok, tc.wantFetches)
				}
				if _, hasFirstByte := horizontest.Field(line, "first_byte_ms"); hasFirstByte != tc.wantFirstByte {
					t.Errorf("line %q: has first_byte_ms=%v, want %v", line, hasFirstByte, tc.wantFirstByte)
				}
				requireStreamPoolClean(t, database, 0)
			})
		}
	})
}

type issueStreamTreeRead struct {
	deadline time.Time
	bounded  bool
	held     bool
}

type issueStreamTreeTrace struct {
	read func(issueStreamTreeRead)
}

func (trace *issueStreamTreeTrace) Sent(ctx context.Context, sql string) {
	if strings.TrimSpace(sql) == strings.TrimSpace(texttrees.ReadStatement) {
		deadline, bounded := ctx.Deadline()
		trace.read(issueStreamTreeRead{deadline: deadline, bounded: bounded, held: poolguard.HoldsPooledConnection(ctx)})
	}
}

func (trace *issueStreamTreeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.Sent(ctx, data.SQL)
	return ctx
}

func (*issueStreamTreeTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *issueStreamTreeTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		trace.Sent(ctx, query.SQL)
	}
	return ctx
}

func (*issueStreamTreeTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*issueStreamTreeTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestAStreamShapesItsFinalComponentReasonBeforeReleasingItsTransaction verifies that a cold
// final reason completes with its display tree while text_trees stays locked, without a second
// connection, and answers the bytes of one block that holds every issue.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAStreamShapesItsFinalComponentReasonBeforeReleasingItsTransaction(t *testing.T) {
	type streamEvent struct {
		locked   bool
		ended    bool
		read     *issueStreamTreeRead
		response *http.Response
		body     []byte
		err      error
	}
	var events testwait.Stream[streamEvent]
	rawDB := storetest.Open(t)
	trace := &issueStreamTreeTrace{read: func(read issueStreamTreeRead) {
		events.Add(streamEvent{read: &read})
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rawDB, Identity: apitest.HeaderIdentity(rawDB), Tracer: trace,
	})
	setIssueStreamBlocks(served, 2, 2)
	keys := seedSmallStreamIssues(t, rawDB, "FINAL", 3)
	reason := apitest.UnshownText(t.Name() + " cold final reason")
	if _, err := rawDB.Pool.Exec(t.Context(),
		`insert into issue_components (issue_key, mode, reason) values ($1, 'none', $2)`, keys[2], reason); err != nil {
		t.Fatalf("seed the final issue's component reason: %v", err)
	}
	baseAcquired := database.Pool.Stat().AcquiredConns()
	lockTx, err := rawDB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the text_trees lock transaction: %v", err)
	}
	unlock := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = lockTx.Rollback(ctx)
	})
	defer unlock()
	setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) (err error) {
		if fetch != 2 {
			return nil
		}
		defer func() { events.Add(streamEvent{locked: err == nil, err: err}) }()
		if _, err := lockTx.Exec(ctx, "lock table public.text_trees in access exclusive mode"); err != nil {
			return fmt.Errorf("lock text_trees before the final fetch: %w", err)
		}
		if got := database.Pool.Stat().AcquiredConns(); got != baseAcquired+1 {
			return fmt.Errorf("before the final fetch: acquired=%d, want %d", got, baseAcquired+1)
		}
		return nil
	})
	logged := apitest.CaptureLog(t)
	ctx, cancel := context.WithCancel(t.Context())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { events.Add(streamEvent{ended: true}) }()
		handler.ServeHTTP(w, r)
	}))
	defer func() {
		cancel()
		ts.CloseClientConnections()
		ts.Close()
		unlock()
	}()
	client := ts.Client()
	target := "/api/v1/issues?project=FINAL"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+target, nil)
	if err != nil {
		t.Fatalf("new stream request: %v", err)
	}
	req.Header.Set("X-Dispatch-User", "alice")
	req.Header.Set(texttrees.Header, "1")
	req.Header.Set("Accept-Encoding", "identity")
	go func() {
		response, err := client.Do(req)
		if err != nil {
			events.Add(streamEvent{err: fmt.Errorf("GET the streamed listing: %w", err)})
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			err = fmt.Errorf("read the body while text_trees stayed locked: %w", err)
		}
		events.Add(streamEvent{response: response, body: body, err: err})
	}()
	var response *http.Response
	var body []byte
	locked, ended := false, false
	for !locked || !ended || response == nil {
		event := testwait.Next(t, "the stream's lock, tree reads, response or handler completion", &events, func(streamEvent) bool { return true })
		if event.err != nil {
			t.Fatalf("stream event: %v", event.err)
		}
		switch {
		case event.read != nil:
			t.Fatalf("the final reason read text_trees while its table stayed locked: deadline=%v bounded=%v pooled_connection_held=%v",
				event.read.deadline, event.read.bounded, event.read.held)
		case event.locked:
			locked = true
		case event.ended:
			if !locked {
				t.Fatal("the stream handler returned before the text_trees lock hook ran")
			}
			ended = true
		case event.response != nil:
			response, body = event.response, event.body
		}
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stream status=%d body=%s, want 200", response.StatusCode, body)
	}
	var issues []displaymodel.IssueSummary
	if err := json.Unmarshal(body, &issues); err != nil {
		t.Fatalf("decode the complete listing: %v\n%s", err, body)
	}
	gotKeys := make([]string, len(issues))
	for index := range issues {
		gotKeys[index] = issues[index].Key
	}
	if !slices.Equal(gotKeys, keys) {
		t.Fatalf("issue order=%v, want %v", gotKeys, keys)
	}
	final := issues[len(issues)-1]
	if final.Components.Mode != "none" || final.Components.Reason == nil || *final.Components.Reason != reason {
		t.Fatalf("final components=%+v, want mode=none reason=%q", final.Components, reason)
	}
	if got := apitest.TreeText(t, json.RawMessage(final.ComponentsReasonTree)); got != reason {
		t.Errorf("final reason tree text=%q, want %q", got, reason)
	}
	if got := database.Pool.Stat().AcquiredConns(); got != baseAcquired {
		t.Errorf("completed stream acquired=%d while text_trees stayed locked, want %d", got, baseAcquired)
	}
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("got %d access-log lines, want 1:\n%s", len(lines), logged.String())
	}
	line := lines[0]
	for field, want := range map[string]string{"status": "200", "stream_fetches": "2"} {
		if got, ok := horizontest.Field(line, field); !ok || got != want {
			t.Errorf("line %q: %s=%q (%v), want %s", line, field, got, ok, want)
		}
	}
	for _, field := range []string{"stream_hold_start_ms", "stream_hold_ms"} {
		value, ok := horizontest.Field(line, field)
		if milliseconds, err := strconv.ParseFloat(value, 64); !ok || err != nil || milliseconds < 0 {
			t.Errorf("line %q: %s=%q (%v), want a nonnegative duration", line, field, value, ok)
		}
	}
	for _, field := range []string{"aborted", "stream_end"} {
		if _, ok := horizontest.Field(line, field); ok {
			t.Errorf("successful stream carries %s: %s", field, line)
		}
	}
	unlock()
	requireStreamPoolClean(t, database, baseAcquired)
	setIssueStreamBeforeFetch(served, nil)
	setIssueStreamBlocks(served, 0, 0)
	whole := apitest.TreesRequest(t, handler, target, true)
	if whole.Code != http.StatusOK || !bytes.Equal(body, whole.Body.Bytes()) {
		t.Fatalf("the body of several blocks differs from one block's, status=%d\nblocks: %s\none block: %s",
			whole.Code, body, whole.Body.Bytes())
	}
	requireStreamPoolClean(t, database, baseAcquired)
}

type issueStreamCommitContextKey struct{}

type issueStreamCommitTrace struct {
	backend atomic.Uint32
	ended   atomic.Bool
	cancel  context.CancelFunc
}

func (trace *issueStreamCommitTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (trace *issueStreamCommitTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func (trace *issueStreamCommitTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	last := data.Batch.QueuedQueries[data.Batch.Len()-1]
	if last.SQL == "commit" && conn.PgConn().PID() == trace.backend.Load() {
		return context.WithValue(ctx, issueStreamCommitContextKey{}, true)
	}
	return ctx
}

func (trace *issueStreamCommitTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (trace *issueStreamCommitTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if ctx.Value(issueStreamCommitContextKey{}) == nil || data.Err != nil {
		return
	}
	if trace.cancel != nil {
		trace.cancel()
	} else if ctx.Done() != nil {
		<-ctx.Done()
	}
	trace.ended.Store(true)
}

// TestAStreamDoesNotCompleteAfterItsFinalCommitContextEnds verifies that cancellation between
// the final commit and body write leaves a cut body and distinguishes its bound from a client close.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAStreamDoesNotCompleteAfterItsFinalCommitContextEnds(t *testing.T) {
	for _, clientCloses := range []bool{false, true} {
		name := "stream bound"
		if clientCloses {
			name = "client close"
		}
		t.Run(name, func(t *testing.T) {
			trace := &issueStreamCommitTrace{}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
			setIssueStreamBlocks(served, 2, 2)
			seedSmallStreamIssues(t, database, "END", 3)
			setIssueStreamBound(served, 2*time.Second)
			setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
				if fetch == 2 {
					trace.backend.Store(tx.Conn().PgConn().PID())
				}
				return nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if clientCloses {
				trace.cancel = cancel
			}
			logged := apitest.CaptureLog(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=END", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			line, panicked := apitest.ServeWith(t, handler, logged, rec, req)
			if !trace.ended.Load() {
				t.Fatal("the stream did not reach its successful final commit")
			}
			if panicked != http.ErrAbortHandler {
				t.Fatalf("panic=%v, want http.ErrAbortHandler", panicked)
			}
			requireCutListing(t, rec.Body.Bytes(), 3, 2)
			if clientCloses {
				if status, _ := horizontest.Field(line, "status"); status != "499" {
					t.Errorf("line %q: status=%q, want 499", line, status)
				}
				for _, field := range []string{"aborted", "stream_end"} {
					if _, ok := horizontest.Field(line, field); ok {
						t.Errorf("client close carries %s: %s", field, line)
					}
				}
			} else {
				for field, want := range map[string]string{"status": "200", "aborted": "true", "stream_end": "timeout"} {
					if got, ok := horizontest.Field(line, field); !ok || got != want {
						t.Errorf("line %q: %s=%q (%v), want %s", line, field, got, ok, want)
					}
				}
			}
			requireStreamPoolClean(t, database, 0)
		})
	}
}

// TestAStreamAnswersTheSnapshotItStarted verifies that a streamed listing reads one consistent
// snapshot: a writer pauses the response at its first body write (which both the base and the head
// make) while another connection changes a status, changes a rank, inserts an issue and reparents
// one, and commits; after resuming, the body equals the listing read before the changes.
//
// It proves that a cursor of several fetches stays on its repeatable-read snapshot across commits.
func TestAStreamAnswersTheSnapshotItStarted(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	keys := seedSmallStreamIssues(t, database, "SNAP", 6)
	setIssueStreamBlockSize(served, 2)

	before := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=SNAP", nil, "alice")
	if before.Code != http.StatusOK {
		t.Fatalf("baseline read: status=%d body=%s", before.Code, before.Body.String())
	}

	pw := newPausingWriter()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SNAP", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		handler.ServeHTTP(pw, req)
	}()

	testwait.Receive(t, "stream to make its first body write", pw.wrote)

	ctx := t.Context()
	mutate, err := database.Pool.Begin(ctx)
	if err != nil {
		close(pw.release)
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	for _, statement := range []struct {
		sql       string
		arguments []any
	}{
		{`update issues set status = 'done', closed_at = now() where key = $1`, []any{keys[4]}},
		{`update issues set rank = '00000000' where key = $1`, []any{keys[5]}},
		{`update issues set parent_key = $1 where key = $2`, []any{keys[0], keys[3]}},
		{`insert into issues (key, project_key, number, title, status, rank, created_by, assignee)
			values ('SNAP-99', 'SNAP', 99, 'Inserted mid-stream', 'triage', '00000000', '{"kind":"user","id":"alice"}', 'alice')`, nil},
	} {
		if _, err := mutate.Exec(ctx, statement.sql, statement.arguments...); err != nil {
			_ = mutate.Rollback(ctx)
			close(pw.release)
			t.Fatalf("mutate issues mid-stream: %v", err)
		}
	}
	if err := mutate.Commit(ctx); err != nil {
		close(pw.release)
		t.Fatalf("commit the writer's transaction: %v", err)
	}

	close(pw.release)
	testwait.Receive(t, "stream to finish after release", done)

	if pw.Code != http.StatusOK {
		t.Fatalf("streamed status=%d body=%s", pw.Code, pw.Body.String())
	}
	if !bytes.Equal(pw.Body.Bytes(), before.Body.Bytes()) {
		t.Fatalf("streamed body after mid-stream writes differs from pre-write snapshot:\ngot:  %s\nwant: %s",
			pw.Body.String(), before.Body.String())
	}
	requireStreamPoolClean(t, database, 0)
}

// TestAStreamReadsAFirstBlockThenFullOnes holds the stream's sequence: its first fetch asks for the
// keys of one largest block, 4,000. A list that ends there is one run and one block. A longer one writes
// its first 50 issues first, and each fetch after that fills a run of 40,000. The stream ends at the
// first fetch that returns fewer keys than it asked for. The values beside the rows are read once for a
// run, and the rows in blocks of at most the largest. Each body, plain and with gzip, equals the one of
// a block that holds every issue.
func TestAStreamReadsAFirstBlockThenFullOnes(t *testing.T) {
	t.Parallel()
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, rawDB, sent)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: sentDB, Identity: apitest.HeaderIdentity(sentDB)})
	type sequence struct{ asked, runs, blocks []int }
	read := func(filter, coding string, issues int) ([]byte, sequence) {
		t.Helper()
		before := len(sent.Statements())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?"+filter, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", coding)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", filter, rec.Code, rec.Body.String())
		}
		body := rec.Body.Bytes()
		if rec.Header().Get("Content-Encoding") == "gzip" {
			body = apitest.Gunzip(t, body)
		} else if coding == "gzip" && len(body) >= core.CompressibleMinimumForTest {
			t.Fatalf("%s: a body of %d bytes is not compressed for a request that accepts gzip", filter, len(body))
		}
		var listed []displaymodel.IssueSummary
		if err := json.Unmarshal(body, &listed); err != nil || len(listed) != issues {
			t.Fatalf("%s: got %d issues (%v), want %d", filter, len(listed), err, issues)
		}
		var ran sequence
		for _, statement := range sent.Statements()[before:] {
			keys, _ := statement.Strings(0)
			switch {
			case statement.SQL == api.IssueFactsQueryForTest:
				ran.runs = append(ran.runs, len(keys))
			case statement.SQL == api.IssueRowsQueryForTest:
				ran.blocks = append(ran.blocks, len(keys))
			case isCursorFetch(statement.SQL):
				asked, err := strconv.Atoi(strings.Fields(statement.SQL)[2])
				if err != nil {
					t.Fatalf("%s: fetch %q names no row count", filter, statement.SQL)
				}
				ran.asked = append(ran.asked, asked)
			}
		}
		return body, ran
	}
	seedSmallStreamIssues(t, rawDB, "USUAL", 60)
	for _, tc := range []struct {
		filter string
		issues int
		want   sequence
	}{
		{"project=NONE", 0, sequence{asked: []int{4000}}},
		{"advances=none-advances", 0, sequence{asked: []int{4000}}},
		{"advances=none-advances&open=true", 0, sequence{asked: []int{4000}}},
		{"project=USUAL", 60, sequence{[]int{4000}, []int{60}, []int{60}}},
	} {
		if _, ran := read(tc.filter, "identity", tc.issues); !reflect.DeepEqual(ran, tc.want) {
			t.Errorf("%s: the stream asked for, ran and read %v keys, want %v", tc.filter, ran, tc.want)
		}
	}
	for index, tc := range []struct {
		name            string
		issues, largest int
		want            sequence
	}{
		{"an empty list", 0, 3, sequence{asked: []int{3}}},
		{"a list shorter than the first block", 1, 3, sequence{[]int{3}, []int{1}, []int{1}}},
		{"a list shorter than the largest block", 2, 3, sequence{[]int{3}, []int{2}, []int{2}}},
		{"a list of the largest block's size", 3, 3, sequence{[]int{3, 5}, []int{2, 1}, []int{2, 1}}},
		{"a block larger than the one before it", 5, 3, sequence{[]int{3, 5}, []int{2, 3}, []int{2, 3}}},
		{"a full last run that ends at a block's edge", 8, 3, sequence{[]int{3, 5, 6}, []int{2, 6}, []int{2, 3, 3}}},
		{"a full last run that ends inside a block", 8, 4, sequence{[]int{4, 4, 6}, []int{2, 6}, []int{2, 4, 2}}},
		{"two runs, the last one short", 12, 3, sequence{[]int{3, 5, 6}, []int{2, 6, 4}, []int{2, 3, 3, 3, 1}}},
		{"two runs, the last one full", 14, 3, sequence{[]int{3, 5, 6, 6}, []int{2, 6, 6}, []int{2, 3, 3, 3, 3}}},
	} {
		project := fmt.Sprintf("GROW%d", index)
		seedSmallStreamIssues(t, rawDB, project, tc.issues)
		setIssueStreamBlockSize(served, tc.issues+1)
		whole, _ := read("project="+project, "identity", tc.issues)
		setIssueStreamBlocks(served, 2, tc.largest)
		setIssueStreamRun(served, 6)
		for _, coding := range []string{"identity", "gzip"} {
			body, ran := read("project="+project, coding, tc.issues)
			if !reflect.DeepEqual(ran, tc.want) {
				t.Errorf("%s (%s): the stream asked for, ran and read %v keys, want %v", tc.name, coding, ran, tc.want)
			}
			if !bytes.Equal(body, whole) {
				t.Errorf("%s (%s): the body differs from one block's:\n%s\nwant\n%s", tc.name, coding, body, whole)
			}
		}
	}
	requireStreamPoolClean(t, sentDB, 0)
}

// TestAShortListTakesTwoRoundTrips holds how often a listing waits for the database from the begin
// of its transaction to the commit, on a connection that has prepared its statements: over a network a
// list pays for each time.
func TestAShortListTakesTwoRoundTrips(t *testing.T) {
	t.Parallel()
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, storetest.SingleConnection(t, rawDB), sent)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: sentDB, Identity: apitest.HeaderIdentity(sentDB)})
	seedSmallStreamIssues(t, rawDB, "SHORT", 3)
	seedSmallStreamIssues(t, rawDB, "LONGER", 5)
	seedSmallPriority(t, rawDB, "trips", "SHORT")
	setIssueStreamBlocks(served, 2, 4)
	const opening, block, fetch, last = "begin declare fetch", "values rows", "fetch", "values rows commit"
	for _, tc := range []struct {
		query  string
		issues int
		want   []string
	}{
		{"project=NONE", 0, []string{opening, "commit"}},
		{"project=SHORT", 3, []string{opening, last}},
		{"advances=trips", 3, []string{opening, last}},
		{"advances=trips&open=true", 3, []string{opening, last}},
		{"route_status=no_holder&project=SHORT", 0, []string{opening, "commit"}},
		{"project=LONGER", 5, []string{opening, block, fetch, last}},
		{"project=SHORT&limit=3", 3, []string{"begin", last}},
		{"advances=trips&limit=2", 2, []string{"begin", last}},
	} {
		var trips []string
		for range 2 {
			before := sent.RoundTripCount()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+tc.query, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%.300s", tc.query, response.Code, response.Body.String())
			}
			if listed := bytes.Count(response.Body.Bytes(), []byte(`"key":`)); listed != tc.issues {
				t.Fatalf("%s answers %d issues, want %d", tc.query, listed, tc.issues)
			}
			trips = tripsOfItsTransaction(sent.RoundTripsSince(before))
		}
		if !slices.Equal(trips, tc.want) {
			t.Errorf("%s waits for the database %d times, %q, want %d, %q", tc.query, len(trips), trips, len(tc.want), tc.want)
		}
	}
}

func tripsOfItsTransaction(sent []storetest.RoundTrip) []string {
	var trips []string
	for _, trip := range sent {
		var words []string
		for _, statement := range trip.Statements {
			switch word, _, _ := strings.Cut(strings.TrimSpace(statement.SQL), " "); {
			case statement.SQL == api.IssueFactsQueryForTest:
				words = append(words, "values")
			case statement.SQL == api.IssueRowsQueryForTest:
				words = append(words, "rows")
			case slices.Contains([]string{"begin", "declare", "fetch", "commit"}, word):
				words = append(words, word)
			}
		}
		switch named := strings.Join(words, " "); {
		case strings.HasPrefix(named, "begin"):
			trips = []string{named}
		case trips != nil && !strings.HasSuffix(trips[len(trips)-1], "commit"):
			trips = append(trips, named)
		}
	}
	return trips
}

func seedSmallPriority(t *testing.T, database *store.Store, id, project string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		with priority as (
			insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('priority', $1, 'priority', 'project', 'live', jsonb_build_object('title', $1::text, 'owner', 'alice', 'rank', 'a', 'description', ''),
			        now(), '{"kind":"user","id":"alice"}', 0)
		)
		insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
		                              last_seq, last_event_at, last_event_at_seq, rank, created_at)
		select $1, key, true, false, project_key, status, closed_at, claimed_by is not null,
		       last_seq, last_event_at, last_event_at_seq, rank, created_at
		from issues where project_key = $2`, id, project); err != nil {
		t.Fatalf("seed the priority %s: %v", id, err)
	}
}

// TestAStreamResolvesAStaleRosterBeforeItHoldsAConnection verifies that a streamed listing on a
// 1-connection pool resolves and stores a stale roster BEFORE taking its transaction connection,
// so neither one listing nor two concurrent listings can deadlock waiting for a connection to
// store the refreshed roster, and SentStatements shows the roster write before BEGIN/DECLARE.
func TestAStreamResolvesAStaleRosterBeforeItHoldsAConnection(t *testing.T) {
	t.Parallel()
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, storetest.SingleConnection(t, rawDB), sent)

	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    sentDB,
		EnvoyURL: listenerURL,
		Identity: apitest.HeaderIdentity(sentDB),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheTimeoutForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun

	keys := seedSmallStreamIssues(t, rawDB, "ROST", 4)
	for _, k := range keys {
		if _, err := rawDB.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, k); err != nil {
			t.Fatalf("route %s: %v", k, err)
		}
	}
	setIssueStreamBlockSize(served, 2)

	expireRoster := func() {
		if _, err := rawDB.Pool.Exec(t.Context(), `
			insert into route_roster (id, answered, sessions, sent_at, expires_at, reason, reason_sent_at)
			values (true, true, '[]'::jsonb, now() - interval '2 minutes', now() - interval '1 minute', '', now() - interval '2 minutes')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
			    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
			    reason = excluded.reason, reason_sent_at = excluded.reason_sent_at`); err != nil {
			t.Fatalf("seed stale route_roster: %v", err)
		}
		core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
		(*core.RosterCacheBuiltSentForTest(api.ServerRostersForTest(served))) = time.Time{}
		core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	}

	expireRoster()
	before := len(sent.Statements())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=ROST", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("single listing: status=%d body=%s", rec.Code, rec.Body.String())
	}
	listed := apitest.DecodeBody[[]displaymodel.IssueSummary](t, rec)
	if len(listed) != 4 {
		t.Fatalf("got %d issues, want 4", len(listed))
	}
	for _, item := range listed {
		if item.RouteStatus == nil || *item.RouteStatus != model.RouteLive {
			t.Fatalf("issue %s route_status=%v, want live", item.Key, item.RouteStatus)
		}
	}
	stmts := sent.Statements()[before:]
	rosterStoreIdx, declareIdx := -1, -1
	for i, st := range stmts {
		lower := strings.ToLower(st.SQL)
		if strings.Contains(lower, "insert into route_roster") && rosterStoreIdx < 0 {
			rosterStoreIdx = i
		}
		if _, ok := apitest.SplitCursorDeclare(st.SQL); ok && declareIdx < 0 {
			declareIdx = i
		}
	}
	if rosterStoreIdx < 0 || declareIdx < 0 {
		t.Fatalf("expected both route_roster store (%d) and cursor DECLARE (%d) in SentStatements", rosterStoreIdx, declareIdx)
	}
	if rosterStoreIdx > declareIdx {
		t.Fatalf("route_roster store (stmt %d) ran after cursor DECLARE (stmt %d), want before", rosterStoreIdx, declareIdx)
	}

	expireRoster()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer ccancel()
			r := httptest.NewRequestWithContext(cctx, http.MethodGet, "/api/v1/issues?project=ROST", nil)
			r.Header.Set("X-Dispatch-User", "alice")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				errs <- fmt.Errorf("reader %d: status=%d body=%s", idx, w.Code, w.Body.String())
				return
			}
			var items []displaymodel.IssueSummary
			if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
				errs <- fmt.Errorf("reader %d: decode: %v", idx, err)
				return
			}
			for _, it := range items {
				if it.RouteStatus == nil || *it.RouteStatus != model.RouteLive {
					errs <- fmt.Errorf("reader %d: %s route_status=%v, want live", idx, it.Key, it.RouteStatus)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	requireStreamPoolClean(t, sentDB, 0)
}

func TestAStreamHoldsNoConnectionWhileItWritesItsLastBlock(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seedSmallStreamIssues(t, database, "LAST", 5)
	base := database.Pool.Stat().AcquiredConns()
	for _, c := range []struct {
		name           string
		first, largest int
		held           []int32
	}{
		{"one block", 5, 6, []int32{0}},
		{"three blocks", 2, 2, []int32{1, 1, 0}},
	} {
		setIssueStreamBlocks(served, c.first, c.largest)
		var held []int32
		writer := &failingStreamWriter{ResponseRecorder: httptest.NewRecorder(), onWrite: func(int, []byte) {
			held = append(held, database.Pool.Stat().AcquiredConns()-base)
		}}
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=LAST", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		handler.ServeHTTP(writer, request)
		if got := apitest.DecodeBody[[]displaymodel.IssueSummary](t, writer.ResponseRecorder); writer.Code != http.StatusOK || len(got) != 5 {
			t.Fatalf("%s: status=%d with %d issues, want 200 with 5", c.name, writer.Code, len(got))
		}
		if !slices.Equal(held, c.held) {
			t.Errorf("%s: the stream holds %v connections during its writes, want %v", c.name, held, c.held)
		}
		requireStreamPoolClean(t, database, base)
	}
}

// TestTwoStreamsHoldOneConnectionEachAndGiveItBack verifies that two concurrent streamed listings
// with slow readers raise the pool's acquired count by two while running, give both connections
// back when done with no backend left idle in transaction, and report stream_hold_ms covering
// each stream's hold on its access-log line.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTwoStreamsHoldOneConnectionEachAndGiveItBack(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seedSmallStreamIssues(t, database, "HOLD", 6)
	setIssueStreamBlockSize(served, 2)
	logged := apitest.CaptureLog(t)

	baseAcquired := database.Pool.Stat().AcquiredConns()
	w1, w2 := newPausingWriter(), newPausingWriter()
	done1, done2 := make(chan struct{}), make(chan struct{})

	start := func(pw *pausingWriter, done chan struct{}) {
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=HOLD", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			handler.ServeHTTP(pw, req)
		}()
	}
	start(w1, done1)
	start(w2, done2)

	testwait.Receive(t, "first stream to make its first body write", w1.wrote)
	testwait.Receive(t, "second stream to make its first body write", w2.wrote)

	if got := database.Pool.Stat().AcquiredConns(); got != baseAcquired+2 {
		close(w1.release)
		close(w2.release)
		t.Fatalf("while two streams are paused mid-body: AcquiredConns=%d, want %d (base %d + 2)", got, baseAcquired+2, baseAcquired)
	}
	testwait.Span(t, 30*time.Millisecond, "the streams stay paused for 30 ms so that stream_hold_ms, the server's own timing of each hold, has a known lower bound; no state of the server shows how long a hold lasted")

	close(w1.release)
	close(w2.release)
	testwait.Receive(t, "first stream to finish", done1)
	testwait.Receive(t, "second stream to finish", done2)

	if w1.Code != http.StatusOK || w2.Code != http.StatusOK {
		t.Fatalf("stream statuses = %d, %d, want 200, 200", w1.Code, w2.Code)
	}
	requireStreamPoolClean(t, database, baseAcquired)

	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("got %d access-log lines, want 2:\n%s", len(lines), logged.String())
	}
	for i, line := range lines {
		holdStr, ok := horizontest.Field(line, "stream_hold_ms")
		if !ok {
			t.Errorf("line %d missing stream_hold_ms: %s", i, line)
			continue
		}
		holdMS, err := strconv.ParseInt(holdStr, 10, 64)
		if err != nil || holdMS < 20 {
			t.Errorf("line %d stream_hold_ms=%q, want >= 20 ms covering the 30 ms hold: %s", i, holdStr, line)
		}
		if _, ok := horizontest.Field(line, "stream_hold_start_ms"); !ok {
			t.Errorf("line %d missing stream_hold_start_ms: %s", i, line)
		}
	}
}

// TestEveryUnpagedListingFormStreams is the inventory test over every query key declared on
// issueListQuery (routes_shapes.go): it fails if any key of issueListQuery has no row, verifies
// that every unpaged form at the present streams (writing its first block before its last fetch
// over a list longer than one block), and verifies that paged forms, as_of reads and an after=
// beside another filter (400 INVALID_QUERY) do not.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryUnpagedListingFormStreams(t *testing.T) {
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, rawDB, sent)
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    sentDB,
		EnvoyURL: listenerURL,
		Identity: apitest.HeaderIdentity(sentDB),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	setIssueStreamBlockSize(served, 2)

	ctx := t.Context()
	if _, err := rawDB.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('INV', 'Inventory', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	prioID := apitest.CreateTestPriority(t, handler, map[string]any{"id": "inv-prio", "title": "Inventory priority"}, "alice").ID
	parentResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INV", "title": "Parent issue", "priority": 1, "labels": []string{"alpha"},
	}, "alice")
	if parentResp.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", parentResp.Code, parentResp.Body.String())
	}
	parentKey := apitest.DecodeBody[model.Issue](t, parentResp).Key

	closedStart := time.Now().UTC().Add(-2 * time.Hour)
	closedEnd := time.Now().UTC().Add(2 * time.Hour)
	updatedStart := time.Now().UTC().Add(-2 * time.Hour)

	for i := range 6 {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "INV", "title": fmt.Sprintf("Open child %d", i), "parent": parentKey,
			"priority": 1, "labels": []string{"alpha"}, "advances": []string{prioID}, "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create open child %d: %d %s", i, created.Code, created.Body.String())
		}
		key := apitest.DecodeBody[model.Issue](t, created).Key
		if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("pin %s: %d %s", key, r.Code, r.Body.String())
		}
		if r := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("backlog %s: %d %s", key, r.Code, r.Body.String())
		}
		if r := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"route": []string{"role:sre", "role:unheld"}[i/3]}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("route %s: %d %s", key, r.Code, r.Body.String())
		}
	}
	for i := range 3 {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "INV", "title": fmt.Sprintf("Closed issue %d", i), "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create closed %d: %d %s", i, created.Code, created.Body.String())
		}
		key := apitest.DecodeBody[model.Issue](t, created).Key
		if r := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("close %s: %d %s", key, r.Code, r.Body.String())
		}
	}
	cut := time.Now().UTC().Format(time.RFC3339)
	cursor := api.PriorityPageCursorOfForTest(displaymodel.IssueSummary{Key: parentKey, Status: "todo", Rank: "a", CreatedAt: time.Now().UTC()})

	type formRow struct {
		key          string
		name         string
		target       string
		wantStream   bool
		wantStatus   int
		listenerDown bool
	}
	rows := []formRow{
		{key: "", name: "bare unpaged", target: "/api/v1/issues", wantStream: true},
		{key: "pinned", name: "pinned", target: "/api/v1/issues?pinned=true", wantStream: true},
		{key: "project", name: "project", target: "/api/v1/issues?project=INV", wantStream: true},
		{key: "status", name: "status", target: "/api/v1/issues?status=backlog", wantStream: true},
		{key: "parent", name: "parent", target: "/api/v1/issues?parent=" + parentKey, wantStream: true},
		{key: "label", name: "label", target: "/api/v1/issues?label=alpha", wantStream: true},
		{key: "updated_since", name: "updated_since", target: "/api/v1/issues?updated_since=" + url.QueryEscape(updatedStart.Format(time.RFC3339)), wantStream: true},
		{key: "closed_since", name: "closed_since", target: "/api/v1/issues?closed_since=" + url.QueryEscape(closedStart.Format(time.RFC3339)), wantStream: true},
		{key: "closed_before", name: "closed_before", target: "/api/v1/issues?closed_before=" + url.QueryEscape(closedEnd.Format(time.RFC3339)), wantStream: true},
		{key: "priority", name: "priority", target: "/api/v1/issues?priority=1", wantStream: true},
		{key: "advances", name: "advances=any", target: "/api/v1/issues?advances=any", wantStream: true},
		{key: "own", name: "own", target: "/api/v1/issues?advances=" + prioID + "&own=true", wantStream: true},
		{key: "moved", name: "moved", target: "/api/v1/issues?moved=true&status=backlog", wantStream: true},
		{key: "open", name: "open", target: "/api/v1/issues?open=true", wantStream: true},
		{key: "order", name: "order=rank", target: "/api/v1/issues?order=rank", wantStream: true},
		{key: "route_status", name: "route_status=unknown", target: "/api/v1/issues?project=INV&route_status=unknown", wantStream: true, listenerDown: true},
		{key: "", name: "route_status=live", target: "/api/v1/issues?project=INV&route_status=live", wantStream: true},
		{key: "", name: "route_status=no_holder", target: "/api/v1/issues?project=INV&route_status=no_holder", wantStream: true},
		{key: "limit", name: "paged limit (buffered)", target: "/api/v1/issues?project=INV&limit=2", wantStream: false},
		{key: "offset", name: "paged offset (buffered)", target: "/api/v1/issues?project=INV&offset=1", wantStream: false},
		{key: "as_of", name: "as_of cut (buffered)", target: "/api/v1/issues?project=INV&as_of=" + url.QueryEscape(cut), wantStream: false},
		{key: "after", name: "after beside another filter (refused, buffered)", target: "/api/v1/issues?project=INV&after=" + url.QueryEscape(cursor), wantStream: false, wantStatus: http.StatusBadRequest},
		{key: "", name: "after over one priority's issues (buffered)", target: "/api/v1/issues?advances=" + prioID + "&after=" + url.QueryEscape(cursor), wantStream: false},
		{key: "", name: "advances=<id>", target: "/api/v1/issues?advances=" + prioID, wantStream: true},
	}

	covered := map[string]bool{}
	for _, r := range rows {
		if r.key != "" {
			covered[r.key] = true
		}
	}
	qType := reflect.TypeOf(api.IssueListQueryForTest{})
	declared := map[string]bool{}
	for i := range qType.NumField() {
		tag := qType.Field(i).Tag.Get("query")
		if tag == "" {
			continue
		}
		declared[tag] = true
		if !covered[tag] {
			t.Errorf("issueListQuery declares query key %q which has no row in TestEveryUnpagedListingFormStreams", tag)
		}
	}
	for k := range covered {
		if !declared[k] {
			t.Errorf("TestEveryUnpagedListingFormStreams has row for %q which is not a query key of issueListQuery", k)
		}
	}

	logged := apitest.CaptureLog(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			roster.Down.Store(row.listenerDown)
			testwait.Returns(t, "the storage of the listener's answer to end", served.ReadWorkers.Wait)
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0

			var wroteBeforeLastFetch atomic.Bool
			var wroteAny atomic.Bool
			setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
				if fetch >= 2 && wroteAny.Load() {
					wroteBeforeLastFetch.Store(true)
				}
				return nil
			})
			defer setIssueStreamBeforeFetch(served, nil)

			before := len(sent.Statements())
			mark := logged.Len()
			sink := &failingStreamWriter{
				ResponseRecorder: httptest.NewRecorder(),
				onWrite: func(_ int, body []byte) {
					if len(body) > 0 {
						wroteAny.Store(true)
					}
				},
			}
			req := httptest.NewRequest(http.MethodGet, row.target, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			handler.ServeHTTP(sink, req)
			if want := cmp.Or(row.wantStatus, http.StatusOK); sink.Code != want {
				t.Fatalf("GET %s: status=%d body=%s, want %d", row.target, sink.Code, sink.Body.String(), want)
			}

			stmts := sent.Statements()[before:]
			declares, fetches := 0, 0
			for _, st := range stmts {
				if _, ok := apitest.SplitCursorDeclare(st.SQL); ok {
					declares++
				}
				if isCursorFetch(st.SQL) {
					fetches++
				}
			}
			lines := accesslogtest.Lines(logged.String()[mark:])
			if len(lines) != 1 {
				t.Fatalf("GET %s wrote %d access-log lines, want 1", row.target, len(lines))
			}
			line := lines[0]
			_, hasFetches := horizontest.Field(line, "stream_fetches")
			_, hasFirstByte := horizontest.Field(line, "first_byte_ms")

			if row.wantStream {
				if declares != 1 || fetches < 2 {
					t.Errorf("GET %s: declares=%d fetches=%d, want 1 declare and >= 2 fetches", row.target, declares, fetches)
				}
				if !wroteBeforeLastFetch.Load() {
					t.Errorf("GET %s: did not write its first rows before a later fetch", row.target)
				}
				if !hasFetches || !hasFirstByte {
					t.Errorf("GET %s: line missing stream_fetches (%v) or first_byte_ms (%v): %s", row.target, hasFetches, hasFirstByte, line)
				}
			} else {
				if declares != 0 || fetches != 0 {
					t.Errorf("GET %s (buffered): declares=%d fetches=%d, want 0 and 0", row.target, declares, fetches)
				}
				if hasFetches || hasFirstByte {
					t.Errorf("GET %s (buffered): line carries stream fields: %s", row.target, line)
				}
			}
		})
	}
}

type issueStreamSizes struct {
	name                string
	first, largest, run int
	several             bool
}

func issueStreamSizesOver(issues int) []issueStreamSizes {
	sizes := []issueStreamSizes{{"one block that holds every issue", issues + 1, issues + 1, issues + 1, false}}
	if issues < 2 {
		return sizes
	}
	twentieth := issues / 20
	sizes = append(sizes,
		issueStreamSizes{"a first block of the list's size and an empty fetch", issues, issues, 1, true},
		issueStreamSizes{"growing blocks", 1 + twentieth, 2 + 2*twentieth, 5 + 4*twentieth, true})
	if first := 2 - issues%2; issues > first {
		run := (issues - first) / 2
		sizes = append(sizes, issueStreamSizes{"two full runs of one block each and an empty fetch", first, run, run, true})
	}
	return sizes
}

// TestEveryStreamedListingAnswersTheUnpagedStatementsBytes proves R6's fourth term (and R3) over
// AccessTree with component attachments and routed issues: each streamed form, read as one block and
// joined from several (issueStreamSizesOver), plain and with gzip, answers byte for byte what the
// frozen text of main's unpaged listing (mainListing) answers for the same arguments, with and without
// Dispatch-Trees: 1. Every field an issue's answer can carry is set in some answer
// (fillStreamedIssueFields), and the test fails if one is not.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryStreamedListingAnswersTheUnpagedStatementsBytes(t *testing.T) {
	caseBegan := time.Now()
	label := func(name string) {
		pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("phase", name)))
	}
	label("setup")
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		if file, err := os.Create(filepath.Join(dir, "streamed-bytes-cpu.pprof")); err != nil {
			t.Logf("profile: no CPU profile: %v", err)
		} else if err := pprof.StartCPUProfile(file); err != nil {
			t.Logf("profile: no CPU profile: %v", err)
			_ = file.Close()
		} else {
			t.Logf("profile: CPU profile to %s", file.Name())
			defer func() {
				pprof.StopCPUProfile()
				_ = file.Close()
			}()
		}
	}
	phaseBegan := time.Now()
	phase := func(name string) {
		t.Logf("profile: setup %s took %s", name, time.Since(phaseBegan).Round(time.Millisecond))
		phaseBegan = time.Now()
	}
	apitest.SeededCorpora.Lock()
	_, seededBefore := apitest.SeededCorpora.ByProfile[issuelistseed.AccessTree]
	apitest.SeededCorpora.Unlock()
	database, corpus := openSeededCorpus(t, issuelistseed.AccessTree)
	phase(fmt.Sprintf("openSeededCorpus (the template was made before this case: %v)", seededBefore))
	attachStreamCorpusComponents(t, database)
	phase("attachStreamCorpusComponents")
	fillStreamedIssueFields(t, database)
	phase("fillStreamedIssueFields")

	var cancelledKey string
	var cancelledSeq int64
	if err := database.Pool.QueryRow(t.Context(), `
		update events e set payload = e.payload || jsonb_build_object('close', jsonb_build_object(
			'disposition', $2::text, 'request_id', '00000000-0000-4000-8000-000000000001',
			'actor', e.actor, 'reason', 'Work cancelled'))
		where e.id = (
			select closed.id from issues i join events closed on closed.issue_key = i.key
			where i.project_key = $1 and i.status = 'done' and i.closed_at is not null
			  and closed.type = 'issue.closed' and closed.seq <= i.last_seq
			order by i.number, closed.seq desc limit 1
		)
		returning e.issue_key, e.seq`, corpus.PublicProject, model.IssueCloseCancelled).Scan(&cancelledKey, &cancelledSeq); err != nil || cancelledSeq <= 0 {
		t.Fatalf("seed the cancelled close of %s: sequence %d, error %v", cancelledKey, cancelledSeq, err)
	}
	phase("the cancelled close")

	if _, err := database.Pool.Exec(t.Context(), `
		update issues set route = case when listed.place % 23 = 12 then case listed.place % 2 when 0 then 'role:sre' else 'role:unheld' end end
		from (
			select i.key, row_number() over (order by i.closed_at is not null, `+core.IssueListOrderForTest+`) as place
			from issues i where i.project_key = $1
		) listed
		where issues.key = listed.key`, corpus.PublicProject); err != nil {
		t.Fatalf("seed routes on %s: %v", corpus.PublicProject, err)
	}
	phase("the routes")
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	trace := &streamedBytesTimedTrace{SpeedTrace: &testserver.SpeedTrace{}}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    database,
		Tracer:   trace,
		EnvoyURL: listenerURL,
		Identity: apitest.HeaderIdentity(database),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	api.ServerDepsForTest(served).Clock = clocktest.New(time.Now())
	logged := apitest.CaptureLog(t)
	phase("the listener, the server and the log capture")

	moment := func(at time.Time) string { return url.QueryEscape(at.UTC().Format(time.RFC3339)) }
	listing := "/api/v1/issues?project=" + corpus.PublicProject
	largest := corpus.Priorities[0].ID

	cases := []struct {
		name         string
		target       string
		routeStatus  string
		listenerDown bool
	}{
		{"project", listing, "", false},
		{"status", listing + "&status=in_progress", "", false},
		{"parent", "/api/v1/issues?parent=" + corpus.Root, "", false},
		{"label", listing + "&label=alpha", "", false},
		{"updated_since", listing + "&updated_since=" + moment(corpus.UpdatedWindow.From), "", false},
		{"closed_since", listing + "&closed_since=" + moment(corpus.ClosedWindow.From), "", false},
		{"closed_before", listing + "&closed_before=" + moment(corpus.ClosedWindow.To), "", false},
		{"priority", listing + "&priority=1", "", false},
		{"advances", "/api/v1/issues?advances=" + largest, "", false},
		{"own", "/api/v1/issues?advances=" + largest + "&own=true", "", false},
		{"moved", listing + "&moved=true&status=backlog", "", false},
		{"open", listing + "&open=true", "", false},
		{"pinned", "/api/v1/issues?pinned=true", "", false},
		{"open advances", "/api/v1/issues?advances=" + largest + "&open=true", "", false},
		{"route_status=unknown", listing + "&route_status=unknown", model.RouteUnknown, true},
		{"route_status=live", listing + "&route_status=live", model.RouteLive, false},
		{"route_status=no_holder", listing + "&route_status=no_holder", model.RouteNoHolder, false},
		{"empty list", "/api/v1/issues?project=NO_SUCH_PROJECT", "", false},
	}

	request := func(target string, trees bool) *http.Request {
		req := httptest.NewRequestWithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true), http.MethodGet, target, nil)
		req.Header.Set("X-Dispatch-User", corpus.PinnedBy)
		if trees {
			req.Header.Set(texttrees.Header, "1")
		}
		return req
	}
	costs := &streamedBytesCosts{}
	var total streamedBytesCosts
	serving := "stream"
	stream := func(t *testing.T, req *http.Request, sizes issueStreamSizes) (*httptest.ResponseRecorder, []byte, int) {
		t.Helper()
		setIssueStreamBlocks(served, sizes.first, sizes.largest)
		setIssueStreamRun(served, sizes.run)
		mark := logged.Len()
		streamed := httptest.NewRecorder()
		label(serving)
		tookBefore, tripsBefore := trace.read()
		began := time.Now()
		handler.ServeHTTP(streamed, req)
		costs.served += time.Since(began)
		tookAfter, tripsAfter := trace.read()
		costs.servedDB += tookAfter - tookBefore
		costs.trips += tripsAfter - tripsBefore
		costs.streams++
		label("test")
		began = time.Now()
		if streamed.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%.200s", sizes.name, streamed.Code, streamed.Body.String())
		}
		lines := accesslogtest.Lines(logged.String()[mark:])
		if len(lines) != 1 {
			t.Fatalf("%s wrote %d request lines, want one", sizes.name, len(lines))
		}
		fetches, isStream := horizontest.Field(lines[0], "stream_fetches")
		if !isStream {
			t.Fatalf("%s is not a stream: %s", sizes.name, lines[0])
		}
		blocks, _ := strconv.Atoi(fetches)
		costs.logRead += time.Since(began)
		label("gunzip")
		began = time.Now()
		body := streamed.Body.Bytes()
		if streamed.Header().Get("Content-Encoding") == "gzip" {
			body = apitest.Gunzip(t, body)
		} else if req.Header.Get("Accept-Encoding") == "gzip" && len(body) >= core.CompressibleMinimumForTest {
			t.Fatalf("%s answered %d bytes that are not compressed to a request that accepts gzip", sizes.name, len(body))
		}
		costs.gunzip += time.Since(began)
		label("test")
		return streamed, body, blocks
	}

	set := map[string]bool{}
	for _, tc := range cases {
		for _, trees := range []bool{false, true} {
			sub := tc.name
			if trees {
				sub += "+trees"
			}
			t.Run(sub, func(t *testing.T) {
				costs = &streamedBytesCosts{}
				subBegan := time.Now()
				label("prep")
				roster.Down.Store(tc.listenerDown)
				testwait.Returns(t, "the storage of the listener's answer to end", served.ReadWorkers.Wait)
				core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
				(*core.RosterCacheBuiltSentForTest(api.ServerRostersForTest(served))) = time.Time{}
				core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
				if _, err := database.Pool.Exec(t.Context(), `delete from route_roster`); err != nil {
					t.Fatalf("clear route_roster: %v", err)
				}
				costs.prep = time.Since(subBegan)

				began := time.Now()
				trace.Take()
				serving = "trace-stream"
				stream(t, request(tc.target, trees), issueStreamSizes{name: "the read whose keys main's text answers"})
				serving = "stream"
				costs.traceServed, costs.traceDB, costs.traceTrips = costs.served, costs.servedDB, costs.trips
				sent, _ := trace.Take()
				keys := slices.DeleteFunc(sent, func(statement apitest.SpeedStatement) bool { return !slices.Contains(listingStatements, statement.Sql) })
				if len(keys) != 1 {
					t.Fatalf("GET %s (trees=%v) sent %d statements of the listing's keys, want one", tc.target, trees, len(keys))
				}
				costs.trace = time.Since(began)

				label("main-scan")
				began = time.Now()
				tookBefore, tripsBefore := trace.read()
				main := mainListing(t, keys[0])
				mainIssues, _, err := scanMainListing(t.Context(), served, main.Sql, main.Arguments, false)
				if err != nil {
					t.Fatalf("read main's listing: %v", err)
				}
				tookAfter, tripsAfter := trace.read()
				costs.mainScan, costs.mainDB, costs.mainTrips = time.Since(began), tookAfter-tookBefore, tripsAfter-tripsBefore
				label("main-finish")
				began = time.Now()
				want := finishMainsAnswer(t, served, mainIssues, request(tc.target, trees), corpus.PinnedBy, tc.routeStatus)
				costs.mainFinish = time.Since(began)

				label("decode-want")
				began = time.Now()
				var answered []any
				if err := json.Unmarshal(want.Body.Bytes(), &answered); err != nil {
					t.Fatalf("decode main's GET %s (trees=%v): %v", tc.target, trees, err)
				}
				if (len(answered) == 0) != (tc.name == "empty list") || len(answered) == 1 {
					t.Fatalf("GET %s (trees=%v) answers %d issues, want two or more of every form but the empty list", tc.target, trees, len(answered))
				}
				noteSetFields(answered, "", set)
				costs.decodeWant = time.Since(began)
				costs.issues, costs.bytes = len(answered), want.Body.Len()
				label("test")
				for _, sizes := range issueStreamSizesOver(len(answered)) {
					for _, coding := range []string{"identity", "gzip"} {
						req := request(tc.target, trees)
						req.Header.Set("Accept-Encoding", coding)
						streamed, a, blocks := stream(t, req, sizes)
						if several := blocks > 1; several != sizes.several {
							t.Fatalf("GET %s (trees=%v) in %s (%s) was read in %d blocks, want several: %v", tc.target, trees, sizes.name, coding, blocks, sizes.several)
						}
						if gotCT, wantCT := streamed.Header().Get("Content-Type"), want.Header().Get("Content-Type"); gotCT != wantCT {
							t.Errorf("Content-Type = %q, want %q", gotCT, wantCT)
						}
						if tc.name == "project" {
							label("project-decode")
							decodeBegan := time.Now()
							var issues []displaymodel.IssueSummary
							if err := json.Unmarshal(a, &issues); err != nil {
								t.Fatalf("decode GET %s (trees=%v) in %s (%s): %v", tc.target, trees, sizes.name, coding, err)
							}
							issue, found := listedRow(issues, cancelledKey)
							if !found || issue.CancelledCloseSeq != cancelledSeq {
								t.Errorf("GET %s (trees=%v) in %s (%s): cancelled issue %s present=%t, close sequence=%d, want %d",
									tc.target, trees, sizes.name, coding, cancelledKey, found, issue.CancelledCloseSeq, cancelledSeq)
							}
							costs.projectDecode += time.Since(decodeBegan)
							label("test")
						}
						compareBegan := time.Now()
						if b := want.Body.Bytes(); !bytes.Equal(a, b) {
							at := 0
							for at < len(a) && at < len(b) && a[at] == b[at] {
								at++
							}
							t.Fatalf("GET %s (trees=%v) in %s (%s): streamed (%d bytes) differs from main's (%d bytes) at byte %d\nstreamed: %q\nmain's: %q",
								tc.target, trees, sizes.name, coding, len(a), len(b), at, string(a[max(0, at-40):min(len(a), at+80)]), string(b[max(0, at-40):min(len(b), at+80)]))
						}
						costs.compare += time.Since(compareBegan)
					}
				}
				costs.whole = time.Since(subBegan)
				t.Logf("profile: %s", costs)
				total.add(*costs)
			})
		}
	}
	t.Run("every field of an issue is set in some streamed answer", func(t *testing.T) {
		set[".billing_owner_email"] = true
		if unset := unsetFields(reflect.TypeFor[displaymodel.IssueSummary](), "", set); len(unset) > 0 {
			t.Errorf("no streamed answer sets %s, so a stream that dropped them would answer the same bytes", strings.Join(unset, ", "))
		}
	})
	t.Logf("profile: every form: %s", total)
	t.Logf("profile: the case took %s before its cleanups", time.Since(caseBegan).Round(time.Millisecond))
}

type streamedBytesCosts struct {
	forms, issues, bytes, streams, trips, traceTrips, mainTrips int
	whole, prep, trace, traceServed, traceDB, mainScan, mainDB  time.Duration
	mainFinish, decodeWant, served, servedDB, logRead, gunzip   time.Duration
	projectDecode, compare                                      time.Duration
}

func (c *streamedBytesCosts) add(other streamedBytesCosts) {
	c.forms++
	c.issues += other.issues
	c.bytes += other.bytes
	c.streams += other.streams
	c.trips += other.trips
	c.traceTrips += other.traceTrips
	c.mainTrips += other.mainTrips
	c.whole += other.whole
	c.prep += other.prep
	c.trace += other.trace
	c.traceServed += other.traceServed
	c.traceDB += other.traceDB
	c.mainScan += other.mainScan
	c.mainDB += other.mainDB
	c.mainFinish += other.mainFinish
	c.decodeWant += other.decodeWant
	c.served += other.served
	c.servedDB += other.servedDB
	c.logRead += other.logRead
	c.gunzip += other.gunzip
	c.projectDecode += other.projectDecode
	c.compare += other.compare
}

func (c streamedBytesCosts) String() string {
	round := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
	return fmt.Sprintf("forms=%d issues=%d bytes=%d whole=%s prep=%s trace-phase=%s (its stream served in %s, round trips %s over %d) "+
		"main-scan=%s (round trips %s over %d) main-finish=%s decode-want=%s streams=%d served=%s (round trips %s over %d; the trace stream included) "+
		"log-read=%s gunzip=%s project-decode=%s compare=%s",
		c.forms, c.issues, c.bytes, round(c.whole), round(c.prep), round(c.trace), round(c.traceServed), round(c.traceDB), c.traceTrips,
		round(c.mainScan), round(c.mainDB), c.mainTrips, round(c.mainFinish), round(c.decodeWant), c.streams, round(c.served), round(c.servedDB), c.trips,
		round(c.logRead), round(c.gunzip), round(c.projectDecode), round(c.compare))
}

type streamedBytesTimedTrace struct {
	*testserver.SpeedTrace
	mu    sync.Mutex
	took  time.Duration
	trips int
}

type streamedBytesTraceBegan struct{}

func (trace *streamedBytesTimedTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(trace.SpeedTrace.TraceQueryStart(ctx, conn, data), streamedBytesTraceBegan{}, time.Now())
}

func (trace *streamedBytesTimedTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.ended(ctx)
	trace.SpeedTrace.TraceQueryEnd(ctx, conn, data)
}

func (trace *streamedBytesTimedTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return context.WithValue(trace.SpeedTrace.TraceBatchStart(ctx, conn, data), streamedBytesTraceBegan{}, time.Now())
}

func (trace *streamedBytesTimedTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.ended(ctx)
	trace.SpeedTrace.TraceBatchEnd(ctx, conn, data)
}

func (trace *streamedBytesTimedTrace) ended(ctx context.Context) {
	began, timed := ctx.Value(streamedBytesTraceBegan{}).(time.Time)
	if !timed {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.took += time.Since(began)
	trace.trips++
}

func (trace *streamedBytesTimedTrace) read() (time.Duration, int) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.took, trace.trips
}

func mainWholeAnswer(t *testing.T, served *api.ServerForTest, keys apitest.SpeedStatement, request *http.Request, login, routeStatus string) *httptest.ResponseRecorder {
	t.Helper()
	main := mainListing(t, keys)
	issues, _, err := scanMainListing(t.Context(), served, main.Sql, main.Arguments, false)
	if err != nil {
		t.Fatalf("read main's listing: %v", err)
	}
	return finishMainsAnswer(t, served, issues, request, login, routeStatus)
}

func mainPriorityAnswer(t *testing.T, served *api.ServerForTest, priority string, request *http.Request, login string) *httptest.ResponseRecorder {
	t.Helper()
	type placedIssue struct {
		place int64
		issue displaymodel.IssueSummary
	}
	rows, err := api.ServerDepsForTest(served).Store.Pool.Query(t.Context(), mainEf59383ePriorityList, priority, false)
	if err != nil {
		t.Fatalf("run main's list of %s: %v", priority, err)
	}
	placed, err := pgx.CollectRows(rows, func(read pgx.CollectableRow) (placedIssue, error) {
		var total, place int64
		var more, inPage bool
		var row core.IssueSummaryRowForTest
		if err := read.Scan(frozenSummaryTargets(&row, &total, &more, &inPage, &place)...); err != nil {
			return placedIssue{}, err
		}
		issue, err := core.IssueSummaryRowResolveWithForTest(&row, nil)
		return placedIssue{place, issue}, err
	})
	if err != nil {
		t.Fatalf("read main's list of %s: %v", priority, err)
	}
	slices.SortFunc(placed, func(a, b placedIssue) int { return cmp.Compare(a.place, b.place) })
	issues := make([]displaymodel.IssueSummary, len(placed))
	summaries := make([]*displaymodel.IssueSummary, len(placed))
	for index, listed := range placed {
		issues[index] = listed.issue
		summaries[index] = &issues[index]
	}
	if err := fillHistoricalSummaryFields(t.Context(), api.ServerDepsForTest(served).Store, summaries); err != nil {
		t.Fatalf("read the added fields of main's list of %s: %v", priority, err)
	}
	return finishMainsAnswer(t, served, issues, request, login, "")
}

func finishMainsAnswer(t *testing.T, served *api.ServerForTest, issues []displaymodel.IssueSummary, request *http.Request, login, routeStatus string) *httptest.ResponseRecorder {
	t.Helper()
	viewer, err := api.ServerViewerOfForTest(served, t.Context(), model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve %s's projects: %v", login, err)
	}
	request = request.WithContext(core.WithHeldViewerForTest(request.Context(), viewer))
	answer := httptest.NewRecorder()
	if !api.ServerFinishIssueListingForTest(served, answer, request, issues, false, nil) {
		t.Fatalf("finish main's rows: %d %s", answer.Code, answer.Body)
	}
	if routeStatus != "" {
		issues = slices.DeleteFunc(issues, func(issue displaymodel.IssueSummary) bool {
			return issue.RouteStatus == nil || *issue.RouteStatus != routeStatus
		})
	}
	api.ServerShapeComponentsReasonsForTest(served, request, issues)
	core.WriteJSON(answer, http.StatusOK, issues)
	return answer
}

func noteSetFields(value any, at string, set map[string]bool) {
	switch value := value.(type) {
	case map[string]any:
		for name, inner := range value {
			noteSetFields(inner, at+"."+name, set)
		}
		set[at] = set[at] || len(value) > 0
	case []any:
		for _, inner := range value {
			noteSetFields(inner, at, set)
		}
	default:
		set[at] = set[at] || value != nil && value != "" && value != false && value != float64(0)
	}
}

func unsetFields(of reflect.Type, at string, set map[string]bool) []string {
	for of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice && of.Elem().Kind() == reflect.Struct {
		of = of.Elem()
	}
	if of.Kind() != reflect.Struct || of == reflect.TypeFor[time.Time]() {
		if set[at] {
			return nil
		}
		return []string{at}
	}
	var unset []string
	core.CollectDeclaredMembersForTest(of, func(name string, field reflect.Type) {
		unset = append(unset, unsetFields(field, at+"."+name, set)...)
	})
	return unset
}

func fillStreamedIssueFields(t *testing.T, database *store.Store) {
	t.Helper()
	const actor = `{"kind":"session","id":"ses-sre","origin":{"host":"work-host","machine":"work-machine","cwd":"/work","tmux":"tmux-1","pane":"%1","session_title":"holds it"},
		"owner":"alice","service":"legion","project":"P01","act":{"session":"ses-act","session_proven":true,"token_id":"token-1","token_name":"a token","scopes":["issues:write"],"agent":"tester","run":"run-1"},"proven":true}`
	for _, statement := range []string{
		`update issues set due_date = date '2026-11-20' + number % 60 where number % 7 = 2`,
		`update issues set labels = labels || case when number % 2 = 0 then array['Alpha'] else array['beta', 'ALPHA'] end where number % 5 = 0`,
		`update issues set tasks_total = 2 + number % 9, tasks_done = 1, tasks_version = 1 where number % 5 = 1`,
		`insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by, created_at)
			select md5('stream spec/' || i.key)::uuid, i.project_key, i.key, 'spec', 'spec.md', 'doc', true, i.created_by, i.created_at
			from issues i where not exists (select 1 from artifacts a where a.issue_key = i.key and a.is_primary)`,
		`insert into asks (issue_key, author, question, state, created_at)
			select key, created_by, 'Which way?', 'open', created_at from issues where number % 40 = 7`,
		`insert into delivery_rank_issue_revisions (issue_key, revision) select key, 1 + number % 5 from issues where number % 3 = 0
			on conflict (issue_key) do update set revision = excluded.revision`,
		`update issues set created_by = '` + actor + `' where number % 3 = 1`,
		`update issues set claimed_by = '` + actor + `', claimed_at = updated_at where closed_at is null and number % 13 = 0`,
		`update events set actor = '` + actor + `' where type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb`,
	} {
		written, err := database.Pool.Exec(t.Context(), statement)
		if err != nil {
			t.Fatalf("fill the fields of the streamed issues: %v: %.120s", err, statement)
		}
		if written.RowsAffected() == 0 {
			t.Fatalf("this statement filled no field of a streamed issue: %.120s", statement)
		}
	}
}

func attachStreamCorpusComponents(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`delete from issue_component_members`,
		`delete from issue_components`,
		`delete from components`,
		`delete from architecture_snapshots`,
		`delete from architecture_sources`,
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			select key, 1, 'acme/' || lower(key), 'main', 1, '{"kind":"system","id":"test"}'::jsonb from projects`,
		`insert into architecture_snapshots (project_key, commit, files) select key, 'c1', '{}'::jsonb from projects`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select s.project_key, c.id, 'Component ' || c.id, '', null, s.id, 1
			from architecture_snapshots s cross join unnest(array['api', 'daemon', 'web-ui', 'webapp']) c(id)`,
		`insert into issue_components (issue_key, mode, reason)
			select key, case when number % 10 = 0 then 'none' else 'explicit' end,
			       case when number % 10 = 0 then 'not architectural' end
			from issues where number % 5 = 0`,
		`insert into issue_component_members (issue_key, project_key, component_id)
			select i.key, i.project_key, c.id
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			cross join unnest(array['webapp', 'web-ui', 'daemon']) with ordinality c(id, place)
			where c.place <= i.number % 3 + 1 and i.number % 35 <> 0
			union all
			select i.key, i.project_key, 'retired-part'
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			where i.number % 15 = 0`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write the corpus's component attachments: %v", err)
		}
	}
}
