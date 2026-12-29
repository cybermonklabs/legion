package joblogrefusals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type fakeLogs struct {
	mu     sync.Mutex
	logs   map[int64]string
	held   map[int64]bool
	scopes map[string]string
	asked  []int64
}

func (f *fakeLogs) RepositoryToken(_ context.Context, owner, _ string) (string, error) {
	if owner == "tokenless" {
		return "", errors.New("the App is not installed on tokenless")
	}
	return "token-" + owner, nil
}

func (f *fakeLogs) TokenScope(token string) string {
	return f.scopes[strings.TrimPrefix(token, "token-")]
}

type fakeQuota struct{ windows []githubrate.QuotaWindow }

func (q *fakeQuota) Snapshot() githubrate.QuotaSnapshot {
	return githubrate.QuotaSnapshot{Windows: slices.Clone(q.windows)}
}

func (f *fakeLogs) JobLog(_ context.Context, _, _, _ string, jobID, limit int64, visit func(io.Reader) error) ([]byte, int, http.Header, error) {
	f.mu.Lock()
	f.asked = append(f.asked, jobID)
	f.mu.Unlock()
	if f.held[jobID] {
		return nil, 0, nil, &githubapp.RateLimitError{Held: true, Wait: 10 * time.Minute, Scope: "installation:1"}
	}
	text, ok := f.logs[jobID]
	if !ok {
		return []byte(`{"message":"Not Found"}`), http.StatusNotFound, http.Header{}, nil
	}
	if int64(len(text)) > limit {
		if err := visit(strings.NewReader(text[:limit+1])); err != nil {
			return nil, 0, nil, err
		}
		return nil, 0, nil, &githubapp.ResponseTooLargeError{Limit: limit, Endpoint: jobLogStorageEndpoint}
	}
	if err := visit(strings.NewReader(text)); err != nil {
		return nil, 0, nil, err
	}
	return nil, http.StatusOK, http.Header{}, nil
}

const jobLogStorageEndpoint = "GET <job log storage>"

type logLine struct {
	Msg        string `json:"msg"`
	Repo       string `json:"repo"`
	JobID      int64  `json:"job_id"`
	RunID      int64  `json:"run_id"`
	RunAttempt int64  `json:"run_attempt"`
	Class      string `json:"class"`
	Credential string `json:"credential"`
	Result     string `json:"result"`
	Records    int    `json:"records"`
}

func logLines(t *testing.T, written *bytes.Buffer) []logLine {
	t.Helper()
	var lines []logLine
	for _, raw := range bytes.Split(bytes.TrimSpace(written.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line logLine
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("a line the reader wrote is no JSON: %s: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// Each owed log is read once: a refused job's log writes one github_job_log_refusal line a
// refusal, with its repository, job, run, class and credential; a log with no record writes none
// (job 2, which has no receipt step, reads log_alone, never clean);
// GitHub no longer holds, and a repository no token reaches, each write an unread line; every row
// read is given its result, so a second pass asks GitHub for nothing; a finished row owed past Keep
// is deleted, and one with no result is kept and read. Each job read whole with no receipt step
// (jobs 1 and 2) writes one github_job_log_alone line with its result and records, so a census
// counts it apart; jobs 3, 4 and 6, not read whole, write none. Mutants: the finish not giving
// rows their result (the second pass asks again; fails); a record not written (fewer refusal
// lines; fails); rows with no result deleted past their keep (job 6 never read; fails);
// m-ALONEREFUSED (the log_alone line only for a job with no record: job 1 writes none; fails);
// m-ALONEERR (the line for every job with no receipt step: jobs 3, 4 and 6 write it; fails).
func TestEachOwedLogIsReadOnceAndEachRefusalWritesOneLine(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	refused, err := os.ReadFile("testdata/actions-token-refusal.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at, result, done_at) values
		(1, 'example/widgets', 11, 1, now() - interval '3 minutes', null, null),
		(2, 'example/widgets', 12, 2, now() - interval '2 minutes', null, null),
		(3, 'example/widgets', 13, 1, now() - interval '1 minute', null, null),
		(4, 'tokenless/widgets', 14, 1, now(), null, null),
		(5, 'example/widgets', 15, 1, now() - interval '8 days', 'clean', now() - interval '8 days'),
		(6, 'example/widgets', 16, 1, now() - interval '8 days', null, null)`); err != nil {
		t.Fatal(err)
	}
	github := &fakeLogs{logs: map[int64]string{
		1: string(refused) + "\nfatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429\n",
		2: "##[group]Run make test\nmake test\nshell: /usr/bin/bash -e {0}\n##[endgroup]\nok\n",
	}}
	var written bytes.Buffer
	registry := metrics.New()
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil)), Reads: ReadsCounter(registry)}
	reader.Pass(t.Context())

	var refusals, unread, alone []logLine
	for _, line := range logLines(t, &written) {
		switch line.Msg {
		case RefusalMsg:
			refusals = append(refusals, line)
		case UnreadMsg:
			unread = append(unread, line)
		case LogAloneMsg:
			alone = append(alone, line)
		}
	}
	primary := logLine{Msg: RefusalMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Class: Primary, Credential: "installation"}
	wantRefusals := []logLine{primary, primary, primary, primary, primary,
		{Msg: RefusalMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Class: GitTransport, Credential: UnknownCredential},
	}
	if !slices.Equal(refusals, wantRefusals) {
		t.Errorf("refusal lines %+v, want %+v", refusals, wantRefusals)
	}
	unreadJobs := map[int64]string{}
	for _, line := range unread {
		unreadJobs[line.JobID] = line.Result
	}
	if len(unreadJobs) != 3 || unreadJobs[3] != ResultGone || unreadJobs[4] != ResultUnread || unreadJobs[6] != ResultGone {
		t.Errorf("unread lines name %v, want jobs 3 and 6 gone and job 4 unread", unreadJobs)
	}
	slices.SortFunc(alone, func(a, b logLine) int { return int(a.JobID - b.JobID) })
	wantAlone := []logLine{
		{Msg: LogAloneMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Result: ResultRefused, Records: 6},
		{Msg: LogAloneMsg, Repo: "example/widgets", JobID: 2, RunID: 12, RunAttempt: 2, Result: ResultLogAlone},
	}
	if !slices.Equal(alone, wantAlone) {
		t.Errorf("log_alone lines %+v, want %+v (each job read whole with no receipt step, once)", alone, wantAlone)
	}
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{1, 2, 3, 6}) {
		t.Errorf("GitHub was asked for the logs of %v, want 1, 2, 3 and 6", github.asked)
	}
	counted := string(registry.Text("envoy_dispatch_job_log_reads_total"))
	for _, want := range []string{`result="refused"} 1`, `result="log_alone"} 1`, `result="clean"} 0`, `result="gone"} 2`, `result="unread"} 1`, `result="too_large"} 0`} {
		if !strings.Contains(counted, want) {
			t.Errorf("the reads counter lacks %s:\n%s", want, counted)
		}
	}
	var left, unclaimed int
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where result is null) from ci_job_logs_owed`).Scan(&left, &unclaimed); err != nil {
		t.Fatal(err)
	}
	if left != 5 || unclaimed != 0 {
		t.Errorf("%d rows left, %d with no result; want 5 left (job 5, finished past its keep, deleted), none with no result", left, unclaimed)
	}

	github.asked = nil
	reader.Pass(t.Context())
	if len(github.asked) != 0 {
		t.Errorf("a second pass asked GitHub for the logs of %v, want none", github.asked)
	}
}

// A read a rate limit keeps from being sent gives its row back unread, writes no refusal or unread
// line, ends the pass for that repository's owner at the limit's end, and is read by the pass after
// it; another owner's rows are read during the hold. The pass's queue lines (QueueMsg) are the only
// lines it writes for the held row. Mutants: the row not given back (it is never read; fails); the
// pass going on with the held owner (job 32 asked during the hold; fails); a hold of one owner
// stopping another's (job 33 not asked; fails).
func TestARateLimitGivesTheRowBackAndEndsThePassAtItsEnd(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at) values
		(31, 'example/widgets', 41, 1, now() - interval '3 minutes'),
		(32, 'example/widgets', 42, 1, now() - interval '2 minutes'),
		(33, 'other/widgets', 43, 1, now() - interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	github := &fakeLogs{logs: map[int64]string{31: "ok\n", 32: "ok\n", 33: "ok\n"}, held: map[int64]bool{31: true}}
	var written bytes.Buffer
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil))}
	before := time.Now()
	next := reader.Pass(t.Context())
	if next.Before(before.Add(10*time.Minute)) || next.After(time.Now().Add(10*time.Minute)) {
		t.Errorf("the pass returned %s, want the hold's end, 10 minutes on", next.Format(time.RFC3339))
	}
	var written31 []logLine
	for _, line := range logLines(t, &written) {
		if line.Msg == RefusalMsg || line.Msg == UnreadMsg {
			written31 = append(written31, line)
		}
	}
	if !slices.Equal(github.asked, []int64{31, 33}) || len(written31) != 0 {
		t.Errorf("GitHub was asked for %v and the reader wrote %+v; want 31 and 33, and no refusal or unread line", github.asked, written31)
	}
	var unread int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_job_logs_owed where result is null`).Scan(&unread); err != nil || unread != 2 {
		t.Fatalf("%d rows unread after the hold (%v), want 31 and 32", unread, err)
	}
	github.held, github.asked = nil, nil
	if next := reader.Pass(t.Context()); !next.IsZero() {
		t.Errorf("the pass after the hold returned %s, want the zero time", next)
	}
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{31, 32}) {
		t.Errorf("the pass after the hold asked for %v, want 31 and 32", github.asked)
	}
}

// Before it reads a log, the reader reads the REST budget of the log's installation, the current
// window of the ones the process last saw: at QuotaFloor of it used, it reads no log of that
// installation, gives the row back unread and ends the pass with the window's reset, while
// another installation's rows are read; once the budget is below the floor, the row is read.
// Another budget of an installation (graphql) and a window already ended decide nothing. Mutants:
// the floor not read (job 51 asked at the floor; fails); the floor applied to every installation
// (job 52 not asked; fails); an ended window read (job 51 asked at the floor; fails).
func TestAnInstallationsBudgetAtTheFloorHoldsItsLogsAlone(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at) values
		(51, 'busy/widgets', 61, 1, now() - interval '2 minutes'),
		(52, 'quiet/widgets', 62, 1, now() - interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	core := func(installation string, utilization float64, reset time.Time) githubrate.QuotaWindow {
		return githubrate.QuotaWindow{QuotaSource: githubrate.QuotaSource{Installation: installation, Resource: githubrate.Core},
			Used: int(utilization * 15000), Limit: 15000, Utilization: utilization, Reset: reset}
	}
	quota := &fakeQuota{windows: []githubrate.QuotaWindow{
		core("1", 0.01, time.Now().Add(-2*time.Minute)),
		core("1", QuotaFloor, reset),
		core("2", 0.3, reset),
		{QuotaSource: githubrate.QuotaSource{Installation: "2", Resource: githubrate.GraphQL}, Used: 4500, Limit: 5000, Utilization: 0.9, Reset: reset},
	}}
	github := &fakeLogs{logs: map[int64]string{51: "ok\n", 52: "ok\n"},
		scopes: map[string]string{"busy": githubapp.InstallationScope(1), "quiet": githubapp.InstallationScope(2)}}
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.DiscardHandler), Quota: quota}
	if next := reader.Pass(t.Context()); !next.Equal(reset) {
		t.Errorf("the pass returned %s, want the reset of installation 1's window, %s", next.Format(time.RFC3339), reset.Format(time.RFC3339))
	}
	if !slices.Equal(github.asked, []int64{52}) {
		t.Errorf("at the floor GitHub was asked for %v, want 52 alone", github.asked)
	}
	var unread []int64
	rows, err := pool.Query(t.Context(), `select job_id from ci_job_logs_owed where result is null order by job_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		unread = append(unread, id)
	}
	if rows.Close(); !slices.Equal(unread, []int64{51}) {
		t.Errorf("rows unread at the floor %v, want 51", unread)
	}
	quota.windows[1] = core("1", QuotaFloor-0.01, reset)
	github.asked = nil
	if next := reader.Pass(t.Context()); !next.IsZero() || !slices.Equal(github.asked, []int64{51}) {
		t.Errorf("below the floor the pass returned %s and asked for %v, want the zero time and 51", next, github.asked)
	}
}

// A log past LogLimit is counted too_large, with the refusals of its first LogLimit bytes written.
// Mutant: the findings of a cut read dropped (no refusal line; fails).
func TestALogPastTheLimitWritesTheRefusalsOfWhatWasRead(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt) values (21, 'example/widgets', 31, 1)`); err != nil {
		t.Fatal(err)
	}
	head := "gh: You have exceeded a secondary rate limit. (HTTP 403)\n"
	github := &fakeLogs{logs: map[int64]string{21: head + strings.Repeat("x", LogLimit)}}
	var written bytes.Buffer
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil))}
	reader.Pass(t.Context())
	var classes, results []string
	for _, line := range logLines(t, &written) {
		switch line.Msg {
		case RefusalMsg:
			classes = append(classes, line.Class)
		case UnreadMsg:
			results = append(results, line.Result)
		}
	}
	if !slices.Equal(classes, []string{Secondary}) || !slices.Equal(results, []string{ResultTooLarge}) {
		t.Errorf("refusal classes %v and unread results %v, want [secondary] and [too_large]", classes, results)
	}
}

// A real job log (testdata/linux-exp-repo-publish.txt: a linux-exp-repo publish job that failed
// with no refusal, its repository, App and installation names replaced), given the receipt "0 whole"
// a count step that kept no mark gives, reads clean, with no line written. The same log with a
// refusal its installation-quota step met, marked by its script with
// the answer's request ID (request=) and printed by the mark step, writes one refusal line, the
// mark's; with the mark step's cat finding no marks file, it writes the refusal GitHub's words name
// and an unread line marks_lost, which the census reads as unknown. Mutants: lost marks not read
// (job 83 counts refused; fails); the mark not joined with GitHub's words by its request (job 82
// writes two lines; fails).
func TestARealJobLogReadsCleanAndItsRefusalOnceAndLostMarksUnknown(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	real, err := os.ReadFile("testdata/linux-exp-repo-publish.txt")
	if err != nil {
		t.Fatal(err)
	}
	clean := string(real)
	const reading = `"sample_present":true}` + "\n"
	const failed = "##[error]Process completed with exit code 1.\n"
	if strings.Count(clean, reading) != 1 || strings.Count(clean, failed) != 1 {
		t.Fatal("the real log no longer holds the lines the refusal is put after")
	}
	words := "2026-12-28T07:31:25.7500000Z gh: API rate limit exceeded for installation ID 4242. If you reach out to GitHub Support for help, " +
		"please include the request ID 1440:6B63A:1C5BBB2:51AE5D4:6B284D83 and timestamp 2026-12-28 07:31:25 UTC. (HTTP 403)\n"
	mark := "github-rate-refusal class=primary credential=installation:4242 request=1440:6B63A:1C5BBB2:51AE5D4:6B284D83\n"
	markStep := "2026-12-28T07:31:25.8500000Z ##[group]Run cat -- \"$RUNNER_TEMP/github-rate-refusals\"\n" +
		"2026-12-28T07:31:25.8500001Z cat -- \"$RUNNER_TEMP/github-rate-refusals\"\n" +
		"2026-12-28T07:31:25.8500002Z shell: /usr/bin/bash --noprofile --norc -e -o pipefail {0}\n" +
		"2026-12-28T07:31:25.8500003Z ##[endgroup]\n"
	refused := strings.Replace(clean, reading, reading+"2026-12-28T07:31:25.7400000Z "+mark+words, 1)
	refused = strings.Replace(refused, failed, failed+markStep+"2026-12-28T07:31:25.8600000Z "+mark, 1)
	lost := strings.Replace(clean, reading, reading+words, 1)
	lost = strings.Replace(lost, failed, failed+markStep+
		"2026-12-28T07:31:25.8600000Z cat: /home/runner/work/_temp/github-rate-refusals: No such file or directory\n"+
		"2026-12-28T07:31:25.8600001Z "+failed, 1)
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, receipt) values
		(81, 'example/widgets', 91, 1, '0 whole'), (82, 'example/widgets', 92, 1, null), (83, 'example/widgets', 93, 1, null)`); err != nil {
		t.Fatal(err)
	}
	github := &fakeLogs{logs: map[int64]string{81: clean, 82: refused, 83: lost}}
	var written bytes.Buffer
	registry := metrics.New()
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil)), Reads: ReadsCounter(registry)}
	reader.Pass(t.Context())
	var lines []logLine
	for _, line := range logLines(t, &written) {
		if line.Msg == RefusalMsg || line.Msg == UnreadMsg {
			lines = append(lines, logLine{Msg: line.Msg, JobID: line.JobID, Class: line.Class, Credential: line.Credential, Result: line.Result})
		}
	}
	want := []logLine{
		{Msg: RefusalMsg, JobID: 82, Class: Primary, Credential: "installation:4242"},
		{Msg: RefusalMsg, JobID: 83, Class: Primary, Credential: "installation:4242"},
		{Msg: UnreadMsg, JobID: 83, Result: ResultMarksLost},
	}
	if !slices.Equal(lines, want) {
		t.Errorf("the reader wrote %+v, want %+v", lines, want)
	}
	counted := string(registry.Text("envoy_dispatch_job_log_reads_total"))
	for _, want := range []string{`result="clean"} 1`, `result="refused"} 1`, `result="marks_lost"} 1`} {
		if !strings.Contains(counted, want) {
			t.Errorf("the reads counter lacks %s:\n%s", want, counted)
		}
	}
}
