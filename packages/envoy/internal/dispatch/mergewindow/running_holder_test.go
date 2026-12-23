package mergewindow_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	holderActions int64 = 15368
	holderOther   int64 = 5341240
)

const holderLimit = 90 * time.Minute

type holderRun struct {
	name, status, conclusion string
	app                      int64
	rerun                    bool
}

func queuedRun(name string, app int64) holderRun {
	return holderRun{name: name, status: "queued", app: app}
}

func runningRun(name string, app int64) holderRun {
	return holderRun{name: name, status: "in_progress", app: app}
}

func completedRun(name, conclusion string, app int64) holderRun {
	return holderRun{name: name, status: "completed", conclusion: conclusion, app: app}
}

type holderRig struct {
	*verdictRig
	t         *testing.T
	a, b      string
	runs      map[string]cistore.Check
	id        cistore.Check
	firstRead time.Time
}

type holderOptions struct {
	unpinned  bool
	mergeBot  int64
	ciOKOnly  bool
	ciOKApp   int64
	ranks     bool
	decision  string
	first     *holderRead
	bInFlight bool
}

type holderRead struct {
	runs     []holderRun
	statuses map[string]string
}

func holderStart(more ...holderRun) holderRead {
	return holderRead{runs: append([]holderRun{completedRun("pr-title", "success", holderActions), queuedRun("ci-ok", holderActions)}, more...)}
}

func newHolderRig(t *testing.T, opts holderOptions) *holderRig {
	t.Helper()
	r := &holderRig{verdictRig: newVerdictRig(t), t: t, runs: map[string]cistore.Check{}}
	h := r.h
	h.ReadOnClock()
	h.Evaluator.RunningHolderLimits = mergewindow.RunningHolderLimits{mergewindowtest.Repo: holderLimit}
	required := []string{"ci-ok", "pr-title"}
	if opts.ciOKOnly {
		required = []string{"ci-ok"}
	}
	if opts.unpinned {
		required = append(required, "legacy")
	}
	if opts.mergeBot != 0 {
		required = append(required, checknames.MergeBotCheck)
	}
	h.RequireChecks(required...)
	h.PinChecks(holderActions, "ci-ok", "pr-title")
	if opts.ciOKApp != 0 {
		h.PinChecks(opts.ciOKApp, "ci-ok")
	}
	if opts.mergeBot != 0 {
		h.PinChecks(opts.mergeBot, checknames.MergeBotCheck)
	}
	aRank, bRank := "A", "M"
	if opts.ranks {
		aRank, bRank = bRank, aRank
	}
	r.issue("ACME-1", "ACME", 1, aRank)
	r.issue("ACME-2", "ACME", 2, bRank)
	r.a = h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	h.OpenLinked(1, "ACME-1", r.a, "b1", "main")
	decision := opts.decision
	if decision == "" {
		decision = mergewindow.ReviewDecisionApproved
	}
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable, p.ReviewDecision = mergewindow.MergeableYes, decision })
	first := holderStart()
	if opts.first != nil {
		first = *opts.first
	}
	r.firstRead = h.Clock.Now()
	r.read(1, r.a, first)
	h.Approve(1, r.a)
	r.b = r.open(2, "ACME-2", true, "s.txt")
	if opts.bInFlight {
		r.read(2, r.b, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "failure", holderActions)}})
		r.startStaging(t, mergebot.Member{Number: 2, Head: r.b})
	}
	h.Reconcile()
	return r
}

func (r *holderRig) read(n int, head string, in holderRead) {
	r.t.Helper()
	state := cistore.State{Number: strconv.Itoa(n), Checks: map[string]cistore.Check{}}
	byName := map[string][]cistore.Check{}
	for _, run := range in.runs {
		key := fmt.Sprintf("%s %s %d", head, run.name, run.app)
		check, held := r.runs[key]
		if !held || run.rerun {
			r.id.CheckRunID++
			check = cistore.Check{Name: run.name, CheckRunID: r.id.CheckRunID, AppID: strconv.FormatInt(run.app, 10)}
		}
		check.Status, check.Conclusion = run.status, run.conclusion
		check.ObservedAt = r.h.Clock.Now().UTC().Format(time.RFC3339Nano)
		r.runs[key] = check
		byName[run.name] = append(byName[run.name], check)
	}
	for name, checks := range byName {
		slices.SortFunc(checks, func(x, y cistore.Check) int { return int(x.CheckRunID) - int(y.CheckRunID) })
		newest := checks[len(checks)-1]
		state.Checks[name] = newest
		for _, other := range checks[:len(checks)-1] {
			if state.ChecksByApp == nil {
				state.ChecksByApp = map[string]map[string]cistore.AppRun{}
			}
			if state.ChecksByApp[name] == nil {
				state.ChecksByApp[name] = map[string]cistore.AppRun{}
			}
			state.ChecksByApp[name][other.AppID] = cistore.AppRun{CheckRunID: other.CheckRunID, Status: other.Status, Conclusion: other.Conclusion, ObservedAt: other.ObservedAt}
		}
	}
	for context, s := range in.statuses {
		if state.Statuses == nil {
			state.Statuses = map[string]cistore.Status{}
		}
		state.Statuses[context] = cistore.Status{Context: context, State: s, CreatedAt: r.h.Clock.Now().UTC().Format(time.RFC3339Nano)}
	}
	r.h.CI.Put(head, state)
	r.h.SettleAsRecorded(n, head)
}

func (r *holderRig) at(start time.Time, d time.Duration) {
	r.t.Helper()
	if wait := start.Add(d).Sub(r.h.Clock.Now()); wait > 0 {
		r.h.Clock.Advance(wait)
	}
	r.h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`, mergewindowtest.Repo, r.h.Clock.Now())
}

func (r *holderRig) started(head string) time.Time {
	r.t.Helper()
	var start *time.Time
	if err := r.h.Store.Pool.QueryRow(r.t.Context(), `select required_check_started_at from pull_request_window_checks where repo = $1 and number = 1 and head_sha = $2`,
		mergewindowtest.Repo, head).Scan(&start); err != nil || start == nil {
		r.t.Fatalf("the first required-check start of #1 at %s: %v, %v; want one stored", head, start, err)
	}
	return *start
}

func (r *holderRig) requireHolds(step, clause, head string) time.Time {
	r.t.Helper()
	r.requireHeld(r.t, step, 2, 1)
	v, _ := r.verdict(r.t, 2)
	start := r.started(head)
	end := start.Add(holderLimit).UTC().Format(time.RFC3339)
	run, ok := r.h.GitHub.LatestCheckRun(r.b)
	if !ok || run.Conclusion != "failure" || run.Title != "Held by #1" {
		r.t.Fatalf("%s: the check run at #2's head is %+v (posted %t); want a failure titled Held by #1", step, run, ok)
	}
	for _, want := range []string{"#1's CI still runs at its head: ", clause, "limit ends at " + end} {
		if !strings.Contains(v.Line, want) {
			r.t.Fatalf("%s: #2's held line does not say %q:\n%s", step, want, v.Line)
		}
		if !strings.Contains(run.Summary, want) {
			r.t.Fatalf("%s: the summary of the check run at #2's head does not say %q:\n%s", step, want, run.Summary)
		}
	}
	return start
}

func (r *holderRig) requireFreed(step string) {
	r.t.Helper()
	r.requireFree(r.t, step, 2)
	if run, ok := r.h.GitHub.LatestCheckRun(r.b); !ok || run.Conclusion != "success" {
		r.t.Fatalf("%s: the check run at #2's head is %+v (posted %t); want a success", step, run, ok)
	}
}

const holderVerification = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n:::\n"

type holderDocuments struct {
	docs.API
	id, text string
}

func (d holderDocuments) Text(_ context.Context, artifactID string) (string, error) {
	if artifactID != d.id {
		return "", fmt.Errorf("no document %s", artifactID)
	}
	return d.text, nil
}

func (r *holderRig) readResultsInProduction() {
	r.t.Helper()
	r.readResultsInProductionOf(holderVerification)
}

func (r *holderRig) readResultsInProductionOf(verification string) {
	r.t.Helper()
	ctx, pool := r.t.Context(), r.h.Store.Pool
	var id string
	if err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		select key, project_key, $2, 'verification.md', 'doc', $3, '{"kind":"user","id":"alice"}' from issues where key = $1
		returning id::text`, "ACME-1", model.RoleDocumentSlugs[model.ArtifactRoleVerification], model.ArtifactRoleVerification).Scan(&id); err != nil {
		r.t.Fatalf("store ACME-1's Verification document: %v", err)
	}
	actor := model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}
	now := r.h.Clock.Now()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: "ACME-1", Project: new("ACME"), Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
			Tasks: []workflowstore.PlanTask{{ID: "build", Steps: []string{"acceptance:owner"}}},
		}, actor, now); err != nil {
			return err
		}
		_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: "ACME-1", Project: new("ACME"), Task: new("build"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
			StartedAt: new(now), EndedAt: new(now), Result: new(workflowstore.ResultPassed), EndCommit: new(r.a),
			PullRequest: &workflowstore.StepPullRequest{Repo: mergewindowtest.Repo, Number: 1},
		}, actor, now)
		return err
	}); err != nil {
		r.t.Fatalf("record ACME-1's owner acceptance at #1's head: %v", err)
	}
	gate := api.NewGateReader(api.Deps{Store: r.h.Store, Attributor: delivery.NewAttributor(), Docs: holderDocuments{id: id, text: verification}}, nil)
	r.h.Evaluator.Bot.(mergebot.View).Bot.Results = gate.ResultsAt
}

func (r *holderRig) wouldTake() mergewindow.BotTake {
	r.t.Helper()
	_, s := r.last(r.t)
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
	if i < 0 {
		r.t.Fatal("#1 is not in the last pass's snapshot")
	}
	return r.h.Evaluator.Bot.WouldTake(r.t.Context(), s, s.PullRequests[i])
}

func (r *holderRig) mergeMain(head string) string {
	r.t.Helper()
	h := r.h
	main := h.Commit(r.base, "higher-ranked work edits u.txt", map[string]string{"u.txt": "main\n"})
	h.PushMain(r.base, main)
	work := h.Work()
	h.Origin.Git(r.t, work, "checkout", "--quiet", "--detach", head)
	h.Origin.Git(r.t, work, "merge", "--quiet", "--no-ff", "--no-edit", main)
	merge := h.Origin.Git(r.t, work, "rev-parse", "HEAD")
	h.Origin.Push(r.t, work, merge)
	return merge
}

// TestMergeWindowRunningHolder holds c-running-holder's cases (spec R12, "Running holders"): A's
// only missing facts of R1 wait for the CI of its head, so A holds B, whose change conflicts with
// it, until the first pass after its limit, and nothing else makes A a holder. Each case runs the
// evaluator's real passes on the window's fixed clock. The label assertions of the check wait for
// R13's label writer (cybermonklabs/legion#11123): these cases assert the verdicts and the limit.
func TestMergeWindowRunningHolder(t *testing.T) {
	t.Parallel()

	t.Run("running_holds", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{})
		r.pass(false)
		r.requireHolds("A's ci-ok run queued", "ci-ok shows it", r.a)
	})

	t.Run("no_run_yet_holds", func(t *testing.T) {
		t.Parallel()
		first := holderRead{runs: []holderRun{runningRun("test-x86_64 (1)", holderActions)}}
		r := newHolderRig(t, holderOptions{first: &first})
		r.at(r.firstRead, 30*time.Minute)
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), runningRun("test-x86_64 (1)", holderActions)}})
		r.pass(false)
		start := r.requireHolds("ci-ok with no run while Actions' test-x86_64 (1) runs", "ci-ok has no run yet, and test-x86_64 (1) shows it", r.a)
		if start.Before(r.firstRead.Add(-time.Second)) || start.After(r.firstRead.Add(time.Minute)) {
			t.Fatalf("the first required-check start is %s; want the evidence job's read at %s, not pr-title's 30 minutes on", start, r.firstRead)
		}
		r.at(start, holderLimit+time.Second)
		r.pass(false)
		r.requireFreed("the first pass after 90 minutes from the evidence job's read, 60 minutes after pr-title's")
	})

	t.Run("nothing_runs_holds_nothing", func(t *testing.T) {
		t.Parallel()
		first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), runningRun("build", holderOther)},
			statuses: map[string]string{"ci-ok": "pending"}}
		r := newHolderRig(t, holderOptions{first: &first})
		r.pass(false)
		r.requireFreed("ci-ok with no run, beside a pending ci-ok status and another App's running run")
	})

	t.Run("limit_ends", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{})
		r.pass(false)
		start := r.requireHolds("the pass at the start", "ci-ok shows it", r.a)
		r.at(start, 89*time.Minute)
		judged := r.judgements()
		r.pass(false)
		if r.judgements() != judged {
			t.Fatal("the pass 89 minutes after the start, with an unchanged input, judged the repository")
		}
		r.requireHolds("the pass 89 minutes after the start", "ci-ok shows it", r.a)
		r.at(start, holderLimit+time.Second)
		r.pass(false)
		if r.judgements() != judged+1 {
			t.Fatalf("the first pass after the limit, with an unchanged input, judged the repository %d times; want once", r.judgements()-judged)
		}
		r.requireFreed("the first pass after the limit")
	})

	for _, row := range []struct {
		name        string
		conclusions []string
	}{
		{"failed_frees", []string{"failure"}},
		{"cancelled_frees", []string{"cancelled"}},
		{"ended_without_pass_frees", []string{"neutral", "skipped"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, conclusion := range row.conclusions {
				t.Run(conclusion, func(t *testing.T) {
					t.Parallel()
					r := newHolderRig(t, holderOptions{})
					r.pass(false)
					start := r.requireHolds("A's ci-ok run queued", "ci-ok shows it", r.a)
					r.at(start, 30*time.Minute)
					r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", conclusion, holderActions)}})
					r.pass(false)
					r.requireFreed("Actions' ci-ok run of A concluded " + conclusion + " inside the limit")
				})
			}
		})
	}

	t.Run("unpinned_neutral_beside_pending_frees", func(t *testing.T) {
		t.Parallel()
		first := holderStart(completedRun("legacy", "neutral", holderOther))
		first.statuses = map[string]string{"legacy": "pending"}
		r := newHolderRig(t, holderOptions{unpinned: true, first: &first})
		r.pass(false)
		r.requireFreed("legacy, pinned to no App, neutral beside a pending legacy status")
	})

	t.Run("status_only_starts_limit", func(t *testing.T) {
		t.Parallel()
		first := holderRead{statuses: map[string]string{"legacy": "pending"}}
		r := newHolderRig(t, holderOptions{unpinned: true, first: &first})
		r.at(r.firstRead, 60*time.Minute)
		r.read(1, r.a, holderRead{runs: []holderRun{queuedRun("pr-title", holderActions), queuedRun("ci-ok", holderActions)}, statuses: first.statuses})
		r.at(r.firstRead, 61*time.Minute)
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions)}, statuses: first.statuses})
		r.pass(false)
		start := r.requireHolds("legacy's status pending after ci-ok and pr-title passed", "legacy shows it", r.a)
		if start.Before(r.firstRead.Add(-time.Second)) || start.After(r.firstRead.Add(time.Minute)) {
			t.Fatalf("the first required-check start is %s; want the status's read at %s, not a later read 60 minutes on", start, r.firstRead)
		}
		r.at(start, holderLimit+time.Second)
		r.pass(false)
		r.requireFreed("the first pass after 90 minutes from the status's read, 30 minutes after the runs' reads")
	})

	t.Run("pinned_other_app_failure", func(t *testing.T) {
		t.Parallel()
		first := holderStart(completedRun("ci-ok", "failure", holderOther))
		r := newHolderRig(t, holderOptions{first: &first})
		r.pass(false)
		r.requireHolds("another App's ci-ok failed while Actions' runs", "ci-ok shows it", r.a)
	})

	t.Run("before_merge_not_completed_holds", func(t *testing.T) {
		t.Parallel()
		first := holderStart(runningRun("go-checks", holderActions))
		r := newHolderRig(t, holderOptions{first: &first})
		r.readResultsInProduction()
		r.pass(false)
		r.requireHolds("c1 not_completed and ci-ok pending", "ci-ok shows it", r.a)
		if take := r.wouldTake(); take.Take || !take.Running || !slices.Equal(take.Checks, []string{"go-checks"}) || take.Unread != "" {
			t.Fatalf("WouldTake of #1 answers %+v; want it taken once its CI passes, c1 waiting for go-checks", take)
		}
	})

	t.Run("before_merge_only_holds", func(t *testing.T) {
		t.Parallel()
		first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions),
			runningRun("go-checks", holderActions)}}
		r := newHolderRig(t, holderOptions{first: &first})
		r.readResultsInProduction()
		r.pass(false)
		r.requireHolds("ci-ok and pr-title passed, c1 alone not_completed", "go-checks shows it, and a before_merge result of its issue waits for it", r.a)
	})

	t.Run("before_merge_failed_frees", func(t *testing.T) {
		t.Parallel()
		first := holderStart(runningRun("go-checks", holderActions))
		r := newHolderRig(t, holderOptions{first: &first})
		r.readResultsInProduction()
		r.pass(false)
		start := r.requireHolds("c1 not_completed and ci-ok pending", "ci-ok shows it", r.a)
		r.at(start, 30*time.Minute)
		r.read(1, r.a, holderStart(completedRun("go-checks", "failure", holderActions)))
		r.pass(false)
		r.requireFreed("c1 failed at A's head while ci-ok is pending")
		if take := r.wouldTake(); take.Take || take.Running || take.Unread != "" {
			t.Fatalf("WouldTake of #1 answers %+v; want it neither taken nor waiting for CI", take)
		}
	})

	t.Run("new_head_new_limit", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{})
		r.pass(false)
		start := r.requireHolds("A's ci-ok run queued", "ci-ok shows it", r.a)
		r.at(start, 80*time.Minute)
		merge := r.mergeMain(r.a)
		r.h.Push(1, merge)
		r.read(1, merge, holderStart())
		r.h.Approve(1, merge)
		r.a = merge
		r.at(start, 80*time.Minute)
		r.pass(false)
		restart := r.requireHolds("the merge of main at 80 minutes", "ci-ok shows it", merge)
		if restart.Before(start.Add(79 * time.Minute)) {
			t.Fatalf("the merge of main's first required-check start is %s, the old head's %s; want it at the new head's first read, 80 minutes on", restart, start)
		}
		r.at(start, 120*time.Minute)
		r.pass(false)
		r.requireHolds("120 minutes after the old head's start", "ci-ok shows it", merge)
	})

	t.Run("rerun_same_limit", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{})
		r.pass(false)
		start := r.requireHolds("A's ci-ok run queued", "ci-ok shows it", r.a)
		r.at(start, 30*time.Minute)
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "failure", holderActions)}})
		r.pass(false)
		r.requireFreed("ci-ok failed at 30 minutes")
		r.at(start, 60*time.Minute)
		rerun := queuedRun("ci-ok", holderActions)
		rerun.rerun = true
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), rerun}})
		r.pass(false)
		if again := r.requireHolds("ci-ok run again at 60 minutes", "ci-ok shows it", r.a); !again.Equal(start) {
			t.Fatalf("the run again at the same head moved the first required-check start from %s to %s", start, again)
		}
		r.at(start, holderLimit+time.Second)
		r.pass(false)
		r.requireFreed("the first pass after 90 minutes from the head's first start")
	})

	t.Run("not_taken", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{})
		r.pass(false)
		r.requireHolds("A's ci-ok run queued", "ci-ok shows it", r.a)
		e, s := r.last(t)
		i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
		admission := mergewindow.Admission{Number: 1, Head: r.a, Kind: mergewindow.NotJudged}
		if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 }); k >= 0 {
			admission = e.Admissions[k]
		}
		results := mergebot.IssueResults{Read: true}
		ready := mergebot.Ready(s.PullRequests[i], admission, results, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck)
		if ready.Ready || ready.Reason != mergebot.LeftOutCIOKNotPassed {
			t.Fatalf("the bot's readiness of #1, a running holder, is %+v; want it refused for ci-ok", ready)
		}
		group := mergebot.Build(mergebot.Input{Repo: mergewindowtest.Repo, ID: uuid.Must(uuid.NewV7()), Now: r.h.Clock.Now(), Mode: mergebot.ModeStage,
			Snapshot: s, Evaluation: e, Results: map[int]mergebot.IssueResults{1: results, 2: results}, Size: 4})
		if slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 1 }) {
			t.Fatalf("the bot's group %+v holds #1, a running holder", group)
		}
	})

	t.Run("in_flight_keeps_precedence", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{bInFlight: true})
		r.pass(false)
		if v, ok := r.verdict(t, 2); !ok || v.Kind == mergewindow.Held {
			t.Fatalf("#2, a member of a group in flight that is no longer ready, has the verdict %+v (judged %t); want it not held", v, ok)
		}
		r.requireHeld(t, "a member of a group in flight", 1, 2)
	})

	t.Run("lower_rank_holds_nothing", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{ranks: true})
		r.pass(false)
		r.requireFreed("A of lower rank than B")
	})

	t.Run("unapproved_holds_nothing", func(t *testing.T) {
		t.Parallel()
		r := newHolderRig(t, holderOptions{decision: "REVIEW_REQUIRED"})
		r.pass(false)
		r.requireFreed("A's review decision REVIEW_REQUIRED")
	})
}

// A check run that completed with no conclusion shows no CI that still runs (spec R12, "The
// facts"): beside ci-ok with no run, Actions' test-x86_64 (1) completed with none is no evidence
// for ci-ok, so A is no running holder and B is free. A run of it still in progress is evidence
// (no_run_yet_holds).
func TestMergeWindowRunningHolderTakesNoCompletedRunAsEvidence(t *testing.T) {
	t.Parallel()
	first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("test-x86_64 (1)", "", holderActions)}}
	r := newHolderRig(t, holderOptions{first: &first})
	r.pass(false)
	r.requireFreed("ci-ok with no run beside Actions' test-x86_64 (1) completed with no conclusion")
}

// The rules can take merge-bot from an App other than the bot's own (mergewindow.MergeBotApp):
// then it is a check the bot does not post, and A needs its run as any required check's. Its
// failure at A's head, while A's ci-ok is queued, makes A no running holder, so B is free. The
// control is merge-bot taken from the bot's own App, the bot's output: its failure leaves A a
// running holder of B.
func TestMergeWindowRunningHolderRequiresMergeBotOfAnotherApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		app  int64
		held bool
	}{
		{"merge-bot taken from GitHub Actions failed", holderActions, false},
		{"control: merge-bot taken from the bot's own App failed", mergewindow.MergeBotApp, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first := holderStart(completedRun(checknames.MergeBotCheck, "failure", row.app))
			r := newHolderRig(t, holderOptions{first: &first, mergeBot: row.app})
			r.pass(false)
			if row.held {
				r.requireHolds(row.name, "ci-ok shows it", r.a)
				return
			}
			r.requireFreed(row.name)
		})
	}
}

// A's issue is of a private project, and GitHub shows the check run at B's head to every reader
// of the repository: B's held line names go-checks, the check run c1 waits for, and nothing of A's
// issue, neither a block id of its Verification document nor that an issue's result waits, which
// would tell a reader A has an issue, as rankText does not (spec R12, "What it shows").
func TestMergeWindowRunningHolderNamesOnlyPublicChecksOfAPrivateProject(t *testing.T) {
	t.Parallel()
	first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions),
		runningRun("go-checks", holderActions)}}
	r := newHolderRig(t, holderOptions{first: &first})
	r.h.Exec(`update projects set visibility = 'private' where key = 'ACME'`)
	r.readResultsInProduction()
	r.pass(false)
	r.requireHolds("A's issue of a private project, c1 alone not_completed", "at its head: go-checks shows it. #1 holds as a running holder", r.a)
	run, _ := r.h.GitHub.LatestCheckRun(r.b)
	v, _ := r.verdict(t, 2)
	for _, text := range []string{run.Title, run.Summary, v.Line} {
		if strings.Contains(text, "check c1") || strings.Contains(text, "c1 waits") || strings.Contains(text, "of its issue") {
			t.Fatalf("the check run at #2's head names c1 or the issue of A, whose project is private:\n%s", text)
		}
	}
}

// A ci_repo that names A's own repository, in any case, scopes c1 to it as no ci_repo does: B's
// held line names go-checks, the check run c1 waits for (spec R12, "What it shows").
func TestMergeWindowRunningHolderNamesTheCheckOfAResultScopedToItsOwnRepository(t *testing.T) {
	t.Parallel()
	first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions),
		runningRun("go-checks", holderActions)}}
	r := newHolderRig(t, holderOptions{first: &first})
	r.readResultsInProductionOf(":::check{#c1 negative_control=\"A build whose server does not build.\" ci_repo=\"" + strings.ToUpper(mergewindowtest.Repo) +
		"\" ci_check=\"go-checks\"}\nThe server builds at the head.\n:::\n")
	r.pass(false)
	r.requireHolds("c1 of ci_repo "+strings.ToUpper(mergewindowtest.Repo)+" alone not_completed", "go-checks shows it, and a before_merge result of its issue waits for it", r.a)
}

// A run of merge-bot that the rules take from an App other than the bot's own is a run of a
// required check, so it starts a head's limit (spec R12, "The limit"; RequiredCheckStartedAt), at
// its first read; a run of the bot's own merge-bot, the bot's output, starts none. ci-ok, the head's
// other required check, has no run and no evidence there.
func TestRequiredCheckStartedCountsMergeBotOfAnotherApp(t *testing.T) {
	t.Parallel()
	required := []string{"ci-ok", checknames.MergeBotCheck}
	read := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		app     int64
		started bool
	}{
		{"a run of merge-bot from GitHub Actions, which the rules take it from", holderActions, true},
		{"control: a run of the bot's own merge-bot", mergewindow.MergeBotApp, false},
	} {
		runs := []mergewindow.CheckRun{{Name: checknames.MergeBotCheck, App: row.app, Conclusion: "failure", Failed: true}}
		apps := map[string][]int64{"ci-ok": {holderActions}, checknames.MergeBotCheck: {row.app}}
		start, started := mergewindow.RequiredCheckStartedAt(mergewindow.CheckReads{}.Add(runs, nil, read), required, apps)
		if started != row.started || started && !start.Equal(read) {
			t.Errorf("%s: RequiredCheckStartedAt = %s, %t; want %t, at the run's read %s", row.name, start, started, row.started, read)
		}
	}
}

// A head's first required-check start is the earliest first read of a fact that counts by the
// rules a pass reads, whatever was read before it or after (spec R12, "The limit"): a read of a
// check no rule requires starts nothing, and a later read of a required check's run keeps the
// earlier read of that check's status, or of a running run that shows its CI runs.
func TestRequiredCheckStartedAtIsTheEarliestReadThatCounts(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	reads := mergewindow.CheckReads{}.Add([]mergewindow.CheckRun{{Name: "lint", App: holderActions, Conclusion: "success"}}, nil, t0)
	reads = reads.Add(nil, []mergewindow.CommitStatus{{Context: "pr-title", State: "pending"}}, t0.Add(time.Minute))
	reads = reads.Add([]mergewindow.CheckRun{{Name: "pr-title", App: holderActions}, {Name: "go-checks", App: holderActions, Running: true}}, nil, t0.Add(2*time.Minute))
	reads = reads.Add([]mergewindow.CheckRun{{Name: "pr-title", App: holderActions, Conclusion: "success"}}, nil, t0.Add(3*time.Minute))
	for _, row := range []struct {
		name     string
		required []string
		apps     map[string][]int64
		want     time.Time
		started  bool
	}{
		{"pr-title unpinned: its status's read", []string{"pr-title"}, nil, t0.Add(time.Minute), true},
		{"pr-title pinned to GitHub Actions: its run's read, or the running go-checks", []string{"pr-title"}, map[string][]int64{"pr-title": {holderActions}}, t0.Add(2 * time.Minute), true},
		{"ci-ok unpinned, no run of it: the running go-checks shows its CI runs", []string{"ci-ok"}, nil, t0.Add(2 * time.Minute), true},
		{"ci-ok pinned to another App: nothing of that App was read", []string{"ci-ok"}, map[string][]int64{"ci-ok": {holderActions + 1}}, time.Time{}, false},
		{"control: only lint, which no rule requires, was read first", nil, nil, time.Time{}, false},
	} {
		if start, started := mergewindow.RequiredCheckStartedAt(reads, row.required, row.apps); started != row.started || !start.Equal(row.want) {
			t.Errorf("%s: RequiredCheckStartedAt = %s, %t; want %s, %t", row.name, start, started, row.want, row.started)
		}
	}
}

// A read whose transaction commits after a later read's keeps its own moment: merged in either
// order, each fact keeps its earlier read (CheckReads.Merge, the deep review's case of #12545).
func TestCheckReadsKeepTheEarlierReadInEitherOrder(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	early := mergewindow.CheckReads{}.Add([]mergewindow.CheckRun{{Name: "ci-ok", App: holderActions, Running: true}}, nil, t0)
	late := mergewindow.CheckReads{}.Add([]mergewindow.CheckRun{{Name: "ci-ok", App: holderActions, Conclusion: "success"}}, nil, t0.Add(10*time.Minute))
	for _, row := range []struct {
		name  string
		reads mergewindow.CheckReads
	}{
		{"the earlier read committed first", early.Merge(late)},
		{"the earlier read committed after the later one", late.Merge(early)},
	} {
		if start, started := mergewindow.RequiredCheckStartedAt(row.reads, []string{"ci-ok"}, map[string][]int64{"ci-ok": {holderActions}}); !started || !start.Equal(t0) {
			t.Errorf("%s: RequiredCheckStartedAt = %s, %t; want the earlier read %s", row.name, start, started, t0)
		}
	}
}

// The deep review's case (1) of #12545: a change of the rules moves no stored start (spec R12,
// "The limit": the head's first required-check start is stored with the head). The rules require
// ci-ok alone, from App X. A's first read at T holds X's queued ci-ok, so A holds B from T. An hour
// on, a read holds Y's queued ci-ok and a passed pr-title, and the rules then take ci-ok from Y. A
// still holds B, by the limit from T: the first pass after T+90m frees B, where a start judged
// again by the new rules, T+60m, would hold B until T+150m.
func TestARepinMovesNoRunningHolderLimit(t *testing.T) {
	t.Parallel()
	const appX, appY int64 = 1001, 1002
	first := holderRead{runs: []holderRun{queuedRun("ci-ok", appX)}}
	r := newHolderRig(t, holderOptions{first: &first, ciOKOnly: true, ciOKApp: appX})
	r.pass(false)
	r.requireHeld(t, "A's ci-ok of App X queued at T", 2, 1)
	r.at(r.firstRead, time.Hour)
	r.read(1, r.a, holderRead{runs: []holderRun{queuedRun("ci-ok", appX), queuedRun("ci-ok", appY), completedRun("pr-title", "success", holderActions)}})
	r.h.PinChecks(appY, "ci-ok")
	r.pass(false)
	r.requireHeld(t, "the rules take ci-ok from App Y at T+60m, whose run is queued", 2, 1)
	r.at(r.firstRead, holderLimit+time.Minute)
	r.pass(false)
	r.requireFreed("the first pass after T+90m, the limit from T")
}
