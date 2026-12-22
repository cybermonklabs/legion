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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The repository every test of the CI-results repair reads. The row is what a project's default
// repository holds, lower-cased as it is stored; gitHubOwner and gitHubRepository are what GitHub
// itself answers with, in its own casing.
const (
	rowRepository    = "acme/widgets"
	gitHubOwner      = "Acme"
	gitHubRepository = gitHubOwner + "/Widgets"
	repositoryID     = 4242
)

// harnessStart is the moment the repair's clock of every harness stands at until a test gives it
// a clock of its own (clockAt), and where the stand-in stamps each rate limit's reset from: the
// test's own, never the wall's.
var harnessStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

// harness is one test's stack for the CI-results repair: the GitHub stand-in, a Postgres of this
// test's own with no delivery_settings row, the repair (reconciler), and the delivery reconcile
// whose pass runs it (pass).
type harness struct {
	t      *testing.T
	ctx    context.Context
	github *repairGitHub
	pool   *store.Pool
	logs   *logtest.Buffer
	// reconciler is the repair each pass runs, which a test can replace (restart).
	reconciler *CIResultsRepair
	// reconcile is the delivery reconcile whose pass runs the repair. With no delivery_settings
	// row and no head row, its pass reads GitHub only through the repair.
	reconcile *Reconcile
	// bound is the fake clock the repair arms its bound on where the test ends that bound rather
	// than the wall clock (boundByTheTest), and nil until a test asks for it.
	bound *clocktest.Fake
}

// newHarness is the whole stack: the repair on the stand-in's App client, obeying and recording
// the shared rate limits of the test's database, its clock at harnessStart and its log in the
// harness's buffer, and no reader of CI-results runs until a test mounts their reads
// (newCIResultsRuns).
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
			// A test waits for no pace.
			Pace: 0,
			now:  func() time.Time { return harnessStart },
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

// clockAt sets the repair's clock (CIResultsRepair.now) to start, and answers what moves it on.
// The passes read it on the test's own goroutine.
func (h *harness) clockAt(start time.Time) (advance func(time.Duration)) {
	now := start
	h.reconciler.now = func() time.Time { return now }
	return func(by time.Duration) { now = now.Add(by) }
}

// boundByTheTest gives the pass a fake clock: the reconcile reads its pass's start on it, and the
// repair arms its bound and its pacing on it, so the test ends that bound (endBound) and
// checkedPassClock checks that the repair bound itself at its share of the pass.
func (h *harness) boundByTheTest() {
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = checkedPassClock{Clock: h.bound, h: h}
	h.reconcile.clock = h.bound
}

// checkedPassClock is the repair's deadline clock under boundByTheTest, which fails the test
// unless the repair bound itself CIResultsShare's part of its reconcile's pass bound after the
// pass began. Nothing moves the fake between the pass's start and the repair's bound.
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

// boundEndsAtTheStall is boundByTheTest with the bound ended at the moment GitHub begins holding
// an answer back (stall): what a GitHub slower than the pass has left comes to, with no wait for
// the bound to pass.
func (h *harness) boundEndsAtTheStall() {
	h.boundByTheTest()
	h.github.atStall(h.endBound)
}

// endBound ends the bound of the pass running now: it moves the fake clock to the one deadline
// pending on it, which that pass armed as it began (boundByTheTest). It fails the test where no
// deadline is pending, which is a pass that put no bound on itself, and where more than one is.
func (h *harness) endBound() {
	armed, moved := h.bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) != 1 {
			return now, false
		}
		return armed[0], true
	})
	if !moved {
		h.t.Errorf("the test ended the pass's bound with %d deadlines pending, want the one its pass armed: %v", len(armed), armed)
	}
}

// pass runs one pass of the delivery reconcile with the harness's repair as its CI-results step.
// With no delivery_settings row it returns at the settings gate, after the head pass, the prune
// and the repair.
func (h *harness) pass() {
	h.t.Helper()
	h.reconcile.WithCIResults(h.reconciler).runOnce(h.ctx)
}

// projectDefault makes repository the default repository of a project of its own.
func (h *harness) projectDefault(repository string) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, 'CI results repair', 'alice', $2)
	`, fmt.Sprintf("CIR%d", h.projects()+1), repository); err != nil {
		h.t.Fatalf("make %s a project's default repository: %v", repository, err)
	}
}

// projects is how many projects the harness's database holds.
func (h *harness) projects() int {
	h.t.Helper()
	var count int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from projects`).Scan(&count); err != nil {
		h.t.Fatalf("count the projects: %v", err)
	}
	return count
}

// lines is the fields of every line the repair logged under msg, oldest first.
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

// passLine is the fields of the last "dispatch: CI-results repair pass" line the repair logged.
func (h *harness) passLine() map[string]any {
	h.t.Helper()
	lines := h.lines("dispatch: CI-results repair pass")
	if len(lines) == 0 {
		h.t.Fatalf("no pass line was logged:\n%s", h.logs.String())
	}
	return lines[len(lines)-1]
}

// logged reports whether any line the repair logged carries text.
func (h *harness) logged(text string) bool {
	return strings.Contains(h.logs.String(), text)
}

// number is one field of the pass line, which JSON decodes as a float.
func number(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the pass line has no %s: %v", field, line)
	}
	return int(value)
}

// repairGitHub is an httptest stand-in for the GitHub App and REST APIs a repair pass calls: the
// installation lookup and the token mint, a repository's read, and the App's installations and
// their repositories (checkApp), each request recorded with the route that answered it. A test
// mounts the reads of CI-results runs on its mux (newCIResultsRuns).
//
// Every field is held under mu, so a pass and the test may use one stand-in at once.
type repairGitHub struct {
	t   *testing.T
	mux *http.ServeMux

	mu        sync.Mutex
	installID int64
	mints     int
	// repos answers GET /repos/{owner}/{repo} and the installation lookup, keyed by the owner/repo
	// a request names, which is not always the full_name the answer gives.
	repos map[string]repairRepository
	// granted is the App installation's grant, which the installation lookup answers. A mint that
	// asks for a permission beyond it is refused, as GitHub refuses it.
	granted map[string]string
	// requests is every request the stand-in received, oldest first.
	requests []repairRequest
	// limitOnce answers that many more requests to one path as GitHub's rate limit, and no others.
	limitOnce map[string]int
	// stalls is the paths whose answer is held back until the request ends, which is how a test
	// makes GitHub slower than the pass's own bound (stall).
	stalls map[string]struct{}
	// stalled is called as the stand-in begins holding an answer back (stall), which is the
	// moment a test that ends the pass's bound itself ends it (boundEndsAtTheStall). Nil calls
	// nothing, and the answer waits for its caller's end.
	stalled func()
	// clock is the moment every reset the stand-in answers is stamped from (X-RateLimit-Reset),
	// and the clock its client reads a limit's wait against (client), so the wait a client reads
	// is exactly the one the stand-in names. It stands at harnessStart and no test moves it.
	clock *clocktest.Fake
	// answerCodes is the status one path is answered with in place of its route's answer, which
	// is how a test makes GitHub give up on or refuse that one read (answerStatus).
	answerCodes map[string]int
	// unmintable is the App's other installations, by id, each listed on its account and refusing
	// every token mint (refuseInstallationMint).
	unmintable map[string]unmintableInstallation
}

// unmintableInstallation is one installation whose token mint GitHub refuses: on account, and
// suspended or not.
type unmintableInstallation struct {
	account   string
	suspended bool
}

// repairRepository is what GET /repos/{owner}/{repo} answers: the name GitHub itself gives the
// repository and its id.
type repairRepository struct {
	fullName string
	id       int64
}

// repairRequest is one request the stand-in received: the URL is the path and query together, and
// route is the pattern of the stand-in's own mux that answered it.
type repairRequest struct {
	url   string
	route string
}

func newRepairGitHub(t *testing.T) *repairGitHub {
	t.Helper()
	f := &repairGitHub{
		t:         t,
		mux:       http.NewServeMux(),
		installID: 1,
		clock:     clocktest.New(harnessStart),
		repos:     map[string]repairRepository{},
		// The installation's grant, with metadata, which GitHub grants every installation: no
		// Actions, so a read of a run is refused unless a test grants it (setGrant).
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
			// GitHub answers 404 for a repository the App is not installed on, which the client
			// reads as ErrNoInstallation.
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
					// GitHub refuses the whole mint when it asks for more than the installation grants.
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

// serve records one request, answers it as a rate limit, holds it back, or answers it with its
// path's status when a test asked for that, and otherwise hands it to the routes.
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
		// GitHub is slower to answer this than the pass has left. Only the caller giving up on the
		// request ends it: its context closes here, and the answer is abandoned at once, which
		// leaves the server's own Close nothing to wait for at the end of the test.
		<-r.Context().Done()
		return
	}
	if limited {
		// GitHub's own answer to an exhausted rate limit.
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(f.clock.Now().Add(90*time.Second).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return
	}
	if status != 0 {
		// No rate limit: the answer carries no limit header and no wording of one, so the
		// client reads the status alone.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return
	}
	f.mux.ServeHTTP(w, r)
}

// encode writes one JSON answer.
func (f *repairGitHub) encode(w http.ResponseWriter, payload any) {
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		f.t.Errorf("encode an answer: %v", err)
	}
}

// onePage is the page of items a request's page and per_page ask for, as GitHub pages a listing,
// with the link to the next page where one follows.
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

// queryNumber is the number the query names name, and fallback where it names none.
func queryNumber(values url.Values, name string, fallback int) int {
	number, err := strconv.Atoi(values.Get(name))
	if err != nil {
		return fallback
	}
	return number
}

// client is a githubapp.Client on githubtest's per-binary App key, pointed at this stand-in,
// obeying and recording the shared rate limits as every Dispatch process's client does. It reads a
// limit's wait against the stand-in's clock, the one each reset is stamped from, so the wait it
// reads and records is exactly the one the stand-in names. Each call it sends ends at the test's
// give-up and not at githubapp.RequestTimeout's 20 s of the wall clock, so only the test's own step
// or its give-up ends a call the stand-in holds (stall).
func (f *repairGitHub) client(limits githubapp.Limits) *githubapp.Client {
	f.t.Helper()
	_, text := githubtest.Key(f.t)
	base := githubtest.Server(f.t, githubtest.Spec{Handle: f.serve})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ciresultsrepair", PEM: text}, base,
		githubapp.WithLimits(limits), githubapp.WithRateLimitClock(f.clock),
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t)))
	if err != nil {
		f.t.Fatalf("new client: %v", err)
	}
	if client == nil {
		f.t.Fatal("new client: got nil for a configured app")
	}
	return client
}

// setRepository makes GET /repos/{name} answer with fullName and id, and the App installed on
// name. name is the owner/repo a request names it by, which a renamed repository has two of.
func (f *repairGitHub) setRepository(name, fullName string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[name] = repairRepository{fullName: fullName, id: id}
}

// setGrant makes the App's installation grant exactly these permissions from now on.
func (f *repairGitHub) setGrant(permissions map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = maps.Clone(permissions)
}

// rateLimitNext answers the next request to path so, and no other request.
func (f *repairGitHub) rateLimitNext(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitOnce[path]++
}

// stall holds back every answer to path until its request ends, as GitHub answering a poller slowly
// does.
func (f *repairGitHub) stall(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalls[path] = struct{}{}
}

// atStall makes the stand-in call stalled as it begins holding an answer back (stall), before it
// waits.
func (f *repairGitHub) atStall(stalled func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = stalled
}

// answerStatus answers every request to path with status and GitHub's short message for it,
// in place of what its route would answer, as GitHub answers a read it gave up on (a 5xx) or
// refused (a 4xx). A status of zero answers the path from its route again.
func (f *repairGitHub) answerStatus(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.answerCodes, path)
		return
	}
	f.answerCodes[path] = status
}

// refuseInstallationMint lists installation id of the App on account, suspended or not, and
// refuses every token mint for it, as GitHub refuses a suspended installation's and one whose
// grant was taken away.
func (f *repairGitHub) refuseInstallationMint(id int64, account string, suspended bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmintable[strconv.FormatInt(id, 10)] = unmintableInstallation{account, suspended}
}

// received is every request the stand-in has been sent, oldest first.
func (f *repairGitHub) received() []repairRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// count is how many requests the stand-in has been sent.
func (f *repairGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// countPath is how many of them named path.
func (f *repairGitHub) countPath(path string) int {
	return len(f.sincePath(0, path))
}

// byRoute is how many of the requests the stand-in has been sent each of its routes answered,
// keyed by the route's pattern: what one pass costs GitHub, read one kind of request at a time.
func (f *repairGitHub) byRoute() map[string]int {
	sent := map[string]int{}
	for _, request := range f.received() {
		sent[request.route]++
	}
	return sent
}

// sincePath is every request from index from onwards that named path, oldest first: what one
// pass sent to one listing, where from is count() read before that pass.
func (f *repairGitHub) sincePath(from int, path string) []repairRequest {
	var found []repairRequest
	for _, request := range f.received()[from:] {
		if before, _, _ := strings.Cut(request.url, "?"); before == path {
			found = append(found, request)
		}
	}
	return found
}

// The CI-results runs the tests list: scheduled runs of ci-results.yaml on main of the harness's
// repository at runsHead, whose one job go-checks reports one passing test, TestWidget, of the one
// check of the spec files at runsHead.
const (
	runsHead    = "3333333333333333333333333333333333333333"
	runsPackage = "example.com/widgets"
	runsJobID   = 601
)

// runsSpecFiles is .dispatch/spec at runsHead: one statement and one program check of the job
// go-checks, whose test is TestWidget.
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

// runsWorkflow is ci-results.yaml at runsHead: its one job, go-checks.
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

// runsReport is go-checks' go test -json report: TestWidget passes.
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

// ciResultsRuns is the GitHub a pass reads CI-results runs of, on the harness's stand-in: the
// listing of each of the two workflows' runs of the harness's repository, each run, its attempt's
// jobs, the report each attempt of it uploaded (spec-report--go-checks--<attempt>), as GitHub
// lists a run's artifacts by name, and each one's download, a redirect to a storage of its own, and
// the files at runsHead. The listing of ci-results.yaml answers the runs of runs created in the
// window its created= names, both ends included, newest first and paged, as GitHub answers one, and
// records each window it was asked for in asked; the push workflow lists none. A run add lists is
// an hour older than now, the clock h's repair lists runs up to (CIResultsRepair.clock):
// harnessStart, never the wall's, until a test gives the repair a clock of its own (clockAt). Each
// attempt's jobs are the one job go-checks, but for a run in jobless, of which GitHub lists none.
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
// Actions read beside what it grants, makes the repository a project's default, and gives h's
// repair a reader of CI-results runs on its own client, as NewCIResultsRepair does.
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

// add lists run id, a scheduled run of ci-results.yaml on main at runsHead with status, an hour
// older than the repair's clock.
func (g *ciResultsRuns) add(id int64, status string) {
	g.addAt(id, status, g.now().UTC().Add(-time.Hour))
}

// addAt lists run id, a scheduled run of ci-results.yaml on main at runsHead with status, created
// at created.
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

// windows is every window the listing of ci-results.yaml was asked for from index from on, oldest
// first.
func (g *ciResultsRuns) windows(from int) []window {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked[from:])
}

// afterTheRecentListing is windows, the windows a process's first pass asked the listing of
// ci-results.yaml for, without the first, which fails the test unless it is the process's recent
// window as the pass at at opens and ends it: from CIResultsRecentReach and one loop period of r
// (Reconcile.tickInterval, ReconcileInterval for the harness's reconcile) before at, to at, the
// pass's moment (CIResultsRepair.recentSince and recentUntil). A process's first listing makes it
// ahead of its sweep (readRecentRuns), in one window where it holds at most ciResultsRunsPerWindow
// runs.
func afterTheRecentListing(t *testing.T, r *Reconcile, windows []window, at time.Time) []window {
	t.Helper()
	if since := at.Add(-r.tickInterval() - CIResultsRecentReach); len(windows) == 0 || !windows[0].since.Equal(since) || !windows[0].until.Equal(at) {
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

// workflowRunRead is the path of the read of workflow run id, as the reader asks GitHub for it.
func workflowRunRead(id int64) string {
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
