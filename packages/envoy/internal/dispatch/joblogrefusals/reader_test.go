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

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type fakeLogs struct {
	mu    sync.Mutex
	logs  map[int64]string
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
// before its log is asked for, so a second pass asks GitHub for nothing; a row owed past Keep is
// deleted. Mutants: the claim not marking rows read (the second pass asks again; fails); a finding
// not written (no refusal line; fails).
func TestEachOwedLogIsReadOnceAndEachRefusedClassWritesOneLine(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	refused, err := os.ReadFile("testdata/actions-token-refusal.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, owed_at) values
		(1, 'example/widgets', 11, 1, now() - interval '3 minutes'),
		(2, 'example/widgets', 12, 2, now() - interval '2 minutes'),
		(3, 'example/widgets', 13, 1, now() - interval '1 minute'),
		(4, 'tokenless/widgets', 14, 1, now()),
		(5, 'example/widgets', 15, 1, now() - interval '8 days')`); err != nil {
		t.Fatal(err)
	}
	github := &fakeLogs{logs: map[int64]string{
		1: string(refused) + "\ngit: The requested URL returned error: 429\n",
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
		{Msg: RefusalMsg, Repo: "example/widgets", JobID: 1, RunID: 11, RunAttempt: 1, Class: Git, Credential: UnknownCredential, Lines: 1},
	}
	if !slices.Equal(refusals, wantRefusals) {
		t.Errorf("refusal lines %+v, want %+v", refusals, wantRefusals)
	}
	unreadJobs := map[int64]string{}
	for _, line := range unread {
		unreadJobs[line.JobID] = line.Result
	}
	if len(unreadJobs) != 2 || unreadJobs[3] != ResultGone || unreadJobs[4] != ResultUnread {
		t.Errorf("unread lines name %v, want job 3 gone and job 4 unread", unreadJobs)
	}
	if slices.Sort(github.asked); !slices.Equal(github.asked, []int64{1, 2, 3}) {
		t.Errorf("GitHub was asked for the logs of %v, want 1, 2 and 3", github.asked)
	}
	counted := string(registry.Text("envoy_dispatch_job_log_reads_total"))
	for _, want := range []string{`result="refused"} 1`, `result="clean"} 1`, `result="gone"} 1`, `result="unread"} 1`, `result="too_large"} 0`} {
		if !strings.Contains(counted, want) {
			t.Errorf("the reads counter lacks %s:\n%s", want, counted)
		}
	}
	var left, unclaimed int
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where read_at is null) from ci_job_logs_owed`).Scan(&left, &unclaimed); err != nil {
		t.Fatal(err)
	}
	if left != 4 || unclaimed != 0 {
		t.Errorf("%d rows left, %d unread; want 4 left (job 5 past its keep deleted), none unread", left, unclaimed)
	}

	github.asked = nil
	reader.Pass(t.Context())
	if len(github.asked) != 0 {
		t.Errorf("a second pass asked GitHub for the logs of %v, want none", github.asked)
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
