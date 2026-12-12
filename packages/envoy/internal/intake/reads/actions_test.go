//go:build unix

package reads_test

//ci:reads packages/envoy/internal/intake/github/testdata/actions/*.txt TestTheVerifyAnswerWaitsForActionsJobsAndQuietRead, TestActionsExceptionKeepsTheExistingSuiteEntryConditionAndIdentity and TestQuietActionsHoldBlocksNeitherOrdinaryReadsNorOtherHeads serve the captured Actions answers through actionsCapture

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// Synthetic cases below name the capture and changed fields at their mutation. The source
// captures are never changed. The base suite/check of the stuck case are selected projections
// of the captured workflow and quality-report job, not claimed head-list captures.
type actionsReply struct {
	status int
	body   any
	next   bool
	err    error
}

type actionsWire struct {
	mu       sync.Mutex
	base     http.RoundTripper
	replies  map[string]func(int) actionsReply
	before   func(*http.Request, int)
	received []proctest.Received
	counts   map[string]int
	// pages serves unchanged captured HTTP responses by the request's page number.
	pages map[string][][]byte
}

func (w *actionsWire) RoundTrip(request *http.Request) (*http.Response, error) {
	w.mu.Lock()
	w.counts[request.URL.Path]++
	n := w.counts[request.URL.Path]
	w.received = append(w.received, proctest.Received{Method: request.Method, Path: request.URL.Path, Query: request.URL.RawQuery})
	answer, before, pages := w.replies[request.URL.Path], w.before, w.pages[request.URL.Path]
	w.mu.Unlock()
	if before != nil {
		before(request, n)
	}
	if pages != nil {
		page, err := strconv.Atoi(request.URL.Query().Get("page"))
		if err != nil || page < 1 || page > len(pages) {
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"no captured page"}`)), Request: request}, nil
		}
		response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(pages[page-1])), request)
		if err != nil {
			return nil, err
		}
		return response, nil
	}
	if answer == nil {
		if !strings.Contains(request.URL.Path, "/actions/") {
			return w.base.RoundTrip(request)
		}
		return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"unexpected Actions route"}`)), Request: request}, nil
	}
	reply := answer(n)
	if reply.err != nil {
		return nil, reply.err
	}
	data, err := json.Marshal(reply.body)
	if raw, ok := reply.body.([]byte); ok {
		data = raw
		err = nil
	}
	if err != nil {
		return nil, err
	}
	status := reply.status
	if status == 0 {
		status = 200
	}
	header := http.Header{"Content-Type": []string{"application/json"}}
	if reply.next {
		header.Set("Link", `<https://api.github.com/repositories/1146927990/unused?page=999>; rel="next"`)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(data)), Request: request}, nil
}

// actionsRaw is one captured fixture's unchanged HTTP response bytes.
func actionsRaw(t *testing.T, file string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	path := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "github", "testdata", "actions", file+".txt"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("required captured Actions fixture %s is unavailable: %v", file, err)
	}
	return data
}

func actionsCapture(t *testing.T, file string) any {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(actionsRaw(t, file))), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("capture %s is HTTP %d, not a successful source", file, response.StatusCode)
	}
	var body any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func copyActions[T any](t *testing.T, original T) T {
	t.Helper()
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var copy T
	if err := json.Unmarshal(data, &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func objects(value any) []object {
	items := value.([]any)
	out := make([]object, 0, len(items))
	for _, item := range items {
		out = append(out, item.(map[string]any))
	}
	return out
}

type actionsCase struct {
	r                             *rig
	head                          contracts.CIHead
	wire                          *actionsWire
	base                          reads.Answer
	lookup, run, jobs             object
	lookupPath, runPath, jobsPath string
	request                       contracts.CIVerifyRequest
	suite                         int64
	runPages                      int
}

func stuckActions(t *testing.T) *actionsCase {
	t.Helper()
	c := &actionsCase{r: newRig(t, 1000)}
	c.r.clock.Set(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	c.lookup = actionsCapture(t, "lookup-stuck").(map[string]any)
	c.run = actionsCapture(t, "run-stuck").(map[string]any)
	c.jobs = actionsCapture(t, "jobs-stuck").(map[string]any)
	c.head = contracts.CIHead{Owner: "cybermonklabs", Repo: "legion", Number: "9015", SHA: c.run["head_sha"].(string)}
	job := objects(c.jobs["jobs"])[0]
	check := object{"id": job["id"], "name": job["name"], "status": job["status"], "conclusion": job["conclusion"],
		"head_sha": job["head_sha"], "completed_at": job["completed_at"], "started_at": job["started_at"],
		"check_suite": object{"id": c.run["check_suite_id"]}, "app": object{"id": float64(actionsApp)}}
	suite := object{"id": c.run["check_suite_id"], "app": object{"id": float64(actionsApp)}, "head_sha": c.head.SHA,
		"status": "in_progress", "latest_check_runs_count": float64(1), "updated_at": c.run["updated_at"]}
	c.base = reads.Answer{Runs: []object{check}, Suites: []object{suite}}
	c.install()
	return c
}

func (c *actionsCase) install() {
	c.r.t.Helper()
	c.suite = int64(c.run["check_suite_id"].(float64))
	if c.runPages == 0 {
		c.runPages = 1
	}
	root := "/repos/" + c.head.Owner + "/" + c.head.Repo + "/actions/runs"
	c.lookupPath = root
	c.runPath = root + "/" + strconv.FormatInt(int64(c.run["id"].(float64)), 10)
	c.jobsPath = c.runPath + "/attempts/" + strconv.FormatInt(int64(c.run["run_attempt"].(float64)), 10) + "/jobs"
	c.wire = &actionsWire{base: c.r.github.Transport(), counts: map[string]int{}, replies: map[string]func(int) actionsReply{}}
	c.wire.replies[c.lookupPath] = func(int) actionsReply { return actionsReply{body: c.lookup} }
	c.wire.replies[c.runPath] = func(int) actionsReply { return actionsReply{body: c.run} }
	c.wire.replies[c.jobsPath] = func(int) actionsReply { return actionsReply{body: c.jobs} }
	c.setBase()
	c.restart()
}

func (c *actionsCase) restart() {
	c.r.t.Helper()
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations, Clock: c.r.clock, Logger: c.r.slogger()})
	caller, err := reads.NewCaller(reads.CallerConfig{Loop: reads.LoopReads, Call: github.CallRead,
		Grants: func(string) (http.RoundTripper, bool) { return c.wire, true }, Recorder: recorder, Budget: c.r.budget,
		Installations: rigInstallations, APIBase: c.r.github.URL, Clock: c.r.clock, PerSecond: 1000})
	if err != nil {
		c.r.t.Fatal(err)
	}
	c.r.reads, err = reads.New(reads.Config{Open: func() (reads.Writer, error) { return c.r.open() }, GitHub: caller,
		Pulls: c.r.pulls, Budget: c.r.budget, Clock: c.r.clock, Logger: c.r.slogger()})
	if err != nil {
		c.r.t.Fatal(err)
	}
}

func (c *actionsCase) setBase() {
	c.r.github.SetCheckRuns(c.head.Owner, c.head.Repo, c.head.SHA, c.base.Runs...)
	c.r.github.SetCheckSuites(c.head.Owner, c.head.Repo, c.head.SHA, c.base.Suites...)
	c.r.github.SetStatuses(c.head.Owner, c.head.Repo, c.head.SHA, c.base.Statuses...)
}

func (c *actionsCase) state() cistore.State {
	c.r.t.Helper()
	state, ok := c.r.memoRecord(c.head)
	if !ok {
		c.r.t.Fatal("the comparison lost its CI record")
	}
	return state
}

func (c *actionsCase) putState(state cistore.State) {
	c.r.t.Helper()
	data, err := json.Marshal(state)
	if err != nil {
		c.r.t.Fatal(err)
	}
	if _, err := c.r.ci.Put(cistore.Key(c.head.Owner, c.head.Repo, c.head.Number, c.head.SHA), data); err != nil {
		c.r.t.Fatal(err)
	}
}

func (c *actionsCase) ask() contracts.CIVerifyRequest {
	c.r.t.Helper()
	state := c.state()
	value, err := json.Marshal(map[string]any{"kind": "verify", "owner": c.head.Owner, "repo": c.head.Repo, "number": c.head.Number, "sha": c.head.SHA, "generation": state.Generation, "claim_id": state.Claim.ID})
	if err != nil {
		c.r.t.Fatal(err)
	}
	revision, err := c.r.ci.Put(verifyRequestKey(c.head), value)
	if err != nil {
		c.r.t.Fatal(err)
	}
	stream, err := c.r.js.StreamInfo("KV_envoy_ci_state")
	if err != nil {
		c.r.t.Fatal(err)
	}
	want := contracts.CIVerifyRequest{Head: c.head, Revision: revision, Episode: state.Generation, ClaimID: state.Claim.ID, Stream: stream.Created.UnixNano()}
	return testwait.Until(c.r.t, "the exact captured Actions request tuple", func() (contracts.CIVerifyRequest, bool) {
		writer, err := c.r.open()
		if err != nil {
			return contracts.CIVerifyRequest{}, false
		}
		requests, err := writer.VerifyRequests(c.r.ctx)
		if err != nil {
			return contracts.CIVerifyRequest{}, false
		}
		for _, request := range requests {
			if request == want {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
}

func (c *actionsCase) seed() {
	c.r.t.Helper()
	writer, err := c.r.open()
	if err != nil {
		c.r.t.Fatal(err)
	}
	reader := reads.HeadReader{Logger: c.r.slogger()}
	if _, ok := reader.Record(c.r.ctx, writer, c.head, c.base); !ok {
		c.r.t.Fatal("seed the real fold with the first snapshot")
	}
	state := c.state()
	state.Claim = &cistore.SettlementClaim{ID: "actions-claim", Generation: state.Generation, Hash: state.Hash(), Verify: true, ClaimedAt: c.r.clock.Now().UnixMilli()}
	c.putState(state)
	c.request = c.ask()
}

func (c *actionsCase) lines() []map[string]any {
	var lines []map[string]any
	for _, line := range logtest.JSONLines(c.r.t, c.r.logs.String()) {
		if line["msg"] == reads.ActionsAnsweredLine {
			lines = append(lines, line)
		}
	}
	return lines
}

func (c *actionsCase) held() {
	c.r.t.Helper()
	c.r.requireMemoUnanswered(c.request)
	if len(c.lines()) != 0 {
		c.r.t.Fatalf("a held request emitted a successful exception: %v", c.lines())
	}
}

func (c *actionsCase) released() {
	c.r.t.Helper()
	c.r.requireMemoRequestGone(c.head)
	state := c.state()
	if state.VerifiedRev != c.request.Revision || state.VerifiedStream != c.request.Stream {
		c.r.t.Fatalf("release did not record its captured request: %+v, %+v", c.request, state)
	}
}

func (c *actionsCase) requests(total, whole, lookup, run, jobs int) {
	c.r.t.Helper()
	c.wire.mu.Lock()
	defer c.wire.mu.Unlock()
	if len(c.wire.received) != total {
		c.r.t.Errorf("requests=%d, want %d: %+v", len(c.wire.received), total, c.wire.received)
	}
	for path, want := range map[string]int{runPathOf(c.head): whole * c.runPages, suitePathOf(c.head): whole, statusPathOf(c.head): whole, c.lookupPath: lookup, c.runPath: run, c.jobsPath: jobs} {
		if got := c.wire.counts[path]; got != want {
			c.r.t.Errorf("%s requests=%d, want %d", path, got, want)
		}
	}
	for _, request := range c.wire.received {
		if request.Path != c.lookupPath {
			continue
		}
		query, err := url.ParseQuery(request.Query)
		if err != nil || query.Get("check_suite_id") != strconv.FormatInt(c.suite, 10) || query.Get("head_sha") != c.head.SHA || query.Get("per_page") != "100" || query.Get("page") == "" {
			c.r.t.Errorf("lookup lost its filters/page: %+v", request)
		}
	}
}

func TestTheVerifyAnswerWaitsForActionsJobsAndQuietRead(t *testing.T) {
	t.Run("days-old-provider-times-and-structured-log", func(t *testing.T) {
		c := stuckActions(t)
		c.seed()
		at := c.r.clock.Now()
		c.r.reads.Pass(c.r.ctx)
		c.released()
		c.requests(11, 2, 1, 2, 2)
		if !c.r.clock.Now().Equal(at) {
			t.Fatal("old provider times incurred a new local quiet wait")
		}
		lines := c.lines()
		if len(lines) != 1 {
			t.Fatalf("answered-past INFO records=%d, want one", len(lines))
		}
		line := lines[0]
		for key, want := range map[string]any{"level": "INFO", "repository": "cybermonklabs/legion", "pr": "9015", "sha": c.head.SHA, "suite": "129499110207", "run": float64(47899819869), "attempt": float64(1), "newest_change": "2026-12-07T19:38:06Z", "quiet_interval": "2m0s", "request": float64(c.request.Revision), "stream": float64(c.request.Stream), "episode": float64(c.request.Episode), "claim_id": c.request.ClaimID} {
			if line[key] != want {
				t.Errorf("INFO %s=%v, want %v: %v", key, line[key], want, line)
			}
		}
	})
	for _, status := range []string{"queued", "waiting", "requested", "pending", "unknown", ""} {
		t.Run("workflow-"+status, func(t *testing.T) {
			c := stuckActions(t)
			c.run["status"] = status
			c.seed()
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.requests(5, 1, 1, 1, 0)
		})
	}
	for _, status := range []string{"queued", "waiting", "requested", "pending", "in_progress", "unknown"} {
		t.Run("job-"+status, func(t *testing.T) {
			c := stuckActions(t)
			objects(c.jobs["jobs"])[0]["status"] = status
			c.seed()
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.requests(6, 1, 1, 1, 1)
		})
	}
	t.Run("unconcluded-suite-check", func(t *testing.T) {
		c := stuckActions(t)
		c.seed()
		c.base.Runs[0]["status"] = "in_progress"
		c.setBase()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(3, 1, 0, 0, 0)
	})
	t.Run("unreadable-job-completion", func(t *testing.T) {
		c := stuckActions(t)
		objects(c.jobs["jobs"])[0]["completed_at"] = "not-a-provider-time"
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(6, 1, 1, 1, 1)
	})
	for _, second := range []bool{false, true} {
		t.Run(fmt.Sprintf("incomplete-status-list-second-%t", second), func(t *testing.T) {
			c := stuckActions(t)
			c.seed()
			if second {
				c.wire.before = func(req *http.Request, n int) {
					if req.URL.Path == statusPathOf(c.head) && n == 2 {
						c.r.github.AnswerStatus(statusPathOf(c.head), 403)
					}
				}
			} else {
				c.r.github.AnswerStatus(statusPathOf(c.head), 403)
			}
			c.r.reads.Pass(c.r.ctx)
			c.held()
			if second {
				c.requests(9, 2, 1, 1, 1)
			} else {
				c.requests(3, 1, 0, 0, 0)
			}
		})
	}
	t.Run("suite-completes-normally-during-comparison", func(t *testing.T) {
		c := stuckActions(t)
		c.seed()
		c.wire.before = func(req *http.Request, n int) {
			if req.URL.Path == suitePathOf(c.head) && n == 2 {
				c.base.Suites[0]["status"] = "completed"
				c.base.Suites[0]["conclusion"] = "success"
				c.setBase()
			}
		}
		c.r.reads.Pass(c.r.ctx)
		c.released()
		if len(c.lines()) != 0 {
			t.Fatal("normal suite completion was logged as an answered-past exception")
		}
		c.requests(9, 2, 1, 1, 1)
	})
	for _, change := range []string{"suite-disappears", "suite-count-becomes-zero"} {
		t.Run(change+"-during-comparison", func(t *testing.T) {
			c := stuckActions(t)
			c.seed()
			c.wire.before = func(req *http.Request, n int) {
				if req.URL.Path != suitePathOf(c.head) || n != 2 {
					return
				}
				if change == "suite-disappears" {
					c.base.Suites = nil
				} else {
					c.base.Suites[0]["latest_check_runs_count"] = float64(0)
				}
				c.setBase()
			}
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.requests(9, 2, 1, 1, 1)
		})
	}
	for _, source := range []string{"suite", "check", "job"} {
		t.Run("missing-provider-time-"+source, func(t *testing.T) {
			c := stuckActions(t)
			c.seed()
			want, lookup, run, jobs := 3, 0, 0, 0
			switch source {
			case "suite":
				delete(c.base.Suites[0], "updated_at")
			case "check":
				delete(c.base.Runs[0], "completed_at")
			case "job":
				delete(objects(c.jobs["jobs"])[0], "completed_at")
				want, lookup, run, jobs = 6, 1, 1, 1
			}
			c.setBase()
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.requests(want, 1, lookup, run, jobs)
		})
	}
	for _, source := range []string{"job", "check"} {
		name := "newest-job-time"
		if source == "check" {
			name = "newest-check-run-time"
		}
		t.Run(name, func(t *testing.T) {
			c := stuckActions(t)
			now := c.r.clock.Now()
			if source == "job" {
				objects(c.jobs["jobs"])[0]["completed_at"] = now.Format(time.RFC3339)
			} else {
				c.base.Runs[0]["completed_at"] = now.Format(time.RFC3339)
			}
			c.setBase()
			c.seed()
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.r.clock.Set(now.Add(time.Minute))
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.r.clock.Set(now.Add(2*time.Minute - time.Nanosecond))
			c.r.reads.Pass(c.r.ctx)
			c.held()
			c.r.clock.Set(now.Add(2 * time.Minute))
			c.r.reads.Pass(c.r.ctx)
			c.released()
			c.requests(23, 4, 3, 4, 4)
		})
	}
	t.Run("future-provider-time", func(t *testing.T) {
		c := stuckActions(t)
		objects(c.jobs["jobs"])[0]["completed_at"] = c.r.clock.Now().Add(time.Hour).Format(time.RFC3339)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(6, 1, 1, 1, 1)
	})
	t.Run("empty-in-progress-jobs", func(t *testing.T) {
		c := stuckActions(t)
		c.jobs["jobs"] = []any{}
		c.jobs["total_count"] = float64(0)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.r.clock.Advance(10 * time.Minute)
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(12, 2, 2, 2, 2)
	})
	t.Run("completed-run-became-in-progress-with-empty-jobs", func(t *testing.T) {
		c := stuckActions(t)
		c.run["status"] = "completed"
		c.jobs["jobs"], c.jobs["total_count"] = []any{}, float64(0)
		final := copyActions(t, c.run)
		final["status"] = "in_progress"
		c.wire.replies[c.runPath] = func(n int) actionsReply {
			if n == 1 {
				return actionsReply{body: c.run}
			}
			return actionsReply{body: final}
		}
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(11, 2, 1, 2, 2)
	})
	t.Run("dependent-job-during-quiet", func(t *testing.T) {
		c := stuckActions(t)
		now := c.r.clock.Now()
		objects(c.jobs["jobs"])[0]["completed_at"] = now.Format(time.RFC3339)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		added := copyActions(t, objects(c.jobs["jobs"])[0])
		added["id"] = float64(999)
		added["status"] = "queued"
		c.jobs["jobs"] = append(c.jobs["jobs"].([]any), added)
		c.jobs["total_count"] = float64(2)
		c.r.clock.Set(now.Add(2 * time.Minute))
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(12, 2, 2, 2, 2)
	})
	t.Run("dependent-job-on-second-read", func(t *testing.T) {
		c := stuckActions(t)
		first := copyActions(t, c.jobs)
		second := copyActions(t, c.jobs)
		added := copyActions(t, objects(second["jobs"])[0])
		added["id"] = float64(999)
		second["jobs"] = append(second["jobs"].([]any), added)
		second["total_count"] = float64(2)
		c.wire.replies[c.jobsPath] = func(n int) actionsReply {
			if n == 1 {
				return actionsReply{body: first}
			}
			return actionsReply{body: second}
		}
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(11, 2, 1, 2, 2)
	})
	t.Run("dependent-check-on-second-read", func(t *testing.T) {
		c := stuckActions(t)
		c.seed()
		c.wire.before = func(req *http.Request, n int) {
			if req.URL.Path == runPathOf(c.head) && n == 2 {
				added := copyActions(t, c.base.Runs[0])
				added["id"] = float64(999)
				c.base.Runs = append(c.base.Runs, added)
				c.setBase()
			}
		}
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(9, 2, 1, 1, 1)
	})
	t.Run("changed-attempt-after-comparison-jobs", func(t *testing.T) {
		c := stuckActions(t)
		second := copyActions(t, c.run)
		second["run_attempt"] = float64(2)
		c.wire.replies[c.runPath] = func(n int) actionsReply {
			if n == 1 {
				return actionsReply{body: c.run}
			}
			return actionsReply{body: second}
		}
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(11, 2, 1, 2, 2)
		got := c.wire.received
		if got[len(got)-2].Path != c.jobsPath || got[len(got)-1].Path != c.runPath {
			t.Fatalf("final attempt confirmation did not follow jobs: %+v", got)
		}
	})
	t.Run("restart-discards-unfinished-comparison", func(t *testing.T) {
		c := stuckActions(t)
		c.seed()
		ctx, cancel := context.WithCancel(c.r.ctx)
		c.wire.before = func(req *http.Request, n int) {
			if req.URL.Path == runPathOf(c.head) && n == 2 {
				cancel()
			}
		}
		c.r.reads.Pass(ctx)
		c.held()
		c.wire.before = nil
		c.restart()
		c.r.reads.Pass(c.r.ctx)
		c.released()
		if c.wire.counts[c.lookupPath] != 2 || c.wire.counts[c.jobsPath] != 3 {
			t.Fatalf("restart reused an unfinished comparison: %+v", c.wire.counts)
		}
	})
	for _, where := range []string{"lookup", "run", "jobs"} {
		for _, field := range []string{"repository", "suite", "head", "run", "attempt"} {
			t.Run("identity-"+where+"-"+field, func(t *testing.T) {
				c := stuckActions(t)
				c.seed()
				target := c.run
				want, run, jobs := 5, 1, 0
				if where == "lookup" {
					target = objects(c.lookup["workflow_runs"])[0]
					want, run = 4, 0
				}
				if where == "jobs" {
					target = objects(c.jobs["jobs"])[0]
					want, jobs = 6, 1
				}
				switch field {
				case "repository":
					if where == "jobs" {
						target["run_url"] = "https://api.github.com/repos/other/repo/actions/runs/47899819869"
					} else {
						target["repository"].(map[string]any)["full_name"] = "other/repo"
					}
				case "suite":
					if where == "jobs" {
						target["run_id"] = float64(1)
					} else {
						target["check_suite_id"] = float64(1)
					}
				case "head":
					target["head_sha"] = "wrong"
				case "run":
					if where == "jobs" {
						target["run_id"] = float64(1)
					} else if where == "lookup" {
						target["id"] = float64(0)
					} else {
						target["id"] = float64(1)
					}
				case "attempt":
					target["run_attempt"] = float64(0)
				}
				c.r.reads.Pass(c.r.ctx)
				c.held()
				c.requests(want, 1, 1, run, jobs)
			})
		}
	}
	for _, where := range []string{"lookup", "jobs"} {
		for _, fault := range []string{"missing-wrapper", "missing-total", "null-wrapper", "wrong-total", "malformed-json", "duplicate-id"} {
			t.Run(where+"-"+fault, func(t *testing.T) {
				c := stuckActions(t)
				c.seed()
				target, field, path := c.lookup, "workflow_runs", c.lookupPath
				want, run, jobs := 4, 0, 0
				if where == "jobs" {
					target, field, path = c.jobs, "jobs", c.jobsPath
					want, run, jobs = 6, 1, 1
				}
				switch fault {
				case "missing-wrapper":
					delete(target, field)
				case "missing-total":
					delete(target, "total_count")
				case "null-wrapper":
					target[field] = nil
				case "wrong-total":
					target["total_count"] = float64(2)
				case "malformed-json":
					c.wire.replies[path] = func(int) actionsReply { return actionsReply{body: []byte("{")} }
				case "duplicate-id":
					target[field] = append(target[field].([]any), copyActions(t, objects(target[field])[0]))
					target["total_count"] = float64(2)
				}
				c.r.reads.Pass(c.r.ctx)
				c.held()
				c.requests(want, 1, 1, run, jobs)
			})
		}
	}
	// Synthetic: run-stuck with status changed to "completed" (identified and final run), and
	// jobs-stuck with its "jobs" key removed and total_count changed to 0. The provider times
	// stay days old, as in the positive row, so the jobs wrapper check is the only guard: a
	// completed run may have zero jobs, and total_count 0 agrees with zero objects received.
	t.Run("jobs-missing-wrapper-completed-run-zero-total", func(t *testing.T) {
		c := stuckActions(t)
		c.run["status"] = "completed"
		delete(c.jobs, "jobs")
		c.jobs["total_count"] = float64(0)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		// One whole read (three GETs), the lookup, the identified run and one jobs page, then hold.
		c.requests(6, 1, 1, 1, 1)
	})
	t.Run("absent-lookup", func(t *testing.T) {
		c := stuckActions(t)
		c.lookup["workflow_runs"] = []any{}
		c.lookup["total_count"] = float64(0)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(4, 1, 1, 0, 0)
	})
	t.Run("search-cap", func(t *testing.T) {
		c := stuckActions(t)
		c.lookup["total_count"] = float64(1000)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(4, 1, 1, 0, 0)
	})
	t.Run("filtered-lookup-every-page", func(t *testing.T) {
		c := stuckActions(t)
		empty := copyActions(t, c.lookup)
		empty["workflow_runs"] = []any{}
		c.wire.replies[c.lookupPath] = func(n int) actionsReply {
			if n == 1 {
				return actionsReply{body: empty, next: true}
			}
			return actionsReply{body: c.lookup}
		}
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.released()
		c.requests(12, 2, 2, 2, 2)
	})
	t.Run("lookup-100-page-bound", func(t *testing.T) {
		c := stuckActions(t)
		empty := copyActions(t, c.lookup)
		empty["workflow_runs"] = []any{}
		c.wire.replies[c.lookupPath] = func(int) actionsReply { return actionsReply{body: empty, next: true} }
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(103, 1, 100, 0, 0)
	})
	t.Run("jobs-100-page-bound", func(t *testing.T) {
		c := stuckActions(t)
		empty := copyActions(t, c.jobs)
		empty["jobs"] = []any{}
		c.wire.replies[c.jobsPath] = func(int) actionsReply { return actionsReply{body: empty, next: true} }
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(105, 1, 1, 1, 100)
	})
	for _, where := range []string{"lookup", "run", "jobs"} {
		for _, status := range []int{403, 404, 410} {
			t.Run(fmt.Sprintf("%s-%d", where, status), func(t *testing.T) {
				c := stuckActions(t)
				path := c.lookupPath
				want, run, jobs := 4, 0, 0
				if where == "run" {
					path, want, run = c.runPath, 5, 1
				}
				if where == "jobs" {
					path, want, run, jobs = c.jobsPath, 6, 1, 1
				}
				c.wire.replies[path] = func(int) actionsReply { return actionsReply{status: status, body: object{"message": "refused"}} }
				c.seed()
				c.r.reads.Pass(c.r.ctx)
				c.held()
				c.requests(want, 1, 1, run, jobs)
			})
		}
	}
	t.Run("cancelled-jobs-get", func(t *testing.T) {
		c := stuckActions(t)
		c.wire.replies[c.jobsPath] = func(int) actionsReply { return actionsReply{err: context.Canceled} }
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(6, 1, 1, 1, 1)
	})
	t.Run("malformed-identified-run", func(t *testing.T) {
		c := stuckActions(t)
		c.wire.replies[c.runPath] = func(int) actionsReply { return actionsReply{body: []byte("{")} }
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(5, 1, 1, 1, 0)
	})
	for _, obsolete := range []bool{false, true} {
		t.Run(fmt.Sprintf("jobs-403-repair-c-obsolete-%t", obsolete), func(t *testing.T) {
			c := stuckActions(t)
			c.seed()
			c.r.pulls.Delivered(c.head.Owner, c.head.Repo, reads.Pull{Number: c.head.Number, Open: true, SHA: c.head.SHA})
			state := "open"
			if obsolete {
				state = "closed"
			}
			number, _ := strconv.ParseInt(c.head.Number, 10, 64)
			c.r.github.SetPull(c.head.Owner, c.head.Repo, number, state, c.head.SHA)
			c.wire.replies[c.jobsPath] = func(int) actionsReply { return actionsReply{status: 403, body: object{"message": "Actions forbidden"}} }
			c.r.reads.Pass(c.r.ctx)
			if obsolete {
				c.r.requireMemoRequestGone(c.head)
				after := c.state()
				if after.Claim != nil || after.VerifyStopped == "" || after.VerifiedRev != 0 {
					t.Fatalf("Actions failure bypassed the fenced retirement: %+v", after)
				}
			} else {
				c.held()
			}
			c.requests(7, 1, 1, 1, 1)
			c.r.clock.Advance(time.Minute)
			c.r.reads.Pass(c.r.ctx)
			pullPath := "/repos/" + c.head.Owner + "/" + c.head.Repo + "/pulls/" + c.head.Number
			if got := c.wire.counts[pullPath]; got != 1 {
				t.Fatalf("failed Actions read reset the currentness memo: pulls=%d", got)
			}
			retired := 0
			for _, line := range logtest.JSONLines(t, c.r.logs.String()) {
				if line["msg"] == reads.RetiredLine {
					retired++
				}
			}
			want := 0
			if obsolete {
				want = 1
			}
			if retired != want {
				t.Fatalf("retirements=%d, want %d", retired, want)
			}
		})
	}
	t.Run("real-two-page-jobs-and-earlier-skipped-completion", func(t *testing.T) {
		c := twoPageActions(t, false)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.released()
		c.requests(13, 2, 1, 2, 4)
	})
	t.Run("unconcluded-job-on-real-page-two", func(t *testing.T) {
		c := twoPageActions(t, true)
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.held()
		c.requests(7, 1, 1, 1, 2)
	})
	t.Run("current-attempt-above-one", currentAttemptAboveOne)
	t.Run("comparison-pre-read-fences", comparisonPreReadFences)
}

// This synthetic run/lookup copies run-stuck, changing id/head/check-suite consistently to
// the identity selected from jobs-page1. Jobs pages themselves remain the real 116 jobs,
// except the separately labelled final-job change in jobs-page2-unconcluded.
func twoPageActions(t *testing.T, unconcluded bool) *actionsCase {
	c := stuckActions(t)
	first := actionsCapture(t, "jobs-page1").(map[string]any)
	file := "jobs-page2"
	if unconcluded {
		file += "-unconcluded"
	}
	second := actionsCapture(t, file).(map[string]any)
	job := objects(first["jobs"])[0]
	c.head.SHA = job["head_sha"].(string)
	c.run["id"] = job["run_id"]
	c.run["head_sha"] = c.head.SHA
	c.lookup["workflow_runs"] = []any{copyActions(t, c.run)}
	c.base.Suites[0]["head_sha"] = c.head.SHA
	c.base.Runs[0]["head_sha"] = c.head.SHA
	c.jobs = first
	c.install()
	c.wire.replies[c.jobsPath] = func(n int) actionsReply {
		if n%2 == 1 {
			return actionsReply{body: first, next: true}
		}
		return actionsReply{body: second}
	}
	// The reply follows the call count, so each call's page is checked here: every jobs pass asks
	// page 1 and then page 2, and a pass that asks one page twice or skips one fails.
	c.wire.before = func(request *http.Request, n int) {
		if request.URL.Path != c.jobsPath {
			return
		}
		if want, got := strconv.Itoa(2-n%2), request.URL.Query().Get("page"); got != want {
			t.Errorf("jobs request %d asked page %q, want page %s", n, got, want)
		}
	}
	return c
}

// The real later attempt: run 48815745766, attempt 2. Its 136 jobs were captured at
// per_page=10 on 14 unchanged pages, served by page number to the processor's per_page=100
// requests. The head has 281 check runs (three fake pages of 100), 11 suites and no status.
const (
	laterAttemptJobPages   = 14
	laterAttemptCheckPages = 3
)

func currentAttemptAboveOne(t *testing.T) {
	c := stuckActions(t)
	c.run = actionsCapture(t, "run-rerun-in-progress").(map[string]any)
	c.lookup = actionsCapture(t, "lookup-rerun").(map[string]any)
	c.head.SHA = c.run["head_sha"].(string)
	var runs []object
	for page := 1; page <= laterAttemptCheckPages; page++ {
		runs = append(runs, objects(actionsCapture(t, fmt.Sprintf("check-runs-rerun-%d", page)).(map[string]any)["check_runs"])...)
	}
	c.base = reads.Answer{Runs: runs, Suites: objects(actionsCapture(t, "check-suites-rerun-in-progress").(map[string]any)["check_suites"]), Statuses: objects(actionsCapture(t, "statuses-rerun-1"))}
	c.jobs = actionsCapture(t, "jobs-rerun-1").(map[string]any)
	c.runPages = laterAttemptCheckPages
	c.install()
	jobPages := make([][]byte, laterAttemptJobPages)
	for page := range jobPages {
		jobPages[page] = actionsRaw(t, fmt.Sprintf("jobs-rerun-%d", page+1))
	}
	c.wire.pages = map[string][][]byte{c.jobsPath: jobPages}
	c.r.github.SetPageSize(100)
	c.seed()
	c.r.reads.Pass(c.r.ctx)
	c.released()
	// Two whole reads, one lookup, two run reads and two complete jobs passes.
	c.requests(2*(laterAttemptCheckPages+2)+1+2+2*laterAttemptJobPages, 2, 1, 2, 2*laterAttemptJobPages)
	if !strings.Contains(c.jobsPath, "/attempts/2/jobs") {
		t.Fatalf("later-attempt fixture was not attempt 2: %s", c.jobsPath)
	}
	for _, request := range c.wire.received {
		if strings.Contains(request.Path, "/actions/") && request.Path != c.lookupPath && request.Path != c.runPath && request.Path != c.jobsPath {
			t.Fatalf("release used an unpinned/latest jobs route: %+v", request)
		}
	}
}

func comparisonPreReadFences(t *testing.T) {
	for _, variant := range []string{"revision-only", "claim-id-only", "generation-only", "stream-only"} {
		t.Run(variant, func(t *testing.T) {
			c := stuckActions(t)
			c.seed()
			old := c.request
			before := c.state()
			var replacement contracts.CIVerifyRequest
			c.wire.before = func(req *http.Request, n int) {
				if req.URL.Path != c.runPath || n != 2 {
					return
				}
				state := c.state()
				switch variant {
				case "revision-only":
					replacement = c.ask()
				case "claim-id-only":
					state.Claim.ID = "replacement-claim"
					c.putState(state)
				case "generation-only":
					state.Generation++
					state.Claim.Generation = state.Generation
					c.putState(state)
				case "stream-only":
					c.r.recreateMemoBucket()
					c.putState(state)
					for seq := uint64(2); seq < old.Revision; seq++ {
						if _, err := c.r.ci.Put("pad."+strconv.FormatUint(seq, 10), []byte("{}")); err != nil {
							t.Fatal(err)
						}
					}
					replacement = c.ask()
					if replacement.Revision != old.Revision || replacement.Stream == old.Stream {
						t.Fatalf("stream-only control changed other request identities: old %+v new %+v", old, replacement)
					}
				}
			}
			c.r.reads.Pass(c.r.ctx)
			after := c.state()
			if variant == "revision-only" {
				if replacement.Revision <= old.Revision || after.VerifiedRev > old.Revision {
					t.Fatalf("old comparison verified replacement revision: old %+v replacement %+v state %+v", old, replacement, after)
				}
				for _, line := range c.lines() {
					if line["request"] != float64(old.Revision) {
						t.Fatalf("old comparison logged replacement revision: %v", line)
					}
				}
			} else {
				if after.VerifiedRev != before.VerifiedRev || after.VerifiedStream != before.VerifiedStream || len(c.lines()) != 0 {
					t.Fatalf("%s comparison changed verification or logged success: before %+v after %+v logs %v", variant, before, after, c.lines())
				}
			}
			entry, err := c.r.ci.Get(verifyRequestKey(c.head))
			wantRevision := old.Revision
			if variant == "revision-only" {
				wantRevision = replacement.Revision
			}
			if err != nil || entry.Revision() != wantRevision {
				t.Fatalf("%s old comparison deleted/replaced the current request: entry %v err %v", variant, entry, err)
			}
			c.wire.before = nil
			c.request = c.ask()
			c.restart()
			c.r.reads.Pass(c.r.ctx)
			c.released()
		})
	}
}

func TestActionsExceptionKeepsTheExistingSuiteEntryConditionAndIdentity(t *testing.T) {
	for _, row := range []struct {
		name    string
		change  func(*actionsCase)
		release bool
		gets    int
	}{
		{"positive-actions-id", func(*actionsCase) {}, true, 11},
		{"zero-count", func(c *actionsCase) { c.base.Suites[0]["latest_check_runs_count"] = float64(0) }, true, 3},
		{"empty-status", func(c *actionsCase) { c.base.Suites[0]["status"] = "" }, true, 3},
		{"completed-suite", func(c *actionsCase) {
			c.base.Suites[0]["status"] = "completed"
			c.base.Suites[0]["conclusion"] = "success"
		}, true, 3},
		{"another-id-with-actions-name", func(c *actionsCase) { c.base.Suites[0]["app"] = object{"id": float64(98765), "name": "GitHub Actions"} }, false, 3},
		{"missing-app", func(c *actionsCase) { delete(c.base.Suites[0], "app") }, false, 3},
		{"missing-app-id", func(c *actionsCase) { c.base.Suites[0]["app"] = object{"name": "GitHub Actions"} }, false, 3},
		{"other-app-hold-needs-no-actions-probe", func(c *actionsCase) {
			other := copyActions(c.r.t, c.base.Suites[0])
			other["id"] = float64(77)
			other["app"] = object{"id": float64(98765)}
			c.base.Suites = append(c.base.Suites, other)
		}, false, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := stuckActions(t)
			row.change(c)
			c.setBase()
			c.seed()
			c.r.reads.Pass(c.r.ctx)
			if row.release {
				c.released()
			} else {
				c.held()
			}
			if row.gets == 3 {
				c.requests(3, 1, 0, 0, 0)
			} else {
				c.requests(11, 2, 1, 2, 2)
			}
		})
	}
	t.Run("action-required-without-pull-request-keeps-approval-wait", func(t *testing.T) {
		c := stuckActions(t)
		c.base.Runs[0]["conclusion"] = "action_required"
		c.base.Runs[0]["pull_requests"] = []any{}
		c.base.Suites[0]["status"] = "completed"
		c.base.Suites[0]["conclusion"] = "action_required"
		c.base.Suites[0]["pull_requests"] = []any{}
		c.setBase()
		c.seed()
		c.r.reads.Pass(c.r.ctx)
		c.released()
		state := c.state()
		suite := state.Suites["129499110207"]
		if suite.Status != "waiting" || suite.Conclusion != "action_required" || !suite.NoPullRequest {
			t.Fatalf("normal action_required/no-PR approval guard was bypassed: %+v", state)
		}
		c.requests(3, 1, 0, 0, 0)
	})
}

func TestQuietActionsHoldBlocksNeitherOrdinaryReadsNorOtherHeads(t *testing.T) {
	c := stuckActions(t)
	c.seed()
	now := c.r.clock.Now()
	objects(c.jobs["jobs"])[0]["completed_at"] = now.Format(time.RFC3339)
	// Seven open heads and the reserved closed head fill the existing eight-head pool.
	for i := 1; i < reads.MaxReads; i++ {
		head := c.head
		head.Number = strconv.Itoa(10000 + i)
		state := c.state()
		state.Number = head.Number
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.r.ci.Put(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), data); err != nil {
			t.Fatal(err)
		}
		value, _ := json.Marshal(map[string]any{"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": state.Generation, "claim_id": state.Claim.ID})
		if _, err := c.r.ci.Put(verifyRequestKey(head), value); err != nil {
			t.Fatal(err)
		}
		c.r.pulls.Delivered(head.Owner, head.Repo, reads.Pull{Number: head.Number, Open: i != reads.MaxReads-1, SHA: head.SHA})
	}
	ordinary := c.r.writeRead(c.head)
	other := rigHead("other", 99)
	c.r.writeVerify(other)
	c.r.awaitListed(c.head, other)
	// All eight first jobs reads must overlap. No new production pool or sleep is introduced.
	entered := make(chan struct{}, reads.MaxReads)
	released := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(released) }) })
	c.wire.before = func(req *http.Request, n int) {
		if req.URL.Path == c.jobsPath {
			entered <- struct{}{}
			select {
			case <-released:
			case <-req.Context().Done():
			}
		}
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.r.reads.Pass(c.r.ctx) }()
	for range reads.MaxReads {
		testwait.Receive(t, "all existing answer workers reaching their Actions probe", entered)
	}
	once.Do(func() { close(released) })
	testwait.Receive(t, "quiet-held verifies returning their answer workers", ended)
	if c.r.readPending(c.head) || c.r.verifyPending(other) {
		t.Fatalf("quiet holds blocked ordinary revision %d or another eligible head", ordinary)
	}
	if !c.r.clock.Now().Equal(now) {
		t.Fatal("ordinary/other-head answer waited for provider quiet")
	}
	if len(c.lines()) != 0 {
		t.Fatal("quiet-held verifies logged successful exceptions")
	}
	if c.wire.counts[runPathOf(c.head)] != reads.MaxReads+1 {
		t.Fatalf("ordinary read gained an Actions dependency or was not read: %+v", c.wire.counts)
	}
	if c.wire.counts[c.jobsPath] != reads.MaxReads {
		t.Fatalf("ordinary read acquired an Actions jobs dependency: %+v", c.wire.counts)
	}
}
