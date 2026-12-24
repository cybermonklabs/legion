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

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type fakeLogs struct {
	mu    sync.Mutex
	logs  map[int64]string
	held  map[int64]bool
	asked []int64
}

func (f *fakeLogs) RepositoryToken(_ context.Context, owner, _ string) (string, error) {
	if owner == "tokenless" {
		return "", errors.New("the App is not installed on tokenless")
	}
	return "token", nil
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
	Lines      int    `json:"lines"`
	Result     string `json:"result"`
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

// Each owed log is read once: a refused job's log writes one github_job_log_refusal line a class,
// with its repository, job, run, class and credential; a clean log writes none; a log GitHub no
// longer holds, and a repository no token reaches, each write an unread line; every row is read
// before its log is asked for, so a second pass asks GitHub for nothing; a read row owed past Keep
// is deleted, and an unread one is kept and read. Mutants: the claim not marking rows read (the
// second pass asks again; fails); a finding not written (no refusal line; fails); unread rows
// deleted past their keep (job 6 never read; fails).
func TestEachOwedLogIsReadOnceAndEachRefusedClassWritesOneLine(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	refused, err := os.ReadFile("testdata/actions-token-refusal.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at, read_at) values
		(1, 'example/widgets', 11, 1, now() - interval '3 minutes', null),
		(2, 'example/widgets', 12, 2, now() - interval '2 minutes', null),
		(3, 'example/widgets', 13, 1, now() - interval '1 minute', null),
		(4, 'tokenless/widgets', 14, 1, now(), null),
		(5, 'example/widgets', 15, 1, now() - interval '8 days', now() - interval '8 days'),
		(6, 'example/widgets', 16, 1, now() - interval '8 days', null)`); err != nil {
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

	var refusals, unread []logLine
	for _, line := range logLines(t, &written) {
		switch line.Msg {
		case RefusalMsg:
			refusals = append(refusals, line)
		case UnreadMsg:
			unread = append(unread, line)
		}
	}
	wantRefusals := []logLine{
		{Msg: RefusalMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Class: Primary, Credential: "installation", Lines: 5},
		{Msg: RefusalMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Class: GitTransport, Credential: UnknownCredential, Lines: 1},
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
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{1, 2, 3, 6}) {
		t.Errorf("GitHub was asked for the logs of %v, want 1, 2, 3 and 6", github.asked)
	}
	counted := string(registry.Text("envoy_dispatch_job_log_reads_total"))
	for _, want := range []string{`result="refused"} 1`, `result="clean"} 1`, `result="gone"} 2`, `result="unread"} 1`, `result="too_large"} 0`} {
		if !strings.Contains(counted, want) {
			t.Errorf("the reads counter lacks %s:\n%s", want, counted)
		}
	}
	var left, unclaimed int
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where read_at is null) from ci_job_logs_owed`).Scan(&left, &unclaimed); err != nil {
		t.Fatal(err)
	}
	if left != 5 || unclaimed != 0 {
		t.Errorf("%d rows left, %d unread; want 5 left (job 5, read past its keep, deleted), none unread", left, unclaimed)
	}

	github.asked = nil
	reader.Pass(t.Context())
	if len(github.asked) != 0 {
		t.Errorf("a second pass asked GitHub for the logs of %v, want none", github.asked)
	}
}

// A read a rate limit keeps from being sent gives its row back unread, writes no line, ends the pass
// at the limit's end, and is read by the pass after it. Mutants: the row not given back (it is
// never read; fails); the pass going on after the limit (job 32 asked during the hold; fails).
func TestARateLimitGivesTheRowBackAndEndsThePassAtItsEnd(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at) values
		(31, 'example/widgets', 41, 1, now() - interval '2 minutes'),
		(32, 'example/widgets', 42, 1, now() - interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	github := &fakeLogs{logs: map[int64]string{31: "ok\n", 32: "ok\n"}, held: map[int64]bool{31: true}}
	var written bytes.Buffer
	reader := &Reader{DB: pool, GitHub: github, Log: slog.New(slog.NewJSONHandler(&written, nil))}
	before := time.Now()
	next := reader.Pass(t.Context())
	if next.Before(before.Add(10*time.Minute)) || next.After(time.Now().Add(10*time.Minute)) {
		t.Errorf("the pass returned %s, want the hold's end, 10 minutes on", next.Format(time.RFC3339))
	}
	if !slices.Equal(github.asked, []int64{31}) || written.Len() != 0 {
		t.Errorf("GitHub was asked for %v and the reader wrote %q; want 31 alone and nothing", github.asked, written.String())
	}
	var unread int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_job_logs_owed where read_at is null`).Scan(&unread); err != nil || unread != 2 {
		t.Fatalf("%d rows unread after the hold (%v), want both", unread, err)
	}
	github.held, github.asked = nil, nil
	if next := reader.Pass(t.Context()); !next.IsZero() {
		t.Errorf("the pass after the hold returned %s, want the zero time", next)
	}
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{31, 32}) {
		t.Errorf("the pass after the hold asked for %v, want 31 and 32", github.asked)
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
