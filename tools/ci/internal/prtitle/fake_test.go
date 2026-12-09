package prtitle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The repository, heads, runs and pull requests of the captures (testdata/README.md).
const (
	testRepo  = "cybermonklabs/legion"
	testToken = "test-token"

	// Pull request 4843 into main: three failed pr-title.yaml runs at its head, the newest
	// 44975262467, and a body edit after them.
	pull4843 = 4843
	head4843 = "4ff49f2cd863dae535f7865f8f51003771da2c2b"
	run4843  = int64(44975262467)
	row4843  = int64(137063611577)
	// Pull request 7358 into scratch/infra-7988/r1-main: a failed title run 47575678390 behind
	// two skipped base runs and a queued title run 47576939615.
	pull7358    = 7358
	head7358    = "6a2a9a902f2f3b70b7d325437a62597bca3143ec"
	failed7358  = int64(47575678390)
	queued7358  = int64(47576939615)
	queuedRow   = int64(145852313013)
	failedRow73 = int64(145848321321)
	// Pull request 7313 into main: three cancelled runs that never started their job, between
	// two successful ones.
	pull7313 = 7313
	head7313 = "697d0824a55f9fd05fd3d13c6a2f40e3389454bf"
	// Pull request 2653 into main, from a fork: two failed runs that made no check run.
	pull2653 = 2653
	head2653 = "7837abb79bf34b4bad9ef886b8fe742e32dbc562"
	run2653  = int64(41374017912)
	// The Link header's form of the repository, as GitHub writes it.
	repositoryID = "1146927990"
)

type object = map[string]any

// load reads a captured answer's body: a .json file whole, an .include.txt file after the
// status line and headers `gh api --include` printed before it.
func load(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(name, ".include.txt") {
		response, err := parseIncluded(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return response.Body
	}
	return data
}

// decode reads JSON keeping every number as written, so a re-encoded fixture keeps its ids.
func decode(t testing.TB, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func loadObject(t testing.TB, name string) object {
	t.Helper()
	return decode(t, load(t, name)).(object)
}

func number(value any) int64 {
	switch v := value.(type) {
	case json.Number:
		n, _ := v.Int64()
		return n
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

// fake is a GitHub that serves the captured answers, each as the test changed it, and records
// every request. An unplanned request fails the test.
type fake struct {
	t  *testing.T
	mu sync.Mutex

	pulls     map[int64]object    // REST pull requests by number
	runs      []object            // workflow runs, every head
	checkRuns map[string][]object // check runs by head
	edits     map[int64]object    // GraphQL edit-history answers by pull request number
	open      []object            // GraphQL nodes of the open pull requests

	runsPage int // workflow runs per REST page, at most the query's per_page
	openPage int // pull requests per GraphQL page

	// Faults affect served rows, never the count of matching runs. A duplicate can fill the
	// omitted row's place, so a raw row count alone cannot prove a list complete.
	omitRuns         map[int64]bool
	duplicateRuns    []int64
	refuseRunHistory bool

	remaining, limit int // the REST budget the next answer reports
	requests         []string
	reruns           []int64 // the runs whose re-run GitHub accepted
	beforeRerun      func()  // runs, unlocked, before a re-run request is answered

	server *httptest.Server
}

func newFake(t *testing.T) *fake {
	f := &fake{
		t:         t,
		pulls:     map[int64]object{},
		checkRuns: map[string][]object{},
		edits:     map[int64]object{},
		runsPage:  100,
		openPage:  100,
		remaining: 13216,
		limit:     15000,
	}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fake) repairer(apply bool, floor int) *Repairer {
	client := NewClient(HTTPTransport(f.server.URL, testToken, f.server.Client()), f.server.URL, floor)
	return &Repairer{Client: client, Repository: testRepo, Apply: apply}
}

func (f *fake) addPull(name string) object {
	value := decode(f.t, load(f.t, name))
	if list, ok := value.([]any); ok {
		value = list[0]
	}
	pull := value.(object)
	f.pulls[number(pull["number"])] = pull
	return pull
}

func (f *fake) addRuns(name string) {
	for _, run := range loadObject(f.t, name)["workflow_runs"].([]any) {
		f.runs = append(f.runs, run.(object))
	}
}

// addRun adds one run's own answer, or replaces the run of its id that a list added.
func (f *fake) addRun(name string) object {
	run := loadObject(f.t, name)
	if i := f.runIndex(number(run["id"])); i >= 0 {
		f.runs[i] = run
		return run
	}
	f.runs = append(f.runs, run)
	return run
}

func (f *fake) addCheckRuns(head, name string) {
	for _, row := range loadObject(f.t, name)["check_runs"].([]any) {
		f.checkRuns[head] = append(f.checkRuns[head], row.(object))
	}
}

func (f *fake) addEdits(pull int64, name string) object {
	answer := loadObject(f.t, name)
	f.edits[pull] = answer
	return answer
}

// runIndex is the index in f.runs of the run of that id, or -1 where no run has it.
func (f *fake) runIndex(id int64) int {
	return slices.IndexFunc(f.runs, func(run object) bool { return number(run["id"]) == id })
}

func (f *fake) run(id int64) object {
	if i := f.runIndex(id); i >= 0 {
		return f.runs[i]
	}
	f.t.Fatalf("no run %d in the fake", id)
	return nil
}

func (f *fake) dropRun(id int64) {
	if i := f.runIndex(id); i >= 0 {
		f.runs = append(f.runs[:i], f.runs[i+1:]...)
		return
	}
	f.t.Fatalf("no run %d in the fake", id)
}

func (f *fake) row(head string, id int64) object {
	for _, row := range f.checkRuns[head] {
		if number(row["id"]) == id {
			return row
		}
	}
	f.t.Fatalf("no check run %d at %s in the fake", id, head)
	return nil
}

// setEdits points the edit history of a pull request at the given body edit and title
// rename, either of which may be empty.
func (f *fake) setEdits(pull int64, bodyEdit, rename string) {
	answer := f.edits[pull]
	if answer == nil {
		f.t.Fatalf("no edit history for #%d in the fake", pull)
	}
	node := answer["data"].(object)["repository"].(object)["pullRequest"].(object)
	edits, renames := []any{}, []any{}
	if bodyEdit != "" {
		edits = append(edits, object{"editedAt": bodyEdit})
	}
	if rename != "" {
		renames = append(renames, object{"createdAt": rename})
	}
	node["userContentEdits"] = object{"nodes": edits}
	node["timelineItems"] = object{"nodes": renames}
}

func (f *fake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, request := range f.requests {
		if strings.HasPrefix(request, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *fake) accepted() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.reruns...)
}

var (
	pullPath      = regexp.MustCompile(`^/repos/` + testRepo + `/pulls/(\d+)$`)
	runsPath      = regexp.MustCompile(`^/(?:repos/` + testRepo + `|repositories/` + repositoryID + `)/actions/workflows/pr-title\.yaml/runs$`)
	checkRunsPath = regexp.MustCompile(`^/repos/` + testRepo + `/commits/([0-9a-f]{40})/check-runs$`)
	runPath       = regexp.MustCompile(`^/repos/` + testRepo + `/actions/runs/(\d+)$`)
	rerunPath     = regexp.MustCompile(`^/repos/` + testRepo + `/actions/runs/(\d+)/rerun$`)
)

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()
	if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
		f.t.Errorf("%s %s: Authorization is not the caller's bearer token", r.Method, r.URL)
	}
	if r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
		f.t.Errorf("%s %s: Accept %q and X-GitHub-Api-Version %q", r.Method, r.URL, r.Header.Get("Accept"), r.Header.Get("X-GitHub-Api-Version"))
	}
	query := r.URL.Query()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/graphql":
		f.graphql(w, r)
	case r.Method == http.MethodGet && pullPath.MatchString(path):
		n, _ := strconv.ParseInt(pullPath.FindStringSubmatch(path)[1], 10, 64)
		f.answer(w, func() (int, any) {
			if pull := f.pulls[n]; pull != nil {
				return http.StatusOK, pull
			}
			return http.StatusNotFound, notFound
		})
	case r.Method == http.MethodGet && path == "/repos/"+testRepo+"/pulls":
		if query.Get("state") != "open" || query.Get("head") == "" {
			f.t.Errorf("pull request list %s: not one open head's", r.URL)
		}
		f.answer(w, func() (int, any) {
			list := []any{}
			for _, n := range slices.Sorted(maps.Keys(f.pulls)) {
				pull := f.pulls[n]
				if pull["state"] == "open" && pull["head"].(object)["label"] == query.Get("head") {
					list = append(list, pull)
				}
			}
			return http.StatusOK, list
		})
	case r.Method == http.MethodGet && runsPath.MatchString(path):
		f.workflowRuns(w, query)
	case r.Method == http.MethodGet && checkRunsPath.MatchString(path):
		if query.Get("check_name") != "pr-title" || query.Get("filter") != "all" {
			f.t.Errorf("check runs %s: not every pr-title check run", r.URL)
		}
		head := checkRunsPath.FindStringSubmatch(path)[1]
		f.answer(w, func() (int, any) {
			rows := append([]any{}, toAny(f.checkRuns[head])...)
			return http.StatusOK, object{"total_count": len(rows), "check_runs": rows}
		})
	case r.Method == http.MethodGet && runPath.MatchString(path):
		id, _ := strconv.ParseInt(runPath.FindStringSubmatch(path)[1], 10, 64)
		f.answer(w, func() (int, any) {
			if i := f.runIndex(id); i >= 0 {
				return http.StatusOK, f.runs[i]
			}
			return http.StatusNotFound, notFound
		})
	case r.Method == http.MethodPost && rerunPath.MatchString(path):
		id, _ := strconv.ParseInt(rerunPath.FindStringSubmatch(path)[1], 10, 64)
		if f.beforeRerun != nil {
			f.beforeRerun()
		}
		f.answer(w, func() (int, any) { return f.rerun(id) })
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

var notFound = object{"message": "Not Found", "documentation_url": "https://docs.github.com/rest", "status": "404"}

func toAny(objects []object) []any {
	values := make([]any, len(objects))
	for i, o := range objects {
		values[i] = o
	}
	return values
}

// answer writes a REST answer with the budget headers GitHub sends, under the fake's lock.
func (f *fake) answer(w http.ResponseWriter, build func() (int, any)) {
	f.mu.Lock()
	status, body := build()
	data, err := json.Marshal(body)
	remaining := f.remaining
	if f.remaining > 0 {
		f.remaining--
	}
	f.mu.Unlock()
	if err != nil {
		f.t.Error(err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Ratelimit-Limit", strconv.Itoa(f.limit))
	w.Header().Set("X-Ratelimit-Remaining", strconv.Itoa(remaining))
	w.Header().Set("X-Ratelimit-Resource", "core")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// workflowRuns applies the query before pagination. GitHub advertises the whole count but
// serves at most 1000 rows of a filtered query, even when the next page would hold older runs.
func (f *fake) workflowRuns(w http.ResponseWriter, query url.Values) {
	page, _ := strconv.Atoi(query.Get("page"))
	if page < 1 {
		page = 1
	}
	size := f.runsPage
	if requested, _ := strconv.Atoi(query.Get("per_page")); requested > 0 {
		size = min(size, requested)
	}
	f.mu.Lock()
	if f.refuseRunHistory {
		f.mu.Unlock()
		f.answer(w, func() (int, any) { return http.StatusNotFound, notFound })
		return
	}
	var matching []object
	for _, run := range f.runs {
		keep := true
		for key, field := range map[string]string{"head_sha": "head_sha", "event": "event", "branch": "head_branch"} {
			if value := query.Get(key); value != "" && run[field] != value {
				keep = false
			}
		}
		if status := query.Get("status"); status != "" && run["status"] != status && run["conclusion"] != status {
			keep = false
		}
		if created := query.Get("created"); created != "" && !createdMatches(f.t, run["created_at"].(string), created) {
			keep = false
		}
		if keep {
			matching = append(matching, run)
		}
	}
	sort.Slice(matching, func(i, j int) bool {
		return number(matching[i]["id"]) > number(matching[j]["id"])
	})
	total := len(matching)
	var served []object
	for _, run := range matching {
		if !f.omitRuns[number(run["id"])] {
			served = append(served, run)
		}
	}
	for _, id := range f.duplicateRuns {
		for _, run := range matching {
			if number(run["id"]) == id {
				served = append(served, run)
				break
			}
		}
	}
	available := min(len(served), 1000)
	start, end := min((page-1)*size, available), min(page*size, available)
	if end < available {
		next := url.Values{}
		for key, values := range query {
			next[key] = slices.Clone(values)
		}
		next.Set("page", strconv.Itoa(page+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s/repositories/%s/actions/workflows/pr-title.yaml/runs?%s>; rel="next"`,
			f.server.URL, repositoryID, next.Encode()))
	}
	rows := toAny(served[start:end])
	f.mu.Unlock()
	f.answer(w, func() (int, any) {
		return http.StatusOK, object{"total_count": total, "workflow_runs": rows}
	})
}

// createdMatches implements GitHub's inclusive ranges and comparison filters at whole-second
// resolution. The repair's bounded windows must not lose or double-count a boundary second.
func createdMatches(t testing.TB, created, query string) bool {
	t.Helper()
	value := *at(t, created)
	if lower, upper, ok := strings.Cut(query, ".."); ok {
		return !value.Before(*at(t, lower)) && !value.After(*at(t, upper))
	}
	for _, op := range []string{">=", "<=", ">", "<"} {
		if bound, ok := strings.CutPrefix(query, op); ok {
			limit := *at(t, bound)
			switch op {
			case ">=":
				return !value.Before(limit)
			case "<=":
				return !value.After(limit)
			case ">":
				return value.After(limit)
			case "<":
				return value.Before(limit)
			}
		}
	}
	return value.Equal(*at(t, query))
}

// rerun answers a native re-run as GitHub does: a completed run starts its next attempt, queued;
// a run whose attempt has not completed is refused. The refusal's wording is the fake's own: no
// write was captured, and the code reads no wording.
func (f *fake) rerun(id int64) (int, any) {
	i := f.runIndex(id)
	if i < 0 {
		return http.StatusNotFound, notFound
	}
	run := f.runs[i]
	if run["status"] != "completed" {
		return http.StatusForbidden, object{"message": "This workflow is already running", "status": "403"}
	}
	run["run_attempt"] = json.Number(strconv.FormatInt(number(run["run_attempt"])+1, 10))
	run["status"] = "queued"
	run["conclusion"] = nil
	run["run_started_at"] = "2026-12-06T09:00:00Z"
	f.reruns = append(f.reruns, id)
	return http.StatusCreated, object{}
}

func (f *fake) graphql(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	data, _ := io.ReadAll(r.Body)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&request); err != nil {
		f.t.Errorf("GraphQL request: %v", err)
	}
	if request.Variables["owner"] != "cybermonklabs" || request.Variables["name"] != "legion" {
		f.t.Errorf("GraphQL variables %v: not the repository's owner and name", request.Variables)
	}
	f.mu.Lock()
	var answer any
	switch {
	case strings.Contains(request.Query, "pullRequests(states:OPEN"):
		start := 0
		if after, ok := request.Variables["after"].(string); ok {
			start, _ = strconv.Atoi(strings.TrimPrefix(after, "cursor-"))
		}
		end := min(start+f.openPage, len(f.open))
		answer = object{"data": object{"repository": object{"pullRequests": object{
			"pageInfo": object{"hasNextPage": end < len(f.open), "endCursor": fmt.Sprintf("cursor-%d", end)},
			"nodes":    append([]any{}, toAny(f.open[start:end])...),
		}}}}
	case strings.Contains(request.Query, "userContentEdits"):
		answer = f.edits[number(request.Variables["number"])]
		if answer == nil {
			f.t.Errorf("no edit history for %v in the fake", request.Variables["number"])
		}
	default:
		f.t.Errorf("unexpected GraphQL query %s", request.Query)
	}
	body, _ := json.Marshal(answer)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Ratelimit-Limit", "10000")
	w.Header().Set("X-Ratelimit-Remaining", "7396")
	w.Header().Set("X-Ratelimit-Resource", "graphql")
	_, _ = w.Write(body)
}

// The scenarios, each from the captures of one head. A run's own capture (run-<id>.json), the
// answer of `GET actions/runs/<id>`, replaces the same run's entry of the head's list.

// stale4843 is pull request 4843 as captured: its newest run failed on 2026-11-22, its job
// started at 02:16:38, and its body was edited on 2026-11-25.
func stale4843(f *fake) {
	f.addPull("pull-4843.include.txt")
	f.addRuns("runs-4ff49f2c.json")
	f.addRun("run-44975262467.json")
	f.addCheckRuns(head4843, "check-runs-4ff49f2c.json")
	f.addEdits(pull4843, "edits-4843.json")
}

// title7358 is pull request 7358 as captured, but for its queued title run where keepQueued is
// false: its newest row is then the failed title run 47575678390 behind two skipped base runs,
// and its title was renamed after that run's job started.
func title7358(f *fake, keepQueued bool) {
	f.addPull("pull-7358.json")
	f.addRuns("runs-6a2a9a90.json")
	f.addCheckRuns(head7358, "check-runs-6a2a9a90.json")
	f.edits[pull7358] = loadObject(f.t, "edits-7358.include.txt")
	if !keepQueued {
		f.dropRun(queued7358)
	}
}

// titleRunHistory extends title7358 without changing captured bytes. The failed title row is
// older than the generated skipped base-only runs; no generated run carries a title check.
func titleRunHistory(f *fake, shape string) {
	title7358(f, false)
	failed := f.run(failed7358)
	var skipped object
	for _, run := range f.runs {
		if run["conclusion"] == "skipped" {
			skipped = run
			break
		}
	}
	if skipped == nil {
		f.t.Fatal("title7358 has no skipped base-only run")
	}
	f.runs = []object{failed}
	count := 1000
	if shape == "short" || shape == "duplicate" || shape == "refused" {
		count = 1
	}
	if shape == "exact-second" {
		f.runs = nil
	}
	for i := range count {
		run := maps.Clone(skipped)
		run["id"] = failed7358 + 10000 + int64(i)
		run["check_suite_id"] = int64(900000000000 + i)
		created := "2026-12-05T22:20:00Z"
		if i >= 500 && shape != "exact-second" {
			created = "2026-12-05T22:21:00Z"
		}
		run["created_at"], run["run_started_at"], run["updated_at"] = created, created, created
		f.runs = append(f.runs, run)
	}
	switch shape {
	case "short", "duplicate":
		f.omitRuns = map[int64]bool{failed7358: true}
		if shape == "duplicate" {
			f.duplicateRuns = []int64{number(f.runs[1]["id"])}
		}
	case "budget":
		f.remaining = 101
	case "refused":
		f.refuseRunHistory = true
	}
}

// passed7313 is pull request 7313 as captured: a successful newest run, and three cancelled runs
// before it that never started their job.
func passed7313(f *fake) {
	f.addPull("pull-7313.json")
	f.addRuns("runs-697d0824.json")
	f.addRun("run-47566103275.json")
	f.addRun("run-47566083985.json")
	f.addCheckRuns(head7313, "check-runs-697d0824.json")
	f.addEdits(pull7313, "edits-7313.json")
}

// fork2653 is pull request 2653 from a fork as captured: two failed runs and no check run. No
// edit history is served: the selection never needs it.
func fork2653(f *fake) {
	f.addPull("pulls-head-fork.json")
	f.addRuns("runs-7837abb7.json")
	f.addRun("run-41374017912.json")
	f.addCheckRuns(head2653, "check-runs-7837abb7.json")
}

func at(t testing.TB, value string) *time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return &parsed
}

func stamp(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// want is the outcome a row expects: result and newAttempt are always compared, every other field
// only where it is set.
type want struct {
	result     Result
	pull       int
	run        int64
	attempt    int
	newAttempt int
	editedAt   string
	source     string
}

// expect fails the test naming each field of an outcome that differs from the wanted one.
func expect(t *testing.T, got Outcome, w want) {
	t.Helper()
	if got.Result != w.result {
		t.Errorf("result %s (%s), want %s", got.Result, got.Reason, w.result)
	}
	if w.pull != 0 && got.PullRequest != w.pull {
		t.Errorf("pull request %d, want %d", got.PullRequest, w.pull)
	}
	if w.run != 0 && got.Run != w.run {
		t.Errorf("run %d, want %d", got.Run, w.run)
	}
	if w.attempt != 0 && got.Attempt != w.attempt {
		t.Errorf("attempt %d, want %d", got.Attempt, w.attempt)
	}
	if got.NewAttempt != w.newAttempt {
		t.Errorf("new attempt %d, want %d", got.NewAttempt, w.newAttempt)
	}
	if w.editedAt != "" && stamp(got.EditedAt) != w.editedAt {
		t.Errorf("edit time %s, want %s", stamp(got.EditedAt), w.editedAt)
	}
	if got.EditSource != w.source && w.source != "" {
		t.Errorf("edit source %q, want %q", got.EditSource, w.source)
	}
}

func rerunRequest(id int64) string {
	return fmt.Sprintf("POST /repos/%s/actions/runs/%d/rerun", testRepo, id)
}
