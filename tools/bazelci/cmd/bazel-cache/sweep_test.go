package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The sweep's harness: the fake GitHub API of the upload's harness, with the upload workflow's
// runs, from GitHub's own answer for a list of a workflow's runs (testdata/github/
// workflow-runs-cancelled.json), its dispatch, and the dispatched runs' lives.

// uploadSpec is one run of the upload workflow, for the source run's attempt it names.
type uploadSpec struct {
	source     int64
	attempt    int
	status     string
	conclusion string
	branch     string
	created    time.Time
}

// addUpload adds a run of cache-upload.yaml titled for its source.
func (g *githubFake) addUpload(spec uploadSpec) int64 {
	t := g.t
	t.Helper()
	runs := jsonFile(t, "github", "workflow-runs-cancelled.json")["workflow_runs"].([]any)
	run := clone(t, runs[0].(map[string]any))
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.addUploadLocked(run, spec, "workflow_run")
}

// addUploadLocked fills a run of the upload workflow; the caller holds g.mu.
func (g *githubFake) addUploadLocked(run map[string]any, spec uploadSpec, event string) int64 {
	g.nextID++
	id := 50000000000 + g.nextID
	branch := spec.branch
	if branch == "" {
		branch = "main"
	}
	run["id"] = float64(id)
	run["name"] = "Cache upload"
	run["path"] = ".github/workflows/cache-upload.yaml"
	run["display_title"] = fmt.Sprintf("cache upload of run %d attempt %d", spec.source, spec.attempt)
	run["event"] = event
	run["head_branch"] = branch
	run["status"] = spec.status
	run["conclusion"] = nil
	if spec.conclusion != "" {
		run["conclusion"] = spec.conclusion
	}
	run["run_attempt"] = float64(1)
	run["created_at"] = stamp(spec.created)
	run["run_started_at"] = stamp(spec.created)
	run["updated_at"] = stamp(spec.created.Add(time.Minute))
	g.uploads = append(g.uploads, run)
	g.runs[id] = run
	return id
}

// addMember adds an artifact of the run that the sweep lists and never downloads.
func (g *githubFake) addMember(run int64, name string, created time.Time, expired bool) {
	g.t.Helper()
	g.addArchive(run, name, created, nil)
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.artifacts[run]
	list[len(list)-1]["expired"] = expired
}

// serveDispatch answers a dispatch of the upload workflow as GitHub does (204, no body) and starts
// the run it asks for.
func (g *githubFake) serveDispatch(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	g.dispatches = append(g.dispatches, string(body))
	var d struct {
		Ref    string            `json:"ref"`
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal(body, &d); err != nil || d.Ref == "" {
		g.t.Errorf("the dispatch's body %s is no dispatch: %v", body, err)
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	source, _ := strconv.ParseInt(d.Inputs["run_id"], 10, 64)
	attempt, _ := strconv.Atoi(d.Inputs["attempt"])
	runs := jsonFile(g.t, "github", "workflow-runs-cancelled.json")["workflow_runs"].([]any)
	id := g.addUploadLocked(clone(g.t, runs[0].(map[string]any)), uploadSpec{source: source, attempt: attempt, status: "queued", branch: d.Ref, created: time.Now()}, "workflow_dispatch")
	polls, conclusion := 1, "success"
	if g.outcome != nil {
		polls, conclusion = g.outcome(d.Inputs["run_id"], d.Inputs["attempt"])
	}
	g.ending[id] = uploadEnd{polls: polls, conclusion: conclusion}
	w.WriteHeader(http.StatusNoContent)
}

// advance moves a dispatched upload run on by one read of it; the caller holds g.mu.
func (g *githubFake) advance(id int64, run map[string]any) {
	end, ok := g.ending[id]
	if !ok {
		return
	}
	g.polls[id]++
	switch {
	case end.polls >= 0 && g.polls[id] > end.polls:
		run["status"] = "completed"
		run["conclusion"] = end.conclusion
		run["updated_at"] = stamp(time.Now())
	case g.polls[id] > 0:
		run["status"] = "in_progress"
	}
}

// serveUploadRuns answers a list of the upload workflow's runs with GitHub's filters: status (a
// status or a conclusion), created (>=time), event and branch.
func (g *githubFake) serveUploadRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since time.Time
	if c := q.Get("created"); c != "" {
		v, ok := strings.CutPrefix(c, ">=")
		parsed, err := time.Parse(time.RFC3339, v)
		if !ok || err != nil {
			g.t.Errorf("the list's created %q is no >=time", c)
		}
		since = parsed
	}
	var match []map[string]any
	for _, run := range g.uploads {
		created, _ := time.Parse(time.RFC3339, run["created_at"].(string))
		status := q.Get("status")
		switch {
		case created.Before(since):
		case q.Get("event") != "" && run["event"] != q.Get("event"):
		case q.Get("branch") != "" && run["head_branch"] != q.Get("branch"):
		case status != "" && run["status"] != status && run["conclusion"] != status:
		default:
			match = append(match, run)
		}
	}
	sort.Slice(match, func(i, j int) bool { return match[i]["id"].(float64) > match[j]["id"].(float64) })
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("per_page"))
	if page < 1 || size < 1 {
		g.t.Errorf("the run list %s names no page", r.URL.RequestURI())
		page, size = 1, 100
	}
	from, to := min((page-1)*size, len(match)), min(page*size, len(match))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(match), "workflow_runs": append([]map[string]any{}, match[from:to]...)})
}

// Dispatches answers each dispatch body the sweep sent.
func (g *githubFake) Dispatches() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.dispatches...)
}

// dispatched answers the run and attempt of each dispatch, sorted.
func (g *githubFake) dispatched(t *testing.T) []string {
	t.Helper()
	var got []string
	for _, body := range g.Dispatches() {
		var d struct {
			Inputs map[string]string `json:"inputs"`
		}
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatal(err)
		}
		got = append(got, d.Inputs["run_id"]+"/"+d.Inputs["attempt"])
	}
	sort.Strings(got)
	return got
}

// sweep runs bazel-cache sweep against the harness's GitHub with its short waits.
func (h *harness) sweep(extra ...string) result {
	h.t.Helper()
	args := append([]string{"sweep", "--repository", testRepo, "--github-api", h.gh.srv.URL, "--limit", "20s", "--poll", "10ms"}, extra...)
	var out bytes.Buffer
	status := execute(context.Background(), args, &out, &out)
	h.t.Logf("bazel-cache %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}
}

// source adds a run of ci.yaml that a failed upload names, with its attempt's results and cache
// artifacts: unexpired unless said.
func (h *harness) source(run int64, attempt int, results, cache string) {
	h.t.Helper()
	created := time.Now().Add(-2 * time.Hour)
	suffix := fmt.Sprintf("shard-x64-0-ci-0000-%d", attempt)
	for _, m := range []struct{ prefix, state string }{{resultsPrefix, results}, {cachePrefix, cache}} {
		if m.state != "" {
			h.gh.addMember(run, m.prefix+suffix, created, m.state == "expired")
		}
	}
}

// Every failed, cancelled, timed-out and startup-failed upload of the last 90 days whose source
// attempt keeps its results is brought again, once for each source.
func TestSweepFindsFailedUploadsWithArtifacts(t *testing.T) {
	h := newHarness(t)
	ago := time.Now().Add(-time.Hour)
	for i, conclusion := range []string{"failure", "cancelled", "timed_out", "startup_failure"} {
		source := int64(601 + i)
		h.source(source, 1, "unexpired", "unexpired")
		h.gh.addUpload(uploadSpec{source: source, attempt: 1, status: "completed", conclusion: conclusion, created: ago})
	}
	h.gh.addUpload(uploadSpec{source: 601, attempt: 1, status: "completed", conclusion: "failure", created: ago.Add(10 * time.Minute)})
	h.sweep().require(t, 0, "brought 4 uploads to the bucket")
	if got, want := h.gh.dispatched(t), []string{"601/1", "602/1", "603/1", "604/1"}; !slices.Equal(got, want) {
		t.Errorf("the sweep dispatched %v, want %v", got, want)
	}
}

// A source whose upload succeeded after its failure, or has an upload still running, is left; so
// is one whose results artifacts expired, a failed upload of another branch's copy and one older
// than 90 days. A success before the failure recovers nothing.
func TestSweepSkipsRecoveredAndExpiredUploads(t *testing.T) {
	h := newHarness(t)
	ago := time.Now().Add(-3 * time.Hour)
	for source := int64(611); source <= 616; source++ {
		h.source(source, 1, "unexpired", "unexpired")
	}
	h.gh.addUpload(uploadSpec{source: 611, attempt: 1, status: "completed", conclusion: "failure", created: ago})
	h.gh.addUpload(uploadSpec{source: 611, attempt: 1, status: "completed", conclusion: "success", created: ago.Add(10 * time.Minute)})
	h.gh.addUpload(uploadSpec{source: 612, attempt: 1, status: "completed", conclusion: "cancelled", created: ago})
	h.gh.addUpload(uploadSpec{source: 612, attempt: 1, status: "in_progress", created: ago.Add(time.Hour)})
	h.source(613, 2, "expired", "expired")
	h.gh.addUpload(uploadSpec{source: 613, attempt: 2, status: "completed", conclusion: "failure", created: ago})
	h.gh.addUpload(uploadSpec{source: 614, attempt: 1, status: "completed", conclusion: "failure", branch: "legion/ACME-9", created: ago})
	h.gh.addUpload(uploadSpec{source: 615, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-91 * 24 * time.Hour)})
	h.gh.addUpload(uploadSpec{source: 616, attempt: 1, status: "completed", conclusion: "success", created: ago})
	h.gh.addUpload(uploadSpec{source: 616, attempt: 1, status: "completed", conclusion: "failure", created: ago.Add(time.Hour)})
	r := h.sweep()
	r.require(t, 0, "run 611 attempt 1: recovered by upload run", "run 612 attempt 1: upload run", "is in_progress", "run 613 attempt 2: its results artifacts have expired")
	if got, want := h.gh.dispatched(t), []string{"616/1"}; !slices.Equal(got, want) {
		t.Errorf("the sweep dispatched %v, want %v", got, want)
	}
	if strings.Contains(r.out, "run 614 ") || strings.Contains(r.out, "run 615 ") {
		t.Errorf("the sweep read the failed upload of another branch or of more than 90 days ago")
	}
}

// The sweep waits for each upload it dispatched within its own limit: one that ends is read to its
// end, and one that does not end within the limit fails the sweep at the limit, named.
func TestSweepDispatchesAndWaitsWithinItsLimit(t *testing.T) {
	t.Run("ends", func(t *testing.T) {
		h := newHarness(t)
		h.source(621, 1, "unexpired", "unexpired")
		h.gh.addUpload(uploadSpec{source: 621, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
		h.gh.outcome = func(string, string) (int, string) { return 5, "success" }
		h.sweep().require(t, 0, "ended at", "success")
	})
	t.Run("does not end", func(t *testing.T) {
		h := newHarness(t)
		h.source(622, 1, "unexpired", "unexpired")
		h.gh.addUpload(uploadSpec{source: 622, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
		h.gh.outcome = func(string, string) (int, string) { return -1, "" }
		start := time.Now()
		h.sweep("--limit", "1s").require(t, 1, "cache upload of run 622 attempt 1", "did not end within the sweep's limit")
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the sweep took %s with a limit of 1s", took)
		}
	})
}

// The dispatch names main and the run and the attempt, and nothing else.
func TestSweepDispatchesOnlyTheRunAndTheAttempt(t *testing.T) {
	h := newHarness(t)
	h.source(631, 2, "unexpired", "unexpired")
	h.gh.addUpload(uploadSpec{source: 631, attempt: 2, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
	h.sweep().require(t, 0)
	dispatches := h.gh.Dispatches()
	if len(dispatches) != 1 {
		t.Fatalf("the sweep sent %d dispatches", len(dispatches))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(dispatches[0]), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"ref": "main", "inputs": map[string]any{"run_id": "631", "attempt": "2"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the dispatch is %v, want %v", got, want)
	}
}

// An upload the sweep dispatched that does not succeed fails the sweep, which names it; one that
// succeeded is not named.
func TestSweepFailsNamingUploadsItCouldNotBring(t *testing.T) {
	h := newHarness(t)
	for _, source := range []int64{641, 642} {
		h.source(source, 1, "unexpired", "unexpired")
		h.gh.addUpload(uploadSpec{source: source, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
	}
	h.gh.outcome = func(run, _ string) (int, string) {
		if run == "641" {
			return 2, "failure"
		}
		return 2, "success"
	}
	r := h.sweep()
	r.require(t, 1, "could not bring 1 upload", "cache upload of run 641 attempt 1 (upload run")
	if strings.Contains(r.out[strings.Index(r.out, "could not bring"):], "run 642") {
		t.Errorf("the failure names run 642, whose upload succeeded")
	}
}

// The sweep's log holds its start, and each dispatched upload's dispatch, start and end.
func TestSweepLogsItsStartAndEachWrite(t *testing.T) {
	h := newHarness(t)
	h.source(651, 1, "unexpired", "unexpired")
	h.gh.addUpload(uploadSpec{source: 651, attempt: 1, status: "completed", conclusion: "timed_out", created: time.Now().Add(-time.Hour)})
	r := h.sweep()
	r.require(t, 0, "sweep started at "+time.Now().UTC().Format("2006-01-02T"), "dispatched the upload of run 651 attempt 1 at ",
		"of run 651 attempt 1 started at ", "of run 651 attempt 1 ended at ")
}

// A source whose attempt has a results artifact and no cache artifact is brought: its failures
// need no cache blob.
func TestSweepRecoversFailuresWithResultsOnly(t *testing.T) {
	h := newHarness(t)
	h.source(661, 1, "unexpired", "")
	h.gh.addUpload(uploadSpec{source: 661, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
	h.sweep().require(t, 0, "run 661 attempt 1: 1 results artifacts unexpired, 0 expired; 0 cache artifacts unexpired, 0 expired")
	if got := h.gh.dispatched(t); !slices.Equal(got, []string{"661/1"}) {
		t.Errorf("the sweep dispatched %v", got)
	}
}

// The results artifacts' state decides; the cache artifacts' is read apart: an attempt whose cache
// artifacts expired and whose results did not is brought, and one whose results expired is not,
// whatever its cache artifacts.
func TestSweepChecksBothArtifactRetentionStates(t *testing.T) {
	h := newHarness(t)
	h.source(671, 1, "unexpired", "expired")
	h.source(672, 1, "expired", "unexpired")
	for _, source := range []int64{671, 672} {
		h.gh.addUpload(uploadSpec{source: source, attempt: 1, status: "completed", conclusion: "failure", created: time.Now().Add(-time.Hour)})
	}
	h.sweep().require(t, 0,
		"run 671 attempt 1: 1 results artifacts unexpired, 0 expired; 0 cache artifacts unexpired, 1 expired",
		"run 672 attempt 1: 0 results artifacts unexpired, 1 expired; 1 cache artifacts unexpired, 0 expired",
		"run 672 attempt 1: its results artifacts have expired")
	if got := h.gh.dispatched(t); !slices.Equal(got, []string{"671/1"}) {
		t.Errorf("the sweep dispatched %v, want 671/1 alone", got)
	}
}
