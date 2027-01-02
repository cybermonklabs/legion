package mergebot_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const stagingRepo = "acme/widgets"
const stagingTestLeg = "test-arm64 (1)"

func greenStagingJobs() []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: stagingTestLeg, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
	}
}

func (g *stagingReads) everyRun(jobs []mergebot.RunJob) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for run := int64(100); run <= 3000; run += 100 {
		g.jobs[run] = jobs
	}
}
func redStagingJobs() []mergebot.RunJob {
	jobs := greenStagingJobs()
	for i := range jobs {
		job := &jobs[i]
		job.Conclusion, job.Steps, job.FailedSteps = "failure", 1, 1
		job.FailedInGroupsStep = job.Name == stagingTestLeg
	}
	return jobs
}

type stagingReads struct {
	mu              sync.Mutex
	builder         *stagingBuilder
	jobs            map[int64][]mergebot.RunJob
	failures        map[int64]mergebot.RunFailures
	runs            []mergebot.StagingRun
	noRuns          bool
	keepHeads       bool
	onJobs          func(int64)
	pull            map[int]mergebot.PullRequestState
	pullErr         error
	pullErrs        map[int]error
	attemptFailures map[int]map[int64]mergebot.RunFailures
}

func (g *stagingReads) RunJobs(_ context.Context, _ string, run int64) ([]mergebot.RunJob, error) {
	if g.onJobs != nil {
		g.onJobs(run)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.jobsOf(run), nil
}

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
func (g *stagingReads) EventRuns(_ context.Context, _, _, event, _ string) ([]mergebot.StagingRun, error) {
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

func (g *stagingReads) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	runs, err := g.EventRuns(ctx, repo, sha, event, "")
	return slices.DeleteFunc(runs, func(listed mergebot.StagingRun) bool { return listed.ID != run }), err
}
func (g *stagingReads) FailedTargets(_ context.Context, _ string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if run.Attempt != 1 {
		if failures, ok := g.attemptFailures[run.Attempt][run.ID]; ok {
			return failures, nil
		}
		return mergebot.RunFailures{}, errors.New("read another attempt")
	}
	return g.failures[run.ID], nil
}
func (g *stagingReads) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	p := fmt.Sprintf("other/%d.go", n)
	if n == 2 {
		p = "pkg/x.go"
	}
	return mergebot.MemberChange{Number: n, Files: []string{p}}, nil
}
func (g *stagingReads) PullRequest(_ context.Context, _ string, n int) (mergebot.PullRequestState, error) {
	if err := g.pullErrs[n]; err != nil {
		return mergebot.PullRequestState{}, err
	}
	return g.pull[n], g.pullErr
}

type stagingBuilder struct {
	mu            sync.Mutex
	sent          []conflicts.StageRequest // every push the bot sent, as it sent it, whether the builder took it or not
	calls         int
	deleted       []string
	conflict      *conflicts.StageConflict
	changed       bool
	stopAfterSend bool
	memberCommits bool             // each member gets a commit member-commit-<n>, the last the staging's; else the last is "sha"
	runs          *stagingPushRuns // GitHub's push trigger: each push sent starts a run
	changeTree    string
	changeOn      func(base string) string
	changeFails   int
	landConflict  *conflicts.StageConflict
	last          conflicts.StageRequest
}

func (g *stagingBuilder) Stage(_ context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	g.last = req
	commits := make([]string, len(req.Members))
	for i := range commits {
		commits[i] = "sha"
		if i < len(commits)-1 {
			commits[i] = fmt.Sprintf("sha-%d", req.Members[i].Number)
		}
		if g.memberCommits {
			commits[i] = fmt.Sprintf("member-commit-%d", i+1)
		}
	}
	out := conflicts.StageAnswer{SHA: "sha", Tree: "tree", Commits: commits, Conflict: g.conflict}
	if g.memberCommits && len(commits) > 0 {
		out.SHA = commits[len(commits)-1]
	}
	if c := g.landConflict; c != nil && !req.Push && slices.ContainsFunc(req.Members, func(m conflicts.StageMember) bool { return m.Number == c.Number }) {
		return conflicts.StageAnswer{Conflict: c}, nil
	}
	if !req.Push && len(req.Members) == 1 && req.Members[0].Number == g.changeFails {
		return conflicts.StageAnswer{}, fmt.Errorf("git cannot build #%d", g.changeFails)
	}
	if !req.Push && g.changeOn != nil {
		if tree := cmp.Or(g.changeTree, g.changeOn(req.Base)); tree != "" {
			out.Tree = tree
		}
	}
	if req.Push {
		g.sent = append(g.sent, req)
		if req.ExpectSHA != out.SHA {
			return out, errors.New("pushing another SHA")
		}
		if g.changed {
			out.Changed = true
			return out, nil
		}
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

type stagingTokens struct {
	onAccess func()
	err      error
}

func (g *stagingTokens) StagingAccess(context.Context, string, bool) (mergebot.StagingAccess, error) {
	if g.onAccess != nil {
		g.onAccess()
	}
	return mergebot.StagingAccess{Token: "test-token"}, g.err
}

type stagingTeller struct {
	pool *store.Pool
	told *[]mergebot.MergeNotice
}

func (g stagingTeller) Tell(ctx context.Context, l mergebot.StagingLeft) (bool, error) {
	tag, err := g.pool.Exec(ctx, `insert into merge_bot_tells(repo,number,head,staging,comment_id) values($1,$2,$3,$4,'comment') on conflict do nothing`, l.Repo, l.Number, l.Head, l.Staging)
	return tag.RowsAffected() == 1, err
}

func (g stagingTeller) TellMerge(ctx context.Context, n mergebot.MergeNotice) (bool, error) {
	tag, err := g.pool.Exec(ctx, `update merge_bot_merges set untold_layers=array_remove(untold_layers,$2::bigint) where id=$1`, n.Merge, n.Number)
	if err == nil && g.told != nil {
		*g.told = append(*g.told, n)
	}
	return tag.RowsAffected() == 1, err
}

type stagingRig struct {
	told      []mergebot.MergeNotice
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
	// finish publishes the build service's result for a staging the rig's build tester sent;
	// passedLanding sets it.
	finish func(mergebot.Staging, *mergebot.FailedTargetsFile)
}

func newStagingRig(t *testing.T) *stagingRig {
	t.Helper()
	p := storetest.Open(t).Pool
	s := mergebotstore.New(p)
	builder := &stagingBuilder{}
	g := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{}, failures: map[int64]mergebot.RunFailures{}, pull: map[int]mergebot.PullRequestState{}}
	tokens := &stagingTokens{}
	d := &stagingPushRuns{}
	builder.runs = d
	r := &stagingRig{s: s, p: p, g: g, d: d, builder: builder, tokens: tokens}
	r.b = &mergebot.Bot{Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}, Store: s, Stagings: s, StagingGitHub: g, Builder: builder, Tokens: tokens, Teller: stagingTeller{p, &r.told},
		Rules: judgedRules{r}}
	r.b.Log = slog.New(slog.NewTextHandler(&r.logs, nil))
	mergebot.SweptForTest(r.b, stagingRepo)
	r.group = mergebot.Group{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Size: 4, Mode: mergebot.ModeStage, Members: []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}}
	stamp := time.Now().UTC()
	r.readiness.Snapshot = mergewindow.Snapshot{Repo: stagingRepo, DefaultBranch: botBranch, BaseSHA: r.group.BaseSHA, RequiredChecks: botRequired, Rules: cutOverRules(), GitHubReadinessCompleteAt: &stamp}
	r.recordGroup(t)
	return r
}
func (r *stagingRig) recordGroup(t *testing.T) {
	t.Helper()
	if ok, err := r.s.RecordGroup(t.Context(), r.nextGroup(t)); err != nil || !ok {
		t.Fatalf("record group = %v %v", ok, err)
	}
}

func (r *stagingRig) nextGroup(t *testing.T) mergebot.Group {
	t.Helper()
	if r.readiness.Evaluation.InputFingerprint == "" {
		r.readiness.Evaluation.InputFingerprint = "staging-fixture-input"
	}
	repo := r.group.Repo
	if _, err := r.p.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2) on conflict(repo) do update set completed=excluded.completed,pending=''`, repo, r.readiness.Evaluation.InputFingerprint); err != nil {
		t.Fatal(err)
	}
	s := &r.readiness.Snapshot
	baseMoved := s.BaseSHA != r.group.BaseSHA
	s.Repo, s.BaseSHA = repo, r.group.BaseSHA
	for _, m := range r.group.Members {
		i := slices.IndexFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == m.Number })
		if i >= 0 {
			pr := &s.PullRequests[i]
			if pr.Head == m.Head {
				if o := pr.GitHubReadiness; baseMoved && o != nil && pr.BaseRef == s.DefaultBranch {
					o.Base = s.BaseSHA
					mergewindowtest.SetGitClean(pr, s.BaseSHA)
				}
				continue
			}
		}
		pr := readyPull(m.Number, 1)
		pr.Head = m.Head
		pr.Rank.HasIssue = false
		setStagingGitHubInputs(&pr, s.BaseSHA)
		a := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
		if i >= 0 {
			s.PullRequests[i] = pr
			for j := range r.readiness.Evaluation.Admissions {
				if r.readiness.Evaluation.Admissions[j].Number == m.Number {
					r.readiness.Evaluation.Admissions[j] = a
					break
				}
			}
		} else {
			s.PullRequests = append(s.PullRequests, pr)
			r.readiness.Evaluation.Admissions = append(r.readiness.Evaluation.Admissions, a)
		}
	}
	r.group.ID = uuid.Must(uuid.NewV7())
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r.group.PassAt = now
	r.group.Judgement = storetest.Judgement(t, r.p, now)
	r.recordWindowRow(t, repo, *s)
	r.recordWindowDecision(t, repo, r.readiness.Evaluation.InputFingerprint, now, r.group.Judgement)
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = r.group.Judgement, now
	return r.group
}

func (r *stagingRig) recordWindowRow(t *testing.T, repo string, s mergewindow.Snapshot) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha`, repo, s.DefaultBranch, s.BaseSHA); err != nil {
		t.Fatal(err)
	}
}

func (r *stagingRig) recordWindowDecision(t *testing.T, repo, input string, now time.Time, judgement int64) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `insert into merge_window_decision_inputs (repo,input,decided_at,judgement) values ($1,$2,$3,$4)
		on conflict (repo) do update set input=excluded.input, decided_at=excluded.decided_at, judgement=excluded.judgement`,
		repo, input, now, judgement); err != nil {
		t.Fatal(err)
	}
}
func (r *stagingRig) judgeWindow(t *testing.T) {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r.readiness.Evaluation.InputFingerprint = "staging-fixture-input"
	r.readiness.Evaluation.Judgement = storetest.Judgement(t, r.p, now)
	r.readiness.Evaluation.PassAt = now
	r.readiness.Snapshot.GitHubReadinessCompleteAt = &now
	r.recordWindowRow(t, stagingRepo, r.readiness.Snapshot)
	r.recordWindowDecision(t, stagingRepo, r.readiness.Evaluation.InputFingerprint, now, r.readiness.Evaluation.Judgement)
}
func (r *stagingRig) step(t *testing.T) {
	t.Helper()
	// The window's pass records the group in the bot's mode (Bot.recordGroup), and stage and land
	// start a staging only from a group of their own mode.
	if mode := r.b.Modes.Of(r.group.Repo); (mode == mergebot.ModeStage || mode == mergebot.ModeLand) && r.group.Mode != mode {
		r.group.Mode = mode
		r.recordGroup(t)
	}
	r.evaluate(t, r.b)
	mergebot.StagingStepForTest(t.Context(), r.b, r.group.Repo)
}

func (r *stagingRig) later(d time.Duration) {
	r.b.Now = func() time.Time { return time.Now().UTC().Add(d) }
}

func (r *stagingRig) evaluate(t *testing.T, b *mergebot.Bot) {
	t.Helper()
	if b.Writes != nil {
		for _, p := range r.readiness.Snapshot.PullRequests {
			issue := ""
			if p.Rank.HasIssue {
				issue = p.Rank.IssueKey
			}
			if _, err := r.p.Exec(t.Context(), `with head as (
				insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,url,checked_at)
				values ($1,$2::int,$3,$4,$5,'open','https://github.com/' || $1 || '/pull/' || $2::text,now())
				on conflict (repo,number) do update set head_sha=excluded.head_sha,
					head_ref=excluded.head_ref, base_ref=excluded.base_ref, checked_at=coalesce(pull_request_heads.checked_at, excluded.checked_at)
				returning repo,number,head_sha,event_at
			) insert into merge_bot_pull_request_claims as c (repo,number,head_sha,updated_at,body_issue_key,head_in_repo)
				select repo,number,head_sha,event_at,$6,true from head
				on conflict (repo,number) do update set head_sha=excluded.head_sha,
					updated_at=excluded.updated_at,body_issue_key=excluded.body_issue_key
				where c.head_sha is distinct from excluded.head_sha or c.body_issue_key is distinct from excluded.body_issue_key`,
				r.group.Repo, p.Number, p.Head, p.StoredHeadRef, p.BaseRef, issue); err != nil {
				t.Fatal(err)
			}
			if _, err := r.p.Exec(t.Context(), `insert into pull_request_window_facts (repo,number,head_sha,github_readiness)
				values ($1,$2,$3,$4) on conflict (repo,number) do update set
					head_sha=excluded.head_sha, github_readiness=excluded.github_readiness`,
				r.group.Repo, p.Number, p.Head, p.GitHubReadiness); err != nil {
				t.Fatal(err)
			}
		}
	}
	mergebot.StagingEvaluationForTest(b, r.group.Repo, r.readiness.Snapshot, r.readiness.Evaluation)
}

func (r *stagingRig) freezeReadinessClock() {
	at := botPassAt
	r.b.Now = func() time.Time { return at }
	r.readiness.Snapshot.GitHubReadinessCompleteAt = &at
}

func setStagingGitHubInputs(pr *mergewindow.PullRequest, base string) {
	mergewindowtest.SetGitHubInputs(pr, base)
	o := pr.GitHubReadiness
	for i, name := range []string{"pr-title", "legion-verdict"} {
		o.Rules.Required = append(o.Rules.Required, name)
		o.Rules.Checks.CheckApps[name] = []int64{actionsApp}
		o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
			Name: name, Run: int64(i) + 2, App: actionsApp, State: "COMPLETED", Conclusion: "SUCCESS",
		})
	}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: "check-metadata", Run: 4, App: actionsApp, State: "COMPLETED", Conclusion: "SUCCESS",
	})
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

func TestMergeBotWaitsForAStagedMembersUnreadDraftState(t *testing.T) {
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			const repo = mergewindowtest.Repo
			w := newBotWindow(t, mode)
			h, bot := w.h, w.bot
			base := h.Origin.SHA("main")
			members := []mergebot.Member{{Number: 1, Head: w.head}}
			builder := &stagingBuilder{runs: &stagingPushRuns{}}
			jobs := greenStagingJobs()
			jobs[0].Status, jobs[0].Conclusion = "in_progress", ""
			reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: jobs}, pull: map[int]mergebot.PullRequestState{}}
			var testerReads int
			reads.onJobs = func(int64) { testerReads++ }
			bot.Builder, bot.Tokens, bot.StagingGitHub, bot.Stagings = builder, &stagingTokens{}, reads, w.store
			h.Evaluator.Bot = mergebot.View{Bot: bot, Store: w.store}
			load := h.Evaluator.Load
			h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				s, err := load(ctx, repo, now)
				s.Producer = mergebot.CheckProducer()
				s.Producer.DispatchApp = mergewindowtest.DispatchApp
				s.Admission, s.BotRoute = mergewindow.RequireHeadCIOK, true
				return s, err
			}
			forward := h.Evaluator.OnEvaluation
			var admitted mergewindow.Admission
			var state mergewindow.PullRequest
			h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				state = mergewindow.PullRequest{}
				for _, p := range s.PullRequests {
					if p.Number == 1 && p.Head == w.head {
						state = p
					}
				}
				for _, a := range e.Admissions {
					if a.Number == 1 && a.Head == w.head && a.Kind == mergewindow.Free {
						admitted = a
					}
				}
				if mode == mergebot.ModeStage && state.Draft && slices.Contains(state.Unread, mergewindow.UnreadState) &&
					!slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 }) {
					if admitted.Number == 0 {
						t.Fatal("control: the real window did not previously offer #1 for staging")
					}
					e.Admissions = append(slices.Clone(e.Admissions), admitted)
				}
				forward(ctx, repo, s, e)
			}

			tester := mergebot.TesterGitHub
			var g *landingGitHub
			var finish func(mergebot.Staging, *mergebot.FailedTargetsFile)
			if mode == mergebot.ModeLand {
				tester = mergebot.TesterBuild
				h.PinChecks(mergewindow.MergeBotApp, checknames.MergeBotCheck)
				h.RequireChecks("ci-ok", checknames.MergeBotCheck)
				h.Reconcile()
				g = wireLandingGitHub(&stagingRig{b: bot, p: h.Store.Pool, g: reads, builder: builder, group: mergebot.Group{Members: members}})
				g.commits[base] = g.commits[g.main]
				g.main = base
				bot.BuildTester, finish = mergebot.NewBuildLandingRigForTest(t, w.store, nil, "//pkg:core_test")
				bot.NewStagingTester = tester
				bot.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
			}
			id := uuid.Must(uuid.NewV7())
			started, err := w.store.StartStaging(ctx, mergebot.Staging{
				Repo: repo, ID: id, Group: uuid.Must(uuid.NewV7()), BaseSHA: base, Members: members, StartedMode: mode, Tester: tester,
			}, nil)
			if err != nil || !started {
				t.Fatalf("start staging: started=%t err=%v", started, err)
			}
			staging := func() mergebot.Staging {
				t.Helper()
				s, found, err := w.store.Staging(ctx, repo, id)
				if err != nil || !found {
					t.Fatalf("read staging %s: found=%t err=%v", id, found, err)
				}
				return s
			}
			advance := func() {
				h.Pass()
				bot.Step(ctx)
				mergebot.StagingStepForTest(ctx, bot, repo)
			}
			advance()
			before := staging()
			if len(before.Pushes) != 1 || before.Pushes[0].SentAt.IsZero() || !before.EndedAt.IsZero() {
				t.Fatalf("control: want the staged head to have a sent test, got %+v", before)
			}
			if g != nil {
				finish(before, nil)
				advance()
				if s := staging(); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() {
					t.Fatalf("control: want a tested staging awaiting landing, got %+v", s)
				}
				bot.WindowLease = landingLease(h.Store.Pool)
			}

			h.Draft(1, true)
			h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Draft = false })
			h.GitHub.RefusePullState(1, true)
			if err := h.TryReconcile(); err == nil || !strings.Contains(err.Error(), "FORBIDDEN: Resource not accessible by integration") {
				t.Fatalf("the reconcile returned %v, want GitHub's state refusal", err)
			}
			readsBefore := testerReads
			advance()
			if state.Head != w.head || !state.Draft || !slices.Contains(state.Unread, mergewindow.UnreadState) {
				t.Fatalf("the window fed the bot head=%s draft=%t unread=%q; want %s with the old draft flag and unread state",
					state.Head, state.Draft, state.Unread, w.head)
			}
			t.Logf("window fed the bot head=%s draft=%t unread=%q", state.Head, state.Draft, state.Unread)
			group, found, err := w.store.LastGroup(ctx, repo)
			if err != nil || !found {
				t.Fatalf("read the merge bot's group: found=%t err=%v", found, err)
			}
			i := slices.IndexFunc(group.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == 1 && l.Head == w.head })
			var left mergebot.LeftOut
			if i >= 0 {
				left = group.LeftOut[i]
			}
			after := staging()
			failure, err := w.store.LandingFailure(ctx, repo, id)
			if err != nil {
				t.Fatal(err)
			}
			var departures []string
			if err := h.Store.Pool.QueryRow(ctx, `select coalesce(array_agg(reason || '/' || test), '{}') from merge_bot_staging_left where repo=$1 and staging=$2`,
				repo, id).Scan(&departures); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: group leaves #1 out reason=%q fact=%q; staged verdict=%q ended=%t failure=%q departures=%v testerReads=%d",
				mode, left.Reason, left.Fact, after.Verdict, !after.EndedAt.IsZero(), failure, departures, testerReads-readsBefore)
			if g != nil {
				t.Logf("landing writes during refusal: posts=%v merges=%v", g.posts(), g.merges())
				if after.Verdict != mergebot.StagingPassed || failure != "" || len(g.posts()) != 0 || len(g.merges()) != 0 {
					t.Error("want the tested staging to wait without any GitHub writes or landing failure")
				}
			} else if after.Verdict != "" || testerReads == readsBefore {
				t.Error("want the active staging to read its in-progress test and keep waiting")
			}
			if !after.EndedAt.IsZero() || len(departures) != 0 ||
				mode == mergebot.ModeStage && (left.Reason != mergebot.LeftOutFactNotRead || left.Fact != mergebot.LeftOutFactState) {
				t.Fatal("want the same staging to continue, with #1's state unread and no departures")
			}

			h.GitHub.RefusePullState(1, false)
			h.Reconcile()
			if g != nil {
				observations, err := w.store.LandingObservations(ctx, repo, []int{1})
				if err != nil || observations[1].GitHub == nil || observations[1].GitHub.Head != w.head ||
					!mergewindow.SameGitHubEvidence(observations[1].GitHub, state.GitHubReadiness) {
					t.Fatalf("reconcile did not restore the landing guard's matching observation at %s: %+v, %v", w.head, observations, err)
				}
				callsBefore := len(g.calls)
				mergebot.StagingStepForTest(ctx, bot, repo)
				if calls := g.calls[callsBefore:]; !slices.Contains(calls, "read main") {
					t.Errorf("landing returned before the main read that follows member readiness: calls=%v", calls)
				}
				after = staging()
				failure, err = w.store.LandingFailure(ctx, repo, id)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("landing after reconcile and before a fresh judgment: verdict=%q ended=%t failure=%q posts=%v merges=%v",
					after.Verdict, !after.EndedAt.IsZero(), failure, g.posts(), g.merges())
				if after.Verdict != mergebot.StagingPassed || !after.EndedAt.IsZero() || failure != "" ||
					len(g.posts()) != 0 || len(g.merges()) != 0 {
					t.Fatal("want the landing to wait until it sees a judgment of the recovered state")
				}
			}
			reads.jobs[100] = greenStagingJobs()
			advance()
			if state.Head != w.head || state.Draft || slices.Contains(state.Unread, mergewindow.UnreadState) {
				t.Fatalf("the recovered window fed the bot head=%s draft=%t unread=%q", state.Head, state.Draft, state.Unread)
			}
			after = staging()
			t.Logf("%s after a successful state read: verdict=%q ended=%t", mode, after.Verdict, !after.EndedAt.IsZero())
			if after.Verdict != mergebot.StagingPassed || after.EndedAt.IsZero() {
				t.Fatalf("control: the same staging did not finish after the state was read: %+v", after)
			}
			if g != nil {
				t.Logf("landing writes after recovery: posts=%v merges=%v", g.posts(), g.merges())
				if want := []string{"merge #1 " + w.head}; !slices.Equal(g.merges(), want) {
					t.Fatalf("control: the staging wrote merges=%v, want %v", g.merges(), want)
				}
			}
		})
	}
}

func TestPassedLandStagingRemainsInFlightUntilLandingEnds(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, []string{"--config=ci"}, "//pkg:x_test", "//z:z_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	finish(r.first(t), nil)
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

// A run whose job GitHub cancelled is no pass: the bot tests the same commit again under the next
// push, an outside cancel's, whose run here still runs.
func TestMergeBotStagingACancelledJobIsNoPass(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("cancelled work passed or was not tested again: %+v", s)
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
	r.tokens.err = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE")
	r.step(t)
	if len(r.all(t)) != 0 || r.builder.calls != 0 || !bytes.Contains(r.logs.Bytes(), []byte("Contents: write")) {
		t.Fatalf("refusal made writes or no permission log: %s", r.logs.String())
	}
}
func TestMergeBotStagingGraceUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.freezeReadinessClock()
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

// refusingStagingChanges answers each read of a member's changed files made before the staging's
// push, the reads that decide the access its writes take, and refuses every read after it, which
// only the run's cause-finding makes.
type refusingStagingChanges struct {
	*stagingReads
	builder *stagingBuilder
	denied  int
}

func (g *refusingStagingChanges) Changes(ctx context.Context, repo string, n int, head string) (mergebot.MemberChange, error) {
	g.builder.mu.Lock()
	pushed := len(g.builder.sent) > 0
	g.builder.mu.Unlock()
	if pushed {
		g.denied++
		return mergebot.MemberChange{}, errors.New("changes unavailable")
	}
	return g.stagingReads.Changes(ctx, repo, n, head)
}

func TestMergeBotStagingReadsMemberFilesOnlyForAttributableFailures(t *testing.T) {
	t.Parallel()
	const label = "//tools/tagged-tests:ci_acceptance_failure"
	// The failed summary and finish are from https://github.com/cybermonklabs/legion/actions/runs/50950708441.
	const failed = `{"id":{"testSummary":{"label":"//tools/tagged-tests:ci_acceptance_failure","configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":1,"runCount":1,"attemptCount":1}}`
	const bep = `{"id":{"started":{}},"started":{"uuid":"d6250b80-231d-4d24-9bd9-f634c58ce028","command":"test"}}` + "\n" + failed + `
{"id":{"buildFinished":{}},"children":[{"buildMetrics":{}}],"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}
{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`
	const graph = `{"version":2,"complete":true,"packages":["","pkg"],"global_names":["MODULE.bazel"],"targets":[{"label":"//pkg:x_test","status":"FAILED","inputs":["pkg/BUILD.bazel","pkg/x.go"]}]}`
	// The vet's events are from https://github.com/cybermonklabs/legion/actions/runs/52397833301
	// (job 162078520924), //packages/envoy:go_vet_linux at a9637819: #15522 (98a0d9ad) squashed onto
	// main after #15521 (c215da0d) merged, where the API's untagged test build stops at
	// `undefined: linkGitHub` (INFRA-7964). The fixture keeps four of the run's events, drops most of
	// their fields, and cuts the failure message after its first line. Like the row with labels and
	// counts, the row adds OOM counts, which the run's events do not carry.
	const vetLabel = "//packages/envoy:go_vet_linux"
	const vetBEP = `{"id":{"started":{}},"started":{"uuid":"ae816c6b-9f68-4e7e-ab14-d877d76d4c24","command":"test"}}
{"id":{"targetCompleted":{"label":"//packages/envoy:go_vet_linux","configuration":{"id":"c2177752078c8d06f564c2e4bd5d6e9d06e8e29d13899dd364103f7228f51462"}}},"completed":{"failureDetail":{"message":"builder failed: error executing RunNogo command (from target //packages/envoy/internal/dispatch/api:api_test_vet) ","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}
{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`
	for _, row := range []struct {
		name, artifact, stream, wantLabel, duplicateStatus string
		oneJob, single, counted                            bool
		wantVerdict                                        mergebot.StagingVerdict
	}{
		{name: "missing artifact", wantVerdict: mergebot.StagingSplits},
		{name: "malformed legacy JSON", artifact: "{", wantVerdict: mergebot.StagingSplits},
		{name: "legacy artifact with no failed target", artifact: `{"version":2,"packages":[""],"global_names":["MODULE.bazel"]}`, wantVerdict: mergebot.StagingSplits},
		{name: "one job with labels only", oneJob: true, counted: true, wantLabel: label, wantVerdict: mergebot.StagingSplits},
		{name: "a singleton with no artifact", single: true, wantVerdict: mergebot.StagingUnknown},
		{name: "a singleton with labels and counts", oneJob: true, single: true, counted: true, wantLabel: label, wantVerdict: mergebot.StagingLeaves},
		{name: "a singleton without OOM counts", oneJob: true, single: true, wantLabel: label, wantVerdict: mergebot.StagingUnknown},
		{name: "a singleton with identical summaries", oneJob: true, single: true, counted: true, duplicateStatus: "FAILED", wantLabel: label, wantVerdict: mergebot.StagingLeaves},
		{name: "a singleton with conflicting timeout summary", oneJob: true, single: true, counted: true, duplicateStatus: "TIMEOUT", wantLabel: label, wantVerdict: mergebot.StagingUnknown},
		{name: "a singleton with conflicting passing summary", oneJob: true, single: true, counted: true, duplicateStatus: "PASSED", wantLabel: label, wantVerdict: mergebot.StagingUnknown},
		{name: "a singleton whose untagged vet fails to build", stream: vetBEP, oneJob: true, single: true, counted: true, wantLabel: vetLabel, wantVerdict: mergebot.StagingLeaves},
		{name: "legacy graph needs member files", artifact: graph},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = redStagingJobs()
			if row.single {
				r.group.Members = r.group.Members[:1]
				r.recordGroup(t)
			}
			if row.oneJob {
				r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CICheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1, FailedInGroupsStep: true}}
				stream := bep
				if row.stream != "" {
					stream = row.stream
				} else if row.duplicateStatus != "" {
					duplicate := strings.Replace(failed, `"overallStatus":"FAILED"`, `"overallStatus":"`+row.duplicateStatus+`"`, 1)
					stream = strings.Replace(bep, failed, failed+"\n"+duplicate, 1)
				}
				file, err := mergebot.FailedTargetsFromBEP(strings.NewReader(stream))
				if err != nil || file == nil {
					t.Fatalf("failed Bazel summary = %v, %v", file, err)
				}
				if row.counted {
					file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
				}
				r.g.failures[100] = mergebot.RunFailures{Jobs: []mergebot.FailedJob{{
					Name: mergebot.CICheck, Evidence: mergebot.FailedTargetEvidence{File: file},
				}}}
			}
			if row.artifact != "" {
				r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries([]byte(row.artifact))}
			}
			reads := &refusingStagingChanges{stagingReads: r.g, builder: r.builder}
			r.b.StagingGitHub = reads
			r.step(t)
			if s := r.first(t); s.Verdict != row.wantVerdict {
				t.Fatalf("staging verdict = %q, want %q with member file reads unavailable; %s", s.Verdict, row.wantVerdict, r.logs.String())
			}
			if wantRefusal := row.wantVerdict == ""; (reads.denied > 0) != wantRefusal {
				t.Fatalf("refused %d member-file reads, want any = %t", reads.denied, wantRefusal)
			}
			if row.wantVerdict == "" {
				return
			}
			var verdict string
			var named []int
			var tests []string
			if err := r.p.QueryRow(t.Context(), `select verdict,named,tests from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict, &named, &tests); err != nil {
				t.Fatal(err)
			}
			wantRecord := "unknown"
			var wantTests []string
			if row.wantLabel != "" {
				if row.counted && row.wantVerdict != mergebot.StagingUnknown {
					wantRecord = "splits"
				}
				wantTests = []string{row.wantLabel}
			}
			if verdict != wantRecord || len(named) != 0 || !slices.Equal(tests, wantTests) {
				t.Fatalf("run cause = %q, named=%v tests=%v; want %q, no names and tests=%v", verdict, named, tests, wantRecord, wantTests)
			}
			left := recoveryLeft(t, r)
			if row.wantVerdict == mergebot.StagingLeaves {
				if len(left) != 1 || left[0].Number != 1 || left[0].Reason != mergebot.LeftFailedAlone || left[0].Test != row.wantLabel || left[0].Named != nil {
					t.Fatalf("singleton left = %+v, want failed alone with %s and names not known", left, row.wantLabel)
				}
			} else if len(left) != 0 {
				t.Fatalf("unattributed failures left members: %+v", left)
			}
		})
	}
}

// TestMergeBotStagesAGroupOnAMainSetBackToTheBaseOfALandingMerge: a main set back to the base of a
// landing merge, as after a reset, is the main there is. The bot stages a group that the merge
// window judged on it: spec R6 holds back only a group that a landing merge moved main past.
func TestMergeBotStagesAGroupOnAMainSetBackToTheBaseOfALandingMerge(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	landUntilLanded(t, r, g, 8)
	requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4")
	actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(actions) != 4 || actions[3].Main == "" || actions[3].Main == g.main {
		t.Fatalf("journal = %+v, %v; want #4's merge on the main its last judgment saw", actions, err)
	}
	reset := actions[3].Main
	g.mu.Lock()
	g.main = reset
	g.mu.Unlock()
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 5, Head: "head-5"}}, reset
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || !slices.ContainsFunc(all, func(s mergebot.Staging) bool { return s.BaseSHA == reset }) {
		t.Fatalf("main set back to %s, the base of #4's merge, and judged there: the bot started %d stagings, want 1 on it: %+v",
			reset, len(all)-1, all)
	}
}

// TestMergeBotStagesNothingFromAGroupJudgedBeforeAStackMergedInPart: where GitHub merged a stack's
// lower layer and failed the stack, the lower layer's squash is on the row of the stack's failure,
// with no confirmation, and it moved main past the base of a group judged before it. Before the merge
// window judged the main it moved to, the bot stages nothing from that group (spec R6), and it
// stages a group judged on the main it finds.
func TestMergeBotStagesNothingFromAGroupJudgedBeforeAStackMergedInPart(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t, 2, 3)
	g.autoMerge[2] = true
	r.b.Writes = refusedStackAnswer{g}
	for range 6 {
		if !r.first(t).EndedAt.IsZero() {
			break
		}
		r.landSteps(t, g, 1)
	}
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 || rows[1].Action != mergebot.MergeFailurePosted || !rows[1].ConfirmedAt.IsZero() ||
		rows[1].Layers[0].Commit == "" || rows[1].Main == "" || rows[1].Main == g.main || r.first(t).EndedAt.IsZero() {
		t.Fatalf("journal = %+v, %v; staging = %+v; want an ended landing whose stack merged #2 alone, on the row of its failure",
			rows, err, r.first(t))
	}
	stale := rows[1].Main
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 5, Head: "head-5"}}, stale
	r.recordGroup(t)
	r.step(t)
	r.step(t)
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("from a group judged on %s, under the merge of the stack's lower layer, the bot started %d stagings; want none",
			stale, len(all)-1)
	}
	r.group.BaseSHA = g.main
	r.recordGroup(t)
	r.step(t)
	if all := r.all(t); len(all) != 2 {
		t.Fatalf("control: from a group judged on %s, the main it finds, the bot started %d stagings, want 1", g.main, len(all)-1)
	}
}
