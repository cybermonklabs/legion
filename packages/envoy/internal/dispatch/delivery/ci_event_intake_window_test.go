package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type windowLaneRun struct {
	repo, sha, name    string
	id, app            int64
	suite              int64
	status, conclusion string
}

var windowLaneRepoIDs = map[string]int64{"octo-org/octo-repo": 1, "other-org/other-repo": 2, "acme/widgets": 3}

func windowCheckRun(run windowLaneRun) map[string]any {
	checkRun := map[string]any{"id": run.id, "head_sha": run.sha, "name": run.name, "status": run.status, "conclusion": nil,
		"started_at": "2026-12-19T05:00:00Z", "completed_at": nil, "html_url": fmt.Sprintf("https://github.com/%s/runs/%d", run.repo, run.id),
		"app":         map[string]any{"id": run.app, "slug": fmt.Sprintf("app-%d", run.app)},
		"check_suite": map[string]any{"id": cmp.Or(run.suite, run.id+100000), "created_at": "2026-12-19T05:00:00Z"},
		"output":      map[string]any{"title": "", "summary": ""}}
	if run.conclusion != "" {
		checkRun["conclusion"], checkRun["completed_at"] = run.conclusion, "2026-12-19T05:01:00Z"
	}
	return checkRun
}

func windowLaneEnvelope(t *testing.T, run windowLaneRun, delivery string) contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(run.repo, "/")
	action := "completed"
	if run.status != "completed" {
		action = "created"
	}
	decoded := map[string]any{"action": action, "check_run": windowCheckRun(run), "repository": map[string]any{"id": windowLaneRepoIDs[run.repo], "full_name": run.repo}}
	body, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: delivery, Body: decoded}, body)
	envelope.Topic = contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject(owner, name, contracts.GithubCheckRun, action))
	return envelope
}

func startWindowIntake(r *ciRig, window CIWindow) {
	r.t.Helper()
	client := r.connectIntake()
	intake := newCIIntake(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), r.registry, r.metrics)
	intake.window = window
	r.run(intake, client)
	repairs, repairsClient := r.openLane(cievidence.NotificationsDurable)
	repairs.window = window
	r.run(repairs, repairsClient)
	r.awaitRepairDurable()
}

func seedWindowLanePull(t *testing.T, ctx context.Context, pool *store.Pool, window []string, repo string, number int, head string, required ...string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', $2, now())
		on conflict (repo) do update set required_checks = excluded.required_checks`, repo, required); err != nil {
		t.Fatal(err)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: strings.ToLower(repo), Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("feature-%d", number),
		BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"kind": "pr", "action": "synchronize", "repo": strings.ToLower(repo), "number": fmt.Sprint(number),
		"head_sha": head, "base_ref": "main", "draft": "false"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, pool, window, string(payload)); err != nil {
		t.Fatalf("record #%d's event: %v", number, err)
	}
}

func windowViewRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, sha string) (cievents.WindowChecks, bool) {
	t.Helper()
	var raw []byte
	err := pool.QueryRow(ctx, `select settlement from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		repo, number, sha).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return cievents.WindowChecks{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var view cievents.WindowChecks
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode the view of %s#%d at %s: %v", repo, number, sha, err)
	}
	return view, true
}

// The CI intake records the window's view of each open window head a committed batch changed, from
// the committed record, under the window's own spelling of the repository: a failed run of a
// required check reads failed, the view's source is the lane and its generation the record's, and
// the journal holds the run at its completed_at. A head of a repository outside the window, and a
// head no open pull request has, write nothing. Mutants: apply that never calls recordWindow (no
// row; fails); recordWindow matching the repository with case (no row; fails); RecordHead writing
// for a head no open pull request has (the closed head's row; fails).
func TestTheCIIntakeRecordsTheWindowViewOfEachOpenWindowHeadItsBatchChanged(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := context.Background()
	window := []string{"Octo-Org/Octo-Repo"}
	headA, headB, headC := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	seedWindowLanePull(t, ctx, r.pool, window, "Octo-Org/Octo-Repo", 7, headA, "build")
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "other-org/other-repo", Number: 8, HeadSHA: headB, HeadRef: "feature-8",
		BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: "other-org/other-repo", sha: headB, name: "build", id: 801, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-801"))
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: headC, name: "build", id: 802, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-802"))
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: headA, name: "build", id: 803, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-803"))
	r.publish(ciEnvelope(contracts.GithubCheckSuite, "delivery-suite-100803", fmt.Sprintf(`{"action":"completed","check_suite":{"id":100803,`+
		`"head_sha":%q,"head_branch":"feature-7","status":"completed","conclusion":"failure","latest_check_runs_count":1,`+
		`"created_at":"2026-12-19T05:00:00Z","updated_at":"2026-12-19T05:02:00Z","app":{"id":15368,"slug":"github-actions"},"pull_requests":[{"number":7}]},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`, headA)))
	last := r.publish(ciEnvelope(contracts.GithubWorkflowRun, "delivery-run-90803", fmt.Sprintf(`{"action":"completed","workflow_run":{"id":90803,`+
		`"run_attempt":1,"check_suite_id":100803,"head_sha":%q,"path":".github/workflows/ci.yaml","event":"pull_request",`+
		`"head_branch":"feature-7","status":"completed","conclusion":"failure","run_started_at":"2026-12-19T05:00:00Z",`+
		`"updated_at":"2026-12-19T05:02:00Z"},"repository":{"id":1,"full_name":"octo-org/octo-repo","default_branch":"main"}}`, headA)))
	cieventstest.ActivateLongAgo(t, r.pool)
	startWindowIntake(r, CIWindow{Repos: window})
	view := testwait.Until(t, "the window's view of #7 at its head", func() (cievents.WindowChecks, bool) {
		return windowViewRow(t, ctx, r.pool, "Octo-Org/Octo-Repo", 7, headA)
	})
	if view.Source != cievents.WindowSourceLane || view.Failed["build"] != "failure" || view.Generation != last {
		t.Errorf("the view of #7 at its head = %+v; want source %q, build failed, generation %d", view, cievents.WindowSourceLane, last)
	}
	journal := testwait.Until(t, "run 803's journal row", func() (int, bool) {
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_events
			where kind = 'check_run' and source_id = '803' and number = 7 and head = $1 and event_at = '2026-12-19T05:01:00Z'`, headA).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	var rows int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_event_window_checks`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || journal != 1 {
		t.Errorf("the intake wrote %d checks rows and %d journal rows of run 803; want #7's one row, and run 803 journalled at its completed_at", rows, journal)
	}
	if failures := r.metricValue("envoy_dispatch_ci_intake_window_failures_total"); failures != "" && failures != "0" {
		t.Errorf("the intake counted %s window failures, want none", failures)
	}
}

// GitHub sends the suite of a workflow run only once the run has ended. A pull request whose own ci runs
// waits for it until then, a check that has ended in the meantime counts for nothing, and ci ends with
// the repair's answer where its own event was lost.
func TestThePullRequestWaitsForItsOwnCIWhileItsSuiteRuns(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, head := t.Context(), strings.Repeat("a", 40)
	const suite, lost = 77, 903
	seedWindowRepository(t, ctx, r.pool)
	seedApprovedSeven(t, ctx, r.pool, head)
	cieventstest.ServeForTest(t, r.pool)
	startWindowIntake(r, CIWindow{Repos: []string{"acme/widgets"}})
	repository := `"repository":{"id":3,"full_name":"acme/widgets","default_branch":"main"}`
	check := func(name string, id int64, status, conclusion string) uint64 {
		t.Helper()
		return r.publish(windowLaneEnvelope(t, windowLaneRun{repo: "acme/widgets", sha: head, name: name, id: id, app: 15368, suite: suite,
			status: status, conclusion: conclusion}, fmt.Sprintf("check-%d-%s", id, status)))
	}
	attempt := func(number int, status, conclusion string) uint64 {
		t.Helper()
		return r.publish(ciEnvelope(contracts.GithubWorkflowRun, fmt.Sprintf("attempt-%d-%s", number, status), fmt.Sprintf(`{"action":%q,"workflow_run":{"id":90,`+
			`"run_attempt":%d,"check_suite_id":%d,"head_sha":%q,"path":".github/workflows/ci.yaml","event":"pull_request","head_branch":"feature",`+
			`"status":%q,"conclusion":%s,"run_started_at":"2026-12-19T0%d:00:00Z","updated_at":"2026-12-19T0%d:02:00Z"},%s}`,
			status, number, suite, head, status, conclusion, 4+number, 4+number, repository)))
	}
	ended := func(number, runs int) uint64 {
		t.Helper()
		return r.publish(ciEnvelope(contracts.GithubCheckSuite, fmt.Sprintf("suite-%d", number), fmt.Sprintf(`{"action":"completed","check_suite":{"id":%d,`+
			`"head_sha":%q,"head_branch":"feature","status":"completed","conclusion":"success","latest_check_runs_count":%d,`+
			`"created_at":"2026-12-19T05:00:00Z","updated_at":"2026-12-19T0%d:02:00Z","app":{"id":15368,"slug":"github-actions"},"pull_requests":[]},%s}`,
			suite, head, runs, 4+number, repository)))
	}
	at := func(seq uint64) func(cievents.WindowChecks) bool {
		return func(view cievents.WindowChecks) bool { return view.Generation == seq }
	}
	reads := func(when string, written func(cievents.WindowChecks) bool, waits bool, passed ...string) {
		t.Helper()
		testwait.Until(t, "the window's view of #7 where "+when, func() (cievents.WindowChecks, bool) {
			view, held := windowViewRow(t, ctx, r.pool, "acme/widgets", 7, head)
			return view, held && written(view)
		})
		snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 7 && pr.ChecksHead == head })
		if i < 0 {
			t.Fatalf("%s: the window holds no checks of #7: %+v", when, snapshot.PullRequests)
		}
		seven := snapshot.PullRequests[i]
		if got := mergewindow.WaitingOwnCI(seven).Name == contracts.CIJob; got != waits || !slices.Equal(seven.PassedChecks, passed) || len(seven.FailedChecks) != 0 {
			t.Errorf("%s: #7 waits for its own ci: %t, passed %v, failed %v, unread %v; want %t, %v and none failed",
				when, got, seven.PassedChecks, seven.FailedChecks, seven.NotPassedChecks, waits, passed)
		}
	}

	attempt(1, "in_progress", "null")
	check("lint", 901, "completed", "success")
	reads("a check passed, one failed and ci has not started", at(check("unit", 902, "completed", "failure")), false)
	reads("ci runs", at(check(contracts.CIJob, lost, "in_progress", "")), true)
	check("unit", 904, "completed", "success")
	attempt(1, "completed", `"success"`)
	epoch, boundary := r.streamEpoch(), ended(1, 4)
	reads("the suite ended and the end of ci was lost", at(boundary), true, "lint", "unit")

	answer, err := json.Marshal(windowCheckRun(windowLaneRun{repo: "acme/widgets", sha: head, name: contracts.CIJob, id: lost, app: 15368, suite: suite,
		status: "completed", conclusion: "success"}))
	if err != nil {
		t.Fatal(err)
	}
	r.publish(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "acme/widgets", ObjectID: lost, Need: "1", HeadSHA: head, Reason: contracts.RepairOverdue,
		Boundary: boundary, BoundaryEpoch: epoch, ReadAt: time.Now(), Phase: contracts.RepairPhaseObject, Status: 200, Body: answer,
	}))
	reads("the repair read the end of ci", func(view cievents.WindowChecks) bool { return view.Passed[contracts.CIJob] != "" }, false, contracts.CIJob, "lint", "unit")

	reads("the workflow starts again", at(attempt(2, "in_progress", "null")), false)
	reads("ci runs again", at(check(contracts.CIJob, 905, "queued", "")), true)
}

// sevenReadiness is #7's readiness read as the window holds it, and the time an event last made
// #7's facts unread.
func sevenReadiness(t *testing.T, r *WindowReconcile) (*mergewindow.GitHubReadiness, *time.Time) {
	t.Helper()
	var o *mergewindow.GitHubReadiness
	var invalidated *time.Time
	if err := r.pool.QueryRow(t.Context(), `select github_readiness, github_readiness_invalidated_at from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&o, &invalidated); err != nil {
		t.Fatal(err)
	}
	return o, invalidated
}

func ciOKRunAtSevensHead(o *mergewindow.GitHubReadiness, conclusion string) bool {
	return o != nil && o.Head == "head-7" && o.HeadChecks != nil && o.HeadChecks.Commit == "head-7" &&
		slices.ContainsFunc(o.HeadChecks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return g.Name == "ci-ok" && g.Run == 831 && strings.EqualFold(g.Conclusion, conclusion)
		})
}

// primeSevenWithCIOKQueued is a readiness reconcile whose #7, at head-7, holds a readiness read with
// its required check ci-ok's run 831 queued, whose fake GitHub answers #7's pull, which a test
// changes under fake.mu, and which reads Dispatch's CI record from its store, as the server does.
func primeSevenWithCIOKQueued(t *testing.T) (*WindowReconcile, *windowTestGitHub, map[string]any, *mergewindow.GitHubReadiness) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "QUEUED", "", 831)
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	primed, _ := sevenReadiness(t, r)
	if !ciOKRunAtSevensHead(primed, "") {
		t.Fatalf("setup: #7's readiness read %+v, want ci-ok's run 831 queued at head-7", primed)
	}
	r.ci = cievents.StoreReader{Queryer: r.pool}
	return r, fake, pull, primed
}

// listenForReadiness listens on r's pool for the wakes of the readiness repair, the window's refresh
// and the CI evidence (cievents.WindowEvidenceChannel), and takes the wake each gives at its LISTEN.
func listenForReadiness(t *testing.T, r *WindowReconcile) (wake, evidence <-chan struct{}) {
	t.Helper()
	listen, stopListening := context.WithCancel(t.Context())
	hub := &pglisten.Hub{Owner: "ci-lane-readiness-wake-test", Dial: r.pool.Listener}
	wake, evidence = hub.Wake(MergeWindowRefreshChannel), hub.Wake(cievents.WindowEvidenceChannel)
	hubDone := make(chan struct{})
	go func() { defer close(hubDone); hub.Run(listen) }()
	t.Cleanup(func() {
		stopListening()
		testwait.Receive(t, "the readiness hub's return", hubDone)
	})
	testwait.Receive(t, "the readiness hub's LISTEN of the window's refresh", wake)
	testwait.Receive(t, "the readiness hub's LISTEN of the CI evidence", evidence)
	return wake, evidence
}

// startIdleReadinessRepair starts r's readiness repair on wake and evidence, waits for it to idle
// after its first pass, and answers its clock.
func startIdleReadinessRepair(t *testing.T, r *WindowReconcile, wake, evidence <-chan struct{}) *clocktest.Fake {
	t.Helper()
	idle := make(chan struct{}, 1)
	setWaitingReadiness(t, r, func() {
		select {
		case idle <- struct{}{}:
		default:
		}
	})
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, wake, evidence)
	})
	testwait.Receive(t, "the readiness repair idle after its first pass", idle)
	return clock
}

func passCIOKAtGitHub(fake *windowTestGitHub, pull map[string]any) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 831)
}

var ciOKPassedAtSeven = windowLaneRun{repo: "acme/widgets", sha: "head-7", name: "ci-ok", id: 831, app: 15368,
	status: "completed", conclusion: "success"}

// ciOKPassedRaw is ci-ok's run 831 passed at #7's head as the CI lane's message seq of its stream.
func ciOKPassedRaw(t *testing.T, seq uint64) cievents.Raw {
	t.Helper()
	envelope := windowLaneEnvelope(t, ciOKPassedAtSeven, fmt.Sprintf("ci-ok-831-completed-%d", seq))
	envelope.Topic = contracts.GithubCICopySubject("acme", "widgets", contracts.GithubCheckRun, "completed")
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return cievents.Raw{Subject: envelope.Topic, Data: data, StreamEpoch: 1766000000000001, StreamSeq: seq, PublishedAt: time.Now()}
}

// awaitCIOKSuccessRead waits for #7's readiness, read at primed.ReadAt with ci-ok queued, to be made
// unread after that read, and then for the repair's read of #7 with ci-ok's success at head-7, which
// GitHub answered after it had answered reads times.
func awaitCIOKSuccessRead(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, primed *mergewindow.GitHubReadiness, reads int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("#7's readiness, read at %s with ci-ok queued, made unread after ci-ok's success at head-7 was recorded",
		primed.ReadAt.Format(time.RFC3339Nano)), func() (*time.Time, bool) {
		_, invalidated := sevenReadiness(t, r)
		return invalidated, invalidated != nil && invalidated.After(primed.ReadAt)
	})
	testwait.Until(t, "the readiness repair's read of #7 with ci-ok's success at head-7", func() (*mergewindow.GitHubReadiness, bool) {
		o, _ := sevenReadiness(t, r)
		return o, ciOKRunAtSevensHead(o, "SUCCESS")
	})
	if readinessReadsOfSeven(fake) == reads {
		t.Fatal("#7's readiness holds ci-ok's success at head-7, and GitHub answered no read of #7 after the record")
	}
}

func ciEvidenceGeneration(t *testing.T, pool *store.Pool, sha string) int64 {
	t.Helper()
	var generation int64
	if err := pool.QueryRow(t.Context(), `select generation from ci_window_evidence_stamp('acme/widgets', $1)`, sha).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	return generation
}

// #7's readiness was read while its required check ci-ok was queued. GitHub then reports that
// ci-ok's run 831 passed, and the CI lane records that run for #7's head. The transaction of that
// record raises the head's CI evidence generation and wakes the readiness repair
// (cievents.WindowEvidenceChannel). The repair compares #7's read with the record, makes it unread as
// it is behind, reads #7 again and records ci-ok's success for #7 at the same head. No readiness
// sweep runs in the test, so only the lane's wake can bring that read.
//
// Fails where the lane's record leaves #7's readiness read owed nothing (the repair compares no read
// with the CI record), or wakes no repair (MarkOwed notifies nothing): the repair sleeps, and #7's
// readiness keeps ci-ok queued until the next sweep, up to five minutes on.
func TestTheCILanesRecordOfAPassedRequiredCheckWakesTheReadinessRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, pull, primed := primeSevenWithCIOKQueued(t)
	lane := newCIRig(t, cievents.Default(), ciRigOptions{pool: r.pool})
	startWindowIntake(lane, CIWindow{Repos: []string{"acme/widgets"}})
	wake, evidence := listenForReadiness(t, r)
	clock := startIdleReadinessRepair(t, r, wake, evidence)
	reads := readinessReadsOfSeven(fake)
	passCIOKAtGitHub(fake, pull)

	lane.publish(windowLaneEnvelope(t, ciOKPassedAtSeven, "ci-ok-831-completed"))
	testwait.Until(t, "the CI lane's view of ci-ok's run 831 passed at #7's head", func() (cievents.WindowChecks, bool) {
		view, held := windowViewRow(t, ctx, r.pool, "acme/widgets", 7, "head-7")
		return view, held && slices.ContainsFunc(view.AppRuns, func(run cievents.RunRef) bool {
			return run.Name == "ci-ok" && run.ID == 831 && run.Conclusion == "success"
		})
	})
	clock.Advance(2 * windowWakeGap)
	awaitCIOKSuccessRead(t, r, fake, primed, reads)
}

// A CI record whose commit no window write follows still brings the readiness read it owes: the
// transaction that records the evidence raises the head's generation and notifies the repair, and
// the repair compares by that generation, not by the window's view that the intake writes after its
// commit. A replayed message (cievents.Replayer.Batch) commits the record with no window write, and
// wakes the running repair. A process that stops after its intake's commit leaves the generation
// raised, and the repair's first pass in the next process compares and reads.
//
// Fails where the repair compares no read with the CI record (both cases), and where MarkOwed
// notifies nothing (the replay).
func TestACIRecordNoWindowWriteFollowsWakesTheReadinessRead(t *testing.T) {
	t.Parallel()
	t.Run("a replayed message wakes the running repair", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, fake, pull, primed := primeSevenWithCIOKQueued(t)
		wake, evidence := listenForReadiness(t, r)
		clock := startIdleReadinessRepair(t, r, wake, evidence)
		clock.Advance(2 * windowWakeGap)
		reads := readinessReadsOfSeven(fake)
		passCIOKAtGitHub(fake, pull)
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		results, err := cievents.ApplyBatch(ctx, tx, cievents.NewRegistry(), []cievents.Raw{ciOKPassedRaw(t, 1)})
		if err != nil || len(results) != 1 || results[0].Parked == "" {
			_ = tx.Rollback(ctx)
			t.Fatalf("park ci-ok's run 831 with no handler: %+v, %v; want it parked", results, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if outcome, err := cievents.NewReplayer(cievents.Default()).Batch(ctx, r.pool, time.Now()); err != nil || outcome.Rows != 1 {
			t.Fatalf("replay ci-ok's run 831: %+v, %v; want one row replayed", outcome, err)
		}
		awaitCIOKSuccessRead(t, r, fake, primed, reads)
		if _, written := windowViewRow(t, ctx, r.pool, "acme/widgets", 7, "head-7"); written {
			t.Fatal("the replay wrote the window's view of #7, so the test does not show a record with no window write")
		}
	})
	t.Run("the next process reads what a stop after the commit left", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, fake, pull, primed := primeSevenWithCIOKQueued(t)
		reads := readinessReadsOfSeven(fake)
		passCIOKAtGitHub(fake, pull)
		cieventstest.Apply(t, r.pool, ciOKPassedRaw(t, 1))
		startIdleReadinessRepair(t, r, nil, nil)
		awaitCIOKSuccessRead(t, r, fake, primed, reads)
		if _, written := windowViewRow(t, ctx, r.pool, "acme/widgets", 7, "head-7"); written {
			t.Fatal("something wrote the window's view of #7, so the test does not show a record with no window write")
		}
	})
}

// The CI intake takes no lock of a pull request's facts row. While another transaction holds #7's
// facts row, the intake records ci-ok's success at #7's head, writes the window's view of it, and
// then takes and commits its next batch, a run at another head.
//
// Fails where the intake makes #7's readiness read unread itself, after its commit and under the
// facts row's lock (invalidateWindowReadiness in CIWindow.RecordHead): it waits for the held row, and
// takes no next batch, for any pull request, until the row is free.
func TestTheCIIntakeTakesItsNextBatchWhileAPullRequestsFactsRowIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _, _ := primeSevenWithCIOKQueued(t)
	lane := newCIRig(t, cievents.Default(), ciRigOptions{pool: r.pool})
	startWindowIntake(lane, CIWindow{Repos: []string{"acme/widgets"}})
	held, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, `select from pull_request_window_facts where repo = 'acme/widgets' and number = 7 for update`); err != nil {
		t.Fatalf("hold #7's facts row: %v", err)
	}
	seven, eight := ciEvidenceGeneration(t, r.pool, "head-7"), ciEvidenceGeneration(t, r.pool, "head-8")

	lane.publish(windowLaneEnvelope(t, ciOKPassedAtSeven, "ci-ok-831-completed"))
	testwait.Until(t, "the intake's commit of ci-ok's run 831 at #7's head", func() (int64, bool) {
		generation := ciEvidenceGeneration(t, r.pool, "head-7")
		return generation, generation > seven
	})
	lane.publish(windowLaneEnvelope(t, windowLaneRun{repo: "acme/widgets", sha: "head-8", name: "lint", id: 832, app: 15368,
		status: "completed", conclusion: "success"}, "lint-832-completed"))
	testwait.Until(t, "the intake's next batch, lint's run 832 at head-8, committed while #7's facts row is held", func() (int64, bool) {
		generation := ciEvidenceGeneration(t, r.pool, "head-8")
		return generation, generation > eight
	})
	view, written := windowViewRow(t, ctx, r.pool, "acme/widgets", 7, "head-7")
	if !written || !slices.ContainsFunc(view.AppRuns, func(run cievents.RunRef) bool {
		return run.Name == "ci-ok" && run.ID == 831 && run.Conclusion == "success"
	}) {
		t.Fatalf("the intake took its next batch before the window's view of #7 held ci-ok's run 831 passed: %+v (written %v)", view, written)
	}
}
