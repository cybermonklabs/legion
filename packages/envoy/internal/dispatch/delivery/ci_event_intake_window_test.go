package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowLaneRun is a check run as a check_run delivery on the CI lane carries it: its repository
// (owner/name, GitHub's spelling), head, name, id and App, and its status and conclusion, "" while
// it has not concluded.
type windowLaneRun struct {
	repo, sha, name    string
	id, app            int64
	status, conclusion string
}

// windowLaneRepoIDs is GitHub's id of each repository the lane tests' deliveries name, so two
// repositories never read as one renamed repository.
var windowLaneRepoIDs = map[string]int64{"octo-org/octo-repo": 1, "other-org/other-repo": 2, "acme/widgets": 3}

// windowLaneEnvelope is the CI lane's copy of the check_run delivery of run under the delivery id
// delivery, on its copy subject, as the listener publishes it.
func windowLaneEnvelope(t *testing.T, run windowLaneRun, delivery string) contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(run.repo, "/")
	action := "completed"
	if run.status != "completed" {
		action = "created"
	}
	checkRun := map[string]any{"id": run.id, "head_sha": run.sha, "name": run.name, "status": run.status, "conclusion": nil,
		"started_at": "2026-12-19T05:00:00Z", "completed_at": nil, "html_url": fmt.Sprintf("https://github.com/%s/runs/%d", run.repo, run.id),
		"app": map[string]any{"id": run.app, "slug": fmt.Sprintf("app-%d", run.app)}, "check_suite": map[string]any{"id": run.id + 100000},
		"output": map[string]any{"title": "", "summary": ""}}
	if run.conclusion != "" {
		checkRun["conclusion"], checkRun["completed_at"] = run.conclusion, "2026-12-19T05:01:00Z"
	}
	decoded := map[string]any{"action": action, "check_run": checkRun, "repository": map[string]any{"id": windowLaneRepoIDs[run.repo], "full_name": run.repo}}
	body, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: delivery, Body: decoded}, body)
	envelope.Topic = contracts.GithubCICopySubject(owner, name, contracts.GithubCheckRun, action)
	return envelope
}

// startWindowIntake builds an intake on the rig, as start does, whose window is window, and runs it
// until the test ends.
func startWindowIntake(r *ciRig, window CIWindow) *CIIntake {
	r.t.Helper()
	client, err := bus.Connect([]string{r.url}, bus.WithName(ciIntakeConnectionName))
	if err != nil {
		r.t.Fatalf("connect the CI intake: %v", err)
	}
	intake := newCIIntake(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), r.registry, r.metrics)
	intake.window = window
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	r.t.Cleanup(func() {
		cancel()
		testwait.Receive(r.t, "the CI intake to stop", done)
		client.Close()
	})
	return intake
}

// seedWindowLanePull writes repo's pull request number open at head with the window's facts at
// that head, repo as the window spells it (window, its repositories) and required its required
// checks, as an earlier read and the pull request's event leave them.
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

// windowViewRow is the view the checks row of repo's pull request number at sha holds, and whether
// a row is held.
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
	// The run's suite completed and its workflow run, so the record of #7's head is whole and build
	// reads failed, not unread.
	r.publish(ciEnvelope(contracts.GithubCheckSuite, "delivery-suite-100803", fmt.Sprintf(`{"action":"completed","check_suite":{"id":100803,`+
		`"head_sha":%q,"head_branch":"feature-7","status":"completed","conclusion":"failure","latest_check_runs_count":1,`+
		`"created_at":"2026-12-19T05:00:00Z","updated_at":"2026-12-19T05:02:00Z","app":{"id":15368,"slug":"github-actions"},"pull_requests":[{"number":7}]},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`, headA)))
	last := r.publish(ciEnvelope(contracts.GithubWorkflowRun, "delivery-run-90803", fmt.Sprintf(`{"action":"completed","workflow_run":{"id":90803,`+
		`"run_attempt":1,"check_suite_id":100803,"head_sha":%q,"path":".github/workflows/ci.yaml","event":"pull_request",`+
		`"head_branch":"feature-7","status":"completed","conclusion":"failure","run_started_at":"2026-12-19T05:00:00Z",`+
		`"updated_at":"2026-12-19T05:02:00Z"},"repository":{"id":1,"full_name":"octo-org/octo-repo","default_branch":"main"}}`, headA)))
	// The record holds a head whole only on a lane activated before its facts' GitHub times.
	cieventstest.ActivateLongAgo(t, r.pool)
	startWindowIntake(r, CIWindow{Repos: window})
	view := testwait.Until(t, "the window's view of #7 at its head", func() (cievents.WindowChecks, bool) {
		return windowViewRow(t, ctx, r.pool, "Octo-Org/Octo-Repo", 7, headA)
	})
	if view.Source != cievents.WindowSourceLane || view.Failed["build"] != "failure" || view.Generation != last {
		t.Errorf("the view of #7 at its head = %+v; want source %q, build failed, generation %d", view, cievents.WindowSourceLane, last)
	}
	// The journal row is written after the view, in the same step of the batch, so wait for it too.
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

// windowAsk is the approval check ask the facts row of octo-org/octo-repo#7 holds: the run id asked
// for (0 for none) and when it was asked.
type windowAsk struct {
	run int64
	at  *time.Time
}

func windowAskOf(t *testing.T, ctx context.Context, pool *store.Pool) windowAsk {
	t.Helper()
	var ask windowAsk
	var run *int64
	if err := pool.QueryRow(ctx, `select approval_check_asked, approval_check_asked_at from pull_request_window_facts
		where repo = 'octo-org/octo-repo' and number = 7`).Scan(&run, &ask.at); err != nil {
		t.Fatal(err)
	}
	if run != nil {
		ask.run = *run
	}
	return ask
}

// A batch that changes the newest run of the approval check at an open pull request's head asks one
// direct read of the pull request; a batch that changes the head and holds the same run again asks
// nothing; a newer run asks again; and an intake whose window has no approval check asks nothing.
// Mutants: the ask dropped from recordPull (no ask of run 701; fails); the ask made with no window
// approval check configured (the second subtest's ask; fails).
func TestAChangedApprovalCheckRunAsksOneDirectReadFromTheIntake(t *testing.T) {
	t.Parallel()
	check := mergewindow.ApprovalCheck{Name: "Legion verification", AppID: 5341240}
	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, cievents.Default(), ciRigOptions{})
		ctx := context.Background()
		window := []string{"octo-org/octo-repo"}
		head := strings.Repeat("d", 40)
		seedWindowLanePull(t, ctx, r.pool, window, "octo-org/octo-repo", 7, head, "ci-ok", check.Name)
		startWindowIntake(r, CIWindow{Repos: window, ApprovalCheck: check})
		deliver := func(delivery string, runs ...windowLaneRun) {
			t.Helper()
			for i, run := range runs {
				run.repo, run.sha = "octo-org/octo-repo", head
				r.publish(windowLaneEnvelope(t, run, fmt.Sprintf("%s-%d", delivery, i)))
			}
			want := runs[len(runs)-1]
			testwait.Until(t, "the view to hold run "+fmt.Sprint(want.id), func() (cievents.WindowChecks, bool) {
				view, held := windowViewRow(t, ctx, r.pool, "octo-org/octo-repo", 7, head)
				for _, run := range view.Runs {
					if run.ID == want.id && run.Conclusion == want.conclusion {
						return view, held
					}
				}
				return view, false
			})
		}
		verification := func(id int64, status, conclusion string) windowLaneRun {
			return windowLaneRun{name: check.Name, id: id, app: check.AppID, status: status, conclusion: conclusion}
		}
		deliver("first", verification(701, "in_progress", ""))
		first := windowAskOf(t, ctx, r.pool)
		if first.run != 701 || first.at == nil {
			t.Fatalf("after run 701 the ask is %+v; want one ask of run 701", first)
		}
		deliver("again", verification(701, "in_progress", ""), windowLaneRun{name: "ci-ok", id: 702, app: 15368, status: "completed", conclusion: "success"})
		if again := windowAskOf(t, ctx, r.pool); again.run != 701 || again.at == nil || !again.at.Equal(*first.at) {
			t.Fatalf("after a batch holding run 701 again the ask is %+v; want the first ask of run 701 unmoved (%v)", again, first.at)
		}
		deliver("newer", verification(703, "completed", "success"))
		if newer := windowAskOf(t, ctx, r.pool); newer.run != 703 {
			t.Fatalf("after run 703 the ask is %+v; want an ask of run 703", newer)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, cievents.Default(), ciRigOptions{})
		ctx := context.Background()
		window := []string{"octo-org/octo-repo"}
		head := strings.Repeat("e", 40)
		seedWindowLanePull(t, ctx, r.pool, window, "octo-org/octo-repo", 7, head, "ci-ok", check.Name)
		startWindowIntake(r, CIWindow{Repos: window})
		r.publish(windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: check.Name, id: 711, app: check.AppID,
			status: "completed", conclusion: "success"}, "delivery-711"))
		testwait.Until(t, "the window's view of #7", func() (cievents.WindowChecks, bool) {
			return windowViewRow(t, ctx, r.pool, "octo-org/octo-repo", 7, head)
		})
		if ask := windowAskOf(t, ctx, r.pool); ask.run != 0 || ask.at != nil {
			t.Fatalf("with no approval check configured the ask is %+v; want none", ask)
		}
	})
}
