package delivery

// Tester's throwaway live probe of #12476's load route (INFRA-8661), never for merge. It reads one
// pull request's history at GitHub's cap from real GitHub the way a writer's results read does: a
// history deadline that gives loads (WithHistoryDeadline with a HistoryLoads), the process's memo,
// fills set, and the base and head the results route holds, through fetchCommitMessagesWithToken,
// which sends a capped history to CommitHistories.historyAtCap. The client is a repository reader
// (NewRepositoryReader, the broker-backed form) whose token source answers the tester's own token,
// so the load's tokenFor path mints nothing. It writes no Dispatch state. A recording transport
// keeps every sha the comparisons list and counts every request, so the set can be compared with
// git's and the second read's requests counted. It runs only with TESTER_LIVE_PROBE_PR set.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type loadProbeRecorder struct {
	mu       sync.Mutex
	phase    string
	all      []string
	shas     map[string]struct{}
	compares []string
	other    []string
	rest     int
	graphql  int
}

func (r *loadProbeRecorder) counts() (int, int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rest, r.graphql, len(r.compares)
}

func (r *loadProbeRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		return resp, readErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, fmt.Sprintf("%s %s %s?%s %d", r.phase, req.Method, req.URL.Path, req.URL.RawQuery, resp.StatusCode))
	if req.URL.Path == "/graphql" {
		r.graphql++
		return resp, nil
	}
	r.rest++
	if strings.Contains(req.URL.Path, "/compare/") {
		var page struct {
			AheadBy   *int `json:"ahead_by"`
			Total     int  `json:"total_commits"`
			MergeBase struct {
				SHA string `json:"sha"`
			} `json:"merge_base_commit"`
			Commits []struct {
				SHA string `json:"sha"`
			} `json:"commits"`
		}
		ahead := -1
		if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &page) == nil {
			if page.AheadBy != nil {
				ahead = *page.AheadBy
			}
			for _, c := range page.Commits {
				r.shas[c.SHA] = struct{}{}
			}
		}
		r.compares = append(r.compares, fmt.Sprintf("%s?%s status=%d ahead_by=%d total=%d merge_base=%s listed=%d",
			req.URL.Path, req.URL.RawQuery, resp.StatusCode, ahead, page.Total, page.MergeBase.SHA, len(page.Commits)))
		return resp, nil
	}
	r.other = append(r.other, fmt.Sprintf("%s %s?%s status=%d", req.Method, req.URL.Path, req.URL.RawQuery, resp.StatusCode))
	return resp, nil
}

func TestTesterLiveProbeOfTheLoadRoute(t *testing.T) {
	number, _ := strconv.Atoi(os.Getenv("TESTER_LIVE_PROBE_PR"))
	if number == 0 {
		t.Skip("TESTER_LIVE_PROBE_PR is not set")
	}
	base, head := os.Getenv("TESTER_LIVE_PROBE_BASE"), os.Getenv("TESTER_LIVE_PROBE_HEAD")
	token := strings.TrimSpace(os.Getenv("TESTER_LIVE_PROBE_TOKEN"))
	out := os.Getenv("TESTER_LIVE_PROBE_OUT")
	if base == "" || head == "" || token == "" || out == "" {
		t.Fatal("TESTER_LIVE_PROBE_BASE, _HEAD, _TOKEN and _OUT must be set")
	}
	recorder := &loadProbeRecorder{shas: map[string]struct{}{}}
	source := func(context.Context, string, string) (string, int64, time.Time, error) {
		return token, 1, time.Now().Add(time.Hour), nil
	}
	client, err := githubapp.NewRepositoryReader("https://api.github.com", source, githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
	if err != nil {
		t.Fatal(err)
	}
	tokenFn := func() (string, error) { return token, nil }
	logFile, err := os.Create(out + ".loadlog.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	lifetime, endLifetime := context.WithCancel(context.Background())
	defer endLifetime()
	var running sync.WaitGroup
	// As the API server gives its results reads (server.historyLoads): its lifetime, a goroutine the
	// server waits for, a 40 s GitHub deadline armed at the load's turn, the pool of 64 results calls
	// and a width of 32.
	loads := &HistoryLoads{
		Lifetime: lifetime,
		Go:       func(f func()) { running.Add(1); go func() { defer running.Done(); f() }() },
		Deadline: func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, 40*time.Second) },
		Calls:    make(chan struct{}, 64),
		Width:    32,
		Log:      slog.New(slog.NewJSONHandler(logFile, nil)),
	}
	memo := NewCommitHistories()
	var report strings.Builder
	read := func(label string, wait time.Duration) ([]string, error) {
		stop, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		ctx := WithHistoryDeadline(context.Background(), stop, loads, func(s HistoryStop) {
			fmt.Fprintf(&report, "PROBE %s stop %+v\n", label, s)
		})
		recorder.mu.Lock()
		recorder.phase = label
		recorder.mu.Unlock()
		rest0, graphql0, compares0 := recorder.counts()
		started := time.Now()
		messages, calls, err := fetchCommitMessagesWithToken(ctx, clock.Real(), client, tokenFn, "cybermonklabs", "legion", number,
			historyOptions{memo: memo, fills: true, base: base, head: head})
		rest1, graphql1, compares1 := recorder.counts()
		fmt.Fprintf(&report, "PROBE %s took=%s reader_calls=%d requests_rest=%d requests_graphql=%d compare_pages=%d messages=%d err=%v\n",
			label, time.Since(started).Round(time.Millisecond), calls, rest1-rest0, graphql1-graphql0, compares1-compares0, len(messages), err)
		return messages, err
	}
	// Read 1, a writer's: it starts the load and waits up to 90 s for it. A load that runs out of its
	// own 40 s keeps what it read, and the next writer's read starts the next load from there; the
	// probe allows three.
	var first []string
	for attempt := 1; attempt <= 3; attempt++ {
		first, err = read(fmt.Sprintf("read1.attempt%d", attempt), 90*time.Second)
		if err == nil || !HistoryNotReadYet(err) {
			break
		}
	}
	// Read 2, a writer's again, at the same base and head: the memo answers it, and it asks GitHub
	// for nothing.
	second, secondErr := read("read2", 90*time.Second)
	endLifetime()
	running.Wait()

	recorder.mu.Lock()
	shas := make([]string, 0, len(recorder.shas))
	for sha := range recorder.shas {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	fmt.Fprintf(&report, "PROBE pr=%d base=%s head=%s first_err=%v first_messages=%d second_err=%v second_messages=%d same=%t distinct_listed_shas=%d rest_total=%d graphql_total=%d compare_pages_total=%d\n",
		number, base, head, err, len(first), secondErr, len(second), strings.Join(first, "\x00") == strings.Join(second, "\x00"), len(shas), recorder.rest, recorder.graphql, len(recorder.compares))
	for _, line := range recorder.other {
		fmt.Fprintf(&report, "PROBE request %s\n", line)
	}
	for i, line := range recorder.compares {
		if i < 2 || i >= len(recorder.compares)-2 || !strings.Contains(line, "page=") {
			fmt.Fprintf(&report, "PROBE compare %s\n", line)
		}
	}
	recorder.mu.Unlock()
	t.Log(report.String())
	if err := os.WriteFile(out+".report.txt", []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".requests.txt", []byte(strings.Join(recorder.all, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".shas.txt", []byte(strings.Join(shas, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
