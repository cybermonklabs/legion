package cieventstest

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	GitHubActionsApp     = int64(15368)
	GitHubActionsAppSlug = "github-actions"
)

const epoch = int64(1766000000000000)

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

type Writer struct {
	t           testing.TB
	pool        *store.Pool
	seq         atomic.Uint64
	now         time.Time
	streamEpoch int64
	mu          sync.Mutex
	created     map[suiteKey]time.Time
}

type suiteKey struct {
	repo, sha string
	id        int64
}

func New(t testing.TB, pool *store.Pool) *Writer {
	ActivateLongAgo(t, pool)
	return &Writer{t: t, pool: pool, now: time.Now().UTC().Add(-time.Hour).Truncate(time.Second), streamEpoch: epoch, created: map[suiteKey]time.Time{}}
}

func (w *Writer) OnStream(epoch int64) *Writer {
	w.streamEpoch = epoch
	return w
}

var LaneActivatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func ActivateLongAgo(t testing.TB, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		select 1, 'activate', 'cieventstest-long-ago', 'cieventstest', $1, 0, 0, 'lane-control:1:cieventstest-long-ago', '{}'
		where not exists (select 1 from ci_lane_controls)
		on conflict do nothing`, LaneActivatedAt); err != nil {
		t.Fatalf("cieventstest: record the CI lane's activation: %v", err)
	}
}

func ServeForTest(t testing.TB, pool *store.Pool) {
	t.Helper()
	ActivateLongAgo(t, pool)
	tag, err := pool.Exec(t.Context(), `update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp()
		where generation = (select max(generation) from ci_lane_controls) and op = 'activate'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("cieventstest: select event serving for the active generation: %v (%d rows)", err, tag.RowsAffected())
	}
	if _, err := pool.Exec(t.Context(), `select pg_notify($1, '')`, cievents.ServingChannel); err != nil {
		t.Fatalf("cieventstest: wake the CI polling loops: %v", err)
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

func (w *Writer) Suite(s Suite) {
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
		run, path, event := s.RunID, s.Path, s.Event
		if run == 0 {
			run = s.ID + 1
		}
		if path == "" {
			path = ".github/workflows/ci.yaml"
		}
		if event == "" {
			event = "pull_request"
		}
		for attempt := 1; attempt <= attempts; attempt++ {
			at := startOf(attempt)
			raws = append(raws, w.raw(contracts.GithubWorkflowRun, s.Repo, "completed", map[string]any{
				"action": "completed", "repository": repository(s.Repo),
				"workflow_run": map[string]any{
					"id": run, "run_attempt": attempt, "check_suite_id": s.ID, "head_sha": s.SHA, "head_branch": "feature",
					"path": path, "event": event, "status": "completed", "conclusion": "success",
					"run_started_at": stamp(at), "updated_at": stamp(at.Add(time.Minute)),
				},
			}))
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
	Apply(w.t, w.pool, raws...)
}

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
	for _, k := range order {
		w.Suite(Suite{Repo: k.repo, SHA: k.sha, ID: k.suite, AppID: apps[k].AppID, AppSlug: apps[k].AppSlug, Count: counts[k],
			StartedAt: apps[k].StartedAt})
	}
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
