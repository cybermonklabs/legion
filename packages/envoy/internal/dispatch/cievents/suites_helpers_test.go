package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// holdSuite stores run's suite whole, straight into its tables: attempt 1 of a workflow run
// completed and the suite completed with a count of 1, so a test of a run's own gaps reads no gap
// of its suite (plan D5). Both rows sit at stream sequence 1.
func holdSuite(t *testing.T, pool *store.Pool, run testRun) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path,
		event, status, conclusion, run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', $5, $5, $5, $5, 1, $6, 'held')`,
		run.suite+1, run.suite, run.repo, run.sha, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
		status, conclusion, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at,
		last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, $6, 'completed', 'success', 1, true, $7, 1, $7, $7, 1, $8, 'held')`,
		run.suite, testRepoID, run.repo, run.sha, testApp, testAppSlug, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
}

// The handlers a test applies its messages with, by kind.
var testHandlers = map[string]Handler{
	contracts.GithubCheckRun:    CheckRunHandler(),
	contracts.GithubCheckSuite:  CheckSuiteHandler(),
	contracts.GithubWorkflowRun: WorkflowRunHandler(),
	contracts.GithubWorkflowJob: WorkflowJobHandler(),
	contracts.GithubStatusKind:  StatusHandler(),
}

// applyEach applies each of msgs with its kind's handler, each in a transaction of its own, and
// answers what the last one changed.
func applyEach(t *testing.T, pool *store.Pool, msgs ...Message) Applied {
	t.Helper()
	var applied Applied
	for _, msg := range msgs {
		handler, ok := testHandlers[msg.Kind]
		if !ok {
			t.Fatalf("no test handler for %s", msg.Kind)
		}
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		applied, err = handler.Apply(ctx, tx, msg)
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %s message %d: %v", msg.Kind, msg.StreamSeq, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return applied
}

// sequence numbers a test's messages, from first on.
type sequence struct{ next uint64 }

func (s *sequence) take() uint64 {
	s.next++
	return s.next
}

// stamp is a GitHub time, whole seconds after testStart.
func stamp(seconds int) time.Time { return testStart.Add(time.Duration(seconds) * time.Second) }

// githubTime is t as GitHub writes it, or nil (JSON null) for the zero time.
func githubTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// testRepository is the repository member every test delivery carries.
func testRepository(defaultBranch string) map[string]any {
	return map[string]any{"id": testRepoID, "full_name": testRepo, "name": "octo-repo", "default_branch": defaultBranch}
}

// testSuite names the check suite of a test, completed with count runs at updated.
type testSuite struct {
	id         int64
	sha        string
	app        int64
	status     string
	conclusion any
	count      int
	updated    time.Time
}

func newTestSuite(id int64, sha string, count int, updated time.Time) testSuite {
	return testSuite{id: id, sha: sha, app: testApp, status: "completed", conclusion: "success", count: count, updated: updated}
}

// object is the suite as GitHub's delivery and REST answer carry it, from the recorded example.
func (s testSuite) object(t *testing.T) map[string]any {
	t.Helper()
	suite := readRecorded(t, "check_suite-completed.json")["check_suite"].(map[string]any)
	suite["id"], suite["head_sha"], suite["status"], suite["conclusion"] = s.id, s.sha, s.status, s.conclusion
	suite["latest_check_runs_count"], suite["updated_at"] = s.count, githubTime(s.updated)
	suite["app"] = map[string]any{"id": s.app, "slug": testAppSlug}
	return suite
}

// delivery is the suite's check_suite delivery at seq.
func (s testSuite) delivery(t *testing.T, seq uint64) Message {
	t.Helper()
	return deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
		"action": "completed", "check_suite": s.object(t), "repository": testRepository("main"),
	}), seq)
}

// answer is a repair answer of the suite read at readAt, with the boundary 0 of testEpoch, at seq.
func (s testSuite) answer(t *testing.T, need string, readAt time.Time, seq uint64) Message {
	t.Helper()
	body := s.object(t)
	body["repository"] = testRepository("main")
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: testRepo, ObjectID: s.id, Need: need, HeadSHA: s.sha,
		Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: mustJSON(t, body),
	}, seq)
}

// testAttempt names one attempt of a workflow run of a test.
type testAttempt struct {
	run        int64
	attempt    int
	suite      int64
	sha        string
	started    time.Time // zero: null
	updated    time.Time
	status     string
	conclusion any
	event      string
	branch     string
	path       string
}

func newTestAttempt(run int64, attempt int, suite int64, sha string, started time.Time) testAttempt {
	return testAttempt{run: run, attempt: attempt, suite: suite, sha: sha, started: started, updated: started.Add(time.Minute),
		status: "completed", conclusion: "success", event: "pull_request", branch: "feature", path: ".github/workflows/ci.yaml"}
}

// object is the workflow run as GitHub's delivery carries it, from the recorded example.
func (a testAttempt) object(t *testing.T) map[string]any {
	t.Helper()
	run := readRecorded(t, "workflow_run-completed.json")["workflow_run"].(map[string]any)
	run["id"], run["run_attempt"], run["check_suite_id"], run["head_sha"] = a.run, a.attempt, a.suite, a.sha
	run["run_started_at"], run["updated_at"] = githubTime(a.started), githubTime(a.updated)
	run["status"], run["conclusion"], run["event"], run["head_branch"], run["path"] = a.status, a.conclusion, a.event, a.branch, a.path
	return run
}

// delivery is the attempt's workflow_run delivery at seq, its repository's default branch main.
func (a testAttempt) delivery(t *testing.T, seq uint64) Message {
	t.Helper()
	action := "completed"
	if a.status != "completed" {
		action = "requested"
	}
	return deliveryOf(t, contracts.GithubWorkflowRun, mustJSON(t, map[string]any{
		"action": action, "workflow_run": a.object(t), "repository": testRepository("main"),
	}), seq)
}

// runDelivery is a check_run delivery of run id in suite at the head sha, named name, at seq.
func runDelivery(t *testing.T, id, suite int64, sha, name string, started, completed time.Time, seq uint64) Message {
	t.Helper()
	run := testRun{id: id, suite: suite, sha: sha, repo: testRepo}
	status := "completed"
	if completed.IsZero() {
		status = "in_progress"
	}
	return delivery(t, recorded(t, status, run, func(_, checkRun map[string]any) {
		checkRun["name"], checkRun["status"], checkRun["started_at"] = name, status, githubTime(started)
		checkRun["completed_at"] = githubTime(completed)
		if status == "completed" {
			checkRun["conclusion"] = "success"
		} else {
			checkRun["conclusion"] = nil
		}
	}), seq)
}

// insertJob writes a ci_workflow_jobs row placing job id (its check run's id) in attempt of run, as
// W2-E4's workflow_job handler writes it.
func insertJob(t *testing.T, pool *store.Pool, id, run int64, attempt int, sha string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status,
		conclusion, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, 'completed', 'success', $6, $6, 1, $7, 'job')
		on conflict (job_id) do update set run_attempt = excluded.run_attempt`, id, testRepo, sha, run, attempt, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
}

// listRun writes listed_attempt on run id, as a filter=latest listing answer for attempt places it.
func listRun(t *testing.T, pool *store.Pool, id int64, attempt int) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update ci_check_runs set listed_attempt = $2 where check_run_id = $1`, id, attempt); err != nil {
		t.Fatal(err)
	}
}

// suiteOf is the suite id of head, and whether the head holds it.
func suiteOf(head Head, id int64) (Suite, bool) {
	i := slices.IndexFunc(head.Suites, func(s Suite) bool { return s.ID == id })
	if i < 0 {
		return Suite{}, false
	}
	return head.Suites[i], true
}

// mustSuite is the suite id of head; the test fails where the head holds none.
func mustSuite(t *testing.T, head Head, id int64) Suite {
	t.Helper()
	s, ok := suiteOf(head, id)
	if !ok {
		t.Fatalf("the head holds no suite %d: %+v", id, head.Suites)
	}
	return s
}

// gapsOf are head's gaps of reason.
func gapsOf(head Head, reason string) []Gap {
	var gaps []Gap
	for _, gap := range head.Missing {
		if gap.Reason == reason {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// readRecorded is the recorded GitHub example name (scripts/fixtures/github/recorded), decoded
// with its numbers kept.
func readRecorded(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatalf("read the recorded %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	body := map[string]any{}
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the recorded %s: %v", name, err)
	}
	return body
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// suiteFixture is one recorded suite of GitHub's REST answers (scripts/fixtures/github/recorded/
// suite-*.json): the suite, and its filter=latest and filter=all runs listings.
type suiteFixture struct {
	suite       map[string]any
	latest, all []map[string]any
}

func loadSuiteFixture(t *testing.T, name string) suiteFixture {
	t.Helper()
	body := readRecorded(t, name)
	runs := func(member string) []map[string]any {
		listed := body[member].(map[string]any)["check_runs"].([]any)
		out := make([]map[string]any, len(listed))
		for i, run := range listed {
			out[i] = run.(map[string]any)
		}
		return out
	}
	return suiteFixture{suite: body["suite"].(map[string]any), latest: runs("latest"), all: runs("all")}
}

// id is the fixture's suite id.
func (f suiteFixture) id(t *testing.T) int64 { return number(t, f.suite["id"]) }

// latestIDs are the ids of the newest attempt's runs, the filter=latest listing's.
func (f suiteFixture) latestIDs(t *testing.T) []int64 {
	ids := make([]int64, len(f.latest))
	for i, run := range f.latest {
		ids[i] = number(t, run["id"])
	}
	return ids
}

// updated is the suite's updated_at.
func (f suiteFixture) updated(t *testing.T) time.Time {
	t.Helper()
	updated, err := time.Parse(time.RFC3339, f.suite["updated_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

// earliestLatestStart is the earliest started_at of the newest attempt's runs.
func (f suiteFixture) earliestLatestStart(t *testing.T) time.Time {
	t.Helper()
	var earliest time.Time
	for _, run := range f.latest {
		started, err := time.Parse(time.RFC3339, run["started_at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if earliest.IsZero() || started.Before(earliest) {
			earliest = started
		}
	}
	return earliest
}

func number(t *testing.T, value any) int64 {
	t.Helper()
	n, err := value.(json.Number).Int64()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// fed is how feedFixture stores a fixture.
type fed struct {
	attempts int                        // the newest attempt n; workflow-run attempts 1 to n are stored
	runs     func(id int64) bool        // which of the all listing's runs are stored; nil for every one
	place    func(id int64) (int, bool) // the attempt a job row places run id in; nil for none
}

// feedFixture stores f at the head sha through the handlers, rewritten to the test's App and
// repository: the workflow-run attempts 1 to n of run 9000, n started at the newest attempt's
// earliest run start and the earlier ones an hour apart before it; each run of the all listing that
// how.runs keeps, as its completed check_run delivery with its own id, name, status, conclusion and
// times; the suite's own answer as its completed check_suite delivery; and, after them, a
// ci_workflow_jobs row for each run how.place places.
func feedFixture(t *testing.T, pool *store.Pool, f suiteFixture, sha string, how fed, seq *sequence) {
	t.Helper()
	suiteID := f.id(t)
	start := f.earliestLatestStart(t)
	for n := 1; n <= how.attempts; n++ {
		attempt := newTestAttempt(9000, n, suiteID, sha, start.Add(-time.Duration(how.attempts-n)*time.Hour))
		attempt.updated = f.updated(t)
		applyEach(t, pool, attempt.delivery(t, seq.take()))
	}
	app := map[string]any{"id": testApp, "slug": testAppSlug}
	for _, run := range f.all {
		id := number(t, run["id"])
		if how.runs != nil && !how.runs(id) {
			continue
		}
		checkRun := maps.Clone(run)
		checkRun["app"], checkRun["head_sha"], checkRun["check_suite"] = app, sha, map[string]any{"id": suiteID}
		applyEach(t, pool, deliveryOf(t, contracts.GithubCheckRun, mustJSON(t, map[string]any{
			"action": "completed", "check_run": checkRun, "repository": testRepository("main"),
		}), seq.take()))
	}
	suite := maps.Clone(f.suite)
	suite["app"], suite["head_sha"] = app, sha
	applyEach(t, pool, deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
		"action": "completed", "check_suite": suite, "repository": testRepository("main"),
	}), seq.take()))
	if how.place == nil {
		return
	}
	for _, run := range f.all {
		id := number(t, run["id"])
		if attempt, ok := how.place(id); ok {
			insertJob(t, pool, id, 9000, attempt, sha)
		}
	}
}

// inLatest places each of the newest attempt n's runs in n, and every other in attempt 1.
func inLatest(f suiteFixture, t *testing.T, n int) func(int64) (int, bool) {
	latest := f.latestIDs(t)
	return func(id int64) (int, bool) {
		if slices.Contains(latest, id) {
			return n, true
		}
		return 1, true
	}
}

// runName is the name of run id in f's all listing.
func (f suiteFixture) runName(t *testing.T, id int64) string {
	t.Helper()
	for _, run := range f.all {
		if number(t, run["id"]) == id {
			return run["name"].(string)
		}
	}
	t.Fatalf("the fixture holds no run %d", id)
	return ""
}

// stringer formats a head's gaps for a failure message.
func gapText(head Head) string { return fmt.Sprintf("%+v", head.Missing) }
