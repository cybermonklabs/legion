package cireconcile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type object = map[string]any

type fakeGitHub struct {
	t   *testing.T
	mux *http.ServeMux

	mu              sync.Mutex
	installID       int64
	installs        map[string]int64
	mints           int
	repos           map[string]fakeRepository
	pulls           map[string]string
	runs            map[string][]object
	suites          map[string][]object
	statuses        map[string][]object
	workflowRuns    map[string][]object
	runJobs         map[string][]object
	runJobStatuses  []int
	granted         map[string]string
	minted          map[string]map[string]string
	refusedStatuses map[string]struct{}
	refusedRollups  map[string]struct{}
	graphQLAnswer   map[string]any
	etags           map[string]string
	requests        []fakeRequest
	limitEverything bool
	limitOnce       map[string]int
	failOnce        map[string]int
	stalls          map[string]struct{}
	stalled         func()
	beforeAnswer    func(*http.Request)
	queried         func()
	clock           *clocktest.Fake
	answerCodes     map[string]int
	countable       bool
	used            int
	windows         map[string]time.Duration
	unmintable      map[string]unmintableInstallation
	arrived         map[string]func()
	once            map[string]http.HandlerFunc
}

type unmintableInstallation struct {
	account   string
	suspended bool
}

type fakeRepository struct {
	fullName   string
	id         int64
	unreadable bool
}

type fakePull struct {
	number int64
	sha    string
}

type fakeRequest struct {
	method      string
	url         string
	route       string
	ifNoneMatch string
}

const (
	installationRoute = "GET /repos/{owner}/{repo}/installation"
	tokenRoute        = "POST /app/installations/{id}/access_tokens"
	repositoryRoute   = "GET /repos/{owner}/{repo}"
	pullRoute         = "GET /repos/{owner}/{repo}/pulls/{number}"
	checkRunsRoute    = "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"
	checkSuitesRoute  = "GET /repos/{owner}/{repo}/commits/{sha}/check-suites"
	statusRoute       = "GET /repos/{owner}/{repo}/commits/{sha}/status"
	workflowRunsRoute = "GET /repos/{owner}/{repo}/actions/runs"
	runJobsRoute      = "GET /repos/{owner}/{repo}/actions/runs/{id}/jobs"
	graphQLRoute      = "POST " + graphQLPath
)

const graphQLPath = "/graphql"

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{
		t:               t,
		mux:             http.NewServeMux(),
		installID:       1,
		clock:           clocktest.New(harnessStart),
		repos:           map[string]fakeRepository{},
		pulls:           map[string]string{},
		runs:            map[string][]object{},
		suites:          map[string][]object{},
		statuses:        map[string][]object{},
		workflowRuns:    map[string][]object{},
		runJobs:         map[string][]object{},
		granted:         map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
		minted:          map[string]map[string]string{},
		refusedStatuses: map[string]struct{}{},
		refusedRollups:  map[string]struct{}{},
		etags:           map[string]string{},
		limitOnce:       map[string]int{},
		failOnce:        map[string]int{},
		stalls:          map[string]struct{}{},
		answerCodes:     map[string]int{},
		unmintable:      map[string]unmintableInstallation{},
		arrived:         map[string]func(){},
	}
	f.mux.HandleFunc(installationRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		_, known := f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
		installID := f.installID
		if id, own := f.installs[r.PathValue("owner")+"/"+r.PathValue("repo")]; own {
			installID = id
		}
		granted := maps.Clone(f.granted)
		f.mu.Unlock()
		if !known {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		f.encode(w, map[string]any{
			"id":          installID,
			"app_slug":    "cireconcile-test",
			"permissions": granted,
		})
	})
	f.mux.HandleFunc(tokenRoute, func(w http.ResponseWriter, r *http.Request) {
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
		f.minted[token] = permissions
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		f.encode(w, map[string]any{
			"token":       token,
			"expires_at":  time.Now().Add(time.Hour).Format(time.RFC3339Nano),
			"permissions": permissions,
		})
	})
	f.mux.HandleFunc(repositoryRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		repository, known := f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
		f.mu.Unlock()
		if !known || repository.unreadable {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		f.answer(w, r, map[string]any{"full_name": repository.fullName, "id": repository.id})
	})
	f.mux.HandleFunc(pullRoute, func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("owner") + "/" + r.PathValue("repo") + "#" + r.PathValue("number")
		f.mu.Lock()
		body, known := f.pulls[key]
		f.mu.Unlock()
		if !known {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		digest := sha256.Sum256([]byte(body))
		etag := `"` + hex.EncodeToString(digest[:8]) + `"`
		f.mu.Lock()
		f.etags[r.URL.RequestURI()] = etag
		f.mu.Unlock()
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprint(w, body)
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
			"id": installID, "app_id": 1, "app_slug": "cireconcile-test",
			"account": map[string]any{"login": gitHubOwner}, "permissions": granted,
		}}
		for _, id := range slices.Sorted(maps.Keys(unmintable)) {
			number, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				f.t.Errorf("invalid installation id %q: %v", id, err)
			}
			entry := map[string]any{
				"id": number, "app_id": 1, "app_slug": "cireconcile-test",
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
	f.mux.HandleFunc(checkRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		runs := f.runs[commitKey(r)]
		f.mu.Unlock()
		page := onePage(w, r, runs)
		f.answer(w, r, map[string]any{"total_count": len(runs), "check_runs": page})
	})
	f.mux.HandleFunc(checkSuitesRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		suites := f.suites[commitKey(r)]
		f.mu.Unlock()
		page := onePage(w, r, suites)
		f.answer(w, r, map[string]any{"total_count": len(suites), "check_suites": page})
	})
	f.mux.HandleFunc(statusRoute, func(w http.ResponseWriter, r *http.Request) {
		if !f.statusesReadable(r, r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")) {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		f.mu.Lock()
		statuses := f.statuses[commitKey(r)]
		f.mu.Unlock()
		f.answer(w, r, map[string]any{
			"state":       combinedState(statuses),
			"sha":         r.PathValue("sha"),
			"total_count": len(statuses),
			"statuses":    onePage(w, r, statuses),
		})
	})
	f.mux.HandleFunc(workflowRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		runs := f.workflowRuns[r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+r.URL.Query().Get("head_sha")]
		f.mu.Unlock()
		page := onePage(w, r, runs)
		f.answer(w, r, map[string]any{"total_count": len(runs), "workflow_runs": page})
	})
	f.mux.HandleFunc(runJobsRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		jobs := f.runJobs[r.PathValue("owner")+"/"+r.PathValue("repo")+"#"+r.PathValue("id")]
		f.mu.Unlock()
		page := onePage(w, r, jobs)
		status := f.answer(w, r, map[string]any{"total_count": len(jobs), "jobs": page})
		f.mu.Lock()
		f.runJobStatuses = append(f.runJobStatuses, status)
		f.mu.Unlock()
	})
	f.mux.HandleFunc(graphQLRoute, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		fixed := f.graphQLAnswer
		f.mu.Unlock()
		if fixed != nil {
			f.encode(w, fixed)
			return
		}
		var asked struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			http.Error(w, `{"message":"Problems parsing JSON"}`, http.StatusBadRequest)
			return
		}
		data := map[string]any{}
		var failures []any
		for i := 0; ; i++ {
			index := strconv.Itoa(i)
			owner, ownerNamed := asked.Variables["o"+index].(string)
			name, nameNamed := asked.Variables["n"+index].(string)
			sha, shaNamed := asked.Variables["s"+index].(string)
			if !ownerNamed || !nameNamed || !shaNamed {
				break
			}
			alias := "h" + index
			repository := owner + "/" + name
			f.mu.Lock()
			known, found := f.repos[repository]
			runs, statuses := f.runs[repository+"@"+sha], f.statuses[repository+"@"+sha]
			_, refused := f.refusedRollups[repository+"@"+sha]
			f.mu.Unlock()
			if !found || known.unreadable {
				data[alias] = nil
				failures = append(failures, map[string]any{
					"type":    "NOT_FOUND",
					"path":    []string{alias},
					"message": fmt.Sprintf("Could not resolve to a Repository with the name '%s'.", repository),
				})
				continue
			}
			if refused {
				data[alias] = map[string]any{"object": map[string]any{"statusCheckRollup": nil}}
				failures = append(failures, map[string]any{
					"type":    "FORBIDDEN",
					"path":    []string{alias, "object", "statusCheckRollup"},
					"message": "Resource not accessible by integration",
				})
				continue
			}
			var rollup any
			if state := rollupState(runs, statuses); state != "" {
				rollup = map[string]any{"state": state}
			}
			data[alias] = map[string]any{"object": map[string]any{"statusCheckRollup": rollup}}
		}
		answer := map[string]any{"data": data}
		if len(failures) > 0 {
			answer["errors"] = failures
		}
		f.encode(w, answer)
	})
	return f
}

func (f *fakeGitHub) statusesReadable(r *http.Request, repository, sha string) bool {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, refused := f.refusedStatuses[repository+"@"+sha]; refused {
		return false
	}
	held := f.minted[token]["statuses"]
	return held == "read" || held == "write"
}

func combinedState(statuses []object) string {
	state := "success"
	if len(statuses) == 0 {
		return "pending"
	}
	for _, status := range statuses {
		switch status["state"] {
		case "failure", "error":
			return "failure"
		case "pending":
			state = "pending"
		}
	}
	return state
}

func rollupState(runs, statuses []object) string {
	if len(runs) == 0 && len(statuses) == 0 {
		return ""
	}
	failed := false
	for _, run := range runs {
		if run["status"] != "completed" {
			return "PENDING"
		}
		switch run["conclusion"] {
		case "success", "neutral", "skipped":
		default:
			failed = true
		}
	}
	for _, status := range statuses {
		switch status["state"] {
		case "pending":
			return "PENDING"
		case "failure", "error":
			failed = true
		}
	}
	if failed {
		return "FAILURE"
	}
	return "SUCCESS"
}

func commitKey(r *http.Request) string {
	return r.PathValue("owner") + "/" + r.PathValue("repo") + "@" + r.PathValue("sha")
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	_, route := f.mux.Handler(r)
	f.mu.Lock()
	f.requests = append(f.requests, fakeRequest{
		method:      r.Method,
		url:         r.URL.RequestURI(),
		route:       route,
		ifNoneMatch: r.Header.Get("If-None-Match"),
	})
	limited := f.limitEverything
	if left := f.limitOnce[r.URL.Path]; left > 0 {
		f.limitOnce[r.URL.Path] = left - 1
		limited = true
	}
	failed := false
	if left := f.failOnce[r.URL.Path]; left > 0 {
		f.failOnce[r.URL.Path] = left - 1
		failed = true
	}
	_, stall := f.stalls[r.URL.Path]
	stalled := f.stalled
	var queried func()
	if r.URL.Path == graphQLPath {
		queried = f.queried
	}
	status := f.answerCodes[r.URL.Path]
	countable, used := f.countable, f.used
	reset := f.coreReset()
	if after, named := f.windows[r.URL.Path]; named {
		reset = f.clock.Now().Add(after)
	}
	arrived := f.arrived[r.URL.Path]
	delete(f.arrived, r.URL.Path)
	once := f.once[r.URL.Path]
	delete(f.once, r.URL.Path)
	beforeAnswer := f.beforeAnswer
	f.mu.Unlock()
	if arrived != nil {
		arrived()
	}
	if once != nil {
		once(w, r)
		return
	}
	if beforeAnswer != nil {
		beforeAnswer(r)
	}
	if queried != nil {
		queried()
	}
	if countable {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if used > 0 {
			w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
		}
	}
	if stall {
		if stalled != nil {
			stalled()
		}
		<-r.Context().Done()
		return
	}
	if limited {
		w.Header().Set("X-RateLimit-Remaining", "0")
		if !countable {
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(f.clock.Now().Add(90*time.Second).Unix(), 10))
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return
	}
	if failed {
		http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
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

func (f *fakeGitHub) coreReset() time.Time {
	return f.clock.Now().Add(time.Hour)
}

func (f *fakeGitHub) answerOnWindow(path string, after time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	remember(&f.windows, path, after)
}

func (f *fakeGitHub) answer(w http.ResponseWriter, r *http.Request, payload any) int {
	body, err := json.Marshal(payload)
	if err != nil {
		f.t.Errorf("encode the answer to %s: %v", r.URL.RequestURI(), err)
		return 0
	}
	digest := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(digest[:8]) + `"`
	f.mu.Lock()
	f.etags[r.URL.RequestURI()] = etag
	f.mu.Unlock()
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return http.StatusNotModified
	}
	if _, err := w.Write(body); err != nil {
		f.t.Errorf("write the answer to %s: %v", r.URL.RequestURI(), err)
	}
	return http.StatusOK
}

func (f *fakeGitHub) encode(w http.ResponseWriter, payload any) {
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		f.t.Errorf("encode an App answer: %v", err)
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

func (f *fakeGitHub) client(limits githubapp.Limits, options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	return f.clientAt(githubtest.Server(f.t, githubtest.Spec{Handle: f.serve}), limits, options...)
}

func (f *fakeGitHub) clientAt(base string, limits githubapp.Limits, options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	_, text := githubtest.Key(f.t)
	defaults := []githubapp.Option{githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(f.clock),
		githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t))}
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: text}, base, append(defaults, options...)...)
	if err != nil {
		f.t.Fatalf("new client: %v", err)
	}
	if client == nil {
		f.t.Fatal("new client: got nil for a configured app")
	}
	return client
}

func (f *fakeGitHub) setRepository(name, fullName string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[name] = fakeRepository{fullName: fullName, id: id}
}

func (f *fakeGitHub) installOn(repository string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	remember(&f.installs, repository, id)
}

func (f *fakeGitHub) setPull(repository string, number int64, state, sha string) {
	f.t.Helper()
	body, err := json.Marshal(object{"number": number, "state": state, "head": object{"sha": sha}})
	if err != nil {
		f.t.Fatalf("encode a named pull request: %v", err)
	}
	f.setPullBody(repository, number, string(body))
}

func (f *fakeGitHub) setPullBody(repository string, number int64, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls[repository+"#"+strconv.FormatInt(number, 10)] = body
}

func (f *fakeGitHub) setCheckRuns(repository, sha string, runs ...object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[repository+"@"+sha] = runs
}

func (f *fakeGitHub) setCheckSuites(repository, sha string, suites ...object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suites[repository+"@"+sha] = suites
}

func (f *fakeGitHub) setStatuses(repository, sha string, statuses ...object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[repository+"@"+sha] = statuses
}

func (f *fakeGitHub) setWorkflowRuns(repository, sha string, runs ...object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workflowRuns[repository+"@"+sha] = runs
}

func (f *fakeGitHub) setRunJobs(repository string, run int64, jobs ...object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runJobs[repository+"#"+strconv.FormatInt(run, 10)] = jobs
}

func (f *fakeGitHub) setGrant(permissions map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = maps.Clone(permissions)
}

func (f *fakeGitHub) refuseStatuses(repository, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusedStatuses[repository+"@"+sha] = struct{}{}
}

func (f *fakeGitHub) allowStatuses(repository, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.refusedStatuses, repository+"@"+sha)
}

func (f *fakeGitHub) rateLimitEverything() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitEverything = true
}

func (f *fakeGitHub) rateLimitNext(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitOnce[path]++
}

func (f *fakeGitHub) failNext(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failOnce[path]++
}

func (f *fakeGitHub) stall(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalls[path] = struct{}{}
}

func (f *fakeGitHub) atStall(stalled func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = stalled
}

func (f *fakeGitHub) answerOnce(path string, answer http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	remember(&f.once, path, answer)
}

func cutShort(status int, header http.Header, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for name, values := range header {
			w.Header()[name] = values
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body[:len(body)/3])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

func (f *fakeGitHub) onRequest(path string, step func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.arrived[path] = step
}

func (f *fakeGitHub) atGraphQL(queried func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queried = queried
}

func (f *fakeGitHub) refuseRollup(repository, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusedRollups[repository+"@"+sha] = struct{}{}
}

func (f *fakeGitHub) answerGraphQL(answer map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.graphQLAnswer = answer
}

func (f *fakeGitHub) answerStatus(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.answerCodes, path)
		return
	}
	f.answerCodes[path] = status
}

func (f *fakeGitHub) received() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

func (f *fakeGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeGitHub) countPath(path string) int {
	sent := 0
	for _, request := range f.received() {
		if before, _, _ := strings.Cut(request.url, "?"); before == path {
			sent++
		}
	}
	return sent
}

func (f *fakeGitHub) byRoute() map[string]int {
	sent := map[string]int{}
	for _, request := range f.received() {
		sent[request.route]++
	}
	return sent
}

func (f *fakeGitHub) sincePath(from int, path string) []fakeRequest {
	var found []fakeRequest
	for _, request := range f.received()[from:] {
		if before, _, _ := strings.Cut(request.url, "?"); before == path {
			found = append(found, request)
		}
	}
	return found
}

func (f *fakeGitHub) jobStatuses() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runJobStatuses)
}

func (f *fakeGitHub) etagOf(requestURI string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.etags[requestURI]
}

func (f *fakeGitHub) hideRepository(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[name] = fakeRepository{unreadable: true}
}

func (f *fakeGitHub) installationID() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installID
}

func (f *fakeGitHub) refuseInstallationMint(id int64, account string, suspended bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmintable[strconv.FormatInt(id, 10)] = unmintableInstallation{account, suspended}
}

func (f *fakeGitHub) forgetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}
