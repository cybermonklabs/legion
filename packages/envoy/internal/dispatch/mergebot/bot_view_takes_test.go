package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The bot's view keeps each WouldTake answer that read every fact (mergebot.TakeCache), so a pass
// that judges the repository again with nothing of #1 changed reads none of #1's results, and a
// change of #1's issue reads them again. An event of the issue's conversation (a comment) moves no
// input, so the window judges nothing. A view that keeps no answer reads #1's results at every
// judging pass; a revision that counts every event judges the repository at the comment.
func TestMergeBotViewReadsAPullRequestsResultsOnlyWhenTheirInputsMove(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := takesWindow(t)
	asked := func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.asked
	}

	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	if got := asked(); got != 1 {
		t.Fatalf("the first pass read #1's results %d times; want 1", got)
	}

	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	w.requireHooked(t, "the pass of another release", 2)
	if got := asked(); got != 1 {
		t.Fatalf("a pass with nothing of #1 changed read #1's results again (%d reads); want the kept answer", got)
	}

	appendEvent(t, w, "ACME-1", "comment.created")
	w.h.Pass()
	w.requireHooked(t, "the pass after a comment", 2)

	appendEvent(t, w, "ACME-1", "result.recorded")
	w.h.Pass()
	w.requireHooked(t, "the pass after a result", 3)
	if got := asked(); got != 2 {
		t.Fatalf("the pass after #1's result read #1's results %d times in all; want 2", got)
	}
}

func TestMergeBotViewRereadsCIWithTheSameIssueRevision(t *testing.T) {
	t.Parallel()
	r, evidence := ciGateStaging(t)
	r.b.Modes[stagingRepo] = mergebot.ModePrint
	view := mergebot.View{Bot: r.b, Store: r.s, Takes: new(mergebot.TakeCache)}
	ctx := t.Context()
	snapshot := r.readiness.Snapshot
	pr := snapshot.PullRequests[0]
	facts, err := view.Facts(ctx, snapshot)
	if err != nil {
		t.Fatalf("read the merge window's facts: %v", err)
	}
	revision := facts.Revisions[pr.Number]
	if revision == "" {
		t.Fatal("the merge window did not read the issue revision")
	}
	snapshot.Bot = facts
	if got := view.WouldTake(ctx, snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); !got.Take || got.Unread != "" {
		t.Fatalf("with an available CI record at %s, WouldTake = %+v; want ready", pr.Head, got)
	}

	evidence.unavailable.Store(true)
	uncached := mergebot.View{Bot: r.b, Store: r.s}
	if got := uncached.WouldTake(ctx, snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); got.Take || got.Unread == "" || !got.ResultsUnread || evidence.failures.Load() != 1 {
		t.Fatalf("control with the failed CI read: WouldTake = %+v, failed reads = %d; want an unread answer of the results",
			got, evidence.failures.Load())
	}
	current, err := view.Facts(ctx, snapshot)
	if err != nil {
		t.Fatalf("read the merge window's facts during the CI outage: %v", err)
	}
	if got := current.Revisions[pr.Number]; got != revision {
		t.Fatalf("the issue revision moved from %q to %q during a CI-only read failure", revision, got)
	}
	if got := view.WouldTake(ctx, snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); got.Take || got.Unread == "" {
		t.Fatalf("WouldTake reused a ready answer at %s after the CI read failed with the same issue revision %q: %+v",
			pr.Head, revision, got)
	}
}

func TestMergeBotViewRereadsWhenADaemonStepFirstNamesThePullRequest(t *testing.T) {
	t.Parallel()
	w := takesWindow(t)
	pool := w.h.Store.Pool
	ctx := t.Context()
	step := workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "ACME-1", Task: new("build"), Place: new(1),
		Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1)),
		StartedAt: new(w.h.Clock.Now()),
	}
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:ACME"}
	check := func(name string, wantChanges, wantReads int) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := workflowstore.PutStep(ctx, tx, step, daemon, w.h.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var changes int
		if err := pool.QueryRow(ctx, `select count(*) from merge_window_dispatch_changes where issue=$1 and source_id=$2`,
			step.Issue, step.ID).Scan(&changes); err != nil {
			t.Fatal(err)
		}
		if changes != wantChanges {
			t.Errorf("%s queued %d issue changes; want %d", name, changes, wantChanges)
		}
		w.h.Pass()
		w.mu.Lock()
		reads := w.asked
		w.mu.Unlock()
		if reads != wantReads {
			t.Errorf("%s: the window read #1's issue %d times; want %d", name, reads, wantReads)
		}
	}

	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	check("the daemon starts an unlinked step", 0, 1)
	step.PullRequest = &workflowstore.StepPullRequest{Repo: mergewindowtest.Repo, Number: 1}
	check("the daemon names #1", 1, 2)
	step.EndedAt, step.Result = new(w.h.Clock.Now()), new(workflowstore.ResultPassed)
	check("the daemon finishes the same linked step", 0, 2)
}

// The bot's view keeps no WouldTake answer that a check Dispatch's CI record cannot decide yet
// decided (IssueResults.RecordUndecided): the record's late facts change no input of the kept
// answer's digest, so a pass that judges the repository again with nothing of #1 changed reads #1's
// results again.
func TestMergeBotViewKeepsNoAnswerARecordGapDecided(t *testing.T) {
	t.Parallel()
	w := takesWindow(t)
	w.undecided = true
	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	w.requireHooked(t, "the pass of another release", 2)
	w.mu.Lock()
	reads := w.asked
	w.mu.Unlock()
	if reads != 2 {
		t.Fatalf("two judging passes over a record gap read #1's results %d times; want 2, none kept", reads)
	}
}

func takesWindow(t *testing.T) *botWindow {
	t.Helper()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	return w
}

// appendEvent appends an event of kind to issue's events, as a write of it does.
func appendEvent(t *testing.T, w *botWindow, issue, kind string) {
	t.Helper()
	if _, err := w.h.Store.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"system","id":"bot-view-test"}', jsonb_build_object('issue', $1::text), false)`,
		issue, kind); err != nil {
		t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}

func TestMergeBotWouldTakeAnswersAgainWhereTheRulesRepinACheck(t *testing.T) {
	t.Parallel()
	const repinned int64 = 4242
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, Stagings: designGateReads{open: new(true)},
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return acceptedIssueResults(), nil
		}}
	pr := readyPull(1, 1)
	o := pr.GitHubReadiness
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: mergebot.CIOKCheck, App: repinned, Run: 9, State: "QUEUED"})
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		PullRequests: []mergewindow.PullRequest{pr}, Bot: &mergewindow.BotFacts{Revisions: map[int]string{1: "revision-1"}}}
	view := mergebot.View{Bot: bot, Takes: new(mergebot.TakeCache)}
	if take := view.WouldTake(t.Context(), s, pr, botBaseSHA); !take.Take || take.Unread != "" {
		t.Fatalf("WouldTake of #1 with ci-ok taken from GitHub Actions answers %+v; want it taken", take)
	}
	o.Rules.Checks.CheckApps[mergebot.CIOKCheck] = []int64{repinned}
	if take := view.WouldTake(t.Context(), s, pr, botBaseSHA); take.Take || !take.Running || take.Unread != "" {
		t.Fatalf("WouldTake of #1 with ci-ok taken from App %d, whose run is queued, answers %+v; want it taken once that CI passes", repinned, take)
	}
}

func TestWouldTakeRequiresEveryNonWaitingFactOfARunningHolder(t *testing.T) {
	t.Parallel()
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch}
	for _, row := range []struct {
		name                      string
		fork, gateWaiting, passed bool
		ownCI                     mergebot.OwnCI
		wantRunning, wantUnread   bool
	}{
		{name: "running", ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "unfinished"}, wantRunning: true},
		{name: "no waiting required check or issue result", passed: true, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "unfinished"}},
		{name: "standing failure", ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "failure"}},
		{name: "standing failure beside waiting result", gateWaiting: true, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "failure"}},
		{name: "unread own CI", ownCI: mergebot.OwnCI{State: mergebot.OwnCIUnread}, wantUnread: true},
		{name: "fork", fork: true, ownCI: mergebot.OwnCI{State: mergebot.OwnCIPassed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			candidate := readyPull(1, 1)
			candidate.CrossRepository = row.fork
			candidate.ChecksHead = candidate.Head
			candidate.GitHubReadiness.Rules.Required = []string{mergebot.CIOKCheck}
			candidate.CheckRuns = []mergewindow.CheckRun{{Name: mergebot.CIOKCheck, App: actionsApp, Conclusion: "success"}}
			if !row.passed {
				candidate.CheckRuns = []mergewindow.CheckRun{{Name: mergebot.CIOKCheck, App: actionsApp, Running: true}}
				check := observedCheck(&candidate, mergebot.CIOKCheck)
				check.State, check.Conclusion = "IN_PROGRESS", ""
			}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					if row.gateWaiting {
						results := acceptedIssueResults("c1")
						results.NotCompleted = []string{"c1"}
						return results, nil
					}
					return acceptedIssueResults(), nil
				},
				OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI { return row.ownCI },
			}
			take := (mergebot.View{Bot: bot}).WouldTake(t.Context(), s, candidate, botBaseSHA)
			if take.Take || take.Running != row.wantRunning || (take.Unread != "") != row.wantUnread {
				t.Fatalf("WouldTake = %+v, want running=%t and unread=%t", take, row.wantRunning, row.wantUnread)
			}
		})
	}
}

// GitHub drops its conflict result at each push to the base. A head that GitHub's other facts, its
// own ci or its issue keep out is left out then too, so it does not become a possible holder of
// every pull request ranked below it until GitHub answers again; only a head with nothing else
// against it waits on that answer. Each row first checks its facts with GitHub's MERGEABLE answer,
// then asks again with no answer.
func TestWouldTakeLeavesOutAKnownRefusalWhileMergeabilityIsUnread(t *testing.T) {
	t.Parallel()
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch}
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed}
	for _, row := range []struct {
		name            string
		results         mergebot.IssueResults
		ownCI           mergebot.OwnCI
		running, failed bool
		pending         bool
	}{
		{name: "nothing else against it", results: acceptedIssueResults(), ownCI: passed, pending: true},
		{name: "a required check still running", results: acceptedIssueResults(), ownCI: passed, running: true, pending: true},
		{name: "its issue's results unread", ownCI: passed, pending: true},
		{name: "its own CI unread", results: acceptedIssueResults(), ownCI: mergebot.OwnCI{State: mergebot.OwnCIUnread}, pending: true},
		{name: "a required check failed", results: acceptedIssueResults(), ownCI: passed, failed: true},
		{name: "a result of its issue failed", results: acceptedIssueResults("c1"), ownCI: passed},
		{name: "its issue's acceptance not passed", results: mergebot.IssueResults{Read: true}, ownCI: passed},
		{name: "its design gate not open", results: mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true, DesignGateNotOpen: true}, ownCI: passed},
		{name: "its own CI failed", results: acceptedIssueResults(), ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "failure"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return row.results, nil
				},
				OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI { return row.ownCI },
			}
			view := mergebot.View{Bot: bot, Takes: new(mergebot.TakeCache)}
			candidate := readyPull(1, 1)
			candidate.GitHubReadiness.Rules.Required = []string{mergebot.CIOKCheck}
			check := observedCheck(&candidate, mergebot.CIOKCheck)
			switch {
			case row.running:
				check.State, check.Conclusion = "IN_PROGRESS", ""
			case row.failed:
				check.State, check.Conclusion = "COMPLETED", "FAILURE"
			}
			if candidate.GitHubReadiness.Conflict != mergewindow.MergeableYes {
				t.Fatalf("precondition: GitHub's conflict result for #1 is %q, want %q", candidate.GitHubReadiness.Conflict, mergewindow.MergeableYes)
			}
			answered := view.WouldTake(t.Context(), s, candidate, botBaseSHA)
			if (answered.Take || answered.Running || answered.Unread != "") != row.pending {
				t.Fatalf("precondition: WouldTake of a mergeable #1 = %+v, want a possible holder = %t", answered, row.pending)
			}
			// Every writer of GitHub's facts drops the test merge and its checks with an UNKNOWN
			// answer, so the unanswered record holds neither.
			unanswered := *candidate.GitHubReadiness
			unanswered.Conflict = mergewindow.MergeableUnknown
			unanswered.MergeCommit, unanswered.MergeChecks = "", nil
			candidate.GitHubReadiness = &unanswered
			got := view.WouldTake(t.Context(), s, candidate, botBaseSHA)
			if got.Take || got.Running || got.ResultsUnread || (got.Unread != "") != row.pending {
				t.Fatalf("WouldTake with GitHub's conflict result for #1 unread = %+v; want unread %t, and no take", got, row.pending)
			}
		})
	}
}

func TestWouldTakeCountsOwnCIForRunningHoldersAfterCutover(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		check                 mergewindow.CheckRun
		ownCI                 mergebot.OwnCI
		required, take, holds bool
	}{
		{name: "queued ci", check: mergewindow.CheckRun{Name: "ci", App: actionsApp, Running: true}, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "unfinished"}, holds: true},
		{name: "eligible substitute", check: mergewindow.CheckRun{Name: "other-workflow", App: actionsApp, Running: true}, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "no_run"}, holds: true},
		{name: "other App", check: mergewindow.CheckRun{Name: "ci", App: actionsApp + 1, Running: true}, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "unfinished"}},
		{name: "timeout before cutover", check: mergewindow.CheckRun{Name: "ci", App: actionsApp, Conclusion: "failure"}, ownCI: mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit}, required: true},
		{name: "timeout after cutover", check: mergewindow.CheckRun{Name: "ci", App: actionsApp, Conclusion: "failure"}, ownCI: mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit}, take: true},
		{name: "standing failure", check: mergewindow.CheckRun{Name: "ci", App: actionsApp, Conclusion: "failure"}, ownCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "failure"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pr := readyPull(1, 1)
			pr.ChecksHead = pr.Head
			pr.CheckRuns = []mergewindow.CheckRun{row.check, {Name: "ci-ok", App: actionsApp, Conclusion: "success"}}
			o := pr.GitHubReadiness
			o.Rules.Required = []string{"ci-ok"}
			o.Rules.Checks.CheckApps["ci"] = []int64{actionsApp}
			state := "COMPLETED"
			if row.check.Running {
				state = "IN_PROGRESS"
			}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: row.check.Name, App: row.check.App, Run: 9,
				State: state, Conclusion: strings.ToUpper(row.check.Conclusion)})
			if row.required {
				o.Rules.Required = append(o.Rules.Required, "ci")
			}
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return acceptedIssueResults(), nil
				},
				OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI { return row.ownCI },
			}
			got := (mergebot.View{Bot: bot}).WouldTake(t.Context(), s, pr, botBaseSHA)
			if got.Take != row.take || got.Running != row.holds || got.Unread != "" {
				t.Fatalf("WouldTake = %+v, want take=%t and running=%t", got, row.take, row.holds)
			}
		})
	}
}

func TestWouldTakeRefusesAStandingGateFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed bool
	}{{"unfinished", false}, {"failure beside unfinished", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const check = "go-checks"
			pr := readyPull(1, 1)
			pr.ChecksHead = pr.Head
			if row.failed {
				pr.FailedChecks = []string{check}
			}
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint},
				Results: func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
					result := acceptedIssueResults("c1")
					if !slices.Contains(mergebot.WindowCheckFailuresAt(ctx, repo, head), check) {
						result.NotCompleted = []string{"c1"}
					}
					return result, nil
				},
			}
			take := (mergebot.View{Bot: bot}).WouldTake(t.Context(), s, pr, botBaseSHA)
			if take.Take || take.Running != !row.failed || take.Unread != "" {
				t.Fatalf("WouldTake = %+v, want only Running=%t", take, !row.failed)
			}
		})
	}
}

func TestTheBotsKeptAnswerMovesWhenTheProjectGatesOtherSteps(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w, asked := claimTakesWindow(t)
	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	before := asked()
	if before != 1 {
		t.Fatalf("setup: the first pass read #1's results %d times; want 1", before)
	}
	if tag := w.h.Exec(`update projects set gated_steps = array['spec'] where key = 'ACME'`); tag.RowsAffected() != 1 {
		t.Fatalf("setup: updated %d projects, want ACME alone", tag.RowsAffected())
	}
	w.h.Pass()
	w.requireHooked(t, "the pass after ACME gated its spec step", 2)
	if got := asked(); got == before {
		t.Fatalf("ACME's new gated steps left #1's kept WouldTake answer standing: %d results reads of #1, want a new read", got)
	}
}
