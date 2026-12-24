package delivery

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type runsGitHub struct {
	t               *testing.T
	fake            *fakeGitHub
	mu              sync.Mutex
	runs            map[int64]map[string]any
	jobs            map[int64][]map[string]any
	earlierJobs     map[string][]map[string]any
	jobsStatus      map[string]int
	jobsHooks       map[int64]func()
	runStatus       map[int64]int
	runHooks        map[int64]func()
	jobsCountedMore int
	asked           []string
	client          *githubapp.Client
}

func newRunsGitHub(t *testing.T, repo string) *runsGitHub {
	t.Helper()
	g := &runsGitHub{
		t: t, fake: newFakeGitHub(t), runs: map[int64]map[string]any{},
		jobs: map[int64][]map[string]any{}, earlierJobs: map[string][]map[string]any{}, jobsStatus: map[string]int{},
		jobsHooks: map[int64]func(){}, runStatus: map[int64]int{}, runHooks: map[int64]func(){},
	}
	actions := "GET /repos/" + repo + "/actions"
	g.fake.handle(actions+"/runs/{run_id}", g.answerRun)
	g.fake.handle(actions+"/runs/{run_id}/jobs", g.answerJobs)
	g.fake.handle(actions+"/runs/{run_id}/attempts/{attempt}/jobs", g.answerJobs)
	g.fake.handle(actions+"/workflows/{workflow}/runs", g.answerListing)
	g.client = g.recordingClient()
	return g
}

func (g *runsGitHub) recordingClient() *githubapp.Client {
	g.t.Helper()
	return newAppClient(g.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			asked := r.Method + " " + r.URL.EscapedPath()
			if created := r.URL.Query().Get("created"); created != "" {
				asked += "?created=" + created
			}
			g.mu.Lock()
			g.asked = append(g.asked, asked)
			g.mu.Unlock()
		}
		g.fake.mux.ServeHTTP(w, r)
	}})
}

func (g *runsGitHub) countJobsMore(jobs int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobsCountedMore = jobs
}

func (g *runsGitHub) onRunRead(id int64, hook func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runHooks[id] = hook
}

func (g *runsGitHub) onJobsRead(id int64, hook func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobsHooks[id] = hook
}

func (g *runsGitHub) answerJobsWith(id int64, attempt string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobsStatus[fmt.Sprintf("%d/%s", id, attempt)] = status
}

func (g *runsGitHub) put(id int64, run map[string]any, jobs []map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[id], g.jobs[id] = run, jobs
}

func (g *runsGitHub) putAttemptJobs(id int64, attempt int, jobs []map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.earlierJobs[fmt.Sprintf("%d/%d", id, attempt)] = jobs
}

func (g *runsGitHub) answerOf(id int64) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.runs[id])
}

func (g *runsGitHub) answerRunWith(id int64, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runStatus[id] = status
}

func (g *runsGitHub) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := g.asked
	g.asked = nil
	return asked
}

func (g *runsGitHub) refuse(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
	mustEncode(g.t, w, map[string]any{"message": http.StatusText(status)})
}

func (g *runsGitHub) answerRun(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
	run, held := g.runs[id]
	switch {
	case g.runStatus[id] != 0:
		g.refuse(w, g.runStatus[id])
	case !held:
		g.refuse(w, http.StatusNotFound)
	default:
		if hook := g.runHooks[id]; hook != nil {
			delete(g.runHooks, id)
			hook()
		}
		mustEncode(g.t, w, run)
	}
}

func (g *runsGitHub) answerJobs(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
	if hook := g.jobsHooks[id]; hook != nil {
		delete(g.jobsHooks, id)
		hook()
	}
	if status := g.jobsStatus[fmt.Sprintf("%d/%s", id, r.PathValue("attempt"))]; status != 0 {
		g.refuse(w, status)
		return
	}
	run, held := g.runs[id]
	jobs := g.jobs[id]
	if attempt := r.PathValue("attempt"); held && attempt != "" && attempt != fmt.Sprint(run["run_attempt"]) {
		jobs, held = g.earlierJobs[fmt.Sprintf("%d/%s", id, attempt)]
	}
	if !held {
		g.refuse(w, http.StatusNotFound)
		return
	}
	mustEncode(g.t, w, map[string]any{"total_count": len(jobs) + g.jobsCountedMore, "jobs": jobs})
}

func (g *runsGitHub) answerListing(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	from, to, ranged := strings.Cut(r.URL.Query().Get("created"), "..")
	since, sinceErr := time.Parse(time.RFC3339, from)
	until, untilErr := time.Parse(time.RFC3339, to)
	if !ranged || sinceErr != nil || untilErr != nil {
		g.t.Errorf("a runs listing with no creation range: %s", r.URL.RawQuery)
		g.refuse(w, http.StatusUnprocessableEntity)
		return
	}
	listed := []map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(g.runs)) {
		run := g.runs[id]
		createdText, _ := run["created_at"].(string)
		created, err := time.Parse(time.RFC3339, createdText)
		if err != nil || run["path"] != r.PathValue("workflow") || created.Before(since) || created.After(until) {
			continue
		}
		listed = append(listed, run)
	}
	mustEncode(g.t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed})
}

func checksRunAnswer(repo, path string, id int64, attempt int, created, started time.Time, done *time.Time) (map[string]any, []map[string]any) {
	status, conclusion, updated, completed := "in_progress", any(nil), started, any(nil)
	if done != nil {
		status, conclusion, updated, completed = "completed", "success", *done, formatWindowBound(*done)
	}
	sha := fmt.Sprintf("%040x", id)
	run := map[string]any{
		"id": id, "run_attempt": attempt, "path": path, "event": "pull_request", "status": status, "conclusion": conclusion,
		"head_branch": fmt.Sprintf("topic-%d", id), "head_sha": sha,
		"created_at": formatWindowBound(created), "run_started_at": formatWindowBound(started), "updated_at": formatWindowBound(updated),
		"html_url":        fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id),
		"head_commit":     map[string]any{"timestamp": formatWindowBound(created.Add(-time.Minute))},
		"repository":      map[string]any{"full_name": repo},
		"head_repository": map[string]any{"full_name": repo},
		"pull_requests":   []map[string]any{{"number": id % 1000}},
	}
	jobs := []map[string]any{{
		"id": id*10 + int64(attempt), "name": "checks", "run_attempt": attempt, "head_sha": sha, "status": status, "conclusion": conclusion,
		"started_at": formatWindowBound(started), "completed_at": completed, "steps": []any{},
	}}
	return run, jobs
}

type storedRunOf struct {
	run   DeliveryRun
	proof *int
	jobs  []DeliveryRunJob
}

func readStoredRun(t *testing.T, ctx context.Context, pool *store.Pool, repo string, id int64) (storedRunOf, bool) {
	t.Helper()
	var stored storedRunOf
	run, err := scanRun(pool.QueryRow(ctx, `select `+RunColumns+`, jobs_final_attempt from delivery_runs where repo = $1 and run_id = $2`, repo, id), &stored.proof)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRunOf{}, false
	}
	if err != nil {
		t.Fatalf("read run %d of %s: %v", id, repo, err)
	}
	stored.run = run
	if stored.jobs, err = ListRunJobs(ctx, pool, repo, id); err != nil {
		t.Fatalf("read the jobs of run %d of %s: %v", id, repo, err)
	}
	return stored, true
}

func requireAsked(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s asked GitHub with an installation token:\n  %s\nwant exactly:\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func describeCount(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

func describeMoment(at *time.Time) string {
	if at == nil {
		return "null"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

var checksStart = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

type checksRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	settings  DeliverySettings
	github    *runsGitHub
	clock     *clocktest.Fake
	reconcile *Reconcile
}

func newChecksRig(t *testing.T) *checksRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	if err := StartBackfillProgress(ctx, pool, checksBackfillStep, runsProgressScope(settings.DeployRepo, settings.PRChecksWorkflowPath), checksStart, checksStart); err != nil {
		t.Fatalf("finish the checks backfill: %v", err)
	}
	scope := runsStepScope(settings.DeployRepo, settings.PRChecksWorkflowPath, settings.Production())
	if err := RecordReconcileProgress(ctx, pool, checksRunsStep, scope, checksStart.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the poll's progress: %v", err)
	}
	github := newRunsGitHub(t, settings.DeployRepo)
	reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
	passes := clocktest.New(checksStart)
	reconcile.clock = passes
	return &checksRig{t: t, ctx: ctx, pool: pool, settings: settings, github: github, clock: passes, reconcile: reconcile}
}

func (r *checksRig) putChecksRun(id int64, attempt int, created, started time.Time, done *time.Time) {
	run, jobs := checksRunAnswer(r.settings.DeployRepo, r.settings.PRChecksWorkflowPath, id, attempt, created, started, done)
	r.github.put(id, run, jobs)
}

func (r *checksRig) ownerAndName() (string, string) {
	owner, name, _ := strings.Cut(r.settings.DeployRepo, "/")
	return owner, name
}

func (r *checksRig) relayCompletion(id int64, attempt int) {
	r.t.Helper()
	r.relayEnvelope(id, attempt, "completed")
}

func checksDeliveryBody(t *testing.T, answer map[string]any, action string) map[string]any {
	t.Helper()
	run := maps.Clone(answer)
	repository, _ := run["repository"].(map[string]any)
	delete(run, "repository")
	switch {
	case action != "completed":
		run["status"], run["conclusion"] = action, nil
	case run["status"] != "completed":
		run["status"], run["conclusion"] = "completed", "success"
	}
	repo, _ := repository["full_name"].(string)
	owner, name, _ := strings.Cut(repo, "/")
	raw, err := json.Marshal(map[string]any{
		"action": action, "workflow_run": run,
		"repository": map[string]any{"name": name, "full_name": repo, "default_branch": "main", "owner": map[string]any{"login": owner}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func (r *checksRig) relayEnvelope(id int64, attempt int, action string) []string {
	r.t.Helper()
	return r.relayEnvelopeAs(fmt.Sprintf("relayed-%d-%d-%s", id, attempt, action), id, attempt, action)
}

func (r *checksRig) relayEnvelopeAs(delivery string, id int64, attempt int, action string) []string {
	r.t.Helper()
	in := &Intake{pool: r.pool, github: r.github.client, heldDurable: heldDurable{tuning: tuningFor(r.t), clock: clock.Real()}}
	answer := r.github.answerOf(id)
	answer["run_attempt"] = attempt
	for i, payload := range listenerPayloads(r.t, checksDeliveryBody(r.t, answer, action)) {
		if _, err := in.routeWorkflowEnvelope(withDeliveryID(r.ctx, fmt.Sprintf("%s-%d", delivery, i)), &r.settings, payload); err != nil {
			r.t.Fatalf("route the relayed %s envelope of run %d attempt %d: %v", action, id, attempt, err)
		}
	}
	return r.github.take()
}

func (r *checksRig) requireCompleted(id int64, attempt int, done time.Time) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	switch {
	case !found:
		r.t.Fatalf("run %d is not stored, want PR-checks attempt %d completed at %s", id, attempt, describeMoment(&done))
	case stored.run.Kind != DeliveryRunKindPRChecks || stored.run.RunAttempt == nil || *stored.run.RunAttempt != attempt ||
		stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done):
		r.t.Fatalf("run %d is stored as %s attempt %s completed %s, want PR-checks attempt %d completed at %s",
			id, stored.run.Kind, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), attempt, describeMoment(&done))
	case stored.proof == nil || *stored.proof != attempt:
		r.t.Fatalf("run %d carries the final jobs proof of attempt %s, want attempt %d", id, describeCount(stored.proof), attempt)
	case len(stored.jobs) != 1 || stored.jobs[0].Name != "checks" || stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(done):
		r.t.Fatalf("run %d's stored jobs = %+v, want its one job completed at %s", id, stored.jobs, describeMoment(&done))
	}
}

func fetchedOf(t *testing.T, run map[string]any) FetchedRun {
	t.Helper()
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var item workflowRunItem
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return fetchedRunFromItem(item)
}
