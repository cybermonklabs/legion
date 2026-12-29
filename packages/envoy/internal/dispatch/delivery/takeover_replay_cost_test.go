package delivery

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replayCallerHeader carries the caller kind of a request (githubrate.CallerOf) from the client
// to the fake GitHub, which sees no context value.
const replayCallerHeader = "X-Replay-Cost-Caller"

type callerMarking struct{ base http.RoundTripper }

func (m callerMarking) RoundTrip(r *http.Request) (*http.Response, error) {
	marked := r.Clone(r.Context())
	marked.Header.Set(replayCallerHeader, githubrate.CallerOf(r.Context()))
	return m.base.RoundTrip(marked)
}

// replayRequest is one request the fake GitHub took: who made it (the caller kind), with which
// credential (an App's JWT, named by its issuer, or an installation's token), and what it asked.
type replayRequest struct {
	caller, credential, method, path string
}

func (r replayRequest) String() string {
	return fmt.Sprintf("%s [%s] %s %s", r.caller, r.credential, r.method, r.path)
}

type replayRequests struct {
	mu   sync.Mutex
	seen []replayRequest
}

func (rs *replayRequests) record(r *http.Request) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.seen = append(rs.seen, replayRequest{
		caller: r.Header.Get(replayCallerHeader), credential: credentialOf(r.Header.Get("Authorization")),
		method: r.Method, path: r.URL.Path,
	})
}

func (rs *replayRequests) mark() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.seen)
}

func (rs *replayRequests) between(from, to int) []replayRequest {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return slices.Clone(rs.seen[from:to])
}

// credentialOf names the credential of an Authorization header: "app <issuer>" for an App's JWT,
// "installation <id>" for a token the fake minted for installation <id> (ghs_fake_<id>_<n>).
func credentialOf(header string) string {
	value := strings.TrimPrefix(header, "Bearer ")
	if value == "" {
		return "none"
	}
	if rest, ok := strings.CutPrefix(value, "ghs_fake_"); ok {
		id, _, _ := strings.Cut(rest, "_")
		return "installation " + id
	}
	if parts := strings.Split(value, "."); len(parts) == 3 {
		if claims, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			var jwt struct {
				Issuer string `json:"iss"`
			}
			if json.Unmarshal(claims, &jwt) == nil && jwt.Issuer != "" {
				return "app " + jwt.Issuer
			}
		}
	}
	return "other"
}

func byCallerAndCredential(requests []replayRequest) map[string]int {
	counts := map[string]int{}
	for _, r := range requests {
		counts[r.caller+" / "+r.credential]++
	}
	return counts
}

func replayAsked(requests []replayRequest, method, path string) bool {
	return slices.ContainsFunc(requests, func(r replayRequest) bool { return r.method == method && r.path == path })
}

const (
	replayDeployRun   = 600
	replayChecksRun   = 601
	replayChecksShort = 603
	replayChecksOld   = 606
	replayUntracked   = 500
	replayRunning     = 501
	replayFinal       = 502
	replayFinalMoved  = 604
	replayMergedPR    = 42
	replayQueuedPR    = 43
	replayOwedPR      = 44
	replayCancelAppID = 4242
	replaySentinelMsg = "dispatch delivery: job event with a malformed run_id"
)

// replayJobStarted and replayJobDone are when attempt 1 of the replay test's final runs started
// and completed, and when their one job started and completed.
var replayJobStarted, replayJobDone = time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC), time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

// replayCostGitHub is the fake GitHub of the replay test: two merged pull requests and their
// commits, #42 labelled a task (outside the population, so its delivery deletes its row) and #44
// with no task label (its delivery cannot classify it and is left to the reconcile), the workflow
// runs of the deploy, the pull-request checks and the CI-results workflows, which it answers in
// progress until completed is set, except the checks run 603, which it answers completed with a
// jobs listing short of its total (not whole, so the jobs it stores are not final), every run's
// jobs, and the merge queue's timeline. It lists each run's one job started and completed when
// the test stores the final runs' jobs (replayJobStarted, replayJobDone), so a listing of a final
// run's jobs writes what the store holds. Any other request is answered 404 and still recorded.
func replayCostGitHub(t *testing.T, completed func() bool) *fakeGitHub {
	t.Helper()
	fake := newFakeGitHub(t)
	stamp := "2026-12-29T01:00:00Z"
	labels := map[int][]any{replayMergedPR: {map[string]any{"name": "task"}}, replayOwedPR: {}}
	for number, labelled := range labels {
		fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{
				"number": number, "title": "a widget", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
				"user": map[string]any{"login": "octocat"}, "labels": labelled,
				"created_at": "2026-12-28T00:00:00Z", "merged_at": "2026-12-28T02:00:00Z",
				"merge_commit_sha": fmt.Sprintf("%040x", number*101), "additions": 10, "deletions": 2, "body": "",
				"head": map[string]any{"ref": "topic/widget"},
			})
		})
		fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				mustEncode(t, w, []any{})
				return
			}
			mustEncode(t, w, []any{map[string]any{"sha": fmt.Sprintf("%040x", number*100+41),
				"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2026-12-28T00:00:00Z"}}}})
		})
	}
	paths := map[int64]string{
		replayDeployRun: ".github/workflows/deploy.yml", replayChecksRun: ".github/workflows/pr-checks.yml",
		replayChecksShort: ".github/workflows/pr-checks.yml", replayChecksOld: ".github/workflows/pr-checks.yml",
		replayFinal: ".github/workflows/deploy.yml", replayFinalMoved: ".github/workflows/deploy.yml",
		ciResultsRunID: contracts.CIResultsPushPath,
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		run := map[string]any{
			"id": id, "run_attempt": 1, "path": paths[id], "event": "push", "head_branch": "topic",
			"head_sha": fmt.Sprintf("%040x", id), "status": "in_progress",
			"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
			"created_at": stamp, "run_started_at": stamp, "updated_at": stamp,
			"repository": map[string]any{"full_name": "acme/widgets"}, "referenced_workflows": []any{},
		}
		if completed() || id == replayChecksShort {
			run["status"], run["conclusion"] = "completed", "success"
		}
		mustEncode(t, w, run)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		total := 1
		if r.PathValue("run_id") == strconv.Itoa(replayChecksShort) {
			total = 2
		}
		mustEncode(t, w, map[string]any{"total_count": total, "jobs": []any{map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success",
			"started_at": replayJobStarted.Format(time.RFC3339), "completed_at": replayJobDone.Format(time.RFC3339),
		}}})
	})
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"timelineItems": map[string]any{"nodes": []any{map[string]any{"__typename": "AddedToMergeQueueEvent", "createdAt": stamp}}},
		}}}})
	})
	return fake
}

// cancelScopedMint answers the merge-group cancel App's mint as GitHub does: a token for the one
// repository the mint names, holding the permissions it asked for and metadata: read
// (githubapp's mintScoped refuses any other answer). Every other request goes to next. The
// delivery fake's mint answers no permission and no repository, so without this the cancel's
// pass would end at its mint and read nothing, and the fresh merge group's control could not see
// the cancel's reads.
func cancelScopedMint(t *testing.T, next http.HandlerFunc) http.HandlerFunc {
	var mints atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		rest, prefixed := strings.CutPrefix(r.URL.Path, "/app/installations/")
		installation, suffixed := strings.CutSuffix(rest, "/access_tokens")
		if r.Method != http.MethodPost || !prefixed || !suffixed {
			next(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read a mint's body: %v", err)
		}
		var mint struct {
			Repositories []string          `json:"repositories"`
			Permissions  map[string]string `json:"permissions"`
		}
		if json.Unmarshal(body, &mint) != nil || len(mint.Repositories) != 1 || len(mint.Permissions) == 0 {
			r.Body = io.NopCloser(bytes.NewReader(body))
			next(w, r)
			return
		}
		granted := map[string]string{"metadata": "read"}
		for name, access := range mint.Permissions {
			granted[name] = access
		}
		w.WriteHeader(http.StatusCreated)
		mustEncode(t, w, map[string]any{
			"token":      fmt.Sprintf("ghs_fake_%s_cancel%d", installation, mints.Add(1)),
			"expires_at": time.Now().Add(time.Hour).UTC(), "permissions": granted,
			"repository_selection": "selected",
			"repositories":         []map[string]any{{"id": 11, "full_name": "acme/" + mint.Repositories[0]}},
		})
	}
}

func replayCostPEM(t *testing.T) string {
	t.Helper()
	key, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func replayEnvelope(guid, topic, payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID: "event-" + guid, Source: "github", SourceEventID: guid, DedupeKey: "github." + guid,
		Topic: topic, Payload: payload, TraceID: "trace-" + guid, IssuedAt: time.Now().UnixMilli(),
	}
}

func replayPayload(t *testing.T, fields map[string]string) string {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode a payload: %v", err)
	}
	return string(encoded)
}

func sentinelsLogged(logs func() []map[string]any) int {
	n := 0
	for _, record := range logs() {
		if record["msg"] == replaySentinelMsg {
			n++
		}
	}
	return n
}

// A take-over that replays every message from a held floor, through the production router of
// both GitHub durables (startIntakes: the delivery durable and delivery-jobs), spends no GitHub
// request on work the deliveries it replays already handled, for any caller or credential, except
// the listings of the jobs of each tracked run whose job events it replays, one per run, as main's
// replay makes them, and one read of each run whose in-progress delivery wrote the run's row and
// no jobs while the store holds the run's final jobs. No stored proof can show that GitHub holds
// no later attempt of a run, so a job event lists the run's jobs as main's does, and a delivery
// whose run's jobs the store holds final reads the run to learn whether GitHub re-ran it: on a
// later attempt main's retry writes that attempt's jobs, so this branch takes main's path.
//
// The holder before the take-over handles a mix: a merged pull request labelled a task (it costs
// the pull request and its first commit, and its delivery deletes the row), a merged pull request
// with no task label (the same reads; its delivery cannot classify it and is left to the
// reconcile), a pull request entering the merge queue (the window's timeline read), a deploy run
// and two pull-request-checks runs GitHub answers in progress, a completed pull-request-checks run
// whose jobs listing is short of its total (its jobs are stored and not final), a CI-results run
// whose completed event GitHub still answers in progress (its read is pending), the in-progress
// deliveries of two runs whose final jobs are stored (each reads the run, GitHub answers it in
// progress, and UpsertRun keeps the completed row), a job event of the first of them, job events
// of a run not yet tracked and of a tracked running run (whose read stores the run's jobs), and a
// merge group's checks_requested and destroyed events, which the cancel decides failed and handed
// off. Then GitHub answers each run completed, and the store takes what other deliveries and the
// reconcile write between the holders: the untracked run is tracked with its end and its final
// jobs, the tracked running run's end and final jobs are stored as its completed delivery writes
// them, the reconcile stores the end of the first pull-request checks run and its final jobs, the
// ends and final jobs of the deploy run and of the second checks run are stored as their completed
// deliveries write them, and the second final run has a re-run's attempt 2 stored completed with
// its final jobs. So each workflow delivery that wrote its run's row and no jobs finds its run's
// jobs final at the replay. Both durables are created again at the first message, a floor held
// below everything they handled. The new holder takes both over and replays every message, and one
// pass of the merge-group cancel runs.
//
// The original deliveries' requests are the control that the fake sees each kind's calls; a
// fresh destroyed merge group after the replay, whose first pass reads the group's branch, is the
// control that it sees the cancel's. The replay must make one listing of the jobs of each of the
// three runs whose job events it replays, under the caller and credential of the original
// listing; one read of each of the five runs whose delivery holds the run's row and no jobs while
// the store holds the run's final jobs, under the caller and credential of the original read; the
// installation lookup and token mint of the new holder's client, which the original holder's
// client made too; and nothing else.
//
// Fails at main and at #15816's head (db398218), where the replay reads both merged pull requests
// again, reads the deploy and both checks runs and then their job pages now they completed, reads
// the completed checks run and its jobs again, reads both final runs, reads the CI-results run
// again, and reopens the failed and the handed-off merge group events, whose cancel then reads the
// destroyed group's branch again.
func TestATakeOverReplayOfHandledWorkAsksGitHubOnlyForMainsJobListings(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
	started := replayJobStarted
	if err := UpsertRun(ctx, pool, changeTestRun(replayRunning, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("seed the running run %d: %v", replayRunning, err)
	}
	// The final runs: attempt 1 completed an hour in, its jobs listed after its end (the final
	// proof UpsertRunJobs writes).
	finalAttempt, finalDone := 1, replayJobDone
	success := DeliveryJobConclusionSuccess
	for _, final := range []int64{replayFinal, replayFinalMoved} {
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: deliveryRepo, RunID: final, RunAttempt: &finalAttempt, Kind: DeliveryRunKindDeploy,
			HeadSHA: fmt.Sprintf("%040d", final), HeadCommitAt: started, StartedAt: started, CreatedAt: &started,
			CompletedAt: &finalDone, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", final),
			HeadBranch: new("main"), Event: new("push"),
		}); err != nil {
			t.Fatalf("seed the final run %d: %v", final, err)
		}
		if err := UpsertRunJobs(ctx, pool, deliveryRepo, final, &finalAttempt, []DeliveryRunJob{{
			Repo: deliveryRepo, RunID: final, Name: "widgets-release / widgets-release",
			StartedAt: &started, CompletedAt: &finalDone, Conclusion: &success,
		}}, ListedAfterEnd(&finalAttempt)); err != nil {
			t.Fatalf("seed the jobs of the final run %d: %v", final, err)
		}
	}

	var completed sync.Map
	fake := replayCostGitHub(t, func() bool { _, done := completed.Load("runs"); return done })
	requests := &replayRequests{}
	server := githubtest.Serve(t, githubtest.Spec{Record: requests.record, Handle: cancelScopedMint(t, fake.mux.ServeHTTP)})
	pemText := replayCostPEM(t)
	marking := githubapp.WithHTTPClient(&http.Client{Transport: callerMarking{base: server.Client().Transport}})
	newClient := func() *githubapp.Client {
		client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.replaycost", PEM: pemText}, server.URL, marking)
		if err != nil {
			t.Fatalf("new GitHub client: %v", err)
		}
		return client
	}
	cancelClient, err := githubapp.NewCancelClient(&auth.AppConfig{ID: replayCancelAppID, ClientID: "Iv1.replaycostcancel", PEM: pemText}, server.URL, marking)
	if err != nil {
		t.Fatalf("new cancel client: %v", err)
	}
	worker := &cancel.Worker{DB: pool, GitHub: cancelClient, Entries: cancelTestEntries, Log: slog.New(slog.DiscardHandler)}
	cancelPass := func(what string) {
		t.Helper()
		passing, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		worker.Pass(passing)
		if passing.Err() != nil {
			t.Fatalf("the merge-group cancel's pass %s outlasted its minute, so its requests may not all be counted", what)
		}
	}

	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	intakesClock := fakeIntakeClock()
	tuning := tuningFor(t)
	tuning.clock = intakesClock
	leases := deliveryTestIntakeLeases(t, pool)
	hold := func(what string, github *githubapp.Client) (stop func()) {
		t.Helper()
		runCtx, cancelRun := context.WithCancel(ctx)
		stopIntakes, err := startIntakes(runCtx, tuning, IntakeDeps{
			Connect:     func(name string) (*bus.Client, error) { return bus.Connect([]string{natsURL}, bus.WithName(name)) },
			Pool:        pool,
			Leases:      leases,
			GitHub:      github,
			Broker:      events.NewBroker(),
			Attributor:  NewAttributor(),
			WindowRepos: []string{deliveryRepo},
			WindowCI:    windowLegacyRead(func() (cistore.State, bool, error) { return cistore.State{}, false, nil }),
			Cancels:     cancelTestEntries,
		})
		if err != nil {
			cancelRun()
			t.Fatalf("start the intakes %s: %v", what, err)
		}
		stopped := false
		stop = func() {
			if stopped {
				return
			}
			stopped = true
			cancelRun()
			testwait.Returns(t, "the intakes' stop to return once ctx ended", stopIntakes)
		}
		t.Cleanup(stop)
		for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
			waitFor(t, func() bool {
				info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
				return err == nil && info.PushBound
			}, func() string { return fmt.Sprintf("%s: %s is not push-bound", what, durable) })
		}
		return stop
	}
	publish := func(envelope contracts.Envelope) {
		t.Helper()
		if err := publisher.Publish(envelope); err != nil {
			t.Fatalf("publish %s: %v", envelope.SourceEventID, err)
		}
	}
	sentinel := func(guid string) {
		t.Helper()
		publish(replayEnvelope(guid, "notifications.github.acme.widgets.job.sentinel.completed",
			replayPayload(t, map[string]string{"kind": "job", "repo": deliveryRepo, "run_id": "sentinel"})))
	}
	// settle waits until the delivery durable acknowledged every message and the job intake
	// handled each job message up to its sentinels (one key, handled in order), then fires every
	// jobs read the job intake scheduled.
	settle := func(what string, sentinels int) {
		t.Helper()
		awaitAcknowledged(t, publisher)
		waitFor(t, func() bool { return sentinelsLogged(logs) >= sentinels }, func() string {
			return fmt.Sprintf("%s: the job intake logged %d sentinels, want %d", what, sentinelsLogged(logs), sentinels)
		})
		intakesClock.Advance(jobMaxWait)
	}

	stopFirst := hold("before the take-over", newClient())
	before := requests.mark()
	merged := func(number int) string {
		return replayPayload(t, map[string]string{
			"kind": "pr", "action": "closed", "merged": "true", "repo": deliveryRepo, "number": strconv.Itoa(number),
			"title": "a widget", "author": "octocat", "url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"head_repo": deliveryRepo, "head_ref": "topic/widget", "base_ref": "main",
			"head_sha": fmt.Sprintf("%040x", number*100+41), "merge_commit_sha": fmt.Sprintf("%040x", number*101),
			"updated_at": "2026-12-28T02:00:00Z", "merged_at": "2026-12-28T02:00:00Z",
		})
	}
	queued := map[string]string{
		"kind": "pr", "action": "enqueued", "repo": deliveryRepo, "number": strconv.Itoa(replayQueuedPR),
		"title": "a queued widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/43",
		"head_repo": deliveryRepo, "head_ref": "topic/queued", "base_ref": "main", "head_sha": fmt.Sprintf("%040x", 4343),
		"state": "open", "draft": "false", "body_truncated": "true", "updated_at": "2026-12-28T03:00:00Z",
	}
	workflowAt := func(path string, run int64, action string) string {
		return replayPayload(t, map[string]string{"kind": "workflow", "action": action, "repo": deliveryRepo,
			"path": path, "run_id": strconv.FormatInt(run, 10), "run_attempt": "1"})
	}
	workflow := func(path string, run int64) string { return workflowAt(path, run, "in_progress") }
	destroyed := mergeGroupFields(deliveryRepo, "destroyed", "h2")
	destroyed["reason"] = "dequeued"
	jobTopic := func(run int64) string { return fmt.Sprintf("notifications.github.acme.widgets.job.%d.completed", run) }
	// job is a job event as Envoy publishes it from a check run, its job started half an hour into
	// the runs and completed a quarter of an hour later, before the final run completed.
	job := func(run int64) string {
		return replayPayload(t, map[string]string{"kind": "job", "repo": deliveryRepo, "run_id": strconv.FormatInt(run, 10),
			"job_id": "9001", "name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success",
			"started_at":   started.Add(30 * time.Minute).Format(time.RFC3339),
			"completed_at": started.Add(45 * time.Minute).Format(time.RFC3339)})
	}
	for _, envelope := range []contracts.Envelope{
		replayEnvelope("replay-merged", contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), merged(replayMergedPR)),
		replayEnvelope("replay-merged-owed", contracts.GithubResourceSubject("acme", "widgets", "pr", "44"), merged(replayOwedPR)),
		replayEnvelope("replay-queued", contracts.GithubResourceSubject("acme", "widgets", "pr", "43"), replayPayload(t, queued)),
		replayEnvelope("replay-deploy", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "in_progress"),
			workflow(settings.DeployWorkflowPath, replayDeployRun)),
		replayEnvelope("replay-checks", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), "in_progress"),
			workflow(settings.PRChecksWorkflowPath, replayChecksRun)),
		replayEnvelope("replay-checks-old", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), "in_progress"),
			workflow(settings.PRChecksWorkflowPath, replayChecksOld)),
		replayEnvelope("replay-checks-short", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), "completed"),
			workflowAt(settings.PRChecksWorkflowPath, replayChecksShort, "completed")),
		replayEnvelope("replay-deploy-final", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "in_progress"),
			workflow(settings.DeployWorkflowPath, replayFinal)),
		replayEnvelope("replay-final-moved", contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "in_progress"),
			workflow(settings.DeployWorkflowPath, replayFinalMoved)),
		replayEnvelope("replay-ci-results", ciResultsSubject(contracts.CIResultsPushPath, "completed"),
			ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1")),
		*mergeGroupEnvelope(t, "replay-asked", mergeGroupFields(deliveryRepo, "checks_requested", "h1")),
		*mergeGroupEnvelope(t, "replay-destroyed", destroyed),
		replayEnvelope("replay-job-untracked", jobTopic(replayUntracked), job(replayUntracked)),
		replayEnvelope("replay-job-running", jobTopic(replayRunning), job(replayRunning)),
		replayEnvelope("replay-job-final", jobTopic(replayFinal), job(replayFinal)),
	} {
		publish(envelope)
	}
	sentinel("replay-sentinel-before")
	settle("before the take-over", 1)
	for range 2 {
		now := time.Now()
		claimed, ok, err := cancel.Claim(ctx, pool, "replay-cost-test", now, now.Add(time.Minute), now.Add(time.Minute))
		if err != nil || !ok {
			t.Fatalf("claim a merge group event to decide it: %t, %v", ok, err)
		}
		outcome := cancel.OutcomeHandedOff
		if claimed.Action == cancel.ChecksRequested {
			outcome = cancel.OutcomeFailed
		}
		if err := cancel.Decide(ctx, pool, claimed.ID, claimed.Owner, now, outcome); err != nil {
			t.Fatalf("decide merge group event %d %s: %v", claimed.ID, outcome, err)
		}
	}
	original := requests.between(before, requests.mark())
	for _, call := range []struct{ what, method, path string }{
		{"the merged pull request", http.MethodGet, "/repos/acme/widgets/pulls/42"},
		{"the merged pull request left to the reconcile", http.MethodGet, "/repos/acme/widgets/pulls/44"},
		{"the merge queue's timeline", http.MethodPost, "/graphql"},
		{"the deploy run", http.MethodGet, "/repos/acme/widgets/actions/runs/600"},
		{"the pull-request checks run", http.MethodGet, "/repos/acme/widgets/actions/runs/601"},
		{"the CI-results run", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d", ciResultsRunID)},
		{"the running run's jobs", http.MethodGet, "/repos/acme/widgets/actions/runs/501/jobs"},
		{"the jobs of a run whose final jobs are stored", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d/jobs", replayFinal)},
		{"a run whose final jobs are stored", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d", replayFinal)},
		{"the run whose final jobs a re-run replaces", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d", replayFinalMoved)},
		{"the completed pull-request checks run", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d", replayChecksShort)},
		{"its short jobs listing", http.MethodGet, fmt.Sprintf("/repos/acme/widgets/actions/runs/%d/jobs", replayChecksShort)},
	} {
		if !replayAsked(original, call.method, call.path) {
			t.Fatalf("control: the deliveries before the take-over never asked for %s (%s %s), so the count cannot see that kind: %v",
				call.what, call.method, call.path, original)
		}
	}
	if replayAsked(original, http.MethodGet, "/repos/acme/widgets/actions/runs/600/jobs") {
		t.Fatalf("control: the deploy run's jobs were read while GitHub answered it in progress: %v", original)
	}
	var owed bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_owed_envelopes where delivery_guid = 'replay-merged-owed')`).Scan(&owed); err != nil {
		t.Fatalf("read whether #%d's delivery was left to the reconcile: %v", replayOwedPR, err)
	}
	if !owed {
		t.Fatalf("control: #%d's delivery was not left to the reconcile, so its replay tests nothing of that path", replayOwedPR)
	}

	stopFirst()
	completed.Store("runs", true)
	// The run of the job event the first holder found untracked is tracked once its workflow
	// deliveries are handled: its completed delivery stores its end and its final jobs. The replay
	// of the event lists the run's jobs once, as main's does.
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: deliveryRepo, RunID: replayUntracked, RunAttempt: &finalAttempt, Kind: DeliveryRunKindDeploy,
		HeadSHA: fmt.Sprintf("%040d", replayUntracked), HeadCommitAt: started, StartedAt: started, CreatedAt: &started,
		CompletedAt: &finalDone, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", replayUntracked),
		HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("track run %d: %v", replayUntracked, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayUntracked, &finalAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayUntracked, Name: "widgets-release / widgets-release",
		StartedAt: &started, CompletedAt: &finalDone, Conclusion: &success,
	}}, ListedAfterEnd(&finalAttempt)); err != nil {
		t.Fatalf("store the final jobs of run %d: %v", replayUntracked, err)
	}
	// The tracked running run's completed delivery, handled between the holders, stores its end and
	// its final jobs. The replay of its job event lists the run's jobs once, as main's does. The run
	// has no attempt number, as the first holder's seed stored it.
	runningDone := changeTestRun(replayRunning, DeliveryRunKindDeploy, started, started)
	runningDone.CompletedAt = &finalDone
	if err := UpsertRun(ctx, pool, runningDone); err != nil {
		t.Fatalf("store the end of run %d: %v", replayRunning, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayRunning, nil, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayRunning, Name: "widgets-release / widgets-release",
		StartedAt: &started, CompletedAt: &finalDone, Conclusion: &success,
	}}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store the final jobs of run %d: %v", replayRunning, err)
	}
	// The reconcile's listing stores the end of the first pull-request checks run and then its jobs,
	// a whole listing made after the run ended, with no delivery id, so the writes are direct: the
	// replay of the run's in-progress delivery, which wrote the run's row unfinished and no jobs,
	// finds the run's jobs final for its attempt (trackedRun.finalFor).
	checksAttempt, checksDone := 1, started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: deliveryRepo, RunID: replayChecksRun, RunAttempt: &checksAttempt, Kind: DeliveryRunKindPRChecks,
		HeadSHA: fmt.Sprintf("%040x", replayChecksRun), HeadCommitAt: started, StartedAt: started, CreatedAt: &started,
		CompletedAt: &checksDone, Conclusion: new(DeliveryRunConclusionSuccess),
		URL:        fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", replayChecksRun),
		HeadBranch: new("topic"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store the end of run %d: %v", replayChecksRun, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayChecksRun, &checksAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayChecksRun, Name: "widgets-release / widgets-release",
		StartedAt: &started, CompletedAt: &checksDone, Conclusion: &success,
	}}, ListedAfterEnd(&checksAttempt)); err != nil {
		t.Fatalf("store the final jobs of run %d: %v", replayChecksRun, err)
	}
	// A re-run of the second final run: attempt 2 is stored completed with its final jobs, as its
	// completed delivery writes them, with no delivery id. The replay of attempt 1's in-progress
	// delivery, which read attempt 1 in progress and wrote its run receipt and no row, finds the jobs
	// final for a later attempt (trackedRun.finalFor).
	movedAttempt, movedStart := 2, started.Add(2*time.Hour)
	movedDone := movedStart.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: deliveryRepo, RunID: replayFinalMoved, RunAttempt: &movedAttempt, Kind: DeliveryRunKindDeploy,
		HeadSHA: fmt.Sprintf("%040d", replayFinalMoved), HeadCommitAt: started, StartedAt: movedStart, CreatedAt: &started,
		CompletedAt: &movedDone, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", replayFinalMoved),
		HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store attempt 2 of run %d: %v", replayFinalMoved, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayFinalMoved, &movedAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayFinalMoved, Name: "widgets-release / widgets-release",
		StartedAt: &movedStart, CompletedAt: &movedDone, Conclusion: &success,
	}}, ListedAfterEnd(&movedAttempt)); err != nil {
		t.Fatalf("store the final jobs of attempt 2 of run %d: %v", replayFinalMoved, err)
	}
	var movedStored, movedFinal int
	if err := pool.QueryRow(ctx, `select coalesce(run_attempt, 0), coalesce(jobs_final_attempt, -1) from delivery_runs where repo = $1 and run_id = $2`,
		deliveryRepo, replayFinalMoved).Scan(&movedStored, &movedFinal); err != nil || movedStored != 2 || movedFinal != 2 {
		t.Fatalf("control: run %d holds attempt %d with final jobs for attempt %d (%v); want attempt 2 with its final jobs, so its replay tests the final jobs of a later attempt",
			replayFinalMoved, movedStored, movedFinal, err)
	}
	// The in-progress deliveries of the two final runs wrote their runs' receipts (effectRun) and no
	// jobs, so their replay rests on the final jobs the store holds (trackedRun.finalFor).
	var runReceipts, jobsReceipts int
	if err := pool.QueryRow(ctx, `select count(*) filter (where effect = $1), count(*) filter (where effect = $2)
		from applied_deliveries where delivery_id in ('replay-deploy-final', 'replay-final-moved')`,
		effectRun, effectRunJobs).Scan(&runReceipts, &jobsReceipts); err != nil || runReceipts != 2 || jobsReceipts != 0 {
		t.Fatalf("control: the in-progress deliveries of the final runs hold %d run and %d jobs receipts (%v); want 2 and none, so their replay rests on the final jobs",
			runReceipts, jobsReceipts, err)
	}
	// The deploy run's completed delivery, handled between the holders, stores its end and its
	// final jobs: the replay of its in-progress delivery finds them final.
	deployDone := started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: deliveryRepo, RunID: replayDeployRun, RunAttempt: &finalAttempt, Kind: DeliveryRunKindDeploy,
		HeadSHA: fmt.Sprintf("%040x", replayDeployRun), HeadCommitAt: started, StartedAt: started, CreatedAt: &started,
		CompletedAt: &deployDone, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", replayDeployRun),
		HeadBranch: new("topic"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store the end of the deploy run %d: %v", replayDeployRun, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayDeployRun, &finalAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayDeployRun, Name: "widgets-release / widgets-release",
		StartedAt: &started, CompletedAt: &deployDone, Conclusion: &success,
	}}, ListedAfterEnd(&finalAttempt)); err != nil {
		t.Fatalf("store the final jobs of the deploy run %d: %v", replayDeployRun, err)
	}
	// The second checks run's completed delivery, handled between the holders, stores its end and
	// its final jobs, as the deploy run's does: the replay of its in-progress delivery, which wrote
	// the run's row unfinished and no jobs, finds them final.
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: deliveryRepo, RunID: replayChecksOld, RunAttempt: &checksAttempt, Kind: DeliveryRunKindPRChecks,
		HeadSHA: fmt.Sprintf("%040x", replayChecksOld), HeadCommitAt: started, StartedAt: started, CreatedAt: &started,
		CompletedAt: &checksDone, Conclusion: new(DeliveryRunConclusionSuccess),
		URL:        fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", replayChecksOld),
		HeadBranch: new("topic"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store the end of run %d: %v", replayChecksOld, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, replayChecksOld, &checksAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: replayChecksOld, Name: "widgets-release / widgets-release",
		StartedAt: &started, CompletedAt: &checksDone, Conclusion: &success,
	}}, ListedAfterEnd(&checksAttempt)); err != nil {
		t.Fatalf("store the final jobs of run %d: %v", replayChecksOld, err)
	}
	stream, err := publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	first := stream.State.FirstSeq
	for _, config := range []func(*intakeTuning) natsgo.ConsumerConfig{deliveryConsumerConfig, jobConsumerConfig} {
		held := startingAt(config(tuning), first)
		if err := publisher.JS().DeleteConsumer(bus.Stream, held.Durable); err != nil {
			t.Fatalf("delete %s: %v", held.Durable, err)
		}
		if _, err := publisher.JS().AddConsumer(bus.Stream, &held); err != nil {
			t.Fatalf("create %s again at the first message %d: %v", held.Durable, first, err)
		}
	}

	replayStart := requests.mark()
	stopReplay := hold("after the take-over", newClient())
	sentinel("replay-sentinel-after")
	settle("after the take-over", 3)
	recorded := 0
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: recorded a merge group event for the merge-group cancel" && record["delivery_guid"] == "replay-asked" {
			recorded++
		}
	}
	if recorded < 2 {
		t.Fatalf("control: the merge group event replay-asked was handled %d time(s), want its original delivery and its replay, or the delivery durable's holder after the take-over never replayed the old envelopes", recorded)
	}
	cancelPass("after the replay")
	replayed := requests.between(replayStart, requests.mark())
	last := streamLastSeq(t, publisher)
	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil || info.AckFloor.Stream < last {
			t.Fatalf("control: %s did not replay through the stream's last message %d: %+v, %v", durable, last, info, err)
		}
	}
	// What the replay may ask: one listing of the jobs of each run whose job event it replays, under
	// the caller and credential of the original holder's listing of the running run's jobs; one read
	// of each run whose in-progress delivery wrote the run's row and no jobs while the store holds
	// the run's final jobs, under the caller and credential of the original holder's read of that
	// run (GitHub answers an attempt no later than the stored one, so each delivery is handled); and
	// the App's requests that make the new holder's client an installation token, each no more often
	// than the original holder's client made it.
	var listing replayRequest
	for _, r := range original {
		if r.method == http.MethodGet && r.path == "/repos/acme/widgets/actions/runs/501/jobs" {
			listing = r
			break
		}
	}
	byApp := func(requests []replayRequest) map[string]int {
		counts := map[string]int{}
		for _, r := range requests {
			if strings.HasPrefix(r.credential, "app ") {
				counts[r.method+" "+r.path]++
			}
		}
		return counts
	}
	originalByApp, wantListed := byApp(original), map[string]int{}
	for _, run := range []int64{replayUntracked, replayRunning, replayFinal} {
		wantListed[fmt.Sprintf("/repos/acme/widgets/actions/runs/%d/jobs", run)] = 1
	}
	wantRead, readAs := map[string]int{}, map[string]replayRequest{}
	for _, run := range []int64{replayDeployRun, replayChecksRun, replayChecksOld, replayFinal, replayFinalMoved} {
		path := fmt.Sprintf("/repos/acme/widgets/actions/runs/%d", run)
		wantRead[path] = 1
		for _, r := range original {
			if r.method == http.MethodGet && r.path == path {
				readAs[path] = r
				break
			}
		}
	}
	listed, read, replayedByApp := map[string]int{}, map[string]int{}, byApp(replayed)
	var unexpected []string
	for _, r := range replayed {
		switch {
		case strings.HasPrefix(r.credential, "app "):
			if replayedByApp[r.method+" "+r.path] > originalByApp[r.method+" "+r.path] {
				unexpected = append(unexpected, r.String())
			}
		case r.method == http.MethodGet && wantListed[r.path] > 0 && r.caller == listing.caller && r.credential == listing.credential:
			listed[r.path]++
		case r.method == http.MethodGet && wantRead[r.path] > 0 && r.caller == readAs[r.path].caller && r.credential == readAs[r.path].credential:
			read[r.path]++
		default:
			unexpected = append(unexpected, r.String())
		}
	}
	if len(unexpected) != 0 || !maps.Equal(listed, wantListed) || !maps.Equal(read, wantRead) {
		var lines []string
		for _, r := range replayed {
			lines = append(lines, r.String())
		}
		t.Errorf("the take-over's replay made %d GitHub requests, %d of them beyond main's job listings, the reads of the runs whose final jobs decide their deliveries and the client's token, listed the jobs %v and read the runs %v; want each run's jobs listed once %v as %s / %s, and each of those runs read once %v under the caller and credential of the original read, since every other delivery it replayed was handled: by caller / credential %v, against the original deliveries' %v:\n%s",
			len(replayed), len(unexpected), listed, read, wantListed, listing.caller, listing.credential, wantRead,
			byCallerAndCredential(replayed), byCallerAndCredential(original), strings.Join(lines, "\n"))
	}

	freshStart := requests.mark()
	fresh := mergeGroupFields(deliveryRepo, "destroyed", "h9")
	fresh["reason"] = "dequeued"
	publish(*mergeGroupEnvelope(t, "replay-fresh", fresh))
	awaitAcknowledged(t, publisher)
	cancelPass("of a fresh merge group")
	freshRequests := requests.between(freshStart, requests.mark())
	refPath := fmt.Sprintf("/repos/%s/git/ref/heads/", deliveryRepo)
	if !slices.ContainsFunc(freshRequests, func(r replayRequest) bool {
		return r.caller == cancel.GitHubCaller && r.method == http.MethodGet && strings.HasPrefix(r.path, refPath)
	}) {
		t.Fatalf("control: the cancel's pass of a fresh destroyed merge group made no %s request for the group's branch (GET %s…): %v", cancel.GitHubCaller, refPath, freshRequests)
	}
	stopReplay()
}
