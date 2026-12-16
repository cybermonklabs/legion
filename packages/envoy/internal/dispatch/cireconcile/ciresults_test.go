package cireconcile

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The CI-results runs these tests list: scheduled runs of ci.yaml on main of the harness's
// repository at runsHead, whose root tree is runsTree, and whose one leg of the job test-arm64
// reports one passing test, TestWidget, of the one check of the spec files at runsHead.
const (
	runsHead    = "3333333333333333333333333333333333333333"
	runsTree    = "6666666666666666666666666666666666666666"
	runsPackage = "example.com/widgets"
	runsJobID   = 601
)

// runsSpecFiles is .dispatch/spec at runsHead: one statement and one program check of the job
// test-arm64, whose test is TestWidget.
var runsSpecFiles = map[string]string{"widgets.yaml": `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
---
type: check
id: widget-passes
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: go
  selector: ` + runsPackage + ` TestWidget
  job: test-arm64
claim: The widget test passes.
procedure_text:
  - The program runs the widget test one time.
failing_example:
  - A widget test that fails.
`}

// The times of each attempt's one leg relative to its run's creation: it starts a minute after
// it, uploads its report at five and completes at ten.
const (
	runsLegStarts    = time.Minute
	runsLegUploads   = 5 * time.Minute
	runsLegCompletes = 10 * time.Minute
)

// runsReport is the leg's report: a zip of the tree it tested, runsTree, and its go test -json
// report, in which TestWidget passes.
func runsReport(t *testing.T) []byte {
	t.Helper()
	var report bytes.Buffer
	for _, event := range []map[string]any{
		{"Action": "start", "Package": runsPackage},
		{"Action": "run", "Package": runsPackage, "Test": "TestWidget"},
		{"Action": "output", "Package": runsPackage, "Test": "TestWidget", "Output": "=== RUN   TestWidget\n", "OutputType": "frame"},
		{"Action": "output", "Package": runsPackage, "Test": "TestWidget", "Output": "    widgets_test.go:9: TestWidget read the widget\n"},
		{"Action": "output", "Package": runsPackage, "Test": "TestWidget", "Output": "--- PASS: TestWidget (0.00s)\n", "OutputType": "frame"},
		{"Action": "pass", "Package": runsPackage, "Test": "TestWidget", "Elapsed": 0},
		{"Action": "output", "Package": runsPackage, "Output": "ok  \t" + runsPackage + "\t0.01s\n", "OutputType": "frame"},
		{"Action": "pass", "Package": runsPackage, "Elapsed": 0.01},
	} {
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("encode a report event: %v", err)
		}
		report.Write(append(encoded, '\n'))
	}
	var zipped bytes.Buffer
	writer := zip.NewWriter(&zipped)
	for _, entry := range [][2]string{{"tree", runsTree + "\n"}, {"report.jsonl", report.String()}} {
		file, err := writer.Create(entry[0])
		if err != nil {
			t.Fatalf("create the report's zip entry %s: %v", entry[0], err)
		}
		if _, err := file.Write([]byte(entry[1])); err != nil {
			t.Fatalf("write the report's zip entry %s: %v", entry[0], err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the report's zip: %v", err)
	}
	return zipped.Bytes()
}

// ciResultsRuns is the GitHub a pass reads CI-results runs of, on the harness's stand-in: the
// listing of ci.yaml's runs of the harness's repository, each run, its attempt's jobs, the report
// its leg uploaded (spec-report--test-arm64--1, the latest attempt's), as GitHub lists a run's
// artifacts by name, and each one's download, a redirect to a storage of its own, and the files
// at runsHead. The listing of ci.yaml answers the runs of runs created in the window its created=
// names, both ends included, newest first and paged, as GitHub answers one, and records each
// window it was asked for in asked; another workflow's lists none. A run add lists is an hour
// older than now, the clock h's Reconciler lists runs up to (Reconciler.clock): ciClock's moment,
// never the wall's, until a test gives the Reconciler a clock of its own (clockAt). Each attempt's
// jobs are the one leg test-arm64 (1), but for a run in jobless, of which GitHub lists none.
type ciResultsRuns struct {
	mu      sync.Mutex
	runs    map[int64]map[string]any
	jobless map[int64]bool
	asked   []window
	now     func() time.Time
}

// window is one created= range a listing asked for.
type window struct{ since, until time.Time }

// newCIResultsRuns mounts the CI-results reads on h's stand-in, grants the App's installation
// Actions read beside what it grants, and gives h's Reconciler a reader of CI-results runs on its
// own client, as ciReconciler does.
func newCIResultsRuns(t *testing.T, h *harness) *ciResultsRuns {
	t.Helper()
	g := &ciResultsRuns{runs: map[int64]map[string]any{}, jobless: map[int64]bool{}, now: h.reconciler.clock}
	h.github.setGrant(map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"})
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.projectDefault(rowRepository)

	zipped := runsReport(t)
	sum := sha256.Sum256(zipped)
	storage := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if _, carried := r.Header["Authorization"]; carried {
			http.Error(w, "storage refuses a token", http.StatusBadRequest)
			return
		}
		w.Write(zipped)
	}})
	mux := h.github.mux
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{file}/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var listed []map[string]any
		if r.PathValue("file") == contracts.CIResultsPath {
			asked := createdWindow(t, r.URL.Query().Get("created"))
			g.asked = append(g.asked, asked)
			for _, id := range slices.Backward(slices.Sorted(maps.Keys(g.runs))) {
				created, err := time.Parse(time.RFC3339, g.runs[id]["created_at"].(string))
				if err != nil {
					t.Errorf("run %d's created_at: %v", id, err)
				}
				if !created.Before(asked.since) && !created.After(asked.until) {
					listed = append(listed, g.runs[id])
				}
			}
		}
		h.github.encode(w, map[string]any{"total_count": len(listed), "workflow_runs": onePage(r, listed)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		run, held := g.runs[id]
		if !held {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		h.github.encode(w, run)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if g.jobless[id] {
			h.github.encode(w, map[string]any{"total_count": 0, "jobs": []map[string]any{}})
			return
		}
		attempt, _ := strconv.Atoi(r.PathValue("attempt"))
		created := g.createdAt(t, id)
		h.github.encode(w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"id": runsJobID, "name": "test-arm64 (1)", "status": "completed", "conclusion": "success", "run_attempt": attempt, "head_sha": runsHead,
			"started_at": created.Add(runsLegStarts).Format(time.RFC3339), "completed_at": created.Add(runsLegCompletes).Format(time.RFC3339),
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, runsJobID),
		}}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		latest, _ := g.runs[id]["run_attempt"].(int)
		artifacts := []map[string]any{}
		if asked := r.URL.Query().Get("name"); latest > 0 && (asked == "" || asked == "spec-report--test-arm64--1") {
			artifacts = append(artifacts, map[string]any{
				"id": int64(latest)*100000 + id, "name": "spec-report--test-arm64--1", "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]),
				"expired": false, "created_at": g.createdAt(t, id).Add(runsLegUploads).Format(time.RFC3339),
				"workflow_run": map[string]any{"id": id, "head_sha": runsHead},
			})
		}
		h.github.encode(w, map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/artifacts/{id}/zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", storage)
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") != runsHead {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		h.github.encode(w, map[string]any{"sha": runsHead, "tree": map[string]any{"sha": runsTree}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != runsHead+":"+specresults.Dir {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		var entries []map[string]any
		for name, content := range runsSpecFiles {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(content)})
		}
		h.github.encode(w, map[string]any{"sha": "tree-" + runsHead, "truncated": false, "tree": entries})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		content, held := runsSpecFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
		if !held {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		h.github.encode(w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	h.reconciler.CIResults = delivery.NewCIResults(h.pool, h.reconciler.GitHub)
	return g
}

// createdAt is run id's creation time, as GitHub names it; the caller holds g.mu.
func (g *ciResultsRuns) createdAt(t *testing.T, id int64) time.Time {
	t.Helper()
	text, _ := g.runs[id]["created_at"].(string)
	created, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Errorf("run %d's created_at: %v", id, err)
	}
	return created
}

// add lists run id, a scheduled run of ci.yaml on main at runsHead with status, an hour older than
// the Reconciler's clock.
func (g *ciResultsRuns) add(id int64, status string) {
	g.addAt(id, status, g.now().UTC().Add(-time.Hour))
}

// addAt lists run id, a scheduled run of ci.yaml on main at runsHead with status, created at
// created.
func (g *ciResultsRuns) addAt(id int64, status string, created time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := created.UTC().Format(time.RFC3339)
	g.runs[id] = map[string]any{
		"id": id, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "schedule", "status": status, "conclusion": "success",
		"head_branch": "main", "head_sha": runsHead, "created_at": at, "updated_at": at,
		"repository": map[string]any{"full_name": gitHubRepository}, "head_repository": map[string]any{"full_name": gitHubRepository},
	}
}

// setStatus gives run id status, as GitHub's listing and its read of the run answer it.
func (g *ciResultsRuns) setStatus(id int64, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["status"] = status
}

// withoutJobs makes GitHub list no job of any attempt of run id, as it lists none of a run it left
// queued for good.
func (g *ciResultsRuns) withoutJobs(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobless[id] = true
}

// withJobs makes GitHub list the one job of each attempt of run id again, as it does once it gives
// a run it held queued its jobs.
func (g *ciResultsRuns) withJobs(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.jobless, id)
}

// rerun makes attempt the latest of run id, completed, as GitHub answers a re-run: its creation
// time is the run's.
func (g *ciResultsRuns) rerun(id int64, attempt int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["run_attempt"], g.runs[id]["status"] = attempt, "completed"
}

// requeue makes attempt the latest of run id, queued since started, as GitHub answers a re-run
// that has not started: its creation time is the run's, and its run_started_at the attempt's.
func (g *ciResultsRuns) requeue(id int64, attempt int, started time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["run_attempt"], g.runs[id]["status"] = attempt, "queued"
	g.runs[id]["run_started_at"] = started.UTC().Format(time.RFC3339)
}

// windows is every window the listing of ci.yaml was asked for from index from on, oldest
// first.
func (g *ciResultsRuns) windows(from int) []window {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked[from:])
}

// afterTheRecentListing is windows, the windows a process's first pass asked the listing of
// ci.yaml for, without the first, which fails the test unless it is the process's recent
// window as the pass at at opens and ends it: from CIResultsRecentReach and one loop period of r
// (Reconciler.period, Interval for the harness's Reconciler, whose PassTimeout is zero) before at,
// to at, the pass's moment (Reconciler.recentSince and recentUntil). A process's first listing
// makes it ahead of its sweep (readRecentRuns), in one window where it holds at most
// ciResultsRunsPerWindow runs.
func afterTheRecentListing(t *testing.T, r *Reconciler, windows []window, at time.Time) []window {
	t.Helper()
	if since := at.Add(-r.period() - CIResultsRecentReach); len(windows) == 0 || !windows[0].since.Equal(since) || !windows[0].until.Equal(at) {
		t.Fatalf("the process's first pass asked for %v, want the window from %s, CIResultsRecentReach and one loop period before %s, to it first", windows, since, at)
	}
	return windows[1:]
}

// createdWindow is the window a listing's created= names, start..end in RFC 3339.
func createdWindow(t *testing.T, created string) window {
	t.Helper()
	since, until, found := strings.Cut(created, "..")
	start, err := time.Parse(time.RFC3339, since)
	end, endErr := time.Parse(time.RFC3339, until)
	if !found || err != nil || endErr != nil {
		t.Errorf("created=%q is no window: %v, %v", created, err, endErr)
	}
	return window{since: start, until: end}
}

// runRead is the path of the read of run id, as the reader asks GitHub for it.
func runRead(id int64) string {
	return fmt.Sprintf("/repos/%s/actions/runs/%d", rowRepository, id)
}

// jobsRead is the path of the listing of the jobs of attempt of run id, as a pass asks GitHub for
// it.
func jobsRead(id int64, attempt int) string {
	return fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs", rowRepository, id, attempt)
}

// readOf is the read recorded of attempt 1 of run id of the harness's repository, and whether one
// is.
func (h *harness) readOf(id int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	return h.readOfAttempt(id, 1)
}

// readOfAttempt is the read recorded of attempt of run id of the harness's repository, and whether
// one is.
func (h *harness) readOfAttempt(id, attempt int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	stored, found, err := specresults.ReadOf(h.ctx, h.pool, specresults.RunKey{Repository: rowRepository, RunID: id, Attempt: attempt})
	if err != nil {
		h.t.Fatalf("ReadOf: %v", err)
	}
	return stored, found
}

// runCounts is the CI-results run counts of the pass's line: listed, read, recorded, refused,
// pending and failed.
func runCounts(t *testing.T, line map[string]any) [6]int {
	t.Helper()
	var got [6]int
	for i, field := range []string{"listed", "read", "recorded", "refused", "pending", "failed"} {
		got[i] = number(t, line, "ci_results_runs_"+field)
	}
	return got
}

// TestAPassRecordsACIResultsRunNoEventBrought: a pass lists the completed CI-results runs of a
// project's default repository and reads the one whose latest attempt no read is recorded of: it
// records its result, as an event's read would. It reads nothing of a run whose read is recorded
// already, nor of a run that is not completed, and its line counts the runs it listed, read and
// recorded. The pass after it lists from the run not completed, the newest, so it lists no
// completed run and reads none.
func TestAPassRecordsACIResultsRunNoEventBrought(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	runs := newCIResultsRuns(t, h)
	start := h.reconciler.clock().UTC()
	runs.addAt(8001, "completed", start.Add(-3*time.Hour))
	runs.addAt(8002, "completed", start.Add(-2*time.Hour))
	runs.addAt(8003, "in_progress", start.Add(-time.Hour))
	if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
		RunKey: specresults.RunKey{Repository: rowRepository, RunID: 8002, Attempt: 1}, Project: "CIR1",
		WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: runsHead,
	}, "RUN_NOT_CI", "an earlier read refused it"); err != nil {
		t.Fatalf("record the read of run 8002: %v", err)
	}

	h.pass()
	stored, found := h.readOf(8001)
	if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 || stored.Project != "CIR1" {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded for CIR1 with 1 result", stored, found)
	}
	results, err := specresults.Results(h.ctx, h.pool, "CIR1", runsHead, "")
	if err != nil || len(results) != 1 || results[0].Attestation.Predicate.Check != "widget-passes" || results[0].Attestation.Predicate.Verdict != "pass" {
		t.Fatalf("the results = %+v, %v; want widget-passes pass alone", results, err)
	}
	if asked := h.github.countPath(runRead(8002)) + h.github.countPath(runRead(8003)); asked != 0 {
		t.Fatalf("the pass read run 8002 or 8003 from GitHub %d times, want none: one is read already, the other not completed", asked)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
		t.Fatalf("the pass line's run counts (listed, read, recorded, refused, pending, failed) = %v, want %v", got, want)
	}

	sent := h.github.count()
	h.pass()
	if again := len(h.github.sincePath(sent, runRead(8001))); again != 0 {
		t.Fatalf("the second pass read run 8001 from GitHub %d times, want none", again)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{0, 0, 0, 0, 0, 0}; got != want {
		t.Fatalf("the second pass line's run counts = %v, want %v", got, want)
	}
}

// TestARateLimitEndsAPassAtTheCIResultsRuns: a rate limit GitHub answers the listing of ci.yaml's
// runs with ends the pass there, so it reads no run; one it answers the read of a listed run with
// ends the pass at that run, which stays unread. Either way the line says the pass was rate
// limited.
func TestARateLimitEndsAPassAtTheCIResultsRuns(t *testing.T) {
	t.Parallel()
	listing := "/repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPath + "/runs"
	for _, row := range []struct {
		name, limited string
		counts        [6]int
	}{
		{name: "at the listing", limited: listing},
		{name: "at a run's read", limited: runRead(8001), counts: [6]int{1, 0, 0, 0, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			runs := newCIResultsRuns(t, h)
			runs.add(8001, "completed")
			h.github.rateLimitNext(row.limited)

			h.pass()
			line := h.passLine()
			if line["rate_limited"] != true {
				t.Fatalf("the pass line = %v, want rate_limited", line)
			}
			if got := runCounts(t, line); got != row.counts {
				t.Fatalf("the pass line's run counts = %v, want %v", got, row.counts)
			}
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the rate-limited pass recorded %+v, want run 8001 unread", stored)
			}
			if row.limited == listing && h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"] != 1 {
				t.Fatalf("the pass listed %d times, want once: the limit at the first listing ends the pass",
					h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"])
			}
		})
	}
}

// TestAPassWithNoReaderListsNoCIResultsRun: a Reconciler with no reader of CI-results runs, a
// test's that is not about them, lists no run.
func TestAPassWithNoReaderListsNoCIResultsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	runs := newCIResultsRuns(t, h)
	runs.add(8001, "completed")
	h.reconciler.CIResults = nil
	h.pass()
	if listed := h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"]; listed != 0 {
		t.Fatalf("the pass listed CI-results runs %d times, want none", listed)
	}
}

// TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure: GitHub answers the listing of a
// workflow file the repository does not hold 404, which every repository a project defaults to but
// one whose CI runs ci.yaml answers. The pass reads that as no run, names nothing at WARN, and
// reads no run. GitHub's 500 to the listing is the control: a failure the pass names at WARN.
func TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure(t *testing.T) {
	t.Parallel()
	listing := "/repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPath + "/runs"
	const warning = "ci reconcile listed no CI-results runs of a workflow"
	for _, row := range []struct {
		status int
		warned bool
	}{
		{status: http.StatusNotFound},
		{status: http.StatusInternalServerError, warned: true},
	} {
		t.Run(http.StatusText(row.status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			runs := newCIResultsRuns(t, h)
			runs.add(8001, "completed")
			h.github.answerStatus(listing, row.status)

			h.pass()
			if warned := h.logged(warning); warned != row.warned {
				t.Fatalf("the pass logged %q: %v, want %v; logged:\n%s", warning, warned, row.warned, h.logs.String())
			}
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the pass recorded run 8001's read %+v, want none: GitHub listed no run", stored)
			}
			if got, want := runCounts(t, h.passLine()), [6]int{0, 0, 0, 0, 0, 0}; got != want {
				t.Fatalf("the pass line's run counts = %v, want %v", got, want)
			}
		})
	}
}

// clearLimits forgets every rate limit the shared ledger holds, as their end passing does.
func (h *harness) clearLimits() {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `delete from github_rate_limits`); err != nil {
		h.t.Fatalf("clear the rate limits: %v", err)
	}
}

// TestASecondPassListsCIResultsRunsFromTheWatermark: a process's first pass lists the hour before
// it (readRecentRuns), then, a sweep, the runs of the last CIResultsSweepReach, in windows of a page
// that it walks oldest first, and reads every one. The pass after it asks GitHub for the runs
// created from the start of the first pass's newest window alone, the end of the window before
// it, so it lists that window again and no older run, and costs fewer pages.
func TestASecondPassListsCIResultsRunsFromTheWatermark(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	for k := int64(1); k <= 25; k++ {
		runs.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
	}

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconciler, asked, start)
	if len(first) < 3 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}
	if got, want := runCounts(t, h.passLine()), [6]int{25, 25, 25, 0, 0, 0}; got != want {
		t.Fatalf("the first pass line's run counts = %v, want %v", got, want)
	}
	pages := number(t, h.passLine(), "ci_results_run_pages")

	advance(Interval)
	h.pass()
	second := runs.windows(len(asked))
	newest := first[len(first)-1]
	if len(second) == 0 || !second[0].since.Equal(newest.since.Add(-time.Second)) || !second[0].until.Equal(start.Add(Interval)) {
		t.Fatalf("the second pass asked for %v, want its first window from %s, a second before the first pass's newest window %v, to %s",
			second, newest.since.Add(-time.Second), newest, start.Add(Interval))
	}
	line := h.passLine()
	if counts := runCounts(t, line); counts[0] == 0 || counts[0] > ciResultsRunsPerWindow || counts[1] != 0 {
		t.Fatalf("the second pass line's run counts = %v, want the newest window's runs listed and none read", counts)
	}
	if again := number(t, line, "ci_results_run_pages"); again >= pages {
		t.Fatalf("the second pass listed %d pages, the first %d; want fewer", again, pages)
	}
}

// TestARunTheListingDidNotFinishIsListedAndReadInTheNextPass: a run the first pass saw and did not
// finish, one not completed or one whose read failed, holds the watermark at its creation time, so
// the pass after it lists from that run, lists no older run, and reads it.
func TestARunTheListingDidNotFinishIsListedAndReadInTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		first  [6]int
		unread func(*harness, *ciResultsRuns)
		mend   func(*harness, *ciResultsRuns)
	}{
		// Run 8004, created an hour before the first pass, is listed by the hour's listing, which
		// reads it (readRecentRuns), and again by the sweep.
		{
			name:   "a run not completed",
			first:  [6]int{3, 2, 2, 0, 0, 0},
			unread: func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8003, "in_progress") },
			mend:   func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8003, "completed") },
		},
		{
			name:  "a run whose read failed",
			first: [6]int{4, 3, 2, 0, 0, 1},
			unread: func(h *harness, _ *ciResultsRuns) {
				h.github.answerStatus(runRead(8003), http.StatusInternalServerError)
			},
			mend: func(h *harness, _ *ciResultsRuns) { h.github.answerStatus(runRead(8003), 0) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-3*time.Hour))
			runs.addAt(8003, "completed", start.Add(-2*time.Hour))
			runs.addAt(8004, "completed", start.Add(-time.Hour))
			row.unread(h, runs)

			h.pass()
			if got := runCounts(t, h.passLine()); got != row.first {
				t.Fatalf("the first pass line's run counts = %v, want %v", got, row.first)
			}
			if _, found := h.readOf(8003); found {
				t.Fatal("the first pass recorded run 8003, want it unread")
			}
			row.mend(h, runs)
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			second := runs.windows(asked)
			if len(second) == 0 || !second[0].since.Equal(start.Add(-2*time.Hour)) {
				t.Fatalf("the second pass asked for %v, want windows from run 8003's creation, %s", second, start.Add(-2*time.Hour))
			}
			if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
				t.Fatalf("the second pass line's run counts = %v, want %v: runs 8003 and 8004 listed, 8003 read", got, want)
			}
			if stored, found := h.readOf(8003); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of run 8003's read = %+v, %v; want recorded", stored, found)
			}
		})
	}
}

// TestAPassCutShortGoesOnFromWhereItStopped: a rate limit ends a process's first pass in the middle
// of its listing, at the read of run 8030. The pass after it lists from the last window the first
// finished, not from CIResultsSweepReach ago, where the first pass's sweep began and which that
// sweep, holding no run older than the watermark's floor, finished, and from no later than that
// run, and reads the runs the first did not: every run is read once.
func TestAPassCutShortGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	created := func(id int64) time.Time { return start.Add(-time.Duration(8041-id) * 4 * time.Hour) }
	for id := int64(8001); id <= 8040; id++ {
		runs.addAt(id, "completed", created(id))
	}
	h.github.rateLimitNext(runRead(8030))

	h.pass()
	line := h.passLine()
	if line["rate_limited"] != true {
		t.Fatalf("the first pass line = %v, want rate_limited", line)
	}
	read := number(t, line, "ci_results_runs_read")
	if _, found := h.readOf(8030); found || read == 0 || read >= 40 {
		t.Fatalf("the first pass read %d runs and recorded run 8030 %v, want some runs read and 8030 unread", read, found)
	}
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconciler, asked, start)
	h.clearLimits()

	advance(Interval)
	h.pass()
	second := runs.windows(len(asked))
	if len(second) == 0 || !second[0].since.After(first[0].since) || second[0].since.After(created(8030)) {
		t.Fatalf("the second pass asked for %v, want its first window from after the first pass's %s and no later than run 8030's creation, %s",
			second, first[0].since, created(8030))
	}
	line = h.passLine()
	if again := number(t, line, "ci_results_runs_read"); line["rate_limited"] != false || read+again != 40 {
		t.Fatalf("the passes read %d and %d runs (second line %v), want the 40 runs read once", read, again, line)
	}
	for id := int64(8001); id <= 8040; id++ {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}
}

// TestTheCIResultsListingNeverReachesPastItsFloors: a process's first pass, a sweep, lists from
// CIResultsSweepReach ago, so a run created before that is never listed, and it reads a run created
// more than CIResultsRerunLimit ago, whose re-run may have completed since. A run not completed
// holds the watermark at its creation, and once that is more than CIResultsRetention ago, two
// hours on, before the next sweep, the pass lists from CIResultsRetention ago, not from the run.
func TestTheCIResultsListingNeverReachesPastItsFloors(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-CIResultsSweepReach-time.Hour))
	runs.addAt(8004, "completed", start.Add(-CIResultsRerunLimit-time.Hour))
	runs.addAt(8002, "in_progress", start.Add(-CIResultsRetention+time.Hour))
	runs.addAt(8003, "completed", start.Add(-time.Hour))

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconciler, asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}
	for _, id := range []int64{8003, 8004} {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}

	advance(2 * time.Hour)
	h.pass()
	second := runs.windows(len(asked))
	if floor := start.Add(2*time.Hour - CIResultsRetention); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, CIResultsRetention before it, and not from run 8002's creation", second, floor)
	}
	if asked := h.github.countPath(runRead(8001)); asked != 0 {
		t.Fatalf("the passes read run 8001, created before CIResultsSweepReach, %d times, want none", asked)
	}
}

// TestAResumedSweepNeverReachesPastCIResultsSweepReach: a run not completed, created an hour after
// CIResultsSweepReach ago, holds the position of a process's first sweep at its creation. Two hours
// on, the sweep goes on from CIResultsSweepReach before that pass, not from the run, which GitHub
// would have ended, and whose report would have expired, long before.
func TestAResumedSweepNeverReachesPastCIResultsSweepReach(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "in_progress", start.Add(-CIResultsSweepReach+time.Hour))
	runs.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconciler, asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}

	advance(2 * time.Hour)
	h.pass()
	second := runs.windows(len(asked))
	if floor := start.Add(2*time.Hour - CIResultsSweepReach); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, CIResultsSweepReach before it, and not from run 8001's creation, where the sweep stopped", second, floor)
	}
}

// TestAPassReadsAtMostCIResultsReadsPerPassRuns: of 105 runs no read is recorded of, a process's
// first pass reads the one created in the hour before it, by the hour's listing (readRecentRuns),
// and then the oldest CIResultsReadsPerPass less that one, so the hour's read counts among them;
// it says on its line that the cap left runs unread, and lists no window past the one it reached
// the cap in. The pass after it lists from the oldest run the cap left, the 6th newest, and reads
// the 5 left, finding the newest recorded; every run is read once.
func TestAPassReadsAtMostCIResultsReadsPerPassRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	created := func(k int64) time.Time { return start.Add(-time.Duration(k) * time.Hour) }
	for k := int64(1); k <= 105; k++ {
		runs.addAt(9000-k, "completed", created(k))
	}

	h.pass()
	line := h.passLine()
	if read, capped := number(t, line, "ci_results_runs_read"), number(t, line, "ci_results_runs_capped"); read != CIResultsReadsPerPass || capped == 0 {
		t.Fatalf("the first pass read %d runs and left %d to the cap, want %d read and some left", read, capped, CIResultsReadsPerPass)
	}
	// The hour's listing read run 8999, created an hour before the pass, and the sweep the oldest
	// CIResultsReadsPerPass less one, runs 8895 to 8993; the cap left runs 8994 to 8998.
	for k := int64(1); k <= 105; k++ {
		if 1 < k && k <= 6 {
			continue
		}
		if _, found := h.readOf(9000 - k); !found {
			t.Fatalf("the first pass left run %d, created %s, unread; want the one of the hour before it and the oldest %d read", 9000-k, created(k), CIResultsReadsPerPass-1)
		}
	}
	first := runs.windows(0)

	advance(Interval)
	h.pass()
	second := runs.windows(len(first))
	if len(second) == 0 || !second[0].since.Equal(created(6)) {
		t.Fatalf("the second pass asked for %v, want windows from the oldest run the cap left, %s", second, created(6))
	}
	if got, want := runCounts(t, h.passLine()), [6]int{6, 5, 5, 0, 0, 0}; got != want {
		t.Fatalf("the second pass line's run counts = %v, want %v", got, want)
	}
	for k := int64(1); k <= 105; k++ {
		if stored, found := h.readOf(9000 - k); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", 9000-k, stored, found)
		}
	}
}

// TestTheDailySweepReadsAReRunOfARunOlderThanTheWatermark: a re-run of a run keeps the run's
// creation time, so its second attempt, whose event was lost, is older than the watermark. A pass
// before the day is out lists from the watermark and does not read it; the sweep a day after the
// process's first pass lists from CIResultsSweepReach ago and reads the second attempt. Where the
// sweep's read of it fails once, the sweep keeps its own position at the run: the next pass, with
// no new event and before the next day, lists from the run's creation and stores the attempt with
// one read, which finishes the sweep, so the pass after it lists from the watermark and reads
// nothing.
func TestTheDailySweepReadsAReRunOfARunOlderThanTheWatermark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		failsOnce bool
	}{
		{name: "read by the sweep"},
		{name: "its first read failing", failsOnce: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			for k := int64(1); k <= 25; k++ {
				runs.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
			}
			const rerun = 8020 // created 120 hours before start
			created := start.Add(-120 * time.Hour)
			readOfSecond := func() bool {
				t.Helper()
				_, found := h.readOfAttempt(rerun, 2)
				return found
			}

			h.pass()
			runs.rerun(rerun, 2)

			advance(Interval)
			asked := len(runs.windows(0))
			sent := h.github.count()
			h.pass()
			if before := runs.windows(asked); len(before) == 0 || !before[0].since.After(created) {
				t.Fatalf("the pass before the sweep asked for %v, want windows from the watermark, after run %d's creation", before, rerun)
			}
			if readOfSecond() || len(h.github.sincePath(sent, runRead(rerun))) != 0 {
				t.Fatalf("the pass before the sweep read the second attempt of run %d, want it left to the sweep", rerun)
			}

			advance(CIResultsSweepInterval)
			if row.failsOnce {
				h.github.answerStatus(runRead(rerun), http.StatusInternalServerError)
			}
			asked = len(runs.windows(0))
			h.pass()
			sweep := runs.windows(asked)
			if floor := start.Add(Interval + CIResultsSweepInterval - CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
				t.Fatalf("the sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != 1 {
				t.Fatalf("the sweep read %d runs, want the one re-run alone", got)
			}
			if !row.failsOnce {
				if !readOfSecond() {
					t.Fatalf("the sweep did not record a read of the second attempt of run %d", rerun)
				}
				return
			}
			if readOfSecond() || number(t, h.passLine(), "ci_results_runs_failed") != 1 {
				t.Fatalf("the sweep's read of the second attempt of run %d, which GitHub failed, is recorded or not counted failed: %v", rerun, h.passLine())
			}
			h.github.answerStatus(runRead(rerun), 0)

			advance(Interval)
			asked = len(runs.windows(0))
			sent = h.github.count()
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created) {
				t.Fatalf("the pass after the sweep asked for %v, want windows from run %d's creation, %s, where the sweep stopped", next, rerun, created)
			}
			if !readOfSecond() {
				t.Fatalf("the pass after the sweep did not record a read of the second attempt of run %d", rerun)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), len(h.github.sincePath(sent, runRead(rerun))); got != 1 || again != 1 {
				t.Fatalf("the pass after the sweep read %d runs and asked GitHub for run %d %d times, want the second attempt read once", got, rerun, again)
			}

			advance(Interval)
			asked = len(runs.windows(0))
			sent = h.github.count()
			h.pass()
			if after := runs.windows(asked); len(after) == 0 || !after[0].since.After(created) {
				t.Fatalf("the pass after that asked for %v, want windows from the watermark, after run %d's creation: the sweep is finished", after, rerun)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), len(h.github.sincePath(sent, runRead(rerun))); got != 0 || again != 0 {
				t.Fatalf("the pass after that read %d runs and asked GitHub for run %d %d times, want none", got, rerun, again)
			}
		})
	}
}

// TestTheDailySweepReadsAReRunOfARunCreatedMoreThanSevenDaysAgo: GitHub lets a run be re-run up to
// CIResultsRerunLimit after its creation, and the re-run uploads a fresh report, kept
// CIResultsRetention from then. A run created 10 days ago is re-run after its first attempt's read,
// with no event: the listing from the watermark, which reaches no further back than
// CIResultsRetention, does not list it, and the next day's sweep lists from CIResultsSweepReach ago
// and records the second attempt's read.
func TestTheDailySweepReadsAReRunOfARunCreatedMoreThanSevenDaysAgo(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	const rerun = 8001
	runs.addAt(rerun, "completed", start.Add(-10*24*time.Hour))
	runs.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	if stored, found := h.readOf(rerun); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the record of the read of run %d's first attempt = %+v, %v; want recorded by the first pass's sweep", rerun, stored, found)
	}
	runs.rerun(rerun, 2)

	advance(Interval)
	asked := len(runs.windows(0))
	h.pass()
	if before, floor := runs.windows(asked), start.Add(Interval-CIResultsRetention); len(before) == 0 || !before[0].since.Equal(floor) {
		t.Fatalf("the pass before the sweep asked for %v, want windows from %s, CIResultsRetention ago", before, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); found {
		t.Fatalf("the pass before the sweep recorded %+v, want the second attempt of run %d left to the sweep", stored, rerun)
	}

	advance(CIResultsSweepInterval)
	asked = len(runs.windows(0))
	h.pass()
	if sweep, floor := runs.windows(asked), start.Add(Interval+CIResultsSweepInterval-CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
		t.Fatalf("the sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
		t.Fatalf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
		t.Fatalf("the sweep line's run counts = %v, want %v: runs %d and 8002 listed, the re-run read", got, want, rerun)
	}
}

// restart stands for a restart of the process h's Reconciler runs in: h's Reconciler is a new one,
// with a GitHub client and a reader of CI-results runs of its own over the same stand-in, database,
// NATS and shared rate limits (replica), on h's log and clock, and with nothing the passes before
// it kept in memory: no listing's watermark, sweep position or sweep time.
func (h *harness) restart() {
	h.t.Helper()
	fresh := h.replica()
	fresh.Logger, fresh.now = h.reconciler.Logger, h.reconciler.now
	fresh.CIResults = delivery.NewCIResults(h.pool, fresh.GitHub)
	h.reconciler = fresh
}

// TestTheSweepReadsAReRunThatCompletedPastTheRerunLimit: GitHub lets a run be re-run up to
// CIResultsRerunLimit after its creation, and the attempt runs on past that limit, so its fresh
// report comes after it. A run's second attempt starts half an hour before the limit, and no
// workflow_run event of it reaches Dispatch. The day's sweep, an hour past the limit, lists the run
// in progress, more than CIResultsRerunLimit old, and reads nothing of it. The attempt completes,
// and with no event and no read of the intake the next pass, the sweep going on from its position
// at the run, reads the second attempt once and records it. A process restarted after that sweep
// knows nothing of its position: its first pass, past the limit too, sweeps from
// CIResultsSweepReach ago and reads the second attempt once. The pass after either reads the run
// no more.
func TestTheSweepReadsAReRunThatCompletedPastTheRerunLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		restart bool
	}{
		{name: "by the sweep that saw it running"},
		{name: "after a restart", restart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			now := start
			moveTo := func(when time.Time) { advance(when.Sub(now)); now = when }
			runs := newCIResultsRuns(t, h)
			const rerun = 8001
			// The run's re-run limit ends an hour before the day's sweep after the first pass is due.
			created := start.Add(CIResultsSweepInterval - time.Hour - CIResultsRerunLimit)
			limit := created.Add(CIResultsRerunLimit)
			runs.addAt(rerun, "completed", created)
			readsOfTheRun := func(sent int) int {
				t.Helper()
				return len(h.github.sincePath(sent, runRead(rerun)))
			}

			h.pass()
			if stored, found := h.readOf(rerun); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of the read of run %d's first attempt = %+v, %v; want recorded by the first pass's sweep", rerun, stored, found)
			}

			moveTo(limit.Add(-30 * time.Minute))
			runs.rerun(rerun, 2)
			runs.setStatus(rerun, "in_progress")

			moveTo(limit.Add(time.Hour))
			asked, sent := len(runs.windows(0)), h.github.count()
			h.pass()
			if sweep := runs.windows(asked); len(sweep) == 0 || !sweep[0].since.Equal(now.Add(-CIResultsSweepReach)) {
				t.Errorf("the sweep past the limit asked for %v, want windows from %s, CIResultsSweepReach ago, before run %d's creation, %s",
					sweep, now.Add(-CIResultsSweepReach), rerun, created)
			}
			if stored, found := h.readOfAttempt(rerun, 2); found || readsOfTheRun(sent) != 0 {
				t.Fatalf("the sweep past the limit read run %d, whose second attempt is in progress, and recorded %+v, %v; want no read", rerun, stored, found)
			}

			if row.restart {
				h.restart()
			}
			moveTo(limit.Add(2 * time.Hour))
			runs.setStatus(rerun, "completed")

			moveTo(limit.Add(3 * time.Hour))
			asked, sent = len(runs.windows(0)), h.github.count()
			h.pass()
			if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
				t.Errorf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), readsOfTheRun(sent); got != 1 || again != 1 {
				t.Errorf("the pass after the attempt completed read %d runs and asked GitHub for run %d %d times, want the second attempt read once", got, rerun, again)
			}
			want, from := created, "the run's creation, where the sweep stopped"
			next := runs.windows(asked)
			if row.restart {
				// The restarted process's first listing lists its recent window first.
				want, from = now.Add(-CIResultsSweepReach), "CIResultsSweepReach ago: the restarted process's first pass is a sweep"
				next = afterTheRecentListing(t, h.reconciler, next, now)
			}
			if len(next) == 0 || !next[0].since.Equal(want) {
				t.Errorf("the pass after the attempt completed asked for %v, want windows from %s, %s", next, want, from)
			}

			moveTo(now.Add(Interval))
			sent = h.github.count()
			h.pass()
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), readsOfTheRun(sent); got != 0 || again != 0 {
				t.Fatalf("the pass after that read %d runs and asked GitHub for run %d %d times, want none", got, rerun, again)
			}
		})
	}
}

// TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead: the GitHub intake hands the event
// of a completed run to its reader of CI-results runs, and acknowledges the envelope with no read
// stored where that read failed, GitHub answering it 502, or was pending, GitHub naming the run in
// progress still. With no new event, the next pass lists the run from the watermark and stores the
// attempt's read with one read of it, and the pass after it reads it no more.
func TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pending bool
		unread  func(*harness, *ciResultsRuns)
		mend    func(*harness, *ciResultsRuns)
	}{
		{
			name:   "a failed read",
			unread: func(h *harness, _ *ciResultsRuns) { h.github.answerStatus(runRead(8002), http.StatusBadGateway) },
			mend:   func(h *harness, _ *ciResultsRuns) { h.github.answerStatus(runRead(8002), 0) },
		},
		{
			name: "a pending read", pending: true,
			unread: func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8002, "in_progress") },
			mend:   func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8002, "completed") },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-time.Hour))
			h.pass()

			runs.addAt(8002, "completed", start.Add(time.Minute))
			row.unread(h, runs)
			// The intake's reader, as newIntake builds it: on the same pool and App client.
			intake := delivery.NewCIResults(h.pool, h.reconciler.GitHub)
			read, err := intake.Read(h.ctx, "CIR1", specresults.RunKey{Repository: rowRepository, RunID: 8002, Attempt: 1})
			if row.pending && (err != nil || read.Outcome != delivery.CIRunPending) || !row.pending && err == nil {
				t.Fatalf("the intake's read of run 8002 = %+v, %v; want %s", read, err, row.name)
			}
			if stored, found := h.readOf(8002); found {
				t.Fatalf("the intake's %s recorded %+v, want no read stored", row.name, stored)
			}
			row.mend(h, runs)

			advance(Interval)
			sent := h.github.count()
			h.pass()
			if stored, found := h.readOf(8002); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
				t.Fatalf("the record of run 8002's read = %+v, %v; want recorded with 1 result", stored, found)
			}
			if again := len(h.github.sincePath(sent, runRead(8002))); again != 1 {
				t.Fatalf("the pass asked GitHub for run 8002 %d times, want once", again)
			}
			if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
				t.Fatalf("the pass line's run counts = %v, want %v: runs 8001 and 8002 listed, 8002 read", got, want)
			}

			advance(Interval)
			sent = h.github.count()
			h.pass()
			if again := len(h.github.sincePath(sent, runRead(8002))); again != 0 || number(t, h.passLine(), "ci_results_runs_read") != 0 {
				t.Fatalf("the pass after it asked GitHub for run 8002 %d times (line %v), want no read", again, h.passLine())
			}
		})
	}
}

// TestADailySweepCutShortGoesOnFromItsOwnPosition: a sweep the cap cuts short, or one a failed read
// leaves a run unread in, keeps its own resume position at the oldest run it did not finish, which
// is older than the watermark's floor, CIResultsRetention ago. The next pass, a day before the next
// sweep is due, goes on with the sweep from that position rather than from the watermark, reads the
// runs it left, and finishes it: the pass after that lists from the watermark and reads nothing.
// Every run is recorded.
func TestADailySweepCutShortGoesOnFromItsOwnPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// older is how many runs, 8001 on, were created more than CIResultsRetention ago: run
		// 8000+k 8 days and 4k hours ago. stop is the k of the run the sweep stops at, and failing
		// the one whose read GitHub fails in the first pass, 0 for none. Runs 9001 and 9002 are 2
		// hours and 1 hour old: the hour's listing (readRecentRuns) reads run 9002 first, so the cap
		// leaves one run more of the sweep than it would without it.
		older, stop, failing int64
		firstRead, nextRead  int
	}{
		{name: "by the read cap", older: 110, stop: 11, firstRead: CIResultsReadsPerPass, nextRead: 12},
		{name: "by a failed read", older: 12, stop: 3, failing: 8003, firstRead: 14, nextRead: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := func(k int64) time.Time { return start.Add(-8*24*time.Hour - time.Duration(k)*4*time.Hour) }
			for k := int64(1); k <= row.older; k++ {
				runs.addAt(8000+k, "completed", created(k))
			}
			runs.addAt(9001, "completed", start.Add(-2*time.Hour))
			runs.addAt(9002, "completed", start.Add(-time.Hour))
			if row.failing != 0 {
				h.github.answerStatus(runRead(row.failing), http.StatusInternalServerError)
			}

			h.pass()
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != row.firstRead {
				t.Fatalf("the first pass, a sweep, read %d runs, want %d", got, row.firstRead)
			}
			if stored, found := h.readOf(8000 + row.stop); found {
				t.Fatalf("the first pass recorded %+v, want run %d unread", stored, 8000+row.stop)
			}
			if row.failing != 0 {
				h.github.answerStatus(runRead(row.failing), 0)
			}

			advance(Interval)
			asked := len(runs.windows(0))
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created(row.stop)) {
				t.Fatalf("the second pass asked for %v, want windows from run %d's creation, %s, where the sweep stopped, not from %s, the watermark's floor",
					next, 8000+row.stop, created(row.stop), start.Add(Interval-CIResultsRetention))
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != row.nextRead {
				t.Fatalf("the second pass read %d runs, want %d, the runs the sweep left", got, row.nextRead)
			}
			ids := []int64{9001, 9002}
			for k := int64(1); k <= row.older; k++ {
				ids = append(ids, 8000+k)
			}
			for _, id := range ids {
				if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
					t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
				}
			}

			advance(Interval)
			asked = len(runs.windows(0))
			h.pass()
			if after := runs.windows(asked); len(after) == 0 || after[0].since.Before(start.Add(2*Interval-CIResultsRetention)) {
				t.Fatalf("the third pass asked for %v, want windows from the watermark, no earlier than %s: the sweep is finished", after, start.Add(2*Interval-CIResultsRetention))
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != 0 {
				t.Fatalf("the third pass read %d runs, want none", got)
			}
		})
	}
}

// skippedLine is the line a process logs once of each CI-results run it moves past because GitHub
// left it queued for more than a day (abandonedRun).
const skippedLine = "ci reconcile skips a CI-results run GitHub left queued for more than a day"

// TestASweepPassesARunGitHubLeftQueuedWithNoJob: GitHub can leave a run queued with no job for
// good, and a run not completed holds a sweep's position at its creation, so such a run created 8
// days ago, before the watermark's floor, would keep every sweep from finishing. A process's first
// pass reads the run's jobs, finds none, and moves past the run unread: its sweep finishes, and
// the pass after it lists from the watermark's floor, not from the run. The next day's sweep lists
// the run again and moves past it with no read of its jobs, and the process names the run once.
func TestASweepPassesARunGitHubLeftQueuedWithNoJob(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	stuck := start.Add(-8 * 24 * time.Hour)
	runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
	runs.addAt(8002, "queued", stuck)
	runs.withoutJobs(8002)
	runs.addAt(8003, "completed", start.Add(-time.Hour))

	h.pass()
	first := h.passLine()
	asked := len(runs.windows(0))

	advance(Interval)
	h.pass()
	if next, floor := runs.windows(asked), start.Add(Interval-CIResultsRetention); len(next) == 0 || !next[0].since.Equal(floor) {
		t.Fatalf("the pass after the sweep asked for %v, want windows from %s, the watermark's floor, not from run 8002's creation, %s", next, floor, stuck)
	}
	if abandoned, notFound, failed := number(t, first, "ci_results_runs_abandoned"), number(t, first, "ci_results_runs_not_found"), number(t, first, "ci_results_runs_failed"); abandoned != 1 || notFound != 0 || failed != 0 {
		t.Fatalf("the first pass line counts %d runs abandoned, %d not found and %d failed, want run 8002 abandoned alone: %v", abandoned, notFound, failed, first)
	}
	for _, id := range []int64{8001, 8003} {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}

	advance(CIResultsSweepInterval)
	asked = len(runs.windows(0))
	h.pass()
	if sweep, floor := runs.windows(asked), start.Add(Interval+CIResultsSweepInterval-CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
		t.Fatalf("the next day's sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
	}
	if got := number(t, h.passLine(), "ci_results_runs_abandoned"); got != 1 {
		t.Fatalf("the next day's sweep counts %d runs abandoned, want run 8002", got)
	}
	if jobs, read := h.github.countPath(jobsRead(8002, 1)), h.github.countPath(runRead(8002)); jobs != 1 || read != 0 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times and read it %d times, want its jobs listed once and the run never read", jobs, read)
	}
	lines := h.lines(skippedLine)
	if len(lines) != 1 || lines[0]["reason"] != "no_job" || lines[0]["repository"] != rowRepository || lines[0]["run_id"] != float64(8002) || lines[0]["created_at"] != stuck.Format(time.RFC3339) {
		t.Fatalf("the passes logged %q as %v, want one line with the reason no_job naming %s, run 8002 and its creation, %s", skippedLine, lines, rowRepository, stuck.Format(time.RFC3339))
	}
}

// TestARunQueuedLessThanADayStillHoldsTheListing: GitHub can still give a run it has held queued
// for less than a day its jobs, so a run queued 2 hours, of which GitHub lists no job yet, holds the
// watermark at its creation, as any run not completed does: the next pass lists from it. No pass
// asks GitHub for its jobs.
func TestARunQueuedLessThanADayStillHoldsTheListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	queued := start.Add(-2 * time.Hour)
	runs.addAt(8001, "completed", start.Add(-3*time.Hour))
	runs.addAt(8002, "queued", queued)
	runs.withoutJobs(8002)

	h.pass()
	asked := len(runs.windows(0))

	advance(Interval)
	h.pass()
	if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(queued) {
		t.Fatalf("the second pass asked for %v, want windows from run 8002's creation, %s", next, queued)
	}
	if jobs := h.github.countPath(jobsRead(8002, 1)); jobs != 0 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times, want none", jobs)
	}
}

// TestAnOldRunGitHubDidNotAbandonStillHoldsTheListing: a run created 8 days ago that GitHub may
// still run holds the sweep's position at its creation, as any run not completed does, and the next
// pass lists from it: one queued that GitHub lists a job of, whose jobs the first pass lists once,
// and one in progress with no job listed, whose jobs no pass asks for, since only a queued run can
// be abandoned.
func TestAnOldRunGitHubDidNotAbandonStillHoldsTheListing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status string
		jobless      bool
		jobs         int
	}{
		{name: "queued with a job", status: "queued", jobs: 1},
		{name: "in progress with no job", status: "in_progress", jobless: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, row.status, created)
			if row.jobless {
				runs.withoutJobs(8002)
			}

			h.pass()
			first := h.passLine()
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created) {
				t.Fatalf("the second pass asked for %v, want windows from run 8002's creation, %s", next, created)
			}
			if abandoned := number(t, first, "ci_results_runs_abandoned"); abandoned != 0 {
				t.Fatalf("the first pass line counts %d runs abandoned, want none: %v", abandoned, first)
			}
			if jobs := h.github.countPath(jobsRead(8002, 1)); jobs != row.jobs {
				t.Fatalf("the passes listed the jobs of run 8002 %d times, want %d", jobs, row.jobs)
			}
		})
	}
}

// TestTheWatermarkPassesAnAbandonedRunInsideTheRetention: a run queued with no job since 3 days ago
// is inside the watermark's floor, so the listing from the watermark, not only a sweep, would stop
// at it. Fifteen runs created since then make the first pass walk windows of a page past it, and
// once it moves past the run unread the watermark goes on to its newest window: the next pass lists
// from after the run. The control is the same run with a job, which holds the watermark at its
// creation, so the next pass lists from it.
func TestTheWatermarkPassesAnAbandonedRunInsideTheRetention(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		jobless bool
	}{
		{name: "with no job", jobless: true},
		{name: "with a job"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			queued := start.Add(-3 * 24 * time.Hour)
			runs.addAt(8002, "queued", queued)
			if row.jobless {
				runs.withoutJobs(8002)
			}
			for k := int64(1); k <= 15; k++ {
				runs.addAt(9000+k, "completed", start.Add(-time.Duration(k)*time.Hour))
			}

			h.pass()
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			next := runs.windows(asked)
			if len(next) == 0 {
				t.Fatal("the second pass asked for no window")
			}
			if passed := next[0].since.After(queued); passed != row.jobless || !row.jobless && !next[0].since.Equal(queued) {
				t.Fatalf("the second pass asked for %v: it lists from after run 8002's creation, %s, %v; want %v, and from its creation where it holds", next, queued, passed, row.jobless)
			}
		})
	}
}

// TestAnAbandonedRunThatCompletesIsReadByTheNextSweep: a process remembers that GitHub left a run
// queued with no job, but the run can still be given its jobs and complete. A run the first pass
// moved past that GitHub then completes is read by the next day's sweep, which lists it again, and
// its results are recorded. The control is the same run left queued: the next day's sweep moves past
// it again, unread.
func TestAnAbandonedRunThatCompletesIsReadByTheNextSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		completes bool
	}{
		{name: "completed", completes: true},
		{name: "left queued"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
			runs.withoutJobs(8002)

			h.pass()
			if abandoned := number(t, h.passLine(), "ci_results_runs_abandoned"); abandoned != 1 {
				t.Fatalf("the first pass counts %d runs abandoned, want run 8002", abandoned)
			}
			if row.completes {
				runs.withJobs(8002)
				runs.setStatus(8002, "completed")
			}

			advance(CIResultsSweepInterval)
			h.pass()
			stored, found := h.readOf(8002)
			if recorded := found && stored.Outcome == specresults.ReadRecorded && stored.Results == 1; recorded != row.completes {
				t.Fatalf("the record of run 8002's read = %+v, %v; recorded %v, want %v", stored, found, recorded, row.completes)
			}
			want := 0
			if !row.completes {
				want = 1
			}
			if abandoned := number(t, h.passLine(), "ci_results_runs_abandoned"); abandoned != want {
				t.Fatalf("the next day's sweep counts %d runs abandoned, want %d", abandoned, want)
			}
		})
	}
}

// TestAStopAtTheJobsListingLeavesTheRunHolding: a rate limit GitHub answers the listing of the jobs
// of a run queued since 8 days ago with ends the pass there. The run counts as neither abandoned nor
// failed, the sweep stays where it was, and the next pass lists the run's jobs again and moves past
// it. The control is no limit: the first pass moves past the run, and the next pass lists from the
// watermark's floor and lists its jobs no more.
func TestAStopAtTheJobsListingLeavesTheRunHolding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		limited bool
	}{
		{name: "rate limited", limited: true},
		{name: "not limited"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
			runs.withoutJobs(8002)
			if row.limited {
				h.github.rateLimitNext(jobsRead(8002, 1))
			}

			h.pass()
			first := h.passLine()
			wantAbandoned := 1
			if row.limited {
				wantAbandoned = 0
			}
			if first["rate_limited"] != row.limited || number(t, first, "ci_results_runs_abandoned") != wantAbandoned || number(t, first, "ci_results_runs_failed") != 0 {
				t.Fatalf("the first pass line = %v, want rate_limited %v, %d runs abandoned and none failed", first, row.limited, wantAbandoned)
			}
			h.clearLimits()
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			next := runs.windows(asked)
			from, jobs := start.Add(Interval-CIResultsRetention), 1
			if row.limited {
				from, jobs = start.Add(Interval-CIResultsSweepReach), 2
			}
			if len(next) == 0 || !next[0].since.Equal(from) {
				t.Fatalf("the second pass asked for %v, want windows from %s", next, from)
			}
			if listed := h.github.countPath(jobsRead(8002, 1)); listed != jobs {
				t.Fatalf("the passes listed the jobs of run 8002 %d times, want %d", listed, jobs)
			}
		})
	}
}

// TestThePassBoundAtTheJobsListingLeavesTheRunHolding: the pass's bound ends while GitHub holds back
// its answer to the listing of the jobs of a run queued since 8 days ago, and the pass ends there,
// as it ends at a read of a run its bound cut short. The run counts as neither abandoned nor failed
// and is named at no WARN, no answer about it is kept, and the sweep stays where it was: the next
// pass lists from CIResultsSweepReach ago again and lists the run's jobs again.
func TestThePassBoundAtTheJobsListingLeavesTheRunHolding(t *testing.T) {
	t.Parallel()
	const unlisted = "ci reconcile did not list the jobs of a CI-results run GitHub holds queued; the next pass lists them again"
	h := newHarness(t, verdictAppID)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
	runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
	runs.withoutJobs(8002)
	h.reconciler.PassTimeout = Interval
	h.boundEndsAtTheStall()
	h.github.stall(jobsRead(8002, 1))

	h.pass()
	first := h.passLine()
	if first["deadline_reached"] != true || first["rate_limited"] != false || number(t, first, "ci_results_runs_abandoned") != 0 || number(t, first, "ci_results_runs_failed") != 0 {
		t.Fatalf("the first pass line = %v, want deadline_reached true, rate_limited false, and no run abandoned or failed", first)
	}
	if lines := h.lines(unlisted); len(lines) != 0 {
		t.Fatalf("the first pass logged %q as %v, want no line: its own bound ended the listing of the jobs", unlisted, lines)
	}
	asked := len(runs.windows(0))

	advance(Interval)
	h.pass()
	if next, from := runs.windows(asked), start.Add(Interval-CIResultsSweepReach); len(next) == 0 || !next[0].since.Equal(from) {
		t.Fatalf("the second pass asked for %v, want windows from %s, where the sweep the bound cut short began", next, from)
	}
	if listed := h.github.countPath(jobsRead(8002, 1)); listed != 2 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times, want 2: one at each pass", listed)
	}
}

// TestAReRunIsQueuedFromItsOwnStart: a re-run keeps its run's creation time and starts its own
// queue time, run_started_at. A run created 8 days ago whose second attempt GitHub has held queued
// with no job for 2 hours holds the sweep's position at the run's creation, and no pass lists the
// attempt's jobs. The control is the same attempt queued for 2 days: the first pass lists its jobs
// once and moves past it, and the next pass lists from the watermark's floor.
func TestAReRunIsQueuedFromItsOwnStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued time.Duration
		holds  bool
		jobs   int
	}{
		{name: "for 2 hours", queued: 2 * time.Hour, holds: true},
		{name: "for 2 days", queued: 48 * time.Hour, jobs: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "completed", created)
			runs.requeue(8002, 2, start.Add(-row.queued))
			runs.withoutJobs(8002)

			h.pass()
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			from := start.Add(Interval - CIResultsRetention)
			if row.holds {
				from = created
			}
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(from) {
				t.Fatalf("the second pass asked for %v, want windows from %s", next, from)
			}
			if listed := h.github.countPath(jobsRead(8002, 2)); listed != row.jobs {
				t.Fatalf("the passes listed the jobs of run 8002's second attempt %d times, want %d", listed, row.jobs)
			}
		})
	}
}

// TestARunLeftQueuedThatGitHubNoLongerHoldsHoldsNothing: GitHub answers 404 for the jobs of a run
// deleted since a listing named it. A run listed queued since 8 days ago whose jobs GitHub answers
// so holds neither the sweep nor the watermark, counts as not found and not failed, is named with
// that reason, and the next day's sweep, which lists it again, asks GitHub for its jobs no more.
// GitHub's 500 to that read is the control: the run holds the listing at its creation, as a run
// whose read failed does, the read counts as failed, and each pass that lists the run asks again.
func TestARunLeftQueuedThatGitHubNoLongerHoldsHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status           int
		holds            bool
		notFound, failed int
		jobs             int
	}{
		{status: http.StatusNotFound, notFound: 1, jobs: 1},
		{status: http.StatusInternalServerError, holds: true, failed: 1, jobs: 3},
	} {
		t.Run(http.StatusText(row.status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			stuck := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", stuck)
			h.github.answerStatus(jobsRead(8002, 1), row.status)

			h.pass()
			first := h.passLine()
			asked := len(runs.windows(0))

			advance(Interval)
			h.pass()
			next := runs.windows(asked)
			if holds := len(next) > 0 && next[0].since.Equal(stuck); holds != row.holds {
				t.Fatalf("the second pass asked for %v: run 8002, created %s, holds the listing %v, want %v", next, stuck, holds, row.holds)
			}
			if abandoned, notFound, failed := number(t, first, "ci_results_runs_abandoned"), number(t, first, "ci_results_runs_not_found"), number(t, first, "ci_results_runs_failed"); abandoned != 0 || notFound != row.notFound || failed != row.failed {
				t.Fatalf("the first pass line counts %d runs abandoned, %d not found and %d failed, want none, %d and %d: %v", abandoned, notFound, failed, row.notFound, row.failed, first)
			}

			advance(CIResultsSweepInterval)
			h.pass()
			if listed := h.github.countPath(jobsRead(8002, 1)); listed != row.jobs {
				t.Fatalf("the three passes listed the jobs of run 8002 %d times, want %d", listed, row.jobs)
			}
			lines := h.lines(skippedLine)
			if named := len(lines) == 1 && lines[0]["reason"] == "run_not_found" && lines[0]["run_id"] == float64(8002); named != (row.notFound == 1) {
				t.Fatalf("the passes logged %q as %v; one line with the reason run_not_found %v, want %v", skippedLine, lines, named, row.notFound == 1)
			}
		})
	}
}
