package githubtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The fake's own rows, the ones no GitHub read of Dispatch's holds (testdata/answer-inventory.tsv's
// fake-only rows): each is a case below named by its row's id, which drives the fake over HTTP
// into that answer and checks it, and the status fakeAnswers declares for it. Every control route
// is a case, with the refusal of a body naming a member it does not know; the check-runs hold has
// a case for each row of its state table (plan.md, "State tables, one test row each"); and
// TestTheFakeAnswersEachRouteInGitHubsShape holds every contract row's answer to GitHub's own,
// captured under testdata/captured.

// captureDir holds GitHub's answers, one file per contract row (testdata/captured/README.md), and
// under openapi/ the answers GitHub's OpenAPI description gives the App's own routes.
const captureDir = "testdata/captured"

// capture is a file of captureDir: GitHub's status, the Content-Type of its answer (none for an
// answer of the OpenAPI description) and its body, trimmed as README.md says: JSON, or the text of
// an answer that is no JSON.
type capture struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    any               `json:"body"`
}

func readCapture(t *testing.T, path string) capture {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the capture %s: %v", path, err)
	}
	var captured capture
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatalf("decode the capture %s: %v", path, err)
	}
	return captured
}

// extraMembers are the members a row's answer holds that GitHub's does not, each kept on purpose:
// GitHub's list of a commit's pull requests is the list form of a pull request, which carries
// merged_at and no merged, and the fake keeps fake-github.ts's merged there, which Dispatch reads
// beside merged_at (delivery's headRow), since the harness's seeds mark a merge with merged alone
// (e2e/acceptance/ci-check.sh's fake_pull).
var extraMembers = map[string][]string{
	"commit-pulls-open":   {"$[0].merged"},
	"commit-pulls-merged": {"$[0].merged"},
}

// TestTheFakeAnswersEachRouteInGitHubsShape sends each contract row's request
// (TestDispatchsGitHubClientReadsEachAnswerOfTheFake's) to a fake seeded with the row's state and
// holds the answer to GitHub's, captured in the row's file: the same status, the status
// fakeAnswers declares, the same media type, and every member the fake answers, at every depth,
// one GitHub's answer holds too, of the same JSON type (githubShapeDifferences). A failure names
// the member's path. GitHub's answers hold many members the fake does not answer, which no reader
// of the harness reads; a row whose list GitHub cannot be brought to answer empty compares with
// its nonempty capture's object (emptyListBaseCapture).
func TestTheFakeAnswersEachRouteInGitHubsShape(t *testing.T) {
	t.Parallel()
	captures := contractCaptures(t)
	for _, row := range contractRows() {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(captureDir, captures[row.id])
			if base, ok := emptyListBaseCapture[captures[row.id]]; ok && !fileExists(path) {
				path = filepath.Join(captureDir, base)
			}
			f := newFakeSide(t, FakeConfig{})
			f.seed(t, row.seed)
			compareWithGitHub(t, row.id, path, f.send(t, row.call))
		})
	}
}

// compareWithGitHub fails t for each way got, the fake's answer of row id, differs from GitHub's
// capture at path: its status, the status fakeAnswers declares for id, its media type where the
// capture names one, and each member of its body that githubShapeDifferences names, but those
// extraMembers names for id.
func compareWithGitHub(t *testing.T, id, path string, got answer) {
	t.Helper()
	captured := readCapture(t, path)
	var differences []string
	if captured.Status != got.status {
		differences = append(differences, fmt.Sprintf("status: GitHub answered %d, the fake %d", captured.Status, got.status))
	}
	if declared := declaredStatus(id); declared != got.status {
		differences = append(differences, fmt.Sprintf("status: fakeAnswers declares %d for %s, the fake answers %d", declared, id, got.status))
	}
	if contentType, ok := captured.Headers["Content-Type"]; ok && mediaType(contentType) != mediaType(got.contentType) {
		differences = append(differences, fmt.Sprintf("Content-Type: GitHub answered %s, the fake %s", contentType, got.contentType))
	}
	if text, ok := captured.Body.(string); ok && !strings.HasPrefix(mediaType(captured.Headers["Content-Type"]), "application/json") {
		if fortyHex.MatchString(text) != fortyHex.MatchString(string(got.raw)) {
			differences = append(differences, fmt.Sprintf("$: GitHub answered the text %q, the fake %q", text, got.raw))
		}
	} else if !got.isJSON {
		differences = append(differences, fmt.Sprintf("$: the fake's body is no JSON: %q", got.raw))
	} else {
		for _, difference := range githubShapeDifferences("$", "", "", got.body, captured.Body) {
			if path, _, _ := strings.Cut(difference, ":"); !slices.Contains(extraMembers[id], path) {
				differences = append(differences, difference)
			}
		}
	}
	if len(differences) > 0 {
		t.Errorf("the fake answers otherwise than GitHub's %s:\n  %s\nthe fake: %d %s", path, strings.Join(differences, "\n  "), got.status, got.raw)
	}
}

// mediaType is a Content-Type's media type, lower case, without its parameters.
func mediaType(contentType string) string {
	media, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(media))
}

// githubShapeDifferences is each member at path or below it that the fake answers and GitHub does
// not, or that the two answer with different JSON types, named by its path ($.check_runs[0].id).
// A null on one side matches any type on the other at a member GitHub documents as nullable
// (nullableInGitHub): an open pull request's merge_commit_sha is GitHub's test merge and the fake's
// null, as fake-github.ts answered it. Each element of a list the fake answers is held to the
// element of GitHub's at its index, or to GitHub's last past its end: a capture keeps one element
// of each list (README.md). A member GitHub answers and the fake does not is no difference: no
// reader of the harness reads it. member is the name of the member at path and parent that of the
// object holding it.
func githubShapeDifferences(path, member, parent string, fake, github any) []string {
	if fakeType, githubType := jsonType(fake), jsonType(github); fakeType != githubType {
		if (fakeType == "null" || githubType == "null") && nullableInGitHub(member, parent) {
			return nil
		}
		return []string{fmt.Sprintf("%s: the fake answers %s, GitHub %s", path, fakeType, githubType)}
	}
	var differences []string
	switch fake := fake.(type) {
	case map[string]any:
		github := github.(map[string]any)
		names := make([]string, 0, len(fake))
		for name := range fake {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			inner, answered := github[name]
			if !answered {
				differences = append(differences, fmt.Sprintf("%s.%s: the fake answers it (%s), GitHub does not", path, name, jsonType(fake[name])))
				continue
			}
			differences = append(differences, githubShapeDifferences(path+"."+name, name, member, fake[name], inner)...)
		}
	case []any:
		github := github.([]any)
		if len(fake) > 0 && len(github) == 0 {
			return []string{fmt.Sprintf("%s: the fake lists %d, GitHub's capture none to compare them with", path, len(fake))}
		}
		for i := range fake {
			differences = append(differences, githubShapeDifferences(fmt.Sprintf("%s[%d]", path, i), member, parent, fake[i], github[min(i, len(github)-1)])...)
		}
	}
	return differences
}

// nullableInGitHub reports whether GitHub's description lets the member, of the object named
// parent, be null: a pull request's body, merge commit and merge time, a check run's completion
// time, conclusion and output's title and summary, and a search page's end cursor.
func nullableInGitHub(member, parent string) bool {
	switch member {
	case "body", "merge_commit_sha", "merged_at", "completed_at", "conclusion", "endCursor":
		return true
	case "title", "summary":
		return parent == "output"
	}
	return false
}

// jsonType is the JSON type of a value json.Unmarshal decoded into an any.
func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", value)
}

// declaredStatus is the status fakeAnswers declares for the answer id.
func declaredStatus(id string) int {
	for _, a := range fakeAnswers {
		if a.ID == id {
			return a.Status
		}
	}
	return 0
}

// requireAnswer fails t unless got is answer id's declared status and its body is want, compared
// as JSON.
func requireAnswer(t *testing.T, id string, got answer, want string) {
	t.Helper()
	if declared := declaredStatus(id); declared == 0 || got.status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, got.status, declared, got.raw)
	}
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted body does not decode: %v", id, err)
	}
	if !got.isJSON || !reflect.DeepEqual(got.body, wanted) {
		t.Fatalf("%s: body %s, want %s", id, got.raw, want)
	}
}

// seedRaw puts body, a JSON text whose member order a row chooses, to PUT /__fixture/repos, and
// fails t unless the fake takes it.
func (f *fakeSide) seedRaw(t *testing.T, body string) {
	t.Helper()
	if got := f.send(t, call{method: http.MethodPut, path: "/__fixture/repos", body: body}); got.status != http.StatusOK {
		t.Fatalf("seed %s: the fake answered %d %s", body, got.status, got.raw)
	}
}

// TestTheSeedReplacesEveryRepositoryAndStartsTheCountsAgain: PUT /__fixture/repos answers {ok:
// true} and replaces every repository the fake holds, and GET /__fixture/requests counts each
// check-runs read of a seeded repository, one a page, a faulted one included, by repository and
// commit, until the next seed empties the counts.
func TestTheSeedReplacesEveryRepositoryAndStartsTheCountsAgain(t *testing.T) {
	t.Parallel()
	t.Run("control-put-repos", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		requireAnswer(t, "control-put-repos", f.send(t, call{method: http.MethodPut, path: "/__fixture/repos", body: `{"acme/widgets":{"contents":"read","installation_id":690}}`}), `{"ok":true}`)
		requireAnswer(t, "repository", f.send(t, get("/repos/acme/widgets")), `{"default_branch":"main","full_name":"acme/widgets"}`)
		requireAnswer(t, "control-put-repos", f.send(t, call{method: http.MethodPut, path: "/__fixture/repos", body: `{"acme/gadgets":{"contents":"read","installation_id":691}}`}), `{"ok":true}`)
		requireAnswer(t, "repository-not-found", f.send(t, get("/repos/acme/widgets")), `{"message":"Not Found"}`)
		requireAnswer(t, "repository", f.send(t, get("/repos/acme/gadgets")), `{"default_branch":"main","full_name":"acme/gadgets"}`)
	})
	t.Run("control-get-requests", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, installed(map[string]any{
			"check_runs":       map[string]any{shaHead: []map[string]any{{"id": 1, "name": "a", "check_suite_id": 41, "status": "queued", "conclusion": nil}}},
			"check_run_faults": map[string]any{shaBase: map[string]any{"status": 500}},
		})))
		requireAnswer(t, "control-get-requests", f.send(t, get("/__fixture/requests")), `{"check_runs":{}}`)
		f.send(t, get("/repos/acme/widgets/commits/"+shaHead+"/check-runs?per_page=100&page=1"))
		f.send(t, get("/repos/acme/widgets/commits/"+shaHead+"/check-runs?per_page=100&page=2"))
		f.send(t, get("/repos/acme/widgets/commits/"+shaBase+"/check-runs"))
		f.send(t, get("/repos/acme/gadgets/commits/"+shaHead+"/check-runs"))
		requireAnswer(t, "control-get-requests", f.send(t, get("/__fixture/requests")),
			`{"check_runs":{"acme/widgets":{"`+shaHead+`":2,"`+shaBase+`":1}}}`)
		f.seed(t, repos(contractRepo, installed(nil)))
		requireAnswer(t, "control-get-requests", f.send(t, get("/__fixture/requests")), `{"check_runs":{}}`)
	})
}

// TestTheAppJWTRoutesAnswerInTheShapeOfGitHubsDescription: the App's own routes, which GitHub
// answers only to the App's JWT, so no capture of them could be made (README.md), answer as
// fake-github.ts answered them with GitHub's app_id beside, each held to the example GitHub's
// OpenAPI description gives the route (captureDir's openapi/), as the contract rows are held to
// GitHub's captured answers.
func TestTheAppJWTRoutesAnswerInTheShapeOfGitHubsDescription(t *testing.T) {
	t.Parallel()
	described := func(name string) string { return filepath.Join(captureDir, "openapi", name) }
	t.Run("repo-installation-not-found", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, map[string]any{"acme/missing": installed(map[string]any{"installation_missing": true})})
		for _, path := range []string{"/repos/acme/widgets/installation", "/repos/acme/missing/installation"} {
			got := f.send(t, get(path))
			requireAnswer(t, "repo-installation-not-found", got, `{"message":"Not Found"}`)
			compareWithGitHub(t, "repo-installation-not-found", described("not-found.json"), got)
		}
	})
	t.Run("repo-installation-full-permissions", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, installed(nil)))
		got := f.send(t, get("/repos/acme/widgets/installation"))
		requireAnswer(t, "repo-installation-full-permissions", got,
			`{"app_id":1,"app_slug":"dispatch-e2e","id":690,"permissions":{"actions":"read","contents":"read","pull_requests":"read"}}`)
		compareWithGitHub(t, "repo-installation-full-permissions", described("installation.json"), got)
	})
	t.Run("repo-installation-partial-permissions", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seedRaw(t, `{"acme/widgets":{"contents":"write","actions":"read","installation_id":690}}`)
		got := f.send(t, get("/repos/acme/widgets/installation"))
		requireAnswer(t, "repo-installation-partial-permissions", got, `{"app_id":1,"app_slug":"dispatch-e2e","id":690,"permissions":{"actions":"read","contents":"write"}}`)
		compareWithGitHub(t, "repo-installation-partial-permissions", described("installation.json"), got)
	})
	t.Run("installation-access-token", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{Now: func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 123e6, time.FixedZone("x", 3600)) }})
		got := f.send(t, call{method: http.MethodPost, path: "/app/installations/690/access_tokens", body: `{"permissions":{"contents":"read"}}`})
		requireAnswer(t, "installation-access-token", got, `{"expires_at":"2026-12-04T08:00:00.123Z","token":"ghs_fake_690"}`)
		compareWithGitHub(t, "installation-access-token", described("installation-token.json"), got)
		// The token names the installation as the path does, leading zeros and all.
		requireAnswer(t, "installation-access-token", f.send(t, call{method: http.MethodPost, path: "/app/installations/0042/access_tokens"}), `{"expires_at":"2026-12-04T08:00:00.123Z","token":"ghs_fake_0042"}`)
	})
	t.Run("app-installations-empty", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		got := f.send(t, get("/app/installations?per_page=100&page=1"))
		requireAnswer(t, "app-installations-empty", got, `[]`)
		compareWithGitHub(t, "app-installations-empty", described("base-installation-items.json"), got)
	})
	t.Run("app-installations-rows", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		// One item per installation, at the place of its first repository, with the permissions
		// of its last, as fake-github.ts's Map of them held them.
		f.seedRaw(t, `{"acme/widgets":{"contents":"read","installation_id":690},"acme/gadgets":{"contents":"none","installation_id":691},"acme/tools":{"contents":"read","actions":"read","installation_id":690}}`)
		got := f.send(t, get("/app/installations?per_page=100&page=1"))
		requireAnswer(t, "app-installations-rows", got, `[`+
			`{"account":{"login":"acme"},"app_id":1,"app_slug":"dispatch-e2e","id":690,"permissions":{"actions":"read","contents":"read"}},`+
			`{"account":{"login":"acme"},"app_id":1,"app_slug":"dispatch-e2e","id":691,"permissions":{"contents":"none"}}]`)
		compareWithGitHub(t, "app-installations-rows", described("base-installation-items.json"), got)
	})
}

// TestAnUnseededPullRequestIsAServerError: a pull request no seed names, of a seeded repository or
// another, answers 500, so Dispatch leaves the row it stored as it was rather than mark it
// unfetchable.
func TestAnUnseededPullRequestIsAServerError(t *testing.T) {
	t.Parallel()
	t.Run("pull-unseeded-500", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, installed(map[string]any{"pulls": map[string]any{"301": openPull}})))
		for _, path := range []string{"/repos/acme/widgets/pulls/302", "/repos/acme/gadgets/pulls/301", "/repos/acme/widgets/pulls/0301"} {
			requireAnswer(t, "pull-unseeded-500", f.send(t, get(path)), `{"message":"fixture has no pull request"}`)
		}
	})
}

// TestAStatusFaultAnswersItsStatusAndCountsTheRead is the last row of the check-runs hold's state
// table: a status fault armed, a read comes; the fake answers that status with GitHub's error body
// and counts the read.
func TestAStatusFaultAnswersItsStatusAndCountsTheRead(t *testing.T) {
	t.Parallel()
	t.Run("check-runs-fault", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, installed(map[string]any{
			"check_runs":       map[string]any{shaHead: []map[string]any{{"id": 1, "name": "a", "check_suite_id": 41, "status": "completed", "conclusion": "success"}}},
			"check_run_faults": map[string]any{shaHead: map[string]any{"status": 500}, shaBase: map[string]any{"status": 503}},
		})))
		requireAnswer(t, "check-runs-fault", f.send(t, checkRunsCall(shaHead)), `{"message":"Server Error"}`)
		if got := f.send(t, checkRunsCall(shaBase)); got.status != http.StatusServiceUnavailable || string(got.raw) != `{"message":"Server Error"}` {
			t.Fatalf("a check-runs read of a commit whose fault is status 503 = %d %s, want 503 Server Error", got.status, got.raw)
		}
		requireReads(t, f, shaHead, 1)
	})
}

// requireReads fails t unless the fake counts reads check-runs reads of contractRepo's sha.
func requireReads(t *testing.T, f *fakeSide, sha string, reads int) {
	t.Helper()
	if got := readsOf(t, f, sha); got != reads {
		t.Fatalf("the fake counts %d check-runs reads of %s, want %d", got, sha, reads)
	}
}

func readsOf(t *testing.T, f *fakeSide, sha string) int {
	t.Helper()
	var counts checkRunReadCounts
	if got := f.send(t, get("/__fixture/requests")); json.Unmarshal(got.raw, &counts) != nil {
		t.Fatalf("GET /__fixture/requests = %d %s", got.status, got.raw)
	}
	return counts.CheckRuns[contractRepo][sha]
}

// The check-runs hold of acceptance/ci-check.sh's section k3, one case per row of its state table
// (plan.md, "State tables, one test row each"; the status fault's row is
// TestAStatusFaultAnswersItsStatusAndCountsTheRead).

// heldRun is the check run the hold's rows seed, and heldSeed the repository that holds it with
// its commit's read held.
var heldRun = map[string]any{"id": 9105, "name": "contracts", "check_suite_id": 41, "status": "in_progress", "conclusion": nil}

func heldSeed() map[string]any {
	return repos(contractRepo, installed(map[string]any{
		"check_runs":       map[string]any{shaHead: []map[string]any{heldRun}, shaBase: []map[string]any{heldRun}},
		"check_run_faults": map[string]any{shaHead: map[string]any{"hold": true}},
	}))
}

// heldRead starts a check-runs read of shaHead on f's handler in this process, under ctx, and
// answers the channel its recorder arrives on once the handler returns, after waiting until the
// fake counts reads reads of shaHead: a read is counted and held under one lock.
func heldRead(t *testing.T, f *fakeSide, ctx context.Context, reads int) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/repos/acme/widgets/commits/"+shaHead+"/check-runs?per_page=100&page=1", nil)
	returned := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		f.fake.ServeHTTP(recorder, request)
		returned <- recorder
	}()
	testwait.Until(t, "the check-runs read to be counted", func() (int, bool) {
		got := readsOf(t, f, shaHead)
		return got, got >= reads
	})
	return returned
}

// requireHeld fails t if the read returned has answered.
func requireHeld(t *testing.T, returned <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case recorder := <-returned:
		t.Fatalf("the held read answered %d %s before its release", recorder.Code, recorder.Body)
	default:
	}
}

// requireHeldRun fails t unless recorder holds the 200 of heldRun, the run of the seed the read
// was held under.
func requireHeldRun(t *testing.T, what string, recorder *httptest.ResponseRecorder) {
	t.Helper()
	var runs checkRuns
	if err := json.Unmarshal(recorder.Body.Bytes(), &runs); recorder.Code != http.StatusOK || err != nil || runs.TotalCount != 1 || len(runs.CheckRuns) != 1 || runs.CheckRuns[0].ID != 9105 {
		t.Fatalf("%s: the held read answered %d %s, want 200 with run 9105, the run of the seed it was read under", what, recorder.Code, recorder.Body)
	}
}

// Hold armed for a commit, a check-runs read comes: the fake counts the read and holds it; a read
// of another commit is answered at once.
func TestAHeldCommitsCheckRunsReadIsCountedAndHeld(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, heldSeed())
	returned := heldRead(t, f, testwait.Context(t), 1)
	requireHeld(t, returned)
	if got := f.send(t, checkRunsCall(shaBase)); got.status != http.StatusOK || !strings.Contains(string(got.raw), `"id":9105`) {
		t.Fatalf("a read of a commit with no hold = %d %s, want it answered at once", got.status, got.raw)
	}
	requireHeld(t, returned)
	requireReads(t, f, shaHead, 1)
	f.seed(t, heldSeed())
	requireHeldRun(t, "released by the next seed", testwait.Receive(t, "the held read to answer once a seed released it", returned))
}

// Read held, its caller cancels the request (Dispatch's own 10 s deadline): the handler ends and
// writes nothing, and the hold stays armed: the next read is counted and held too.
func TestAHeldCheckRunsReadWhoseCallerGoesAwayEndsAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, heldSeed())
	ctx, cancel := context.WithCancel(testwait.Context(t))
	returned := heldRead(t, f, ctx, 1)
	cancel()
	recorder := testwait.Receive(t, "the held read's handler to end once its caller went away", returned)
	if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
		t.Fatalf("the handler of a read whose caller went away wrote %d %v %q, want nothing", recorder.Code, recorder.Header(), recorder.Body)
	}
	next := heldRead(t, f, testwait.Context(t), 2)
	requireHeld(t, next)
	f.fake.Close()
	requireHeldRun(t, "the next read, released by Close", testwait.Receive(t, "the next held read to answer once Close released it", next))
}

// Read held, PUT /__fixture/repos with another state, a reset (PUT /__fixture/repos of none) or
// the stop (Close) comes: each releases it, and it answers the runs of the seed it was read under.
// A read after Close is not held.
func TestAHeldCheckRunsReadIsReleasedByAReseedAResetOrClose(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		release func(t *testing.T, f *fakeSide)
	}{
		{"reseed", func(t *testing.T, f *fakeSide) {
			f.seed(t, checkRunsSeed(map[string]any{"id": 9200, "name": "other", "check_suite_id": 42, "status": "queued", "conclusion": nil}))
		}},
		{"reset", func(t *testing.T, f *fakeSide) { f.seed(t, map[string]any{}) }},
		{"close", func(t *testing.T, f *fakeSide) {
			f.fake.Close()
			f.fake.Close()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSide(t, FakeConfig{})
			f.seed(t, heldSeed())
			returned := heldRead(t, f, testwait.Context(t), 1)
			requireHeld(t, returned)
			c.release(t, f)
			requireHeldRun(t, "released by "+c.name, testwait.Receive(t, "the held read to answer once "+c.name+" released it", returned))
		})
	}
	t.Run("after close", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, heldSeed())
		f.fake.Close()
		if got := f.send(t, checkRunsCall(shaHead)); got.status != http.StatusOK || !strings.Contains(string(got.raw), `"id":9105`) {
			t.Fatalf("a read after Close = %d %s, want it answered at once", got.status, got.raw)
		}
		requireReads(t, f, shaHead, 1)
	})
}

// TestHealthzAnswersEveryMethod: /healthz, the harness's readiness probe, answers {ok: true} to
// any method.
func TestHealthzAnswersEveryMethod(t *testing.T) {
	t.Parallel()
	t.Run("healthz", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			requireAnswer(t, "healthz", f.send(t, call{method: method, path: "/healthz"}), `{"ok":true}`)
		}
	})
}

// TestEveryOtherRouteIsTheFakesPlainNotFound: a path the fake does not serve, and a served path
// under another method, answers 404 plain text "not found", as fake-github.ts did.
func TestEveryOtherRouteIsTheFakesPlainNotFound(t *testing.T) {
	t.Parallel()
	t.Run("catch-all-404", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, withFiles()))
		for _, c := range []call{
			get("/__fixture/repos"),
			{method: http.MethodPut, path: "/__fixture/requests"},
			{method: http.MethodPost, path: "/repos/acme/widgets"},
			{method: http.MethodDelete, path: "/repos/acme/widgets/pulls/301"},
			get("/graphql"),
			get("/app/installations/690"),
			get("/app/installations/690/access_tokens"),
			{method: http.MethodPost, path: "/app/installations/x690/access_tokens"},
			{method: http.MethodPost, path: "/app/installations"},
			get("/repos/acme/widgets/pulls/301/commits"),
			get("/repos/acme/widgets/pulls/abc"),
			get("/repos/acme/widgets/commits/main/status"),
			get("/repos/acme/widgets/commits/"),
			get("/repos/acme/widgets/compare/"),
			get("/repos/acme/widgets/git/blobs/blob-"),
			get("/repos/acme/widgets/git/blobs/overview.md"),
			get("/repos/acme/widgets/git/ref/heads/main/x"),
			get("/repos/acme/widgets/"),
			get("/repos//widgets"),
			get("/repos/acme"),
			get("/v1/no-such-route"),
		} {
			if got := f.send(t, c); got.status != declaredStatus("catch-all-404") || !isCatchAll(got) {
				t.Errorf("%s %s = %d %q (%s), want 404 plain text not found", c.method, c.path, got.status, got.raw, got.contentType)
			}
		}
	})
}

// TestTheSeedRefusesWhatItDoesNotKnow: PUT /__fixture/repos refuses, 400 {code: invalid_fixture,
// error}, a member it does not know, at any depth, naming the route and the member - hold_ms, the
// wait a hold replaced, among them - a check-runs fault that names neither or both of its forms or
// a status no HTTP answer has, and a body that is not one JSON object; the repositories the fake
// held before stay as they were.
func TestTheSeedRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	t.Run("control-invalid-body", func(t *testing.T) {
		t.Parallel()
		f := newFakeSide(t, FakeConfig{})
		f.seed(t, repos(contractRepo, installed(nil)))
		repo := func(members string) string {
			return `{"acme/gadgets":{"contents":"read","installation_id":691` + members + `}}`
		}
		for _, c := range []struct{ body, names string }{
			{repo(`,"check_run_faults":{"` + shaHead + `":{"hold_ms":12000}}`), `"hold_ms"`},
			{repo(`,"installed":true`), `"installed"`},
			{repo(`,"pulls":{"301":{"head_sha":"` + shaHead + `","state":"open","title":"t","number":301}}`), `"number"`},
			{repo(`,"check_runs":{"` + shaHead + `":[{"id":1,"name":"a","check_suite_id":1,"status":"queued","conclusion":null,"head_sha":"x"}]}`), `"head_sha"`},
			{repo(`,"check_runs":{"` + shaHead + `":[{"id":1,"name":"a","check_suite_id":1,"status":"queued","conclusion":null,"output":{"title":null,"summary":null,"text":"t"}}]}`), `"text"`},
			{repo(`,"workflow_runs":{"` + shaHead + `":[{"id":1,"name":"a","check_suite_id":1,"event":"push","head_sha":"x"}]}`), `"head_sha"`},
			{repo(`,"check_run_faults":{"` + shaHead + `":{"status":500,"hold":true}}`), "name one of status and hold: true"},
			{repo(`,"check_run_faults":{"` + shaHead + `":{"hold":false}}`), "name one of status and hold: true"},
			{repo(`,"check_run_faults":{"` + shaHead + `":{}}`), "name one of status and hold: true"},
			{repo(`,"check_run_faults":{"` + shaHead + `":{"status":99}}`), "status 99 is no HTTP status"},
			{repo(`,"files":{"overview.md":1}`), `"overview.md"`},
			{repo(`,"installation_id":1.5`), `installation_id`},
			{`not json`, "invalid character"},
			{`{"acme/gadgets":{"contents":"read","installation_id":691}} {}`, "more than one JSON value"},
			{`null`, "want a JSON object"},
			{`[]`, "want a JSON object"},
			{``, "EOF"},
		} {
			got := f.send(t, call{method: http.MethodPut, path: "/__fixture/repos", body: c.body})
			refusal, _ := got.body.(map[string]any)
			message, _ := refusal["error"].(string)
			if got.status != declaredStatus("control-invalid-body") || refusal["code"] != invalidFixtureCode || len(refusal) != 2 ||
				!strings.HasPrefix(message, "PUT /__fixture/repos: ") || !strings.Contains(message, c.names) {
				t.Errorf("PUT /__fixture/repos %s = %d %s, want 400 {code: invalid_fixture, error} naming the route and %s", c.body, got.status, got.raw, c.names)
			}
		}
		requireAnswer(t, "repository", f.send(t, get("/repos/acme/widgets")), `{"default_branch":"main","full_name":"acme/widgets"}`)
		requireAnswer(t, "repository-not-found", f.send(t, get("/repos/acme/gadgets")), `{"message":"Not Found"}`)
	})
}

// TestTheCommitIsTheOneFakeGitHubTsDerived: the commit a repository's files derive is
// fake-github.ts's, Bun's SHA-1 of JSON.stringify of the files, so every row that reads a commit
// reads the one it read: none ({}), one note, names in the order a JavaScript object holds them
// (an array index first, ascending), and the text JSON.stringify escapes and the text it does not.
// The branch, the commits read and the tree all answer it.
func TestTheCommitIsTheOneFakeGitHubTsDerived(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ files, commit string }{
		{``, noFilesCommit},
		{`,"files":{}`, noFilesCommit},
		{`,"files":null`, noFilesCommit},
		{`,"files":{"overview.md":"# Overview\n"}`, overviewCommit},
		{`,"files":{"z.md":"last","a.md":"first","10":"an index key","2":"another"}`, "1d96d6b1d444bb89aaf71860272e07b059df6c50"},
		{`,"files":{"z.md":"dropped","a.md":"first","10":"an index key","2":"another","z.md":"last"}`, "1d96d6b1d444bb89aaf71860272e07b059df6c50"},
		{`,"files":{"quote.md":"a \"quoted\" \\ back\tslash\r\n<tag> & é \u2028 \u0001 \u001f \u007f 😀"}`, "202f2f3cda1493df0cfc6ff5ae9e7769dd203802"},
	} {
		f := newFakeSide(t, FakeConfig{})
		f.seedRaw(t, `{"acme/widgets":{"contents":"read","installation_id":690`+c.files+`}}`)
		requireAnswer(t, "branch-ref", f.send(t, get("/repos/acme/widgets/git/ref/heads/main")), `{"object":{"sha":"`+c.commit+`","type":"commit"},"ref":"refs/heads/main"}`)
		if got := f.send(t, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", accept: "application/vnd.github.sha"}); string(got.raw) != c.commit {
			t.Errorf("files %s: the commits read answered %s, want %s", c.files, got.raw, c.commit)
		}
		if got := f.send(t, get("/repos/acme/widgets/git/trees/"+c.commit+":.dispatch%2Farchitecture")); !strings.Contains(string(got.raw), `"sha":"tree-`+c.commit+`"`) {
			t.Errorf("files %s: the tree read answered %s, want sha tree-%s", c.files, got.raw, c.commit)
		}
	}
	f := newFakeSide(t, FakeConfig{})
	f.seedRaw(t, `{"acme/widgets":{"contents":"read","installation_id":690,"files":{"z.md":"last","a.md":"first","10":"x","2":"y"}}}`)
	got := f.send(t, get("/repos/acme/widgets/git/trees/"+shaHead+":.dispatch%2Farchitecture"))
	var listing treeListing
	if err := json.Unmarshal(got.raw, &listing); err != nil {
		t.Fatalf("the tree read answered %d %s", got.status, got.raw)
	}
	var paths []string
	for _, entry := range listing.Tree {
		paths = append(paths, entry.Path)
	}
	if want := []string{"2", "10", "z.md", "a.md"}; !slices.Equal(paths, want) {
		t.Fatalf("the tree lists %q, want %q, the order of fake-github.ts's Object.keys", paths, want)
	}
}

// TestTheListsArePagedAsFakeGitHubTsPagedThem: the check runs and the workflow runs of a commit are
// paged as fake-github.ts paged them (pageOf): per_page, 30 unless given and at most 100, and page,
// 1 unless given, each read as JavaScript's Number reads it and the page cut as
// Array.prototype.slice cuts one; each page answers total_count, the whole list's length. Each
// case is Bun's answer of fake-github.ts's pageOf over five items.
func TestTheListsArePagedAsFakeGitHubTsPagedThem(t *testing.T) {
	t.Parallel()
	var runs, seededRuns []map[string]any
	for id := 1; id <= 5; id++ {
		runs = append(runs, map[string]any{"id": id, "name": "run", "check_suite_id": 41, "status": "queued", "conclusion": nil})
		seededRuns = append(seededRuns, map[string]any{"id": id, "name": "run", "check_suite_id": 41, "event": "push"})
	}
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, repos(contractRepo, installed(map[string]any{"check_runs": map[string]any{shaHead: runs}, "workflow_runs": map[string]any{shaHead: seededRuns}})))
	for _, c := range []struct {
		query string
		ids   []int64
	}{
		{"", []int64{1, 2, 3, 4, 5}},
		{"per_page=2&page=2", []int64{3, 4}},
		{"per_page=2&page=3", []int64{5}},
		{"per_page=200", []int64{1, 2, 3, 4, 5}},
		{"per_page=0", nil},
		{"per_page=abc", nil},
		{"page=0&per_page=2", nil},
		{"page=-1&per_page=2", []int64{2, 3}},
		{"page=1.5&per_page=2", []int64{2, 3}},
		{"per_page=0x2&page=2", []int64{3, 4}},
		{"per_page=%202%20&page=2", []int64{3, 4}},
		{"per_page=&page=1", nil},
		{"per_page=2&page=", nil},
		{"per_page=2&per_page=3&page=2", []int64{3, 4}},
	} {
		var checks checkRuns
		got := f.send(t, get("/repos/acme/widgets/commits/"+shaHead+"/check-runs?"+c.query))
		if err := json.Unmarshal(got.raw, &checks); err != nil || checks.TotalCount != 5 {
			t.Fatalf("?%s: the check runs answered %d %s, want total_count 5", c.query, got.status, got.raw)
		}
		var ids []int64
		for _, run := range checks.CheckRuns {
			ids = append(ids, run.ID)
		}
		if !slices.Equal(ids, c.ids) {
			t.Errorf("?%s: the check runs page holds %v, want %v", c.query, ids, c.ids)
		}
		var listed workflowRuns
		got = f.send(t, get("/repos/acme/widgets/actions/runs?head_sha="+shaHead+"&"+c.query))
		if err := json.Unmarshal(got.raw, &listed); err != nil || listed.TotalCount != 5 {
			t.Fatalf("?%s: the workflow runs answered %d %s, want total_count 5", c.query, got.status, got.raw)
		}
		ids = nil
		for _, run := range listed.WorkflowRuns {
			ids = append(ids, run.ID)
		}
		if !slices.Equal(ids, c.ids) {
			t.Errorf("?%s: the workflow runs page holds %v, want %v", c.query, ids, c.ids)
		}
	}
}

// TestTheCommitsReadHoldsEveryCommitTheSeedNames: the commits read answers 200 for each commit a
// seed attaches something to, the commit its files derive and each bare commit it names, and 422
// No commit found for SHA for any other 40-hex ref; a ref that is no 40-hex SHA is a commit-ish,
// which answers the repository's commit.
func TestTheCommitsReadHoldsEveryCommitTheSeedNames(t *testing.T) {
	t.Parallel()
	held := func(n int) string { return fmt.Sprintf("%040x", n) }
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, repos(contractRepo, installed(map[string]any{
		"files":          map[string]any{"overview.md": overviewFile},
		"commit_pulls":   map[string]any{held(1): []int{}},
		"pulls":          map[string]any{"7": map[string]any{"head_sha": held(2), "state": "open", "title": "t"}},
		"branch_commits": map[string]any{"main": []string{held(3)}},
		"check_runs":     map[string]any{held(4): []map[string]any{}},
		"workflow_runs":  map[string]any{held(5): []map[string]any{}},
		"commits":        []string{held(6)},
	})))
	for _, sha := range []string{overviewCommit, held(1), held(2), held(3), held(4), held(5), held(6)} {
		requireAnswer(t, "commit", f.send(t, get("/repos/acme/widgets/commits/"+sha)), `{"sha":"`+sha+`"}`)
	}
	requireAnswer(t, "commit-unknown-sha", f.send(t, get("/repos/acme/widgets/commits/"+held(7))), `{"message":"No commit found for SHA: `+held(7)+`"}`)
	for _, ref := range []string{"main", "refs%2Fheads%2Fmain", strings.ToUpper(shaHead), shaHead[:39]} {
		requireAnswer(t, "commit", f.send(t, get("/repos/acme/widgets/commits/"+ref)), `{"sha":"`+overviewCommit+`"}`)
	}
}

// TestTheCommitsReadAnswersTheBareShaToItsMediaType: the commits read answers the commit's sha
// alone, as text of GitHub's own media type, to a request that asks for application/vnd.github.sha
// as Ref and HasCommit ask, and its JSON to any other.
func TestTheCommitsReadAnswersTheBareShaToItsMediaType(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, repos(contractRepo, withFiles()))
	got := f.send(t, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", accept: "application/vnd.github.sha"})
	if got.status != declaredStatus("commit-sha-media-type") || !fortyHex.Match(got.raw) || string(got.raw) != overviewCommit || mediaType(got.contentType) != "application/vnd.github.sha" {
		t.Fatalf("the commits read answered %d %q (%s) to Accept: application/vnd.github.sha, want 200 %s as application/vnd.github.sha", got.status, got.raw, got.contentType, overviewCommit)
	}
	requireAnswer(t, "commit", f.send(t, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", accept: "application/vnd.github+json"}), `{"sha":"`+overviewCommit+`"}`)
}
