package workflowstore

import (
	"testing"

	"github.com/google/uuid"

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
	return put(t, pool, daemonAcceptanceWrite(issue, task, number, generation, start, head), minute(start+1))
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
	write := acceptedAt(AcceptanceStepID("LEG-1", acceptanceRepo, number, head), head)
	write.Task, write.Place = new("assignee-acceptance"), new(1)
	write.PullRequest, write.EndedAt = &StepPullRequest{Repo: acceptanceRepo, Number: number}, new(minute(end))
	step, err := tryPutOwn(pool, write, alice, minute(end))
	if err != nil {
		t.Fatal(err)
	}
	return step
}

func requireLegionPR(t *testing.T, pool *store.Pool, repo string, number int, want bool) {
	t.Helper()
	got, err := IsLegionPR(t.Context(), pool, "LEG-1", repo, number)
	if err != nil || got != want {
		t.Fatalf("Legion pull request %s#%d = %t, %v; want %t", repo, number, got, err, want)
	}
}

func requirePRAcceptance(t *testing.T, pool *store.Pool, number int, want Step) {
	t.Helper()
	got, found, err := AcceptanceForPR(t.Context(), pool, "LEG-1", acceptanceRepo, number)
	if err != nil || found != (want.ID != "") || got.ID != want.ID || got.EndCommit != want.EndCommit {
		t.Fatalf("acceptance of #%d = %q at %q (found %t), %v; want %q at %q", number, got.ID, got.EndCommit, found, err, want.ID, want.EndCommit)
	}
}

func TestIsLegionPRIsTrueOnceADaemonRunNamesThePullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	requireLegionPR(t, pool, acceptanceRepo, 12, false)
	write := startOf(implementer(uuid.NewString()), minute(1))
	write.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: 12}
	put(t, pool, write, minute(1))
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

func TestAcceptanceForPRTakesTheDaemonsRunOnALegionPR(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	latest := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 4, commitOf("b"))
	daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 2, commitOf("a"))
	requirePRAcceptance(t, pool, 12, latest)
}

func TestAcceptanceForPRTakesTheAssigneesRecordOffLegion(t *testing.T) {
	pool := storetest.Open(t).Pool
	want := assigneeAcceptance(t, pool, 12, 1, commitOf("a"))
	requirePRAcceptance(t, pool, 12, want)
}

func TestAWrongKindAcceptanceCountsForNothing(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	daemonRun := acceptedAt("10000000-0000-4000-8000-000000000000", commitOf("a"))
	want := put(t, pool, daemonRun, minute(1))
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
	architectRun := put(t, pool, architect, minute(2))
	subOwnerRun := put(t, pool, subOwner, minute(3))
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

func TestAcceptanceForPROrdersAPersonsRecordsByTheirEndTime(t *testing.T) {
	pool := storetest.Open(t).Pool
	older := assigneeAcceptance(t, pool, 12, 1, commitOf("4"))
	newer := assigneeAcceptance(t, pool, 12, 2, commitOf("5"))
	if older.ID <= newer.ID {
		t.Fatalf("fixture IDs %s and %s do not sort in reverse end order", older.ID, newer.ID)
	}
	requirePRAcceptance(t, pool, 12, newer)
}

func TestAcceptanceForPRReadsOnlyThePullRequestItNames(t *testing.T) {
	pool := storetest.Open(t).Pool
	acceptancePlan(t, pool, "LEG-1", 1)
	first := daemonAcceptance(t, pool, "LEG-1", "default", 12, 1, 1, commitOf("a"))
	second := daemonAcceptance(t, pool, "LEG-1", "default", 13, 1, 2, commitOf("b"))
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

func TestAcceptedCommitJudgesTheResultAndTheCommit(t *testing.T) {
	for _, row := range []struct{ name, result, head, want string }{
		{"passed", ResultPassed, commitOf("a"), commitOf("a")},
		{"failed", ResultFailed, commitOf("a"), ""},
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
