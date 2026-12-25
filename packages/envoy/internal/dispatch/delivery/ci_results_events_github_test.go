package delivery

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const ciEventsRepoPath = "/repos/" + deliveryRepo

const ciEventsReportRetention = 7 * 24 * time.Hour

var ciEventsRunRead = regexp.MustCompile(`^` + regexp.QuoteMeta(ciEventsRepoPath) + `/actions/runs/(\d+)$`)

type ciEventsRequest struct {
	path, created string
	paused        time.Duration
}

type ciEventsGitHub struct {
	t       *testing.T
	fake    *fakeGitHub
	client  *githubapp.Client
	report  []byte
	storage string

	mu        sync.Mutex
	runs      map[int64]map[string]any
	jobless   map[int64]bool
	statuses  map[string]int
	holds     map[string]time.Duration
	requests  []ciEventsRequest
	specFiles map[string]string
}

func newCIEventsGitHub(t *testing.T) *ciEventsGitHub {
	t.Helper()
	g := &ciEventsGitHub{t: t, fake: newFakeGitHub(t), runs: map[int64]map[string]any{}, jobless: map[int64]bool{}, statuses: map[string]int{},
		holds: map[string]time.Duration{}, specFiles: maps.Clone(ciResultsSpecFiles)}
	g.report = zipOf(t, [2]string{specReportFile, goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestGadget", "fail"})})
	g.storage = artifactStorage(t, storing(g.report))
	answerGitHub(t, g.fake, nil)
	g.fake.handle("GET "+ciEventsRepoPath+"/actions/workflows/{workflow}/runs", g.listRuns)
	g.fake.handle("GET "+ciEventsRepoPath+"/actions/runs/{run_id}", g.readRun)
	g.fake.handle("GET "+ciEventsRepoPath+"/actions/runs/{run_id}/attempts/{attempt}/jobs", g.listJobs)
	g.fake.handle("GET "+ciEventsRepoPath+"/actions/runs/{run_id}/artifacts", g.listArtifacts)
	g.fake.handle("GET "+ciEventsRepoPath+"/actions/artifacts/{id}/zip", g.download(redirectTo(g.storage)))
	g.fake.handle("GET "+ciEventsRepoPath+"/git/trees/{ref}", g.readTree)
	g.fake.handle("GET "+ciEventsRepoPath+"/git/blobs/{sha}", g.readBlob)
	g.fake.handle("GET "+ciEventsRepoPath+"/contents/{path...}", g.readContents)
	g.client = newAppClient(t, githubtest.Spec{Record: g.record, Handle: g.serve})
	return g
}

func (g *ciEventsGitHub) addRun(id int64, status string, created time.Time) {
	at := created.UTC().Format(time.RFC3339)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id] = map[string]any{
		"id": id, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "schedule", "head_branch": "main",
		"head_sha": ciResultsHead, "created_at": at, "updated_at": at,
		"repository": map[string]any{"full_name": deliveryRepo}, "referenced_workflows": []any{},
	}
	g.setStatusLocked(id, status)
}

func (g *ciEventsGitHub) setStatus(id int64, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setStatusLocked(id, status)
}

func (g *ciEventsGitHub) setStatusLocked(id int64, status string) {
	g.runs[id]["status"], g.runs[id]["conclusion"] = status, nil
	if status == "completed" {
		g.runs[id]["conclusion"] = "success"
	}
}

func (g *ciEventsGitHub) queue(id int64, attempt int, started time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setStatusLocked(id, "queued")
	g.runs[id]["run_attempt"], g.runs[id]["run_started_at"] = attempt, started.UTC().Format(time.RFC3339)
}

func (g *ciEventsGitHub) withoutJobs(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobless[id] = true
}

func (g *ciEventsGitHub) rerun(id int64, attempt int, started, completed time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setStatusLocked(id, "completed")
	g.runs[id]["run_attempt"] = attempt
	g.runs[id]["run_started_at"], g.runs[id]["updated_at"] = started.UTC().Format(time.RFC3339), completed.UTC().Format(time.RFC3339)
}

func (g *ciEventsGitHub) addSpecFiles(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range n {
		word := []byte(fmt.Sprintf("%04d", i))
		for k := range word {
			word[k] += 'a' - '0'
		}
		g.specFiles[fmt.Sprintf("extra-%04d.yaml", i)] = ciResultsCheck(fmt.Sprintf("extra-%s-passes", word), fmt.Sprintf("TestExtra%04d", i), "lint-checks", "extra")
	}
}

func jobsPath(id int64, attempt int) string {
	return fmt.Sprintf("%s/actions/runs/%d/attempts/%d/jobs", ciEventsRepoPath, id, attempt)
}

func (g *ciEventsGitHub) answer(path string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if status == 0 {
		delete(g.statuses, path)
		return
	}
	g.statuses[path] = status
}

func (g *ciEventsGitHub) hold(path string, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds[path] = d
}

func runPath(id int64) string {
	return fmt.Sprintf("%s/actions/runs/%d", ciEventsRepoPath, id)
}

func listingPath(workflow string) string {
	return ciEventsRepoPath + "/actions/workflows/" + workflow + "/runs"
}

func (g *ciEventsGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, ciEventsRequest{path: r.URL.Path, created: r.URL.Query().Get("created")})
}

const ciEventsPause = "pause"

func (g *ciEventsGitHub) notePause(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, ciEventsRequest{path: ciEventsPause, paused: d})
}

func (g *ciEventsGitHub) pacing(from int, pace time.Duration) string {
	var shape strings.Builder
	for _, request := range g.since(from) {
		switch {
		case request.path == ciEventsPause && request.paused == pace:
			shape.WriteString("P")
		case request.path == ciEventsPause:
			shape.WriteString("S")
		default:
			shape.WriteString("U")
		}
	}
	return shape.String()
}

func (g *ciEventsGitHub) readsOf(from int) []int64 {
	var read []int64
	for _, request := range g.since(from) {
		if id := ciEventsRunRead.FindStringSubmatch(request.path); id != nil {
			runID, _ := strconv.ParseInt(id[1], 10, 64)
			read = append(read, runID)
		}
	}
	return read
}

func (g *ciEventsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	status, held := g.statuses[r.URL.Path], g.holds[r.URL.Path]
	g.mu.Unlock()
	if held > 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(held):
		}
		status = http.StatusServiceUnavailable
	}
	if status != 0 {
		w.WriteHeader(status)
		mustEncode(g.t, w, map[string]any{"message": http.StatusText(status)})
		return
	}
	g.fake.mux.ServeHTTP(w, r)
}

func (g *ciEventsGitHub) sent() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (g *ciEventsGitHub) since(from int) []ciEventsRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests[from:])
}

func (g *ciEventsGitHub) count(path string) int {
	asked := 0
	for _, request := range g.since(0) {
		if request.path == path {
			asked++
		}
	}
	return asked
}

func (g *ciEventsGitHub) runRequests(from int) []string {
	var named []string
	for _, request := range g.since(from) {
		if workflow, listed := ciEventsListing(request.path); listed {
			named = append(named, "list "+workflow)
		} else if id := ciEventsRunRead.FindStringSubmatch(request.path); id != nil {
			named = append(named, "read run "+id[1])
		}
	}
	slices.Sort(named)
	return named
}

func (g *ciEventsGitHub) askedAbout(from int, id int64) []string {
	var named []string
	for _, request := range g.since(from) {
		if request.path == runPath(id) || strings.HasPrefix(request.path, runPath(id)+"/") {
			named = append(named, request.path)
		}
	}
	return named
}

func (g *ciEventsGitHub) ciResultsRequests(from int) []string {
	var named []string
	for _, request := range g.since(from) {
		workflow, _ := strings.CutPrefix(request.path, ciEventsRepoPath+"/actions/workflows/")
		if contracts.IsCIResultsPath(strings.TrimSuffix(workflow, "/runs")) || request.path == "/app/installations" ||
			slices.ContainsFunc([]string{"/actions/runs/", "/actions/artifacts/", "/git/", "/contents/"}, func(under string) bool {
				return strings.HasPrefix(request.path, ciEventsRepoPath+under)
			}) {
			named = append(named, request.path)
		}
	}
	return named
}

func (g *ciEventsGitHub) listingsOutside(from int, since, until time.Time) []string {
	earliest := since.Add(-65 * 24 * time.Hour)
	if floor := until.Add(-72 * 24 * time.Hour); floor.After(earliest) {
		earliest = floor
	}
	var outside []string
	for _, request := range g.since(from) {
		if _, listed := ciEventsListing(request.path); !listed {
			continue
		}
		start, end, ok := ciEventsWindow(request.created)
		if !ok || start.Before(earliest) || end.After(until) {
			outside = append(outside, request.path+"?created="+request.created)
		}
	}
	return outside
}

func ciEventsListing(path string) (workflow string, listed bool) {
	rest, under := strings.CutPrefix(path, ciEventsRepoPath+"/actions/workflows/")
	if workflow, listed = strings.CutSuffix(rest, "/runs"); !under || !listed || !contracts.IsCIResultsPath(workflow) {
		return "", false
	}
	return workflow, true
}

func ciEventsWindow(created string) (since, until time.Time, ok bool) {
	from, to, found := strings.Cut(created, "..")
	since, sinceErr := time.Parse(time.RFC3339, from)
	until, untilErr := time.Parse(time.RFC3339, to)
	return since, until, found && sinceErr == nil && untilErr == nil
}

func (g *ciEventsGitHub) listRuns(w http.ResponseWriter, r *http.Request) {
	since, until, ok := ciEventsWindow(r.URL.Query().Get("created"))
	if !ok {
		g.t.Errorf("a listing of %s asked created=%q, which is no window", r.PathValue("workflow"), r.URL.Query().Get("created"))
		http.Error(w, `{"message":"Validation Failed"}`, http.StatusUnprocessableEntity)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	listed := []map[string]any{}
	for _, id := range slices.Backward(slices.Sorted(maps.Keys(g.runs))) {
		run := g.runs[id]
		created, err := time.Parse(time.RFC3339, run["created_at"].(string))
		if err != nil {
			g.t.Errorf("run %d's created_at: %v", id, err)
		}
		if run["path"] == r.PathValue("workflow") && !created.Before(since) && !created.After(until) {
			listed = append(listed, run)
		}
	}
	perPage, err := strconv.Atoi(r.URL.Query().Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = 30
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	from := min((page-1)*perPage, len(listed))
	if from+perPage < len(listed) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	mustEncode(g.t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed[from:min(from+perPage, len(listed))]})
}

func (g *ciEventsGitHub) readRun(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
	g.mu.Lock()
	defer g.mu.Unlock()
	run, held := g.runs[id]
	if !held {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(g.t, w, map[string]any{"message": "Not Found"})
		return
	}
	mustEncode(g.t, w, run)
}

func ciEventsCheckRun(id int64) int64 { return 600000 + id }

func ciEventsArtifact(id int64) int64 { return 900000 + id }

func (g *ciEventsGitHub) listJobs(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
	attempt, _ := strconv.Atoi(r.PathValue("attempt"))
	checkRun := ciEventsCheckRun(id)
	g.mu.Lock()
	jobless := g.jobless[id]
	g.mu.Unlock()
	if jobless {
		mustEncode(g.t, w, map[string]any{"total_count": 0, "jobs": []map[string]any{}})
		return
	}
	mustEncode(g.t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
		"id": checkRun, "name": "go-checks", "status": "completed", "conclusion": "success", "run_attempt": attempt, "head_sha": ciResultsHead,
		"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", deliveryRepo, checkRun),
	}}})
}

func (g *ciEventsGitHub) download(stored http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		g.mu.Lock()
		run, held := g.runs[id-ciEventsArtifact(0)]
		expired := held && g.reportExpiredLocked(run)
		g.mu.Unlock()
		if expired {
			w.WriteHeader(http.StatusGone)
			mustEncode(g.t, w, map[string]any{"message": "Artifact has expired"})
			return
		}
		stored(w, r)
	}
}

func (g *ciEventsGitHub) reportExpiredLocked(run map[string]any) bool {
	uploaded, err := time.Parse(time.RFC3339, run["updated_at"].(string))
	if err != nil {
		g.t.Errorf("run %v's updated_at: %v", run["id"], err)
		return false
	}
	return time.Since(uploaded) > ciEventsReportRetention
}

func (g *ciEventsGitHub) listArtifacts(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
	attempt, expired := 1, false
	g.mu.Lock()
	if run, held := g.runs[id]; held {
		if latest, ok := run["run_attempt"].(int); ok {
			attempt = latest
		}
		expired = g.reportExpiredLocked(run)
	}
	g.mu.Unlock()
	name := fmt.Sprintf("spec-report--go-checks--%d", attempt)
	listed := []map[string]any{}
	if asked := r.URL.Query().Get("name"); asked == "" || asked == name {
		sum := sha256.Sum256(g.report)
		artifact := ciEventsArtifact(id)
		listed = append(listed, map[string]any{
			"id": artifact, "name": name, "size_in_bytes": len(g.report), "digest": "sha256:" + hex.EncodeToString(sum[:]), "expired": expired,
			"archive_download_url": fmt.Sprintf("https://api.github.com/repos/%s/actions/artifacts/%d/zip", deliveryRepo, artifact),
			"workflow_run":         map[string]any{"id": id, "head_sha": ciResultsHead},
		})
	}
	mustEncode(g.t, w, map[string]any{"total_count": len(listed), "artifacts": listed})
}

func (g *ciEventsGitHub) readTree(w http.ResponseWriter, r *http.Request) {
	if commit, dir, _ := strings.Cut(r.PathValue("ref"), ":"); commit != ciResultsHead || dir != specresults.Dir {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(g.t, w, map[string]any{"message": "Not Found"})
		return
	}
	var entries []map[string]any
	g.mu.Lock()
	for _, name := range slices.Sorted(maps.Keys(g.specFiles)) {
		entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(g.specFiles[name])})
	}
	g.mu.Unlock()
	mustEncode(g.t, w, map[string]any{"sha": "tree-" + ciResultsHead, "truncated": false, "tree": entries})
}

func (g *ciEventsGitHub) readBlob(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	content, held := g.specFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
	g.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(g.t, w, map[string]any{"message": "Not Found"})
		return
	}
	mustEncode(g.t, w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
}

func (g *ciEventsGitHub) readContents(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("path") != contracts.CIResultsPath || r.URL.Query().Get("ref") != ciResultsHead {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(g.t, w, map[string]any{"message": "Not Found"})
		return
	}
	mustEncode(g.t, w, map[string]any{"type": "file", "path": contracts.CIResultsPath, "size": len(ciResultsWorkflow), "encoding": "base64",
		"content": base64.StdEncoding.EncodeToString([]byte(ciResultsWorkflow))})
}
