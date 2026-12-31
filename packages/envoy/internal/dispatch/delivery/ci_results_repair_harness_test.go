package delivery

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const (
	rowRepository    = "acme/widgets"
	gitHubOwner      = "Acme"
	gitHubRepository = gitHubOwner + "/Widgets"
	repositoryID     = 4242
)

var harnessStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

type harness struct {
	t          *testing.T
	ctx        context.Context
	github     *repairGitHub
	pool       *store.Pool
	logs       *logtest.Buffer
	reconciler *CIResultsRepair
	reconcile  *Reconcile
	bound      *clocktest.Fake
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	logs := &logtest.Buffer{}
	limits := ratelimit.New(pool)
	github := newRepairGitHub(t)
	client := github.client(limits)
	h := &harness{
		t:      t,
		ctx:    ctx,
		github: github,
		pool:   pool,
		logs:   logs,
		reconciler: &CIResultsRepair{
			Pool:   pool,
			GitHub: client,
			Limits: limits,
			Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Pace:   0,
			now:    func() time.Time { return harnessStart },
		},
		reconcile: NewReconcile(pool, client, events.NewBroker(), NewAttributor()),
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the CI-results repair logged:\n%s", logs.String())
		}
	})
	return h
}

func (h *harness) clockAt(start time.Time) (advance func(time.Duration)) {
	now := start
	h.reconciler.now = func() time.Time { return now }
	return func(by time.Duration) { now = now.Add(by) }
}

func (h *harness) boundByTheTest() {
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = checkedPassClock{Clock: h.bound, h: h}
	h.reconcile.clock = h.bound
}

type checkedPassClock struct {
	clock.Clock
	h *harness
}

func (c checkedPassClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	bound := c.h.reconcile.passTimeout()
	if want := c.Clock.Now().Add(bound / CIResultsShare); !at.Equal(want) {
		c.h.t.Errorf("the repair bound itself at %s, want %s: a fifth of its pass's bound, %s, after the pass began", at, want, bound)
	}
	return c.Clock.WithDeadline(ctx, at)
}

func (h *harness) boundEndsAtTheStall() {
	h.boundByTheTest()
	h.github.atStall(h.endBound)
}

func (h *harness) endBound() {
	armed, moved := h.bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
	if !moved {
		h.t.Errorf("the test ended the pass's bound with %d deadlines pending, want the pass's own and any probe's inside it: %v", len(armed), armed)
	}
}

func (h *harness) pass() {
	h.t.Helper()
	h.reconcile.WithCIResults(h.reconciler).runOnce(h.ctx)
}

func (h *harness) projectDefault(repository string) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, 'CI results repair', 'alice', $2)
	`, fmt.Sprintf("CIR%d", h.projects()+1), repository); err != nil {
		h.t.Fatalf("make %s a project's default repository: %v", repository, err)
	}
}

func (h *harness) projects() int {
	h.t.Helper()
	var count int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from projects`).Scan(&count); err != nil {
		h.t.Fatalf("count the projects: %v", err)
	}
	return count
}

func (h *harness) lines(msg string) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	for _, text := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		if text == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			h.t.Fatalf("a log line is not JSON: %v\n%s", err, text)
		}
		if fields["msg"] == msg {
			found = append(found, fields)
		}
	}
	return found
}

func (h *harness) passLine() map[string]any {
	h.t.Helper()
	lines := h.lines("dispatch: CI-results repair pass")
	if len(lines) == 0 {
		h.t.Fatalf("no pass line was logged:\n%s", h.logs.String())
	}
	return lines[len(lines)-1]
}

func (h *harness) logged(text string) bool {
	return strings.Contains(h.logs.String(), text)
}

func number(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the pass line has no %s: %v", field, line)
	}
	return int(value)
}

type repairGitHub struct {
	t   *testing.T
	mux *http.ServeMux

	mu          sync.Mutex
	installID   int64
	mints       int
	repos       map[string]repairRepository
	granted     map[string]string
	requests    []repairRequest
	limitOnce   map[string]int
	stalls      map[string]struct{}
	stalled     func()
	clock       *clocktest.Fake
	answerCodes map[string]int
	unmintable  map[string]unmintableInstallation
}

type unmintableInstallation struct {
	account   string
	suspended bool
}

type repairRepository struct {
	fullName string
	id       int64
}

type repairRequest struct {
	url   string
	route string
}

func newRepairGitHub(t *testing.T) *repairGitHub {
	t.Helper()
	f := &repairGitHub{
		t:           t,
		mux:         http.NewServeMux(),
		installID:   1,
		clock:       clocktest.New(harnessStart),
		repos:       map[string]repairRepository{},
		granted:     map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
		limitOnce:   map[string]int{},
		stalls:      map[string]struct{}{},
		answerCodes: map[string]int{},
		unmintable:  map[string]unmintableInstallation{},
	}
	f.mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		_, known := f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
		installID := f.installID
		granted := maps.Clone(f.granted)
		f.mu.Unlock()
		if !known {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		f.encode(w, map[string]any{"id": installID, "app_slug": "ci-results-repair-test", "permissions": granted})
	})
	f.mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		installation, refused := f.unmintable[r.PathValue("id")]
		f.mu.Unlock()
		if refused {
			message := "Resource not accessible by integration"
			if installation.suspended {
				message = "This installation has been suspended"
			}
			http.Error(w, fmt.Sprintf(`{"message":%q}`, message), http.StatusForbidden)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Errorf("read the access_tokens body: %v", err)
			http.Error(w, `{"message":"Problems parsing JSON"}`, http.StatusBadRequest)
			return
		}
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &asked); err != nil {
				http.Error(w, `{"message":"Problems parsing JSON"}`, http.StatusBadRequest)
				return
			}
		}
		f.mu.Lock()
		permissions := maps.Clone(f.granted)
		if len(asked.Permissions) > 0 {
			for permission, access := range asked.Permissions {
				if held := f.granted[permission]; held != access && (access != "read" || held != "write") {
					f.mu.Unlock()
					http.Error(w, `{"message":"The permissions requested are not granted to this installation."}`, http.StatusUnprocessableEntity)
					return
				}
			}
			permissions = maps.Clone(asked.Permissions)
		}
		f.mints++
		token := fmt.Sprintf("ghs_fake_%s_%d", r.PathValue("id"), f.mints)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		f.encode(w, map[string]any{
			"token":       token,
			"expires_at":  time.Now().Add(time.Hour).Format(time.RFC3339Nano),
			"permissions": permissions,
		})
	})
	f.mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		repository, known := f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
		f.mu.Unlock()
		if !known {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		f.encode(w, map[string]any{"full_name": repository.fullName, "id": repository.id})
	})
	f.mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		installID := f.installID
		granted := maps.Clone(f.granted)
		unmintable := maps.Clone(f.unmintable)
		f.mu.Unlock()
		if r.URL.Query().Get("page") != "1" {
			f.encode(w, []any{})
			return
		}
		installations := []any{map[string]any{
			"id": installID, "app_id": 1, "app_slug": "ci-results-repair-test",
			"account": map[string]any{"login": gitHubOwner}, "permissions": granted,
		}}
		for _, id := range slices.Sorted(maps.Keys(unmintable)) {
			number, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				f.t.Errorf("invalid installation id %q: %v", id, err)
			}
			entry := map[string]any{
				"id": number, "app_id": 1, "app_slug": "ci-results-repair-test",
				"account": map[string]any{"login": unmintable[id].account}, "permissions": granted,
			}
			if unmintable[id].suspended {
				entry["suspended_at"] = "2026-11-30T00:00:00Z"
			}
			installations = append(installations, entry)
		}
		f.encode(w, installations)
	})
	f.mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		var repositories []any
		for _, repository := range f.repos {
			repositories = append(repositories, map[string]any{"full_name": repository.fullName})
		}
		f.mu.Unlock()
		if r.URL.Query().Get("page") != "1" {
			repositories = nil
		}
		f.encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	return f
}

func (f *repairGitHub) serve(w http.ResponseWriter, r *http.Request) {
	_, route := f.mux.Handler(r)
	f.mu.Lock()
	f.requests = append(f.requests, repairRequest{url: r.URL.RequestURI(), route: route})
	limited := false
	if left := f.limitOnce[r.URL.Path]; left > 0 {
		f.limitOnce[r.URL.Path] = left - 1
		limited = true
	}
	_, stall := f.stalls[r.URL.Path]
	stalled := f.stalled
	status := f.answerCodes[r.URL.Path]
	f.mu.Unlock()
	if stall {
		if stalled != nil {
			stalled()
		}
		<-r.Context().Done()
		return
	}
	if limited {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(f.clock.Now().Add(90*time.Second).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return
	}
	f.mux.ServeHTTP(w, r)
}

func (f *repairGitHub) encode(w http.ResponseWriter, payload any) {
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		f.t.Errorf("encode an answer: %v", err)
	}
}

func onePage[T any](w http.ResponseWriter, r *http.Request, items []T) []T {
	perPage := queryNumber(r.URL.Query(), "per_page", 30)
	page := queryNumber(r.URL.Query(), "page", 1)
	if perPage < 1 {
		perPage = 30
	}
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(items) {
		return nil
	}
	if from+perPage < len(items) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	return items[from:min(from+perPage, len(items))]
}

func queryNumber(values url.Values, name string, fallback int) int {
	number, err := strconv.Atoi(values.Get(name))
	if err != nil {
		return fallback
	}
	return number
}

func (f *repairGitHub) client(limits githubapp.Limits) *githubapp.Client {
	f.t.Helper()
	_, text := githubtest.Key(f.t)
	base := githubtest.Server(f.t, githubtest.Spec{Handle: f.serve})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ciresultsrepair", PEM: text}, base,
		githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(f.clock),
		githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t)))
	if err != nil {
		f.t.Fatalf("new client: %v", err)
	}
	if client == nil {
		f.t.Fatal("new client: got nil for a configured app")
	}
	return client
}

func (f *repairGitHub) setRepository(name, fullName string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[name] = repairRepository{fullName: fullName, id: id}
}

func (f *repairGitHub) setGrant(permissions map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = maps.Clone(permissions)
}

func (f *repairGitHub) rateLimitNext(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitOnce[path]++
}

func (f *repairGitHub) unstall(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.stalls, path)
}

func (f *repairGitHub) stall(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalls[path] = struct{}{}
}

func (f *repairGitHub) atStall(stalled func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = stalled
}

func (f *repairGitHub) answerStatus(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.answerCodes, path)
		return
	}
	f.answerCodes[path] = status
}

func (f *repairGitHub) refuseInstallationMint(id int64, account string, suspended bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmintable[strconv.FormatInt(id, 10)] = unmintableInstallation{account, suspended}
}

func (f *repairGitHub) received() []repairRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *repairGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *repairGitHub) countPath(path string) int {
	return len(f.sincePath(0, path))
}

func (f *repairGitHub) byRoute() map[string]int {
	sent := map[string]int{}
	for _, request := range f.received() {
		sent[request.route]++
	}
	return sent
}

func (f *repairGitHub) sincePath(from int, path string) []repairRequest {
	var found []repairRequest
	for _, request := range f.received()[from:] {
		if before, _, _ := strings.Cut(request.url, "?"); before == path {
			found = append(found, request)
		}
	}
	return found
}

const (
	runsHead    = "3333333333333333333333333333333333333333"
	runsPackage = "example.com/widgets"
	runsJobID   = 601
)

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
  job: go-checks
claim: The widget test passes.
procedure_text:
  - The program runs the widget test one time.
failing_example:
  - A widget test that fails.
`}

const runsWorkflow = `name: CI results
on:
  workflow_call:
  schedule:
    - cron: '23 3 * * *'
jobs:
  go-checks:
    runs-on: ubuntu-24.04
    steps:
      - run: go test ./...
`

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
	file, err := writer.Create("report.jsonl")
	if err != nil {
		t.Fatalf("create the report's zip entry: %v", err)
	}
	if _, err := file.Write(report.Bytes()); err != nil {
		t.Fatalf("write the report's zip entry: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the report's zip: %v", err)
	}
	return zipped.Bytes()
}

type ciResultsRuns struct {
	mu      sync.Mutex
	runs    map[int64]map[string]any
	jobless map[int64]bool
	states  map[string]string
	asked   []window
	now     func() time.Time
}

type window struct{ since, until time.Time }

func newCIResultsRuns(t *testing.T, h *harness) *ciResultsRuns {
	t.Helper()
	g := &ciResultsRuns{runs: map[int64]map[string]any{}, jobless: map[int64]bool{}, states: map[string]string{}, now: h.reconciler.clock}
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{file}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		state, set := g.states[r.PathValue("file")]
		g.mu.Unlock()
		if !set {
			state = "active"
		}
		h.github.encode(w, map[string]any{"id": 7001, "name": "CI results", "path": r.PathValue("file"), "state": state})
	})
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
		h.github.encode(w, map[string]any{"total_count": len(listed), "workflow_runs": onePage(w, r, listed)})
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
		h.github.encode(w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"id": runsJobID, "name": "go-checks", "status": "completed", "conclusion": "success", "run_attempt": attempt, "head_sha": runsHead,
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, runsJobID),
		}}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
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
				"expired": false, "workflow_run": map[string]any{"id": id, "head_sha": runsHead},
			})
		}
		h.github.encode(w, map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/artifacts/{id}/zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", storage)
		w.WriteHeader(http.StatusFound)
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("path") != contracts.CIResultsPath || r.URL.Query().Get("ref") != runsHead {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		h.github.encode(w, map[string]any{"type": "file", "path": contracts.CIResultsPath, "size": len(runsWorkflow), "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString([]byte(runsWorkflow))})
	})
	h.reconciler.CIResults = NewCIResults(h.pool, h.reconciler.GitHub)
	return g
}

func (g *ciResultsRuns) add(id int64, status string) {
	g.addAt(id, status, g.now().UTC().Add(-time.Hour))
}

func (g *ciResultsRuns) addAt(id int64, status string, created time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := created.UTC().Format(time.RFC3339)
	g.runs[id] = map[string]any{
		"id": id, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "schedule", "status": status, "conclusion": "success",
		"head_branch": "main", "head_sha": runsHead, "created_at": at, "updated_at": at,
		"repository": map[string]any{"full_name": gitHubRepository}, "referenced_workflows": []any{},
	}
}

func (g *ciResultsRuns) setWorkflowState(path, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.states[path] = state
}

func (g *ciResultsRuns) setStatus(id int64, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["status"] = status
}

func (g *ciResultsRuns) withoutJobs(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobless[id] = true
}

func (g *ciResultsRuns) withJobs(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.jobless, id)
}

func (g *ciResultsRuns) rerun(id int64, attempt int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["run_attempt"], g.runs[id]["status"] = attempt, "completed"
}

func (g *ciResultsRuns) requeue(id int64, attempt int, started time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id]["run_attempt"], g.runs[id]["status"] = attempt, "queued"
	g.runs[id]["run_started_at"] = started.UTC().Format(time.RFC3339)
}

func (g *ciResultsRuns) windows(from int) []window {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked[from:])
}

func afterTheRecentListing(t *testing.T, r *Reconcile, windows []window, at time.Time) []window {
	t.Helper()
	if since := at.Add(-r.tickInterval() - CIResultsRecentReach); len(windows) == 0 || !windows[0].since.Equal(since) || !windows[0].until.Equal(at) {
		t.Fatalf("the process's first pass asked for %v, want the window from %s, CIResultsRecentReach and one loop period before %s, to it first", windows, since, at)
	}
	return windows[1:]
}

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

func workflowRunRead(id int64) string {
	return fmt.Sprintf("/repos/%s/actions/runs/%d", rowRepository, id)
}

func jobsRead(id int64, attempt int) string {
	return fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs", rowRepository, id, attempt)
}

func (h *harness) readOf(id int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	return h.readOfAttempt(id, 1)
}

func (h *harness) readOfAttempt(id, attempt int64) (specresults.StoredRead, bool) {
	h.t.Helper()
	stored, found, err := specresults.ReadOf(h.ctx, h.pool, specresults.RunKey{Repository: rowRepository, RunID: id, Attempt: attempt})
	if err != nil {
		h.t.Fatalf("ReadOf: %v", err)
	}
	return stored, found
}

func runCounts(t *testing.T, line map[string]any) [6]int {
	t.Helper()
	var got [6]int
	for i, field := range []string{"listed", "read", "recorded", "refused", "pending", "failed"} {
		got[i] = number(t, line, "ci_results_runs_"+field)
	}
	return got
}
