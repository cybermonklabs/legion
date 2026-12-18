package mergebot_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const stagingRepo = "acme/widgets"

func greenStagingJobs() []mergebot.RunJob {
	return []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"}, {Name: mergebot.PrivateNamesCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"}, {Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "success"}}
}

// everyRun scripts jobs for every run the rig's pushes can start (100, 200, … 3000), for a test
// that stages the same unit again and means the next staging's run, whatever its number.
func (g *stagingReads) everyRun(jobs []mergebot.RunJob) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for run := int64(100); run <= 3000; run += 100 {
		g.jobs[run] = jobs
	}
}
func redStagingJobs() []mergebot.RunJob {
	jobs := greenStagingJobs()
	jobs[0].Conclusion = "failure"
	jobs[2].Conclusion = "failure"
	jobs[0].Steps, jobs[0].FailedSteps = 1, 1
	jobs[2].Steps, jobs[2].FailedSteps, jobs[2].FailedInGroupsStep = 1, 1, true
	return jobs
}

// stagingReads stands in for GitHub's reads of a staging's push run. Each job carries the run's
// head, as GitHub answers it, unless keepHeads leaves a job's scripted head as written.
type stagingReads struct {
	mu        sync.Mutex
	builder   *stagingBuilder
	jobs      map[int64][]mergebot.RunJob
	failures  map[int64]mergebot.RunFailures
	executed  map[int64][]mergebot.ExecutedTarget
	started   map[int64]time.Time
	runs      []mergebot.StagingRun // a scripted run listing, answered whole instead of the pushes' runs
	noRuns    bool                  // the run listing shows no run
	keepHeads bool
	onJobs    func(int64)
	pull      map[int]mergebot.PullRequestState
	pullErr   error
}

func (g *stagingReads) RunJobs(_ context.Context, _ string, run int64) ([]mergebot.RunJob, error) {
	if g.onJobs != nil {
		g.onJobs(run)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.jobsOf(run), nil
}

// jobsOf is run's jobs as GitHub would list them, green by default; g.mu is held.
func (g *stagingReads) jobsOf(run int64) []mergebot.RunJob {
	jobs, ok := g.jobs[run]
	if !ok {
		return greenStagingJobs()
	}
	jobs = slices.Clone(jobs)
	for i := range jobs {
		if jobs[i].HeadSHA == "" && !g.keepHeads {
			jobs[i].HeadSHA = "sha"
		}
	}
	return jobs
}

// runState is how GitHub ends run from its jobs: in progress while any job is, failed when any
// failed, cancelled when any was cancelled and none failed, else successful.
func (g *stagingReads) runState(run int64) (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	conclusion := "success"
	for _, job := range g.jobsOf(run) {
		if job.Status != "completed" {
			return false, ""
		}
		switch cievidence.Conclusion(job.Conclusion).Class() {
		case cievidence.ClassFail:
			conclusion = "failure"
		case cievidence.ClassCancelled:
			if conclusion != "failure" {
				conclusion = "cancelled"
			}
		}
	}
	return true, conclusion
}

// EventRuns is GitHub's listing of ci.yaml's push runs at the staged commit: the nth push the
// worker sent started run n*100 on its branch (stagingPushRuns). A test that scripts runs sets
// which exist and whether each ended; a run it marks completed without a conclusion ends as
// GitHub ends it from its jobs.
func (g *stagingReads) EventRuns(_ context.Context, _, _, event string) ([]mergebot.StagingRun, error) {
	if event != mergebot.StagingRunEvent {
		return nil, fmt.Errorf("listed %s runs", event)
	}
	g.mu.Lock()
	hidden, scripted := g.noRuns, slices.Clone(g.runs)
	g.mu.Unlock()
	if hidden {
		return nil, nil
	}
	if scripted != nil {
		for i, run := range scripted {
			if run.Completed && run.Conclusion == "" {
				_, scripted[i].Conclusion = g.runState(run.ID)
			}
		}
		return scripted, nil
	}
	g.builder.mu.Lock()
	push := g.builder.runs
	calls := slices.Clone(push.calls)
	g.builder.mu.Unlock()
	var runs []mergebot.StagingRun
	for i, call := range calls {
		if push.foreign {
			runs = append(runs, foreignPushRun)
		}
		run := mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: int64(i+1) * 100, Attempt: 1}, Branch: call.ref}
		switch conclusion, ok := push.ended[run.ID]; {
		case ok:
			run.Completed, run.Conclusion = true, conclusion
		case push.completed || push.conclusion != "":
			run.Completed, run.Conclusion = push.completed, push.conclusion
		default:
			run.Completed, run.Conclusion = g.runState(run.ID)
		}
		runs = append(runs, run)
	}
	return runs, nil
}
func (g *stagingReads) FailedTargets(_ context.Context, _ string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	if run.Attempt != 1 {
		return mergebot.RunFailures{}, errors.New("read another attempt")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failures[run.ID], nil
}
func (g *stagingReads) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	p := fmt.Sprintf("other/%d.go", n)
	if n == 2 {
		p = "pkg/x.go"
	}
	return mergebot.MemberChange{Number: n, Files: []string{p}}, nil
}
func (g *stagingReads) ExecutedTargets(_ context.Context, _ string, run int64) ([]mergebot.ExecutedTarget, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.executed[run], nil
}
func (g *stagingReads) AttemptStarted(_ context.Context, _ string, run int64, attempt int) (time.Time, error) {
	if attempt != 1 {
		return time.Time{}, errors.New("not attempt 1")
	}
	if at, ok := g.started[run]; ok {
		return at, nil
	}
	return time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC), nil
}
func (g *stagingReads) PullRequest(_ context.Context, _ string, n int) (mergebot.PullRequestState, error) {
	return g.pull[n], g.pullErr
}

type stagingBuilder struct {
	mu            sync.Mutex
	sent          []conflicts.StageRequest
	calls         int
	deleted       []string
	conflict      *conflicts.StageConflict
	changed       bool
	stopAfterSend bool
	runs          *stagingPushRuns // GitHub's push trigger: each push sent starts a run
}

func (g *stagingBuilder) Stage(_ context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	commits := make([]string, len(req.Members))
	for i := range commits {
		commits[i] = "sha"
	}
	out := conflicts.StageAnswer{SHA: "sha", Tree: "tree", Commits: commits, Conflict: g.conflict}
	if req.Push {
		if req.ExpectSHA != "sha" {
			return out, errors.New("pushing another SHA")
		}
		if g.changed {
			out.Changed = true
			return out, nil
		}
		g.sent = append(g.sent, req)
		if g.runs != nil {
			g.runs.calls = append(g.runs.calls, stagingPush{req.Repo, req.Ref, req.Base})
		}
		out.Pushed = true
		if g.stopAfterSend {
			g.stopAfterSend = false
			return out, errStagingStop
		}
	}
	return out, nil
}
func (g *stagingBuilder) DeleteStagingRefs(_ context.Context, req conflicts.DeleteRefsRequest) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deleted = append(g.deleted, req.Refs...)
	return nil
}

// stagingTokens answers every mint and grant read with err, the Workflows write mint and the
// Workflows write of a grant read with workflowsErr where that is set, and a grant read that asks
// for Actions write with actionsErr. It counts the Workflows write tokens it mints.
type stagingTokens struct {
	err, workflowsErr, actionsErr error
	workflowsMints                int
}

func (g *stagingTokens) ContentsWriteToken(context.Context, string) (string, error) {
	return "test-token", g.err
}
func (g *stagingTokens) WorkflowsWriteToken(context.Context, string) (string, error) {
	if g.workflowsErr != nil {
		return "", g.workflowsErr
	}
	g.workflowsMints++
	return "test-workflows-token", g.err
}
func (g *stagingTokens) FetchToken(context.Context, string) (string, error) {
	return "test-read-token", g.err
}

// StagingGranted answers as the mints of writes would refuse: workflowsErr for Workflows write,
// actionsErr for Actions write, else err.
func (g *stagingTokens) StagingGranted(_ context.Context, _ string, writes ...string) error {
	if g.workflowsErr != nil && slices.Contains(writes, "workflows") {
		return g.workflowsErr
	}
	if g.actionsErr != nil && slices.Contains(writes, "actions") {
		return g.actionsErr
	}
	return g.err
}

type stagingTeller struct{ pool *store.Pool }

func (g stagingTeller) Tell(ctx context.Context, l mergebot.StagingLeft) (bool, error) {
	tag, err := g.pool.Exec(ctx, `insert into merge_bot_tells(repo,number,head,staging,comment_id) values($1,$2,$3,$4,'comment') on conflict do nothing`, l.Repo, l.Number, l.Head, l.Staging)
	return tag.RowsAffected() == 1, err
}

type stagingRig struct {
	b         *mergebot.Bot
	s         *mergebotstore.Store
	p         *store.Pool
	g         *stagingReads
	d         *stagingPushRuns
	builder   *stagingBuilder
	tokens    *stagingTokens
	group     mergebot.Group
	logs      bytes.Buffer
	readiness mergebot.Input
}

func newStagingRig(t *testing.T) *stagingRig {
	t.Helper()
	p := storetest.Open(t).Pool
	s := mergebotstore.New(p)
	builder := &stagingBuilder{}
	g := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{}, failures: map[int64]mergebot.RunFailures{}, executed: map[int64][]mergebot.ExecutedTarget{}, started: map[int64]time.Time{}, pull: map[int]mergebot.PullRequestState{}}
	tokens := &stagingTokens{}
	d := &stagingPushRuns{}
	builder.runs = d
	r := &stagingRig{s: s, p: p, g: g, d: d, builder: builder, tokens: tokens}
	r.b = &mergebot.Bot{Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}, GateAbsentAllow: true, Store: s, Stagings: s, StagingGitHub: g, Builder: builder, Tokens: tokens, Teller: stagingTeller{p}}
	r.b.Log = slog.New(slog.NewTextHandler(&r.logs, nil))
	r.group = mergebot.Group{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Size: 4, Mode: mergebot.ModeStage, Members: []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}}
	r.readiness.Snapshot = mergewindow.Snapshot{Repo: stagingRepo, DefaultBranch: botBranch, BaseSHA: r.group.BaseSHA, RequiredChecks: botRequired}
	r.recordGroup(t)
	return r
}
func (r *stagingRig) recordGroup(t *testing.T) {
	t.Helper()
	if r.readiness.Evaluation.InputFingerprint == "" {
		r.readiness.Evaluation.InputFingerprint = "staging-fixture-input"
	}
	if _, err := r.p.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2) on conflict(repo) do update set completed=excluded.completed,pending=''`, stagingRepo, r.readiness.Evaluation.InputFingerprint); err != nil {
		t.Fatal(err)
	}
	r.readiness.Snapshot.BaseSHA = r.group.BaseSHA
	for _, m := range r.group.Members {
		if slices.ContainsFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == m.Number }) {
			continue
		}
		// A newly declared ready group needs its full window facts too. Existing
		// facts remain caller-controlled for lapse and unreadable-fact cases.
		pr := readyPull(m.Number, 1)
		pr.Head, pr.FactsHead, pr.ChecksHead = m.Head, m.Head, m.Head
		pr.Approvals[0].Commit = m.Head
		pr.Rank.HasIssue = false
		r.readiness.Snapshot.PullRequests = append(r.readiness.Snapshot.PullRequests, pr)
		r.readiness.Evaluation.Admissions = append(r.readiness.Evaluation.Admissions, mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free})
	}
	r.group.ID = uuid.Must(uuid.NewV7())
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r.group.PassAt = now
	r.group.Judgement = storetest.Judgement(t, r.p, now)
	if ok, err := r.s.RecordGroup(t.Context(), r.group); err != nil || !ok {
		t.Fatalf("record group = %v %v", ok, err)
	}
}
func (r *stagingRig) step(t *testing.T) {
	t.Helper()
	r.readiness.Evaluation.Judgement = r.group.Judgement
	r.readiness.Evaluation.PassAt = r.group.PassAt
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
}
func (r *stagingRig) all(t *testing.T) []mergebot.Staging {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	all, err := r.s.DayStagings(t.Context(), stagingRepo, now)
	if err != nil {
		t.Fatal(err)
	}
	return all
}
func (r *stagingRig) first(t *testing.T) mergebot.Staging {
	t.Helper()
	all := r.all(t)
	if len(all) == 0 {
		t.Fatal("no staging was recorded")
	}
	return all[0]
}

func TestPassedLandStagingRemainsInFlightUntilLandingEnds(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.step(t)
	staging := r.first(t)
	if staging.Verdict != mergebot.StagingPassed || !staging.EndedAt.IsZero() {
		t.Fatalf("passing land staging = %+v, want a passed in-flight staging", staging)
	}
	active, _, found, err := r.s.InFlightStaging(t.Context(), stagingRepo)
	if err != nil || !found || active.ID != staging.ID {
		t.Fatalf("in-flight staging = %+v, %t, %v", active, found, err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("started another staging before landing finished: %+v", all)
	}
}

func TestMergeBotStagingTakesOnlyTheRunOnItsOwnRef(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	r.g.noRuns = false
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 999, Attempt: 1}, Branch: "scratch/x"}, {GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1}, Branch: s.Pushes[0].Ref}}
	r.step(t)
	if got := r.first(t); got.Pushes[0].Run != 100 {
		t.Fatalf("wrong run %+v", got)
	}
}
func TestMergeBotStagingIgnoresAReRunAttempt(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	r.g.noRuns = false
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 2, Completed: true, Conclusion: "success"}, Branch: s.Pushes[0].Ref}}
	r.g.jobs[100] = redStagingJobs()
	r.step(t)
	if got := r.first(t); got.Verdict == mergebot.StagingPassed {
		t.Fatal("rerun changed verdict")
	}
	if r.first(t).Pushes[0].Run != 100 {
		t.Fatal("original run identity lost")
	}
}
func TestMergeBotStagingAGreenRunEndsPassed(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed {
		t.Fatalf("verdict = %+v; logs %s", got, r.logs.String())
	}
}
func TestMergeBotStagingACancelledJobIsNoPass(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	if r.first(t).Verdict == mergebot.StagingPassed {
		t.Fatal("cancelled work passed")
	}
}
func TestMergeBotStagingStagesNoSameContentsTwice(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	for range 3 {
		r.step(t)
	}
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("same contents staged %d times", len(all))
	}
}
func TestMergeBotStagingSplitsKeepAStackedChainWhole(t *testing.T) {
	t.Parallel()
	for _, single := range []bool{false, true} {
		t.Run(fmt.Sprint(single), func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members[1].Lower = 1
			if single {
				r.group.Members = r.group.Members[:2]
			}
			r.recordGroup(t)
			r.g.jobs[100] = redStagingJobs()
			r.step(t)
			got := r.first(t)
			if single {
				if got.Verdict != mergebot.StagingUnknown {
					t.Fatalf("single chain verdict %+v", got)
				}
				var n int
				if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left`).Scan(&n); err != nil || n != 0 {
					t.Fatalf("single chain left %d %v", n, err)
				}
			} else if !reflect.DeepEqual(got.Halves, [][]int{{1, 2}, {3, 4}}) {
				t.Fatalf("halves = %v", got.Halves)
			}
		})
	}
}
func TestMergeBotStagingAnExcludedHeadStaysOutUntilItsHeadChanges(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.builder.conflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}}
	r.step(t)
	r.builder.conflict = nil
	r.step(t)
	old := r.all(t)
	if len(old) != 2 || slices.ContainsFunc(old[1].Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
		t.Fatalf("excluded old head was staged again: %+v", old)
	}
	r.group.Members[1].Head = "head-2-new"
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 3 || !slices.ContainsFunc(all[2].Members, func(m mergebot.Member) bool { return m.Number == 2 && m.Head == "head-2-new" }) {
		t.Fatalf("new head not staged %+v", all)
	}
}
func TestMergeBotStagingAConflictLeavesTheConflictingMember(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.builder.conflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}}
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingConflict {
		t.Fatal(r.first(t))
	}
	var n int
	var reason, test string
	if err := r.p.QueryRow(t.Context(), `select number,reason,test from merge_bot_staging_left`).Scan(&n, &reason, &test); err != nil || n != 2 || reason != mergebot.LeftConflict || test != "pkg/x.go" {
		t.Fatalf("conflict left %d %q %q %v", n, reason, test, err)
	}
}
func TestMergeBotStagingARefusedTokenPushesNothing(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.tokens.err = githubapp.ErrNoContentsWrite
	r.step(t)
	if len(r.all(t)) != 0 || r.builder.calls != 0 || !bytes.Contains(r.logs.Bytes(), []byte("Contents: write")) {
		t.Fatalf("refusal made writes or no permission log: %s", r.logs.String())
	}
}

// The bot's App needs Workflows write in stage mode: a staging whose member's file list cannot show
// that it changes no workflow pushes only with it. An App without it starts no staging, and says
// why, rather than start one that stalls.
func TestMergeBotStagingAnAppWithoutWorkflowsWriteStartsNothing(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.tokens.workflowsErr = githubapp.ErrNoWorkflowsWrite
	r.step(t)
	if len(r.all(t)) != 0 || r.builder.calls != 0 || !bytes.Contains(r.logs.Bytes(), []byte("staging needs Workflows: write")) {
		t.Fatalf("an App without Workflows write started a staging or logged no permission: %s", r.logs.String())
	}
}

// The bot starts no workflow run: the push's own run is its CI. So an App that holds Contents and
// Workflows write, and Actions read alone, starts a staging; a start check that asked for Actions
// write would refuse every such App.
func TestMergeBotStagingStartsWithoutActionsWrite(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.tokens.actionsErr = githubapp.ErrNoActionsWrite
	r.step(t)
	if len(r.all(t)) != 1 {
		t.Fatalf("an App without Actions write made %d stagings, want one: %s", len(r.all(t)), r.logs.String())
	}
}

// The start check proves the grant without minting: a step that starts a staging whose members
// change no workflow mints no Workflows write token, so no unused one-hour credential is made.
func TestMergeBotStagingStartMintsNoToken(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.step(t)
	if len(r.all(t)) != 1 || r.tokens.workflowsMints != 0 {
		t.Fatalf("the start step made %d stagings and minted %d Workflows write tokens; want one staging and none", len(r.all(t)), r.tokens.workflowsMints)
	}
}
func TestMergeBotStagingGraceUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Now = func() time.Time { t.Fatal("staging read Bot.Now"); return time.Time{} }
	r.g.noRuns = true
	r.step(t)
	a := r.first(t)
	if len(a.Pushes) != 1 || len(a.Cancels) != 0 {
		t.Fatalf("cancelled before database grace %+v", a)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	a = r.first(t)
	if a.Cancels["start"] != 1 || len(a.Pushes) != 2 {
		t.Fatalf("database grace did not cancel %+v", a)
	}
}
func TestMergeBotStagingARunStaysInFlightAcrossTenSteps(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	for range 10 {
		r.step(t)
	}
	if all := r.all(t); len(all) != 1 || all[0].Verdict != "" {
		t.Fatalf("running staging replaced %+v", all)
	}
}

var errStagingStop = errors.New("stop at boundary")

func TestMergeBotStagingGroupEqualityIncludesLower(t *testing.T) {
	t.Parallel()
	a := mergebot.Group{Members: []mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}}}
	b := a
	b.Members = slices.Clone(a.Members)
	b.Members[1].Lower = 1
	if mergebot.SameGroup(a, b) {
		t.Fatal("groups with different lower layers compare equal")
	}
}

type refusingStagingChanges struct{ *stagingReads }

func (g refusingStagingChanges) Changes(context.Context, string, int, string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{}, errors.New("changes unavailable")
}
func TestMergeBotStagingAnUnreadableChangeCannotDelayAnUnexplainedRun(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = redStagingJobs()
	r.b.StagingGitHub = refusingStagingChanges{r.g}
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingSplits {
		t.Fatalf("unexplained run waited for irrelevant changes: %+v; %s", s, r.logs.String())
	}
}
