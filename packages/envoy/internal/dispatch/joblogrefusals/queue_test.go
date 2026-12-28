package joblogrefusals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// fields answers each line the reader wrote whose msg is msg, as its JSON fields.
func fields(t *testing.T, written *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(written.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("a line the reader wrote is no JSON: %s: %v", raw, err)
		}
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// countedLogs is a GitHub that answers every log with text and counts each call, the token mints
// among them.
type countedLogs struct {
	mu     sync.Mutex
	text   map[int64]string
	tokens int
	asked  []int64
}

func (c *countedLogs) RepositoryToken(_ context.Context, owner, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens++
	return "token-" + owner, nil
}

func (c *countedLogs) TokenScope(string) string { return "" }

func (c *countedLogs) JobLog(_ context.Context, _, _, _ string, jobID, _ int64, visit func(io.Reader) error) ([]byte, int, http.Header, error) {
	c.mu.Lock()
	c.asked = append(c.asked, jobID)
	text, ok := c.text[jobID]
	c.mu.Unlock()
	if !ok {
		text = "ok\n"
	}
	if err := visit(strings.NewReader(text)); err != nil {
		return nil, 0, nil, err
	}
	return nil, http.StatusOK, http.Header{}, nil
}

// A refusal's line carries the time of the log line GitHub's answer was printed at (refused_at),
// not the time the log was read, with its place among the job's records (record) and the request
// ID GitHub named; the census buckets it by that time and dedupes by job and record. An unread
// line carries the job's start and end, the hours the census reads as unknown. Mutant m-R4a
// (refused_at the read's time): job 61's line names 2026-12-28 now, not 03:59:59.5Z; fails.
func TestARecordCarriesItsRefusalsOwnTime(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, job_started_at, job_completed_at) values
		(61, 'example/widgets', 71, 1, true, '2026-12-28T03:50:00Z', '2026-12-28T04:05:00Z'),
		(62, 'example/widgets', 72, 1, true, '2026-12-28T02:10:00Z', '2026-12-28T02:20:00Z')`); err != nil {
		t.Fatal(err)
	}
	const id = "1440:6B63A:1C5BBB2:51AE5D4:6B284D83"
	github := &fakeLogs{logs: map[int64]string{61: "2026-12-28T03:59:59.5000000Z gh: API rate limit exceeded for installation ID 7. " +
		"If you reach out to GitHub Support for help, please include the request ID " + id + " and timestamp 2026-12-28 03:59:59 UTC. (HTTP 403)\n" +
		"2026-12-28T04:00:00.1000000Z gh: API rate limit exceeded for installation ID 7. (HTTP 403)\n"}}
	var written bytes.Buffer
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil))}
	reader.Pass(t.Context())

	var got []string
	for _, line := range fields(t, &written, RefusalMsg) {
		got = append(got, fmt.Sprintf("%v %v %v %v %v", line["job_id"], line["record"], line["request"], line["class"], line["refused_at"]))
	}
	want := []string{
		"61 1 " + id + " primary 2026-12-28T03:59:59.5Z",
		"61 2 <nil> primary 2026-12-28T04:00:00.1Z",
	}
	if !slices.Equal(got, want) {
		t.Errorf("refusal lines %q, want %q", got, want)
	}
	unread := fields(t, &written, UnreadMsg)
	if len(unread) != 1 || unread[0]["job_id"] != float64(62) || unread[0]["job_started_at"] != "2026-12-28T02:10:00Z" ||
		unread[0]["job_completed_at"] != "2026-12-28T02:20:00Z" {
		t.Errorf("unread lines %v, want job 62's with its start 02:10:00Z and end 02:20:00Z", unread)
	}
}

// A row claimed for a read that left no result (the process stopped between the download and the
// finish) is owed again once its claim is older than Lease; a claim within the lease is another
// process's read in flight, and a row with a result is done. Each finished row keeps its result
// and the time it was done. Mutant m-R4b (only a row never claimed is taken): job 71 is never
// read; fails.
func TestAClaimWithNoResultIsOwedAgain(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, owed_at, claimed_at, result, done_at) values
		(71, 'example/widgets', 81, 1, true, now() - interval '30 minutes', now() - interval '11 minutes', null, null),
		(72, 'example/widgets', 82, 1, true, now() - interval '30 minutes', now() - interval '1 minute', null, null),
		(73, 'example/widgets', 83, 1, true, now() - interval '30 minutes', now() - interval '20 minutes', 'clean', now() - interval '19 minutes'),
		(74, 'example/widgets', 84, 1, true, now() - interval '5 minutes', null, null, null)`); err != nil {
		t.Fatal(err)
	}
	github := &countedLogs{}
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	reader.Pass(t.Context())
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{71, 74}) {
		t.Errorf("GitHub was asked for the logs of %v, want 71 (claimed past the lease) and 74", github.asked)
	}
	results := map[int64]string{}
	rows, err := pool.Query(t.Context(), `select job_id, coalesce(result, '') from ci_job_logs_owed where (result is null) = (done_at is null)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var job int64
		var result string
		if err := rows.Scan(&job, &result); err != nil {
			t.Fatal(err)
		}
		results[job] = result
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := map[int64]string{71: ResultClean, 72: "", 73: ResultClean, 74: ResultClean}; !maps.Equal(results, want) {
		t.Errorf("results %v, want %v (each with its done time exactly when it has a result)", results, want)
	}
}

// A job cancelled after a step ran with no refusal receipt is not downloaded: the reader writes its
// unread line, result no_receipt, with the job's start and end, and asks GitHub for nothing, not
// even a token. Mutant m-R6b (such a row read like any other): GitHub is asked for job 101's log;
// fails.
func TestACancelledJobWithNoReceiptIsUnreadWithNoGitHubCall(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, job_started_at, job_completed_at) values
		(101, 'example/widgets', 111, 1, false, '2026-12-28T05:00:00Z', '2026-12-28T05:07:00Z')`); err != nil {
		t.Fatal(err)
	}
	github := &countedLogs{}
	var written bytes.Buffer
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil))}
	reader.Pass(t.Context())
	if github.tokens != 0 || len(github.asked) != 0 {
		t.Errorf("GitHub was asked for %d tokens and the logs of %v, want nothing", github.tokens, github.asked)
	}
	unread := fields(t, &written, UnreadMsg)
	if len(unread) != 1 || unread[0]["job_id"] != float64(101) || unread[0]["result"] != ResultNoReceipt ||
		unread[0]["job_started_at"] != "2026-12-28T05:00:00Z" || unread[0]["job_completed_at"] != "2026-12-28T05:07:00Z" {
		t.Errorf("unread lines %v, want job 101's, result %s, with its start and end", unread, ResultNoReceipt)
	}
	var result string
	if err := pool.QueryRow(t.Context(), `select coalesce(result, '') from ci_job_logs_owed where job_id = 101`).Scan(&result); err != nil || result != ResultNoReceipt {
		t.Errorf("job 101's result is %q (%v), want %s", result, err, ResultNoReceipt)
	}
}

// An installation's logs are downloaded at most HourlyCap times in a clock hour: the row past the
// cap waits in the queue, oldest first, while another installation's rows are read, and the queue
// line names that installation's depth and the hour of its oldest unread job, which the census
// reads as unknown until the row is read. Mutant m-cap (no cap): the 1,001st row is read; fails.
func TestThe1001stDownloadInAnHourWaitsAndItsHourReadsUnknown(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, owed_at, job_started_at, job_completed_at)
		select n, 'example/widgets', n + 100000, 1, true, timestamptz '2026-12-28T10:00:00Z' + n * interval '1 millisecond',
			timestamptz '2026-12-28T09:00:00Z', timestamptz '2026-12-28T09:15:00Z' + n * interval '1 second'
		from generate_series(1, $1 + 1) n`, HourlyCap); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, owed_at, job_started_at, job_completed_at)
		values (900001, 'other/tools', 900002, 1, true, timestamptz '2026-12-28T10:30:00Z', timestamptz '2026-12-28T10:00:00Z', timestamptz '2026-12-28T10:20:00Z')`); err != nil {
		t.Fatal(err)
	}
	github := &countedLogs{}
	var written bytes.Buffer
	now := time.Date(2026, 12, 28, 10, 40, 0, 0, time.UTC)
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil)), Now: func() time.Time { return now }}
	next := reader.Pass(t.Context())
	asked := map[int64]bool{}
	for _, job := range github.asked {
		asked[job] = true
	}
	last := int64(HourlyCap + 1)
	if len(github.asked) != HourlyCap+1 || asked[last] || !asked[900001] || !asked[1] || !asked[last-1] {
		t.Fatalf("GitHub was asked for %d logs (job %d asked: %v, other/tools asked: %v), want the oldest %d of example's and other/tools'",
			len(github.asked), last, asked[last], asked[900001], HourlyCap)
	}
	if want := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("the pass returned %s, want the next hour %s", next, want)
	}
	var queue []string
	for _, line := range fields(t, &written, QueueMsg) {
		queue = append(queue, fmt.Sprintf("%v %v %v", line["owner"], line["depth"], line["oldest_unread_hour"]))
	}
	if !slices.Contains(queue, "example 1 2026-12-28T09:00:00Z") || !slices.Contains(queue, "other 0 <nil>") {
		t.Errorf("queue lines %q, want example's depth 1 with its oldest unread hour 09:00Z, and other's depth 0", queue)
	}
}

// standInGitHub is GitHub as the reader's real client meets it, counting each request by its route:
// each repository's installation (acme/web 7, other/tools 8), each installation's details and
// token mint, each job log's redirect to storage, and storage's answer, which carries no token. The
// log of refusedJob is refused at the primary limit.
type standInGitHub struct {
	mu         sync.Mutex
	base       string
	refusedJob string
	routes     map[string]int
}

func (g *standInGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	route := func(template string) {
		g.mu.Lock()
		g.routes[r.Method+" "+template]++
		g.mu.Unlock()
	}
	installations := map[string]int{"acme/web": 7, "other/tools": 8}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		route("/repos/{owner}/{repo}/installation")
		fmt.Fprintf(w, `{"id":%d,"app_slug":"example-app","permissions":{"actions":"read","metadata":"read"}}`, installations[parts[1]+"/"+parts[2]])
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[3] == "access_tokens":
		route("/app/installations/{installation}/access_tokens")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_standin_%s","expires_at":%q,"permissions":{"actions":"read","metadata":"read"}}`, parts[2], time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "app" && parts[1] == "installations":
		route("/app/installations/{installation}")
		fmt.Fprintf(w, `{"id":%s,"app_slug":"example-app","permissions":{"actions":"read","metadata":"read"}}`, parts[2])
	case r.Method == http.MethodGet && len(parts) == 7 && parts[0] == "repos" && parts[3] == "actions" && parts[4] == "jobs" && parts[6] == "logs":
		route("/repos/{owner}/{repo}/actions/jobs/{id}/logs")
		header := w.Header()
		header.Set("X-RateLimit-Resource", "core")
		header.Set("X-RateLimit-Limit", "15000")
		header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		if parts[5] == g.refusedJob {
			header.Set("X-RateLimit-Used", "15000")
			header.Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 8."}`)
			return
		}
		header.Set("X-RateLimit-Used", "10")
		header.Set("X-RateLimit-Remaining", "14990")
		header.Set("Location", g.base+"/storage/logs/"+parts[5]+"?sig=storage")
		w.WriteHeader(http.StatusFound)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/logs/") && r.Header.Get("Authorization") == "":
		route("<job log storage>")
		fmt.Fprint(w, "2026-12-28T03:00:00.0000000Z ok\n")
	default:
		route(path + " (no route the reader may ask)")
		w.WriteHeader(http.StatusNotFound)
	}
}

// One pass makes exactly the calls the pull request body's call table counts, by route, for four
// rows of acme/web (installation 7; one of them claimed past the lease and owed again) and one of
// other/tools (installation 8) whose log GitHub refuses at the primary limit: one installation
// lookup and one mint for each installation, one log request a row, storage once a log GitHub
// redirected, and no other route; a second pass at once, during the refusal's hold, which the
// client keeps in the ledger every process shares, asks nothing.
// Mutant m-R5 (the reader reads the job, GET .../actions/jobs/{id}, before its log): a route the
// table does not count; fails.
func TestAPassMakesTheCallsTheBodyCounts(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, owed_at, claimed_at) values
		(91, 'acme/web', 191, 1, true, now() - interval '5 minutes', null),
		(92, 'acme/web', 192, 1, true, now() - interval '4 minutes', null),
		(93, 'acme/web', 193, 1, true, now() - interval '3 minutes', null),
		(94, 'acme/web', 194, 1, true, now() - interval '30 minutes', now() - interval '11 minutes'),
		(95, 'other/tools', 195, 1, true, now() - interval '2 minutes', null)`); err != nil {
		t.Fatal(err)
	}
	fake := &standInGitHub{refusedJob: "95", routes: map[string]int{}}
	fake.base = githubtest.Server(t, githubtest.Spec{Handle: fake.serve})
	_, pemText := githubtest.Key(t)
	// The ledger every process shares, as Dispatch's client has it (api.Server's githubapp.WithLimits).
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.joblogs", PEM: pemText}, fake.base, githubapp.WithLimits(ratelimit.New(pool)))
	if err != nil {
		t.Fatal(err)
	}
	reader := &Reader{DB: pool, GitHub: client, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	reader.Pass(t.Context())
	want := map[string]int{
		"GET /repos/{owner}/{repo}/installation":               2,
		"POST /app/installations/{installation}/access_tokens": 2,
		"GET /repos/{owner}/{repo}/actions/jobs/{id}/logs":     5,
		"GET <job log storage>":                                4,
	}
	fake.mu.Lock()
	got := maps.Clone(fake.routes)
	fake.mu.Unlock()
	if !maps.Equal(got, want) {
		t.Errorf("the pass asked %v, want %v", got, want)
	}
	reader.Pass(t.Context())
	fake.mu.Lock()
	again := maps.Clone(fake.routes)
	fake.mu.Unlock()
	if !maps.Equal(again, got) {
		t.Errorf("a second pass during the hold asked %v more", again)
	}
	var unread int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_job_logs_owed where result is null`).Scan(&unread); err != nil || unread != 1 {
		t.Errorf("%d rows without a result (%v), want job 95's alone", unread, err)
	}
}
