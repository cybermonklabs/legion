package workflowstore

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const acceptanceRepo = "acme/widgets"

func acceptancePlan(t *testing.T, pool *store.Pool, issue string, generation int64) {
	t.Helper()
	putPlan(t, pool, PlanWrite{ID: uuid.NewString(), Issue: issue, Generation: &generation,
		Source: new(PlanSourceDefault), Tasks: []PlanTask{
			{ID: "default", Steps: []string{"implementer", "acceptance:owner"}},
			{ID: "child", Steps: []string{"implementer", "acceptance:owner"}},
		}}, minute(0))
}

func daemonAcceptance(t *testing.T, pool *store.Pool, issue, task string, number int, generation int64, start int, head string) Step {
	t.Helper()
	return putProvenDaemonRun(t, pool, daemonAcceptanceWrite(issue, task, number, generation, start, head), minute(start+1))
}

func putProvenDaemonRun(t *testing.T, pool *store.Pool, write StepWrite, at time.Time) Step {
	t.Helper()
	maker := daemon
	maker.Proven = true
	return putAcceptanceRun(t, pool, write, maker, at)
}

func putAcceptanceRun(t *testing.T, pool *store.Pool, write StepWrite, maker model.Actor, at time.Time) Step {
	t.Helper()
	run, err := committed(pool, func(ctx context.Context, tx pgx.Tx) (Step, error) {
		step, _, err := PutStep(ctx, tx, write, maker, at)
		return step, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func daemonAcceptanceWrite(issue, task string, number int, generation int64, start int, head string) StepWrite {
	write := acceptanceOf(uuid.NewString())
	write.Issue, write.Task, write.Place, write.Generation = issue, &task, new(2), &generation
	write.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: number}
	write.StartedAt, write.EndedAt, write.Result, write.EndCommit = new(minute(start)), new(minute(start+1)), new(ResultPassed), &head
	return write
}

func assigneeAcceptance(t *testing.T, pool *store.Pool, number, end int, head string) Step {
	t.Helper()
	return assigneeAcceptanceAt(t, pool, number, minute(end), end, head)
}

func assigneeAcceptanceAt(t *testing.T, pool *store.Pool, number int, end time.Time, made int, head string) Step {
	t.Helper()
	write := acceptedAt(AcceptanceStepID("LEG-1", acceptanceRepo, number, head), head)
	write.Task, write.Place = new(contracts.AssigneeAcceptanceTask), new(contracts.AssigneeAcceptancePlace)
	write.PullRequest, write.EndedAt = &StepPullRequest{Repo: acceptanceRepo, Number: number}, &end
	step, err := tryPutOwn(pool, write, alice, minute(made))
	if err != nil {
		t.Fatal(err)
	}
	return step
}

func requireLegionPR(t *testing.T, pool *store.Pool, repo string, number int, want bool) {
	t.Helper()
	requireLegionPRAt(t, pool, repo, number, "feature/x", want)
}

func requireLegionPRAt(t *testing.T, pool *store.Pool, repo string, number int, headBranch string, want bool) {
	t.Helper()
	got, err := IsLegionPR(t.Context(), pool, "LEG-1", repo, number, headBranch)
	if err != nil || got != want {
		t.Fatalf("Legion pull request %s#%d on %s = %t, %v; want %t", repo, number, headBranch, got, err, want)
	}
}

func requirePRAcceptance(t *testing.T, pool *store.Pool, number int, want Step) {
	t.Helper()
	requirePRAcceptanceAt(t, pool, number, "feature/x", want)
}

func requirePRAcceptanceAt(t *testing.T, pool *store.Pool, number int, headBranch string, want Step) {
	t.Helper()
	got, found, err := AcceptanceForPR(t.Context(), pool, "LEG-1", acceptanceRepo, number, headBranch)
	if err != nil || found != (want.ID != "") || got.ID != want.ID || got.EndCommit != want.EndCommit {
		t.Fatalf("acceptance of #%d on %s = %q at %q (found %t), %v; want %q at %q", number, headBranch, got.ID, got.EndCommit, found, err, want.ID, want.EndCommit)
	}
}

func TestIsLegionPRIsTrueOnTheIssuesLegionBranch(t *testing.T) {
	pool := storetest.Open(t).Pool
	t.Run("no step records", func(t *testing.T) {
		requireLegionPRAt(t, pool, acceptanceRepo, 12, "legion/LEG-1", true)
		requirePRAcceptanceAt(t, pool, 12, "legion/LEG-1", Step{})
	})
	t.Run("assignee cannot substitute", func(t *testing.T) {
		assigneeAcceptance(t, pool, 12, 1, commitOf("a"))
		requirePRAcceptanceAt(t, pool, 12, "legion/LEG-1", Step{})
	})
}

func TestIsLegionPRIsTrueOnATaskBranch(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, branch := range []string{"legion/LEG-1.fix-x", "legion/LEG-1.fix-parser", "legion/LEG-1.2", "legion/LEG-1.join"} {
		requireLegionPRAt(t, pool, acceptanceRepo, 12, branch, true)
		requirePRAcceptanceAt(t, pool, 12, branch, Step{})
	}
}

func TestIsLegionPRIsFalseOnAnotherIssuesBranch(t *testing.T) {
	pool := storetest.Open(t).Pool
	want := assigneeAcceptance(t, pool, 12, 1, commitOf("a"))
	for _, branch := range []string{"legion/leg-1", "legion/LEG-2", "legion/LEG-12", "legion/LEG-1x", "legion/LEG-1.", "legion/LEG-10", "legion/LEG-10.fix-x"} {
		requireLegionPRAt(t, pool, acceptanceRepo, 12, branch, false)
		requirePRAcceptanceAt(t, pool, 12, branch, want)
	}
}

func TestIsLegionPRIsFalseForAPersonsPullRequestOnAnotherBranch(t *testing.T) {
	pool := storetest.Open(t).Pool
	daemonAcceptance(t, pool, "LEG-1", "default", 13, 1, 1, commitOf("b"))
	want := assigneeAcceptance(t, pool, 12, 2, commitOf("a"))
	for _, branch := range []string{"feature/x", "sami/fix-parser"} {
		requireLegionPRAt(t, pool, acceptanceRepo, 12, branch, false)
		requirePRAcceptanceAt(t, pool, 12, branch, want)
	}
}

func TestIsLegionPRKeepsADaemonRunsPullRequestOnAnyBranch(t *testing.T) {
	pool := storetest.Open(t).Pool
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	requireLegionPRAt(t, pool, acceptanceRepo, 12, "sami/fix-parser", true)
}

func TestIsLegionPRIsTrueOnceADaemonRunNamesThePullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
	write := startOf(implementer(uuid.NewString()), minute(1))
	write.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: 12}
	putProvenDaemonRun(t, pool, write, minute(1))
	requireLegionPR(t, pool, "Acme/Widgets", 12, true)
}

func TestIsLegionPRStaysTrueAfterANewPlanGeneration(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 2, commitOf("a"))
	acceptancePlan(t, pool, "LEG-1", 2)
	requireLegionPR(t, pool, acceptanceRepo, 12, true)
}

func TestIsLegionPRIgnoresAPersonsRecordNamingThePullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	assigneeAcceptance(t, pool, 12, 1, commitOf("a"))
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
}

func TestIsLegionPRIgnoresARunNamingAnotherPullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	requireLegionPR(t, pool, acceptanceRepo, 13, false)
	requireLegionPR(t, pool, "acme/other", 12, false)
}

func TestAnotherSessionsRecordLeavesThePullRequestOffLegionAndCountsForNothing(t *testing.T) {
	pool := storetest.Open(t).Pool
	written := daemonAcceptanceWrite("LEG-1", "default", 12, 1, 1, commitOf("a"))
	putAcceptanceRun(t, pool, written, model.Actor{Kind: "session", ID: "s-7f3a", Proven: true}, minute(2))
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
	requirePRAcceptance(t, pool, 12, Step{})
}

func TestIsLegionPRCountsAnyProjectsDaemon(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	written := daemonAcceptanceWrite("LEG-1", "default", 12, 1, 1, commitOf("a"))
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
	run := putAcceptanceRun(t, pool, written, model.Actor{Kind: "session", ID: "legion-daemon:OTHER", Proven: true}, minute(2))
	requireLegionPR(t, pool, acceptanceRepo, 12, true)
	requirePRAcceptance(t, pool, 12, run)
}

func TestAcceptanceForPRTakesTheDaemonsRunOnALegionPR(t *testing.T) {
	t.Run("newest daemon run", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		acceptancePlan(t, pool, "LEG-1", 1)
		latest := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 4, commitOf("b"))
		daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 2, commitOf("a"))
		requirePRAcceptance(t, pool, 12, latest)
	})

	for _, fixture := range []struct {
		name   string
		proven bool
	}{
		{"proven acceptance", true},
		{"unproven acceptance", false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			acceptancePlan(t, pool, "LEG-1", 1)
			start := startOf(implementer(uuid.NewString()), minute(1))
			start.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: 12}
			putProvenDaemonRun(t, pool, start, minute(1))
			requireLegionPR(t, pool, acceptanceRepo, 12, true)

			maker := daemon
			maker.Proven = fixture.proven
			run := putAcceptanceRun(t, pool, daemonAcceptanceWrite("LEG-1", "default", 12, 1, 2, commitOf("a")), maker, minute(3))
			if fixture.proven {
				requirePRAcceptance(t, pool, 12, run)
			} else {
				assigneeAcceptance(t, pool, 12, 4, commitOf("a"))
				requirePRAcceptance(t, pool, 12, Step{})
			}
		})
	}

	t.Run("no older fallback; fresh proof counts", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		acceptancePlan(t, pool, "LEG-1", 1)
		old := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
		requirePRAcceptance(t, pool, 12, old)

		unproven := daemon
		unproven.Proven = false
		putAcceptanceRun(t, pool, daemonAcceptanceWrite("LEG-1", "default", 12, 1, 3, commitOf("b")), unproven, minute(4))
		requireLegionPR(t, pool, acceptanceRepo, 12, true)
		requirePRAcceptance(t, pool, 12, Step{})

		fresh := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 5, commitOf("b"))
		got, found, err := AcceptanceForPR(t.Context(), pool, "LEG-1", acceptanceRepo, 12, "feature/x")
		head, accepted := AcceptedCommit(got)
		if err != nil || !found || got.ID != fresh.ID || !accepted || head != commitOf("b") {
			t.Fatalf("fresh acceptance of #12 = %q at %q (found %t, accepted %t), %v; want %q at bbbb…",
				got.ID, head, found, accepted, err, fresh.ID)
		}
	})

	t.Run("retro cannot accept", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		acceptancePlan(t, pool, "LEG-1", 1)
		retro := daemonAcceptanceWrite("LEG-1", "default", 12, 1, 1, commitOf("a"))
		retro.Kind, retro.Place = new(StepKindRetro), new(0)
		putProvenDaemonRun(t, pool, retro, minute(2))
		requireLegionPR(t, pool, acceptanceRepo, 12, true)
		requirePRAcceptance(t, pool, 12, Step{})
	})
}

func TestAcceptanceForPRTakesTheAssigneesRecordOffLegion(t *testing.T) {
	pool := storetest.Open(t).Pool
	want := assigneeAcceptance(t, pool, 12, 1, commitOf("a"))
	unproven := daemon
	unproven.Proven = false
	putAcceptanceRun(t, pool, daemonAcceptanceWrite("LEG-1", "default", 12, 1, 2, commitOf("b")), unproven, minute(3))
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
	requirePRAcceptance(t, pool, 12, want)
}

func TestAWrongKindAcceptanceCountsForNothing(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	daemonRun := acceptedAt("10000000-0000-4000-8000-000000000000", commitOf("a"))
	want := putProvenDaemonRun(t, pool, daemonRun, minute(1))
	personRun := acceptedAt("90000000-0000-4000-8000-000000000000", commitOf("b"))
	personRun.EndedAt = new(minute(5))
	if _, err := tryPutOwn(pool, personRun, alice, minute(5)); err != nil {
		t.Fatal(err)
	}
	offLegion := assigneeAcceptance(t, pool, 13, 6, commitOf("c"))
	requirePRAcceptance(t, pool, 12, want)
	requirePRAcceptance(t, pool, 13, offLegion)
}

func TestAcceptanceForPRCountsADaemonAcceptanceRunInTheNewestPlan(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 2)
	architect := daemonAcceptanceWrite("LEG-1", "default", 12, 2, 1, commitOf("a"))
	architect.Agent, architect.Session = new("legion-leg-leg-1-architect"), new(uuid.NewString())
	subOwner := daemonAcceptanceWrite("LEG-1", "child", 13, 2, 2, commitOf("b"))
	subOwner.Agent, subOwner.Session = new("legion-leg-leg-1-child-owner"), new(uuid.NewString())
	architectRun := putProvenDaemonRun(t, pool, architect, minute(2))
	subOwnerRun := putProvenDaemonRun(t, pool, subOwner, minute(3))
	requirePRAcceptance(t, pool, 12, architectRun)
	requirePRAcceptance(t, pool, 13, subOwnerRun)
}

func TestAcceptanceForPRIgnoresADaemonAcceptanceRunOfAnOlderGeneration(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	acceptancePlan(t, pool, "LEG-1", 2)
	requirePRAcceptance(t, pool, 12, Step{})
}

func TestAcceptanceForPRIgnoresADaemonAcceptanceRunOfAnotherIssue(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	acceptancePlan(t, pool, "LEG-2", 1)
	daemonAcceptance(t, pool, "LEG-2", "default", 12, 1, 1, commitOf("a"))
	requirePRAcceptance(t, pool, 12, Step{})
}

func TestAcceptanceForPROrdersAPersonsRecordsByTheTimeDispatchWroteThem(t *testing.T) {
	for _, tc := range []struct {
		name        string
		secondWrite int
		secondWins  bool
	}{
		{"later write wins", 2, true},
		{"same write time uses ID", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			first := assigneeAcceptanceAt(t, pool, 12, minute(1), 1, commitOf("4"))
			second := assigneeAcceptanceAt(t, pool, 12, minute(2), tc.secondWrite, commitOf("5"))
			if first.ID <= second.ID {
				t.Fatalf("fixture IDs %s and %s do not sort in reverse order", first.ID, second.ID)
			}
			want := first
			if tc.secondWins {
				want = second
			}
			requirePRAcceptance(t, pool, 12, want)
		})
	}
}

func TestAcceptanceForPRTakesALaterWriteOverAFutureEndedAt(t *testing.T) {
	pool := storetest.Open(t).Pool
	first := assigneeAcceptanceAt(t, pool, 12, time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC), 1, commitOf("4"))
	requirePRAcceptance(t, pool, 12, first)
	latest := assigneeAcceptanceAt(t, pool, 12, minute(2), 2, commitOf("5"))
	requirePRAcceptance(t, pool, 12, latest)
}

func TestAcceptanceForPRReadsOnlyThePullRequestItNames(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	first := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	second := daemonAcceptance(t, pool, "LEG-1", "default", 13, 1, 2, commitOf("b"))
	otherRepo := daemonAcceptanceWrite("LEG-1", "default", 12, 1, 3, commitOf("c"))
	otherRepo.PullRequest.Repo = "acme/other"
	putProvenDaemonRun(t, pool, otherRepo, minute(4))
	requirePRAcceptance(t, pool, 12, first)
	requirePRAcceptance(t, pool, 13, second)
}

func TestAcceptanceForPRReadsTheCurrentGenerationOnALegionPR(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 5, commitOf("a"))
	acceptancePlan(t, pool, "LEG-1", 2)
	want := daemonAcceptance(t, pool, "LEG-1", "default", 12, 2, 2, commitOf("b"))
	requirePRAcceptance(t, pool, 12, want)
}

func TestAcceptanceForPRSkipsALaterTesterRun(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	want := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	tester := daemonAcceptanceWrite("LEG-1", "default", 12, 1, 3, commitOf("b"))
	tester.Role, tester.Type = new("tester"), new("testing")
	putProvenDaemonRun(t, pool, tester, minute(4))
	requirePRAcceptance(t, pool, 12, want)
}

func TestAcceptedCommitJudgesTheResultAndTheCommit(t *testing.T) {
	for _, row := range []struct{ name, result, head, want string }{
		{"passed", ResultPassed, commitOf("a"), commitOf("a")},
		{"passed SHA-256", ResultPassed, strings.Repeat("b", 64), strings.Repeat("b", 64)},
		{"failed", ResultFailed, commitOf("a"), ""},
		{"stopped", ResultStopped, commitOf("a"), ""},
		{"no result", "", commitOf("a"), ""},
		{"empty", ResultPassed, "", ""},
		{"short", ResultPassed, "abc", ""},
		{"uppercase", ResultPassed, commitOf("A"), ""},
		{"nonhex", ResultPassed, commitOf("z"), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			head, ok := AcceptedCommit(Step{Result: row.result, EndCommit: row.head})
			if head != row.want || ok != (row.want != "") {
				t.Fatalf("accepted commit = %q, %t; want %q, %t", head, ok, row.want, row.want != "")
			}
		})
	}
}

// TestOwnTaskIsTheTaskWhoseLegionBranchTheHeadIs: a pull request is a task's own only on that
// task's Legion branch, as the daemon names it (INFRA-7964). The hashed names are the SHA-256 of
// the id, computed outside Go: python3 -c 'import hashlib; print(hashlib.sha256(b"Fix Parser").hexdigest()[:12])'.
func TestOwnTaskIsTheTaskWhoseLegionBranchTheHeadIs(t *testing.T) {
	planOf := func(ids ...string) *Plan {
		plan := &Plan{Issue: "LEG-1", Generation: 1}
		for _, id := range ids {
			plan.Tasks = append(plan.Tasks, PlanTask{ID: id, Steps: []string{"implementer", "acceptance:owner"}})
		}
		return plan
	}
	for _, row := range []struct {
		name   string
		plan   *Plan
		branch string
		want   string
	}{
		{"the one task owns the issue's branch", planOf("a"), "legion/LEG-1", "a"},
		{"the one task owns its task branch", planOf("a"), "legion/LEG-1.a", "a"},
		{"a later give of the task branch", planOf("a"), "legion/LEG-1.a.2", "a"},
		{"a later give from ten", planOf("a"), "legion/LEG-1.a.10", "a"},
		{"no give 1", planOf("a"), "legion/LEG-1.a.1", ""},
		{"no give with a leading zero", planOf("a"), "legion/LEG-1.a.02", ""},
		{"no give of words", planOf("a"), "legion/LEG-1.a.x", ""},
		{"another task's name", planOf("a"), "legion/LEG-1.b", ""},
		{"default owns the issue's branch", planOf("default", "child"), "legion/LEG-1", "default"},
		{"default owns its task branch", planOf("default", "child"), "legion/LEG-1.default", "default"},
		{"the other task owns its branch", planOf("default", "child"), "legion/LEG-1.child", "child"},
		{"no task owns the issue's branch of two tasks without default", planOf("a", "b"), "legion/LEG-1", ""},
		{"the second of two tasks", planOf("a", "b"), "legion/LEG-1.b", "b"},
		{"an id that is no slug", planOf("Fix Parser"), "legion/LEG-1.t-4823258b69d1", "Fix Parser"},
		{"an id that is no slug, as it is", planOf("a", "Fix Parser"), "legion/LEG-1.Fix Parser", ""},
		{"an id of the hashed shape", planOf("a", "t-0123456789ab"), "legion/LEG-1.t-7b410b26499a", "t-0123456789ab"},
		{"an id of the hashed shape, as it is", planOf("a", "t-0123456789ab"), "legion/LEG-1.t-0123456789ab", ""},
		{"join is hashed", planOf("a", "join"), "legion/LEG-1.t-58393216032b", "join"},
		{"a join branch", planOf("a", "join"), "legion/LEG-1.join", ""},
		{"another issue's branch", planOf("a"), "legion/LEG-10", ""},
		{"another issue's task branch", planOf("a"), "legion/LEG-10.a", ""},
		{"a lowercase key", planOf("a"), "legion/leg-1", ""},
		{"an issue-keyed branch off Legion", planOf("default"), "LEG-1/words-revision", ""},
		{"a hyphen after the key", planOf("default"), "legion/LEG-1-words-revision-tests", ""},
		{"an empty branch", planOf("default"), "", ""},
		{"no plan", nil, "legion/LEG-1", ""},
		{"a plan without tasks", planOf(), "legion/LEG-1", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			task, own := OwnTask(row.plan, "LEG-1", row.branch)
			if own != (row.want != "") || task.ID != row.want {
				t.Fatalf("own task of %q = %q, %t; want %q", row.branch, task.ID, own, row.want)
			}
		})
	}
	if task, own := OwnTask(planOf("default"), "", "legion/"); own {
		t.Fatalf("own task with no issue key = %q; want none", task.ID)
	}
}

// TestTaskAcceptanceStepsReadsOnlyTheTasksSteps: the acceptance of task child is child's run alone.
// Default's step answers its planned identity while only child's ran, and a task without an
// acceptance:owner step answers none.
func TestTaskAcceptanceStepsReadsOnlyTheTasksSteps(t *testing.T) {
	pool := storetest.Open(t).Pool
	putPlan(t, pool, PlanWrite{ID: uuid.NewString(), Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceDefault),
		Tasks: []PlanTask{
			{ID: "default", Steps: []string{"implementer", "acceptance:owner"}},
			{ID: "child", Steps: []string{"implementer", "acceptance:owner"}},
			{ID: "docs", Steps: []string{"implementer"}},
		}}, minute(0))
	child := daemonAcceptance(t, pool, "LEG-1", "child", 13, 1, 1, commitOf("c"))
	plan, err := NewestPlan(t.Context(), pool, "LEG-1")
	if err != nil || plan == nil {
		t.Fatalf("the newest plan = %+v, %v", plan, err)
	}
	read := func(task string) []StepRead {
		t.Helper()
		steps, err := TaskAcceptanceSteps(t.Context(), pool, "LEG-1", plan, task)
		if err != nil {
			t.Fatalf("the acceptance of task %s: %v", task, err)
		}
		return steps
	}
	if got := read("child"); len(got) != 1 || got[0].ID != child.ID || got[0].Result != ResultPassed {
		t.Fatalf("child's acceptance = %+v; want child's run %s", got, child.ID)
	}
	planned := Step{Task: "default", Place: 2, Generation: 1, Kind: StepKindStep, Role: RoleAcceptance}
	if got := read("default"); len(got) != 1 || !reflect.DeepEqual(got[0].Step, planned) {
		t.Fatalf("default's acceptance = %+v; want its planned identity alone, %+v", got, planned)
	}
	if got := read("docs"); len(got) != 0 {
		t.Fatalf("docs's acceptance = %+v; want none", got)
	}
	if got, err := TaskAcceptanceSteps(t.Context(), pool, "LEG-1", nil, "child"); err != nil || len(got) != 0 {
		t.Fatalf("the acceptance with no plan = %+v, %v; want none", got, err)
	}
}

// TestOwnAcceptedCommitsCountsOnlyProvenDaemonPassesOfThePullRequest: each step must be a proven
// daemon run that passed for this pull request; an unproven run, a person's run, a run for another
// pull request or repository, a failed run and one without its commit each refuse.
func TestOwnAcceptedCommitsCountsOnlyProvenDaemonPassesOfThePullRequest(t *testing.T) {
	proven := daemon
	proven.Proven = true
	run := func(edit func(*Step)) StepRead {
		step := Step{Task: "a", Place: 2, Kind: StepKindStep, Role: RoleAcceptance, Result: ResultPassed, EndCommit: commitOf("a"),
			PullRequest: &StepPullRequest{Repo: acceptanceRepo, Number: 12}, MadeBy: proven}
		if edit != nil {
			edit(&step)
		}
		return StepRead{Step: step}
	}
	second := run(func(s *Step) { s.Place, s.EndCommit = 3, commitOf("b") })
	for _, row := range []struct {
		name  string
		steps []StepRead
		want  []string
	}{
		{"no step", nil, []string{}},
		{"one pass", []StepRead{run(nil)}, []string{commitOf("a")}},
		{"two passes in order", []StepRead{run(nil), second}, []string{commitOf("a"), commitOf("b")}},
		{"the repository in another case", []StepRead{run(func(s *Step) { s.PullRequest.Repo = "Acme/Widgets" })}, []string{commitOf("a")}},
		{"an unproven daemon run", []StepRead{run(func(s *Step) { s.MadeBy.Proven = false })}, nil},
		{"a person's run", []StepRead{run(func(s *Step) { s.MadeBy = alice })}, nil},
		{"another pull request", []StepRead{run(func(s *Step) { s.PullRequest.Number = 13 })}, nil},
		{"another repository", []StepRead{run(func(s *Step) { s.PullRequest.Repo = "acme/other" })}, nil},
		{"no pull request", []StepRead{run(func(s *Step) { s.PullRequest = nil })}, nil},
		{"a failed run", []StepRead{run(func(s *Step) { s.Result = ResultFailed })}, nil},
		{"a run not yet ended", []StepRead{run(func(s *Step) { s.Result = "" })}, nil},
		{"no commit", []StepRead{run(func(s *Step) { s.EndCommit = "" })}, nil},
		{"one pass and one planned step that has not run", []StepRead{run(nil), {Step: Step{Task: "a", Place: 3, Kind: StepKindStep, Role: RoleAcceptance}}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, accepted := OwnAcceptedCommits(row.steps, acceptanceRepo, 12)
			if accepted != (row.want != nil) || !slices.Equal(got, row.want) {
				t.Fatalf("own accepted commits = %v, %t; want %v, %t", got, accepted, row.want, row.want != nil)
			}
		})
	}
}
