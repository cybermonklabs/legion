// Package cieventstest writes GitHub's CI deliveries into Dispatch's CI record for a test, as the
// CI-lane intake writes them: each delivery as the listener's copy of it, applied by the build's
// handlers (cievents.Default, cievents.ApplyBatch) in one transaction that also marks the check
// states owed at each head it changed (cievents.MarkOwed), as the intake's commit does. A test of a
// reader of the record (the results routes, the check states settler, the merge bot gate, the merge
// window) seeds the record through it rather than writing the record's tables by hand, so the rows
// are the ones the handlers write.
//
// The record reads a head whole only on an active CI lane, and only from facts whose GitHub source
// time is more than five minutes after the lane's latest activation (cievents' lanestart.go). So New
// records an activation long before any time a test writes (ActivateLongAgo), where the database
// holds no control of the lane, and each check_run and check_suite delivery the Writer writes carries
// its suite's created_at, as GitHub's do, at or before the suite's first run's start.
package cieventstest

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubActionsApp is GitHub Actions' App: its id and its slug.
const (
	GitHubActionsApp     = int64(15368)
	GitHubActionsAppSlug = "github-actions"
)

const epoch = int64(1766000000000000)

// Run is one check run a test writes. Status "" is completed; Conclusion is GitHub's word, "" for a
// run that has not completed. AppID 0 is GitHub Actions, AppSlug "" its slug for GitHub Actions and
// "app-<id>" for another App. StartedAt zero is one minute before CompletedAt, or the Writer's
// clock where both are zero; CompletedAt zero, for a completed run, is a minute after StartedAt.
type Run struct {
	Repo, SHA, Name string
	ID, SuiteID     int64
	AppID           int64
	AppSlug         string
	Status          string
	Conclusion      string
	StartedAt       time.Time
	CompletedAt     time.Time
	URL             string
	Title, Summary  string
}

// Suite is one check suite of a head, completed with Count runs in its newest attempt. A suite of
// GitHub Actions (AppID 0) also has its workflow run's attempts 1 to Attempt (RunID, Path, Event),
// completed, written before the suite's completion so the completion is current, and the record
// then holds every fact the selection reads of it. Attempt 0 is 1, Event "" is pull_request, Path ""
// is .github/workflows/ci.yaml, RunID 0 is the suite's id plus one. Attempt k starts at Starts[k-1]
// where Starts gives it, else StartedAt (zero: the Writer's clock) plus k-1 minutes. Where Attempt
// is above 1, the record counts only the runs placed in it (Place). NoWorkflowRun writes a GitHub
// Actions suite's completion alone, with no workflow_run delivery, so the record holds the gap of a
// suite with no workflow run (cievents.GapNoWorkflowRun).
type Suite struct {
	Repo, SHA     string
	ID            int64
	AppID         int64
	AppSlug       string
	Count         int
	RunID         int64
	Attempt       int
	Path, Event   string
	StartedAt     time.Time
	Starts        []time.Time
	NoWorkflowRun bool
}

// Attempt is one attempt of a GitHub Actions workflow run, completed or, with another Status, as far
// as GitHub's word for it. Path and Event are as a Suite's.
type Attempt struct {
	Repo, SHA           string
	SuiteID, RunID      int64
	Number              int
	Status, Path, Event string
	StartedAt           time.Time
}

// Status is one commit status a test writes. State is GitHub's word; CreatedAt zero is the Writer's
// clock.
type Status struct {
	Repo, SHA, Context, State string
	CreatedAt                 time.Time
	TargetURL                 string
}

// Writer writes deliveries into pool's record, each at the next stream sequence. It keeps the
// created_at it gave each suite (createdAt).
type Writer struct {
	t           testing.TB
	pool        *store.Pool
	seq         atomic.Uint64
	now         time.Time
	streamEpoch int64
	mu          sync.Mutex
	created     map[suiteKey]time.Time
}

var statusID atomic.Int64

type suiteKey struct {
	repo, sha string
	id        int64
}

// New is a Writer of pool's record, on a lane activated long ago (ActivateLongAgo). Its clock
// starts an hour before the test.
func New(t testing.TB, pool *store.Pool) *Writer {
	ActivateLongAgo(t, pool)
	return &Writer{t: t, pool: pool, now: time.Now().UTC().Add(-time.Hour).Truncate(time.Second), streamEpoch: epoch, created: map[suiteKey]time.Time{}}
}

func (w *Writer) OnStream(epoch int64) *Writer {
	w.streamEpoch = epoch
	return w
}

// LaneActivatedAt is the time of the activation ActivateLongAgo records: before every GitHub time a
// test writes.
var LaneActivatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// ActivateLongAgo records an activation of the CI lane, generation 1, at LaneActivatedAt, which
// serves since its full backfill, in pool's database where ci_lane_controls holds no row, as the
// intake writes one (cievents.LaneControlHandler) and cievents.SetServing lets it serve, but for its
// times, which both take from the database's clock. A database whose lane a test already activated
// or suspended keeps its controls as they are, and a second call writes nothing.
func ActivateLongAgo(t testing.TB, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at, serving)
		select 1, 'activate', 'cieventstest-long-ago', 'cieventstest', $1, 0, 0, 'lane-control:1:cieventstest-long-ago', '{}', $1, true
		where not exists (select 1 from ci_lane_controls)
		on conflict do nothing`, LaneActivatedAt); err != nil {
		t.Fatalf("cieventstest: record the CI lane's activation: %v", err)
	}
}

func (w *Writer) createdAt(repo, sha string, id int64, start time.Time) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := suiteKey{strings.ToLower(repo), sha, id}
	if held, ok := w.created[key]; ok && held.Before(start) {
		return held
	}
	w.created[key] = start
	return start
}

// Runs writes each of runs as its check_run delivery, in one batch.
func (w *Writer) Runs(runs ...Run) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(runs))
	for _, run := range runs {
		raws = append(raws, w.raw(contracts.GithubCheckRun, run.Repo, runAction(run), map[string]any{
			"action": runAction(run), "check_run": w.runObject(run), "repository": repository(run.Repo),
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// RunObjects writes each of objects, check runs as GitHub's REST answer or delivery carries them,
// as its check_run delivery of repo, its head_sha set to sha, in one batch. An object whose
// check_suite carries no created_at gets its suite's (createdAt), at or before its started_at, else
// the Writer's clock.
func (w *Writer) RunObjects(repo, sha string, objects ...map[string]any) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(objects))
	for _, object := range objects {
		run := make(map[string]any, len(object)+1)
		for key, value := range object {
			run[key] = value
		}
		run["head_sha"] = sha
		listed, _ := run["check_suite"].(map[string]any)
		if _, carried := listed["created_at"]; !carried {
			start := w.now
			if text, ok := run["started_at"].(string); ok {
				if at, err := time.Parse(time.RFC3339, text); err == nil {
					start = at
				}
			}
			suite := make(map[string]any, len(listed)+1)
			for key, value := range listed {
				suite[key] = value
			}
			suite["created_at"] = stamp(w.createdAt(repo, sha, numberOf(listed["id"]), start))
			run["check_suite"] = suite
		}
		action := "completed"
		if status, _ := run["status"].(string); status != "" && status != "completed" {
			action = "created"
		}
		raws = append(raws, w.raw(contracts.GithubCheckRun, repo, action, map[string]any{
			"action": action, "check_run": run, "repository": repository(repo),
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// WorkflowRunObjects writes each of objects, workflow runs as GitHub's REST answer or delivery carries
// them, as its workflow_run delivery of repo, its head_sha set to sha, in one batch.
func (w *Writer) WorkflowRunObjects(repo, sha string, objects ...map[string]any) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(objects))
	for _, object := range objects {
		run := maps.Clone(object)
		run["head_sha"] = sha
		action := "in_progress"
		if run["status"] == "completed" {
			action = "completed"
		}
		raws = append(raws, w.raw(contracts.GithubWorkflowRun, repo, action, map[string]any{
			"action": action, "workflow_run": run, "repository": repository(repo),
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// Statuses writes each of statuses as its status delivery, in one batch.
func (w *Writer) Statuses(statuses ...Status) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(statuses))
	for _, status := range statuses {
		created := status.CreatedAt
		if created.IsZero() {
			created = w.now
		}
		raws = append(raws, w.raw(contracts.GithubStatusKind, status.Repo, status.State, map[string]any{
			"id": statusID.Add(1), "sha": status.SHA, "name": status.Repo, "context": status.Context, "state": status.State,
			"created_at": stamp(created), "updated_at": stamp(created), "target_url": nullable(status.TargetURL), "description": nil,
			"branches": []any{}, "repository": repository(status.Repo),
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// SuiteObjects writes each of objects, check suites as GitHub's REST answer or delivery carries them, as
// its completed check_suite delivery of repo, its head_sha set to sha, in one batch. A suite whose runs
// RunObjects wrote keeps their created_at.
func (w *Writer) SuiteObjects(repo, sha string, objects ...map[string]any) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(objects))
	for _, object := range objects {
		suite := maps.Clone(object)
		suite["head_sha"], suite["created_at"] = sha, stamp(w.createdAt(repo, sha, numberOf(object["id"]), w.now))
		raws = append(raws, w.raw(contracts.GithubCheckSuite, repo, "completed", map[string]any{
			"action": "completed", "check_suite": suite, "repository": repository(repo),
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// Suite writes each of suites in one batch: for a GitHub Actions suite each attempt's completed
// workflow_run delivery, then the suite's completed check_suite delivery.
func (w *Writer) Suite(suites ...Suite) {
	w.t.Helper()
	var raws []cievents.Raw
	for _, suite := range suites {
		raws = append(raws, w.suite(suite)...)
	}
	Apply(w.t, w.pool, raws...)
}

func (w *Writer) suite(s Suite) []cievents.Raw {
	w.t.Helper()
	app, slug := appOf(s.AppID, s.AppSlug)
	started := s.StartedAt
	if started.IsZero() {
		started = w.now
	}
	attempts := max(s.Attempt, 1)
	startOf := func(attempt int) time.Time {
		if attempt <= len(s.Starts) && !s.Starts[attempt-1].IsZero() {
			return s.Starts[attempt-1]
		}
		return started.Add(time.Duration(attempt-1) * time.Minute)
	}
	newest := startOf(attempts)
	var raws []cievents.Raw
	if app == GitHubActionsApp && !s.NoWorkflowRun {
		run := s.RunID
		if run == 0 {
			run = s.ID + 1
		}
		for attempt := 1; attempt <= attempts; attempt++ {
			raws = append(raws, w.attempt(Attempt{Repo: s.Repo, SHA: s.SHA, SuiteID: s.ID, RunID: run, Number: attempt, Status: "completed",
				Path: s.Path, Event: s.Event, StartedAt: startOf(attempt)}))
		}
	}
	raws = append(raws, w.raw(contracts.GithubCheckSuite, s.Repo, "completed", map[string]any{
		"action": "completed", "repository": repository(s.Repo),
		"check_suite": map[string]any{
			"id": s.ID, "head_sha": s.SHA, "head_branch": "feature", "status": "completed", "conclusion": "success",
			"latest_check_runs_count": s.Count, "app": map[string]any{"id": app, "slug": slug},
			"created_at": stamp(w.createdAt(s.Repo, s.SHA, s.ID, startOf(1))),
			"updated_at": stamp(newest.Add(2 * time.Minute)), "pull_requests": []any{},
		},
	}))
	return raws
}

// Attempts writes each of attempts as its workflow_run delivery, in one batch.
func (w *Writer) Attempts(attempts ...Attempt) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(attempts))
	for _, attempt := range attempts {
		raws = append(raws, w.attempt(attempt))
	}
	Apply(w.t, w.pool, raws...)
}

func (w *Writer) attempt(a Attempt) cievents.Raw {
	w.t.Helper()
	path, event, conclusion := a.Path, a.Event, any(nil)
	if path == "" {
		path = ".github/workflows/ci.yaml"
	}
	if event == "" {
		event = "pull_request"
	}
	if a.Status == "completed" {
		conclusion = "success"
	}
	return w.raw(contracts.GithubWorkflowRun, a.Repo, a.Status, map[string]any{
		"action": a.Status, "repository": repository(a.Repo),
		"workflow_run": map[string]any{
			"id": a.RunID, "run_attempt": a.Number, "check_suite_id": a.SuiteID, "head_sha": a.SHA, "head_branch": "feature",
			"path": path, "event": event, "status": a.Status, "conclusion": conclusion,
			"run_started_at": stamp(a.StartedAt), "updated_at": stamp(a.StartedAt.Add(time.Minute)),
		},
	})
}

// Place writes, for each of ids, a completed workflow_job delivery of repo at sha whose job id is
// that check run's id, in attempt of workflow run runID, so the record places the run in that
// attempt (cievents.WorkflowJobHandler), as a suite whose newest attempt is above 1 needs for each
// run of that attempt.
func (w *Writer) Place(repo, sha string, runID int64, attempt int, ids ...int64) {
	w.t.Helper()
	raws := make([]cievents.Raw, 0, len(ids))
	for _, id := range ids {
		raws = append(raws, w.raw(contracts.GithubWorkflowJob, repo, "completed", map[string]any{
			"action": "completed", "repository": repository(repo),
			"workflow_job": map[string]any{
				"id": id, "run_id": runID, "run_attempt": attempt, "head_sha": sha, "status": "completed",
				"conclusion": "success", "started_at": stamp(w.now), "completed_at": stamp(w.now.Add(time.Minute)),
			},
		}))
	}
	Apply(w.t, w.pool, raws...)
}

// Head writes runs and, for each suite they name, that suite whole: a GitHub Actions suite with its
// workflow run, each counting the runs of it among runs, so the record holds the head with no gap.
func (w *Writer) Head(runs ...Run) {
	w.t.Helper()
	w.Runs(runs...)
	type key struct {
		repo, sha string
		suite     int64
	}
	counts := map[key]int{}
	var order []key
	apps := map[key]Run{}
	for _, run := range runs {
		k := key{run.Repo, run.SHA, run.SuiteID}
		if run.SuiteID == 0 {
			continue
		}
		if counts[k] == 0 {
			order = append(order, k)
			apps[k] = run
		}
		counts[k]++
	}
	suites := make([]Suite, 0, len(order))
	for _, k := range order {
		suites = append(suites, Suite{Repo: k.repo, SHA: k.sha, ID: k.suite, AppID: apps[k].AppID, AppSlug: apps[k].AppSlug, Count: counts[k],
			StartedAt: apps[k].StartedAt})
	}
	w.Suite(suites...)
}

func (w *Writer) runObject(run Run) map[string]any {
	app, slug := appOf(run.AppID, run.AppSlug)
	status, conclusion := run.Status, any(run.Conclusion)
	if status == "" {
		status = "completed"
	}
	if status != "completed" || run.Conclusion == "" {
		conclusion = nil
	}
	started, completed := run.StartedAt, run.CompletedAt
	switch {
	case started.IsZero() && completed.IsZero():
		started = w.now
	case started.IsZero():
		started = completed.Add(-time.Minute)
	}
	if status == "completed" && completed.IsZero() {
		completed = started.Add(time.Minute)
	}
	url := run.URL
	if url == "" {
		url = fmt.Sprintf("https://github.com/%s/runs/%d", run.Repo, run.ID)
	}
	object := map[string]any{
		"id": run.ID, "head_sha": run.SHA, "name": run.Name, "status": status, "conclusion": conclusion,
		"started_at": stamp(started), "completed_at": nil, "html_url": url,
		"app":    map[string]any{"id": app, "slug": slug},
		"output": map[string]any{"title": nullable(run.Title), "summary": nullable(run.Summary)},
	}
	if status == "completed" {
		object["completed_at"] = stamp(completed)
	}
	object["check_suite"] = map[string]any{"created_at": stamp(w.createdAt(run.Repo, run.SHA, run.SuiteID, started))}
	if run.SuiteID != 0 {
		object["check_suite"].(map[string]any)["id"] = run.SuiteID
	}
	return object
}

func (w *Writer) raw(event, repo, action string, body map[string]any) cievents.Raw {
	w.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		w.t.Fatalf("cieventstest: encode the %s delivery: %v", event, err)
	}
	seq := w.seq.Add(1)
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		w.t.Fatalf("cieventstest: %q is no owner/name", repo)
	}
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
		Event: event, Delivery: fmt.Sprintf("cieventstest-%s-%d-%d", event, time.Now().UnixNano(), seq), Body: body,
	}, encoded)
	envelope.Topic = contracts.GithubCICopySubject(owner, name, event, action)
	data, err := json.Marshal(envelope)
	if err != nil {
		w.t.Fatalf("cieventstest: encode the %s envelope: %v", event, err)
	}
	return cievents.Raw{Subject: envelope.Topic, Data: data, StreamEpoch: w.streamEpoch, StreamSeq: seq, PublishedAt: w.now.Add(time.Duration(seq) * time.Second)}
}

// Apply applies raws, the CI lane's messages, to pool's record as the CI-lane intake applies a batch
// it takes off the stream: in order by the build's handlers (cievents.Default, cievents.ApplyBatch),
// then cievents.MarkOwed of what they changed, in one transaction that it commits. A message the
// handlers park or refuse fails t.
func Apply(t testing.TB, pool *store.Pool, raws ...cievents.Raw) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("cieventstest: begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("cieventstest: apply: %v", err)
	}
	var applied []cievents.Applied
	for index, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("cieventstest: message %d (%s) was not applied: %+v", index, raws[index].Subject, result)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatalf("cieventstest: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("cieventstest: commit: %v", err)
	}
}

func runAction(run Run) string {
	if run.Status == "" || run.Status == "completed" {
		return "completed"
	}
	return "created"
}

func appOf(id int64, slug string) (int64, string) {
	if id == 0 {
		id = GitHubActionsApp
	}
	if slug == "" {
		slug = fmt.Sprintf("app-%d", id)
		if id == GitHubActionsApp {
			slug = GitHubActionsAppSlug
		}
	}
	return id, slug
}

func repository(repo string) map[string]any {
	_, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": repositoryID(repo), "full_name": repo, "name": name, "default_branch": "main"}
}

func repositoryID(repo string) int64 {
	var id int64 = 7
	for _, b := range []byte(strings.ToLower(repo)) {
		id = (id*31 + int64(b)) % 1_000_000_007
	}
	return id + 1
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func nullable(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func numberOf(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}
