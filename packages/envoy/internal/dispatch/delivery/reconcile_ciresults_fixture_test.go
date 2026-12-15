package delivery

import (
	"context"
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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The repair's bounds, written apart from the CIResults* constants and the owed reads' own so that
// a change of a constant fails a test. A report can be fresh until a rerun started on day 30,
// running 35 days, with its report kept 7 days; an owed read waits two passes after the first read
// that left it owed; an owed listing's window is the day before the run's completion.
const (
	repairReportReach  = (30 + 35 + 7) * 24 * time.Hour
	repairFirstBackoff = 2 * ReconcileInterval
	repairBackoffLimit = 6 * time.Hour
	repairWindowReach  = 24 * time.Hour
	repairReadsPerPass = 100
	repairProject      = "CIR1"
)

type repairWindow struct{ since, until time.Time }

type repairRequest struct {
	path, route string
	limited     bool
}

// repairGitHub adds a windowed, multi-run listing of CI-results runs to delivery's App fixture.
// Reports, spec files, workflow, zip and storage reuse ci_results_test.go and github_runs_test.go
// rather than a second report format.
type repairGitHub struct {
	mu       sync.Mutex
	runs     map[int64]map[string]any
	asked    []repairWindow
	requests []repairRequest
	statuses map[string]int
	limits   map[string]int
	fake     *fakeGitHub
	client   *githubapp.Client
	now      func() time.Time
}

func newRepairGitHub(t *testing.T, now func() time.Time) *repairGitHub {
	t.Helper()
	fake := newFakeGitHub(t)
	g := &repairGitHub{
		runs: map[int64]map[string]any{}, statuses: map[string]int{}, limits: map[string]int{},
		fake: fake, now: now,
	}
	answerGitHub(t, fake, nil)
	zipped := zipOf(t, [2]string{specReportFile, goTestReport(t, [2]string{"TestWidget", "pass"})})
	sum := sha256.Sum256(zipped)
	storage := artifactStorage(t, storing(zipped))
	fake.handle("GET /repos/{owner}/{repo}/actions/workflows/{file}/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var listed []map[string]any
		if r.PathValue("file") == contracts.CIResultsPath {
			asked := repairCreatedWindow(t, r.URL.Query().Get("created"))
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
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if page < 1 || size < 1 {
			refuseRequest(t, w, "invalid listing pagination: %s", r.URL)
			return
		}
		from := min((page-1)*size, len(listed))
		mustEncode(t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed[from:min(from+size, len(listed))]})
	})
	fake.handle("GET /repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		run, held := g.runs[id]
		if !held {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mustEncode(t, w, run)
	})
	fake.handle("GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		attempt, _ := strconv.Atoi(r.PathValue("attempt"))
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"id": ciResultsCheckRun, "name": "go-checks", "status": "completed", "conclusion": "success", "run_attempt": attempt, "head_sha": ciResultsHead,
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", deliveryRepo, ciResultsCheckRun),
		}}})
	})
	fake.handle("GET /repos/{owner}/{repo}/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		latest, _ := g.runs[id]["run_attempt"].(int)
		artifacts := []map[string]any{}
		for attempt := 1; attempt <= latest; attempt++ {
			name := fmt.Sprintf("spec-report--go-checks--%d", attempt)
			if asked := r.URL.Query().Get("name"); asked != "" && asked != name {
				continue
			}
			artifacts = append(artifacts, map[string]any{
				"id": int64(attempt)*100000 + id, "name": name, "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]),
				"expired": false, "workflow_run": map[string]any{"id": id, "head_sha": ciResultsHead},
			})
		}
		mustEncode(t, w, map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
	})
	fake.handle("GET /repos/{owner}/{repo}/actions/artifacts/{id}/zip", redirectTo(storage))
	fake.handle("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != ciResultsHead+":"+specresults.Dir {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		var entries []map[string]any
		for _, name := range slices.Sorted(maps.Keys(ciResultsSpecFiles)) {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(ciResultsSpecFiles[name])})
		}
		mustEncode(t, w, map[string]any{"sha": "tree-" + ciResultsHead, "truncated": false, "tree": entries})
	})
	fake.handle("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		content, held := ciResultsSpecFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
		if !held {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mustEncode(t, w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	fake.handle("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("path") != contracts.CIResultsPath || r.URL.Query().Get("ref") != ciResultsHead {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mustEncode(t, w, map[string]any{"type": "file", "path": contracts.CIResultsPath, "size": len(ciResultsWorkflow), "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString([]byte(ciResultsWorkflow))})
	})
	return g
}

func (g *repairGitHub) serve(w http.ResponseWriter, r *http.Request) {
	_, route := g.fake.mux.Handler(r)
	g.mu.Lock()
	limited := g.limits[r.URL.Path] > 0
	if limited {
		g.limits[r.URL.Path]--
	}
	status := g.statuses[r.URL.Path]
	g.requests = append(g.requests, repairRequest{path: r.URL.Path, route: route, limited: limited})
	g.mu.Unlock()
	if limited {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "90")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return
	}
	g.fake.mux.ServeHTTP(w, r)
}

func (g *repairGitHub) add(id int64, status string) {
	g.addAt(id, status, g.now().UTC().Add(-time.Hour))
}

func (g *repairGitHub) addAt(id int64, status string, created time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := created.UTC().Format(time.RFC3339)
	g.runs[id] = map[string]any{
		"id": id, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "schedule", "status": status, "conclusion": "success",
		"head_branch": "main", "head_sha": ciResultsHead, "created_at": at, "updated_at": at,
		"repository": map[string]any{"full_name": "Acme/Widgets"}, "referenced_workflows": []any{},
	}
}

func (g *repairGitHub) setStatus(id int64, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["status"] = status
}

func (g *repairGitHub) rerun(id int64, attempt int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["run_attempt"], g.runs[id]["status"] = attempt, "completed"
}

func (g *repairGitHub) answerStatus(path string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[path] = status
}

func (g *repairGitHub) rateLimitNext(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.limits[path]++
}

func (g *repairGitHub) windows(from int) []repairWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked[from:])
}

func (g *repairGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (g *repairGitHub) since(from int) []repairRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests[from:])
}

func (g *repairGitHub) countPath(from int, path string) int {
	count := 0
	for _, request := range g.since(from) {
		if request.path == path {
			count++
		}
	}
	return count
}

func (g *repairGitHub) pages(from int) int {
	count := 0
	for _, request := range g.since(from) {
		if request.route == "GET /repos/{owner}/{repo}/actions/workflows/{file}/runs" {
			count++
		}
	}
	return count
}

// reads counts the completed calls of the run-read endpoint, a rate-limited one apart: the HTTP
// requests that read a run.
func (g *repairGitHub) reads(from int) int {
	count := 0
	for _, request := range g.since(from) {
		if request.route == "GET /repos/{owner}/{repo}/actions/runs/{id}" && !request.limited {
			count++
		}
	}
	return count
}

func repairCreatedWindow(t *testing.T, created string) repairWindow {
	t.Helper()
	since, until, found := strings.Cut(created, "..")
	start, err := time.Parse(time.RFC3339, since)
	end, endErr := time.Parse(time.RFC3339, until)
	if !found || err != nil || endErr != nil {
		t.Errorf("created=%q is no window: %v, %v", created, err, endErr)
	}
	return repairWindow{since: start, until: end}
}

func repairRunRead(id int64) string {
	return fmt.Sprintf("/repos/%s/actions/runs/%d", deliveryRepo, id)
}

func repairListing(path string) string {
	return "/repos/" + deliveryRepo + "/actions/workflows/" + path + "/runs"
}

// repairRig calls the real delivery pass on storetest's database clone. Its
// moments are independent of its fake waits, so driving request pacing or page
// retries cannot move the moment a later pass finds an owed read due at.
type repairRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	github     *repairGitHub
	reconciler *Reconcile
	moments    *clocktest.Fake
	waits      *clocktest.Fake
	recorder   *readRecorder
	lastSent   int
	attempts   []recordedRead
}

func newRepairRig(t *testing.T) *repairRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, repairProject, "CI results repair", deliveryRepo)
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	h := &repairRig{t: t, ctx: ctx, pool: pool, moments: clocktest.New(start), waits: clocktest.New(start), recorder: &readRecorder{}}
	h.github = newRepairGitHub(t, h.moments.Now)
	h.restart()
	return h
}

func (h *repairRig) restart() {
	h.t.Helper()
	h.github.client = newAppClient(h.t, githubtest.Spec{Handle: h.github.serve})
	h.useClient(h.github.client)
}

func (h *repairRig) useClient(client *githubapp.Client) {
	h.t.Helper()
	h.reconciler = NewReconcile(h.pool, client, events.NewBroker(), NewAttributor()).RecordGitHubReads(h.recorder.record)
	h.reconciler.clock = clocktest.WithNow(h.waits, h.moments.Now)
	// pass moves h.waits past each deadline armed on it (movePastPageRetries), so the repair's
	// production bound would end the repair at whatever moment the move found it armed. The rig's
	// passes run the repair with no end; passAtRepairBound arms the production bound on a clock
	// that moves only through the pass's own pauses.
	h.reconciler.ciResultsDeadline = clock.DeadlineAt(time.Time{}, false)
}

func (h *repairRig) pass() {
	h.t.Helper()
	h.lastSent = h.github.count()
	movePastPageRetries(h.t, h.waits, func() { h.reconciler.runOnce(h.ctx) })
	h.attempts = h.recorder.take()
}

func (h *repairRig) advance(by time.Duration) { h.moments.Advance(by) }

func (h *repairRig) readOf(id int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	return h.readOfAttempt(id, 1)
}

func (h *repairRig) readOfAttempt(id, attempt int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	stored, found, err := specresults.ReadOf(h.ctx, h.pool, specresults.RunKey{Repository: deliveryRepo, RunID: id, Attempt: attempt})
	if err != nil {
		h.t.Fatalf("ReadOf: %v", err)
	}
	return stored, found
}

func (h *repairRig) requireReads(want int) {
	h.t.Helper()
	if got := h.github.reads(h.lastSent); got != want {
		h.t.Fatalf("the pass read %d CI-results runs, want %d", got, want)
	}
}

func (h *repairRig) requireRecorded(ids ...int64) {
	h.t.Helper()
	for _, id := range ids {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 || stored.Project != repairProject {
			h.t.Fatalf("the record of run %d's read = %+v, %v; want recorded for CIR1 with 1 result", id, stored, found)
		}
	}
}

func (h *repairRig) requireAttempt(succeeded bool, cause string) {
	h.t.Helper()
	if len(h.attempts) != 1 || h.attempts[0].succeeded != succeeded || !strings.Contains(h.attempts[0].cause, cause) {
		h.t.Fatalf("the pass recorded %+v, want one GitHub-read attempt with succeeded=%v and cause holding %q", h.attempts, succeeded, cause)
	}
}

// deliver hands the GitHub intake payload, a workflow envelope, as the intake routes one
// (Intake.route), with no delivery settings: its reader of CI-results runs reads the rig's GitHub,
// waits between its tries on the rig's waits, and takes its moment from the rig's moments, as the
// rig's reconcile does. It answers route's error.
func (h *repairRig) deliver(payload string) error {
	h.t.Helper()
	tuning := tuningFor(h.t)
	tuning.clock = clocktest.WithNow(h.waits, h.moments.Now)
	intake := newIntake(tuning, nil, h.pool, nil, h.github.client, events.NewBroker(), nil, NewAttributor())
	var err error
	movePastPageRetries(h.t, h.waits, func() { _, err = intake.route(h.ctx, nil, &contracts.Envelope{Payload: payload}) })
	return err
}

// repairEnvelope is the listener's envelope of a completed run of ci-results.yaml of the rig's
// repository, naming runID and attempt as given, and updated, GitHub's time of the run's
// completion: every member a string, as contracts.GithubEnvelopes writes one.
func repairEnvelope(t *testing.T, runID, attempt string, updated time.Time) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "repo": deliveryRepo, "path": contracts.CIResultsPath, "event": "schedule",
		"branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success", "head_sha": ciResultsHead,
		"run_id": runID, "run_attempt": attempt, "updated_at": updated.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the workflow envelope: %v", err)
	}
	return string(encoded)
}

// owedRuns is each read of a run ci_results_runs_owed holds, as "<run id> <attempt> <reads>",
// by run and attempt.
func (h *repairRig) owedRuns() []string {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `select run_id || ' ' || attempt || ' ' || reads from ci_results_runs_owed order by run_id, attempt`)
	if err != nil {
		h.t.Fatalf("read the owed CI-results runs: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatalf("read the owed CI-results runs: %v", err)
	}
	return owed
}

// owedListings is each listing ci_results_listings_owed holds, as "<workflow path> <created since>
// <created until> <reads>", the times in RFC 3339 UTC, by the end of the window.
func (h *repairRig) owedListings() []string {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `select workflow_path, created_since, created_until, reads from ci_results_listings_owed order by created_until`)
	if err != nil {
		h.t.Fatalf("read the owed listings of CI-results runs: %v", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var path string
		var since, until time.Time
		var reads int64
		err := row.Scan(&path, &since, &until, &reads)
		return fmt.Sprintf("%s %s %s %d", path, since.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339), reads), err
	})
	if err != nil {
		h.t.Fatalf("read the owed listings of CI-results runs: %v", err)
	}
	return owed
}

// oweRunAt owes the read of attempt of run id of the rig's repository from at, as the intake owes
// one after its read failed.
func (h *repairRig) oweRunAt(id, attempt int64, at time.Time) {
	h.t.Helper()
	if err := oweCIResultsRun(h.ctx, h.pool, specresults.RunKey{Repository: deliveryRepo, RunID: id, Attempt: attempt}, at); err != nil {
		h.t.Fatalf("owe the read of run %d attempt %d: %v", id, attempt, err)
	}
}

// oweRun owes the read of attempt of run id from the rig's moment.
func (h *repairRig) oweRun(id, attempt int64) {
	h.t.Helper()
	h.oweRunAt(id, attempt, h.moments.Now())
}

// oweListing owes, from the rig's moment, a listing of the runs of path of the rig's repository
// over the window an envelope that names no run and gives completed as its run's completion owes
// (ciResultsOwedWindow), and answers that window.
func (h *repairRig) oweListing(path string, completed time.Time) repairWindow {
	h.t.Helper()
	since, until := ciResultsOwedWindow(completed.UTC().Format(time.RFC3339), h.moments.Now())
	if err := oweCIResultsListing(h.ctx, h.pool, deliveryRepo, path, since, until, h.moments.Now()); err != nil {
		h.t.Fatalf("owe a listing of the %s runs created from %s to %s: %v", path, since, until, err)
	}
	return repairWindow{since: since, until: until}
}

// listedThrough is the listed_through of the owed listing of path of the rig's repository, and
// whether it holds one.
func (h *repairRig) listedThrough(path string) (time.Time, bool) {
	h.t.Helper()
	var through *time.Time
	if err := h.pool.QueryRow(h.ctx, `select listed_through from ci_results_listings_owed where repository = $1 and workflow_path = $2`,
		deliveryRepo, path).Scan(&through); err != nil {
		h.t.Fatalf("read how far the owed listing of %s got: %v", path, err)
	}
	if through == nil {
		return time.Time{}, false
	}
	return *through, true
}
